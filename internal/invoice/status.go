package invoice

import (
	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// Status is an invoice's lifecycle state (PRD P2). It is always derived
// from stored facts, never stored itself, so it can't drift (design §5.2).
type Status string

const (
	StatusDraft         Status = "draft"
	StatusFinalized     Status = "finalized" // numbered and locked, not yet sent
	StatusSent          Status = "sent"
	StatusPartiallyPaid Status = "partially_paid"
	StatusPaid          Status = "paid"
	StatusVoid          Status = "void"
)

// Label is the status as shown to people.
func (s Status) Label() string {
	switch s {
	case StatusPartiallyPaid:
		return "partially paid"
	default:
		return string(s)
	}
}

// Facts are the stored values status is derived from.
type Facts struct {
	Finalized bool
	Sent      bool
	Voided    bool
	Total     money.Minor // frozen at finalize
	Paid      money.Minor // sum of payments
	Due       date.Date
}

// Status applies design §5.2 in order:
//
//	voided                   → void
//	not finalized            → draft
//	total > 0, paid ≥ total  → paid
//	not sent                 → finalized
//	paid > 0                 → partially paid
//	otherwise                → sent
//
// A client may pay before the invoice is marked sent; it's then paid.
func (f Facts) Status() Status {
	switch {
	case f.Voided:
		return StatusVoid
	case !f.Finalized:
		return StatusDraft
	case f.Total > 0 && f.Paid >= f.Total:
		return StatusPaid
	case !f.Sent:
		return StatusFinalized
	case f.Paid > 0:
		return StatusPartiallyPaid
	default:
		return StatusSent
	}
}

// Balance is what's still owed (negative when overpaid).
func (f Facts) Balance() money.Minor { return f.Total - f.Paid }

// Overdue reports whether the due date has passed with money still owed
// (PRD P2: "overdue when the due date has passed and a balance remains").
// It's shown as a badge alongside the status, not as a status of its own.
func (f Facts) Overdue(today date.Date) bool {
	s := f.Status()
	return (s == StatusSent || s == StatusPartiallyPaid) && f.Due.Before(today) && f.Balance() > 0
}
