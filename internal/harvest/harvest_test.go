package harvest

import (
	"os"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/api"
)

// The fixtures are made-up data in the exact format of Harvest's invoice
// report and line item report (issue #21).
func readFixtures(t *testing.T, names ...string) *Data {
	t.Helper()
	var files []File
	for _, n := range names {
		f, err := os.Open("testdata/" + n)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		files = append(files, File{Name: n, R: f})
	}
	d, err := Read(files)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func byNumber(d *Data) map[string]Invoice {
	m := map[string]Invoice{}
	for _, inv := range d.Invoices {
		m[inv.Number] = inv
	}
	return m
}

func TestRead(t *testing.T) {
	// Either order of files works.
	d := readFixtures(t, "line_item_report.csv", "invoice_report.csv")
	if !d.HasLines || len(d.Invoices) != 7 {
		t.Fatalf("HasLines %v, %d invoices", d.HasLines, len(d.Invoices))
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], `"XX-9"`) {
		t.Errorf("warnings %q", d.Warnings)
	}
	for i := 1; i < len(d.Invoices); i++ {
		if d.Invoices[i].IssueDate.Before(d.Invoices[i-1].IssueDate) {
			t.Errorf("not in issue date order at %d", i)
		}
	}
	m := byNumber(d)
	gx := m["GX-1"]
	if gx.Client != "Globex Corporation" || gx.PO != "PO-77" || gx.Amount != 350000 || gx.Paid != 348000 ||
		gx.Balance != 0 || gx.Currency.Code != "USD" || gx.ClientAddress != "1 Globex Way\nSpringfield" || gx.IssueDate.String() != "2024-02-05" ||
		gx.LastPayment.String() != "2024-02-27" || len(gx.Lines) != 2 {
		t.Errorf("GX-1: %+v", gx)
	}
	if l := gx.Lines[1]; l.Description != "02/12/2024 - Lodging / Travel: Conference\nHotel downtown" || l.UnitPrice != 333400 || l.Kind != "Product" {
		t.Errorf("multi-line description: %+v", l)
	}
	if nw := m["NW-1"]; nw.Balance != -20000 || nw.Paid != 1280000 {
		t.Errorf("NW-1 overpaid: %+v", nw)
	}
	if gx2 := m["GX-2"]; !gx2.LastPayment.IsZero() || gx2.Paid != 0 {
		t.Errorf("GX-2 unpaid: %+v", gx2)
	}

	// The invoice report alone; the line report alone; something else.
	if d := readFixtures(t, "invoice_report.csv"); d.HasLines || d.Invoices[0].Lines != nil {
		t.Error("report alone has lines")
	}
	if _, err := Read([]File{{Name: "lines.csv", R: strings.NewReader("Invoice ID,Client,Project,Item Description,Item Quantity,Item Unit Price,Item Amount,Currency\n")}}); err == nil ||
		!strings.Contains(err.Error(), "invoice report") {
		t.Errorf("line report alone: %v", err)
	}
	if _, err := Read([]File{{Name: "x.csv", R: strings.NewReader("a,b\n1,2\n")}}); err == nil || !strings.Contains(err.Error(), "x.csv isn't a Harvest") {
		t.Errorf("other CSV: %v", err)
	}
	bad := "\ufeffIssue Date,Last Payment Date,ID,PO Number,Client,Subject,Invoice Amount,Paid Amount,Balance,Subtotal,Discount,Tax,Tax2,Currency\n" +
		"2024-13-01,,B-1,,Acme,,1.0,0,1.0,1.0,0,0,0,USD\n" +
		"2024-01-01,,B-2,,Acme,,1.0,0,1.0,1.0,0,0,0,Pesos de Oro\n" +
		"2024-01-01,,B-2,,Acme,,1.0,0,1.0,1.0,0,0,0,USD\n" +
		"2024-01-01,,,,Acme,,1.0,0,1.0,1.0,0,0,0,USD\n"
	d2, err := Read([]File{{Name: "bad.csv", R: strings.NewReader(bad)}})
	if err != nil {
		t.Fatal(err)
	}
	m2 := byNumber(d2)
	if e := m2["B-1"].Err; e == nil || !strings.Contains(e.Error(), "bad.csv, row 2: issue date") {
		t.Errorf("bad date: %v", e)
	}
	if e := m2["B-2"].Err; e == nil || !strings.Contains(e.Error(), "more than once") {
		t.Errorf("duplicate: %v", e)
	}
	if len(d2.Warnings) != 1 || !strings.Contains(d2.Warnings[0], "no invoice number") {
		t.Errorf("warnings %q", d2.Warnings)
	}
}

