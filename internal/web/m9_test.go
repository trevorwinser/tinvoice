package web

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/store"
)

func payValues(on, amount, method string) url.Values {
	return url.Values{"paid_on": {on}, "amount": {amount}, "method": {method}, "note": {""}}
}

// TestPaymentsPRD replays the PRD P1 example through the invoice page.
func TestPaymentsPRD(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	p, id := harborInvoice(t, e, b) // $1,000.00, due 2026-03-31
	expect(t, b.post(p+"/send/confirm", url.Values{"force": {"1"}}), 303, p+"?done=sent#send")

	// The form starts with today and the balance.
	r := b.get(p)
	contains(t, r, `id="payments"`, "No payments yet.", `name="paid_on" value="2026-12-15"`, `name="amount" value="1000.00"`,
		`<option value="e-transfer"></option>`, "status-sent", "overdue")

	// $400 → partially paid, $600 left.
	expect(t, b.post(p+"/payments", payValues("2026-04-05", "400", "e-transfer")), 303, p+"?done=paid#payments")
	r = b.get(p + "?done=paid")
	contains(t, r, "Payment recorded.", "status-partially_paid", "2026-04-05", "$400.00", `name="amount" value="600.00"`)

	// $600 → paid, the overdue badge gone.
	expect(t, b.post(p+"/payments", payValues("2026-04-20", "600", "e-transfer")), 303, p+"?done=paid#payments")
	r = b.get(p)
	contains(t, r, "status-paid", "$1,000.00")
	contains(t, r, `name="amount" value=""`) // nothing owed: no amount suggested
	if strings.Contains(r.body, "badge overdue") {
		t.Error("paid invoice still overdue")
	}

	// Delete the $600 → partially paid again.
	ps, _ := e.db.ListPayments(ctx, id)
	expect(t, b.post(fmt.Sprintf("/payments/%d/delete", ps[1].ID), url.Values{}), 303, p+"?done=unpaid#payments")
	contains(t, b.get(p+"?done=unpaid"), "Payment deleted.", "status-partially_paid")

	// $650 instead: a warning first, nothing saved…
	r = b.post(p+"/payments", payValues("2026-04-20", "650", "e-transfer"))
	expect(t, r, 200, "")
	contains(t, r, "This is $50.00 more than the balance.", `name="confirm_over" value="1"`, "Record anyway", `value="650"`)
	if ps, _ := e.db.ListPayments(ctx, id); len(ps) != 1 {
		t.Fatalf("saved before confirming: %d payments", len(ps))
	}
	// …then saved: paid, $50.00 overpaid.
	v := payValues("2026-04-20", "650", "e-transfer")
	v.Set("confirm_over", "1")
	expect(t, b.post(p+"/payments", v), 303, p+"?done=paid#payments")
	r = b.get(p)
	contains(t, r, "status-paid", "Overpaid", "$50.00")

	// A paid invoice with payments can't be voided.
	contains(t, r, "This invoice has payments, so it can't be voided.")
}

func TestPaymentValidation(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	p, id := harborInvoice(t, e, b)

	for _, c := range []struct {
		v    url.Values
		want string
	}{
		{payValues("", "100", ""), "Enter the date it was paid"},
		{payValues("2026-13-01", "100", ""), "Enter the date it was paid"},
		{payValues("2026-12-16", "100", ""), "can&#39;t be dated in the future"},
		{payValues("2026-04-01", "", ""), "Enter the amount received"},
		{payValues("2026-04-01", "abc", ""), "Enter the amount received"},
		{payValues("2026-04-01", "0", ""), "Enter an amount above zero."},
		{payValues("2026-04-01", "-5", ""), "Enter an amount above zero."},
		{payValues("2026-04-01", "10", strings.Repeat("m", 51)), "Keep it to 50 characters."},
	} {
		r := b.post(p+"/payments", c.v)
		expect(t, r, 422, "")
		contains(t, r, c.want)
	}
	if ps, _ := e.db.ListPayments(ctx, id); len(ps) != 0 {
		t.Errorf("saved %d", len(ps))
	}

	// A payment before sending is fine; it's then paid (design §5.2).
	expect(t, b.post(p+"/payments", payValues("2026-04-01", "1000", "cheque")), 303, p+"?done=paid#payments")
	contains(t, b.get(p), "status-paid", "cheque")

	// Drafts take no payments; void invoices neither.
	lake := newClient(t, e, store.Client{Name: "Lakeside"})
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-01", "", "fixed|Fee|||100|0"))
	draft := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	notContains(t, b.get(draft), `id="payments"`)
	expect(t, b.post(draft+"/payments", payValues("2026-04-01", "10", "")), 409, "")
	b.post(draft+"/finalize", url.Values{})
	b.post(draft+"/void", url.Values{"reason": {"wrong"}})
	r = b.get(draft)
	contains(t, r, `id="payments"`, "No payments yet.")
	notContains(t, r, "Record payment")
	expect(t, b.post(draft+"/payments", payValues("2026-04-01", "10", "")), 409, "")

	expect(t, b.post("/payments/999/delete", url.Values{}), 404, "")
	expect(t, b.post("/payments/x/delete", url.Values{}), 404, "")
}

func TestDashboardPage(t *testing.T) {
	e, b := signedIn(t)

	// Empty: the getting-started steps and zero totals.
	r := b.get("/")
	contains(t, r, "Welcome, ", "Outstanding", "$0.00", "Nothing is overdue.", "Invoices you finalize")

	p, _ := harborInvoice(t, e, b) // $1,000 due 2026-03-31; today is 2026-12-15
	b.post(p+"/send/confirm", url.Values{"force": {"1"}})
	b.post(p+"/payments", payValues("2026-12-10", "400", "e-transfer"))
	euro := newClient(t, e, store.Client{Name: "Euro GmbH", Currency: "EUR"})
	r = b.post("/invoices", invoiceValues(euro.ID, "2026-12-01", "", "fixed|Beratung|||250|0"))
	b.post(fmt.Sprintf("/invoices/%d/finalize", idFrom(t, r.location, "/invoices/", "?done=saved")), url.Values{})

	r = b.get("/")
	notContains(t, r, "Welcome, ")
	contains(t, r,
		`<span class="label">Outstanding</span><span class="value">$600.00</span>`,
		`stat alarm" href="/invoices?status=overdue"><span class="label">Overdue</span><span class="value">$600.00</span>`,
		`<span class="label">Paid, last 30 days</span><span class="value">$400.00</span>`,
		`<span class="label">Paid this year</span><span class="value">$400.00</span>`,
		"Other currencies", "EUR", "€250.00",
		"INV-2026-001", "Harbor Cafe", // overdue list and events
		"Payment received on", "Sent", "Finalized")

	// The client page shows what they owe.
	contains(t, b.get(fmt.Sprintf("/clients/%d", euro.ID)), "Outstanding: <strong>€250.00</strong>")
}

func TestInvoiceFiltersApplyThemselves(t *testing.T) {
	_, b := signedIn(t)
	r := b.get("/invoices")
	contains(t, r, `id="invoice-filters"`, `<script src="/static/app.js?v=`, `class="secondary no-js-only">Apply</button>`)
}
