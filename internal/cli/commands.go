package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/invoice"
)

func (e *Env) table() *tabwriter.Writer {
	return tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
}

func or(s, dash string) string {
	if s == "" {
		return dash
	}
	return s
}

func statusLabel(s string, overdue bool) string {
	l := invoice.Status(s).Label()
	if overdue {
		l += " (overdue)"
	}
	return l
}

// addParams copies the non-empty values into q.
func addParams(q url.Values, kv ...string) url.Values {
	for i := 0; i+1 < len(kv); i += 2 {
		if v := strings.TrimSpace(kv[i+1]); v != "" {
			q.Set(kv[i], v)
		}
	}
	return q
}

// invoiceID resolves an invoice number, or failing that a numeric id.
func (c *conn) invoiceID(ctx context.Context, ref string) (int64, error) {
	inv, err := c.invoice(ctx, ref)
	if err != nil {
		return 0, err
	}
	return inv.ID, nil
}

// invoice fetches an invoice by number, or failing that by numeric id
// (drafts have no number).
func (c *conn) invoice(ctx context.Context, ref string) (api.Invoice, error) {
	var inv api.Invoice
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return inv, usageError("give an invoice number or id")
	}
	err := c.get(ctx, "/invoices/by-number", url.Values{"number": {ref}}, &inv)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		if id, perr := strconv.ParseInt(strings.TrimPrefix(ref, "#"), 10, 64); perr == nil && id > 0 {
			err = c.get(ctx, fmt.Sprintf("/invoices/%d", id), nil, &inv)
			if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
				return inv, fmt.Errorf("no invoice has the number or id %q", ref)
			}
			return inv, err
		}
		return inv, fmt.Errorf("no invoice has the number %q", ref)
	}
	return inv, err
}

// ---------- clients / projects ----------

