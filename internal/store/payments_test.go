package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// bill makes and finalizes a one-line invoice for amount, issued on issue
// with 30 days to pay, at the time finalizedAt.
func bill(t *testing.T, db *DB, dir string, clientID int64, currency, issue string, amount money.Minor, finalizedAt time.Time) int64 {
	t.Helper()
	d := Draft{ClientID: clientID, Currency: currency, IssueDate: day(issue), DueDate: day(issue).AddDays(30),
		Lines: []Line{{Description: "Work", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: amount}}}
	id, err := db.CreateDraft(context.Background(), d, finalizedAt)
	if err != nil {
		t.Fatal(err)
	}
	mustFinalize(t, db, dir, id, finalizedAt)
	return id
}

func addPay(t *testing.T, db *DB, id int64, on string, amount money.Minor, now time.Time) int64 {
	t.Helper()
	pid, err := db.AddPayment(context.Background(), Payment{InvoiceID: id, PaidOn: day(on), Amount: amount, Method: "e-transfer"}, now)
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestPaymentsPRD replays the PRD P1 example row by row.
func TestPaymentsPRD(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)
	id := bill(t, db, t.TempDir(), c.ID, "USD", "2026-03-01", 100000, at("2026-03-01"))
	db.ConfirmSent(ctx, id, true, at("2026-03-01"))

	check := func(step string, paid money.Minor, status invoice.Status) {
		t.Helper()
		inv, _ := db.GetInvoice(ctx, id)
		f := inv.Facts(inv.Frozen.Total)
		if inv.Paid != paid || f.Status() != status {
			t.Errorf("%s: paid %d status %s, want %d %s", step, inv.Paid, f.Status(), paid, status)
		}
	}
	addPay(t, db, id, "2026-04-05", 40000, at("2026-04-05"))
	check("$400", 40000, invoice.StatusPartiallyPaid)
	second := addPay(t, db, id, "2026-04-20", 60000, at("2026-04-20"))
	check("$600", 100000, invoice.StatusPaid)
	if got, err := db.DeletePayment(ctx, second, at("2026-04-20")); err != nil || got != id {
		t.Fatalf("delete: %d %v", got, err)
	}
	check("deleted", 40000, invoice.StatusPartiallyPaid)
	addPay(t, db, id, "2026-04-20", 65000, at("2026-04-20"))
	check("$650", 105000, invoice.StatusPaid)
	inv, _ := db.GetInvoice(ctx, id)
	if b := inv.Facts(inv.Frozen.Total).Balance(); b != -5000 {
		t.Errorf("overpaid balance = %d", b)
	}

	ps, err := db.ListPayments(ctx, id)
	if err != nil || len(ps) != 2 || ps[0].Amount != 40000 || ps[1].Amount != 65000 ||
		ps[0].PaidOn.String() != "2026-04-05" || ps[0].Method != "e-transfer" {
		t.Errorf("payments = %+v %v", ps, err)
	}
	if m, _ := db.PaymentMethods(ctx); !reflect.DeepEqual(m, []string{"e-transfer"}) {
		t.Errorf("methods = %q", m)
	}
}

func TestPaymentRefusals(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	c, _ := db.CreateClient(ctx, Client{Name: "Harbor Cafe"}, tInv)

	draft := issued(t, db, c.ID, "2026-03-01")
	if _, err := db.AddPayment(ctx, Payment{InvoiceID: draft, PaidOn: day("2026-03-02"), Amount: 100}, tInv); !errors.Is(err, ErrIsDraft) {
		t.Errorf("draft: %v", err)
	}
	if _, err := db.AddPayment(ctx, Payment{InvoiceID: 999, PaidOn: day("2026-03-02"), Amount: 100}, tInv); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	id := bill(t, db, dir, c.ID, "USD", "2026-03-01", 10000, tInv)
	if _, err := db.AddPayment(ctx, Payment{InvoiceID: id, PaidOn: day("2026-03-02"), Amount: 0}, tInv); err == nil {
		t.Error("zero payment accepted")
	}
	// Paying before it's sent is fine (design §5.2).
	pid := addPay(t, db, id, "2026-03-02", 2500, tInv)
	if err := db.Void(ctx, id, "x", tInv); !errors.Is(err, ErrHasPayments) {
		t.Errorf("void with payments: %v", err)
	}
	db.DeletePayment(ctx, pid, tInv)
	if err := db.Void(ctx, id, "x", tInv); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddPayment(ctx, Payment{InvoiceID: id, PaidOn: day("2026-03-02"), Amount: 100}, tInv); !errors.Is(err, ErrVoided) {
		t.Errorf("void: %v", err)
	}
	if _, err := db.DeletePayment(ctx, 999, tInv); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing: %v", err)
	}
}

