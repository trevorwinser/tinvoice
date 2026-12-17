package web

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/store"
)

func TestInvoiceLifecycle(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	st, _ := e.db.GetSettings(ctx)
	st.BusinessName = "Acme Consulting"
	e.db.UpdateSettings(ctx, st)
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "rate|Support|7.5|hrs|120|13", "fixed|Setup|||250|13"))
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	p := fmt.Sprintf("/invoices/%d", id)

	// PRD I5: a draft's PDF is a watermarked preview with no number.
	r = b.get(p + "/pdf")
	expect(t, r, 200, "")
	if !strings.HasPrefix(r.body, "%PDF") || r.header.Get("Content-Type") != "application/pdf" ||
		!strings.Contains(r.header.Get("Content-Disposition"), fmt.Sprintf("draft-%d.pdf", id)) {
		t.Errorf("draft pdf: %q %v", r.body[:min(len(r.body), 10)], r.header)
	}
	r = b.get(p)
	contains(t, r, ">Finalize<", "Preview PDF", "Delete this draft")
	// Finalize sits at the bottom of the draft, just above Delete this draft.
	if fi, di := strings.Index(r.body, ">Finalize<"), strings.Index(r.body, "Delete this draft"); fi < strings.Index(r.body, "Total") || fi > di {
		t.Errorf("Finalize at %d, Delete at %d", fi, di)
	}
	notContains(t, r, "Mark as sent", "Finalize &amp; send", "/mark-sent", "Send via Gmail") // one way to finalize

	// Confirm first; the page shows the number it will get.
	r = b.get(p + "/finalize")
	expect(t, r, 200, "")
	contains(t, r, "Finalize as INV-2026-001", "can't be changed")
	expect(t, b.post(p+"/finalize", url.Values{}), 303, p+"?done=finalized#send")

	file := filepath.Join(e.pdfs, "INV-2026-001.pdf")
	stored, err := os.ReadFile(file)
	if err != nil || !strings.HasPrefix(string(stored), "%PDF") {
		t.Fatalf("stored pdf: %v", err)
	}
	r = b.get(p + "?done=finalized")
	contains(t, r, "INV-2026-001", "status-finalized", "Finalized.", "Void this invoice", `href="`+p+`/pdf"`)
	// "Mark as sent" is step 3 of the checklist, and appears nowhere else.
	if strings.Count(r.body, "Mark as sent") != 1 || strings.Contains(r.body, "/mark-sent") {
		t.Error("Mark as sent should appear once, as checklist step 3")
	}
	notContains(t, r, "Delete this draft", ">Finalize<", p+"/finalize", p+"/edit")

	// The finalized PDF is the stored file, whatever changes later.
	r = b.get(p + "/pdf")
	expect(t, r, 200, "")
	if r.body != string(stored) || !strings.Contains(r.header.Get("Content-Disposition"), `filename="INV-2026-001.pdf"`) {
		t.Errorf("finalized pdf differs or misnamed: %v", r.header)
	}
	lake.Name = "Renamed Clinic"
	e.db.UpdateClient(ctx, lake, e.clock.Now())
	contains(t, b.get(p), "Lakeside Clinic")

	// Locked: lifecycle POSTs that would change it are refused.
	expect(t, b.post(p+"/finalize", url.Values{}), 409, "")
	expect(t, b.post(p, invoiceValues(lake.ID, "2026-03-10", "", "fixed|Changed|||1|0")), 409, "")
	expect(t, b.get(p+"/finalize"), 303, p)

	// Marked sent without the other steps (after the warning), once.
	expect(t, b.post(p+"/send/confirm", url.Values{"force": {"1"}}), 303, p+"?done=sent#send")
	contains(t, b.get(p), "status-sent", "marked by hand")
	expect(t, b.post(p+"/send/confirm", url.Values{"force": {"1"}}), 409, "")

	// PRD P3: void needs a reason, keeps the number, happens once.
	r = b.post(p+"/void", url.Values{"reason": {"  "}})
	expect(t, r, 422, "")
	contains(t, r, "Say why it", "wasn't voided")
	expect(t, b.post(p+"/void", url.Values{"reason": {"Billed the wrong client"}}), 303, p+"?done=voided")
	r = b.get(p)
	contains(t, r, "INV-2026-001", "status-void", "Billed the wrong client")
	notContains(t, r, "Void this invoice", "Mark as sent")
	expect(t, b.post(p+"/void", url.Values{"reason": {"again"}}), 409, "")

	// A voided number isn't reused; a draft can't be marked sent before it's finalized.
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-04-01", "", "fixed|Fee|||100|0"))
	id2 := idFrom(t, r.location, "/invoices/", "?done=saved")
	p2 := fmt.Sprintf("/invoices/%d", id2)
	expect(t, b.post(p2+"/send/confirm", url.Values{"force": {"1"}}), 409, "")
	expect(t, b.post(p2+"/finalize", url.Values{}), 303, p2+"?done=finalized#send")
	expect(t, b.post(p2+"/send/confirm", url.Values{"force": {"1"}}), 303, p2+"?done=sent#send")
	inv, _ := e.db.GetInvoice(ctx, id2)
	if inv.Number != "INV-2026-002" || inv.SentAt == nil || inv.SentMethod != "manual" {
		t.Errorf("sent = %+v", inv)
	}
	expect(t, b.post(p2+"/void", url.Values{"reason": {"x"}}), 303, p2+"?done=voided")

	// Drafts are deleted, not voided.
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-04-01", "", "fixed|Fee|||100|0"))
	p3 := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	expect(t, b.post(p3+"/void", url.Values{"reason": {"x"}}), 409, "")

	// A missing PDF file is reported, not regenerated.
	os.Remove(file)
	r = b.get(p + "/pdf")
	expect(t, r, 500, "")
	contains(t, r, "PDF file missing")
}

