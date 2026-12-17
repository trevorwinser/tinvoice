package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/gmail"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
	iv "github.com/trevorwinser/tinvoice/internal/view" // invoice view model
)

// maxRecipients bounds the To and CC fields together.
const maxRecipients = 20

// sendPanel is the Gmail send checklist on the invoice page (design §6).
type sendPanel struct {
	BusinessEmail string     // for "BCC me"; "" hides the option
	TemplateErr   string     // the email templates failed to render
	Downloaded    *time.Time // step 1
	Composed      *time.Time // step 2
}

// invoiceEmailData fills the email templates for an invoice. With no contact
// name, the client's name stands in, so "Hi {{.ContactName}}," still reads.
func invoiceEmailData(inv store.Invoice, v iv.Invoice) gmail.Data {
	contact := v.Client.Contact
	if contact == "" {
		contact = v.Client.Name
	}
	return gmail.Data{
		Number: inv.Number, PO: v.PO, Project: v.Project, ClientName: v.Client.Name, ContactName: contact,
		Total: money.Format(v.Total, v.Currency), Balance: money.Format(v.Total-inv.Paid, v.Currency),
		DueDate: v.DueDate, IssueDate: v.IssueDate, BusinessName: v.Business.Name,
	}
}

// sendDefaults builds the panel and the form's starting values: the
// client's addresses, BCC to yourself per settings, and the rendered
// templates.
func (s *server) sendDefaults(ctx context.Context, inv store.Invoice, v iv.Invoice) (*sendPanel, map[string]string, error) {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	c, err := s.Store.GetClient(ctx, inv.ClientID)
	if err != nil {
		return nil, nil, err
	}
	p := &sendPanel{BusinessEmail: st.BusinessEmail, Downloaded: inv.PDFDownloadedAt, Composed: inv.ComposeOpenedAt}
	form := map[string]string{"to": strings.Join(c.Emails, ", ")}
	if st.BCCSelf && st.BusinessEmail != "" {
		form["bcc_self"] = "1"
	}
	subject, body, err := gmail.Render(st.EmailSubjectTmpl, st.EmailBodyTmpl, invoiceEmailData(inv, v))
	if err != nil {
		p.TemplateErr = err.Error()
	}
	form["subject"], form["body"] = subject, body
	return p, form, nil
}

// sendCompose is checklist step 2: check the recipients, record the step,
// and redirect the new tab to the Gmail compose window.
func (s *server) sendCompose(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	form := map[string]string{
		"to": strings.TrimSpace(r.PostFormValue("to")), "cc": strings.TrimSpace(r.PostFormValue("cc")),
		"bcc_self": r.PostFormValue("bcc_self"),
		"subject":  strings.TrimSpace(r.PostFormValue("subject")), "body": r.PostFormValue("body"),
	}
	errs := formErrors{}
	to, err := gmail.ParseRecipients(form["to"])
	switch {
	case err != nil:
		errs["to"] = err.Error() + "."
	case len(to) == 0:
		errs["to"] = "Add at least one address."
	}
	cc, err := gmail.ParseRecipients(form["cc"])
	if err != nil {
		errs["cc"] = err.Error() + "."
	}
	if len(to)+len(cc) > maxRecipients {
		errs["to"] = fmt.Sprintf("Send to at most %d addresses.", maxRecipients)
	}
	if form["subject"] == "" {
		errs["subject"] = "Add a subject."
	} else if utf8.RuneCountInString(form["subject"]) > 300 {
		errs["subject"] = "Keep the subject to 300 characters."
	}
	compose := gmail.Compose{To: to, CC: cc, Subject: form["subject"], Body: form["body"]}
	if form["bcc_self"] == "1" {
		st, err := s.Store.GetSettings(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if st.BusinessEmail != "" {
			compose.BCC = []string{st.BusinessEmail}
		}
	}
	gmailURL := ""
	if len(errs) == 0 {
		if gmailURL, err = compose.URL(); errors.Is(err, gmail.ErrTooLong) {
			errs["body"] = "The email is too long to open in Gmail. Shorten the body."
		} else if err != nil {
			errs["to"] = err.Error()
		}
	}
	if len(errs) > 0 {
		// This answers in the new tab the form opened; it shows the panel
		// again with the problems marked.
		s.renderInvoice(w, r, http.StatusUnprocessableEntity, inv, errs, form)
		return
	}
	err = s.Store.RecordCompose(r.Context(), inv.ID, store.Recipients{To: to, CC: cc, BCC: compose.BCC}, compose.Subject, s.Now())
	if s.sendStepFailed(w, r, err) {
		return
	}
	http.Redirect(w, r, gmailURL, http.StatusSeeOther)
}

// sendConfirm is checklist step 3. If steps 1 or 2 are missing it asks
// first (PRD E1: warn, don't stop).
func (s *server) sendConfirm(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	err := s.Store.ConfirmSent(r.Context(), inv.ID, r.PostFormValue("force") == "1", s.Now())
	var missing store.ErrStepsMissing
	if errors.As(err, &missing) {
		s.render(w, r, http.StatusOK, "send_confirm", view{Nav: "invoices", Data: struct {
			Inv     store.Invoice
			Message string
		}{inv, err.Error()}})
		return
	}
	if s.sendStepFailed(w, r, err) {
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=sent#send", inv.ID), http.StatusSeeOther)
}

// sendStepFailed answers a refused send step; it reports whether it did.
func (s *server) sendStepFailed(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrAlreadySent):
		s.errorPage(w, r, http.StatusConflict, "Already sent",
			"This invoice is already marked as sent, so its send record is closed. Follow up by replying in the Gmail thread.")
	case errors.Is(err, store.ErrIsDraft):
		s.errorPage(w, r, http.StatusConflict, "Finalize first", "A draft has to be finalized before it's sent.")
	case errors.Is(err, store.ErrVoided):
		s.errorPage(w, r, http.StatusConflict, "Invoice is void", "A void invoice can't be sent.")
	default:
		s.serverError(w, r, err)
	}
	return true
}
