package web

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/store"
)

// signedIn returns a browser that has completed setup.
func signedIn(t *testing.T) (*env, *browser) {
	t.Helper()
	e := newEnv(t)
	b := e.browser()
	expect(t, b.setup("me", goodPassword), 303, "/?done=welcome")
	return e, b
}

func (b *browser) upload(path, field, filename string, data []byte) resp {
	b.e.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile(field, filename)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest(http.MethodPost, b.e.srv.URL+path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return b.do(req)
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.NRGBA{R: 36, G: 87, B: 197, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func notContains(t *testing.T, r resp, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if strings.Contains(r.body, s) {
			t.Errorf("body unexpectedly contains %q", s)
		}
	}
}

func TestM5PagesNeedSignIn(t *testing.T) {
	e, _ := signedIn(t)
	anon := e.browser()
	for _, p := range []string{"/clients", "/clients/new", "/clients/1", "/settings/business", "/settings/invoicing",
		"/settings/email", "/settings/about", "/settings/logo"} {
		r := anon.get(p)
		if r.status != 303 || !strings.HasPrefix(r.location, "/login") {
			t.Errorf("GET %s signed out: %d %q", p, r.status, r.location)
		}
	}
	for _, p := range []string{"/clients", "/clients/1", "/clients/1/archive", "/settings/business", "/settings/logo", "/settings/logo/delete"} {
		if r := anon.post(p, url.Values{}); r.status != 303 || r.location != "/login" {
			t.Errorf("POST %s signed out: %d %q", p, r.status, r.location)
		}
	}
}

func TestSettingsBusiness(t *testing.T) {
	e, b := signedIn(t)
	expect(t, b.get("/settings"), 303, "/settings/business")

	r := b.post("/settings/business", url.Values{
		"business_name": {"Your Studio"}, "business_email": {"not an email"}, "business_address": {"1 Main St\r\nToronto"},
	})
	expect(t, r, 422, "")
	contains(t, r, "Enter an email address", `value="Your Studio"`, "1 Main St\nToronto")

	r = b.post("/settings/business", url.Values{
		"business_name": {"  Your Studio  "}, "business_email": {"me@studio.example"}, "business_address": {"1 Main St\r\nToronto"},
		"business_phone": {"+1 416 555 0100"}, "business_tax_id": {"123456789 RT0001"}, "payment_instructions": {"E-transfer to me@studio.example"},
		"business_name_extra": {"ignored"},
	})
	expect(t, r, 303, "/settings/business?done=saved")
	st, _ := e.db.GetSettings(context.Background())
	if st.BusinessName != "Your Studio" || st.BusinessAddress != "1 Main St\nToronto" || st.BusinessTaxID != "123456789 RT0001" {
		t.Errorf("saved: %+v", st)
	}
	r = b.get("/settings/business?done=saved")
	contains(t, r, "Saved.", `value="Your Studio"`, "E-transfer to me@studio.example")

	// Long values are refused with their length.
	r = b.post("/settings/business", url.Values{"business_name": {strings.Repeat("x", 201)}})
	expect(t, r, 422, "")
	contains(t, r, "at most 200 characters (this is 201)")
}

func TestLogoUpload(t *testing.T) {
	e, b := signedIn(t)
	pngBytes := testPNG(t, 300, 120)

	// A renamed .exe: the name says PNG, the bytes say otherwise.
	exe := append([]byte("MZ\x90\x00\x03\x00\x00\x00"), bytes.Repeat([]byte{0}, 600)...)
	r := b.upload("/settings/logo", "logo", "logo.png", exe)
	expect(t, r, 422, "")
	contains(t, r, "Only PNG and JPEG")

	// Too big: over 1 MB.
	r = b.upload("/settings/logo", "logo", "big.png", append(pngBytes, bytes.Repeat([]byte{0}, 1<<20)...))
	expect(t, r, 422, "")
	contains(t, r, "larger than 1 MB")

	// PNG header but garbage after it.
	r = b.upload("/settings/logo", "logo", "broken.png", append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...))
	expect(t, r, 422, "")
	contains(t, r, "couldn&#39;t be read")

	// Absurd dimensions.
	r = b.upload("/settings/logo", "logo", "huge.png", testPNG(t, 4001, 10))
	expect(t, r, 422, "")
	contains(t, r, "4001×10 pixels")

	if r := b.post("/settings/logo", url.Values{}); r.status != 422 {
		t.Errorf("no file: %d", r.status)
	}
	if entries, _ := os.ReadDir(e.uploads); len(entries) != 0 {
		t.Fatalf("rejected uploads left files: %v", entries)
	}

	// A real PNG, even named .exe, is stored as logo.png.
	expect(t, b.upload("/settings/logo", "logo", "logo.exe", pngBytes), 303, "/settings/business?done=logo")
	if got, _ := os.ReadFile(filepath.Join(e.uploads, "logo.png")); !bytes.Equal(got, pngBytes) {
		t.Fatal("logo.png not written")
	}
	r = b.get("/settings/logo")
	if r.status != 200 || r.header.Get("Content-Type") != "image/png" || r.body != string(pngBytes) {
		t.Errorf("serve: %d %q", r.status, r.header.Get("Content-Type"))
	}
	contains(t, b.get("/settings/business"), `<img src="/settings/logo?v=`, "Remove logo")

	// Replacing with a JPEG removes the old PNG.
	var jb bytes.Buffer
	jpeg.Encode(&jb, image.NewRGBA(image.Rect(0, 0, 50, 20)), nil)
	expect(t, b.upload("/settings/logo", "logo", "logo.jpeg", jb.Bytes()), 303, "")
	if _, err := os.Stat(filepath.Join(e.uploads, "logo.png")); !os.IsNotExist(err) {
		t.Error("old logo.png kept")
	}
	if r := b.get("/settings/logo"); r.header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("jpeg served as %q", r.header.Get("Content-Type"))
	}

	// Remove.
	expect(t, b.post("/settings/logo/delete", url.Values{}), 303, "/settings/business?done=logoremoved")
	if entries, _ := os.ReadDir(e.uploads); len(entries) != 0 {
		t.Errorf("files left after removal: %v", entries)
	}
	expect(t, b.get("/settings/logo"), 404, "")
	contains(t, b.get("/settings/business"), "No logo yet")
}

