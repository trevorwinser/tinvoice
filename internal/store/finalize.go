package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/trevorwinser/tinvoice/internal/fsutil"
	"github.com/trevorwinser/tinvoice/internal/invoice"
)

// Lifecycle errors (design §5.2). Their text is shown to the user.
var (
	ErrNoLines       = errors.New("add at least one line before finalizing")
	ErrNegativeTotal = errors.New("the total is below zero; an invoice can't be finalized with a negative total")
	ErrIsDraft       = errors.New("this invoice is still a draft")
	ErrVoided        = errors.New("this invoice is void")
	ErrAlreadySent   = errors.New("this invoice has already been marked as sent")
	ErrHasPayments   = errors.New("this invoice has payments; delete them before voiding it")
	ErrNoClientCode  = errors.New("invoice numbers include the client's code, and this client has none yet; give it one on the client's page")
	ErrNoProject     = errors.New("invoice numbers include a project code; choose this invoice's project first")
	ErrNoFreeNumber  = errors.New("the next invoice numbers are all used already; raise the next number in Settings → Invoicing")
	ErrNoProjectCode = errors.New("invoice numbers include the project's code, and this project has none yet; give it one on the project's page")
)

// maxSkip bounds how many used numbers a finalize steps over.
const maxSkip = 100000

func numberUsed(ctx context.Context, q querier, number string) (bool, error) {
	var used int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE number = ?", number).Scan(&used)
	return used > 0, err
}

// querier is what both *sql.DB and *sql.Tx offer for reading.
type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Party is a business or client as printed on an invoice.
type Party struct {
	Name    string `json:"name"`
	Contact string `json:"contact,omitempty"`
	Address string `json:"address,omitempty"`
	Email   string `json:"email,omitempty"`
	Phone   string `json:"phone,omitempty"`
	TaxID   string `json:"tax_id,omitempty"`
}

// Snapshot is what an invoice copies at finalize so later edits to the
// client or settings can't change it (design §4 "Why freeze values"). For a
// draft it's built from the current data each time.
type Snapshot struct {
	Business            Party              `json:"business"`
	Client              Party              `json:"client"`
	Project             string             `json:"project,omitempty"` // the project's name at the time
	PaymentInstructions string             `json:"payment_instructions,omitempty"`
	Footer              string             `json:"footer,omitempty"`
	Logo                string             `json:"logo,omitempty"` // logo file name at the time, under uploads
	TaxGroups           []invoice.TaxGroup `json:"tax_groups,omitempty"`
}

// SnapshotOf builds the snapshot from current settings, client details and
// project name ("" for none).
func SnapshotOf(s Settings, c Client, project string, t invoice.Totals) Snapshot {
	return Snapshot{
		Project: project,
		Business: Party{Name: s.BusinessName, Address: s.BusinessAddress, Email: s.BusinessEmail,
			Phone: s.BusinessPhone, TaxID: s.BusinessTaxID},
		Client:              Party{Name: c.Name, Contact: c.ContactName, Address: c.BillingAddress, TaxID: c.TaxID},
		PaymentInstructions: s.PaymentInstructions,
		Footer:              s.DefaultFooter,
		Logo:                s.LogoPath,
		TaxGroups:           t.TaxGroups,
	}
}

// RenderFunc renders the PDF of an invoice being finalized: inv carries its
// new number, frozen totals and snapshot.
type RenderFunc func(inv Invoice) ([]byte, error)

