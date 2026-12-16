package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/pdf"
	"github.com/trevorwinser/tinvoice/internal/store"
	iv "github.com/trevorwinser/tinvoice/internal/view" // invoice view model
)

// maxVoidReason bounds the void reason.
const maxVoidReason = 500

// ---------- view model and PDF ----------

// invoiceView builds the printable view of inv: from its snapshot once
// finalized, otherwise from the current settings and client.
func (s *server) invoiceView(ctx context.Context, inv store.Invoice) (iv.Invoice, error) {
	if inv.FinalizedAt != nil {
		return iv.Build(inv, store.Snapshot{})
	}
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return iv.Invoice{}, err
	}
	c, err := s.Store.GetClient(ctx, inv.ClientID)
	if err != nil {
		return iv.Invoice{}, err
	}
	t, err := inv.Totals()
	if err != nil {
		return iv.Invoice{}, err
	}
	return iv.Build(inv, store.SnapshotOf(st, c, t))
}

// renderPDF draws v with the logo it names. A logo that has gone missing is
// logged and left out rather than blocking the invoice.
func (s *server) renderPDF(v iv.Invoice) ([]byte, error) {
	var logo []byte
	if v.Logo != "" {
		b, err := os.ReadFile(filepath.Join(s.UploadsDir, filepath.Base(v.Logo)))
		if err != nil {
			s.Logger.Warn("logo unreadable; rendering without it", "err", err)
		}
		logo = b
	}
	return pdf.Render(v, pdf.Options{Logo: logo, Time: s.Now()})
}

// invoicePDF serves the PDF (PRD E4, I5): a draft is rendered on the spot
// with a DRAFT watermark; a finalized invoice serves the file written when
// it was finalized, so it's always what the client received.
func (s *server) invoicePDF(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt == nil {
		v, err := s.invoiceView(r.Context(), inv)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		b, err := s.renderPDF(v)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="draft-%d.pdf"`, inv.ID))
		w.Write(b)
		return
	}
	disposition := "inline"
	if r.URL.Query().Get("for") == "send" {
		// Checklist step 1 (design §6): download it, and record that. Once
		// sent (or void) the record is closed, and it's just a download.
		disposition = "attachment"
		err := s.Store.RecordPDFDownload(r.Context(), inv.ID, s.Now())
		if err != nil && !errors.Is(err, store.ErrAlreadySent) && !errors.Is(err, store.ErrVoided) {
			s.serverError(w, r, err)
			return
		}
	}
	path := filepath.Join(s.PDFsDir, filepath.Base(inv.PDFPath))
	f, err := os.Open(path)
	if err != nil {
		s.Logger.Error("finalized PDF missing", "invoice", inv.Number, "path", path, "err", err)
		s.errorPage(w, r, http.StatusInternalServerError, "PDF file missing",
			"The PDF for "+inv.Number+" isn't in the data folder's pdfs directory. Restore it from a backup.")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s.pdf"`, disposition, inv.Number))
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// ---------- finalize and mark sent ----------

type confirmData struct {
	Inv        store.Invoice
	View       iv.Invoice
	Action     string // "finalize" or "mark-sent"
	NextNumber string // the number it's expected to get
	Error      string
	ThenSend   bool // finalizing to send through Gmail: return to the send panel
	NoCode     bool // the client needs an invoice code first
}

// nextNumber previews the number inv would get if finalized now.
func (s *server) nextNumber(ctx context.Context, inv store.Invoice) (string, error) {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	f, err := invoice.ParseNumberFormat(st.NumberFormat)
	if err != nil {
		return "", err
	}
	var seqClient int64
	code := ""
	if f.PerClient() {
		c, err := s.Store.GetClient(ctx, inv.ClientID)
		if err != nil {
			return "", err
		}
		if c.Code == "" {
			return "", nil // finalizing will ask for a code
		}
		seqClient, code = c.ID, c.Code
	}
	seq, err := s.Store.NextSeq(ctx, seqClient, f.Scope(inv.IssueDate))
	if err != nil {
		return "", err
	}
	return f.Format(seq, inv.IssueDate, code), nil
}

