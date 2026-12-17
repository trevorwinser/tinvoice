package web

import (
	"context"
	"fmt"
	"net/url"
	"testing"

	"github.com/trevorwinser/tinvoice/internal/store"
)

// projectValues is the project form.
func projectValues(name, code, po string) url.Values {
	return url.Values{"name": {name}, "code": {code}, "default_po": {po}}
}

// m12Client adds Linux Foundation (code LF, default PO PO-100) with the
// project Alpha-Omega (code AO, default PO PO-777) and Website (no code,
// no default PO). It returns their IDs.
func m12Client(t *testing.T, b *browser) (client, ao, web int64) {
	t.Helper()
	v := clientValues("Linux Foundation", "LF")
	v.Set("default_po", "PO-100")
	r := b.post("/clients", v)
	expect(t, r, 303, "")
	client = idFrom(t, r.location, "/clients/", "?done=created")
	base := fmt.Sprintf("/clients/%d", client)
	expect(t, b.post(base+"/projects", projectValues("Alpha-Omega", "ao", "PO-777")), 303, base+"?done=projectadded#projects")
	expect(t, b.post(base+"/projects", projectValues("Website", "", "")), 303, "")
	r = b.get(base)
	contains(t, r, "Default PO #", "PO-100", "Alpha-Omega", ">AO<", "PO-777", "Website", "client's (PO-100)")
	return client, findProject(t, b, client, "Alpha-Omega"), findProject(t, b, client, "Website")
}

func findProject(t *testing.T, b *browser, client int64, name string) int64 {
	t.Helper()
	list, err := b.e.db.ListProjects(context.Background(), client, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.Name == name {
			return p.ID
		}
	}
	t.Fatalf("no project %q", name)
	return 0
}

func withProject(v url.Values, project int64, po string) url.Values {
	if project != 0 {
		v.Set("project_id", fmt.Sprint(project))
	}
	v.Set("po", po)
	return v
}

