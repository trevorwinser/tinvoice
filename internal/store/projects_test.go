package store

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/trevorwinser/tinvoice/internal/invoice"
)

// projectDraft makes a one-line draft for a client and project with a PO #.
func projectDraft(t *testing.T, db *DB, clientID, projectID int64, po, issue string) int64 {
	t.Helper()
	d := Draft{ClientID: clientID, ProjectID: projectID, PONumber: po, Currency: "USD",
		IssueDate: day(issue), DueDate: day(issue).AddDays(30),
		Lines: []Line{{Description: "Work", Kind: invoice.Fixed, QuantityMilli: 1000, UnitPrice: 10000}}}
	id, err := db.CreateDraft(context.Background(), d, at(issue))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProjectRules(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	lf, _ := db.CreateClient(ctx, Client{Name: "Linux Foundation", Code: "LF", DefaultPO: "PO-100"}, t0)
	other, _ := db.CreateClient(ctx, Client{Name: "Other", Code: "OT"}, t0)
	if lf.DefaultPO != "PO-100" {
		t.Errorf("client default PO: %q", lf.DefaultPO)
	}

	ao, err := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Alpha-Omega", Code: "ao", DefaultPO: "PO-777"}, t0)
	if err != nil || ao.Code != "AO" || ao.DefaultPO != "PO-777" {
		t.Fatalf("create: %+v %v", ao, err)
	}
	// Names and codes are unique within a client, not across clients.
	if _, err := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "alpha-omega"}, t0); !errors.Is(err, ErrProjectNameTaken) {
		t.Errorf("same name: %v", err)
	}
	if _, err := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Other work", Code: "AO"}, t0); !errors.Is(err, ErrProjectCodeTaken) {
		t.Errorf("same code: %v", err)
	}
	if _, err := db.CreateProject(ctx, Project{ClientID: other.ID, Name: "Alpha-Omega", Code: "AO"}, t0); err != nil {
		t.Errorf("another client's project may share name and code: %v", err)
	}
	web, _ := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Website"}, t0)

	// Default PO: the project's when set, else the client's.
	if po := DefaultPO(lf, &ao); po != "PO-777" {
		t.Errorf("project default: %q", po)
	}
	if po := DefaultPO(lf, &web); po != "PO-100" {
		t.Errorf("client default: %q", po)
	}
	if po := DefaultPO(lf, nil); po != "PO-100" {
		t.Errorf("no project: %q", po)
	}

	// A draft's project must belong to its client.
	d := Draft{ClientID: other.ID, ProjectID: ao.ID, Currency: "USD", IssueDate: day("2026-03-01"), DueDate: day("2026-03-31")}
	if _, err := db.CreateDraft(ctx, d, t0); !errors.Is(err, ErrProjectMismatch) {
		t.Errorf("mismatch: %v", err)
	}

	// Lists: per client, archived hidden unless asked.
	if err := db.SetProjectArchived(ctx, web.ID, true, t0); err != nil {
		t.Fatal(err)
	}
	if list, _ := db.ListProjects(ctx, lf.ID, false); len(list) != 1 || list[0].ID != ao.ID {
		t.Errorf("active: %+v", list)
	}
	if list, _ := db.ListProjects(ctx, lf.ID, true); len(list) != 2 {
		t.Errorf("all: %+v", list)
	}
	if list, _ := db.ListProjects(ctx, 0, false); len(list) != 2 {
		t.Errorf("every client's active projects: %+v", list)
	}
}

func TestProjectNumbering(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	dir := t.TempDir()
	exec(t, db, "UPDATE settings SET number_format = '{CLIENT}-{PROJECT}-{YYYY}-{SEQ}'")
	lf, _ := db.CreateClient(ctx, Client{Name: "Linux Foundation", Code: "LF"}, t0)
	ao, _ := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Alpha-Omega", Code: "AO"}, t0)
	web, _ := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Website", Code: "WEB"}, t0)
	nocode, _ := db.CreateProject(ctx, Project{ClientID: lf.ID, Name: "Misc"}, t0)

	// Without a project, or with a project that has no code, no number.
	if _, err := db.Finalize(ctx, projectDraft(t, db, lf.ID, 0, "", "2026-03-01"), t0, dir, fakePDF); !errors.Is(err, ErrNoProject) {
		t.Errorf("no project: %v", err)
	}
	if _, err := db.Finalize(ctx, projectDraft(t, db, lf.ID, nocode.ID, "", "2026-03-01"), t0, dir, fakePDF); !errors.Is(err, ErrNoProjectCode) {
		t.Errorf("no project code: %v", err)
	}

	// Each project counts on its own.
	got := []string{
		mustFinalize(t, db, dir, projectDraft(t, db, lf.ID, ao.ID, "PO-1", "2026-03-01"), t0),
		mustFinalize(t, db, dir, projectDraft(t, db, lf.ID, ao.ID, "PO-1", "2026-03-02"), t0),
		mustFinalize(t, db, dir, projectDraft(t, db, lf.ID, web.ID, "", "2026-03-02"), t0),
	}
	want := []string{"LF-AO-2026-1", "LF-AO-2026-2", "LF-WEB-2026-1"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("numbers %v, want %v", got, want)
			break
		}
	}
	if n, _ := db.NextSeq(ctx, SeqKey{Client: lf.ID, Project: ao.ID, Scope: 2026}); n != 3 {
		t.Errorf("AO next = %d", n)
	}

	// The project's name is frozen; its code is locked.
	ao.Name = "Alpha-Omega Renamed"
	if err := db.UpdateProject(ctx, ao, t0); err != nil {
		t.Fatal(err)
	}
	rows, _ := db.ListInvoices(ctx, InvoiceFilter{ProjectID: ao.ID}, day("2026-03-05"))
	if len(rows) != 2 || rows[0].ProjectName != "Alpha-Omega" || rows[0].PONumber != "PO-1" {
		t.Errorf("issued invoices keep the name they were issued with: %+v", rows)
	}
	ao.Code = "AOX"
	if err := db.UpdateProject(ctx, ao, t0); !errors.Is(err, ErrProjectCodeLocked) {
		t.Errorf("code change after issuing: %v", err)
	}
	if issuedAny, _ := db.ProjectHasIssued(ctx, nocode.ID); issuedAny {
		t.Error("Misc has no issued invoices")
	}
}

