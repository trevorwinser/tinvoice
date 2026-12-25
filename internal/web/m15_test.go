package web

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"io"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// readCSV parses an export, checking the BOM.
func readCSV(t *testing.T, body string) [][]string {
	t.Helper()
	rest, ok := strings.CutPrefix(body, "\uFEFF")
	if !ok {
		t.Fatalf("no BOM: %q", body)
	}
	recs, err := csv.NewReader(strings.NewReader(rest)).ReadAll()
	if err != nil {
		t.Fatalf("%v: %q", err, body)
	}
	return recs
}

// Every table through the app and the API (M15, issue #21).
func TestExportTables(t *testing.T) {
	e, b := signedIn(t)
	p, _ := harborInvoice(t, e, b) // INV-2026-001, $1,000, issued 2026-03-01, client Harbor Cafe
	b.post(p+"/payments", payValues("2026-04-05", "400", "e-transfer"))
	harbor, _ := e.db.ListClients(t.Context(), store.ClientFilter{})
	e.db.CreateProject(t.Context(), store.Project{ClientID: harbor[0].ID, Name: "Website", Code: "WEB"}, e.clock.Now())
	archived := newClient(t, e, store.Client{Name: "Old Co", Currency: "EUR"})
	e.db.SetClientArchived(t.Context(), archived.ID, true, e.clock.Now())
	// A two-line draft: left out of invoices and lines.
	b.post("/invoices", invoiceValues(harbor[0].ID, "2026-03-15", "", "fixed|Draft work|||50|0"))

	r := b.get("/export/clients.csv?from=2030-01-01") // dates don't apply to clients
	expect(t, r, 200, "")
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="clients-2026-12-15.csv"` {
		t.Errorf("disposition %q", cd)
	}
	recs := readCSV(t, r.body)
	if len(recs) != 3 || recs[1][0] != "Harbor Cafe" || recs[1][3] != "ap@harborcafe.example" || recs[1][6] != "USD" ||
		recs[1][7] != "30" || recs[2][0] != "Old Co" || recs[2][6] != "EUR" || recs[2][10] != "2026-12-15" {
		t.Errorf("clients %q", recs)
	}

	recs = readCSV(t, b.get("/export/projects.csv").body)
	if len(recs) != 2 || strings.Join(recs[1], "|") != "Harbor Cafe||Website|WEB|||2026-12-15" {
		t.Errorf("projects %q", recs)
	}

	r = b.get("/export/invoice_lines.csv?from=2026-03-01&to=2026-03-31")
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="invoice-lines-2026-03-01-to-2026-03-31.csv"` {
		t.Errorf("disposition %q", cd)
	}
	recs = readCSV(t, r.body)
	if len(recs) != 2 || strings.Join(recs[1], "|") != "INV-2026-001|Harbor Cafe||2026-03-01|USD|1|Website work|fixed|1||1000.00|0|1000.00" {
		t.Errorf("lines %q", recs)
	}

	// Everything in one zip, the date range applied to the dated tables.
	r = b.get("/export/all.zip?from=2026-04-01")
	expect(t, r, 200, "")
	if ct, cd := r.header.Get("Content-Type"), r.header.Get("Content-Disposition"); ct != "application/zip" ||
		cd != `attachment; filename="tinvoice-export-from-2026-04-01.zip"` {
		t.Errorf("zip %q %q", ct, cd)
	}
	files := unzip(t, []byte(r.body))
	if len(files) != 6 || !strings.Contains(files["README.txt"], "invoice_lines.csv") {
		t.Errorf("zip files %v", keys(files))
	}
	if n := len(readCSV(t, files["invoices.csv"])); n != 1 { // issued in March: outside the range
		t.Errorf("zip invoices rows %d", n)
	}
	if n := len(readCSV(t, files["payments.csv"])); n != 2 {
		t.Errorf("zip payments rows %d", n)
	}
	if n := len(readCSV(t, files["clients.csv"])); n != 3 {
		t.Errorf("zip clients rows %d", n)
	}

	// The API serves the same files, with a read-only token.
	tok := createToken(t, b, "accounting", "never")
	r = e.apiGet(t, tok, "/api/v1/export/invoices.csv?to=2026-12-31")
	expect(t, r, 200, "")
	if want := b.get("/export/invoices.csv?to=2026-12-31").body; r.body != want {
		t.Errorf("API invoices.csv differs:\n%q\n%q", r.body, want)
	}
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="invoices-to-2026-12-31.csv"` {
		t.Errorf("API disposition %q", cd)
	}
	r = e.apiGet(t, tok, "/api/v1/export/all.zip")
	if len(unzip(t, []byte(r.body))) != 6 {
		t.Error("API zip")
	}
	apiErr(t, e.apiGet(t, tok, "/api/v1/export/users.csv"), 404, api.CodeNotFound)
	r = e.apiGet(t, tok, "/api/v1/export/payments.csv?from=2026-05-01&to=2026-04-01")
	apiErr(t, r, 400, api.CodeBadRequest)
	if f := decode[api.Error](t, r).Error.Fields; f["to"] == "" {
		t.Errorf("fields %v", f)
	}
	apiErr(t, e.apiGet(t, "", "/api/v1/export/clients.csv"), 401, api.CodeUnauthorized)

	// Signed out: nothing.
	expect(t, e.browser().get("/export/all.zip"), 303, "/login?next=%2Fexport%2Fall.zip")
}

func unzip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		c, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(c)
	}
	return out
}

func keys(m map[string]string) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	return k
}