func TestProjectsAndDefaultPO(t *testing.T) {
	_, b := signedIn(t)
	client, ao, web := m12Client(t, b)

	// Project rules: name required and unique within the client; code checked.
	base := fmt.Sprintf("/clients/%d/projects", client)
	r := b.post(base, projectValues("", "", ""))
	expect(t, r, 422, "")
	contains(t, r, "Enter the project&#39;s name.")
	r = b.post(base, projectValues("alpha-omega", "", ""))
	expect(t, r, 422, "")
	contains(t, r, "already has a project with that name")
	r = b.post(base, projectValues("Other", "x", ""))
	expect(t, r, 422, "")
	contains(t, r, "Use 2 to 10 letters or digits")

	// New invoice from the client: its default PO; from a project link: the project's.
	r = b.get(fmt.Sprintf("/invoices/new?client=%d", client))
	contains(t, r, `name="po" value="PO-100"`, fmt.Sprintf(`data-client="%d" data-po="PO-777"`, client), `data-po="PO-100"`)
	r = b.get(fmt.Sprintf("/invoices/new?client=%d&project=%d", client, ao))
	contains(t, r, `name="po" value="PO-777"`, fmt.Sprintf(`<option value="%d" data-client="%d" data-po="PO-777" selected>`, ao, client))

	// Save a draft with a project and PO; it shows on the page.
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), ao, "PO-777-A"))
	expect(t, r, 303, "")
	id := idFrom(t, r.location, "/invoices/", "?done=saved")
	p := fmt.Sprintf("/invoices/%d", id)
	contains(t, b.get(p), "Project", "Alpha-Omega", "PO #", "PO-777-A")
	contains(t, b.get(p+"/edit"), `name="po" value="PO-777-A"`)

	// A project of another client is refused.
	other := b.post("/clients", clientValues("Other Co", "OC"))
	otherID := idFrom(t, other.location, "/clients/", "?done=created")
	r = b.post("/invoices", withProject(invoiceValues(otherID, "2026-03-01", "", "fixed|Fee|||100|0"), ao, ""))
	expect(t, r, 422, "")
	contains(t, r, "belongs to another client")

	// An archived project isn't offered or accepted for a new draft, but the
	// draft that already has it keeps it.
	b.post(fmt.Sprintf("/projects/%d/archive", ao), url.Values{"archived": {"1"}})
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), ao, ""))
	expect(t, r, 422, "")
	contains(t, r, "That project is archived")
	expect(t, b.post(p, withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), ao, "PO-777-A")), 303, "")
	b.post(fmt.Sprintf("/projects/%d/archive", ao), url.Values{"archived": {"0"}})

	// Changing a default doesn't change existing invoices.
	b.post(fmt.Sprintf("/projects/%d", ao), projectValues("Alpha-Omega", "AO", "PO-888"))
	contains(t, b.get(p), "PO-777-A")

	// Duplicate takes the current defaults.
	r = b.post(p+"/duplicate", url.Values{})
	dup := idFrom(t, r.location, "/invoices/", "/edit?done=duplicated")
	inv, _ := b.e.db.GetInvoice(context.Background(), dup)
	if inv.ProjectID != ao || inv.PONumber != "PO-888" {
		t.Errorf("duplicate: project %d PO %q", inv.ProjectID, inv.PONumber)
	}
	// Without a project default, the client's.
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-02", "", "fixed|Fee|||100|0"), web, ""))
	r = b.post(r.location[:len(r.location)-len("?done=saved")]+"/duplicate", url.Values{})
	inv, _ = b.e.db.GetInvoice(context.Background(), idFrom(t, r.location, "/invoices/", "/edit?done=duplicated"))
	if inv.ProjectID != web || inv.PONumber != "PO-100" {
		t.Errorf("duplicate without a project default: project %d PO %q", inv.ProjectID, inv.PONumber)
	}

	// The list: PO column, filters by PO and project, search matches both.
	r = b.get("/invoices")
	contains(t, r, "<th>PO #</th>", "PO-777-A", "Linux Foundation — Alpha-Omega")
	r = b.get("/invoices?po=777-a")
	contains(t, r, "1 invoice<")
	r = b.get(fmt.Sprintf("/invoices?project=%d", ao))
	contains(t, r, "2 invoices<")
	contains(t, b.get("/invoices?q=alpha"), "2 invoices<")
	contains(t, b.get("/invoices?q=PO-888"), "1 invoice<")
}

