package web

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// invoiceValues builds a draft form. Each line is kind|desc|qty|unit|price|tax.
func invoiceValues(clientID int64, issue, due string, lines ...string) url.Values {
	v := url.Values{
		"client_id": {strconv.FormatInt(clientID, 10)}, "issue_date": {issue}, "due_date": {due},
		"discount_kind": {"none"}, "action": {"save"},
	}
	for _, l := range lines {
		p := strings.Split(l, "|")
		v.Add("line_kind", p[0])
		v.Add("line_desc", p[1])
		v.Add("line_qty", p[2])
		v.Add("line_unit", p[3])
		v.Add("line_price", p[4])
		v.Add("line_tax", p[5])
	}
	// A trailing blank row, as the form always has.
	for _, k := range []string{"line_desc", "line_qty", "line_price"} {
		v.Add(k, "")
	}
	v.Add("line_kind", "rate")
	v.Add("line_unit", "hrs")
	v.Add("line_tax", "13")
	return v
}

func idFrom(t *testing.T, location, prefix, suffix string) int64 {
	t.Helper()
	s := strings.TrimSuffix(strings.TrimPrefix(location, prefix), suffix)
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("location %q: %v", location, err)
	}
	return id
}

func newClient(t *testing.T, e *env, c store.Client) store.Client {
	t.Helper()
	c, err := e.db.CreateClient(context.Background(), c, e.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInvoiceDraftFlow(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()

	// Without clients the form points you to create one.
	contains(t, b.get("/invoices/new"), "Add a client before creating an invoice")

	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic", ContactName: "Dr. Patel"})
	net15 := 15
	harbor := newClient(t, e, store.Client{Name: "Harbor Cafe", Currency: "CAD", TermsDays: &net15})

	// New form: today's date, 5 blank rows, defaults from settings, client preselected.
	r := b.get(fmt.Sprintf("/invoices/new?client=%d", lake.ID))
	expect(t, r, 200, "")
	contains(t, r, `value="2026-12-15"`, `value="2027-01-14"`, "Add 5 more rows", `data-terms="30"`, `data-currency="CAD"`)
	if n := strings.Count(r.body, `name="line_desc"`); n != 5+1 { // + the JS template row
		t.Errorf("%d line rows, want 5 + template", n)
	}

	// PRD I1–I3: create the example invoice. Totals come from the server.
	v := invoiceValues(lake.ID, "2026-03-10", "",
		"fixed|Website redesign|||4,000.00|13",
		"rate|Support|7.5|hrs|120|13",
		"rate|Domain registration|2|items|12.50|0")
	v.Set("discount_kind", "percent")
	v.Set("discount_value", "10")
	v.Set("notes", "Thank you!")
	r = b.post("/invoices", v)
	expect(t, r, 303, "")
	id := idFrom(t, r.location, "/invoices/", "?done=saved")

	inv, err := e.db.GetInvoice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if inv.DueDate.String() != "2026-04-09" || inv.Currency != "USD" || len(inv.Lines) != 3 || inv.Notes != "Thank you!" {
		t.Errorf("stored: %+v", inv)
	}
	want, _ := invoice.Calculate([]invoice.Line{
		invoice.FixedLine(400000, 1300), invoice.RateLine(7500, 12000, 1300), invoice.RateLine(2000, 1250, 0),
	}, invoice.Discount{Kind: invoice.PercentDiscount, Value: 1000})
	got, _ := inv.Totals()
	if got.Total != want.Total || got.Total != 500580 {
		t.Errorf("total %d, want %d", got.Total, want.Total)
	}

	// Detail page: lines, per-rate tax, totals, draft badge.
	r = b.get(r.location)
	contains(t, r, "Saved.", "Draft invoice", "status-draft", "Website redesign", "7.5 hrs", "$120.00",
		"Discount (10%)", "−$492.50", "Tax 13%", "$573.30", "$5,005.80", "Thank you!")
	notContains(t, r, "Tax 0%", "Balance")

	// Edit: the form shows the saved values; change client → CAD and Net 15 due date.
	r = b.get(fmt.Sprintf("/invoices/%d/edit", id))
	contains(t, r, `value="Website redesign"`, `value="4000.00"`, `value="7.5"`, `value="10"`, "$5,005.80")
	v = invoiceValues(harbor.ID, "2026-03-10", "", "rate|Support|2.125|hrs|85|0")
	expect(t, b.post(fmt.Sprintf("/invoices/%d", id), v), 303, fmt.Sprintf("/invoices/%d?done=saved", id))
	inv, _ = e.db.GetInvoice(ctx, id)
	if inv.ClientID != harbor.ID || inv.Currency != "CAD" || inv.DueDate.String() != "2026-03-25" || len(inv.Lines) != 1 || inv.Lines[0].Amount != 18063 {
		t.Errorf("after edit: %+v", inv)
	}
	contains(t, b.get(fmt.Sprintf("/invoices/%d", id)), "$180.63", "Harbor Cafe", "CAD")

	// A fixed line ignores a quantity typed into it (no JS hides it).
	v = invoiceValues(lake.ID, "2026-03-10", "2026-04-30", "fixed|Fee|7|hrs|100|0")
	r = b.post("/invoices", v)
	inv, _ = e.db.GetInvoice(ctx, idFrom(t, r.location, "/invoices/", "?done=saved"))
	if inv.Lines[0].QuantityMilli != 1000 || inv.Lines[0].Unit != "" || inv.Lines[0].Amount != 10000 || inv.DueDate.String() != "2026-04-30" {
		t.Errorf("fixed line: %+v due %s", inv.Lines[0], inv.DueDate)
	}
}

func TestInvoiceFormValidation(t *testing.T) {
	e, b := signedIn(t)
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})

	v := invoiceValues(lake.ID, "2026-02-30", "soon",
		"rate|Support|7.5555|hrs|120|13",
		"rate||1|hrs|10|0",
		"fixed|Fee|||abc|200")
	v.Set("discount_kind", "percent")
	v.Set("discount_value", "110")
	r := b.post("/invoices", v)
	expect(t, r, 422, "")
	contains(t, r, "Nothing was saved", "issue date as YYYY-MM-DD", "due date as YYYY-MM-DD",
		"Enter a quantity", "Describe this line", "Enter an amount", "0–100%", "percentage from 0 to 100",
		`value="7.5555"`, `value="abc"`, "data-unsaved")

	// Due before issue; no client; archived client.
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "2026-03-09", "fixed|Fee|||1|0"))
	contains(t, r, "can&#39;t be before the issue date")
	r = b.post("/invoices", invoiceValues(0, "2026-03-10", "", "fixed|Fee|||1|0"))
	contains(t, r, "Choose a client.")
	gone := newClient(t, e, store.Client{Name: "Old Client"})
	e.db.SetClientArchived(context.Background(), gone.ID, true, e.clock.Now())
	r = b.post("/invoices", invoiceValues(gone.ID, "2026-03-10", "", "fixed|Fee|||1|0"))
	contains(t, r, "That client is archived")
	notContains(t, b.get("/invoices/new"), "Old Client")

	// "Add 5 more rows" re-shows the form without saving.
	v = invoiceValues(lake.ID, "2026-03-10", "", "fixed|Fee|||100|0")
	v.Set("action", "addrows")
	r = b.post("/invoices", v)
	expect(t, r, 200, "")
	if n := strings.Count(r.body, `name="line_desc"`); n != 1+5+1 {
		t.Errorf("%d rows after add rows, want 1 + 5 + template", n)
	}
	contains(t, r, `value="Fee"`, "$100.00", "data-unsaved")
	if rows, _ := e.db.ListInvoices(context.Background(), store.InvoiceFilter{}, e.today()); len(rows) != 0 {
		t.Errorf("add rows saved %d invoices", len(rows))
	}
}