func TestInvoicePOAndFilters(t *testing.T) {
	db := migrated(t)
	ctx := context.Background()
	harbor, _ := db.CreateClient(ctx, Client{Name: "Harbor Cafe"}, t0)
	lake, _ := db.CreateClient(ctx, Client{Name: "Lakeside"}, t0)
	menu, _ := db.CreateProject(ctx, Project{ClientID: harbor.ID, Name: "Menu redesign"}, t0)
	a := projectDraft(t, db, harbor.ID, menu.ID, "PO-4471", "2026-03-01")
	projectDraft(t, db, harbor.ID, 0, "", "2026-03-02")
	projectDraft(t, db, lake.ID, 0, "LK-9", "2026-03-03")

	inv, err := db.GetInvoice(ctx, a)
	if err != nil || inv.PONumber != "PO-4471" || inv.ProjectID != menu.ID || inv.ProjectName != "Menu redesign" {
		t.Fatalf("read back: %+v %v", inv, err)
	}
	// An update keeps or changes them.
	d := Draft{ClientID: harbor.ID, ProjectID: 0, PONumber: "PO-4472", Currency: "USD",
		IssueDate: inv.IssueDate, DueDate: inv.DueDate, Lines: inv.Lines}
	if err := db.UpdateDraft(ctx, a, d, t0); err != nil {
		t.Fatal(err)
	}
	if inv, _ = db.GetInvoice(ctx, a); inv.PONumber != "PO-4472" || inv.ProjectID != 0 || inv.ProjectName != "" {
		t.Errorf("updated: %+v", inv)
	}
	d.ProjectID = menu.ID
	db.UpdateDraft(ctx, a, d, t0)

	today := day("2026-03-05")
	for _, c := range []struct {
		f    InvoiceFilter
		want int
	}{
		{InvoiceFilter{PO: "po-447"}, 1},
		{InvoiceFilter{PO: "LK"}, 1},
		{InvoiceFilter{ProjectID: menu.ID}, 1},
		{InvoiceFilter{Q: "menu"}, 1},
		{InvoiceFilter{Q: "4472"}, 1},
		{InvoiceFilter{Q: "harbor"}, 2},
		{InvoiceFilter{}, 3},
	} {
		if rows, err := db.ListInvoices(ctx, c.f, today); err != nil || len(rows) != c.want {
			t.Errorf("%+v: %d rows, want %d (%v)", c.f, len(rows), c.want, err)
		}
	}
}

// Upgrading from 1.0 keeps sequences and invoices; new columns start empty.
func TestMigration5FromV1(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	old := fstest.MapFS{}
	for _, n := range []string{"0001_init.sql", "0002_client_codes.sql", "0003_units.sql", "0004_default_number_format.sql"} {
		b, _ := fs.ReadFile(Migrations, n)
		old[n] = &fstest.MapFile{Data: b}
	}
	if _, err := Migrate(ctx, db.W, old, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO clients (id, name, code, created_at, updated_at) VALUES (7, 'Acme', 'ACME', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	exec(t, db, `INSERT INTO number_sequences (client_id, scope, next_seq) VALUES (0, 2026, 12), (7, 2026, 5)`)
	exec(t, db, `INSERT INTO invoices (client_id, currency, issue_date, due_date, created_at, updated_at)
VALUES (7, 'USD', '2026-01-01', '2026-01-31', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	if _, err := Migrate(ctx, db.W, Migrations, MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[SeqKey]int64{{Scope: 2026}: 12, {Client: 7, Scope: 2026}: 5, {Client: 7, Project: 1, Scope: 2026}: 1} {
		if n, err := db.NextSeq(ctx, k); err != nil || n != want {
			t.Errorf("%+v: %d %v, want %d", k, n, err, want)
		}
	}
	c, err := db.GetClient(ctx, 7)
	if err != nil || c.DefaultPO != "" {
		t.Errorf("client: %+v %v", c, err)
	}
	inv, err := db.GetInvoice(ctx, 1)
	if err != nil || inv.PONumber != "" || inv.ProjectID != 0 {
		t.Errorf("invoice: %+v %v", inv, err)
	}
}