func TestImport(t *testing.T) {
	m := byNumber(readFixtures(t, "invoice_report.csv", "line_item_report.csv"))

	// Overpaid: one payment of everything received.
	im, notes, err := m["NW-1"].Import("7", "Platform")
	if err != nil {
		t.Fatal(err)
	}
	if im.Number != "NW-1" || im.Client != "7" || im.Project != "Platform" || im.Currency != "USD" || im.Source != "harvest" ||
		im.ExpectedTotal != "12600.00" || *im.Notes != "Platform work January" || *im.PONumber != "" || im.IssueDate != "2024-02-01" {
		t.Errorf("NW-1: %+v", im)
	}
	if len(im.Lines) != 1 || im.Lines[0] != (api.LineInput{Description: "Engineering", Kind: "rate", Quantity: "42.0", UnitPrice: "300.00"}) {
		t.Errorf("NW-1 lines: %+v", im.Lines)
	}
	if len(im.Payments) != 1 || im.Payments[0].Amount != "12800.00" || im.Payments[0].PaidOn != "2024-03-01" || im.Payments[0].Method != "" {
		t.Errorf("NW-1 payments: %+v", im.Payments)
	}
	if len(notes) != 1 || notes[0] != "overpaid by 200.00" || m["NW-1"].Status() != "paid" {
		t.Errorf("NW-1 notes %q, status %s", notes, m["NW-1"].Status())
	}

	// Closed with money unpaid: a write-off payment for the rest.
	im, notes, _ = m["GX-1"].Import("Globex Corporation", "")
	if len(im.Payments) != 2 || im.Payments[0].Amount != "3480.00" || im.Payments[1].Amount != "20.00" ||
		im.Payments[1].Method != "Write-off" || im.Payments[1].PaidOn != "2024-02-27" {
		t.Errorf("GX-1 payments: %+v", im.Payments)
	}
	if *im.PONumber != "PO-77" || len(notes) != 1 || !strings.Contains(notes[0], "20.00 unpaid") || m["GX-1"].Status() != "paid" {
		t.Errorf("GX-1: po %q notes %q", *im.PONumber, notes)
	}
	// 0.83 × 200.00 = 166.00 stays a rate line.
	if l := im.Lines[0]; l.Kind != "rate" || l.Quantity != "0.83" || l.UnitPrice != "200.00" {
		t.Errorf("GX-1 line: %+v", l)
	}

	// A credit is a fixed line with Harvest's (negative) amount.
	im, _, _ = m["NW-2"].Import("Northwind Labs", "Platform")
	if l := im.Lines[1]; l != (api.LineInput{Description: "Overpayment from NW-1", Kind: "fixed", UnitPrice: "-200.00"}) {
		t.Errorf("credit line: %+v", l)
	}

	// Partly paid, and unpaid.
	if inv := m["NW-3"]; inv.Status() != "partially paid" {
		t.Errorf("NW-3 status %s", inv.Status())
	}
	im, _, _ = m["GX-2"].Import("Globex Corporation", "")
	if len(im.Payments) != 0 || m["GX-2"].Status() != "sent" {
		t.Errorf("GX-2: %+v", im.Payments)
	}

	// Refused: tax, credit notes, lines that don't add up.
	if _, _, err := m["IN-1"].Import("Initech", ""); err == nil || !strings.Contains(err.Error(), "discount or tax") {
		t.Errorf("tax: %v", err)
	}
	if _, _, err := m["IN-2"].Import("Initech", ""); err == nil || !strings.Contains(err.Error(), "credit note") {
		t.Errorf("credit note: %v", err)
	}
	broken := m["NW-3"]
	broken.Lines = append([]Line{}, broken.Lines...)
	broken.Lines[0].Amount = 100
	if _, _, err := broken.Import("x", ""); err == nil || !strings.Contains(err.Error(), "add up to 1.00 but its subtotal is 2000.00") {
		t.Errorf("mismatch: %v", err)
	}

	// Without the line report: one fixed line for the subtotal.
	m = byNumber(readFixtures(t, "invoice_report.csv"))
	im, notes, _ = m["NW-2"].Import("x", "")
	if len(im.Lines) != 1 || im.Lines[0] != (api.LineInput{Description: "February time and materials", Kind: "fixed", UnitPrice: "1350.00"}) ||
		len(notes) != 1 {
		t.Errorf("no lines: %+v %q", im.Lines, notes)
	}
	if im, _, _ = m["GX-2"].Import("x", ""); im.Lines[0].Description != "Invoice GX-2" {
		t.Errorf("no subject: %+v", im.Lines)
	}
}

func TestProjects(t *testing.T) {
	m := byNumber(readFixtures(t, "invoice_report.csv", "line_item_report.csv"))
	// NW-2's lines name Platform and Mobile app once each (and one has
	// none): the first wins, and the other is reported.
	p, others := m["NW-2"].Project()
	if p != "[PL] Platform" || len(others) != 1 || others[0] != "[MOB] Mobile app" {
		t.Errorf("NW-2 project %q, others %q", p, others)
	}
	if p, _ := m["IN-1"].Project(); p != "" {
		t.Errorf("IN-1 project %q", p)
	}
	for in, want := range map[string][2]string{
		"[AO] Alpha-Omega":            {"Alpha-Omega", "AO"},
		"[Citi] Supply Chain":         {"Supply Chain", "CITI"},
		"[A] Too short":               {"Too short", ""},
		"Security Strategy":           {"Security Strategy", ""},
		"  [x-y] Odd code ":           {"Odd code", ""},
		"[ABCDEFGHIJK] Too long code": {"Too long code", ""},
	} {
		if n, c := Project(in); n != want[0] || c != want[1] {
			t.Errorf("Project(%q) = %q, %q", in, n, c)
		}
	}
}

func TestClientCode(t *testing.T) {
	none := func(string) bool { return false }
	for _, c := range []struct {
		name    string
		numbers []string
		want    string
	}{
		{"Linux Foundation", []string{"LF-1", "LF-9-revised"}, "LF"},
		{"Northwind", []string{"nw7"}, "NW"},
		{"Mixed", []string{"AB-1", "CD-2"}, "MIXE"}, // no shared prefix, one word: its start
		{"Thin Ice Management", []string{"Thin Ice 1"}, "TIM"},
		{"Example Client", []string{"1", "2"}, "EC"},
		{"Contoso", nil, "CONT"},
		{"Ö", nil, "CL"},
	} {
		if got := ClientCode(c.name, c.numbers, none); got != c.want {
			t.Errorf("ClientCode(%q, %q) = %q, want %q", c.name, c.numbers, got, c.want)
		}
	}
	taken := map[string]bool{"LF": true, "LF2": true}
	if got := ClientCode("Linux Foundation", []string{"LF-1"}, func(c string) bool { return taken[c] }); got != "LF3" {
		t.Errorf("taken: %q", got)
	}
}