func (e *env) today() date.Date { return date.Today(e.clock.Now(), time.UTC) }

func TestFinalizedInvoiceIsLocked(t *testing.T) {
	e, b := signedIn(t)
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "fixed|Fee|||100|0"))
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	if _, err := e.db.W.Exec(`UPDATE invoices SET number = 'INV-2026-001', finalized_at = '2026-03-10T00:00:00Z',
		subtotal_minor = 10000, discount_minor = 0, tax_minor = 0, total_minor = 10000 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}

	p := fmt.Sprintf("/invoices/%d", id)
	expect(t, b.post(p, invoiceValues(lake.ID, "2026-03-10", "", "fixed|Changed|||1|0")), 409, "")
	expect(t, b.post(p+"/delete", url.Values{}), 409, "")
	expect(t, b.get(p+"/edit"), 409, "")
	inv, _ := e.db.GetInvoice(context.Background(), id)
	if inv.Lines[0].Description != "Fee" {
		t.Error("finalized invoice changed")
	}
	r = b.get(p)
	contains(t, r, "INV-2026-001", "status-finalized", "Balance", "$100.00", "Duplicate")
	notContains(t, r, "/edit", "Delete this draft")
}

func TestDuplicateAndDelete(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	net15 := 15
	harbor := newClient(t, e, store.Client{Name: "Harbor Cafe", TermsDays: &net15})
	v := invoiceValues(harbor.ID, "2026-03-01", "", "rate|Support|3|hrs|100|13")
	v.Set("discount_kind", "fixed")
	v.Set("discount_value", "25")
	v.Set("terms", "1.5% monthly on late payments")
	r := b.post("/invoices", v)
	src := idFrom(t, r.location, "/invoices/", "?done=saved")

	// PRD I6: a new draft dated today, same client and lines.
	r = b.post(fmt.Sprintf("/invoices/%d/duplicate", src), url.Values{})
	expect(t, r, 303, "")
	dup := idFrom(t, r.location, "/invoices/", "/edit?done=duplicated")
	if dup == src {
		t.Fatal("same id")
	}
	contains(t, b.get(r.location), "Copied into a new draft", `value="Support"`)
	inv, _ := e.db.GetInvoice(ctx, dup)
	if inv.IssueDate.String() != "2026-12-15" || inv.DueDate.String() != "2026-12-30" || inv.ClientID != harbor.ID ||
		len(inv.Lines) != 1 || inv.Discount.Value != 2500 || inv.Terms != "1.5% monthly on late payments" {
		t.Errorf("duplicate: %+v", inv)
	}

	// Delete the duplicate: gone, and the original stays.
	expect(t, b.post(fmt.Sprintf("/invoices/%d/delete", dup), url.Values{}), 303, "/invoices?done=deleted")
	expect(t, b.get(fmt.Sprintf("/invoices/%d", dup)), 404, "")
	expect(t, b.get(fmt.Sprintf("/invoices/%d", src)), 200, "")
	contains(t, b.get("/invoices?done=deleted"), "Draft deleted.")

	for _, p := range []string{"/invoices/999", "/invoices/abc", "/invoices/999/edit"} {
		expect(t, b.get(p), 404, "")
	}
	expect(t, b.post("/invoices/999/delete", url.Values{}), 404, "")
	expect(t, b.post("/invoices/999/duplicate", url.Values{}), 404, "")
}

func TestInvoiceListAndClientPage(t *testing.T) {
	e, b := signedIn(t)
	contains(t, b.get("/invoices"), "No invoices yet")
	harbor := newClient(t, e, store.Client{Name: "Harbor Cafe"})
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})

	mk := func(c int64, issue, price string) int64 {
		r := b.post("/invoices", invoiceValues(c, issue, "", "fixed|Work|||"+price+"|0"))
		return idFrom(t, r.location, "/invoices/", "?done=saved")
	}
	a := mk(harbor.ID, "2026-03-01", "1000")
	bID := mk(lake.ID, "2026-03-10", "5005.80")
	mk(harbor.ID, "2026-12-01", "250")
	// Finalize and send b, record part of a payment on it.
	if _, err := e.db.W.Exec(`UPDATE invoices SET number = 'INV-2026-004', finalized_at = '2026-03-10T00:00:00Z',
		sent_at = '2026-03-10T00:00:00Z', sent_method = 'manual',
		subtotal_minor = 500580, discount_minor = 0, tax_minor = 0, total_minor = 500580 WHERE id = ?`, bID); err != nil {
		t.Fatal(err)
	}
	e.db.W.Exec(`INSERT INTO payments (invoice_id, paid_on, amount_minor, created_at) VALUES (?, '2026-04-01', 100000, '2026-04-01T00:00:00Z')`, bID)

	r := b.get("/invoices")
	contains(t, r, "3 invoices", "INV-2026-004", "Lakeside Clinic", "$5,005.80", "$4,005.80", "partially paid", "status-overdue")

	// Filters live in the URL and combine.
	r = b.get(fmt.Sprintf("/invoices?status=draft&client=%d&sort=oldest", harbor.ID))
	contains(t, r, "2 invoices", `<option value="draft" selected>`, "Clear")
	if strings.Index(r.body, "2026-03-01") > strings.Index(r.body, "2026-12-01") {
		t.Error("oldest sort not applied")
	}
	contains(t, b.get("/invoices?status=overdue"), "1 invoice<", "INV-2026-004")
	contains(t, b.get("/invoices?q=lakeside"), "1 invoice<")
	r = b.get("/invoices?from=2026-03-05&to=2026-03-31")
	contains(t, r, "1 invoice<", "INV-2026-004")
	r = b.get("/invoices?from=March")
	contains(t, r, "Use YYYY-MM-DD.")
	contains(t, b.get("/invoices?q=nothing"), "No invoices match these filters")

	// PRD C2: the client page lists their invoices and what they owe.
	r = b.get(fmt.Sprintf("/clients/%d", lake.ID))
	contains(t, r, "INV-2026-004", "Outstanding: <strong>$4,005.80</strong>", fmt.Sprintf("/invoices/new?client=%d", lake.ID))
	r = b.get(fmt.Sprintf("/clients/%d", harbor.ID))
	contains(t, r, fmt.Sprintf("/invoices/%d", a))
	notContains(t, r, "Outstanding", "INV-2026-004")
}

func TestStaticScripts(t *testing.T) {
	e, b := signedIn(t)
	newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	r := b.get("/invoices/new")
	contains(t, r, `src="/static/calc.js?v=`, `src="/static/app.js?v=`)
	notContains(t, r, "<script>")     // no inline scripts: CSP allows 'self' only
	notContains(t, r, "data-unsaved") // a fresh form has nothing to lose
	if js := b.get("/static/app.js"); !strings.Contains(js.body, "beforeunload") {
		t.Error("app.js doesn't warn about unsaved changes")
	}
	for _, f := range []string{"/static/calc.js", "/static/app.js"} {
		if r := b.get(f); r.status != 200 || !strings.Contains(r.header.Get("Content-Type"), "javascript") {
			t.Errorf("%s: %d %q", f, r.status, r.header.Get("Content-Type"))
		}
	}
}
