// Package export writes the CSV files for an accountant (PRD D3, design
// §11): UTF-8 with a BOM, a header row, YYYY-MM-DD dates and plain decimal
// amounts, so spreadsheets read the amounts as numbers.
package export

import (
	"encoding/csv"
	"io"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

const bom = "\uFEFF"

// InvoiceHeader and PaymentHeader are the column names.
var (
	InvoiceHeader = []string{"number", "status", "client", "issue_date", "due_date", "sent_date", "currency",
		"subtotal", "discount", "tax", "total", "paid", "balance", "voided_date", "void_reason", "po_number", "project"}
	PaymentHeader = []string{"invoice_number", "client", "paid_on", "amount", "currency", "method", "note"}
)

// Invoices writes invoices.csv. Drafts are left out; status is as of now
// (overdue isn't a status, PRD D3). Timestamps become dates in loc.
func Invoices(w io.Writer, rows []store.InvoiceRow, loc *time.Location) error {
	cw, err := start(w, InvoiceHeader)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Status == invoice.StatusDraft || r.Frozen == nil {
			continue
		}
		cur := currency(r.Currency)
		t := r.Frozen
		rec := []string{
			text(r.Number), r.Status.Label(), text(r.ClientName), r.IssueDate.String(), r.DueDate.String(),
			day(r.SentAt, loc), r.Currency,
			amount(t.Subtotal, cur), amount(t.Discount, cur), amount(t.Tax, cur), amount(t.Total, cur),
			amount(r.Paid, cur), amount(t.Total-r.Paid, cur),
			day(r.VoidedAt, loc), text(r.VoidReason), text(r.PONumber), text(r.ProjectName),
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Payments writes payments.csv.
func Payments(w io.Writer, rows []store.PaymentRecord) error {
	cw, err := start(w, PaymentHeader)
	if err != nil {
		return err
	}
	for _, p := range rows {
		rec := []string{text(p.Number), text(p.Client), p.PaidOn.String(), amount(p.Amount, currency(p.Currency)),
			p.Currency, text(p.Method), text(p.Note)}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func start(w io.Writer, header []string) (*csv.Writer, error) {
	if _, err := io.WriteString(w, bom); err != nil {
		return nil, err
	}
	cw := csv.NewWriter(w)
	cw.UseCRLF = true // RFC 4180; what Excel expects
	return cw, cw.Write(header)
}

func currency(code string) money.Currency {
	c, ok := money.Lookup(code)
	if !ok {
		c = money.Currency{Code: code, Exponent: 2}
	}
	return c
}

// amount is a plain decimal: no symbol, no thousands separator.
func amount(m money.Minor, c money.Currency) string { return money.Plain(m, c) }

func day(t *time.Time, loc *time.Location) string {
	if t == nil {
		return ""
	}
	return date.Today(*t, loc).String()
}

// text guards free text against formula injection: a spreadsheet would run
// a cell starting with = + - @ (or a tab/CR) as a formula, so such a value
// gets a leading apostrophe, which spreadsheets show as plain text.
func text(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