// Credits are fixed lines; a rate line needs a positive quantity and a
// rate of zero or more. An untaxed invoice has no Tax column.
func TestRateLineRulesAndTaxColumn(t *testing.T) {
	e, b := signedIn(t)
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "rate|Support|0|hrs|-1000|0"))
	expect(t, r, 422, "")
	contains(t, r, "Enter a quantity above 0.", "A rate can&#39;t be negative")
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "rate|Support|-2|hrs|100|0"))
	contains(t, r, "Enter a quantity above 0.")

	r = b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "rate|Support|2|hrs|0|0", "fixed|Credit|||-50|0"))
	p := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	r = b.get(p)
	contains(t, r, "-$50.00")
	notContains(t, r, `<th class="num">Tax</th>`)
}

func TestFinalizeRefused(t *testing.T) {
	e, b := signedIn(t)
	lake := newClient(t, e, store.Client{Name: "Lakeside Clinic"})

	// No lines: the confirm page says why and offers no button.
	r := b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", ""))
	p := fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	r = b.get(p + "/finalize")
	contains(t, r, "add at least one line")
	notContains(t, r, "Finalize as")
	expect(t, b.post(p+"/finalize", url.Values{}), 422, "")

	// A negative total.
	r = b.post("/invoices", invoiceValues(lake.ID, "2026-03-10", "", "fixed|Refund|||-50|0"))
	p = fmt.Sprintf("/invoices/%d", idFrom(t, r.location, "/invoices/", "?done=saved"))
	contains(t, b.post(p+"/finalize", url.Values{}), "negative total")
	if files, _ := os.ReadDir(e.pdfs); len(files) != 0 {
		t.Errorf("files written: %v", files)
	}

	expect(t, b.get("/invoices/9999/pdf"), 404, "")
	expect(t, b.post("/invoices/9999/finalize", url.Values{}), 404, "")
}

func TestLifecycleNeedsSignIn(t *testing.T) {
	e, _ := signedIn(t)
	anon := e.browser()
	for _, p := range []string{"/invoices/1/pdf", "/invoices/1/finalize"} {
		if r := anon.get(p); r.status != 303 || !strings.HasPrefix(r.location, "/login") {
			t.Errorf("GET %s: %d %s", p, r.status, r.location)
		}
	}
	for _, p := range []string{"/invoices/1/finalize", "/invoices/1/send/confirm", "/invoices/1/void"} {
		if r := anon.post(p, url.Values{}); r.status != 303 || r.location != "/login" {
			t.Errorf("POST %s: %d %s", p, r.status, r.location)
		}
	}
}
