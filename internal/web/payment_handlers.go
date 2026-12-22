package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// commonMethods are offered for payments before any have been recorded.
var commonMethods = []string{"e-transfer", "bank transfer", "cheque", "cash", "card", "PayPal"}

const (
	maxPaymentMethod = 50
	maxPaymentNote   = 500
)

// paymentsPanel is the payments section of the invoice page (PRD P1).
type paymentsPanel struct {
	List    []store.Payment
	Methods []string    // suggestions for the method box
	OverBy  money.Minor // > 0: the entered amount is this much more than the balance; confirm to save
	CanAdd  bool        // finalized and not void
}

// paymentsFor builds the panel and the form's starting values: today's
// date and the balance (when something is owed).
func (s *server) paymentsFor(ctx context.Context, inv store.Invoice, balance money.Minor) (*paymentsPanel, map[string]string, error) {
	if inv.FinalizedAt == nil {
		return nil, nil, nil
	}
	p := &paymentsPanel{CanAdd: inv.VoidedAt == nil}
	var err error
	if p.List, err = s.Store.ListPayments(ctx, inv.ID); err != nil {
		return nil, nil, err
	}
	used, err := s.Store.PaymentMethods(ctx)
	if err != nil {
		return nil, nil, err
	}
	p.Methods = store.MergeUnits(used, commonMethods)
	defaults := map[string]string{"paid_on": s.today().String()}
	if cur, ok := money.Lookup(inv.Currency); ok && balance > 0 {
		defaults["amount"] = money.Input(balance, cur)
	}
	return p, defaults, nil
}

// paymentAdd records a payment. An amount over the balance is shown back
// with a warning first; saving it again (confirm_over=1) records it.
func (s *server) paymentAdd(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if s.paymentRefused(w, r, inv, nil) {
		return
	}
	cur, ok := money.Lookup(inv.Currency)
	if !ok {
		s.serverError(w, r, fmt.Errorf("invoice %d: unknown currency %q", inv.ID, inv.Currency))
		return
	}
	form := map[string]string{
		"paid_on": strings.TrimSpace(r.PostFormValue("paid_on")),
		"amount":  strings.TrimSpace(r.PostFormValue("amount")),
		"method":  strings.TrimSpace(r.PostFormValue("method")),
		"note":    strings.TrimSpace(r.PostFormValue("note")),
	}
	p, errs := parsePayment(form, cur, s.today())
	p.InvoiceID = inv.ID

	balance := inv.Frozen.Total - inv.Paid // finalized, so the totals are frozen
	if len(errs) == 0 && p.Amount > balance && r.PostFormValue("confirm_over") != "1" {
		// PRD P1: warn, and let it be saved anyway.
		s.renderInvoicePayment(w, r, inv, nil, form, p.Amount-max(balance, 0))
		return
	}
	if len(errs) > 0 {
		s.renderInvoicePayment(w, r, inv, errs, form, 0)
		return
	}

	_, err := s.Store.AddPayment(r.Context(), p, s.Now())
	if s.paymentRefused(w, r, inv, err) {
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=paid#payments", inv.ID), http.StatusSeeOther)
}

// parsePayment checks a payment's paid_on, amount, method and note.
func parsePayment(form map[string]string, cur money.Currency, today date.Date) (store.Payment, formErrors) {
	errs := formErrors{}
	p := store.Payment{Method: form["method"], Note: form["note"]}
	var err error
	if p.PaidOn, err = date.Parse(form["paid_on"]); err != nil {
		errs["paid_on"] = "Enter the date it was paid, as YYYY-MM-DD."
	} else if p.PaidOn.After(today) {
		errs["paid_on"] = "A payment can't be dated in the future."
	}
	if p.Amount, err = money.ParseAmount(form["amount"], cur); err != nil || form["amount"] == "" {
		errs["amount"] = fmt.Sprintf("Enter the amount received, e.g. %s.", money.Input(40000, cur))
	} else if p.Amount <= 0 {
		errs["amount"] = "Enter an amount above zero."
	}
	if utf8.RuneCountInString(p.Method) > maxPaymentMethod {
		errs["method"] = fmt.Sprintf("Keep it to %d characters.", maxPaymentMethod)
	}
	if utf8.RuneCountInString(p.Note) > maxPaymentNote {
		errs["note"] = fmt.Sprintf("Keep it to %d characters.", maxPaymentNote)
	}
	return p, errs
}

// paymentRefused answers for a draft or void invoice: up front from what
// was loaded (err nil), or from the store's refusal.
func (s *server) paymentRefused(w http.ResponseWriter, r *http.Request, inv store.Invoice, err error) bool {
	switch {
	case errors.Is(err, store.ErrIsDraft) || (err == nil && inv.FinalizedAt == nil):
		s.errorPage(w, r, http.StatusConflict, "Still a draft", "Finalize the invoice before recording payments against it.")
	case errors.Is(err, store.ErrVoided) || (err == nil && inv.VoidedAt != nil):
		s.errorPage(w, r, http.StatusConflict, "Invoice is void", "A void invoice can't take payments.")
	default:
		return false
	}
	return true
}

func (s *server) renderInvoicePayment(w http.ResponseWriter, r *http.Request, inv store.Invoice, errs formErrors,
	form map[string]string, overBy money.Minor) {
	status := http.StatusOK // the overpayment warning
	if len(errs) > 0 {
		status = http.StatusUnprocessableEntity
	}
	s.renderInvoiceWith(w, r, status, inv, errs, form, overBy)
}

// paymentDelete removes a payment entered by mistake.
func (s *server) paymentDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w, r)
		return
	}
	invoiceID, err := s.Store.DeletePayment(r.Context(), id, s.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=unpaid#payments", invoiceID), http.StatusSeeOther)
	}
}