func TestDashboard(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	today := day("2026-04-20")
	acme, _ := db.CreateClient(ctx, Client{Name: "Acme"}, tInv)
	euro, _ := db.CreateClient(ctx, Client{Name: "Euro GmbH", Currency: "EUR"}, tInv)

	if d, err := db.GetDashboard(ctx, today, "USD"); err != nil || d.Any || len(d.Totals) != 1 || !d.Totals[0].zero() {
		t.Fatalf("empty = %+v %v", d, err)
	}

	// A: $1,000 due 2026-03-31, sent, $400 paid → $600 outstanding and overdue.
	a := bill(t, db, dir, acme.ID, "USD", "2026-03-01", 100000, at("2026-03-01"))
	db.ConfirmSent(ctx, a, true, at("2026-03-02"))
	addPay(t, db, a, "2026-04-05", 40000, at("2026-04-05"))
	// B: $500 due 2026-05-10, finalized only → outstanding, not overdue.
	bill(t, db, dir, acme.ID, "USD", "2026-04-10", 50000, at("2026-04-10"))
	// C: $300 paid in full, the payment dated last year → paid in 30 days? no; this year? no.
	c := bill(t, db, dir, acme.ID, "USD", "2025-12-01", 30000, at("2025-12-01"))
	addPay(t, db, c, "2025-12-15", 30000, at("2025-12-15"))
	// D: $200, paid 2026-03-01 → this year, not the last 30 days.
	d := bill(t, db, dir, acme.ID, "USD", "2026-02-01", 20000, at("2026-02-01"))
	addPay(t, db, d, "2026-03-01", 20000, at("2026-03-01"))
	// E: €700, sent, due 2026-04-14, unpaid → EUR outstanding and overdue.
	e := bill(t, db, dir, euro.ID, "EUR", "2026-03-15", 70000, at("2026-03-15"))
	db.ConfirmSent(ctx, e, true, at("2026-03-16"))
	// F: void, and a draft: count for nothing.
	f := bill(t, db, dir, acme.ID, "USD", "2026-04-01", 99900, at("2026-04-01"))
	db.Void(ctx, f, "wrong", at("2026-04-02"))
	issued(t, db, acme.ID, "2026-04-15")

	got, err := db.GetDashboard(ctx, today, "USD")
	if err != nil {
		t.Fatal(err)
	}
	want := []Totals{
		{Currency: "USD", Outstanding: 60000 + 50000, Overdue: 60000, Paid30: 40000, PaidYear: 40000 + 20000},
		{Currency: "EUR", Outstanding: 70000, Overdue: 70000},
	}
	if !reflect.DeepEqual(got.Totals, want) {
		t.Errorf("totals = %+v\nwant %+v", got.Totals, want)
	}
	if !got.Any || len(got.Overdue) != 2 || got.Overdue[0].ID != a || got.Overdue[1].ID != e {
		t.Errorf("overdue = %+v", got.Overdue)
	}

	// Recent: newest first, ten at most.
	var kinds []string
	for _, ev := range got.Recent {
		kinds = append(kinds, ev.Kind+" "+ev.Number)
	}
	wantKinds := []string{
		"finalized INV-2026-002", // B, 2026-04-10
		"payment INV-2026-001",   // A, 2026-04-05
		"finalized INV-2026-005", // F
		"sent INV-2026-004",      // E
		"finalized INV-2026-004",
		"sent INV-2026-001",
		"payment INV-2026-003", // D's payment and A's finalizing share a time: payments first
		"finalized INV-2026-001",
		"finalized INV-2026-003",
		"payment INV-2025-001", // C; its finalizing is the 11th, left out
	}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Errorf("recent =\n%q\nwant\n%q", kinds, wantKinds)
	}
	if r := got.Recent[1]; r.Amount != 40000 || r.Client != "Acme" || r.Currency != "USD" || r.InvoiceID != a {
		t.Errorf("recent[1] = %+v", r)
	}

	// Early January: the last 30 days reach into last year.
	got, _ = db.GetDashboard(ctx, day("2026-01-05"), "USD")
	if got.Totals[0].Paid30 != 30000 || got.Totals[0].PaidYear != 0 {
		t.Errorf("january = %+v", got.Totals[0])
	}
}

func TestOutstanding(t *testing.T) {
	rows := []InvoiceRow{
		{Invoice: Invoice{Currency: "USD", Paid: 100}, Status: invoice.StatusPartiallyPaid, Total: 1000},
		{Invoice: Invoice{Currency: "USD"}, Status: invoice.StatusFinalized, Total: 500},
		{Invoice: Invoice{Currency: "EUR"}, Status: invoice.StatusSent, Total: 300},
		{Invoice: Invoice{Currency: "USD", Paid: 1200}, Status: invoice.StatusPaid, Total: 1000},
		{Invoice: Invoice{Currency: "USD"}, Status: invoice.StatusDraft, Total: 800},
		{Invoice: Invoice{Currency: "USD"}, Status: invoice.StatusVoid, Total: 800},
	}
	if got := Outstanding(rows); !reflect.DeepEqual(got, map[string]money.Minor{"USD": 1400, "EUR": 300}) {
		t.Errorf("outstanding = %v", got)
	}
}
