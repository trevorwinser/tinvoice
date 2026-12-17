package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Client is someone you invoice (PRD C1, C3).
type Client struct {
	ID             int64
	Name           string
	Code           string // short unique code for {CLIENT} in invoice numbers; "" for none
	DefaultPO      string // PO # that new invoices start with; a project's own default wins
	ContactName    string
	Emails         []string
	BillingAddress string
	TaxID          string
	Notes          string
	Currency       string // "" = use the default currency
	TermsDays      *int   // nil = use the default terms
	ArchivedAt     *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Archived reports whether the client is archived.
func (c Client) Archived() bool { return c.ArchivedAt != nil }

const clientCols = `id, name, contact_name, emails, billing_address, tax_id, notes,
  currency, terms_days, archived_at, created_at, updated_at, code, default_po`

func scanClient(row interface{ Scan(...any) error }) (Client, error) {
	var c Client
	var emails, created, updated string
	var currency, archived, code sql.NullString
	var terms sql.NullInt64
	err := row.Scan(&c.ID, &c.Name, &c.ContactName, &emails, &c.BillingAddress, &c.TaxID,
		&c.Notes, &currency, &terms, &archived, &created, &updated, &code, &c.DefaultPO)
	if err != nil {
		return c, err
	}
	c.Code = code.String
	if err := json.Unmarshal([]byte(emails), &c.Emails); err != nil {
		return c, fmt.Errorf("client %d emails: %w", c.ID, err)
	}
	c.Currency = currency.String
	if terms.Valid {
		t := int(terms.Int64)
		c.TermsDays = &t
	}
	if archived.Valid {
		t, err := parseTS(archived.String)
		if err != nil {
			return c, err
		}
		c.ArchivedAt = &t
	}
	if c.CreatedAt, err = parseTS(created); err != nil {
		return c, err
	}
	c.UpdatedAt, err = parseTS(updated)
	return c, err
}

// clientArgs are the editable columns, in the order the queries use them.
func clientArgs(c Client) ([]any, error) {
	if c.Emails == nil {
		c.Emails = []string{}
	}
	emails, err := json.Marshal(c.Emails)
	if err != nil {
		return nil, err
	}
	var currency, terms, code any
	if c.Currency != "" {
		currency = c.Currency
	}
	if c.TermsDays != nil {
		terms = *c.TermsDays
	}
	if c.Code != "" {
		code = strings.ToUpper(c.Code)
	}
	return []any{c.Name, c.ContactName, string(emails), c.BillingAddress, c.TaxID, c.Notes, currency, terms, code, c.DefaultPO}, nil
}

// CreateClient inserts a client and returns it with its ID.
func (db *DB) CreateClient(ctx context.Context, c Client, now time.Time) (Client, error) {
	args, err := clientArgs(c)
	if err != nil {
		return c, err
	}
	args = append(args, ts(now), ts(now))
	res, err := db.W.ExecContext(ctx, `INSERT INTO clients
  (name, contact_name, emails, billing_address, tax_id, notes, currency, terms_days, code, default_po, created_at, updated_at)
  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
	if err != nil {
		return c, codeErr(fmt.Errorf("create client: %w", err))
	}
	id, _ := res.LastInsertId()
	return db.GetClient(ctx, id)
}

// UpdateClient saves the editable fields of an existing client.
func (db *DB) UpdateClient(ctx context.Context, c Client, now time.Time) error {
	args, err := clientArgs(c)
	if err != nil {
		return err
	}
	args = append(args, ts(now), c.ID)
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A code that's already in issued numbers stays, so numbers never
	// change meaning and a freed code can't be reused into a clash.
	var old sql.NullString
	var issued int
	err = tx.QueryRowContext(ctx, `SELECT code, (SELECT count(*) FROM invoices
  WHERE client_id = clients.id AND finalized_at IS NOT NULL) FROM clients WHERE id = ?`, c.ID).Scan(&old, &issued)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if old.Valid && issued > 0 && !strings.EqualFold(old.String, c.Code) {
		return ErrCodeLocked
	}
	res, err := tx.ExecContext(ctx, `UPDATE clients SET
  name = ?, contact_name = ?, emails = ?, billing_address = ?, tax_id = ?, notes = ?,
  currency = ?, terms_days = ?, code = ?, default_po = ?, updated_at = ?
WHERE id = ?`, args...)
	if err != nil {
		return codeErr(fmt.Errorf("update client: %w", err))
	}
	if err := oneRow(res); err != nil {
		return err
	}
	return tx.Commit()
}

// ClientHasIssued reports whether a client has finalized invoices, which
// locks its code.
func (db *DB) ClientHasIssued(ctx context.Context, id int64) (bool, error) {
	var n int
	err := db.R.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE client_id = ? AND finalized_at IS NOT NULL", id).Scan(&n)
	return n > 0, err
}

// Client code errors. Their text is shown to the user.
var (
	ErrCodeTaken  = errors.New("another client already uses this code")
	ErrCodeLocked = errors.New("this client's code is in issued invoice numbers, so it can't be changed")
)

// codeErr turns the unique index on clients.code into ErrCodeTaken.
func codeErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "clients.code") {
		return ErrCodeTaken
	}
	return err
}

// SetClientArchived archives (hides from lists and pickers) or restores a
// client. Archived clients keep their invoices.
func (db *DB) SetClientArchived(ctx context.Context, id int64, archived bool, now time.Time) error {
	var at any
	if archived {
		at = ts(now)
	}
	res, err := db.W.ExecContext(ctx,
		"UPDATE clients SET archived_at = ?, updated_at = ? WHERE id = ?", at, ts(now), id)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// GetClient loads one client.
func (db *DB) GetClient(ctx context.Context, id int64) (Client, error) {
	return getClient(ctx, db.R, id)
}

func getClient(ctx context.Context, q querier, id int64) (Client, error) {
	c, err := scanClient(q.QueryRowContext(ctx, "SELECT "+clientCols+" FROM clients WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ClientFilter narrows ListClients.
type ClientFilter struct {
	Q               string // matches name, contact name or email, case-insensitively
	IncludeArchived bool
}

// ListClients returns clients sorted by name.
func (db *DB) ListClients(ctx context.Context, f ClientFilter) ([]Client, error) {
	q := "SELECT " + clientCols + " FROM clients WHERE 1=1"
	var args []any
	if !f.IncludeArchived {
		q += " AND archived_at IS NULL"
	}
	if term := strings.TrimSpace(f.Q); term != "" {
		like := "%" + escapeLike(term) + "%"
		q += ` AND (name LIKE ? ESCAPE '\' OR contact_name LIKE ? ESCAPE '\' OR emails LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}
	q += " ORDER BY name COLLATE NOCASE, id"
	rows, err := db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// escapeLike makes % and _ in a search term match themselves.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func oneRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
