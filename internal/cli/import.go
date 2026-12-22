package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/harvest"
	"github.com/trevorwinser/tinvoice/internal/money"
)

// importHarvest is `tinvoice import harvest FILE...` (issue #21): past
// invoices from Harvest's CSV exports, with clients and projects matched by
// name or created. Invoices already in tinvoice (by number) are skipped, so
// it's safe to run again.
func (e *Env) importHarvest(ctx context.Context, args []string) error {
	fs, cm := newFlags("import harvest", e)
	dry := fs.Bool("dry-run", false, "show what would be imported, and change nothing")
	paths, err := parse(fs, args, -1)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return usageError("give Harvest's invoice report, and its line item report for the lines")
	}
	var files []harvest.File
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		files = append(files, harvest.File{Name: p, R: f})
	}
	data, err := harvest.Read(files)
	if err != nil {
		return err
	}
	for _, w := range data.Warnings {
		fmt.Fprintln(e.Stderr, "warning:", w)
	}
	if !data.HasLines {
		fmt.Fprintln(e.Stderr, "note: no line item report given, so each invoice gets one line for its subtotal.")
	}

	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	im := &importer{e: e, c: c, dry: *dry, clientErr: map[string]error{}}
	for _, inv := range data.Invoices {
		im.width = max(im.width, len(inv.Number))
	}
	if err := im.load(ctx); err != nil {
		return err
	}
	numbers := map[string][]string{} // client name → its invoice numbers, for its code
	for _, inv := range data.Invoices {
		k := strings.ToLower(inv.Client)
		numbers[k] = append(numbers[k], inv.Number)
	}

	var imported, skipped, failed int
	for _, inv := range data.Invoices {
		if im.numbers[inv.Number] {
			skipped++
			im.report("skipped", inv, "", nil, "already in tinvoice")
			continue
		}
		// Check it can be imported before creating its client or project.
		if _, _, err := inv.Import("", ""); err != nil {
			failed++
			im.report("failed", inv, "", nil, err.Error())
			continue
		}
		projRaw, others := inv.Project()
		clientRef, project, err := im.clientAndProject(ctx, inv, projRaw, numbers[strings.ToLower(inv.Client)])
		if err != nil {
			failed++
			im.report("failed", inv, project, nil, err.Error())
			continue
		}
		req, notes, err := inv.Import(clientRef, im.projectRef(clientRef, project))
		if err != nil {
			failed++
			im.report("failed", inv, project, nil, err.Error())
			continue
		}
		if len(others) > 0 {
			notes = append(notes, "lines are also from "+strings.Join(others, ", ")+"; an invoice has one project in tinvoice")
		}
		if im.dry {
			imported++
			im.report("would import", inv, project, notes, "")
			continue
		}
		var out api.Invoice
		err = c.post(ctx, "/invoices/import", req, &out)
		var ae *APIError
		switch {
		case errors.As(err, &ae) && ae.Code == api.CodeNumberExists:
			skipped++
			im.report("skipped", inv, project, nil, "already in tinvoice")
		case err != nil:
			failed++
			im.report("failed", inv, project, nil, err.Error())
		default:
			imported++
			im.numbers[inv.Number] = true
			im.report("imported", inv, project, notes, "")
		}
	}

	fmt.Fprintln(e.Stdout)
	verb, clients := "Imported", "Created"
	if im.dry {
		verb, clients = "Would import", "Would create"
	}
	fmt.Fprintf(e.Stdout, "%s %d of %d invoices", verb, imported, len(data.Invoices))
	if skipped > 0 {
		fmt.Fprintf(e.Stdout, "; %d already in tinvoice", skipped)
	}
	if failed > 0 {
		fmt.Fprintf(e.Stdout, "; %d couldn't be imported", failed)
	}
	fmt.Fprintln(e.Stdout, ".")
	var made []string
	if im.newClients > 0 {
		made = append(made, fmt.Sprintf("%d client%s", im.newClients, plural(im.newClients)))
	}
	if im.newProjects > 0 {
		made = append(made, fmt.Sprintf("%d project%s", im.newProjects, plural(im.newProjects)))
	}
	if len(made) > 0 {
		fmt.Fprintf(e.Stdout, "%s %s.\n", clients, strings.Join(made, " and "))
	}
	if im.dry {
		fmt.Fprintln(e.Stdout, "Nothing was changed (--dry-run). Run it again without --dry-run to import.")
	}
	if failed > 0 {
		return fmt.Errorf("%d invoice%s couldn't be imported; see above", failed, plural(failed))
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// importer keeps track of the server's clients, projects and numbers as
// the import adds to them.
type importer struct {
	e   *Env
	c   *conn
	dry bool

	clients  []api.Client
	projects []api.Project
	numbers  map[string]bool

	clientErr   map[string]error // client name (lowercase) → why it couldn't be created
	planned     int64            // dry run: ids handed out to clients and projects not created
	newClients  int
	newProjects int
	width       int // of the widest invoice number, to line up the report
}

func (im *importer) load(ctx context.Context) error {
	var cl api.List[api.Client]
	if err := im.c.get(ctx, "/clients", url.Values{"archived": {"true"}}, &cl); err != nil {
		return err
	}
	var pr api.List[api.Project]
	if err := im.c.get(ctx, "/projects", url.Values{"archived": {"true"}}, &pr); err != nil {
		return err
	}
	var inv api.List[api.InvoiceSummary]
	if err := im.c.get(ctx, "/invoices", nil, &inv); err != nil {
		return err
	}
	im.clients, im.projects = cl.Data, pr.Data
	im.numbers = map[string]bool{}
	for _, i := range inv.Data {
		if i.Number != "" {
			im.numbers[i.Number] = true
		}
	}
	return nil
}

// nextPlanned is a stand-in id for something a dry run would create.
func (im *importer) nextPlanned() int64 {
	im.planned--
	return im.planned
}

// clientAndProject finds or creates the invoice's client and project,
// returning the client as a reference for the import and the project's
// name ("" for none).
func (im *importer) clientAndProject(ctx context.Context, inv harvest.Invoice, projRaw string, numbers []string) (string, string, error) {
	key := strings.ToLower(inv.Client)
	if err := im.clientErr[key]; err != nil {
		return "", "", err
	}
	var client *api.Client
	for i := range im.clients {
		if strings.EqualFold(im.clients[i].Name, inv.Client) {
			client = &im.clients[i]
			break
		}
	}
	if client == nil {
		code := harvest.ClientCode(inv.Client, numbers, func(c string) bool {
			for _, cl := range im.clients {
				if strings.EqualFold(cl.Code, c) {
					return true
				}
			}
			return false
		})
		in := api.ClientInput{Name: inv.Client, Code: code, Currency: inv.Currency.Code, BillingAddress: inv.ClientAddress}
		created := api.Client{ID: im.nextPlanned(), Name: inv.Client, Code: code}
		if !im.dry {
			if err := im.c.post(ctx, "/clients", in, &created); err != nil {
				err = fmt.Errorf("couldn't create the client %q: %w", inv.Client, err)
				im.clientErr[key] = err
				return "", "", err
			}
		}
		im.newClients++
		im.clients = append(im.clients, created)
		client = &im.clients[len(im.clients)-1]
		im.say("client", fmt.Sprintf("%s (code %s)", inv.Client, code))
	}
	ref := strconv.FormatInt(client.ID, 10)

	name, code := harvest.Project(projRaw)
	if name == "" {
		return ref, "", nil
	}
	for _, p := range im.projects {
		if p.ClientID == client.ID && strings.EqualFold(p.Name, name) {
			return ref, p.Name, nil
		}
	}
	// Every new project gets a code, in case the number format has
	// {PROJECT}: Harvest's, else one from its initials, free within the client.
	taken := func(c string) bool {
		for _, p := range im.projects {
			if p.ClientID == client.ID && strings.EqualFold(p.Code, c) {
				return true
			}
		}
		return false
	}
	if code == "" || taken(code) {
		code = harvest.ClientCode(name, nil, taken)
	}
	created := api.Project{ID: im.nextPlanned(), ClientID: client.ID, Name: name, Code: code}
	if !im.dry {
		in := api.ProjectInput{Client: ref, Name: name, Code: code}
		if err := im.c.post(ctx, "/projects", in, &created); err != nil {
			return ref, name, fmt.Errorf("couldn't create the project %q: %w", name, err)
		}
	}
	im.newProjects++
	im.projects = append(im.projects, created)
	label := name
	if code != "" {
		label += " (code " + code + ")"
	}
	im.say("project", label+" for "+client.Name)
	return ref, name, nil
}

// projectRef is the project to name in the import: its id.
func (im *importer) projectRef(clientRef, name string) string {
	if name == "" {
		return ""
	}
	cid, _ := strconv.ParseInt(clientRef, 10, 64)
	for _, p := range im.projects {
		if p.ClientID == cid && strings.EqualFold(p.Name, name) {
			return strconv.FormatInt(p.ID, 10)
		}
	}
	return name
}

func (im *importer) say(what, label string) {
	verb := "created"
	if im.dry {
		verb = "would create"
	}
	fmt.Fprintf(im.e.Stdout, "%-12s %s %s\n", verb, what, label)
}

// report prints one invoice's outcome, with its notes or the reason.
func (im *importer) report(verb string, inv harvest.Invoice, project string, notes []string, reason string) {
	who := inv.Client
	if project != "" {
		who += " / " + project
	}
	total := ""
	if inv.Currency.Code != "" {
		total = money.Format(inv.Amount, inv.Currency) + " " + inv.Currency.Code
	}
	status := ""
	if verb != "failed" && verb != "skipped" {
		status = "  " + inv.Status()
	}
	fmt.Fprintf(im.e.Stdout, "%-12s %-*s  %s  %s  %s%s\n", verb, im.width, inv.Number, inv.IssueDate, who, total, status)
	if reason != "" {
		fmt.Fprintf(im.e.Stdout, "%12s %s\n", "", reason)
	}
	for _, n := range notes {
		fmt.Fprintf(im.e.Stdout, "%12s - %s\n", "", n)
	}
}
