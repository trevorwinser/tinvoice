package web

import (
	"bytes"
	"fmt"
	"net/http"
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
}

func (s *server) dataPage(w http.ResponseWriter, r *http.Request) {
	s.renderDataPage(w, r, http.StatusOK, nil, nil)
}

func (s *server) renderDataPage(w http.ResponseWriter, r *http.Request, status int, form map[string]string, errs formErrors) {
	s.render(w, r, status, "settings_data", s.settingsView(r, "data", form, errs, dataPageData{
		DataDir: s.DataDir, Today: s.today().String(),
	}))
}

// exportRange reads the from/to filter. The prefix ("inv" or "pay") keeps
// the two forms' fields and errors apart on the page.
func (s *server) exportRange(w http.ResponseWriter, r *http.Request, prefix string) (date.Date, date.Date, bool) {
	q := r.URL.Query()
	form := map[string]string{prefix + "_from": strings.TrimSpace(q.Get("from")), prefix + "_to": strings.TrimSpace(q.Get("to"))}
	errs := formErrors{}
	var from, to date.Date
	var err error
	if v := form[prefix+"_from"]; v != "" {
		if from, err = date.Parse(v); err != nil {
			errs[prefix+"_from"] = "Use YYYY-MM-DD, or leave it empty for no start."
		}
	}
	if v := form[prefix+"_to"]; v != "" {
		if to, err = date.Parse(v); err != nil {
			errs[prefix+"_to"] = "Use YYYY-MM-DD, or leave it empty for no end."
		}
	}
	if len(errs) == 0 && !from.IsZero() && !to.IsZero() && to.Before(from) {
		errs[prefix+"_to"] = "The end date is before the start date."
	}
	if len(errs) > 0 {
		s.renderDataPage(w, r, http.StatusUnprocessableEntity, form, errs)
		return from, to, false
	}
	return from, to, true
}

// csvName is e.g. invoices-2026-03-01-to-2026-03-31.csv, or
// invoices-2026-12-16.csv (the export date) with no range.
func (s *server) csvName(kind string, from, to date.Date) string {
	switch {
	case !from.IsZero() && !to.IsZero():
		return fmt.Sprintf("%s-%s-to-%s.csv", kind, from, to)
	case !from.IsZero():
		return fmt.Sprintf("%s-from-%s.csv", kind, from)
	case !to.IsZero():
		return fmt.Sprintf("%s-to-%s.csv", kind, to)
	}
	return fmt.Sprintf("%s-%s.csv", kind, s.today())
}

func sendCSV(w http.ResponseWriter, name string, body []byte) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(body)
}

func (s *server) exportInvoices(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.exportRange(w, r, "inv")
	if !ok {
		return
	}
	rows, err := s.Store.ListInvoices(r.Context(), store.InvoiceFilter{From: from, To: to, Sort: "oldest"}, s.today())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var b bytes.Buffer
	if err := export.Invoices(&b, rows, s.Location); err != nil {
		s.serverError(w, r, err)
		return
	}
	sendCSV(w, s.csvName("invoices", from, to), b.Bytes())
}

func (s *server) exportPayments(w http.ResponseWriter, r *http.Request) {
	from, to, ok := s.exportRange(w, r, "pay")
	if !ok {
		return
	}
	rows, err := s.Store.ListPaymentRecords(r.Context(), from, to)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var b bytes.Buffer
	if err := export.Payments(&b, rows); err != nil {
		s.serverError(w, r, err)
		return
	}
	sendCSV(w, s.csvName("payments", from, to), b.Bytes())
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