func invoicingValues(over map[string]string) url.Values {
	v := url.Values{
		"number_format": {"INV-{YYYY}-{SEQ:3}"}, "next_seq": {"1"}, "default_currency": {"USD"},
		"default_terms_days": {"30"}, "default_tax": {"0"}, "default_line_kind": {"rate"}, "default_unit": {"hrs"},
	}
	for k, val := range over {
		v.Set(k, val)
	}
	return v
}

func TestSettingsInvoicing(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	r := b.get("/settings/invoicing")
	contains(t, r, "INV-2026-001", "Next number for 2026")

	// Each invalid field gets its own message, and nothing is saved.
	r = b.post("/settings/invoicing", invoicingValues(map[string]string{
		"number_format": "INV {YYYY}", "default_currency": "XYZ", "default_terms_days": "400",
		"default_tax": "13.125", "default_line_kind": "hourly",
	}))
	expect(t, r, 422, "")
	contains(t, r, "Nothing was saved", "can&#39;t be used in a number", "Choose a currency", "0 to 365",
		"percentage from 0 to 100", "Choose fixed price", `value="INV {YYYY}"`)
	r = b.post("/settings/invoicing", invoicingValues(map[string]string{"number_format": "INV-{YYYY}"}))
	contains(t, r, "Include {SEQ}")

	// PRD S3: continue numbering from another app.
	r = b.post("/settings/invoicing", invoicingValues(map[string]string{
		"next_seq": "15", "default_currency": "CAD", "default_tax": "13", "default_line_kind": "fixed",
		"default_notes": "Thank you!", "default_footer": "Your Studio · HST 123",
	}))
	expect(t, r, 303, "/settings/invoicing?done=saved")
	st, _ := e.db.GetSettings(ctx)
	if st.DefaultCurrency != "CAD" || st.DefaultTaxBP != 1300 || st.DefaultLineKind != "fixed" || st.DefaultNotes != "Thank you!" {
		t.Errorf("saved: %+v", st)
	}
	if n, _ := e.db.NextSeq(ctx, store.SeqKey{Client: 0, Scope: 2026}); n != 15 {
		t.Errorf("next seq %d", n)
	}
	contains(t, b.get("/settings/invoicing"), "INV-2026-015", `value="13"`)

	// Lowering the number needs confirmation.
	r = b.post("/settings/invoicing", invoicingValues(map[string]string{"next_seq": "3", "default_currency": "CAD"}))
	expect(t, r, 422, "")
	contains(t, r, "lower than the current next number (15)", "Yes, use a lower number")
	v := invoicingValues(map[string]string{"next_seq": "3", "default_currency": "CAD"})
	v.Set("confirm_lower", "1")
	expect(t, b.post("/settings/invoicing", v), 303, "")
	if n, _ := e.db.NextSeq(ctx, store.SeqKey{Client: 0, Scope: 2026}); n != 3 {
		t.Errorf("next seq %d", n)
	}

	// A number already on an invoice is refused outright.
	harbor, _ := e.db.CreateClient(ctx, store.Client{Name: "Harbor Cafe"}, e.clock.Now())
	if _, err := e.db.W.Exec(`INSERT INTO invoices (client_id, number, currency, issue_date, due_date, created_at, updated_at, finalized_at, subtotal_minor, discount_minor, tax_minor, total_minor)
		VALUES (?, 'INV-2026-007', 'CAD', '2026-12-01', '2026-12-31', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z', 0, 0, 0, 0)`, harbor.ID); err != nil {
		t.Fatal(err)
	}
	v = invoicingValues(map[string]string{"next_seq": "7"})
	v.Set("confirm_lower", "1")
	r = b.post("/settings/invoicing", v)
	expect(t, r, 422, "")
	contains(t, r, "INV-2026-007 is already used")

	// A format without a year uses the running sequence (scope 0).
	expect(t, b.post("/settings/invoicing", invoicingValues(map[string]string{"number_format": "{SEQ:4}", "next_seq": "100"})), 303, "")
	if n, _ := e.db.NextSeq(ctx, store.SeqKey{Client: 0, Scope: 0}); n != 100 {
		t.Errorf("scope 0: %d", n)
	}
	r = b.get("/settings/invoicing")
	contains(t, r, "0100")
	notContains(t, r, "Next number for")
}

