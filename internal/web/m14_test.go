package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/api"
)

// writeToken makes a read-and-write token through Settings → API tokens.
func writeToken(t *testing.T, b *browser) string {
	t.Helper()
	r := b.post("/settings/tokens", url.Values{"name": {"importer"}, "expires": {"never"}, "scope": {"write"}})
	expect(t, r, 200, "")
	tok := tokenRE.FindString(r.body)
	if tok == "" {
		t.Fatalf("no token on the page:\n%s", r.body)
	}
	contains(t, r, "Read and write")
	return tok
}

// apiSend calls the API with a method and a JSON body (a string is sent as is).
func (e *env) apiSend(t *testing.T, token, method, path string, body any) resp {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	out, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header.Get("Location"), string(out), r.Header}
}

// fieldErr checks a 422/409 answer names field with a message containing msg.
func fieldErr(t *testing.T, r resp, status int, field, msg string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.body)
	}
	e := decode[api.Error](t, r)
	if got, ok := e.Error.Fields[field]; !ok || !strings.Contains(got, msg) {
		t.Errorf("field %s = %q, want %q; all: %v", field, got, msg, e.Error.Fields)
	}
}

func ptr[T any](v T) *T { return &v }

func TestAPIWrite(t *testing.T) {
	e, b := signedIn(t)
	// A new install's format, {CLIENT}-{YYYY}-{SEQ}: clients need codes.
	if _, err := e.db.W.ExecContext(t.Context(), "UPDATE settings SET number_format = ?", e.freshFormat); err != nil {
		t.Fatal(err)
	}
	tok := writeToken(t, b)
	read := createToken(t, b, "reader", "never")

	// Read-only tokens can't write.
	apiErr(t, e.apiSend(t, read, "POST", "/api/v1/clients", api.ClientInput{Name: "X", Code: "XX"}), 403, api.CodeForbidden)

	// Clients: the web form's rules, including the code the number format needs.
	r := e.apiSend(t, tok, "POST", "/api/v1/clients", api.ClientInput{Name: "Northwind Labs", Code: "nw", Currency: "USD",
		Emails: []string{"ap@northwind.example"}, BillingAddress: "1 Main St", TermsDays: ptr(15), DefaultPO: "PO-1"})
	expect(t, r, 201, "")
	nw := decode[api.Client](t, r)
	if nw.Code != "NW" || nw.Currency != "USD" || *nw.TermsDays != 15 || nw.Emails[0] != "ap@northwind.example" || nw.DefaultPO != "PO-1" {
		t.Errorf("client %+v", nw)
	}
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/clients", api.ClientInput{Name: "No Code"}), 422, "code", "invoice numbers include it")
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/clients", api.ClientInput{Name: "Dup", Code: "NW"}), 409, "code", "already uses")
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/clients", api.ClientInput{Code: "AB", Emails: []string{"nope"}}), 422, "emails", "")
	apiErr(t, e.apiSend(t, tok, "POST", "/api/v1/clients", `{"name": "X", "colour": "red"}`), 400, api.CodeBadRequest)
	apiErr(t, e.apiSend(t, tok, "POST", "/api/v1/clients", `{"name": `), 400, api.CodeBadRequest)

	// Projects, by the client's code.
	r = e.apiSend(t, tok, "POST", "/api/v1/projects", api.ProjectInput{Client: "nw", Name: "Platform", Code: "pl", DefaultPO: "PO-PL"})
	expect(t, r, 201, "")
	if p := decode[api.Project](t, r); p.ClientName != "Northwind Labs" || p.Code != "PL" {
		t.Errorf("project %+v", p)
	}
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/projects", api.ProjectInput{Client: "NW", Name: "platform"}), 409, "name", "already has")
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/projects", api.ProjectInput{Client: "Nobody", Name: "X"}), 422, "client", "No client has")

	// Drafts: defaults like the new-invoice page (today, terms, project PO).
	r = e.apiSend(t, tok, "POST", "/api/v1/invoices", api.DraftInput{Client: "Northwind Labs", Project: "PL",
		Lines: []api.LineInput{{Description: "Engineering", Quantity: "2.5", Unit: "hours", UnitPrice: "200"},
			{Description: "Credit", Kind: "fixed", UnitPrice: "-50"}}})
	expect(t, r, 201, "")
	d := decode[api.Invoice](t, r)
	if d.Status != "draft" || d.Number != "" || d.PONumber != "PO-PL" || d.IssueDate != "2026-12-15" ||
		d.DueDate != "2026-12-30" || d.Total != "450.00" || d.ProjectName != "Platform" || d.Imported != "" {
		t.Errorf("draft %+v", d)
	}
	r = e.apiSend(t, tok, "POST", "/api/v1/invoices", api.DraftInput{Client: "NW", Lines: []api.LineInput{
		{Description: "OK", UnitPrice: "1"}, {Description: "", UnitPrice: "-5"}}})
	fieldErr(t, r, 422, "lines[1].description", "Describe")
	fieldErr(t, r, 422, "lines[1].unit_price", "can't be negative")
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices", api.DraftInput{Client: "NW"}), 422, "lines", "at least one")

	// Payments: on finalized invoices only.
	apiErr(t, e.apiSend(t, tok, "POST", fmt.Sprintf("/api/v1/invoices/%d/payments", d.ID), api.PaymentInput{PaidOn: "2026-01-01", Amount: "10"}),
		409, api.CodeConflict)
	apiErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/999/payments", api.PaymentInput{PaidOn: "2026-01-01", Amount: "10"}), 404, api.CodeNotFound)

	// Imports.
	im := api.InvoiceImport{
		DraftInput: api.DraftInput{Client: "NW", Project: "Platform", PONumber: ptr("PO-OLD"), IssueDate: "2024-02-01",
			Notes: ptr("Platform work January"), Lines: []api.LineInput{
				{Description: "Engineering", Quantity: "42", UnitPrice: "300"},
				{Description: "Overpayment from NW-0", Kind: "fixed", UnitPrice: "-200"}}},
		Number: "NW-1", Currency: "EUR", Source: "harvest", ExpectedTotal: "12400.00",
		Payments: []api.PaymentInput{{PaidOn: "2024-02-20", Amount: "12380"}, {PaidOn: "2024-02-20", Amount: "20", Method: "Write-off"}},
	}
	r = e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im)
	expect(t, r, 201, "")
	got := decode[api.Invoice](t, r)
	if got.Number != "NW-1" || got.Status != "paid" || got.Currency != "EUR" || got.Imported != "harvest" || got.PONumber != "PO-OLD" ||
		got.Total != "12400.00" || got.Balance != "0.00" || got.SentAt == nil || len(got.Payments) != 2 || got.Notes != "Platform work January" ||
		got.DueDate != "2024-02-16" || got.Lines[1].Kind != "fixed" {
		t.Errorf("imported %+v", got)
	}
	if _, err := os.Stat(filepath.Join(e.pdfs, "NW-1.pdf")); err != nil {
		t.Errorf("imported PDF: %v", err)
	}
	// Again: already there.
	apiErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im), 409, api.CodeNumberExists)
	// A total that doesn't match the source's is refused.
	im.Number, im.ExpectedTotal = "NW-2", "999.00"
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im), 422, "expected_total", "add up to 12400.00, not 999.00")
	im.ExpectedTotal, im.Currency = "", "XYZ"
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im), 422, "currency", "isn't a currency")
	im.Currency, im.VoidReason = "", "Wrong client"
	fieldErr(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im), 422, "void_reason", "can't have payments")
	im.Payments = nil
	r = e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im)
	expect(t, r, 201, "")
	if v := decode[api.Invoice](t, r); v.Status != "void" || v.Currency != "USD" || v.Imported != "harvest" {
		t.Errorf("void import %+v", v)
	}
	im.Number, im.VoidReason, im.IssueDate = "", "", ""
	r = e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im)
	fieldErr(t, r, 422, "number", "Give")
	fieldErr(t, r, 422, "issue_date", "Give")

	// An unpaid import (source "api" by default) takes a payment.
	im = api.InvoiceImport{DraftInput: api.DraftInput{Client: "NW", IssueDate: "2024-03-01",
		Lines: []api.LineInput{{Description: "Work", UnitPrice: "100"}}}, Number: "NW-3"}
	expect(t, e.apiSend(t, tok, "POST", "/api/v1/invoices/import", im), 201, "")
	id, err := e.db.InvoiceIDByNumber(t.Context(), "NW-3")
	if err != nil {
		t.Fatal(err)
	}
	r = e.apiSend(t, tok, "POST", fmt.Sprintf("/api/v1/invoices/%d/payments", id), api.PaymentInput{PaidOn: "2024-03-10", Amount: "40", Method: "Wire"})
	expect(t, r, 201, "")
	if p := decode[api.Payment](t, r); p.Amount != "40.00" || p.InvoiceNumber != "NW-3" || p.Method != "Wire" {
		t.Errorf("payment %+v", p)
	}
	fieldErr(t, e.apiSend(t, tok, "POST", fmt.Sprintf("/api/v1/invoices/%d/payments", id), api.PaymentInput{PaidOn: "soon", Amount: "0"}),
		422, "paid_on", "YYYY-MM-DD")

	// The invoice page says it was imported.
	r = b.get(fmt.Sprintf("/invoices/%d", id))
	contains(t, r, "Imported from the API on", "as recorded in the API")
	nw1, _ := e.db.InvoiceIDByNumber(t.Context(), "NW-1")
	contains(t, b.get(fmt.Sprintf("/invoices/%d", nw1)), "Imported from Harvest on", "as recorded in Harvest")

	// Methods an endpoint lacks.
	apiErr(t, e.apiSend(t, tok, "DELETE", "/api/v1/clients", nil), 405, api.CodeMethodNotAllowed)
	apiErr(t, e.apiSend(t, tok, "POST", "/api/v1/token", "{}"), 405, api.CodeMethodNotAllowed)
}
