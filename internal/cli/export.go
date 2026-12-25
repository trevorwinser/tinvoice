package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// exportTables are what `tinvoice export` takes, with the server's file
// for each. "lines" is short for invoice_lines.
var exportTables = map[string]string{
	"clients":       "clients.csv",
	"projects":      "projects.csv",
	"invoices":      "invoices.csv",
	"lines":         "invoice_lines.csv",
	"invoice_lines": "invoice_lines.csv",
	"payments":      "payments.csv",
	"all":           "all.zip",
}

// exportCmd is `tinvoice export TABLE`: it saves the same CSV (or zip) as
// Settings → Export & backup.
func (e *Env) exportCmd(ctx context.Context, table string, args []string) error {
	fs, cm := newFlags("export", e)
	from := fs.String("from", "", "first date (YYYY-MM-DD)")
	to := fs.String("to", "", "last date (YYYY-MM-DD)")
	out := fs.String("o", "", "where to save it (default: the file name the server gives; - for standard output)")
	if table == "" || strings.HasPrefix(table, "-") {
		return usageError("say which table: clients, projects, invoices, lines, payments or all")
	}
	file, ok := exportTables[strings.ToLower(table)]
	if !ok {
		return usageError(fmt.Sprintf("there's no table %q; say clients, projects, invoices, lines, payments or all", table))
	}
	if _, err := parse(fs, args, 0); err != nil {
		return err
	}
	c, err := e.connect(cm)
	if err != nil {
		return err
	}
	q := url.Values{}
	if *from != "" {
		q.Set("from", *from)
	}
	if *to != "" {
		q.Set("to", *to)
	}
	resp, err := c.do(ctx, "/export/"+file, q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if *out == "-" {
		_, err := io.Copy(e.Stdout, resp.Body)
		return err
	}
	name := *out
	if name == "" {
		name = filenameFrom(resp.Header.Get("Content-Disposition"), file)
	}
	if err := saveFile(name, resp.Body); err != nil {
		return err
	}
	fmt.Fprintf(e.Stderr, "Saved %s\n", name)
	return nil
}

// saveFile writes r to name through name.part, so a failed download
// doesn't leave a half file under the real name.
func saveFile(name string, r io.Reader) error {
	tmp := name + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("download: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
