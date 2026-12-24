package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/store"
	"github.com/trevorwinser/tinvoice/internal/web"
)

// world is a real tinvoice server with one client, project, finalized
// invoice (INV-2026-001, with a payment) and draft, plus a token.
type world struct {
	srv   *httptest.Server
	token string
	home  string
	draft int64
}

func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := store.Migrate(ctx, db.W, store.Migrations, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db.W.Exec(`UPDATE settings SET number_format = 'INV-{YYYY}-{SEQ:3}'`)
	_, err = db.CreateUser(ctx, "me", "x", now)
	must(err)
	c, err := db.CreateClient(ctx, store.Client{Name: "Linux Foundation", Code: "LF", DefaultPO: "PO-100",
		Emails: []string{"ap@lf.example"}}, now)
	must(err)
	p, err := db.CreateProject(ctx, store.Project{ClientID: c.ID, Name: "Alpha-Omega", Code: "AO"}, now)
	must(err)
	issue, _ := date.Parse("2026-03-01")
	id, err := db.CreateDraft(ctx, store.Draft{ClientID: c.ID, ProjectID: p.ID, PONumber: "PO-777", Currency: "USD",
		IssueDate: issue, DueDate: issue.AddDays(30), Lines: []store.Line{
			{Description: "Design\nsecond line", Kind: invoice.Rate, QuantityMilli: 10000, Unit: "hrs", UnitPrice: 10000, TaxBP: 1300},
		}}, now)
	must(err)
	pdfs := filepath.Join(dir, "pdfs")
	os.Mkdir(pdfs, 0o755)
	_, err = db.Finalize(ctx, id, now, pdfs, func(store.Invoice) ([]byte, error) { return []byte("%PDF-1.4 test"), nil })
	must(err)
	_, err = db.AddPayment(ctx, store.Payment{InvoiceID: id, PaidOn: issue.AddDays(5), Amount: 50000, Method: "Wire"}, now)
	must(err)
	draft, err := db.CreateDraft(ctx, store.Draft{ClientID: c.ID, Currency: "USD", IssueDate: issue.AddDays(40),
		DueDate: issue.AddDays(70), Lines: []store.Line{{Description: "Later", Kind: invoice.Fixed, UnitPrice: 2000}}}, now)
	must(err)

	tok, prefix, hash, err := auth.NewAPIToken()
	must(err)
	_, err = db.CreateAPIToken(ctx, "test laptop", store.ScopeWrite, prefix, hash, nil, now)
	must(err)

	srv := httptest.NewServer(web.New(web.Deps{Store: db, Version: "9.9.9", PDFsDir: pdfs, Now: func() time.Time { return now }}))
	t.Cleanup(srv.Close)
	return &world{srv: srv, token: tok, home: t.TempDir(), draft: draft}
}

// run runs a client command and returns its exit code, stdout and stderr.
func (w *world) run(t *testing.T, env map[string]string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), args[0], args[1:], Env{
		Getenv: func(k string) string { return env[k] },
		Stdin:  strings.NewReader(stdin), Stdout: &out, Stderr: &errb,
		HomeDir: func() (string, error) { return w.home, nil },
		Version: "test",
	})
	return code, out.String(), errb.String()
}

func (w *world) ok(t *testing.T, env map[string]string, stdin string, args ...string) {
	t.Helper()
	code, out, errOut := w.run(t, env, stdin, args...)
	wantOK(t, code, out, errOut)
}

func wantOK(t *testing.T, code int, out, errOut string) {
	t.Helper()
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
}

