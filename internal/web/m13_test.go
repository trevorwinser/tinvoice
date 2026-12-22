package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

var tokenRE = regexp.MustCompile(`tinv_[A-Za-z0-9_-]{43}`)

// createToken makes a token through Settings → API tokens and returns it.
func createToken(t *testing.T, b *browser, name, expires string) string {
	t.Helper()
	r := b.post("/settings/tokens", url.Values{"name": {name}, "expires": {expires}})
	expect(t, r, 200, "")
	tok := tokenRE.FindString(r.body)
	if tok == "" {
		t.Fatalf("no token on the page:\n%s", r.body)
	}
	contains(t, r, "Copy it now", "tinvoice login --url "+b.e.srv.URL, ".\\tinvoice.exe",
		"/api/v1/invoices", "tinvoice help", `href="/help#api"`)
	return tok
}

// apiGet calls the API with a bearer token ("" for none).
func (e *env) apiGet(t *testing.T, token, path string) resp {
	t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	return resp{r.StatusCode, r.Header.Get("Location"), string(body), r.Header}
}

func decode[T any](t *testing.T, r resp) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(r.body), &v); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return v
}

func apiErr(t *testing.T, r resp, status int, code string) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status = %d, want %d; body %s", r.status, status, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type = %q", ct)
	}
	if e := decode[api.Error](t, r); e.Error.Code != code {
		t.Errorf("error code = %q, want %q (%s)", e.Error.Code, code, e.Error.Message)
	}
}

func TestAPITokensSettings(t *testing.T) {
	e, b := signedIn(t)

	r := b.get("/settings/tokens")
	contains(t, r, "API tokens", "No tokens yet.", `<option value="365" selected>1 year</option>`)
	contains(t, b.get("/settings/account"), `href="/settings/tokens"`)

	// Validation.
	r = b.post("/settings/tokens", url.Values{"name": {" "}, "expires": {"365"}})
	expect(t, r, 422, "")
	contains(t, r, "Give the token a name")
	r = b.post("/settings/tokens", url.Values{"name": {"x"}, "expires": {"7"}})
	expect(t, r, 422, "")
	contains(t, r, "Choose when the token expires.")

	// Created: shown once, stored only as a hash, listed by its prefix.
	tok := createToken(t, b, "MacBook", "365")
	list, _ := e.db.ListAPITokens(context.Background())
	if len(list) != 1 || list[0].Name != "MacBook" || list[0].ExpiresAt == nil ||
		!list[0].ExpiresAt.Equal(e.clock.Now().Add(365*24*time.Hour).Truncate(time.Second)) {
		t.Fatalf("stored = %+v", list)
	}
	var stored []byte
	e.db.R.QueryRow("SELECT token_hash FROM api_tokens").Scan(&stored)
	if string(stored) != string(auth.HashToken(tok)) || strings.Contains(string(stored), tok) {
		t.Error("the token itself is stored")
	}
	r = b.get("/settings/tokens")
	contains(t, r, "MacBook", tok[:11]+"…", "never") // last used: never
	notContains(t, r, tok)

	// Using it records the use (at most once a minute).
	expect(t, e.apiGet(t, tok, "/api/v1/token"), 200, "")
	contains(t, b.get("/settings/tokens"), "2026-12-15 ")

	// Revoked: the API refuses it; the list says so.
	id := list[0].ID
	expect(t, b.post(fmt.Sprintf("/settings/tokens/%d/revoke", id), url.Values{}), 303, "/settings/tokens?done=tokenrevoked")
	apiErr(t, e.apiGet(t, tok, "/api/v1/token"), 401, api.CodeUnauthorized)
	r = b.get("/settings/tokens?done=tokenrevoked")
	contains(t, r, "Token revoked.", "Revoked")
	expect(t, b.post("/settings/tokens/999/revoke", url.Values{}), 404, "")

	// Signed out, the page isn't reachable.
	anon := e.browser()
	expect(t, anon.get("/settings/tokens"), 303, "/login?next=%2Fsettings%2Ftokens")
}

