// Package api holds the JSON shapes of tinvoice's HTTP API (/api/v1), shared
// by the server and the CLI.
//
// Conventions: lists are wrapped as {"data": [...]}, so paging can be added
// without breaking clients. Amounts are decimal strings in the invoice's
// currency ("1234.50"), never floats. Dates are YYYY-MM-DD; moments are
// RFC 3339 UTC. Names travel beside IDs (client_name next to client_id).
// Errors are {"error": {"code": "...", "message": "..."}}; a rejected
// write adds "fields": {"name": "what's wrong", "lines[2].price": "..."}.
package api

import "time"

// Version is the path prefix of this API version.
const Version = "/api/v1"

// List wraps every list response.
type List[T any] struct {
	Data []T `json:"data"`
}

// Error is every error response.
type Error struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes what went wrong. Code is stable; Message is for people.
type ErrorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"` // field → problem, for CodeInvalid
}

// Error codes.
const (
	CodeUnauthorized = "unauthorized" // missing, wrong, expired or revoked token
	CodeNotFound     = "not_found"
	CodeBadRequest   = "bad_request"
	CodeInternal     = "internal"
	CodePDFMissing   = "pdf_missing"

	CodeMethodNotAllowed = "method_not_allowed"

	CodeForbidden    = "forbidden"     // a read-only token tried to write
	CodeInvalid      = "invalid"       // the request's fields don't pass; see Fields
	CodeNumberExists = "number_exists" // an import's number is already used
	CodeConflict     = "conflict"      // e.g. a code or name already taken
)

// Token describes the token making the request (GET /api/v1/token).
type Token struct {
	Name          string     `json:"name"`
	Prefix        string     `json:"prefix"`
	Scope         string     `json:"scope"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     *time.Time `json:"expires_at"`
	ServerVersion string     `json:"server_version"`
}

// Client is a client. Currency and TermsDays are the client's own settings:
// "" and null mean the business defaults apply.
type Client struct {
	ID             int64     `json:"id"`
	Name           string    `json:"name"`
	Code           string    `json:"code"`
	DefaultPO      string    `json:"default_po"`
	ContactName    string    `json:"contact_name"`
	Emails         []string  `json:"emails"`
	BillingAddress string    `json:"billing_address"`
	TaxID          string    `json:"tax_id"`
	Notes          string    `json:"notes"`
	Currency       string    `json:"currency"`
	TermsDays      *int      `json:"terms_days"`
	Archived       bool      `json:"archived"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Projects       []Project `json:"projects,omitempty"` // in GET /clients/{id} only
}