func has(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func TestLoginAndCredentials(t *testing.T) {
	w := newWorld(t)
	cfgPath := filepath.Join(w.home, ".config", "tinvoice", "config.json")

	// Nothing configured.
	code, _, errOut := w.run(t, nil, "", "clients", "list")
	if code != 1 || !strings.Contains(errOut, "not signed in") {
		t.Fatalf("unconfigured: %d %s", code, errOut)
	}

	// A wrong token isn't saved.
	code, _, errOut = w.run(t, nil, "tinv_nope\n", "login", "--url", w.srv.URL, "--token-stdin")
	if code != 1 || !strings.Contains(errOut, "rejected that token") {
		t.Fatalf("bad login: %d %s", code, errOut)
	}
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("config saved after a failed login")
	}

	// Login prompts for the URL (host:port is fine) and reads the token.
	host := strings.TrimPrefix(w.srv.URL, "http://")
	code, out, errOut := w.run(t, nil, host+"/\n"+w.token+"\n", "login")
	wantOK(t, code, out, errOut)
	has(t, out, "Server URL: ", "Signed in to "+w.srv.URL+" with the token “test laptop”. The server runs tinvoice 9.9.9.", "Checking the token", "isn't shown", "Next, try")
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	json.Unmarshal(b, &cfg)
	if cfg.URL != w.srv.URL || cfg.Token != w.token {
		t.Fatalf("config = %+v", cfg)
	}
	w.ok(t, nil, "", "clients", "list")

	// The environment beats the file, and flags beat the environment.
	bad := map[string]string{"TINVOICE_API_TOKEN": "tinv_bad"}
	code, _, errOut = w.run(t, bad, "", "clients", "list")
	if code != 1 || !strings.Contains(errOut, "token from TINVOICE_API_TOKEN") {
		t.Errorf("env token: %d %s", code, errOut)
	}
	w.ok(t, bad, "", "clients", "list", "--token", w.token)
	code, _, errOut = w.run(t, map[string]string{"TINVOICE_URL": "http://127.0.0.1:1"}, "", "clients", "list")
	if code != 1 || !strings.Contains(errOut, "can't reach http://127.0.0.1:1 (from TINVOICE_URL)") {
		t.Errorf("env url: %d %s", code, errOut)
	}
	w.ok(t, map[string]string{"TINVOICE_URL": "http://127.0.0.1:1"}, "", "clients", "list", "--url", w.srv.URL)

	// Env alone works with no file.
	code, out, errOut = w.run(t, nil, "", "logout")
	wantOK(t, code, out, errOut)
	has(t, out, "Removed the saved token")
	code, _, errOut = w.run(t, nil, "", "clients", "list")
	if code != 1 || !strings.Contains(errOut, "no API token") {
		t.Errorf("after logout: %d %s", code, errOut)
	}
	w.ok(t, map[string]string{"TINVOICE_URL": w.srv.URL, "TINVOICE_API_TOKEN": w.token}, "", "clients", "list")
}

