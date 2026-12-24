package export

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/store"
)

func day_(s string) date.Date {
	d, err := date.Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

func at(s string) *time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &t
}

var update = flag.Bool("update", false, "rewrite the golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	if *update {
		if err := os.WriteFile("testdata/"+name, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", name, got, want)
	}
}

var toronto, _ = time.LoadLocation("America/Toronto")

// The PRD D3 example: invoices.csv for March 2026 as of 2026-04-20.
func TestInvoicesPRD(t *testing.T) {
	rows := []store.InvoiceRow{
		{Invoice: store.Invoice{Number: "INV-2026-003", ClientName: "Harbor Cafe", Currency: "USD",
			IssueDate: day_("2026-03-01"), DueDate: day_("2026-03-31"), SentAt: at("2026-03-01T20:00:00Z"), Paid: 100000,
			Frozen: &invoice.Totals{Subtotal: 100000, Total: 100000}}, Status: invoice.StatusPaid},
		{Invoice: store.Invoice{ClientName: "Draft Co", Currency: "USD", IssueDate: day_("2026-03-05")}, Status: invoice.StatusDraft},
		{Invoice: store.Invoice{Number: "INV-2026-004", ClientName: "Lakeside Clinic", Currency: "USD",
			PONumber: "PO-4471", ProjectName: "=Clinic, phase 2",
			IssueDate: day_("2026-03-10"), DueDate: day_("2026-04-09"), SentAt: at("2026-03-10T15:00:00Z"),
			Frozen: &invoice.Totals{Subtotal: 492500, Discount: 49250, Tax: 57330, Total: 500580}}, Status: invoice.StatusSent},
	}
	var b bytes.Buffer
	if err := Invoices(&b, rows, toronto); err != nil {
		t.Fatal(err)
	}
	golden(t, "invoices.csv", b.Bytes())
}

func TestPaymentsPRD(t *testing.T) {
	rows := []store.PaymentRecord{
		{Payment: store.Payment{PaidOn: day_("2026-04-05"), Amount: 40000, Method: "e-transfer"}, Number: "INV-2026-003", Client: "Harbor Cafe", Currency: "USD"},
		{Payment: store.Payment{PaidOn: day_("2026-04-20"), Amount: 60000, Method: "e-transfer"}, Number: "INV-2026-003", Client: "Harbor Cafe", Currency: "USD"},
	}
	var b bytes.Buffer
	if err := Payments(&b, rows); err != nil {
		t.Fatal(err)
	}
	golden(t, "payments.csv", b.Bytes())
}