func (s *server) renderConfirm(w http.ResponseWriter, r *http.Request, status int, inv store.Invoice, action, problem string) {
	v, err := s.invoiceView(r.Context(), inv)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	next, err := s.nextNumber(r.Context(), inv)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if problem == "" {
		switch {
		case len(inv.Lines) == 0:
			problem = store.ErrNoLines.Error()
		case v.Total < 0:
			problem = store.ErrNegativeTotal.Error()
		case next == "":
			problem = store.ErrNoClientCode.Error()
		}
	}
	d := confirmData{Inv: inv, View: v, Action: action, NextNumber: next, Error: problem,
		ThenSend: r.FormValue("then") == "send", NoCode: problem == store.ErrNoClientCode.Error()}
	s.render(w, r, status, "invoice_confirm", view{Nav: "invoices", Data: d})
}

// finalizeConfirm asks before finalizing, since it can't be undone.
func (s *server) finalizeConfirm(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt != nil {
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d", inv.ID), http.StatusSeeOther)
		return
	}
	s.renderConfirm(w, r, http.StatusOK, inv, "finalize", "")
}

// markSentConfirm asks before finalizing a draft to mark it sent.
func (s *server) markSentConfirm(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt != nil {
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d", inv.ID), http.StatusSeeOther)
		return
	}
	s.renderConfirm(w, r, http.StatusOK, inv, "mark-sent", "")
}

// finalize runs the finalize transaction. It reports whether it succeeded;
// if not, it has already answered the request.
func (s *server) finalize(w http.ResponseWriter, r *http.Request, inv store.Invoice, action string) bool {
	_, err := s.Store.Finalize(r.Context(), inv.ID, s.Now(), s.PDFsDir, func(fin store.Invoice) ([]byte, error) {
		v, err := iv.Build(fin, store.Snapshot{})
		if err != nil {
			return nil, err
		}
		return s.renderPDF(v)
	})
	var taken store.ErrNumberTaken
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotDraft):
		s.notDraft(w, r, inv.ID)
	case errors.Is(err, store.ErrNoLines), errors.Is(err, store.ErrNegativeTotal), errors.Is(err, store.ErrNoClientCode),
		errors.As(err, &taken):
		s.renderConfirm(w, r, http.StatusUnprocessableEntity, inv, action, err.Error())
	default:
		s.serverError(w, r, err)
	}
	return false
}

func (s *server) invoiceFinalize(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if s.finalize(w, r, inv, "finalize") {
		to := fmt.Sprintf("/invoices/%d?done=finalized", inv.ID)
		if r.PostFormValue("then") == "send" {
			to += "#send"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
}

// invoiceMarkSent records delivery outside the Gmail checklist (PRD E3).
// A draft is finalized first.
func (s *server) invoiceMarkSent(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt == nil && !s.finalize(w, r, inv, "mark-sent") {
		return
	}
	err := s.Store.MarkSent(r.Context(), inv.ID, "manual", s.Now())
	switch {
	case errors.Is(err, store.ErrAlreadySent):
		s.errorPage(w, r, http.StatusConflict, "Already sent", "This invoice was already marked as sent.")
	case errors.Is(err, store.ErrVoided):
		s.errorPage(w, r, http.StatusConflict, "Invoice is void", "A void invoice can't be marked as sent.")
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=sent", inv.ID), http.StatusSeeOther)
	}
}

// ---------- void ----------

func (s *server) invoiceVoid(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	errs := formErrors{}
	switch {
	case reason == "":
		errs["reason"] = "Say why it's void, e.g. \"Wrong client; reissued as INV-2026-009\"."
	case utf8.RuneCountInString(reason) > maxVoidReason:
		errs["reason"] = fmt.Sprintf("Keep it to %d characters.", maxVoidReason)
	}
	if len(errs) > 0 {
		s.renderInvoice(w, r, http.StatusUnprocessableEntity, inv, errs, map[string]string{"reason": reason})
		return
	}
	err := s.Store.Void(r.Context(), inv.ID, reason, s.Now())
	switch {
	case errors.Is(err, store.ErrIsDraft):
		s.errorPage(w, r, http.StatusConflict, "Drafts aren't voided", "A draft has no number yet, so delete it instead.")
	case errors.Is(err, store.ErrVoided):
		s.errorPage(w, r, http.StatusConflict, "Already void", "This invoice is already void.")
	case errors.Is(err, store.ErrHasPayments):
		s.errorPage(w, r, http.StatusConflict, "Invoice has payments", "Delete its payments before voiding it.")
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=voided", inv.ID), http.StatusSeeOther)
	}
}