func TestCommands(t *testing.T) {
	w := newWorld(t)
	env := map[string]string{"TINVOICE_URL": w.srv.URL, "TINVOICE_API_TOKEN": w.token}
	run := func(args ...string) string {
		t.Helper()
		code, out, errOut := w.run(t, env, "", args...)
		wantOK(t, code, out, errOut)
		return out
	}

	has(t, run("clients", "list"), "NAME", "Linux Foundation", "LF", "ap@lf.example", "PO-100")
	has(t, run("projects", "list", "--client", "LF"), "Alpha-Omega", "AO")

	out := run("invoices", "list")
	has(t, out, "INV-2026-001", "finalized", "Alpha-Omega", "PO-777", "1130.00 USD", "630.00 USD",
		"(draft #", "draft", "20.00 USD")
	out = run("invoices", "list", "--status", "draft")
	if strings.Contains(out, "INV-2026-001") || !strings.Contains(out, "(draft #") {
		t.Errorf("--status draft:\n%s", out)
	}
	has(t, run("invoices", "list", "--po", "nothing"), "No invoices.")

	// --json is the API's JSON; flags may follow positional arguments.
	var list api.List[api.InvoiceSummary]
	if err := json.Unmarshal([]byte(run("invoices", "list", "--json", "--project", "AO")), &list); err != nil || len(list.Data) != 1 {
		t.Fatalf("json list: %+v %v", list, err)
	}
	var inv api.Invoice
	if err := json.Unmarshal([]byte(run("invoices", "get", "INV-2026-001", "--json")), &inv); err != nil || inv.Total != "1130.00" {
		t.Fatalf("json get: %+v %v", inv, err)
	}

	out = run("invoices", "get", "INV-2026-001")
	has(t, out, "Invoice  INV-2026-001", "Client   Linux Foundation", "Project  Alpha-Omega", "PO #     PO-777",
		"Design", "10 hrs", "100.00", "13%", "1000.00", "Total     1130.00 USD", "Balance   630.00 USD", "Wire")
	if strings.Contains(out, "second line") {
		t.Error("multi-line description not cut to its first line")
	}
	// Drafts by id.
	has(t, run("invoices", "get", strconv.FormatInt(w.draft, 10)), "(draft #", "Later")

	// PDFs: the server's file name, or -o, or standard output.
	dir := t.TempDir()
	cwd, _ := os.Getwd()
	os.Chdir(dir)
	t.Cleanup(func() { os.Chdir(cwd) })
	code, _, errOut := w.run(t, env, "", "invoices", "pdf", "INV-2026-001")
	wantOK(t, code, "", errOut)
	if b, err := os.ReadFile(filepath.Join(dir, "INV-2026-001.pdf")); err != nil || string(b) != "%PDF-1.4 test" {
		t.Errorf("pdf file: %q %v", b, err)
	}
	run("invoices", "pdf", "INV-2026-001", "-o", filepath.Join(dir, "copy.pdf"))
	if _, err := os.Stat(filepath.Join(dir, "copy.pdf")); err != nil {
		t.Error(err)
	}
	if out := run("invoices", "pdf", "-o", "-", "INV-2026-001"); out != "%PDF-1.4 test" {
		t.Errorf("pdf to stdout = %q", out)
	}

	has(t, run("payments", "list"), "PAID ON", "2026-03-06", "INV-2026-001", "500.00 USD", "Wire")
	has(t, run("payments", "list", "--invoice", "INV-2026-001"), "500.00 USD")
	has(t, run("payments", "list", "--from", "2026-04-01"), "No payments.")

	// Errors: the server's message, and usage mistakes exit 2.
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"invoices", "get", "INV-9"}, 1, `no invoice has the number "INV-9"`},
		{[]string{"invoices", "get", "999"}, 1, `no invoice has the number or id "999"`},
		{[]string{"invoices", "list", "--status", "late"}, 1, "status must be one of"},
		{[]string{"invoices", "list", "--client", "nobody"}, 1, `no client has the code or name "nobody"`},
		{[]string{"invoices", "get"}, 2, "say which invoice"},
		{[]string{"invoices", "get", "A", "B"}, 2, "give one invoice, not 2: A B"},
		{[]string{"invoices", "frob"}, 2, `unknown command "invoices frob"`},
		{[]string{"invoices"}, 2, "say what to do"},
		{[]string{"clients", "list", "--bogus"}, 2, "unknown flag --bogus\nRun \"tinvoice help clients list\""},
		{[]string{"payments", "list", "--invoice", "X", "--from", "2026-01-01"}, 2, "can't be combined"},
	} {
		code, _, errOut := w.run(t, env, "", c.args...)
		if code != c.code || !strings.Contains(errOut, c.msg) {
			t.Errorf("%v: exit %d, stderr %q; want %d and %q", c.args, code, errOut, c.code, c.msg)
		}
	}
}

// Every command has help, through --help/-h or Help, with examples; asking
// for it exits 0 and needs no server.
func TestHelp(t *testing.T) {
	for _, topic := range []string{"login", "logout", "clients", "clients list", "projects list",
		"invoices", "invoices list", "invoices get", "invoices pdf", "payments", "payments list"} {
		h, ok := Help(topic)
		if !ok || !strings.Contains(h, "Usage: tinvoice ") || !strings.Contains(h, "Example") {
			t.Errorf("Help(%q) = %v, %q", topic, ok, h)
		}
	}
	if _, ok := Help("nothing"); ok {
		t.Error(`Help("nothing") found a topic`)
	}
	inv, _ := Help("invoices")
	has(t, inv, "tinvoice invoices list", "tinvoice invoices get", "tinvoice invoices pdf",
		"newest (the default), oldest, due, number, client or", "overdue", "--json")

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"invoices", "--help"}, "Usage: tinvoice invoices pdf"},
		{[]string{"invoices", "list", "-h"}, "--sort KEY"},
		{[]string{"invoices", "get", "--help"}, "tinvoice invoices get ACME-2026-1"},
		{[]string{"payments", "list", "--from", "x", "--help"}, "--invoice NUMBER"},
		{[]string{"login", "--help"}, "isn't\n     shown"},
	} {
		var out, errb strings.Builder
		code := Run(context.Background(), c.args[0], c.args[1:], Env{
			Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &errb,
			HomeDir: func() (string, error) { return t.TempDir(), nil },
		})
		want := strings.ReplaceAll(c.want, `\n`, "\n")
		if code != 0 || errb.Len() != 0 || !strings.Contains(out.String(), want) {
			t.Errorf("%v: exit %d, stderr %q, stdout missing %q:\n%s", c.args, code, errb.String(), want, out.String())
		}
	}
	// --help after -- is an argument, not a request for help.
	if wantsHelp([]string{"--", "--help"}) {
		t.Error("wantsHelp counted --help after --")
	}
}

