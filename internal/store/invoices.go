package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// ErrNotDraft is returned when a change is only allowed on drafts.
var ErrNotDraft = errors.New("only draft invoices can be changed")

// MaxLines bounds the lines on one invoice.
const MaxLines = 200

// Line is one stored invoice line.
type Line struct {
	Description   string
	Kind          invoice.LineKind
	QuantityMilli int64
	Unit          string
	UnitPrice     money.Minor
	TaxBP         int64
	Amount        money.Minor // computed on save
}

func (l Line) calc() invoice.Line {
	return invoice.Line{Kind: l.Kind, QuantityMilli: l.QuantityMilli, UnitPrice: l.UnitPrice, TaxBP: l.TaxBP}
}

// Draft is what a draft form saves.
type Draft struct {
	ClientID  int64
	ProjectID int64  // 0 for none; must belong to the client
	PONumber  string // as printed; starts from the client's or project's default
	Currency  string
	IssueDate date.Date
	DueDate   date.Date
	Discount  invoice.Discount
	Notes     string
	Terms     string
	Lines     []Line
}

// Invoice is a stored invoice with its client name, lines and amount paid.
type Invoice struct {
	ID          int64
	ClientID    int64
	ClientName  string
	ProjectID   int64  // 0 for none
	ProjectName string // as issued once finalized; the current name for drafts
	PONumber    string
	Number      string // "" while draft
	Currency    string
	IssueDate   date.Date
	DueDate     date.Date
	Discount    invoice.Discount
	Notes       string
	Terms       string
	Frozen      *invoice.Totals // totals frozen at finalize; nil for drafts
	FinalizedAt *time.Time
	SentAt      *time.Time
	VoidedAt    *time.Time
	VoidReason  string
	SentMethod  string // "checklist" or "manual" once sent
	// Send checklist (design §6): steps 1 and 2, with the recipients and
	// subject captured at step 2.
	PDFDownloadedAt *time.Time
	ComposeOpenedAt *time.Time
	SentTo          *Recipients
	SentSubject     string
	Snapshot        *Snapshot // business and client details as issued; nil for drafts
	PDFPath         string    // file name under the PDFs folder; "" for drafts
	ImportedFrom    string    // the system it was imported from, e.g. "harvest"; "" if made here
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Paid            money.Minor
	Lines           []Line // loaded by GetInvoice only
}

// Facts are the inputs to status, with total either frozen or computed.
func (inv Invoice) Facts(total money.Minor) invoice.Facts {
	return invoice.Facts{
		Finalized: inv.FinalizedAt != nil, Sent: inv.SentAt != nil, Voided: inv.VoidedAt != nil,
		Total: total, Paid: inv.Paid, Due: inv.DueDate,
	}
}

// Totals calculates the invoice's totals from its lines.
func (inv Invoice) Totals() (invoice.Totals, error) {
	lines := make([]invoice.Line, len(inv.Lines))
	for i, l := range inv.Lines {
		lines[i] = l.calc()
	}
	return invoice.Calculate(lines, inv.Discount)
}

// prepare checks a draft and computes its line amounts.
func (d *Draft) prepare() error {
	if len(d.Lines) > MaxLines {
		return fmt.Errorf("an invoice can have at most %d lines", MaxLines)
	}
	if d.DueDate.Before(d.IssueDate) {
		return errors.New("the due date is before the issue date")
	}
	if d.Discount.Kind == "" {
		d.Discount.Kind = invoice.NoDiscount
	}
	lines := make([]invoice.Line, len(d.Lines))
	for i := range d.Lines {
		if d.Lines[i].Kind == invoice.Fixed {
			d.Lines[i].QuantityMilli, d.Lines[i].Unit = 1000, ""
		}
		lines[i] = d.Lines[i].calc()
	}
	t, err := invoice.Calculate(lines, d.Discount)
	if err != nil {
		return err
	}
	for i := range d.Lines {
		d.Lines[i].Amount = t.LineAmounts[i]
	}
	return nil
}

