package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// Recipients are the addresses an invoice was sent to, captured when the
// Gmail draft is opened (design §6).
type Recipients struct {
	To  []string `json:"to"`
	CC  []string `json:"cc,omitempty"`
	BCC []string `json:"bcc,omitempty"`
}

// ErrStepsMissing means "sent" was confirmed before the PDF was downloaded
// or the Gmail draft opened. The PRD (E1) warns rather than refuses: confirm
// again with force to go ahead.
type ErrStepsMissing struct{ PDF, Compose bool }

func (e ErrStepsMissing) Error() string {
	var missing []string
	if e.PDF {
		missing = append(missing, "downloaded the PDF")
	}
	if e.Compose {
		missing = append(missing, "opened the Gmail draft")
	}
	return "You haven't " + strings.Join(missing, " or ") + " yet."
}

// sendable checks that an invoice can still go through the send steps:
// finalized, not void, not sent.
func sendable(ctx context.Context, tx *sql.Tx, id int64) error {
	finalized, voided, sent, _, err := lifecycle(ctx, tx, id)
	switch {
	case err != nil:
		return err
	case !finalized:
		return ErrIsDraft
	case voided:
		return ErrVoided
	case sent:
		return ErrAlreadySent
	}
	return nil
}

// sendStep runs one change to an invoice that hasn't been sent yet.
func (db *DB) sendStep(ctx context.Context, id int64, check func(*sql.Tx) error, q string, args ...any) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sendable(ctx, tx, id); err != nil {
		return err
	}
	if check != nil {
		if err := check(tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, q, append(args, id)...); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordPDFDownload ticks checklist step 1. Repeating it overwrites the time.
func (db *DB) RecordPDFDownload(ctx context.Context, id int64, now time.Time) error {
	return db.sendStep(ctx, id, nil, "UPDATE invoices SET pdf_downloaded_at = ?, updated_at = ? WHERE id = ?",
		ts(now), ts(now))
}

// RecordCompose ticks checklist step 2 with the recipients and subject the
// Gmail draft was opened with. Repeating it overwrites all three.
func (db *DB) RecordCompose(ctx context.Context, id int64, to Recipients, subject string, now time.Time) error {
	b, err := json.Marshal(to)
	if err != nil {
		return err
	}
	return db.sendStep(ctx, id, nil,
		"UPDATE invoices SET compose_opened_at = ?, sent_to = ?, sent_subject = ?, updated_at = ? WHERE id = ?",
		ts(now), string(b), subject, ts(now))
}

// ConfirmSent is checklist step 3. Unless force is set, it returns
// ErrStepsMissing when step 1 or 2 hasn't happened.
func (db *DB) ConfirmSent(ctx context.Context, id int64, force bool, now time.Time) error {
	check := func(tx *sql.Tx) error {
		if force {
			return nil
		}
		var pdf, compose sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT pdf_downloaded_at, compose_opened_at FROM invoices WHERE id = ?", id).
			Scan(&pdf, &compose); err != nil {
			return err
		}
		if !pdf.Valid || !compose.Valid {
			return ErrStepsMissing{PDF: !pdf.Valid, Compose: !compose.Valid}
		}
		return nil
	}
	// Both steps done: sent through the checklist. Steps skipped (with
	// force): sent some other way (PRD E3), recorded as 'manual'.
	return db.sendStep(ctx, id, check, `UPDATE invoices SET sent_at = ?, updated_at = ?,
  sent_method = CASE WHEN pdf_downloaded_at IS NOT NULL AND compose_opened_at IS NOT NULL THEN 'checklist' ELSE 'manual' END
WHERE id = ?`, ts(now), ts(now))
}

// MarkSent records that a finalized invoice was sent some other way (PRD E3).
func (db *DB) MarkSent(ctx context.Context, id int64, method string, now time.Time) error {
	return db.sendStep(ctx, id, nil, "UPDATE invoices SET sent_at = ?, sent_method = ?, updated_at = ? WHERE id = ?",
		ts(now), method, ts(now))
}
