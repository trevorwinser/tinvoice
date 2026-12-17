package export

import (
	"bytes"
	"encoding/csv"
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

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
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
