package web

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/gmail"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// harborInvoice sets up the PRD E1 example: Your Studio invoicing Harbor
// Cafe (contact Sam) for $1,000.00 due 2026-03-31, finalized as
// INV-2026-001. It returns the invoice's path.
func harborInvoice(t *testing.T, e *env, b *browser) (string, int64) {
	t.Helper()
	ctx := context.Background()
	st, _ := e.db.GetSettings(ctx)
	st.BusinessName, st.BusinessEmail, st.BCCSelf = "Your Studio", "me@yourstudio.example", true
	e.db.UpdateSettings(ctx, st)
	harbor := newClient(t, e, store.Client{Name: "Harbor Cafe", ContactName: "Sam", Emails: []string{"ap@harborcafe.example"}})
	r := b.post("/invoices", invoiceValues(harbor.ID, "2026-03-01", "2026-03-31", "fixed|Website work|||1000|0"))
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	p := fmt.Sprintf("/invoices/%d", id)

	// Finalizing lands on the send panel.
	expect(t, b.post(p+"/finalize", url.Values{}), 303, p+"?done=finalized#send")
	return p, id
}

func TestSendChecklistPRD(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	p, id := harborInvoice(t, e, b)

	// The panel is filled in from the client and the templates (PRD E1 example).
	r := b.get(p)
	contains(t, r, "Send via Gmail", `value="ap@harborcafe.example"`, `value="Invoice INV-2026-001 from Your Studio"`,
		"Hi Sam,", "invoice INV-2026-001 for $1,000.00, due 2026-03-31", `name="bcc_self" value="1" checked`,
		`target="_blank"`, p+"/pdf?for=send")

	// Ticking "sent" first asks before going ahead.
	r = b.post(p+"/send/confirm", url.Values{"sent": {"1"}})
	expect(t, r, 200, "")
	contains(t, r, "You haven&#39;t downloaded the PDF or opened the Gmail draft yet.", `name="force" value="1"`)

	// Step 1: the PDF downloads as INV-2026-001.pdf and the step is recorded.
	r = b.get(p + "/pdf?for=send")
	expect(t, r, 200, "")
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="INV-2026-001.pdf"` {
		t.Errorf("disposition = %q", cd)
	}
	inv, _ := e.db.GetInvoice(ctx, id)
	if inv.PDFDownloadedAt == nil {
		t.Fatal("step 1 not recorded")
	}
	contains(t, b.get(p), `class="step done" id="step-pdf"`, "2026-12-15 12:00")

	// Step 2: bad recipients come back marked; good ones go to Gmail.
	send := url.Values{"to": {"ap@harborcafe.example"}, "cc": {""}, "bcc_self": {"1"},
		"subject": {"Invoice INV-2026-001 from Your Studio"}, "body": {"Hi Sam,\n\nPlease find attached invoice INV-2026-001."}}
	bad := url.Values{"to": {""}, "cc": {"nope"}, "subject": {""}, "body": {"x"}}
	r = b.post(p+"/send/compose", bad)
	expect(t, r, 422, "")
	contains(t, r, "Gmail wasn't opened", "Add at least one address.", "isn&#39;t a valid email address", "Add a subject.")

	e.clock.Advance(time.Minute)
	r = b.post(p+"/send/compose", send)
	want, _ := gmail.Compose{To: []string{"ap@harborcafe.example"}, BCC: []string{"me@yourstudio.example"},
		Subject: send.Get("subject"), Body: send.Get("body")}.URL()
	expect(t, r, 303, want)
	inv, _ = e.db.GetInvoice(ctx, id)
	if inv.ComposeOpenedAt == nil || inv.SentSubject != send.Get("subject") ||
		!reflect.DeepEqual(inv.SentTo, &store.Recipients{To: []string{"ap@harborcafe.example"}, BCC: []string{"me@yourstudio.example"}}) {
		t.Errorf("step 2 = %+v %+v", inv.ComposeOpenedAt, inv.SentTo)
	}

	// Step 3, both steps done: sent, with the record shown instead of the panel.
	e.clock.Advance(2 * time.Minute)
	expect(t, b.post(p+"/send/confirm", url.Values{"sent": {"1"}}), 303, p+"?done=sent#send")
	r = b.get(p)
	contains(t, r, "status-sent", "Send record", "2026-12-15 12:00", "2026-12-15 12:01", "2026-12-15 12:03, via the checklist",
		"ap@harborcafe.example", "me@yourstudio.example", "Invoice INV-2026-001 from Your Studio")
	notContains(t, r, "Send via Gmail", "Mark as sent")

	// The record is closed: repeats are refused, and the PDF is just a download.
	expect(t, b.post(p+"/send/confirm", url.Values{"force": {"1"}}), 409, "")
	expect(t, b.post(p+"/send/compose", send), 409, "")
	expect(t, b.get(p+"/pdf?for=send"), 200, "")
	if after, _ := e.db.GetInvoice(ctx, id); !after.PDFDownloadedAt.Equal(*inv.PDFDownloadedAt) {
		t.Error("download after sending changed the record")
	}
}

func TestSendChecklistEdges(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	p, id := harborInvoice(t, e, b)

	// Sent anyway, after the warning: recorded as manual, steps blank.
	expect(t, b.post(p+"/send/confirm", url.Values{"force": {"1"}}), 303, p+"?done=sent#send")
	inv, _ := e.db.GetInvoice(ctx, id)
	if inv.SentMethod != "manual" || inv.PDFDownloadedAt != nil {
		t.Errorf("forced = %+v", inv)
	}

	// A broken template is reported in the panel; the fields stay editable.
	e.db.W.Exec("UPDATE settings SET email_subject_tmpl = '{{.Nope}}'")
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-01", "", "fixed|Fee|||10|0"))
	p2 := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	b.post(p2+"/finalize", url.Values{})
	r = b.get(p2)
	contains(t, r, "Your email template didn&#39;t work", "Nope", `id="send-subject"`)

	// No business email: no BCC option, and a pointer to settings.
	contains(t, r, "BCC me (me@yourstudio.example)")
	st, _ := e.db.GetSettings(ctx)
	if st.BusinessEmail == "" {
		t.Fatal("setup changed")
	}
	st.BusinessEmail = ""
	e.db.UpdateSettings(ctx, st)
	r = b.get(p2)
	contains(t, r, "to BCC yourself")
	notContains(t, r, "BCC me (")

	// Too long for a Gmail URL.
	r = b.post(p2+"/send/compose", url.Values{"to": {"a@b.example"}, "subject": {"x"}, "body": {strings.Repeat("long text ", 1000)}})
	expect(t, r, 422, "")
	contains(t, r, "too long to open in Gmail")

	// Drafts and void invoices have no checklist.
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-03-01", "", "fixed|Fee|||10|0"))
	p3 := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	expect(t, b.post(p3+"/send/compose", url.Values{"to": {"a@b.example"}, "subject": {"x"}}), 409, "")
	b.post(p2+"/void", url.Values{"reason": {"x"}})
	notContains(t, b.get(p2), "Send via Gmail")
	expect(t, b.post(p2+"/send/confirm", url.Values{"force": {"1"}}), 409, "")

	// The CSP lets the compose form's redirect reach Gmail.
	if csp := b.get(p).header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://mail.google.com") {
		t.Errorf("csp = %q", csp)
	}
}

func clientValues(name, code string) url.Values {
	return url.Values{"name": {name}, "code": {code}, "emails": {""}}
}

func TestClientCodesAndNumbers(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()

	// Optional while the format has no {CLIENT}.
	expect(t, b.post("/clients", clientValues("No Code Ltd", "")), 303, "")
	r := b.post("/clients", clientValues("Bad", "a"))
	expect(t, r, 422, "")
	contains(t, r, "Use 2 to 10 letters or digits")

	// Switch to per-client numbers: Settings hides the shared next number.
	v := invoicingValues(map[string]string{"number_format": "{CLIENT}-{YYYY}-{SEQ:3}"})
	expect(t, b.post("/settings/invoicing", v), 303, "/settings/invoicing?done=saved")
	r = b.get("/settings/invoicing")
	contains(t, r, "ACME-2026-001", "set a client's code")
	notContains(t, r, `id="next_seq"`)

	// Now a code is required, unique, and stored uppercase.
	r = b.post("/clients", clientValues("Thin Ice Management", ""))
	expect(t, r, 422, "")
	contains(t, r, "Give this client a code")
	r = b.post("/clients", clientValues("Thin Ice Management", "tim"))
	expect(t, r, 303, "")
	tim := idFrom(t, r.location, "/clients/", "?done=created")
	r = b.post("/clients", clientValues("Tim Hortons", "TIM"))
	expect(t, r, 422, "")
	contains(t, r, "Another client already uses this code.")

	// The edit page shows the client's next number; it can be set.
	edit := fmt.Sprintf("/clients/%d", tim)
	r = b.get(edit + "/edit")
	contains(t, r, `value="TIM"`, "TIM-2026-001", `id="next_seq"`)
	form := clientValues("Thin Ice Management", "TIM")
	form.Set("next_seq", "7")
	expect(t, b.post(edit, form), 303, edit+"?done=saved")
	if n, _ := e.db.NextSeq(ctx, store.SeqKey{Client: tim, Scope: 2026}); n != 7 {
		t.Errorf("next = %d", n)
	}

	// Finalizing uses the code; then the code is locked.
	r = b.post("/invoices", invoiceValues(tim, "2026-03-01", "", "fixed|Fee|||100|0"))
	p := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	contains(t, b.get(p+"/finalize"), "Finalize as TIM-2026-007")
	b.post(p+"/finalize", url.Values{})
	contains(t, b.get(p), "TIM-2026-007")
	contains(t, b.get(edit+"/edit"), "readonly", "so it can't change")
	r = b.post(edit, clientValues("Thin Ice Management", "TIMX"))
	expect(t, r, 422, "")
	contains(t, r, "can&#39;t change")

	// A client with no code can't be finalized until it has one.
	clients, _ := e.db.ListClients(ctx, store.ClientFilter{Q: "No Code"})
	r = b.post("/invoices", invoiceValues(clients[0].ID, "2026-03-01", "", "fixed|Fee|||100|0"))
	p = fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	r = b.get(p + "/finalize")
	contains(t, r, "this client has none yet", fmt.Sprintf("/clients/%d/edit", clients[0].ID))
	notContains(t, r, "Finalize as")
	expect(t, b.post(p+"/finalize", url.Values{}), 422, "")
}

func TestSendPanelExtras(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	p, _ := harborInvoice(t, e, b)

	// Step 3 is one button, no checkbox; the client-side checks have their slots.
	r := b.get(p)
	contains(t, r, "3. Mark as sent", `data-for="to"`, `data-for="subject"`)
	notContains(t, r, "Delivered it some other way", "/mark-sent")
	notContains(t, r, `type="checkbox" name="sent"`)
	// The page loads app.js, which does the ticking and the on-page checks.
	contains(t, r, `<script src="/static/app.js?v=`)

	// BCC on without a business email: a warning, and saving still works.
	st, _ := e.db.GetSettings(ctx)
	st.BusinessEmail = ""
	e.db.UpdateSettings(ctx, st)
	contains(t, b.get("/settings/email"), "alert warning", "BCC myself")

	// Units: the default, then units already used.
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	b.post("/invoices", invoiceValues(lake.ID, "2026-03-01", "", "rate|Visits|2|visits|50|0", "rate|Calls|1|calls|50|0", "rate|Calls|1|Calls|50|0"))
	r = b.get("/invoices/new")
	contains(t, r, `list="unit-options"`, `<datalist id="unit-options"><option value="hrs"></option><option value="visits"></option><option value="calls"></option></datalist>`)

	// The list lives in Settings → Invoicing, where it can be edited.
	contains(t, b.get("/settings/invoicing"), `<textarea id="units" name="units" rows="5" spellcheck="false">hrs
visits
calls</textarea>`)
	v := invoicingValues(map[string]string{"units": "hrs\nDays\n\ndays\nsessions", "next_seq": "2"})
	expect(t, b.post("/settings/invoicing", v), 303, "/settings/invoicing?done=saved")
	if st, _ := e.db.GetSettings(ctx); !reflect.DeepEqual(st.Units, []string{"hrs", "Days", "sessions"}) {
		t.Errorf("units = %q", st.Units)
	}
	r = b.post("/settings/invoicing", invoicingValues(map[string]string{"units": strings.Repeat("x", 21), "next_seq": "2"}))
	expect(t, r, 422, "")
	contains(t, r, "keep each unit to 20 characters")
}

func TestFreshInstallNumbersPerClient(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	if e.freshFormat != "{CLIENT}-{YYYY}-{SEQ}" {
		t.Fatalf("a new install starts with %q", e.freshFormat)
	}
	if _, err := e.db.W.ExecContext(ctx, `UPDATE settings SET number_format = ?`, e.freshFormat); err != nil {
		t.Fatal(err)
	}

	// Settings shows the format; a client needs a code.
	contains(t, b.get("/settings/invoicing"), `value="{CLIENT}-{YYYY}-{SEQ}"`)
	r := b.post("/clients", clientValues("Linux Foundation", ""))
	expect(t, r, 422, "")
	contains(t, r, "Give this client a code")
	r = b.post("/clients", clientValues("Linux Foundation", "lf"))
	expect(t, r, 303, "")
	lf := idFrom(t, r.location, "/clients/", "?done=created")

	// The first invoice of the year is LF-2026-1.
	r = b.post("/invoices", invoiceValues(lf, "2026-03-01", "", "fixed|Fee|||100|0"))
	p := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	contains(t, b.get(p+"/finalize"), "Finalize as LF-2026-1")
	b.post(p+"/finalize", url.Values{})
	contains(t, b.get(p), "LF-2026-1")
}