// Finalize gives a draft its number, freezes its totals and snapshot, and
// writes its PDF to pdfDir, all or nothing (design §5.3). The write lock is
// taken at BEGIN (_txlock=immediate), so two finalizes can't read the same
// sequence value. If rendering or writing the PDF fails, nothing changes
// and the number stays unused.
func (db *DB) Finalize(ctx context.Context, id int64, now time.Time, pdfDir string, render RenderFunc) (Invoice, error) {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return Invoice{}, err
	}
	defer tx.Rollback()

	inv, err := getInvoice(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		return inv, ErrNotFound
	}
	if err != nil {
		return inv, err
	}
	if inv.FinalizedAt != nil {
		return inv, ErrNotDraft
	}
	if len(inv.Lines) == 0 {
		return inv, ErrNoLines
	}
	totals, err := inv.Totals()
	if err != nil {
		return inv, err
	}
	if totals.Total < 0 {
		return inv, ErrNegativeTotal
	}
	settings, err := getSettings(ctx, tx)
	if err != nil {
		return inv, err
	}
	client, err := getClient(ctx, tx, inv.ClientID)
	if err != nil {
		return inv, fmt.Errorf("client %d: %w", inv.ClientID, err)
	}

	// The number: the scope's next value, formatted with the issue date.
	format, err := invoice.ParseNumberFormat(settings.NumberFormat)
	if err != nil {
		return inv, fmt.Errorf("number format: %w", err)
	}
	if format.PerClient() && client.Code == "" {
		return inv, ErrNoClientCode
	}
	var project Project
	if inv.ProjectID != 0 {
		if project, err = getProject(ctx, tx, inv.ProjectID); err != nil {
			return inv, fmt.Errorf("project %d: %w", inv.ProjectID, err)
		}
	}
	if format.PerProject() {
		switch {
		case inv.ProjectID == 0:
			return inv, ErrNoProject
		case project.Code == "":
			return inv, ErrNoProjectCode
		}
	}
	key := SeqKeyFor(format, client.ID, inv.ProjectID, inv.IssueDate)
	seq, err := nextSeq(ctx, tx, key)
	if err != nil {
		return inv, err
	}
	// Numbers already on an invoice are skipped: imported invoices keep
	// their own numbers, and "Next number" may have been set back by hand.
	var number string
	for tries := 0; ; tries++ {
		number = format.Format(seq, inv.IssueDate, client.Code, project.Code)
		used, err := numberUsed(ctx, tx, number)
		if err != nil {
			return inv, err
		}
		if !used {
			break
		}
		if tries == maxSkip {
			return inv, ErrNoFreeNumber
		}
		seq++
	}
	if err := setNextSeq(ctx, tx, key, seq+1); err != nil {
		return inv, err
	}

	snap := SnapshotOf(settings, client, project.Name, totals)
	snapJSON, err := json.Marshal(snap)
	if err != nil {
		return inv, err
	}
	pdfName := number + ".pdf"
	if _, err := tx.ExecContext(ctx, `UPDATE invoices SET number = ?,
  subtotal_minor = ?, discount_minor = ?, tax_minor = ?, total_minor = ?,
  snapshot_json = ?, pdf_path = ?, finalized_at = ?, updated_at = ?
WHERE id = ? AND finalized_at IS NULL`,
		number, int64(totals.Subtotal), int64(totals.Discount), int64(totals.Tax), int64(totals.Total),
		string(snapJSON), pdfName, ts(now), ts(now), id); err != nil {
		return inv, fmt.Errorf("finalize: %w", err)
	}

	// Read it back as it will be stored, and render from that.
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
		os.Remove(path) // the number wasn't used; don't leave its file behind
		return inv, err
	}
	return inv, nil
}

// lifecycle reads the facts a void or mark-sent depends on.
func lifecycle(ctx context.Context, tx *sql.Tx, id int64) (finalized, voided, sent bool, payments int, err error) {
	var fin, void, sentAt sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT finalized_at, voided_at, sent_at,
  (SELECT count(*) FROM payments WHERE invoice_id = invoices.id)
FROM invoices WHERE id = ?`, id).Scan(&fin, &void, &sentAt, &payments)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return fin.Valid, void.Valid, sentAt.Valid, payments, err
}

// Void marks a finalized invoice void with a reason (PRD P3). It keeps its
// number. Drafts are deleted instead, and invoices with payments can't be
// voided until the payments are deleted.
func (db *DB) Void(ctx context.Context, id int64, reason string, now time.Time) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	finalized, voided, _, payments, err := lifecycle(ctx, tx, id)
	switch {
	case err != nil:
		return err
	case !finalized:
		return ErrIsDraft
	case voided:
		return ErrVoided
	case payments > 0:
		return ErrHasPayments
	}
	if _, err := tx.ExecContext(ctx, "UPDATE invoices SET voided_at = ?, void_reason = ?, updated_at = ? WHERE id = ?",
		ts(now), reason, ts(now), id); err != nil {
		return err
	}
	return tx.Commit()
}
