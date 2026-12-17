package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
)

// Settings is the single settings row: business profile, invoice defaults
// and email templates (PRD S2/S3, E1).
type Settings struct {
	BusinessName        string
	BusinessAddress     string
	BusinessEmail       string
	BusinessPhone       string
	BusinessTaxID       string
	PaymentInstructions string
	LogoPath            string // file name inside the uploads folder; "" = no logo

	NumberFormat     string
	DefaultCurrency  string
	DefaultTermsDays int
	DefaultTaxBP     int64
	DefaultLineKind  string // "fixed" or "rate"
	DefaultUnit      string
	Units            []string // units offered on lines (Settings → Invoicing)
	DefaultNotes     string
	DefaultFooter    string

	EmailSubjectTmpl string
	EmailBodyTmpl    string
	BCCSelf          bool
}

const settingsCols = `business_name, business_address, business_email, business_phone,
  business_tax_id, payment_instructions, logo_path, number_format, default_currency,
  default_terms_days, default_tax_bp, default_line_kind, default_unit, default_notes,
  default_footer, email_subject_tmpl, email_body_tmpl, bcc_self, units`

// GetSettings reads the settings row (seeded by migration 0001).
func (db *DB) GetSettings(ctx context.Context) (Settings, error) {
	return getSettings(ctx, db.R)
}

func getSettings(ctx context.Context, q querier) (Settings, error) {
	var s Settings
	var logo sql.NullString
	var units string
	err := q.QueryRowContext(ctx, "SELECT "+settingsCols+" FROM settings WHERE id = 1").Scan(
		&s.BusinessName, &s.BusinessAddress, &s.BusinessEmail, &s.BusinessPhone,
		&s.BusinessTaxID, &s.PaymentInstructions, &logo, &s.NumberFormat, &s.DefaultCurrency,
		&s.DefaultTermsDays, &s.DefaultTaxBP, &s.DefaultLineKind, &s.DefaultUnit, &s.DefaultNotes,
		&s.DefaultFooter, &s.EmailSubjectTmpl, &s.EmailBodyTmpl, &s.BCCSelf, &units)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}
	s.LogoPath = logo.String
	if err := json.Unmarshal([]byte(units), &s.Units); err != nil {
		return s, fmt.Errorf("settings units: %w", err)
	}
	return s, nil
}

// UpdateSettings writes every settings field. Callers read, change the
// fields of one section, and write back; there's one user, so there's no
// lost-update race worth guarding against.
func (db *DB) UpdateSettings(ctx context.Context, s Settings) error {
	var logo any
	if s.LogoPath != "" {
		logo = s.LogoPath
	}
	if s.Units == nil {
		s.Units = []string{}
	}
	units, err := json.Marshal(s.Units)
	if err != nil {
		return err
	}
	_, err = db.W.ExecContext(ctx, `UPDATE settings SET
  business_name = ?, business_address = ?, business_email = ?, business_phone = ?,
  business_tax_id = ?, payment_instructions = ?, logo_path = ?, number_format = ?,
  default_currency = ?, default_terms_days = ?, default_tax_bp = ?, default_line_kind = ?,
  default_unit = ?, default_notes = ?, default_footer = ?, email_subject_tmpl = ?,
  email_body_tmpl = ?, bcc_self = ?, units = ?
WHERE id = 1`,
		s.BusinessName, s.BusinessAddress, s.BusinessEmail, s.BusinessPhone,
		s.BusinessTaxID, s.PaymentInstructions, logo, s.NumberFormat,
		s.DefaultCurrency, s.DefaultTermsDays, s.DefaultTaxBP, s.DefaultLineKind,
		s.DefaultUnit, s.DefaultNotes, s.DefaultFooter, s.EmailSubjectTmpl,
		s.EmailBodyTmpl, s.BCCSelf, string(units))
	return err
}

// SeqKey names one numbering sequence (design §5.3): a scope (the issue
// year, or 0 for a format without a year), per client when the format has
// {CLIENT} and per project when it has {PROJECT}. Client and Project are 0
// when the format doesn't count per client or per project.
type SeqKey struct {
	Client  int64
	Project int64
	Scope   int
}

// SeqKeyFor is the sequence an invoice for clientID / projectID issued on
// issue counts in, under format f.
func SeqKeyFor(f invoice.NumberFormat, clientID, projectID int64, issue date.Date) SeqKey {
	k := SeqKey{Scope: f.Scope(issue)}
	if f.PerClient() {
		k.Client = clientID
	}
	if f.PerProject() {
		k.Project = projectID
	}
	return k
}

// NextSeq is the next sequence value for k: 1 when nothing has been issued
// in it yet.
func (db *DB) NextSeq(ctx context.Context, k SeqKey) (int64, error) {
	return nextSeq(ctx, db.R, k)
}

func nextSeq(ctx context.Context, q querier, k SeqKey) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, "SELECT next_seq FROM number_sequences WHERE client_id = ? AND project_id = ? AND scope = ?",
		k.Client, k.Project, k.Scope).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	return n, err
}

// SetNextSeq sets the "next number" for a sequence (PRD S3).
func (db *DB) SetNextSeq(ctx context.Context, k SeqKey, next int64) error {
	if next < 1 {
		return errors.New("the next number must be 1 or more")
	}
	return setNextSeq(ctx, db.W, k, next)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func setNextSeq(ctx context.Context, x execer, k SeqKey, next int64) error {
	_, err := x.ExecContext(ctx, `INSERT INTO number_sequences (client_id, project_id, scope, next_seq) VALUES (?, ?, ?, ?)
ON CONFLICT (client_id, project_id, scope) DO UPDATE SET next_seq = excluded.next_seq`, k.Client, k.Project, k.Scope, next)
	return err
}

// InvoiceNumberUsed reports whether an invoice already has this number.
func (db *DB) InvoiceNumberUsed(ctx context.Context, number string) (bool, error) {
	var n int
	err := db.R.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE number = ?", number).Scan(&n)
	return n > 0, err
}
