package web

import (
	"archive/zip"
	"bytes"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportPage(t *testing.T) {
	_, b := signedIn(t)
	r := b.get("/settings/data")
	expect(t, r, 200, "")
	contains(t, r, "Export to CSV", `action="/export/all.zip"`, `formaction="/export/invoices.csv"`,
		`formaction="/export/payments.csv"`, `formaction="/export/invoice_lines.csv"`, `formaction="/export/clients.csv"`,
		`formaction="/export/projects.csv"`, `href="/settings/backup"`, `href="/settings/data" aria-current="page"`)

	for _, c := range []struct{ path, field, want string }{
		{"/export/invoices.csv?from=2026-3-1", `value="2026-3-1"`, "Use YYYY-MM-DD"},
		{"/export/invoices.csv?from=2026-04-01&to=2026-03-01", `value="2026-03-01"`, "The end date is before the start date."},
		{"/export/payments.csv?to=nope", `value="nope"`, "Use YYYY-MM-DD"},
		{"/export/all.zip?to=nope", `value="nope"`, "Use YYYY-MM-DD"},
	} {
		r := b.get(c.path)
		expect(t, r, 422, "")
		contains(t, r, c.want, c.field)
	}
	expect(t, b.get("/export/secrets.csv"), 404, "")
	expect(t, b.get("/export/invoices.zip"), 404, "")
}

// The PRD D3 example through the app: March invoices, April payments.
func TestExportCSV(t *testing.T) {
	e, b := signedIn(t)
	p, _ := harborInvoice(t, e, b) // INV-2026-001, $1,000, issued 2026-03-01
	b.post(p+"/send/confirm", url.Values{"force": {"1"}})
	b.post(p+"/payments", payValues("2026-04-05", "400", "e-transfer"))
	b.post(p+"/payments", payValues("2026-04-20", "600", "=cmd"))
	// A draft in March: left out.
	b.post("/invoices", invoiceValues(1, "2026-03-15", "", "fixed|Draft work|||50|0"))

	r := b.get("/export/invoices.csv?from=2026-03-01&to=2026-03-31")
	expect(t, r, 200, "")
	if ct := r.header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("type = %q", ct)
	}
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="invoices-2026-03-01-to-2026-03-31.csv"` {
		t.Errorf("disposition = %q", cd)
	}
	want := "\uFEFFnumber,status,client,issue_date,due_date,sent_date,currency,subtotal,discount,tax,total,paid,balance,voided_date,void_reason,po_number,project\r\n" +
		"INV-2026-001,paid,Harbor Cafe,2026-03-01,2026-03-31,2026-12-15,USD,1000.00,0.00,0.00,1000.00,1000.00,0.00,,,,\r\n"
	if r.body != want {
		t.Errorf("invoices.csv =\n%q\nwant\n%q", r.body, want)
	}
	// Outside the range: header only.
	if r := b.get("/export/invoices.csv?from=2026-04-01"); strings.Count(r.body, "\r\n") != 1 {
		t.Errorf("april invoices = %q", r.body)
	}

	r = b.get("/export/payments.csv?from=2026-04-01&to=2026-04-30")
	want = "\uFEFFinvoice_number,client,paid_on,amount,currency,method,note\r\n" +
		"INV-2026-001,Harbor Cafe,2026-04-05,400.00,USD,e-transfer,\r\n" +
		"INV-2026-001,Harbor Cafe,2026-04-20,600.00,USD,'=cmd,\r\n"
	if r.body != want {
		t.Errorf("payments.csv =\n%q\nwant\n%q", r.body, want)
	}
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="payments-2026-04-01-to-2026-04-30.csv"` {
		t.Errorf("disposition = %q", cd)
	}
	if cd := b.get("/export/payments.csv").header.Get("Content-Disposition"); cd != `attachment; filename="payments-2026-12-15.csv"` {
		t.Errorf("open disposition = %q", cd)
	}
}

func TestBackupDownload(t *testing.T) {
	e, b := signedIn(t)
	harborInvoice(t, e, b) // a finalized PDF
	os.WriteFile(filepath.Join(e.uploads, "logo.png"), []byte("png"), 0o644)

	r := b.get("/settings/backup")
	expect(t, r, 200, "")
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="tinvoice-backup-2026-12-15.zip"` {
		t.Errorf("disposition = %q", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(r.body)), int64(len(r.body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		n, _ := io.Copy(io.Discard, rc)
		rc.Close()
		got[f.Name] = int(n)
	}
	for _, name := range []string{"tinvoice.db", "uploads/logo.png", "pdfs/INV-2026-001.pdf"} {
		if got[name] == 0 {
			t.Errorf("zip lacks %s: %v", name, got)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(e.dataDir, ".backup-*")); len(m) != 0 {
		t.Errorf("temp left: %v", m)
	}

	// Signed out: no backup.
	anon := e.browser()
	expect(t, anon.get("/settings/backup"), 303, "/login?next=%2Fsettings%2Fbackup")
	expect(t, anon.get("/export/invoices.csv"), 303, "/login?next=%2Fexport%2Finvoices.csv")
}