// Project is a project under a client.
type Project struct {
	ID         int64     `json:"id"`
	ClientID   int64     `json:"client_id"`
	ClientName string    `json:"client_name"`
	Name       string    `json:"name"`
	Code       string    `json:"code"`
	DefaultPO  string    `json:"default_po"`
	Archived   bool      `json:"archived"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// InvoiceSummary is an invoice in a list.
type InvoiceSummary struct {
	ID          int64      `json:"id"`
	Number      string     `json:"number"` // "" for drafts
	Status      string     `json:"status"` // draft, finalized, sent, partially_paid, paid, void
	Overdue     bool       `json:"overdue"`
	ClientID    int64      `json:"client_id"`
	ClientName  string     `json:"client_name"`
	ProjectID   *int64     `json:"project_id"`
	ProjectName string     `json:"project_name"`
	PONumber    string     `json:"po_number"`
	Currency    string     `json:"currency"`
	IssueDate   string     `json:"issue_date"`
	DueDate     string     `json:"due_date"`
	Total       string     `json:"total"`
	Paid        string     `json:"paid"`
	Balance     string     `json:"balance"`
	FinalizedAt *time.Time `json:"finalized_at"`
	SentAt      *time.Time `json:"sent_at"`
	VoidedAt    *time.Time `json:"voided_at"`
	VoidReason  string     `json:"void_reason"`
	Imported    string     `json:"imported_from"` // e.g. "harvest"; "" if made in tinvoice
}

// Invoice is one invoice with its lines and payments.
type Invoice struct {
	InvoiceSummary
	Subtotal string    `json:"subtotal"`
	Discount string    `json:"discount"` // the amount taken off
	Tax      string    `json:"tax"`
	Notes    string    `json:"notes"`
	Terms    string    `json:"terms"`
	Lines    []Line    `json:"lines"`
	Payments []Payment `json:"payments"`
}

// Line is an invoice line.
type Line struct {
	Description string `json:"description"`
	Kind        string `json:"kind"`     // "rate" (quantity × unit price) or "fixed"
	Quantity    string `json:"quantity"` // "1" for fixed lines
	Unit        string `json:"unit"`
	UnitPrice   string `json:"unit_price"`
	TaxRate     string `json:"tax_rate"` // percent: "13", "8.25"
	Amount      string `json:"amount"`
}

// Payment is a payment against an invoice.
type Payment struct {
	ID            int64     `json:"id"`
	InvoiceID     int64     `json:"invoice_id"`
	InvoiceNumber string    `json:"invoice_number"`
	ClientName    string    `json:"client_name"`
	PaidOn        string    `json:"paid_on"`
	Amount        string    `json:"amount"`
	Currency      string    `json:"currency"`
	Method        string    `json:"method"`
	Note          string    `json:"note"`
	CreatedAt     time.Time `json:"created_at"`
}

// ---------- writes (tokens with scope "write") ----------

// ClientInput creates a client (POST /api/v1/clients). Code is required
// when the invoice number format has {CLIENT}. Currency and TermsDays left
// out mean the business defaults.
type ClientInput struct {
	Name           string   `json:"name"`
	Code           string   `json:"code,omitempty"`
	DefaultPO      string   `json:"default_po,omitempty"`
	ContactName    string   `json:"contact_name,omitempty"`
	Emails         []string `json:"emails,omitempty"`
	BillingAddress string   `json:"billing_address,omitempty"`
	TaxID          string   `json:"tax_id,omitempty"`
	Notes          string   `json:"notes,omitempty"`
	Currency       string   `json:"currency,omitempty"`
	TermsDays      *int     `json:"terms_days,omitempty"`
}

// ProjectInput creates a project (POST /api/v1/projects). Client is the
// client's id, code or name.
type ProjectInput struct {
	Client    string `json:"client"`
	Name      string `json:"name"`
	Code      string `json:"code,omitempty"`
	DefaultPO string `json:"default_po,omitempty"`
}

// LineInput is an invoice line to save. Kind is "rate" (the default:
// quantity × unit price) or "fixed" (unit price is the line's amount; a
// negative one is a credit). TaxRate is a percentage, e.g. "13".
type LineInput struct {
	Description string `json:"description"`
	Kind        string `json:"kind,omitempty"`
	Quantity    string `json:"quantity,omitempty"`
	Unit        string `json:"unit,omitempty"`
	UnitPrice   string `json:"unit_price"`
	TaxRate     string `json:"tax_rate,omitempty"`
}

// DiscountInput is an invoice discount: Kind "percent" (Value "10") or
// "fixed" (Value "250.00").
type DiscountInput struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// DraftInput creates a draft (POST /api/v1/invoices). Client and Project
// are ids, codes or names. Left out: the issue date is today, the due date
// follows the client's terms, the PO # is the project's or client's
// default, and notes and terms are the business defaults.
type DraftInput struct {
	Client    string         `json:"client"`
	Project   string         `json:"project,omitempty"`
	PONumber  *string        `json:"po_number,omitempty"`
	IssueDate string         `json:"issue_date,omitempty"`
	DueDate   string         `json:"due_date,omitempty"`
	Discount  *DiscountInput `json:"discount,omitempty"`
	Notes     *string        `json:"notes,omitempty"`
	Terms     *string        `json:"terms,omitempty"`
	Lines     []LineInput    `json:"lines"`
}

// PaymentInput records a payment (POST /api/v1/invoices/{id}/payments).
type PaymentInput struct {
	PaidOn string `json:"paid_on"`
	Amount string `json:"amount"`
	Method string `json:"method,omitempty"`
	Note   string `json:"note,omitempty"`
}

// InvoiceImport brings in an issued invoice from another system (POST
// /api/v1/invoices/import), keeping its number. It's marked as sent unless
// Sent is false, and void when VoidReason is set. Currency defaults to the
// client's. If ExpectedTotal is given, the import is refused when tinvoice
// works out a different total. A number already used answers 409 with code
// "number_exists", so running an import twice is safe.
type InvoiceImport struct {
	DraftInput
	Number        string         `json:"number"`
	Currency      string         `json:"currency,omitempty"`
	Sent          *bool          `json:"sent,omitempty"`
	VoidReason    string         `json:"void_reason,omitempty"`
	Source        string         `json:"source,omitempty"`
	Payments      []PaymentInput `json:"payments,omitempty"`
	ExpectedTotal string         `json:"expected_total,omitempty"`
}
