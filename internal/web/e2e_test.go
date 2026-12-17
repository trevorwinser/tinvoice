package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// TestEndToEnd walks the whole life of an invoice through HTTP only, the way
// a browser would: setup → settings → client → draft → finalize → send
// checklist → partial payment → paid → dashboard → export → backup, and then
// restores the backup into a second instance.
func TestEndToEnd(t *testing.T) {
	e := newEnv(t)
	b := e.browser()

	// Setup signs you in.
	expect(t, b.setup("me", goodPassword), 303, "/?done=welcome")
	contains(t, b.get("/"), "Welcome, me")

	// Business profile.
	expect(t, b.post("/settings/business", url.Values{
		"business_name": {"Your Studio"}, "business_email": {"me@yourstudio.example"},
		"business_address": {"1 Main St\r\nToronto"}, "payment_instructions": {"E-transfer to me@yourstudio.example"},
	}), 303, "/settings/business?done=saved")

	// A client.
	r := b.post("/clients", url.Values{
		"name": {"Acme Corp"}, "contact_name": {"Jo"}, "emails": {"ap@acme.example"},
	})
	expect(t, r, 303, "")
	clientID := idFrom(t, r.location, "/clients/", "?done=created")

	// A draft with an hourly line (13% tax) and a fixed line.
	r = b.post("/invoices", invoiceValues(clientID, "2026-12-15", "2027-01-14",
		"rate|Design|10|hrs|85|13", "fixed|Hosting|||120|0"))
	expect(t, r, 303, "")
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	p := "/invoices/" + itoa(id)
	r = b.get(p)
	contains(t, r, "Draft", "Design", "Hosting", "$1,080.50")

	// The draft PDF is watermarked on demand.
	if r := b.get(p + "/pdf"); r.status != 200 || !strings.HasPrefix(r.body, "%PDF") {
		t.Fatalf("draft pdf: %d", r.status)
	}

	// Finalize: numbered, locked, on to the send panel.
	expect(t, b.post(p+"/finalize", url.Values{}), 303, p+"?done=finalized#send")
	contains(t, b.get(p), "INV-2026-001", "Send via Gmail", `value="ap@acme.example"`)
	expect(t, b.post(p, invoiceValues(clientID, "2026-12-15", "2027-01-14", "fixed|Changed|||1|0")), 409, "")

	// The checklist: PDF, Gmail, mark as sent.
	r = b.get(p + "/pdf?for=send")
	if r.status != 200 || !strings.HasPrefix(r.body, "%PDF") {
		t.Fatalf("send pdf: %d", r.status)
	}
	r = b.post(p+"/send/compose", url.Values{"to": {"ap@acme.example"}, "cc": {""},
		"subject": {"Invoice INV-2026-001 from Your Studio"}, "body": {"Hi Jo,\n\nAttached."}})
	expect(t, r, 303, "")
	if !strings.HasPrefix(r.location, "https://mail.google.com/") {
		t.Fatalf("compose went to %q", r.location)
	}
	expect(t, b.post(p+"/send/confirm", url.Values{"sent": {"1"}}), 303, p+"?done=sent#send")
	contains(t, b.get(p), "status-sent", "via the checklist")

	// A partial payment, then the rest.
	expect(t, b.post(p+"/payments", payValues("2026-12-15", "500", "e-transfer")), 303, p+"?done=paid#payments")
	contains(t, b.get(p), "status-partially_paid", "$580.50")
	contains(t, b.get("/"), "$580.50") // outstanding on the dashboard
	expect(t, b.post(p+"/payments", payValues("2026-12-15", "580.50", "e-transfer")), 303, p+"?done=paid#payments")
	contains(t, b.get(p), "status-paid")
	contains(t, b.get("/clients/"+itoa(clientID)), "Acme Corp", "INV-2026-001")

	// Export.
	r = b.get("/export/invoices.csv")
	wantInv := "INV-2026-001,paid,Acme Corp,2026-12-15,2027-01-14,2026-12-15,USD,970.00,0.00,110.50,1080.50,1080.50,0.00,,,,\r\n"
	if !strings.HasSuffix(r.body, wantInv) {
		t.Errorf("invoices.csv = %q", r.body)
	}
	r = b.get("/export/payments.csv")
	if !strings.Contains(r.body, "INV-2026-001,Acme Corp,2026-12-15,500.00,USD,e-transfer,\r\n") ||
		!strings.Contains(r.body, "INV-2026-001,Acme Corp,2026-12-15,580.50,USD,e-transfer,\r\n") {
		t.Errorf("payments.csv = %q", r.body)
	}

	// Backup, then restore it into a fresh data directory and a second instance.
	r = b.get("/settings/backup")
	expect(t, r, 200, "")
	restored := t.TempDir()
	unzipTo(t, []byte(r.body), restored)

	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(restored, "tinvoice.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{}); err != nil || n != 0 {
		t.Fatalf("migrate on restore: %d %v", n, err)
	}
	h := New(Deps{
		Store: db, Version: "v-restored", SessionTTL: time.Hour,
		Limiter: auth.NewLimiter(), PasswordParams: cheapParams, Now: e.clock.Now,
		DataDir: restored, UploadsDir: filepath.Join(restored, "uploads"), PDFsDir: filepath.Join(restored, "pdfs"),
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	e2 := &env{t: t, srv: srv, db: db, clock: e.clock}
	b2 := e2.browser()
	expect(t, b2.login("me", goodPassword, "/"), 303, "/")
	contains(t, b2.get(p), "INV-2026-001", "Acme Corp", "status-paid", "Send record")
	if r := b2.get(p + "/pdf"); r.status != 200 || !strings.HasPrefix(r.body, "%PDF") {
		t.Errorf("restored pdf: %d", r.status)
	}
	if r := b2.get("/export/invoices.csv"); !strings.HasSuffix(r.body, wantInv) {
		t.Errorf("restored invoices.csv = %q", r.body)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func unzipTo(t *testing.T, data []byte, dir string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		dst := filepath.Join(dir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(dst, filepath.Clean(dir)+string(os.PathSeparator)) {
			t.Fatalf("zip entry escapes: %s", f.Name)
		}
		os.MkdirAll(filepath.Dir(dst), 0o755)
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(dst)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(out, rc)
		out.Close()
		rc.Close()
	}
}

func TestHelpPages(t *testing.T) {
	e, b := signedIn(t)
	r := b.get("/help")
	expect(t, r, 200, "")
	contains(t, r, `href="/help" aria-current="page"`, "What tinvoice is", "Sending through Gmail",
		"<code>{{.Number}}</code>", `href="/help/acceptance"`, `class="badge status-partially_paid"`)

	r = b.get("/help/acceptance")
	expect(t, r, 200, "")
	contains(t, r, "Acceptance criteria", `<td data-label="ID" class="mono">INV-02</td>`, "$5,005.80",
		"Overall acceptance", "<td>v-test</td>")
	if n := strings.Count(r.body, `data-label="ID"`); n < 40 {
		t.Errorf("only %d criteria", n)
	}

	expect(t, e.browser().get("/help"), 303, "/login?next=%2Fhelp")
}