func TestProjectNumbersAndLockedPO(t *testing.T) {
	e, b := signedIn(t)
	ctx := context.Background()
	client, ao, web := m12Client(t, b)

	// {PROJECT} needs {CLIENT}; with both, project codes are required.
	r := b.post("/settings/invoicing", invoicingValues(map[string]string{"number_format": "{PROJECT}-{SEQ}"}))
	expect(t, r, 422, "")
	contains(t, r, "needs {CLIENT} too")
	v := invoicingValues(map[string]string{"number_format": "{CLIENT}-{PROJECT}-{YYYY}-{SEQ}"})
	expect(t, b.post("/settings/invoicing", v), 303, "/settings/invoicing?done=saved")
	contains(t, b.get("/settings/invoicing"), "ACME-WEB-2026-1", "Each project counts on its own")
	r = b.post(fmt.Sprintf("/clients/%d/projects", client), projectValues("Docs", "", ""))
	expect(t, r, 422, "")
	contains(t, r, "Give this project a code")
	// The client's next number moves to the projects.
	notContains(t, b.get(fmt.Sprintf("/clients/%d/edit", client)), `id="next_seq"`)
	r = b.get(fmt.Sprintf("/projects/%d/edit", ao))
	contains(t, r, `id="next_seq"`, "LF-AO-2026-1")

	// No project: finalize is refused, and the fix is the draft.
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), 0, ""))
	none := r.location[:len(r.location)-len("?done=saved")]
	r = b.get(none + "/finalize")
	contains(t, r, "choose this invoice&#39;s project first", none+"/edit")
	notContains(t, r, "Finalize as")
	expect(t, b.post(none+"/finalize", url.Values{}), 422, "")

	// A project without a code: the fix is the project.
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), web, ""))
	nocode := r.location[:len(r.location)-len("?done=saved")]
	r = b.get(nocode + "/finalize")
	contains(t, r, "this project has none yet", fmt.Sprintf("/projects/%d/edit", web))

	// Set AO's next number, then finalize: the number has both codes.
	form := projectValues("Alpha-Omega", "AO", "PO-777")
	form.Set("next_seq", "5")
	expect(t, b.post(fmt.Sprintf("/projects/%d", ao), form), 303, "")
	r = b.post("/invoices", withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), ao, "PO-777"))
	p := r.location[:len(r.location)-len("?done=saved")]
	contains(t, b.get(p+"/finalize"), "Finalize as LF-AO-2026-5", "Alpha-Omega", "PO-777")
	b.post(p+"/finalize", url.Values{})
	contains(t, b.get(p), "LF-AO-2026-5", "PO-777")
	if n, _ := e.db.NextSeq(ctx, store.SeqKey{Client: client, Project: ao, Scope: 2026}); n != 6 {
		t.Errorf("next = %d", n)
	}

	// Locked: the PO can't be edited, and the project's code can't change.
	expect(t, b.post(p, withProject(invoiceValues(client, "2026-03-01", "", "fixed|Fee|||100|0"), ao, "PO-999")), 409, "")
	r = b.post(fmt.Sprintf("/projects/%d", ao), projectValues("Alpha-Omega", "AOX", ""))
	expect(t, r, 422, "")
	contains(t, r, "can&#39;t change")

	// The send panel's email can use {{.PO}} and {{.Project}}.
	st, _ := e.db.GetSettings(ctx)
	st.EmailSubjectTmpl = "Invoice {{.Number}} (PO {{.PO}}, {{.Project}})"
	if err := e.db.UpdateSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
	contains(t, b.get(p), "Invoice LF-AO-2026-5 (PO PO-777, Alpha-Omega)")
}

func TestNewProjectFromInvoiceForm(t *testing.T) {
	_, b := signedIn(t)
	client, _, _ := m12Client(t, b)

	// No client chosen: the link waits for one.
	r := b.get("/invoices/new")
	contains(t, r, `id="new-project" href="/clients//projects/new?return=/invoices/new" hidden`, "Choose a client to see its projects.")
	// From a client: the link goes to that client's new project, and back.
	r = b.get(fmt.Sprintf("/invoices/new?client=%d", client))
	contains(t, r, fmt.Sprintf(`href="/clients/%d/projects/new?return=/invoices/new"`, client))
	r = b.get(fmt.Sprintf("/clients/%d/projects/new?return=/invoices/new", client))
	contains(t, r, `name="return" value="/invoices/new"`, `<a href="/invoices/new">Cancel</a>`)
	v := projectValues("Docs", "DOC", "PO-55")
	v.Set("return", "/invoices/new")
	r = b.post(fmt.Sprintf("/clients/%d/projects", client), v)
	expect(t, r, 303, "")
	docs := findProject(t, b, client, "Docs")
	if want := fmt.Sprintf("/invoices/new?client=%d&project=%d", client, docs); r.location != want {
		t.Fatalf("back to %q, want %q", r.location, want)
	}
	contains(t, b.get(r.location), `name="po" value="PO-55"`)
	// Only the invoice form is a place to return to.
	v = projectValues("Other", "", "")
	v.Set("return", "//evil.example/invoices/1/edit")
	expect(t, b.post(fmt.Sprintf("/clients/%d/projects", client), v), 303, fmt.Sprintf("/clients/%d?done=projectadded#projects", client))
	// The client page has New project at the top as well.
	contains(t, b.get(fmt.Sprintf("/clients/%d", client)), fmt.Sprintf(`<a class="button secondary" href="/clients/%d/projects/new">New project</a>`, client))
}
