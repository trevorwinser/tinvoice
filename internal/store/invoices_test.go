package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

var tInv = time.Date(2026, 3, 1, 14, 0, 0, 0, time.UTC)

func day(s string) date.Date {
	d, err := date.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// prdDraft is the PRD I1–I3 example invoice.
func prdDraft(clientID int64) Draft {
	return Draft{
		ClientID: clientID, Currency: "USD", IssueDate: day("2026-03-10"), DueDate: day("2026-04-09"),
		Discount: invoice.Discount{Kind: invoice.PercentDiscount, Value: 1000},
		Notes:    "Thank you!", Terms: "Net 30",
		Lines: []Line{
			{Description: "Website redesign", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 400000, TaxBP: 1300},
			{Description: "Support", Kind: invoice.Rate, QuantityMilli: 7500, Unit: "hrs", UnitPrice: 12000, TaxBP: 1300},
			{Description: "Domain registration", Kind: invoice.Rate, QuantityMilli: 2000, Unit: "items", UnitPrice: 1250},
		},
	}
}

// finalize simulates M7's finalize for fixtures: number + frozen totals.
func finalize(t *testing.T, db *DB, id int64, number string) {
	t.Helper()
	inv, err := db.GetInvoice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	tot, err := inv.Totals()
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.W.Exec(`UPDATE invoices SET number = ?, finalized_at = ?, subtotal_minor = ?, discount_minor = ?,
  tax_minor = ?, total_minor = ? WHERE id = ?`, number, ts(tInv), tot.Subtotal, tot.Discount, tot.Tax, tot.Total, id)
	if err != nil {
		t.Fatal(err)
	}
}

func exec(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if _, err := db.W.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func pay(t *testing.T, db *DB, id int64, amount money.Minor) {
	t.Helper()
	exec(t, db, "INSERT INTO payments (invoice_id, paid_on, amount_minor, created_at) VALUES (?, '2026-04-05', ?, ?)", id, amount, ts(tInv))
}

func TestDraftCRUD(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	c, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)

	id, err := db.CreateDraft(ctx, prdDraft(c.ID), tInv)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := db.GetInvoice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Number != "" || inv.ClientName != "Lakeside Clinic" || inv.Frozen != nil || inv.FinalizedAt != nil ||
		inv.IssueDate.String() != "2026-03-10" || inv.Discount.Value != 1000 || inv.Terms != "Net 30" {
		t.Errorf("loaded: %+v", inv)
	}
	if len(inv.Lines) != 3 || inv.Lines[1].Description != "Support" || inv.Lines[1].Amount != 90000 || inv.Lines[0].Unit != "" {
		t.Errorf("lines: %+v", inv.Lines)
	}
	tot, _ := inv.Totals()
	if tot.Total != 500580 {
		t.Errorf("total %d, want 500580 (PRD I1–I3)", tot.Total)
	}

	// A fixed line's quantity and unit are normalised whatever was sent.
	d := prdDraft(c.ID)
	d.Lines = []Line{{Description: "Fee", Kind: invoice.Fixed, QuantityMilli: 5000, Unit: "hrs", UnitPrice: 10000}}
	d.Discount = invoice.Discount{}
	if err := db.UpdateDraft(ctx, id, d, tInv.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	inv, _ = db.GetInvoice(ctx, id)
	if len(inv.Lines) != 1 || inv.Lines[0].QuantityMilli != 1000 || inv.Lines[0].Unit != "" || inv.Lines[0].Amount != 10000 ||
		inv.Discount.Kind != invoice.NoDiscount || !inv.UpdatedAt.Equal(tInv.Add(time.Hour)) {
		t.Errorf("after update: %+v", inv)
	}

	// Invalid drafts are refused before touching the database.
	bad := prdDraft(c.ID)
	bad.DueDate = day("2026-03-09")
	if _, err := db.CreateDraft(ctx, bad, tInv); err == nil {
		t.Error("due before issue accepted")
	}
	bad = prdDraft(c.ID)
	bad.Lines = make([]Line, MaxLines+1)
	if _, err := db.CreateDraft(ctx, bad, tInv); err == nil {
		t.Error("too many lines accepted")
	}

	// Finalized invoices can't be edited or deleted.
	finalize(t, db, id, "INV-2026-001")
	if err := db.UpdateDraft(ctx, id, prdDraft(c.ID), tInv); !errors.Is(err, ErrNotDraft) {
		t.Errorf("update finalized: %v", err)
	}
	if err := db.DeleteDraft(ctx, id); !errors.Is(err, ErrNotDraft) {
		t.Errorf("delete finalized: %v", err)
	}
	if inv, _ := db.GetInvoice(ctx, id); len(inv.Lines) != 1 {
		t.Error("failed update changed lines")
	}

	// Deleting a draft removes its lines too.
	id2, _ := db.CreateDraft(ctx, prdDraft(c.ID), tInv)
	if err := db.DeleteDraft(ctx, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetInvoice(ctx, id2); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted draft: %v", err)
	}
	var n int
	db.R.QueryRow("SELECT count(*) FROM invoice_lines WHERE invoice_id = ?", id2).Scan(&n)
	if n != 0 {
		t.Errorf("%d orphan lines", n)
	}
	if err := db.DeleteDraft(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing: %v", err)
	}
	if err := db.UpdateDraft(ctx, 999, prdDraft(c.ID), tInv); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
}

// The SQL status (used for filtering) and invoice.Facts.Status (used for
// display) must agree on every combination of facts.
func TestStatusSQLMatchesGo(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	c, _ := db.CreateClient(ctx, Client{Name: "Harbor Cafe"}, tInv)
	today := day("2026-04-01")

	type fixture struct {
		finalized, sent, voided bool
		total, paid             money.Minor
		due                     string
	}
	var fixtures []fixture
	for _, fin := range []bool{false, true} {
		for _, sent := range []bool{false, true} {
			for _, void := range []bool{false, true} {
				for _, amounts := range [][2]money.Minor{{100000, 0}, {100000, 40000}, {100000, 100000}, {100000, 105000}, {0, 0}} {
					for _, due := range []string{"2026-03-31", "2026-04-01"} {
						if !fin && (sent || void || amounts[1] > 0) {
							continue // the schema forbids these, and payments need a finalized invoice
						}
						fixtures = append(fixtures, fixture{fin, sent, void, amounts[0], amounts[1], due})
					}
				}
			}
		}
	}
	for i, f := range fixtures {
		d := Draft{ClientID: c.ID, Currency: "USD", IssueDate: day("2026-03-01"), DueDate: day(f.due),
			Lines: []Line{{Description: "Work", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: f.total}}}
		id, err := db.CreateDraft(ctx, d, tInv)
		if err != nil {
			t.Fatal(err)
		}
		if f.finalized {
			finalize(t, db, id, fmt.Sprintf("INV-%03d", i))
		}
		if f.sent {
			exec(t, db, "UPDATE invoices SET sent_at = ?, sent_method = 'manual' WHERE id = ?", ts(tInv), id)
		}
		if f.voided {
			exec(t, db, "UPDATE invoices SET voided_at = ? WHERE id = ?", ts(tInv), id)
		}
		if f.paid > 0 {
			pay(t, db, id, f.paid)
		}
	}

	rows, err := db.ListInvoices(ctx, InvoiceFilter{}, today)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(fixtures) {
		t.Fatalf("%d rows, %d fixtures", len(rows), len(fixtures))
	}
	seen := map[invoice.Status]int{}
	for _, r := range rows {
		goStatus := r.Facts(r.Total).Status()
		if r.Status != goStatus {
			t.Errorf("invoice %d (%+v): SQL %s, Go %s", r.ID, r.Facts(r.Total), r.Status, goStatus)
		}
		seen[r.Status]++
	}
	for _, s := range []invoice.Status{invoice.StatusDraft, invoice.StatusFinalized, invoice.StatusSent,
		invoice.StatusPartiallyPaid, invoice.StatusPaid, invoice.StatusVoid} {
		if seen[s] == 0 {
			t.Errorf("no fixture has status %s", s)
		}
	}

	// Each status filter returns exactly the rows Go puts in it.
	for _, filter := range []string{"draft", "finalized", "sent", "partially_paid", "paid", "void", FilterUnpaid, FilterOverdue} {
		got, err := db.ListInvoices(ctx, InvoiceFilter{Status: filter}, today)
		if err != nil {
			t.Fatal(err)
		}
		var want int
		for _, r := range rows {
			f := r.Facts(r.Total)
			s := f.Status()
			match := string(s) == filter
			switch filter {
			case FilterUnpaid:
				match = (s == invoice.StatusFinalized || s == invoice.StatusSent || s == invoice.StatusPartiallyPaid) && f.Balance() > 0
			case FilterOverdue:
				match = f.Overdue(today)
			}
			if match {
				want++
			}
		}
		if len(got) != want {
			t.Errorf("filter %s: %d rows, Go says %d", filter, len(got), want)
		}
		for _, r := range got {
			if filter == FilterOverdue && !r.Overdue {
				t.Errorf("overdue filter returned a row not marked overdue: %+v", r.Facts(r.Total))
			}
		}
	}
}

func TestListInvoicesFilters(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	harbor, _ := db.CreateClient(ctx, Client{Name: "Harbor Cafe"}, tInv)
	lake, _ := db.CreateClient(ctx, Client{Name: "Lakeside Clinic"}, tInv)
	today := day("2026-04-20")

	mk := func(client int64, issue string, amount money.Minor) int64 {
		d := Draft{ClientID: client, Currency: "USD", IssueDate: day(issue), DueDate: day(issue).AddDays(30),
			Lines: []Line{{Description: "Work", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: amount}}}
		id, err := db.CreateDraft(ctx, d, tInv)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := mk(harbor.ID, "2026-03-01", 100000) // INV-2026-003, paid
	b := mk(lake.ID, "2026-03-10", 500580)   // INV-2026-004, sent
	c := mk(harbor.ID, "2026-04-15", 25000)  // draft
	finalize(t, db, a, "INV-2026-003")
	finalize(t, db, b, "INV-2026-004")
	exec(t, db, "UPDATE invoices SET sent_at = ?, sent_method = 'checklist' WHERE id IN (?, ?)", ts(tInv), a, b)
	pay(t, db, a, 100000)

	ids := func(f InvoiceFilter) []int64 {
		rows, err := db.ListInvoices(ctx, f, today)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	cases := []struct {
		name string
		f    InvoiceFilter
		want []int64
	}{
		{"all, newest first", InvoiceFilter{}, []int64{c, b, a}},
		{"oldest", InvoiceFilter{Sort: "oldest"}, []int64{a, b, c}},
		{"amount", InvoiceFilter{Sort: "amount"}, []int64{b, a, c}},
		{"number (drafts last)", InvoiceFilter{Sort: "number"}, []int64{b, a, c}},
		{"client", InvoiceFilter{Sort: "client"}, []int64{c, a, b}},
		{"unknown sort = newest", InvoiceFilter{Sort: "bogus"}, []int64{c, b, a}},
		{"client filter", InvoiceFilter{ClientID: harbor.ID}, []int64{c, a}},
		{"from", InvoiceFilter{From: day("2026-03-10")}, []int64{c, b}},
		{"to (inclusive)", InvoiceFilter{To: day("2026-03-10")}, []int64{b, a}},
		{"range", InvoiceFilter{From: day("2026-03-02"), To: day("2026-03-31")}, []int64{b}},
		{"q number", InvoiceFilter{Q: "2026-004"}, []int64{b}},
		{"q client", InvoiceFilter{Q: "harbor"}, []int64{c, a}},
		{"q no match", InvoiceFilter{Q: "zzz"}, nil},
		{"paid", InvoiceFilter{Status: "paid"}, []int64{a}},
		{"unpaid", InvoiceFilter{Status: FilterUnpaid}, []int64{b}},
		{"overdue", InvoiceFilter{Status: FilterOverdue}, []int64{b}}, // due 2026-04-09
		{"combined", InvoiceFilter{Status: "draft", ClientID: harbor.ID, Q: "cafe"}, []int64{c}},
	}
	for _, tc := range cases {
		if got := ids(tc.f); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	rows, _ := db.ListInvoices(ctx, InvoiceFilter{}, today)
	for _, r := range rows {
		switch r.ID {
		case c:
			if r.Total != 25000 || r.Status != invoice.StatusDraft {
				t.Errorf("draft row: %+v", r)
			}
		case b:
			if r.Total != 500580 || r.Balance() != 500580 || !r.Overdue || r.ClientName != "Lakeside Clinic" {
				t.Errorf("sent row: %+v", r)
			}
		case a:
			if r.Status != invoice.StatusPaid || r.Balance() != 0 || r.Overdue {
				t.Errorf("paid row: %+v", r)
			}
		}
	}
}
