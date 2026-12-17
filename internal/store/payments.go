package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// Payment is money received against an invoice (PRD P1).
type Payment struct {
	ID        int64
	InvoiceID int64
	PaidOn    date.Date
	Amount    money.Minor
	Method    string
	Note      string
	CreatedAt time.Time
}

// AddPayment records a payment on a finalized, non-void invoice. Payments
// may come before the invoice is sent, and may exceed the balance (the web
// layer warns first). It returns the new payment's ID.
func (db *DB) AddPayment(ctx context.Context, p Payment, now time.Time) (int64, error) {
	if p.Amount <= 0 {
		return 0, errors.New("a payment must be more than zero")
	}
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := payable(ctx, tx, p.InvoiceID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO payments (invoice_id, paid_on, amount_minor, method, note, created_at)
VALUES (?, ?, ?, ?, ?, ?)`, p.InvoiceID, p.PaidOn.String(), int64(p.Amount), p.Method, p.Note, ts(now))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE invoices SET updated_at = ? WHERE id = ?", ts(now), p.InvoiceID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// payable refuses drafts and void invoices.
func payable(ctx context.Context, q querier, invoiceID int64) error {
	var finalized, voided sql.NullString
	err := q.QueryRowContext(ctx, "SELECT finalized_at, voided_at FROM invoices WHERE id = ?", invoiceID).Scan(&finalized, &voided)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case !finalized.Valid:
		return ErrIsDraft
	case voided.Valid:
		return ErrVoided
	}
	return nil
}

// DeletePayment removes a payment (one entered by mistake) and returns the
// invoice it belonged to.
func (db *DB) DeletePayment(ctx context.Context, id int64, now time.Time) (int64, error) {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var invoiceID int64
	err = tx.QueryRowContext(ctx, "SELECT invoice_id FROM payments WHERE id = ?", id).Scan(&invoiceID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM payments WHERE id = ?", id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE invoices SET updated_at = ? WHERE id = ?", ts(now), invoiceID); err != nil {
		return 0, err
	}
	return invoiceID, tx.Commit()
}

// ListPayments returns an invoice's payments, oldest first.
func (db *DB) ListPayments(ctx context.Context, invoiceID int64) ([]Payment, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT id, invoice_id, paid_on, amount_minor, method, note, created_at
FROM payments WHERE invoice_id = ? ORDER BY paid_on, id`, invoiceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Payment
	for rows.Next() {
		var p Payment
		var paidOn, created string
		var amount int64
		if err := rows.Scan(&p.ID, &p.InvoiceID, &paidOn, &amount, &p.Method, &p.Note, &created); err != nil {
			return nil, err
		}
		p.Amount = money.Minor(amount)
		if p.PaidOn, err = date.Parse(paidOn); err != nil {
			return nil, err
		}
		if p.CreatedAt, err = parseTS(created); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PaymentMethods lists the methods used before, most used first.
func (db *DB) PaymentMethods(ctx context.Context) ([]string, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT min(method) FROM payments WHERE trim(method) <> ''
GROUP BY lower(method) ORDER BY count(*) DESC, lower(method) LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PaymentRecord is a payment with its invoice's number, client and
// currency, for the payments export.
type PaymentRecord struct {
	Payment
	Number   string
	ClientID int64
	Client   string
	Currency string
}

// ListPaymentRecords returns the payments dated from..to (either may be
// zero for open-ended), oldest first.
func (db *DB) ListPaymentRecords(ctx context.Context, from, to date.Date) ([]PaymentRecord, error) {
	q := `SELECT p.id, p.invoice_id, p.paid_on, p.amount_minor, p.method, p.note, p.created_at, i.number, c.id, c.name, i.currency
FROM payments p JOIN invoices i ON i.id = p.invoice_id JOIN clients c ON c.id = i.client_id WHERE 1=1`
	var args []any
	if !from.IsZero() {
		q += " AND p.paid_on >= ?"
		args = append(args, from.String())
	}
	if !to.IsZero() {
		q += " AND p.paid_on <= ?"
		args = append(args, to.String())
	}
	rows, err := db.R.QueryContext(ctx, q+" ORDER BY p.paid_on, p.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaymentRecord
	for rows.Next() {
		var r PaymentRecord
		var paidOn, created string
		var amount int64
		if err := rows.Scan(&r.ID, &r.InvoiceID, &paidOn, &amount, &r.Method, &r.Note, &created, &r.Number, &r.ClientID, &r.Client, &r.Currency); err != nil {
			return nil, err
		}
		r.Amount = money.Minor(amount)
		if r.PaidOn, err = date.Parse(paidOn); err != nil {
			return nil, err
		}
		if r.CreatedAt, err = parseTS(created); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- dashboard (PRD D1) ----------

// Totals are the dashboard figures in one currency.
type Totals struct {
	Currency    string
	Outstanding money.Minor // balance on finalized, sent and partially paid invoices
	Overdue     money.Minor // the part of Outstanding that is past due
	Paid30      money.Minor // payments dated in the last 30 days, today included
	PaidYear    money.Minor // payments dated this calendar year
}

func (t Totals) zero() bool {
	return t.Outstanding == 0 && t.Overdue == 0 && t.Paid30 == 0 && t.PaidYear == 0
}

// Event is one line of recent activity.
type Event struct {
	At        time.Time
	Kind      string // "finalized", "sent" or "payment"
	InvoiceID int64
	Number    string
	Client    string
	Amount    money.Minor // the payment, or the invoice total
	Currency  string
}

// Dashboard is everything on the dashboard.
type Dashboard struct {
	Totals  []Totals // the default currency first, then others by code; currencies with nothing to show are left out
	Recent  []Event  // newest first
	Overdue []InvoiceRow
	Any     bool // any invoice at all, drafts included
}

// RecentEvents is how many events the dashboard shows.
const RecentEvents = 10

// GetDashboard gathers the dashboard as of today. Totals are kept per
// currency, with no conversion; void invoices count for nothing.
func (db *DB) GetDashboard(ctx context.Context, today date.Date, defaultCurrency string) (Dashboard, error) {
	var d Dashboard
	totals := map[string]*Totals{defaultCurrency: {Currency: defaultCurrency}}
	get := func(code string) *Totals {
		if totals[code] == nil {
			totals[code] = &Totals{Currency: code}
		}
		return totals[code]
	}

	unpaid, err := db.ListInvoices(ctx, InvoiceFilter{Status: FilterUnpaid, Sort: "due"}, today)
	if err != nil {
		return d, err
	}
	for _, r := range unpaid {
		t := get(r.Currency)
		t.Outstanding += r.Balance()
		if r.Overdue {
			t.Overdue += r.Balance()
			d.Overdue = append(d.Overdue, r)
		}
	}

	// One pass over payments from whichever is earlier, 1 January or 30
	// days ago, up to today.
	since30, jan1 := today.AddDays(-29), date.New(today.Year(), time.January, 1)
	from := jan1
	if since30.Before(jan1) {
		from = since30
	}
	rows, err := db.R.QueryContext(ctx, `SELECT i.currency,
  coalesce(sum(CASE WHEN p.paid_on >= ? THEN p.amount_minor END), 0),
  coalesce(sum(CASE WHEN p.paid_on >= ? THEN p.amount_minor END), 0)
FROM payments p JOIN invoices i ON i.id = p.invoice_id
WHERE i.voided_at IS NULL AND p.paid_on >= ? AND p.paid_on <= ?
GROUP BY i.currency`, since30.String(), jan1.String(), from.String(), today.String())
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var code string
		var p30, year int64
		if err := rows.Scan(&code, &p30, &year); err != nil {
			rows.Close()
			return d, err
		}
		t := get(code)
		t.Paid30, t.PaidYear = money.Minor(p30), money.Minor(year)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}

	for code, t := range totals {
		if code == defaultCurrency || !t.zero() {
			d.Totals = append(d.Totals, *t)
		}
	}
	sort.Slice(d.Totals, func(i, j int) bool {
		a, b := d.Totals[i].Currency, d.Totals[j].Currency
		if (a == defaultCurrency) != (b == defaultCurrency) {
			return a == defaultCurrency
		}
		return a < b
	})

	if d.Recent, err = db.recentEvents(ctx); err != nil {
		return d, err
	}
	err = db.R.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM invoices)").Scan(&d.Any)
	return d, err
}

// recentEvents merges finalizing, sending and payments, newest first.
// Payments are ordered by when they were recorded.
func (db *DB) recentEvents(ctx context.Context) ([]Event, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT at, kind, id, number, client, amount, currency FROM (
  SELECT i.finalized_at AS at, 'finalized' AS kind, i.id, i.number, c.name AS client, i.total_minor AS amount, i.currency, 0 AS o
    FROM invoices i JOIN clients c ON c.id = i.client_id WHERE i.finalized_at IS NOT NULL
  UNION ALL
  SELECT i.sent_at, 'sent', i.id, i.number, c.name, i.total_minor, i.currency, 1
    FROM invoices i JOIN clients c ON c.id = i.client_id WHERE i.sent_at IS NOT NULL
  UNION ALL
  SELECT p.created_at, 'payment', i.id, i.number, c.name, p.amount_minor, i.currency, 2
    FROM payments p JOIN invoices i ON i.id = p.invoice_id JOIN clients c ON c.id = i.client_id
) ORDER BY at DESC, o DESC LIMIT ?`, RecentEvents)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var at string
		var amount int64
		if err := rows.Scan(&at, &e.Kind, &e.InvoiceID, &e.Number, &e.Client, &amount, &e.Currency); err != nil {
			return nil, err
		}
		e.Amount = money.Minor(amount)
		var err error
		if e.At, err = parseTS(at); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Outstanding sums what's owed on the given rows, per currency code
// (PRD C2). Only finalized, sent and partially paid invoices count.
func Outstanding(rows []InvoiceRow) map[string]money.Minor {
	owed := map[string]money.Minor{}
	for _, r := range rows {
		switch r.Status {
		case invoice.StatusFinalized, invoice.StatusSent, invoice.StatusPartiallyPaid:
			owed[r.Currency] += r.Balance()
		}
	}
	return owed
}