func TestInvoicesEdges(t *testing.T) {
	rows := []store.InvoiceRow{
		// Void, with a reason that needs quoting and a sent time late in the
		// evening locally (the next day in UTC).
		{Invoice: store.Invoice{Number: "INV-2026-005", ClientName: "=HYPERLINK(\"x\")", Currency: "JPY",
			IssueDate: day_("2026-03-01"), DueDate: day_("2026-03-31"), SentAt: at("2026-03-02T03:30:00Z"),
			VoidedAt: at("2026-03-05T12:00:00Z"), VoidReason: "Wrong client, \"reissued\"\nas INV-2026-006",
			Frozen: &invoice.Totals{Subtotal: 1234567, Total: 1234567}}, Status: invoice.StatusVoid},
		// Overpaid, partially paid labels.
		{Invoice: store.Invoice{Number: "A-1", ClientName: "-5 Ltd", Currency: "EUR", IssueDate: day_("2026-03-01"),
			DueDate: day_("2026-03-31"), Paid: 105000, Frozen: &invoice.Totals{Subtotal: 100000, Total: 100000}}, Status: invoice.StatusPaid},
		{Invoice: store.Invoice{Number: "A-2", ClientName: "@home", Currency: "EUR", IssueDate: day_("2026-03-01"),
			DueDate: day_("2026-03-31"), Paid: 100, Frozen: &invoice.Totals{Subtotal: 1000, Total: 1000}}, Status: invoice.StatusPartiallyPaid},
	}
	var b bytes.Buffer
	if err := Invoices(&b, rows, toronto); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(b.String(), "\uFEFF") {
		t.Error("no BOM")
	}
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(b.String(), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	v := recs[1]
	if v[1] != "void" || v[2] != `'=HYPERLINK("x")` || v[5] != "2026-03-01" || v[7] != "1234567" ||
		v[13] != "2026-03-05" || v[14] != "Wrong client, \"reissued\"\nas INV-2026-006" {
		t.Errorf("void row = %q", v)
	}
	if v := recs[2]; v[2] != "'-5 Ltd" || v[12] != "-50.00" {
		t.Errorf("overpaid row = %q", v)
	}
	if v := recs[3]; v[1] != "partially paid" || v[2] != "'@home" || v[12] != "9.00" {
		t.Errorf("partial row = %q", v)
	}

}

func ptrInt(n int) *int { return &n }

func TestClients(t *testing.T) {
	created := *at("2026-01-02T04:00:00Z") // still 2026-01-01 in Toronto
	rows := []store.Client{
		{Name: "Harbor Cafe", Code: "HC", ContactName: "Dana", Emails: []string{"ap@harbor.example", "dana@harbor.example"},
			BillingAddress: "1 Dock St\nHalifax", TaxID: "123 RT", DefaultPO: "PO-1", Notes: "Pays by e-transfer",
			CreatedAt: created},
		{Name: "Lakeside Clinic", Currency: "EUR", TermsDays: ptrInt(15), ArchivedAt: at("2026-06-30T16:00:00Z"),
			CreatedAt: created, Notes: "=SUM(A1)"},
	}
	var b bytes.Buffer
	if err := Clients(&b, rows, "CAD", 30, toronto); err != nil {
		t.Fatal(err)
	}
	golden(t, "clients.csv", b.Bytes())
}

func TestProjects(t *testing.T) {
	created := *at("2026-02-01T15:00:00Z")
	clients := map[int64]store.Client{1: {Name: "Harbor Cafe", Code: "HC"}, 2: {Name: "Lakeside Clinic"}}
	rows := []store.Project{
		{ClientID: 1, Name: "Website", Code: "WEB", DefaultPO: "PO-77", CreatedAt: created},
		{ClientID: 1, Name: "Menu boards", CreatedAt: created, ArchivedAt: at("2026-05-01T15:00:00Z")},
		{ClientID: 2, Name: "Clinic, phase 2", Code: "P2", CreatedAt: created},
	}
	var b bytes.Buffer
	if err := Projects(&b, rows, clients, toronto); err != nil {
		t.Fatal(err)
	}
	golden(t, "projects.csv", b.Bytes())
}

func TestLines(t *testing.T) {
	rows := []store.InvoiceRow{
		{Invoice: store.Invoice{ID: 4, Number: "INV-2026-004", ClientName: "Lakeside Clinic", ProjectName: "Clinic, phase 2",
			Currency: "USD", IssueDate: day_("2026-03-10"), Frozen: &invoice.Totals{}}, Status: invoice.StatusSent},
		{Invoice: store.Invoice{ID: 5, ClientName: "Draft Co", Currency: "USD", IssueDate: day_("2026-03-11")}, Status: invoice.StatusDraft},
		{Invoice: store.Invoice{ID: 6, Number: "INV-2026-006", ClientName: "Tokyo KK", Currency: "JPY",
			IssueDate: day_("2026-03-12"), Frozen: &invoice.Totals{}}, Status: invoice.StatusVoid},
	}
	lines := map[int64][]store.Line{
		4: {
			{Description: "Design\nround 2", Kind: invoice.Rate, QuantityMilli: 12500, Unit: "hours", UnitPrice: 12000, TaxBP: 1300, Amount: 150000},
			{Description: "Hosting", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 2500, TaxBP: 825, Amount: 2500},
			{Description: "-Credit", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: -5000, Amount: -5000},
			{Description: "Thousand units", Kind: invoice.Rate, QuantityMilli: 1234567, UnitPrice: 1, Amount: 1235},
		},
		5: {{Description: "Not exported", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 100, Amount: 100}},
		6: {{Description: "Consulting", Kind: invoice.Rate, QuantityMilli: 1000, UnitPrice: 50000, Amount: 50000}},
	}
	var b bytes.Buffer
	if err := Lines(&b, rows, lines); err != nil {
		t.Fatal(err)
	}
	golden(t, "invoice_lines.csv", b.Bytes())
}

func TestZip(t *testing.T) {
	var b bytes.Buffer
	files := map[string][]byte{"payments": []byte("p"), "clients": []byte("c"), "invoices": []byte("i"),
		"projects": []byte("pr"), "invoice_lines": []byte("l")}
	if err := Zip(&b, files, *at("2026-04-01T12:00:00Z")); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Name == "projects.csv" {
			rc, _ := f.Open()
			got, _ := io.ReadAll(rc)
			rc.Close()
			if string(got) != "pr" {
				t.Errorf("projects.csv = %q", got)
			}
		}
	}
	if strings.Join(names, " ") != "clients.csv projects.csv invoices.csv invoice_lines.csv payments.csv README.txt" {
		t.Errorf("files %q", names)
	}
	for _, tb := range Tables {
		if !IsTable(tb.Name) {
			t.Errorf("IsTable(%q) false", tb.Name)
		}
	}
	if IsTable("users") || IsTable("") {
		t.Error("IsTable accepts other names")
	}
}
