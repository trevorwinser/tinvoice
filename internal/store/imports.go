package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/fsutil"
)

// ErrNumberExists means an imported invoice's number is already on an
// invoice. Importers treat it as "already imported" and skip it.
var ErrNumberExists = errors.New("an invoice with this number already exists")

// MaxNumberLen bounds an imported invoice number.
const MaxNumberLen = 100

// Import is an invoice from another system (issue #21): issued, with its
// original number and dates, and possibly paid or void.
type Import struct {
	Draft
	Number     string
	Sent       bool   // it was sent; status follows from the payments
	VoidReason string // "" unless it was voided
	Source     string // where it came from, e.g. "harvest"
	Payments   []Payment
}

// ImportInvoice stores an issued invoice as it was in another system: its
// number as given (the numbering sequences don't move), its totals frozen,
// the snapshot taken from today's details, and a PDF rendered from it, all
// or nothing. Imported invoices are marked as sent on their issue date.
func (db *DB) ImportInvoice(ctx context.Context, im Import, now time.Time, pdfDir string, render RenderFunc) (Invoice, error) {
	im.Number = strings.TrimSpace(im.Number)
	switch {
	case im.Number == "":
		return Invoice{}, errors.New("an imported invoice needs its number")
	case len([]rune(im.Number)) > MaxNumberLen:
		return Invoice{}, fmt.Errorf("an invoice number can have at most %d characters", MaxNumberLen)
	case strings.ContainsAny(im.Number, "\r\n\t"):
		return Invoice{}, errors.New("an invoice number can't contain line breaks or tabs")
	case len(im.Lines) == 0:
		return Invoice{}, ErrNoLines
	case im.VoidReason != "" && len(im.Payments) > 0:
		return Invoice{}, ErrHasPayments
	}
	for _, p := range im.Payments {
		if p.Amount <= 0 {
			return Invoice{}, errors.New("a payment must be more than zero")
		}
	}
	if err := im.prepare(); err != nil {
		return Invoice{}, err
	}

	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, err
	}
	defer tx.Rollback()

	if used, err := numberUsed(ctx, tx, im.Number); err != nil {
		return Invoice{}, err
	} else if used {
		return Invoice{}, ErrNumberExists
	}
	if err := checkProject(ctx, tx, im.Draft); err != nil {
		return Invoice{}, err
	}
	inv := Invoice{Lines: im.Lines, Discount: im.Discount}
	totals, err := inv.Totals()
	if err != nil {
		return Invoice{}, err
	}
	if totals.Total < 0 {
		return Invoice{}, ErrNegativeTotal
	}
	settings, err := getSettings(ctx, tx)
	if err != nil {
		return Invoice{}, err
	}
	client, err := getClient(ctx, tx, im.ClientID)
	if err != nil {
		return Invoice{}, fmt.Errorf("client %d: %w", im.ClientID, err)
	}
	var project Project
	if im.ProjectID != 0 {
		if project, err = getProject(ctx, tx, im.ProjectID); err != nil {
			return Invoice{}, fmt.Errorf("project %d: %w", im.ProjectID, err)
		}
	}
	snapJSON, err := json.Marshal(SnapshotOf(settings, client, project.Name, totals))
	if err != nil {
		return Invoice{}, err
	}

	// It was issued, and sent, on its issue date (noon UTC, so the date
	// reads the same in every time zone).
	issued := ts(noon(im.IssueDate))
	var sentAt, sentMethod, voidedAt any
	if im.Sent {
		sentAt, sentMethod = issued, "manual"
	}
	if im.VoidReason != "" {
		voidedAt = issued
	}
	pdfName, err := freePDFName(ctx, tx, pdfDir, im.Number)
	if err != nil {
		return Invoice{}, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO invoices
  (client_id, project_id, po_number, number, currency, issue_date, due_date, discount_kind, discount_value,
   notes, terms, subtotal_minor, discount_minor, tax_minor, total_minor, snapshot_json, pdf_path,
   finalized_at, sent_at, sent_method, voided_at, void_reason, imported_from, created_at, updated_at)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		im.ClientID, nullID(im.ProjectID), im.PONumber, im.Number, im.Currency, im.IssueDate.String(), im.DueDate.String(),
		string(im.Discount.Kind), im.Discount.Value, im.Notes, im.Terms,
		int64(totals.Subtotal), int64(totals.Discount), int64(totals.Tax), int64(totals.Total), string(snapJSON), pdfName,
		issued, sentAt, sentMethod, voidedAt, im.VoidReason, im.Source, ts(now), ts(now))
	if err != nil {
		return Invoice{}, fmt.Errorf("import invoice: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := insertLines(ctx, tx, id, im.Lines); err != nil {
		return Invoice{}, err
	}
	for _, p := range im.Payments {
		if _, err := tx.ExecContext(ctx, `INSERT INTO payments (invoice_id, paid_on, amount_minor, method, note, created_at)
VALUES (?, ?, ?, ?, ?, ?)`, id, p.PaidOn.String(), int64(p.Amount), p.Method, p.Note, ts(now)); err != nil {
			return Invoice{}, fmt.Errorf("payment: %w", err)
		}
	}

	inv, err = getInvoice(ctx, tx, id)
	if err != nil {
		return inv, err
	}
	pdf, err := render(inv)
	if err != nil {
		return inv, fmt.Errorf("render PDF: %w", err)
	}
	path := filepath.Join(pdfDir, pdfName)
	if err := fsutil.WriteFileAtomic(path, pdf); err != nil {
		return inv, fmt.Errorf("write PDF: %w", err)
	}
	if err := tx.Commit(); err != nil {
		os.Remove(path)
		return inv, err
	}
	return inv, nil
}

func noon(d date.Date) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 12, 0, 0, 0, time.UTC)
}

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// freePDFName is a file name for an imported invoice's PDF: its number
// made safe for a file name, with a suffix if that's taken, since two
// numbers can come out the same once made safe ("A/1" and "A_1").
func freePDFName(ctx context.Context, q querier, dir, number string) (string, error) {
	base := strings.Trim(unsafeFileChars.ReplaceAllString(number, "_"), "._")
	if base == "" {
		base = "invoice"
	}
	for i := 1; ; i++ {
		name := base + ".pdf"
		if i > 1 {
			name = fmt.Sprintf("%s-%d.pdf", base, i)
		}
		var n int
		if err := q.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE pdf_path = ?", name).Scan(&n); err != nil {
			return "", err
		}
		if _, err := os.Stat(filepath.Join(dir, name)); n == 0 && errors.Is(err, os.ErrNotExist) {
			return name, nil
		}
	}
}
