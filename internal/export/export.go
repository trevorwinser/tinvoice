// Package export writes the CSV files for an accountant, or for moving to
// another app (PRD D3, issue #21, design §11): one file per table, UTF-8
// with a BOM, a header row, YYYY-MM-DD dates and plain decimal amounts, so
// spreadsheets read the amounts as numbers. Rows refer to each other by
// names, codes and invoice numbers, never by database ids.
package export

import (
	"archive/zip"
	"encoding/csv"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

const bom = "\uFEFF"

// The column names of each file.
var (
	InvoiceHeader = []string{"number", "status", "client", "issue_date", "due_date", "sent_date", "currency",
		"subtotal", "discount", "tax", "total", "paid", "balance", "voided_date", "void_reason", "po_number", "project"}
	PaymentHeader = []string{"invoice_number", "client", "paid_on", "amount", "currency", "method", "note"}
	ClientHeader  = []string{"name", "code", "contact_name", "emails", "billing_address", "tax_id", "currency",
		"terms_days", "default_po", "notes", "archived_date", "created_date"}
	ProjectHeader = []string{"client", "client_code", "name", "code", "default_po", "archived_date", "created_date"}
	LineHeader    = []string{"invoice_number", "client", "project", "issue_date", "currency", "line", "description",
		"kind", "quantity", "unit", "unit_price", "tax_rate", "amount"}
)

// Tables are the files, in the order the zip of everything lists them.
// Dated says whether a from/to range applies, and to which date.
var Tables = []struct {
	Name, Dated string
}{
	{"clients", ""},
	{"projects", ""},
	{"invoices", "issue date"},
	{"invoice_lines", "the invoice's issue date"},
	{"payments", "date paid"},
}

// IsTable reports whether name is one of Tables.
func IsTable(name string) bool {
	for _, t := range Tables {
		if t.Name == name {
			return true
		}
	}
	return false
}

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

// Clients writes clients.csv. A client without its own currency or terms
// gets the defaults, so every row is complete. Emails are separated by
// "; ".
func Clients(w io.Writer, rows []store.Client, defaultCurrency string, defaultTerms int, loc *time.Location) error {
	cw, err := start(w, ClientHeader)
	if err != nil {
		return err
	}
	for _, c := range rows {
		cur, terms := c.Currency, defaultTerms
		if cur == "" {
			cur = defaultCurrency
		}
		if c.TermsDays != nil {
			terms = *c.TermsDays
		}
		rec := []string{text(c.Name), text(c.Code), text(c.ContactName), text(strings.Join(c.Emails, "; ")),
			text(c.BillingAddress), text(c.TaxID), cur, strconv.Itoa(terms), text(c.DefaultPO), text(c.Notes),
			day(c.ArchivedAt, loc), day(&c.CreatedAt, loc)}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Projects writes projects.csv. clients gives each project's client.
func Projects(w io.Writer, rows []store.Project, clients map[int64]store.Client, loc *time.Location) error {
	cw, err := start(w, ProjectHeader)
	if err != nil {
		return err
	}
	for _, p := range rows {
		c := clients[p.ClientID]
		rec := []string{text(c.Name), text(c.Code), text(p.Name), text(p.Code), text(p.DefaultPO),
			day(p.ArchivedAt, loc), day(&p.CreatedAt, loc)}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Lines writes invoice_lines.csv: the lines of the invoices in rows, in
// order, numbered from 1. Drafts are left out, as in invoices.csv. A rate
// line's quantity is a plain decimal ("2.5"); a fixed line has quantity 1
// and its amount as the unit price. tax_rate is a percentage ("13").
func Lines(w io.Writer, rows []store.InvoiceRow, lines map[int64][]store.Line) error {
	cw, err := start(w, LineHeader)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Status == invoice.StatusDraft || r.Frozen == nil {
			continue
		}
		cur := currency(r.Currency)
		for i, l := range lines[r.ID] {
			rec := []string{text(r.Number), text(r.ClientName), text(r.ProjectName), r.IssueDate.String(), r.Currency,
				strconv.Itoa(i + 1), text(l.Description), string(l.Kind), quantity(l.QuantityMilli), text(l.Unit),
				amount(l.UnitPrice, cur), money.PercentInput(l.TaxBP), amount(l.Amount, cur)}
			if err := cw.Write(rec); err != nil {
				return err
			}
		}
	}
	cw.Flush()
	return cw.Error()
}

// Zip writes a zip with one CSV per table. files maps a table's name to
// its content; they're written in the order of Tables, then README.txt.
func Zip(w io.Writer, files map[string][]byte, modified time.Time) error {
	zw := zip.NewWriter(w)
	add := func(name string, b []byte) error {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified})
		if err != nil {
			return err
		}
		_, err = f.Write(b)
		return err
	}
	for _, t := range Tables {
		if b, ok := files[t.Name]; ok {
			if err := add(t.Name+".csv", b); err != nil {
				return err
			}
		}
	}
	if err := add("README.txt", []byte(readme)); err != nil {
		return err
	}
	return zw.Close()
}

const readme = `tinvoice export
===============

One CSV file per table, UTF-8, comma-separated, with a header row. Dates
are YYYY-MM-DD; amounts are plain decimals in the invoice's currency, with
no symbol or thousands separator. Draft invoices are left out.

The files refer to each other by name, not by id:

  clients.csv        one row per client; "code" is the short code used in
                     invoice numbers
  projects.csv       "client" is the client's name (client_code its code)
  invoices.csv       "number" is the invoice number; "client" and "project"
                     are names
  invoice_lines.csv  "invoice_number" matches invoices.csv; "line" is the
                     line's position on the invoice, from 1
  payments.csv       "invoice_number" matches invoices.csv

Text that a spreadsheet would run as a formula (starting with = + - or @)
has a leading apostrophe.
`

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

// quantity writes thousandths as a plain decimal: 2500 → "2.5", 1000 → "1".
func quantity(milli int64) string {
	s := money.Plain(money.Minor(milli), money.Currency{Exponent: 3})
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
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