func TestAPIAuth(t *testing.T) {
	e, b := signedIn(t)
	tok := createToken(t, b, "script", "30")

	// No token, a wrong scheme, a wrong token.
	r := e.apiGet(t, "", "/api/v1/clients")
	apiErr(t, r, 401, api.CodeUnauthorized)
	if r.header.Get("WWW-Authenticate") == "" {
		t.Error("no WWW-Authenticate")
	}
	apiErr(t, e.apiGet(t, "tinv_wrong", "/api/v1/clients"), 401, api.CodeUnauthorized)
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/clients", nil)
	req.Header.Set("Authorization", "Basic "+tok)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != 401 {
		t.Errorf("basic auth: %d", res.StatusCode)
	}

	// The browser's session cookie doesn't open the API.
	apiErr(t, b.get("/api/v1/clients"), 401, api.CodeUnauthorized)

	// The token describes itself.
	r = e.apiGet(t, tok, "/api/v1/token")
	expect(t, r, 200, "")
	info := decode[api.Token](t, r)
	if info.Name != "script" || info.Scope != "read" || info.ExpiresAt == nil || info.ServerVersion != "v-test" {
		t.Errorf("token = %+v", info)
	}
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache-control = %q", cc)
	}

	// Expired; a token without expiry keeps working.
	never := createToken(t, b, "second", "never")
	e.clock.Advance(31 * 24 * time.Hour)
	apiErr(t, e.apiGet(t, tok, "/api/v1/token"), 401, api.CodeUnauthorized)
	tok = never
	expect(t, e.apiGet(t, tok, "/api/v1/token"), 200, "")

	// Unknown endpoints and writes.
	apiErr(t, e.apiGet(t, tok, "/api/v1/nope"), 404, api.CodeNotFound)
	apiErr(t, e.apiGet(t, "", "/api/v1/nope"), 401, api.CodeUnauthorized)
	// A read-only token can't write; methods an endpoint lacks get 405.
	req, _ = http.NewRequest("POST", e.srv.URL+"/api/v1/clients", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tok)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != http.StatusForbidden {
		t.Errorf("POST with a read token: %d", res.StatusCode)
	}
	req, _ = http.NewRequest("DELETE", e.srv.URL+"/api/v1/clients", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", res.StatusCode)
	}
}