func TestSettingsEmail(t *testing.T) {
	e, b := signedIn(t)
	b.post("/settings/business", url.Values{"business_name": {"Your Studio"}, "business_email": {"me@studio.example"}})

	r := b.get("/settings/email")
	contains(t, r, "Invoice INV-2026-003 from Your Studio", "Hi Sam,", "BCC myself (me@studio.example)")

	// A typo in a placeholder is caught on save, next to the field.
	r = b.post("/settings/email", url.Values{"subject": {"Invoice {{.Numbr}}"}, "body": {"Hi"}, "action": {"save"}})
	expect(t, r, 422, "")
	contains(t, r, "Subject template", "available: .Number")

	// Preview shows the edit without saving it.
	r = b.post("/settings/email", url.Values{"subject": {"Your invoice {{.Number}}"}, "body": {"Total: {{.Total}}"}, "action": {"preview"}})
	expect(t, r, 200, "")
	contains(t, r, "Your invoice INV-2026-003", "Total: $1,000.00", "not saved yet")
	st, _ := e.db.GetSettings(context.Background())
	if st.EmailSubjectTmpl != "Invoice {{.Number}} from {{.BusinessName}}" {
		t.Error("preview saved the template")
	}

	expect(t, b.post("/settings/email", url.Values{"subject": {"Your invoice {{.Number}}"}, "body": {"Total: {{.Total}}"}, "action": {"save"}}),
		303, "/settings/email?done=saved")
	st, _ = e.db.GetSettings(context.Background())
	if st.EmailSubjectTmpl != "Your invoice {{.Number}}" || st.BCCSelf {
		t.Errorf("saved: %q bcc=%v", st.EmailSubjectTmpl, st.BCCSelf)
	}
}

func TestSettingsAbout(t *testing.T) {
	_, b := signedIn(t)
	contains(t, b.get("/settings/about"), "v-test", "UTC", "2026-12-15 12:00")
}