// CreateDraft stores a new draft and returns its ID.
func (db *DB) CreateDraft(ctx context.Context, d Draft, now time.Time) (int64, error) {
	if err := d.prepare(); err != nil {
		return 0, err
	}
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := checkProject(ctx, tx, d); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO invoices
  (client_id, project_id, po_number, currency, issue_date, due_date, discount_kind, discount_value, notes, terms, created_at, updated_at)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ClientID, nullID(d.ProjectID), d.PONumber, d.Currency, d.IssueDate.String(), d.DueDate.String(),
		string(d.Discount.Kind), d.Discount.Value, d.Notes, d.Terms, ts(now), ts(now))
	if err != nil {
		return 0, fmt.Errorf("create draft: %w", err)
	}
	id, _ := res.LastInsertId()
	if err := insertLines(ctx, tx, id, d.Lines); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// UpdateDraft replaces a draft's fields and lines in one transaction.
func (db *DB) UpdateDraft(ctx context.Context, id int64, d Draft, now time.Time) error {
	if err := d.prepare(); err != nil {
		return err
	}
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkProject(ctx, tx, d); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE invoices SET
  client_id = ?, project_id = ?, po_number = ?, currency = ?, issue_date = ?, due_date = ?,
  discount_kind = ?, discount_value = ?, notes = ?, terms = ?, updated_at = ?
WHERE id = ? AND finalized_at IS NULL`,
		d.ClientID, nullID(d.ProjectID), d.PONumber, d.Currency, d.IssueDate.String(), d.DueDate.String(),
		string(d.Discount.Kind), d.Discount.Value, d.Notes, d.Terms, ts(now), id)
	if err != nil {
		return fmt.Errorf("update draft: %w", err)
	}
	if err := draftChanged(ctx, tx, res, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM invoice_lines WHERE invoice_id = ?", id); err != nil {
		return err
	}
	if err := insertLines(ctx, tx, id, d.Lines); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteDraft removes a draft and its lines. Finalized invoices are never
// deleted; they're voided instead (PRD P3).
func (db *DB) DeleteDraft(ctx context.Context, id int64) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "DELETE FROM invoices WHERE id = ? AND finalized_at IS NULL", id)
	if err != nil {
		return err
	}
	if err := draftChanged(ctx, tx, res, id); err != nil {
		return err
	}
	return tx.Commit()
}

// checkProject makes sure a draft's project belongs to its client.
func checkProject(ctx context.Context, tx *sql.Tx, d Draft) error {
	if d.ProjectID == 0 {
		return nil
	}
	var owner int64
	err := tx.QueryRowContext(ctx, "SELECT client_id FROM projects WHERE id = ?", d.ProjectID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || err == nil && owner != d.ClientID {
		return ErrProjectMismatch
	}
	return err
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// draftChanged turns "no row matched" into ErrNotFound or ErrNotDraft.
func draftChanged(ctx context.Context, tx *sql.Tx, res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE id = ?", id).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	return ErrNotDraft
}

func insertLines(ctx context.Context, tx *sql.Tx, invoiceID int64, lines []Line) error {
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO invoice_lines
  (invoice_id, position, description, kind, quantity_milli, unit, unit_price_minor, tax_bp, amount_minor)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, l := range lines {
		if _, err := stmt.ExecContext(ctx, invoiceID, i+1, l.Description, string(l.Kind), l.QuantityMilli,
			l.Unit, int64(l.UnitPrice), l.TaxBP, int64(l.Amount)); err != nil {
			return fmt.Errorf("line %d: %w", i+1, err)
		}
	}
	return nil
}

// ---------- reading ----------

// statusSQL derives status in SQL with exactly the rules of
// invoice.Facts.Status (design §5.2); TestStatusSQLMatchesGo holds them
// together. It expects columns i.* and paid in scope.
const statusSQL = `CASE
    WHEN i.voided_at IS NOT NULL THEN 'void'
    WHEN i.finalized_at IS NULL THEN 'draft'
    WHEN i.total_minor > 0 AND paid >= i.total_minor THEN 'paid'
    WHEN i.sent_at IS NULL THEN 'finalized'
    WHEN paid > 0 THEN 'partially_paid'
    ELSE 'sent'
  END`

// invoiceSelect is every invoice with its client name, amount paid and
// status, as a subquery to filter on.
const invoiceSelect = `SELECT * FROM (
  SELECT i.id, i.client_id, c.name AS client_name, coalesce(i.project_id, 0) AS project_id,
    coalesce(p.name, '') AS project_name, i.po_number, i.number, i.currency, i.issue_date, i.due_date,
    i.discount_kind, i.discount_value, i.notes, i.terms,
    i.subtotal_minor, i.discount_minor, i.tax_minor, i.total_minor,
    i.finalized_at, i.sent_at, i.voided_at, i.void_reason, i.sent_method, i.snapshot_json, i.pdf_path,
    i.pdf_downloaded_at, i.compose_opened_at, i.sent_to, i.sent_subject,
    i.created_at, i.updated_at, i.imported_from, paid, ` + statusSQL + ` AS status
  FROM (SELECT inv.*, (SELECT coalesce(sum(p.amount_minor), 0) FROM payments p WHERE p.invoice_id = inv.id) AS paid
        FROM invoices inv) i
  JOIN clients c ON c.id = i.client_id
  LEFT JOIN projects p ON p.id = i.project_id
) inv`

func scanInvoice(row interface{ Scan(...any) error }) (Invoice, string, error) {
	var inv Invoice
	var number sql.NullString
	var issue, due, kind, created, updated, status string
	var sub, disc, tax, total sql.NullInt64
	var fin, sent, void, method, snap, pdfPath, downloaded, composed, sentTo, subject sql.NullString
	var paid int64
	err := row.Scan(&inv.ID, &inv.ClientID, &inv.ClientName, &inv.ProjectID, &inv.ProjectName, &inv.PONumber,
		&number, &inv.Currency, &issue, &due,
		&kind, &inv.Discount.Value, &inv.Notes, &inv.Terms, &sub, &disc, &tax, &total,
		&fin, &sent, &void, &inv.VoidReason, &method, &snap, &pdfPath,
		&downloaded, &composed, &sentTo, &subject, &created, &updated, &inv.ImportedFrom, &paid, &status)
	if err != nil {
		return inv, "", err
	}
	inv.Number = number.String
	inv.SentMethod, inv.PDFPath, inv.SentSubject = method.String, pdfPath.String, subject.String
	if sentTo.Valid {
		inv.SentTo = new(Recipients)
		if err := json.Unmarshal([]byte(sentTo.String), inv.SentTo); err != nil {
			return inv, "", fmt.Errorf("invoice %d recipients: %w", inv.ID, err)
		}
	}
	inv.Discount.Kind = invoice.DiscountKind(kind)
	inv.Paid = money.Minor(paid)
	if inv.IssueDate, err = date.Parse(issue); err != nil {
		return inv, "", err
	}
	if inv.DueDate, err = date.Parse(due); err != nil {
		return inv, "", err
	}
	if total.Valid {
		inv.Frozen = &invoice.Totals{Subtotal: money.Minor(sub.Int64), Discount: money.Minor(disc.Int64),
			Tax: money.Minor(tax.Int64), Total: money.Minor(total.Int64)}
	}
	if snap.Valid {
		inv.Snapshot = new(Snapshot)
		if err := json.Unmarshal([]byte(snap.String), inv.Snapshot); err != nil {
			return inv, "", fmt.Errorf("invoice %d snapshot: %w", inv.ID, err)
		}
		if inv.Frozen != nil {
			inv.Frozen.TaxGroups = inv.Snapshot.TaxGroups
		}
		if inv.ProjectID != 0 && inv.Snapshot.Project != "" {
			inv.ProjectName = inv.Snapshot.Project // as issued
		}
	}
	for _, p := range []struct {
		s   sql.NullString
		dst **time.Time
	}{{fin, &inv.FinalizedAt}, {sent, &inv.SentAt}, {void, &inv.VoidedAt},
		{downloaded, &inv.PDFDownloadedAt}, {composed, &inv.ComposeOpenedAt}} {
		if p.s.Valid {
			t, err := parseTS(p.s.String)
			if err != nil {
				return inv, "", err
			}
			*p.dst = &t
		}
	}
	if inv.CreatedAt, err = parseTS(created); err != nil {
		return inv, "", err
	}
	inv.UpdatedAt, err = parseTS(updated)
	return inv, status, err
}

// GetInvoice loads one invoice with its lines.
func (db *DB) GetInvoice(ctx context.Context, id int64) (Invoice, error) {
	return getInvoice(ctx, db.R, id)
}

func getInvoice(ctx context.Context, q querier, id int64) (Invoice, error) {
	inv, _, err := scanInvoice(q.QueryRowContext(ctx, invoiceSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return inv, ErrNotFound
	}
	if err != nil {
		return inv, err
	}
	lines, err := getLines(ctx, q, []int64{id})
	inv.Lines = lines[id]
	return inv, err
}

func getLines(ctx context.Context, q querier, ids []int64) (map[int64][]Line, error) {
	out := map[int64][]Line{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := q.QueryContext(ctx, `SELECT invoice_id, description, kind, quantity_milli, unit,
  unit_price_minor, tax_bp, amount_minor FROM invoice_lines
WHERE invoice_id IN (?`+strings.Repeat(",?", len(ids)-1)+`) ORDER BY invoice_id, position`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var l Line
		var kind string
		var price, amount int64
		if err := rows.Scan(&id, &l.Description, &kind, &l.QuantityMilli, &l.Unit, &price, &l.TaxBP, &amount); err != nil {
			return nil, err
		}
		l.Kind, l.UnitPrice, l.Amount = invoice.LineKind(kind), money.Minor(price), money.Minor(amount)
		out[id] = append(out[id], l)
	}
	return out, rows.Err()
}

// AddUnits appends units not yet in the settings list (compared
// case-insensitively), so a unit typed on a line is offered from then on.
func (db *DB) AddUnits(ctx context.Context, units []string) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := getSettings(ctx, tx)
	if err != nil {
		return err
	}
	merged := MergeUnits(st.Units, units)
	if len(merged) == len(st.Units) {
		return nil
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET units = ? WHERE id = 1", string(b)); err != nil {
		return err
	}
	return tx.Commit()
}

// MaxUnits bounds the units list.
const MaxUnits = 100

// MergeUnits appends the units of more that list doesn't have yet
// (case-insensitively, trimmed, blanks skipped), up to MaxUnits.
func MergeUnits(list, more []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, u := range append(append([]string{}, list...), more...) {
		u = strings.TrimSpace(u)
		k := strings.ToLower(u)
		if u == "" || seen[k] || len(out) >= MaxUnits {
			continue
		}
		seen[k] = true
		out = append(out, u)
	}
	return out
}

// ---------- listing ----------

// Status filters beyond the six statuses.
const (
	FilterUnpaid  = "unpaid"  // finalized, sent or partially paid, with a balance
	FilterOverdue = "overdue" // sent or partially paid, past due, with a balance
)

// InvoiceFilter narrows ListInvoices (PRD D2/I8). Zero values mean "any".
type InvoiceFilter struct {
	Status    string // an invoice.Status, FilterUnpaid or FilterOverdue
	ClientID  int64
	ProjectID int64
	PO        string    // PO # contains this, case-insensitively
	From, To  date.Date // issue date range, inclusive
	Q         string    // number, client, project or PO #
	Sort      string    // see InvoiceSorts
}

// InvoiceSorts are the list orders, the first being the default.
var InvoiceSorts = []struct{ Key, Label, SQL string }{
	{"newest", "Newest first", "issue_date DESC, id DESC"},
	{"oldest", "Oldest first", "issue_date ASC, id ASC"},
	{"due", "Due date", "due_date ASC, id ASC"},
	{"number", "Number", "number IS NULL, number DESC, id DESC"},
	{"client", "Client", "client_name COLLATE NOCASE ASC, issue_date DESC, id DESC"},
	{"amount", "Amount", ""}, // sorted after loading, since draft totals aren't stored
}

// InvoiceRow is one row of the invoice list: an invoice (without lines),
// its status and its total (frozen, or computed for drafts).
type InvoiceRow struct {
	Invoice
	Status  invoice.Status
	Total   money.Minor
	Overdue bool
}

// Balance is what's still owed.
func (r InvoiceRow) Balance() money.Minor { return r.Total - r.Paid }

// ListInvoices returns invoices matching f. today decides overdue.
func (db *DB) ListInvoices(ctx context.Context, f InvoiceFilter, today date.Date) ([]InvoiceRow, error) {
	q := invoiceSelect + " WHERE 1=1"
	var args []any
	switch f.Status {
	case "":
	case FilterUnpaid:
		q += " AND status IN ('finalized', 'sent', 'partially_paid') AND total_minor - paid > 0"
	case FilterOverdue:
		q += " AND status IN ('sent', 'partially_paid') AND due_date < ? AND total_minor - paid > 0"
		args = append(args, today.String())
	default:
		q += " AND status = ?"
		args = append(args, f.Status)
	}
	if f.ClientID != 0 {
		q += " AND client_id = ?"
		args = append(args, f.ClientID)
	}
	if f.ProjectID != 0 {
		q += " AND project_id = ?"
		args = append(args, f.ProjectID)
	}
	if po := strings.TrimSpace(f.PO); po != "" {
		q += ` AND po_number LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(po)+"%")
	}
	if !f.From.IsZero() {
		q += " AND issue_date >= ?"
		args = append(args, f.From.String())
	}
	if !f.To.IsZero() {
		q += " AND issue_date <= ?"
		args = append(args, f.To.String())
	}
	if term := strings.TrimSpace(f.Q); term != "" {
		like := "%" + escapeLike(term) + "%"
		q += ` AND (number LIKE ? ESCAPE '\' OR client_name LIKE ? ESCAPE '\' OR project_name LIKE ? ESCAPE '\' OR po_number LIKE ? ESCAPE '\')`
		args = append(args, like, like, like, like)
	}
	order := InvoiceSorts[0].SQL
	for _, s := range InvoiceSorts {
		if s.Key == f.Sort && s.SQL != "" {
			order = s.SQL
		}
	}
	q += " ORDER BY " + order

	rows, err := db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []InvoiceRow
	var drafts []int64
	for rows.Next() {
		inv, status, err := scanInvoice(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		r := InvoiceRow{Invoice: inv, Status: invoice.Status(status)}
		if inv.Frozen != nil {
			r.Total = inv.Frozen.Total
		} else {
			drafts = append(drafts, inv.ID)
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Draft totals aren't stored; compute them from their lines.
	lines, err := getLines(ctx, db.R, drafts)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Frozen == nil {
			out[i].Lines = lines[out[i].ID]
			t, err := out[i].Totals()
			if err != nil {
				return nil, fmt.Errorf("invoice %d: %w", out[i].ID, err)
			}
			out[i].Total = t.Total
			out[i].Lines = nil
		}
		out[i].Overdue = out[i].Facts(out[i].Total).Overdue(today)
	}
	if f.Sort == "amount" {
		sortByAmount(out)
	}
	return out, nil
}

func sortByAmount(rows []InvoiceRow) {
	// Largest first; stable, so equal amounts keep the newest-first order.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Total > rows[j].Total })
}

// InvoiceIDByNumber returns the id of the invoice with this number.
func (db *DB) InvoiceIDByNumber(ctx context.Context, number string) (int64, error) {
	var id int64
	err := db.R.QueryRowContext(ctx, "SELECT id FROM invoices WHERE number = ?", number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// InvoiceLines returns the lines of the given invoices, in order, keyed by
// invoice id. It reads in batches, so any number of ids is fine.
func (db *DB) InvoiceLines(ctx context.Context, ids []int64) (map[int64][]Line, error) {
	out := map[int64][]Line{}
	for len(ids) > 0 {
		n := min(len(ids), 500)
		part, err := getLines(ctx, db.R, ids[:n])
		if err != nil {
			return nil, err
		}
		for id, l := range part {
			out[id] = l
		}
		ids = ids[n:]
	}
	return out, nil
}