func TestAPIRead(t *testing.T) {
	e, b := signedIn(t)
	client, ao, _ := m12Client(t, b)
	tok := createToken(t, b, "reader", "365")
	get := func(path string) resp {
		t.Helper()
		r := e.apiGet(t, tok, path)
		if r.status != 200 {
			t.Fatalf("GET %s: %d %s", path, r.status, r.body)
		}
		return r
	}

	// A finalized invoice with a project, PO and a payment; and a draft.
	r := b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "2026-03-31",
		"rate|Design|10|hrs|100|13", "fixed|Hosting|||50|0"), ao, "PO-777-A"))
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	p := fmt.Sprintf("/invoices/%d", id)
	expect(t, b.post(p+"/finalize", url.Values{}), 303, "")
	expect(t, b.post(p+"/payments", payValues("2026-03-10", "500", "e-Transfer")), 303, "")
	r = b.post("/invoices", invoiceValues(client, "2026-04-01", "", "fixed|Draft work|||20|0"))
	draft := idFrom(t, r.location, "/invoices/", "?done=saved")

	// Clients, with names beside ids and projects on the detail.
	cs := decode[api.List[api.Client]](t, get("/api/v1/clients"))
	if len(cs.Data) != 1 || cs.Data[0].Name != "Linux Foundation" || cs.Data[0].Code != "LF" || cs.Data[0].DefaultPO != "PO-100" {
		t.Fatalf("clients = %+v", cs)
	}
	c := decode[api.Client](t, get(fmt.Sprintf("/api/v1/clients/%d", client)))
	if len(c.Projects) != 2 || c.Projects[0].ClientName != "Linux Foundation" {
		t.Errorf("client projects = %+v", c.Projects)
	}
	apiErr(t, e.apiGet(t, tok, "/api/v1/clients/999"), 404, api.CodeNotFound)
	apiErr(t, e.apiGet(t, tok, "/api/v1/clients/abc"), 404, api.CodeNotFound)

	// Projects, by client code.
	ps := decode[api.List[api.Project]](t, get("/api/v1/projects?client=lf"))
	if len(ps.Data) != 2 || ps.Data[0].Name != "Alpha-Omega" || ps.Data[0].ClientName != "Linux Foundation" {
		t.Errorf("projects = %+v", ps)
	}
	apiErr(t, e.apiGet(t, tok, "/api/v1/projects?client=nobody"), 400, api.CodeBadRequest)
	pr := decode[api.Project](t, get(fmt.Sprintf("/api/v1/projects/%d", ao)))
	if pr.Code != "AO" || pr.DefaultPO != "PO-777" {
		t.Errorf("project = %+v", pr)
	}

	// The invoice list and its filters.
	list := decode[api.List[api.InvoiceSummary]](t, get("/api/v1/invoices"))
	if len(list.Data) != 2 {
		t.Fatalf("invoices = %+v", list)
	}
	fin := list.Data[1] // newest first: the draft is dated later
	if fin.Number != "INV-2026-001" || fin.Status != "finalized" || fin.ClientName != "Linux Foundation" ||
		fin.ProjectName != "Alpha-Omega" || fin.ProjectID == nil || *fin.ProjectID != ao || fin.PONumber != "PO-777-A" ||
		fin.Total != "1180.00" || fin.Paid != "500.00" || fin.Balance != "680.00" || fin.Currency != "USD" {
		t.Errorf("finalized row = %+v", fin)
	}
	if d := list.Data[0]; d.Number != "" || d.Status != "draft" || d.Total != "20.00" || d.ProjectID != nil {
		t.Errorf("draft row = %+v", d)
	}
	for q, want := range map[string]int{
		"status=draft": 1, "status=unpaid": 1, "status=paid": 0, "project=AO": 1, "project=alpha-omega&client=LF": 1,
		"po=777-a": 1, "q=INV-2026": 1, "from=2026-03-15": 1, "to=2026-03-15": 1, "client=Linux%20Foundation": 2,
		"sort=amount": 2,
	} {
		got := decode[api.List[api.InvoiceSummary]](t, get("/api/v1/invoices?"+q))
		if len(got.Data) != want {
			t.Errorf("%s: %d invoices, want %d", q, len(got.Data), want)
		}
	}
	for _, q := range []string{"status=late", "sort=size", "from=March", "client=999", "project=nope"} {
		apiErr(t, e.apiGet(t, tok, "/api/v1/invoices?"+q), 400, api.CodeBadRequest)
	}

	// The detail, by id and by number: lines, totals and payments.
	inv := decode[api.Invoice](t, get(fmt.Sprintf("/api/v1/invoices/%d", id)))
	byNum := decode[api.Invoice](t, get("/api/v1/invoices/by-number?number=INV-2026-001"))
	if inv.ID != byNum.ID || inv.Number != "INV-2026-001" {
		t.Fatalf("by number = %+v", byNum)
	}
	if inv.Subtotal != "1050.00" || inv.Tax != "130.00" || inv.Total != "1180.00" || inv.Discount != "0.00" || len(inv.Lines) != 2 {
		t.Errorf("totals = %+v", inv)
	}
	if l := inv.Lines[0]; l.Description != "Design" || l.Kind != "rate" || l.Quantity != "10" || l.Unit != "hrs" ||
		l.UnitPrice != "100.00" || l.TaxRate != "13" || l.Amount != "1000.00" {
		t.Errorf("line = %+v", l)
	}
	if len(inv.Payments) != 1 || inv.Payments[0].Amount != "500.00" || inv.Payments[0].InvoiceNumber != "INV-2026-001" ||
		inv.Payments[0].Method != "e-Transfer" {
		t.Errorf("payments = %+v", inv.Payments)
	}
	apiErr(t, e.apiGet(t, tok, "/api/v1/invoices/by-number?number=INV-9999"), 404, api.CodeNotFound)
	apiErr(t, e.apiGet(t, tok, "/api/v1/invoices/by-number"), 400, api.CodeBadRequest)
	d := decode[api.Invoice](t, get(fmt.Sprintf("/api/v1/invoices/%d", draft)))
	if d.Status != "draft" || d.Total != "20.00" {
		t.Errorf("draft = %+v", d)
	}

	// PDFs: the stored file for a finalized invoice, rendered for a draft.
	// Neither marks the send checklist's download step.
	r = get(fmt.Sprintf("/api/v1/invoices/%d/pdf", id))
	if !strings.HasPrefix(r.body, "%PDF-") || r.header.Get("Content-Disposition") != `attachment; filename="INV-2026-001.pdf"` {
		t.Errorf("pdf: %q %q", r.header.Get("Content-Disposition"), r.body[:8])
	}
	if got, _ := e.db.GetInvoice(context.Background(), id); got.PDFDownloadedAt != nil {
		t.Error("API download recorded as the send step")
	}
	r = get(fmt.Sprintf("/api/v1/invoices/%d/pdf", draft))
	if !strings.HasPrefix(r.body, "%PDF-") || r.header.Get("Content-Disposition") != fmt.Sprintf(`attachment; filename="draft-%d.pdf"`, draft) {
		t.Errorf("draft pdf: %q", r.header.Get("Content-Disposition"))
	}

	// Payments: all, by date and client, and per invoice.
	pays := decode[api.List[api.Payment]](t, get("/api/v1/payments"))
	if len(pays.Data) != 1 || pays.Data[0].ClientName != "Linux Foundation" || pays.Data[0].PaidOn != "2026-03-10" {
		t.Errorf("payments = %+v", pays)
	}
	for q, want := range map[string]int{"from=2026-03-11": 0, "to=2026-03-10": 1, "client=LF": 1} {
		if got := decode[api.List[api.Payment]](t, get("/api/v1/payments?"+q)); len(got.Data) != want {
			t.Errorf("payments %s: %d, want %d", q, len(got.Data), want)
		}
	}
	other := newClient(t, e, store.Client{Name: "Other Co"})
	if got := decode[api.List[api.Payment]](t, get(fmt.Sprintf("/api/v1/payments?client=%d", other.ID))); len(got.Data) != 0 {
		t.Errorf("other client's payments = %+v", got)
	}
	ip := decode[api.List[api.Payment]](t, get(fmt.Sprintf("/api/v1/invoices/%d/payments", id)))
	if len(ip.Data) != 1 {
		t.Errorf("invoice payments = %+v", ip)
	}
	// Empty lists are [] (not null).
	if r := get(fmt.Sprintf("/api/v1/invoices/%d/payments", draft)); !strings.Contains(r.body, `"data":[]`) {
		t.Errorf("empty list = %s", r.body)
	}
}
