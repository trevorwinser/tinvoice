package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/backup"
	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/export"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// Settings → Export & backup (PRD D3, B2; design §11).

type dataPageData struct {
	DataDir string
	Today   string
	Files   []exportFile
}

type exportFile struct{ Name, File, About string }

// The export page's rows: what each file holds.
var exportFiles = []exportFile{
	{"Invoices", "invoices.csv", "one row per invoice: totals, paid, balance, status as of today"},
	{"Invoice lines", "invoice_lines.csv", "every line of those invoices, with its invoice number"},
	{"Payments", "payments.csv", "one row per payment, by the date paid"},
	{"Clients", "clients.csv", "every client, archived ones included (dates don't apply)"},
	{"Projects", "projects.csv", "every project, with its client (dates don't apply)"},
}

func (s *server) dataPage(w http.ResponseWriter, r *http.Request) {
	s.renderDataPage(w, r, http.StatusOK, nil, nil)
}

func (s *server) renderDataPage(w http.ResponseWriter, r *http.Request, status int, form map[string]string, errs formErrors) {
	s.render(w, r, status, "settings_data", s.settingsView(r, "data", form, errs, dataPageData{
		DataDir: s.DataDir, Today: s.today().String(), Files: exportFiles,
	}))
}

// exportRange reads the from/to filter, re-showing the page with the
// problem when it's wrong.
func (s *server) exportRange(w http.ResponseWriter, r *http.Request) (date.Date, date.Date, bool) {
	q := r.URL.Query()
	form := map[string]string{"from": strings.TrimSpace(q.Get("from")), "to": strings.TrimSpace(q.Get("to"))}
	from, to, errs := parseRange(form["from"], form["to"])
	if len(errs) > 0 {
		s.renderDataPage(w, r, http.StatusUnprocessableEntity, form, errs)
		return from, to, false
	}
	return from, to, true
}

// parseRange reads an optional from/to date range.
func parseRange(fromS, toS string) (from, to date.Date, errs formErrors) {
	errs = formErrors{}
	var err error
	if fromS != "" {
		if from, err = date.Parse(fromS); err != nil {
			errs["from"] = "Use YYYY-MM-DD, or leave it empty for no start."
		}
	}
	if toS != "" {
		if to, err = date.Parse(toS); err != nil {
			errs["to"] = "Use YYYY-MM-DD, or leave it empty for no end."
		}
	}
	if len(errs) == 0 && !from.IsZero() && !to.IsZero() && to.Before(from) {
		errs["to"] = "The end date is before the start date."
	}
	return from, to, errs
}

// csvName is e.g. invoices-2026-03-01-to-2026-03-31.csv, or
// invoices-2026-12-16.csv (the export date) with no range. ext is ".csv"
// or ".zip".
func (s *server) csvName(kind, ext string, from, to date.Date) string {
	switch {
	case !from.IsZero() && !to.IsZero():
		return fmt.Sprintf("%s-%s-to-%s%s", kind, from, to, ext)
	case !from.IsZero():
		return fmt.Sprintf("%s-from-%s%s", kind, from, ext)
	case !to.IsZero():
		return fmt.Sprintf("%s-to-%s%s", kind, to, ext)
	}
	return fmt.Sprintf("%s-%s%s", kind, s.today(), ext)
}

func sendFile(w http.ResponseWriter, contentType, name string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(body)
}