// tinvoice import harvest, with the made-up Harvest exports (issue #21).
func TestImportHarvest(t *testing.T) {
	w := newWorld(t)
	env := map[string]string{"TINVOICE_URL": w.srv.URL, "TINVOICE_API_TOKEN": w.token}
	report, lines := filepath.Join("..", "harvest", "testdata", "invoice_report.csv"), filepath.Join("..", "harvest", "testdata", "line_item_report.csv")

	// An existing client is matched by name, whatever its case.
	req, _ := http.NewRequest("POST", w.srv.URL+"/api/v1/clients", strings.NewReader(`{"name": "northwind labs", "code": "NWL"}`))
	req.Header.Set("Authorization", "Bearer "+w.token)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 201 {
		t.Fatalf("create client: %v %v", res, err)
	}
	count := func() int {
		_, out, _ := w.run(t, env, "", "invoices", "list", "--json")
		var l api.List[api.InvoiceSummary]
		json.Unmarshal([]byte(out), &l)
		return len(l.Data)
	}
	before := count()

	// A dry run changes nothing, and reports what would happen.
	code, out, errOut := w.run(t, env, "", "import", "harvest", "--dry-run", report, lines)
	if code != 1 || !strings.Contains(errOut, "2 invoices couldn't be imported") {
		t.Fatalf("dry run: exit %d\n%s\n%s", code, out, errOut)
	}
	has(t, errOut, "warning: ", `line_item_report.csv: lines for invoice "XX-9"`)
	has(t, out, "would create client Globex Corporation (code GX)", "would create project Platform (code PL) for northwind labs",
		"would import NW-1  2024-02-01  Northwind Labs / Platform  $12,600.00 USD  paid", "- overpaid by 200.00",
		"would import GX-1  2024-02-05  Globex Corporation / Security Review", "recorded as a write-off payment",
		"failed       IN-1", "discount or tax", "failed       IN-2", "credit note",
		"Would import 5 of 7 invoices; 2 couldn't be imported.", "Would create 1 client and 2 projects.", "Nothing was changed")
	if strings.Contains(out, "Initech") && strings.Contains(out, "create client Initech") {
		t.Error("a client was planned for invoices that can't be imported")
	}
	if n := count(); n != before {
		t.Fatalf("dry run imported: %d → %d", before, n)
	}

	// The import.
	code, out, _ = w.run(t, env, "", "import", "harvest", report, lines)
	if code != 1 {
		t.Fatalf("import: exit %d\n%s", code, out)
	}
	has(t, out, "created      client Globex Corporation (code GX)", "imported     NW-2", "imported     GX-2",
		"Imported 5 of 7 invoices; 2 couldn't be imported.", "Created 1 client and 2 projects.")
	if n := count(); n != before+5 {
		t.Fatalf("imported %d", count()-before)
	}
	_, out, _ = w.run(t, env, "", "invoices", "get", "NW-2", "--json")
	var nw2 api.Invoice
	json.Unmarshal([]byte(out), &nw2)
	if nw2.ClientName != "northwind labs" || nw2.ProjectName != "Platform" || nw2.Imported != "harvest" || nw2.Total != "1350.00" ||
		nw2.Status != "paid" || len(nw2.Lines) != 3 || nw2.Lines[1].Kind != "fixed" || nw2.Lines[1].Amount != "-200.00" {
		t.Errorf("NW-2: %+v", nw2)
	}
	_, out, _ = w.run(t, env, "", "payments", "list", "--invoice", "GX-1")
	has(t, out, "3480.00 USD", "20.00 USD", "Write-off")
	_, out, _ = w.run(t, env, "", "projects", "list", "--client", "GX")
	has(t, out, "Security Review", "SR")

	// Running it again changes nothing.
	code, out, _ = w.run(t, env, "", "import", "harvest", report, lines)
	if code != 1 || count() != before+5 {
		t.Fatalf("again: exit %d\n%s", code, out)
	}
	has(t, out, "skipped      NW-1", "already in tinvoice", "Imported 0 of 7 invoices; 5 already in tinvoice; 2 couldn't be imported.")
	if strings.Contains(out, "create") {
		t.Errorf("created something the second time:\n%s", out)
	}

	// A read-only token is refused before anything changes.
	code, _, errOut = w.run(t, map[string]string{"TINVOICE_URL": w.srv.URL, "TINVOICE_API_TOKEN": "tinv_nope"}, "", "import", "harvest", report)
	if code != 1 || !strings.Contains(errOut, "isn't valid") {
		t.Errorf("bad token: %d %s", code, errOut)
	}
	code, _, errOut = w.run(t, env, "", "import", "harvest")
	if code != 2 || !strings.Contains(errOut, "give Harvest's invoice report") {
		t.Errorf("no files: %d %s", code, errOut)
	}
	code, _, errOut = w.run(t, env, "", "import", "harvest", lines)
	if code != 1 || !strings.Contains(errOut, "give the Harvest invoice report") {
		t.Errorf("lines only: %d %s", code, errOut)
	}
}