func TestClientsFlow(t *testing.T) {
	e, b := signedIn(t)
	contains(t, b.get("/clients"), "No clients yet")

	// Validation keeps what was typed.
	r := b.post("/clients", url.Values{"name": {"  "}, "emails": {"ap@harborcafe.example\nnot-an-email"}, "terms_days": {"-1"}, "currency": {"ZZZ"}})
	expect(t, r, 422, "")
	contains(t, r, "Enter the client&#39;s name", "not-an-email", "isn&#39;t a valid email address", "0 to 365", "Choose a currency")

	// Create with overrides (PRD C3).
	r = b.post("/clients", url.Values{
		"name": {"Harbor Cafe"}, "contact_name": {"Sam"},
		"emails":          {"ap@harborcafe.example\r\nSam <sam@harborcafe.example>\r\n\r\n"},
		"billing_address": {"12 Pier Rd\r\nHalifax"}, "currency": {"CAD"}, "terms_days": {"15"},
	})
	expect(t, r, 303, "")
	loc := r.location
	if !strings.HasPrefix(loc, "/clients/") || !strings.HasSuffix(loc, "?done=created") {
		t.Fatalf("location %q", loc)
	}
	detail := strings.TrimSuffix(loc, "?done=created")
	r = b.get(loc)
	contains(t, r, "Client added.", "Harbor Cafe", "sam@harborcafe.example", "CAD", "Net 15", "12 Pier Rd\nHalifax")

	// A second client using the defaults.
	expect(t, b.post("/clients", url.Values{"name": {"Lakeside Clinic"}, "contact_name": {"Dr. Patel"}}), 303, "")
	r = b.get(strings.Replace(detail, "1", "2", 1))
	contains(t, r, "USD (default)", "Net 30 (default)", "add one before sending")

	// List and search.
	r = b.get("/clients")
	contains(t, r, "Harbor Cafe", "Lakeside Clinic", "+1", "Net 15")
	r = b.get("/clients?q=patel")
	contains(t, r, "Lakeside Clinic")
	notContains(t, r, "Harbor Cafe")
	contains(t, b.get("/clients?q=zzz"), "No clients match")

	// Edit: clear the overrides.
	r = b.get(detail + "/edit")
	contains(t, r, "Edit client", `value="Harbor Cafe"`, "ap@harborcafe.example\nsam@harborcafe.example", `value="15"`)
	expect(t, b.post(detail, url.Values{"name": {"Harbour Cafe"}, "emails": {"ap@harborcafe.example"}}), 303, detail+"?done=saved")
	r = b.get(detail)
	contains(t, r, "Harbour Cafe", "USD (default)")
	notContains(t, r, "sam@harborcafe.example")

	// Archive hides it from the list; "show archived" brings it back.
	expect(t, b.post(detail+"/archive", url.Values{"archived": {"1"}}), 303, detail+"?done=archived")
	contains(t, b.get(detail), "This client is archived", "Restore")
	notContains(t, b.get("/clients"), "Harbour Cafe")
	contains(t, b.get("/clients?archived=1"), "Harbour Cafe", "archived")
	expect(t, b.post(detail+"/archive", url.Values{"archived": {"0"}}), 303, detail+"?done=restored")
	contains(t, b.get("/clients"), "Harbour Cafe")

	// Unknown clients.
	for _, p := range []string{"/clients/999", "/clients/abc", "/clients/0", "/clients/999/edit"} {
		expect(t, b.get(p), 404, "")
	}
	expect(t, b.post("/clients/999", url.Values{"name": {"x"}}), 404, "")
	expect(t, b.post("/clients/999/archive", url.Values{"archived": {"1"}}), 404, "")

	// Output is escaped.
	expect(t, b.post("/clients", url.Values{"name": {`<script>alert(1)</script>`}}), 303, "")
	r = b.get("/clients")
	notContains(t, r, "<script>alert(1)</script>")
	contains(t, r, "&lt;script&gt;")
	_ = e
}

func TestSettingsUnsavedPrompt(t *testing.T) {
	_, b := signedIn(t)

	// The settings forms are marked for app.js, which the pages load.
	for p, guard := range map[string]string{
		"/settings/business":  `data-guard="your business details"`,
		"/settings/invoicing": `data-guard="your invoicing settings"`,
		"/settings/email":     `data-guard="your email templates"`,
		"/settings/account":   `data-guard="your new password"`,
	} {
		r := b.get(p)
		contains(t, r, guard, `<script src="/static/app.js?v=`)
		notContains(t, r, "data-unsaved")
	}

	// A failed save re-shows the form as unsaved.
	r := b.post("/settings/business", url.Values{"business_email": {"not an email"}, "next": {"/settings/account"}})
	expect(t, r, 422, "")
	contains(t, r, `data-guard="your business details" data-unsaved`)

	// Save from the prompt goes on to the page the user was heading for.
	ok := url.Values{"business_name": {"Your Studio"}, "next": {"/settings/account"}}
	expect(t, b.post("/settings/business", ok), 303, "/settings/account?done=saved")
	ok.Set("next", "/invoices?status=draft")
	expect(t, b.post("/settings/business", ok), 303, "/invoices?done=saved&status=draft")
	// Only to this site.
	ok.Set("next", "//evil.example/x")
	expect(t, b.post("/settings/business", ok), 303, "/?done=saved")
	r = b.post("/settings/email", url.Values{
		"subject": {"Invoice {{.Number}}"}, "body": {"Hi"}, "next": {"/settings/invoicing"},
	})
	expect(t, r, 303, "/settings/invoicing?done=saved")
}