func (e *Env) clientsList(ctx context.Context, args []string) error {
	fs, cm := newFlags("clients list", e)
	archived := fs.Bool("archived", false, "include archived clients")
	q := fs.String("q", "", "only clients whose name, contact or email contains this")
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	params := addParams(url.Values{}, "q", *q)
	if *archived {
		params.Set("archived", "true")
	}
	var out api.List[api.Client]
	if err := c.get(ctx, "/clients", params, &out); err != nil {
		return err
	}
	if cm.json {
		return e.printJSON(out)
	}
	if len(out.Data) == 0 {
		fmt.Fprintln(e.Stdout, "No clients.")
		return nil
	}
	tw := e.table()
	fmt.Fprintln(tw, "ID\tNAME\tCODE\tCONTACT\tEMAIL\tDEFAULT PO")
	for _, cl := range out.Data {
		name := cl.Name
		if cl.Archived {
			name += " (archived)"
		}
		email := ""
		if len(cl.Emails) > 0 {
			email = cl.Emails[0]
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", cl.ID, name, or(cl.Code, "-"), or(cl.ContactName, "-"), or(email, "-"), or(cl.DefaultPO, "-"))
	}
	return tw.Flush()
}

func (e *Env) projectsList(ctx context.Context, args []string) error {
	fs, cm := newFlags("projects list", e)
	client := fs.String("client", "", "only this client's projects (id, code or name)")
	archived := fs.Bool("archived", false, "include archived projects")
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	params := addParams(url.Values{}, "client", *client)
	if *archived {
		params.Set("archived", "true")
	}
	var out api.List[api.Project]
	if err := c.get(ctx, "/projects", params, &out); err != nil {
		return err
	}
	if cm.json {
		return e.printJSON(out)
	}
	if len(out.Data) == 0 {
		fmt.Fprintln(e.Stdout, "No projects.")
		return nil
	}
	tw := e.table()
	fmt.Fprintln(tw, "ID\tCLIENT\tPROJECT\tCODE\tDEFAULT PO")
	for _, p := range out.Data {
		name := p.Name
		if p.Archived {
			name += " (archived)"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", p.ID, p.ClientName, name, or(p.Code, "-"), or(p.DefaultPO, "-"))
	}
	return tw.Flush()
}

// ---------- invoices ----------

func (e *Env) invoicesList(ctx context.Context, args []string) error {
	fs, cm := newFlags("invoices list", e)
	var status, client, project, po, from, to, q, sort string
	fs.StringVar(&status, "status", "", "draft, finalized, sent, partially_paid, paid, void, unpaid or overdue")
	fs.StringVar(&client, "client", "", "client id, code or name")
	fs.StringVar(&project, "project", "", "project id, code or name")
	fs.StringVar(&po, "po", "", "PO # contains this")
	fs.StringVar(&from, "from", "", "issued on or after (YYYY-MM-DD)")
	fs.StringVar(&to, "to", "", "issued on or before (YYYY-MM-DD)")
	fs.StringVar(&q, "q", "", "number, client, project or PO # contains this")
	fs.StringVar(&sort, "sort", "", "newest (default), oldest, due, number, client or amount")
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	params := addParams(url.Values{}, "status", status, "client", client, "project", project,
		"po", po, "from", from, "to", to, "q", q, "sort", sort)
	var out api.List[api.InvoiceSummary]
	if err := c.get(ctx, "/invoices", params, &out); err != nil {
		return err
	}
	if cm.json {
		return e.printJSON(out)
	}
	if len(out.Data) == 0 {
		fmt.Fprintln(e.Stdout, "No invoices.")
		return nil
	}
	tw := e.table()
	fmt.Fprintln(tw, "NUMBER\tSTATUS\tCLIENT\tPROJECT\tPO\tISSUED\tDUE\tTOTAL\tBALANCE")
	for _, inv := range out.Data {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s %s\t%s %s\n",
			number(inv), statusLabel(inv.Status, inv.Overdue), inv.ClientName, or(inv.ProjectName, "-"),
			or(inv.PONumber, "-"), inv.IssueDate, inv.DueDate, inv.Total, inv.Currency, inv.Balance, inv.Currency)
	}
	return tw.Flush()
}

// number is how an invoice is named in a table: its number, or the draft's id.
func number(inv api.InvoiceSummary) string {
	if inv.Number == "" {
		return fmt.Sprintf("(draft #%d)", inv.ID)
	}
	return inv.Number
}

func (e *Env) invoicesGet(ctx context.Context, args []string) error {
	fs, cm := newFlags("invoices get", e)
	pos, err := parse(fs, args, 1)
	if err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	inv, err := c.invoice(ctx, pos[0])
	if err != nil {
		return err
	}
	if cm.json {
		return e.printJSON(inv)
	}
	cur := " " + inv.Currency
	tw := e.table()
	field := func(k, v string) {
		if v != "" {
			fmt.Fprintf(tw, "%s\t%s\n", k, v)
		}
	}
	field("Invoice", number(inv.InvoiceSummary))
	field("Status", statusLabel(inv.Status, inv.Overdue))
	field("Client", inv.ClientName)
	field("Project", inv.ProjectName)
	field("PO #", inv.PONumber)
	field("Issued", inv.IssueDate)
	field("Due", inv.DueDate)
	if inv.VoidReason != "" {
		field("Void reason", inv.VoidReason)
	}
	tw.Flush()

	fmt.Fprintln(e.Stdout)
	tw = e.table()
	fmt.Fprintln(tw, "DESCRIPTION\tQTY\tUNIT PRICE\tTAX\tAMOUNT")
	for _, l := range inv.Lines {
		qty := l.Quantity
		if l.Unit != "" {
			qty += " " + l.Unit
		}
		if l.Kind == string(invoice.Fixed) {
			qty = "-"
		}
		desc, _, _ := strings.Cut(l.Description, "\n")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s%%\t%s\n", desc, qty, l.UnitPrice, l.TaxRate, l.Amount)
	}
	tw.Flush()

	fmt.Fprintln(e.Stdout)
	tw = e.table()
	fmt.Fprintf(tw, "Subtotal\t%s%s\n", inv.Subtotal, cur)
	if inv.Discount != "" && strings.Trim(inv.Discount, "0.") != "" {
		fmt.Fprintf(tw, "Discount\t-%s%s\n", inv.Discount, cur)
	}
	fmt.Fprintf(tw, "Tax\t%s%s\n", inv.Tax, cur)
	fmt.Fprintf(tw, "Total\t%s%s\n", inv.Total, cur)
	fmt.Fprintf(tw, "Paid\t%s%s\n", inv.Paid, cur)
	fmt.Fprintf(tw, "Balance\t%s%s\n", inv.Balance, cur)
	tw.Flush()

	if len(inv.Payments) > 0 {
		fmt.Fprintln(e.Stdout)
		e.paymentsTable(inv.Payments)
	}
	return nil
}

// ---------- payments ----------

func (e *Env) paymentsList(ctx context.Context, args []string) error {
	fs, cm := newFlags("payments list", e)
	var from, to, client, inv string
	fs.StringVar(&from, "from", "", "paid on or after (YYYY-MM-DD)")
	fs.StringVar(&to, "to", "", "paid on or before (YYYY-MM-DD)")
	fs.StringVar(&client, "client", "", "client id, code or name")
	fs.StringVar(&inv, "invoice", "", "only this invoice's payments (number or id)")
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	var out api.List[api.Payment]
	if inv != "" {
		if from != "" || to != "" || client != "" {
			return usageError("--invoice can't be combined with --from, --to or --client")
		}
		id, err := c.invoiceID(ctx, inv)
		if err != nil {
			return err
		}
		err = c.get(ctx, fmt.Sprintf("/invoices/%d/payments", id), nil, &out)
		if err != nil {
			return err
		}
	} else if err := c.get(ctx, "/payments", addParams(url.Values{}, "from", from, "to", to, "client", client), &out); err != nil {
		return err
	}
	if cm.json {
		return e.printJSON(out)
	}
	if len(out.Data) == 0 {
		fmt.Fprintln(e.Stdout, "No payments.")
		return nil
	}
	return e.paymentsTable(out.Data)
}

func (e *Env) paymentsTable(ps []api.Payment) error {
	tw := e.table()
	fmt.Fprintln(tw, "PAID ON\tINVOICE\tCLIENT\tAMOUNT\tMETHOD\tNOTE")
	for _, p := range ps {
		note, _, _ := strings.Cut(p.Note, "\n")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s %s\t%s\t%s\n", p.PaidOn, p.InvoiceNumber, p.ClientName,
			p.Amount, p.Currency, or(p.Method, "-"), or(note, "-"))
	}
	return tw.Flush()
}