func TestExport(t *testing.T) {
	w := newWorld(t)
	env := map[string]string{"TINVOICE_URL": w.srv.URL, "TINVOICE_API_TOKEN": w.token}
	dir := t.TempDir()
	t.Chdir(dir)

	// Saved under the server's name.
	code, out, errOut := w.run(t, env, "", "export", "invoices", "--from", "2026-01-01", "--to", "2026-12-31")
	wantOK(t, code, out, errOut)
	has(t, errOut, "Saved invoices-2026-01-01-to-2026-12-31.csv")
	b, err := os.ReadFile(filepath.Join(dir, "invoices-2026-01-01-to-2026-12-31.csv"))
	if err != nil || !strings.HasPrefix(string(b), "\ufeffnumber,status,client") || !strings.Contains(string(b), "INV-2026-001,finalized,Linux Foundation,2026-03-01,2026-03-31,,USD,1000.00,0.00,130.00,1130.00,500.00,630.00,,,PO-777,Alpha-Omega") {
		t.Errorf("invoices.csv %q %v", b, err)
	}
	// "lines" is short for invoice_lines; -o - prints it.
	_, out, _ = w.run(t, env, "", "export", "lines", "-o", "-")
	has(t, out, "invoice_number,client,project", "INV-2026-001,Linux Foundation,Alpha-Omega,2026-03-01,USD,1,\"Design\r\nsecond line\",rate,10,hrs,100.00,13,1000.00")
	w.ok(t, env, "", "export", "all", "-o", "everything.zip")
	if b, _ := os.ReadFile(filepath.Join(dir, "everything.zip")); !bytes.HasPrefix(b, []byte("PK")) {
		t.Error("not a zip")
	}
	w.ok(t, env, "", "export", "clients")
	if _, err := os.Stat(filepath.Join(dir, "clients-2026-12-15.csv")); err != nil {
		t.Error(err)
	}

	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"export"}, 2, "say which table"},
		{[]string{"export", "users"}, 2, `no table "users"`},
		{[]string{"export", "--from", "2026-01-01"}, 2, "say which table"},
		{[]string{"export", "payments", "--from", "soon"}, 1, "from and to must be dates"},
		{[]string{"export", "payments", "extra"}, 2, "unexpected argument"},
	} {
		code, _, errOut := w.run(t, env, "", c.args...)
		if code != c.code || !strings.Contains(errOut, c.msg) {
			t.Errorf("%q: exit %d, %s", c.args, code, errOut)
		}
	}
	_, out, _ = w.run(t, env, "", "export", "--help")
	has(t, out, "Usage: tinvoice export TABLE", "tinvoice export all")
}

func TestNormalizeURLAndFilename(t *testing.T) {
	for in, want := range map[string]string{
		"nas.local:8080":          "http://nas.local:8080",
		" https://x.example/ ":    "https://x.example",
		"http://10.0.0.5:8080///": "http://10.0.0.5:8080",
		"":                        "",
	} {
		if got := normalizeURL(in); got != want {
			t.Errorf("normalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
	for cd, want := range map[string]string{
		`attachment; filename="INV-1.pdf"`:     "INV-1.pdf",
		`attachment; filename="../../etc.pdf"`: "etc.pdf",
		`attachment`:                           "fallback.pdf",
	} {
		if got := filenameFrom(cd, "fallback.pdf"); got != want {
			t.Errorf("filenameFrom(%q) = %q, want %q", cd, got, want)
		}
	}
}