// exportTable writes one table's CSV (export.Tables). from and to apply to
// the dated tables only.
func (s *server) exportTable(ctx context.Context, w io.Writer, table string, from, to date.Date) error {
	switch table {
	case "clients", "projects":
		clients, err := s.Store.ListClients(ctx, store.ClientFilter{IncludeArchived: true})
		if err != nil {
			return err
		}
		if table == "clients" {
			st, err := s.Store.GetSettings(ctx)
			if err != nil {
				return err
			}
			return export.Clients(w, clients, st.DefaultCurrency, st.DefaultTermsDays, s.Location)
		}
		byID := make(map[int64]store.Client, len(clients))
		for _, c := range clients {
			byID[c.ID] = c
		}
		projects, err := s.Store.ListProjects(ctx, 0, true)
		if err != nil {
			return err
		}
		// Grouped by client, in client order, as a reader expects.
		order := make(map[int64]int, len(clients))
		for i, c := range clients {
			order[c.ID] = i
		}
		sort.SliceStable(projects, func(i, j int) bool { return order[projects[i].ClientID] < order[projects[j].ClientID] })
		return export.Projects(w, projects, byID, s.Location)
	case "invoices", "invoice_lines":
		rows, err := s.Store.ListInvoices(ctx, store.InvoiceFilter{From: from, To: to, Sort: "oldest"}, s.today())
		if err != nil {
			return err
		}
		if table == "invoices" {
			return export.Invoices(w, rows, s.Location)
		}
		ids := make([]int64, 0, len(rows))
		for _, r := range rows {
			if r.Frozen != nil {
				ids = append(ids, r.ID)
			}
		}
		lines, err := s.Store.InvoiceLines(ctx, ids)
		if err != nil {
			return err
		}
		return export.Lines(w, rows, lines)
	case "payments":
		rows, err := s.Store.ListPaymentRecords(ctx, from, to)
		if err != nil {
			return err
		}
		return export.Payments(w, rows)
	}
	return fmt.Errorf("export: no table %q", table)
}

// exportAll writes the zip of every table.
func (s *server) exportAll(ctx context.Context, w io.Writer, from, to date.Date) error {
	files := map[string][]byte{}
	for _, t := range export.Tables {
		var b bytes.Buffer
		if err := s.exportTable(ctx, &b, t.Name, from, to); err != nil {
			return err
		}
		files[t.Name] = b.Bytes()
	}
	return export.Zip(w, files, s.Now())
}

// exportable reports whether file is an export: a table's CSV or all.zip.
func exportable(file string) bool {
	table, isCSV := strings.CutSuffix(file, ".csv")
	return (isCSV && export.IsTable(table)) || file == "all.zip"
}

// exportFile writes an export (see exportable) and gives its content type
// and download name.
func (s *server) exportFile(ctx context.Context, w io.Writer, file string, from, to date.Date) (ctype, name string, err error) {
	if file == "all.zip" {
		return "application/zip", s.csvName("tinvoice-export", ".zip", from, to), s.exportAll(ctx, w, from, to)
	}
	table := strings.TrimSuffix(file, ".csv")
	if err := s.exportTable(ctx, w, table, from, to); err != nil {
		return "", "", err
	}
	if !datedTable(table) {
		from, to = date.Date{}, date.Date{}
	}
	return "text/csv; charset=utf-8", s.csvName(strings.ReplaceAll(table, "_", "-"), ".csv", from, to), nil
}

// exportDownload serves /export/{table}.csv and /export/all.zip.
func (s *server) exportDownload(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if !exportable(file) {
		s.notFound(w, r)
		return
	}
	from, to, ok := s.exportRange(w, r)
	if !ok {
		return
	}
	var b bytes.Buffer
	ctype, name, err := s.exportFile(r.Context(), &b, file, from, to)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	sendFile(w, ctype, name, b.Bytes())
}

func datedTable(name string) bool {
	for _, t := range export.Tables {
		if t.Name == name {
			return t.Dated != ""
		}
	}
	return false
}

// backupDownload streams tinvoice-backup-YYYY-MM-DD.zip. Once the zip has
// started, a failure can only be logged: the download then ends short and
// the zip won't open, which the browser shows as a failed download.
func (s *server) backupDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tinvoice-backup-%s.zip"`, s.today()))
	w.Header().Set("Cache-Control", "no-store")
	// The server's write timeout suits pages, not a zip of every PDF over a
	// slow link: give the backup longer. A writer that can't set deadlines
	// keeps the default, so the error is ignored.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Minute))
	err := backup.Write(r.Context(), w, backup.Options{
		DB: s.Store.W, TempDir: s.DataDir, Now: s.Now(),
		Dirs: map[string]string{"uploads": s.UploadsDir, "pdfs": s.PDFsDir},
	})
	if err != nil {
		s.Logger.Error("backup failed", "err", err)
		return
	}
	s.Logger.Info("backup downloaded")
}
