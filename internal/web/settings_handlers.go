package web

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // register decoders for logo checks
	_ "image/png"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/fsutil"
	"github.com/trevorwinser/tinvoice/internal/gmail"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// ---------- shared form helpers ----------

// formErrors collects per-field messages; empty means valid.
type formErrors map[string]string

// text reads a trimmed form value and checks its length in characters.
func (e formErrors) text(r *http.Request, field, label string, max int) string {
	v := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue(field), "\r\n", "\n"))
	if n := len([]rune(v)); n > max {
		e[field] = fmt.Sprintf("%s can be at most %d characters (this is %d).", label, max, n)
	}
	return v
}

func (e formErrors) email(field, v string) {
	if v == "" || e[field] != "" {
		return
	}
	if a, err := mail.ParseAddress(v); err != nil || a.Address != v || !strings.Contains(v, ".") {
		e[field] = "Enter an email address like you@example.com."
	}
}

// termsDays reads a payment-terms field: whole days, 0–365.
func (e formErrors) termsDays(field, v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 365 {
		e[field] = "Enter a number of days from 0 to 365 (e.g. 30 for Net 30)."
		return 0
	}
	return n
}

func (s *server) settingsView(r *http.Request, section string, form map[string]string, errs formErrors, data any) view {
	v := view{Nav: "settings", Section: section, Form: form, Errors: errs, Data: data}
	if len(errs) == 0 {
		v.Flash = flash(r)
	}
	return v
}

// ---------- Business (PRD S2) ----------

type businessData struct {
	HasLogo bool
	LogoURL string
}

func businessForm(st store.Settings) map[string]string {
	return map[string]string{
		"business_name":        st.BusinessName,
		"business_address":     st.BusinessAddress,
		"business_email":       st.BusinessEmail,
		"business_phone":       st.BusinessPhone,
		"business_tax_id":      st.BusinessTaxID,
		"payment_instructions": st.PaymentInstructions,
	}
}

func (s *server) renderBusiness(w http.ResponseWriter, r *http.Request, status int, st store.Settings, form map[string]string, errs formErrors) {
	d := businessData{HasLogo: st.LogoPath != ""}
	if d.HasLogo {
		d.LogoURL = "/settings/logo"
		if fi, err := os.Stat(filepath.Join(s.UploadsDir, st.LogoPath)); err == nil {
			d.LogoURL = fmt.Sprintf("/settings/logo?v=%d", fi.ModTime().UnixNano())
		}
	}
	s.render(w, r, status, "settings_business", s.settingsView(r, "business", form, errs, d))
}

func (s *server) businessPage(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderBusiness(w, r, http.StatusOK, st, businessForm(st), nil)
}

func (s *server) saveBusiness(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	e := formErrors{}
	st.BusinessName = e.text(r, "business_name", "Business name", 200)
	st.BusinessAddress = e.text(r, "business_address", "Address", 1000)
	st.BusinessEmail = e.text(r, "business_email", "Email", 254)
	e.email("business_email", st.BusinessEmail)
	st.BusinessPhone = e.text(r, "business_phone", "Phone", 50)
	st.BusinessTaxID = e.text(r, "business_tax_id", "Tax ID", 100)
	st.PaymentInstructions = e.text(r, "payment_instructions", "Payment instructions", 2000)
	if len(e) > 0 {
		s.renderBusiness(w, r, http.StatusUnprocessableEntity, st, businessForm(st), e)
		return
	}
	if err := s.Store.UpdateSettings(r.Context(), st); err != nil {
		s.serverError(w, r, err)
		return
	}
	savedRedirect(w, r, "/settings/business", "saved")
}

// savedRedirect ends a successful settings save. It goes back to the page
// that was saved, or, when the save came from the "unsaved changes" prompt
// (app.js), on to the page the user was heading for, carrying the flash.
func savedRedirect(w http.ResponseWriter, r *http.Request, page, done string) {
	target := page
	if next := r.PostFormValue("next"); next != "" {
		target = safeNext(next)
	}
	u, err := url.Parse(target)
	if err != nil {
		u = &url.URL{Path: page}
	}
	q := u.Query()
	q.Set("done", done)
	u.RawQuery = q.Encode()
	u.Fragment = ""
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// ---------- logo ----------

const (
	maxLogoBytes  = 1 << 20 // design §7: 1 MB
	maxLogoPixels = 4000    // per side; bigger is a mistake (or a decompression bomb)
)

var logoTypes = map[string]string{"image/png": "png", "image/jpeg": "jpg"}

// logoFile is the only form a stored logo name can take, so a tampered
// database value can't point the file server elsewhere.
func logoFile(name string) bool { return name == "logo.png" || name == "logo.jpg" }

func (s *server) uploadLogo(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	fail := func(msg string) {
		s.renderBusiness(w, r, http.StatusUnprocessableEntity, st, businessForm(st), formErrors{"logo": msg})
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLogoBytes+64<<10) // room for the multipart wrapping
	f, _, err := r.FormFile("logo")
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			fail("That file is larger than 1 MB. Export a smaller PNG or JPEG and try again.")
		case errors.Is(err, http.ErrMissingFile):
			fail("Choose a PNG or JPEG file first.")
		default:
			fail("The upload didn't arrive in one piece. Try again.")
		}
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLogoBytes+1))
	if err != nil {
		fail("The upload didn't arrive in one piece. Try again.")
		return
	}
	if len(b) > maxLogoBytes {
		fail("That file is larger than 1 MB. Export a smaller PNG or JPEG and try again.")
		return
	}
	// Trust the bytes, not the file name or the browser's content type.
	ext, ok := logoTypes[http.DetectContentType(b)]
	if !ok {
		fail("Only PNG and JPEG images can be used as a logo.")
		return
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		fail("That image couldn't be read. It may be damaged; try exporting it again.")
		return
	}
	if cfg.Width > maxLogoPixels || cfg.Height > maxLogoPixels || cfg.Width == 0 || cfg.Height == 0 {
		fail(fmt.Sprintf("That image is %d×%d pixels; use one at most %d pixels on each side.", cfg.Width, cfg.Height, maxLogoPixels))
		return
	}

	name := "logo." + ext
	if err := fsutil.WriteFileAtomic(filepath.Join(s.UploadsDir, name), b); err != nil {
		s.serverError(w, r, err)
		return
	}
	old := st.LogoPath
	st.LogoPath = name
	if err := s.Store.UpdateSettings(r.Context(), st); err != nil {
		s.serverError(w, r, err)
		return
	}
	if old != "" && old != name && logoFile(old) {
		os.Remove(filepath.Join(s.UploadsDir, old))
	}
	s.Logger.Info("logo uploaded", "file", name, "bytes", len(b), "width", cfg.Width, "height", cfg.Height)
	savedRedirect(w, r, "/settings/business", "logo")
}

func (s *server) deleteLogo(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	old := st.LogoPath
	st.LogoPath = ""
	if err := s.Store.UpdateSettings(r.Context(), st); err != nil {
		s.serverError(w, r, err)
		return
	}
	if logoFile(old) {
		if err := os.Remove(filepath.Join(s.UploadsDir, old)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.Logger.Warn("remove logo file", "err", err)
		}
	}
	http.Redirect(w, r, "/settings/business?done=logoremoved", http.StatusSeeOther)
}

func (s *server) serveLogo(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !logoFile(st.LogoPath) {
		s.notFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(s.UploadsDir, st.LogoPath))
	if errors.Is(err, os.ErrNotExist) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	ct := "image/png"
	if strings.HasSuffix(st.LogoPath, ".jpg") {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Write(b)
}

// ---------- Invoicing (PRD S3) ----------

type invoicingData struct {
	NextNumber  string // preview of the next invoice number
	CurrentNext int64
	ScopeLabel  string // "for 2026" or ""
	NeedConfirm bool
	PerClient   bool // the format has {CLIENT}: next numbers are set per client
	PerProject  bool // the format has {PROJECT}: next numbers are set per project
}

func invoicingForm(st store.Settings, next int64) map[string]string {
	return map[string]string{
		"number_format":      st.NumberFormat,
		"next_seq":           strconv.FormatInt(next, 10),
		"default_currency":   st.DefaultCurrency,
		"default_terms_days": strconv.Itoa(st.DefaultTermsDays),
		"default_tax":        money.PercentInput(st.DefaultTaxBP),
		"default_line_kind":  st.DefaultLineKind,
		"default_unit":       st.DefaultUnit,
		"units":              strings.Join(st.Units, "\n"),
		"default_notes":      st.DefaultNotes,
		"default_footer":     st.DefaultFooter,
	}
}

func (s *server) invoicingData(f invoice.NumberFormat, next, current int64) invoicingData {
	today := s.today()
	d := invoicingData{NextNumber: f.Format(next, today, exampleCode, exampleProject), CurrentNext: current,
		PerClient: f.PerClient(), PerProject: f.PerProject()}
	if d.PerClient {
		d.NextNumber = f.Format(1, today, exampleCode, exampleProject)
	}
	if f.Yearly() {
		d.ScopeLabel = fmt.Sprintf(" for %d", today.Year())
	}
	return d
}

// exampleCode and exampleProject stand in for a client's and a project's
// codes in previews.
const (
	exampleCode    = "ACME"
	exampleProject = "WEB"
)

func (s *server) today() date.Date { return date.Today(s.Now(), s.Location) }

func (s *server) invoicingPage(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f, err := invoice.ParseNumberFormat(st.NumberFormat)
	if err != nil {
		s.serverError(w, r, fmt.Errorf("stored number format: %w", err))
		return
	}
	next, err := s.Store.NextSeq(r.Context(), store.SeqKey{Scope: f.Scope(s.today())})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "settings_invoicing",
		s.settingsView(r, "invoicing", invoicingForm(st, next), nil, s.invoicingData(f, next, next)))
}

func (s *server) saveInvoicing(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	e := formErrors{}
	form := map[string]string{}
	for _, k := range []string{"number_format", "next_seq", "default_currency", "default_terms_days",
		"default_tax", "default_line_kind", "default_unit"} {
		form[k] = strings.TrimSpace(r.PostFormValue(k))
	}

	f, err := invoice.ParseNumberFormat(form["number_format"])
	if err != nil {
		e["number_format"] = capitalize(err.Error()) + "."
	} else {
		st.NumberFormat = form["number_format"]
	}
	next, err := strconv.ParseInt(form["next_seq"], 10, 64)
	if err != nil || next < 1 || next > 999_999_999 {
		e["next_seq"] = "Enter a whole number, 1 or more."
	}
	if c, ok := money.Lookup(form["default_currency"]); ok {
		st.DefaultCurrency = c.Code
	} else {
		e["default_currency"] = "Choose a currency from the list."
	}
	st.DefaultTermsDays = e.termsDays("default_terms_days", form["default_terms_days"])
	if bp, err := money.ParsePercent(form["default_tax"]); err != nil {
		e["default_tax"] = "Enter a percentage from 0 to 100, like 13 or 8.25."
	} else {
		st.DefaultTaxBP = bp
	}
	if k := form["default_line_kind"]; k == string(invoice.Fixed) || k == string(invoice.Rate) {
		st.DefaultLineKind = k
	} else {
		e["default_line_kind"] = "Choose fixed price or quantity × rate."
	}
	st.DefaultUnit = e.text(r, "default_unit", "Unit", 20)
	unitsRaw := e.text(r, "units", "Units", 5000)
	var units []string
	for _, u := range strings.Split(unitsRaw, "\n") {
		if u = strings.TrimSpace(u); u == "" {
			continue
		}
		if len([]rune(u)) > 20 {
			e["units"] = fmt.Sprintf("%q is too long; keep each unit to 20 characters.", u)
		}
		units = append(units, u)
	}
	if len(units) > store.MaxUnits {
		e["units"] = fmt.Sprintf("Keep the list to %d units.", store.MaxUnits)
	}
	st.Units = store.MergeUnits(nil, units)
	form["units"] = unitsRaw
	st.DefaultNotes = e.text(r, "default_notes", "Notes", 2000)
	st.DefaultFooter = e.text(r, "default_footer", "Footer", 500)
	form["default_unit"], form["default_notes"], form["default_footer"] = st.DefaultUnit, st.DefaultNotes, st.DefaultFooter

	// The next number: it applies to the current scope of the (new) format.
	var current int64
	var data invoicingData
	if e["number_format"] == "" && f.PerClient() {
		// Each client counts on its own; their next numbers are on the client pages.
		delete(e, "next_seq")
		data = s.invoicingData(f, 1, 1)
	} else if e["number_format"] == "" {
		scope := f.Scope(s.today())
		if current, err = s.Store.NextSeq(ctx, store.SeqKey{Scope: scope}); err != nil {
			s.serverError(w, r, err)
			return
		}
		if e["next_seq"] == "" {
			data = s.invoicingData(f, next, current)
			used, err := s.Store.InvoiceNumberUsed(ctx, data.NextNumber)
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			switch {
			case used:
				e["next_seq"] = fmt.Sprintf("%s is already used by an invoice. Choose a higher number.", data.NextNumber)
			case next < current && r.PostFormValue("confirm_lower") != "1":
				e["next_seq"] = fmt.Sprintf("This is lower than the current next number (%d), so later invoices may run into numbers already issued. Tick the box below to confirm.", current)
				data.NeedConfirm = true
			}
		}
	}
	if len(e) > 0 {
		if data.NextNumber == "" {
			data.CurrentNext = current
		}
		s.render(w, r, http.StatusUnprocessableEntity, "settings_invoicing", s.settingsView(r, "invoicing", form, e, data))
		return
	}
	if err := s.Store.UpdateSettings(ctx, st); err != nil {
		s.serverError(w, r, err)
		return
	}
	if next != current && !f.PerClient() {
		if err := s.Store.SetNextSeq(ctx, store.SeqKey{Scope: f.Scope(s.today())}, next); err != nil {
			s.serverError(w, r, err)
			return
		}
		s.Logger.Info("next invoice number changed", "from", current, "to", next)
	}
	savedRedirect(w, r, "/settings/invoicing", "saved")
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ---------- Email (PRD E1) ----------

type emailData struct {
	Subject, Body string // rendered preview
	PreviewErr    string
	BusinessEmail string
	Previewing    bool
}

func (s *server) emailPreview(st store.Settings, subjectT, bodyT string) emailData {
	sample := gmail.Sample
	if st.BusinessName != "" {
		sample.BusinessName = st.BusinessName
	}
	if c, ok := money.Lookup(st.DefaultCurrency); ok {
		sample.Total = money.Format(100000, c)
		sample.Balance = sample.Total
	}
	d := emailData{BusinessEmail: st.BusinessEmail}
	subj, body, err := gmail.Render(subjectT, bodyT, sample)
	if err != nil {
		d.PreviewErr = err.Error()
	} else {
		d.Subject, d.Body = subj, body
	}
	return d
}

func (s *server) emailPage(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	form := map[string]string{"subject": st.EmailSubjectTmpl, "body": st.EmailBodyTmpl, "bcc_self": boolField(st.BCCSelf)}
	s.render(w, r, http.StatusOK, "settings_email",
		s.settingsView(r, "email", form, nil, s.emailPreview(st, st.EmailSubjectTmpl, st.EmailBodyTmpl)))
}

func (s *server) saveEmail(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	e := formErrors{}
	subject := e.text(r, "subject", "Subject", 300)
	body := e.text(r, "body", "Body", 5000)
	bcc := r.PostFormValue("bcc_self") == "1"
	if subject == "" {
		e["subject"] = "Enter a subject template."
	}
	if body == "" {
		e["body"] = "Enter a body template."
	}
	if len(e) == 0 {
		if err := gmail.Validate(subject, ""); err != nil {
			e["subject"] = capitalize(err.Error()) + "."
		}
		if err := gmail.Validate("x", body); err != nil {
			e["body"] = capitalize(err.Error()) + "."
		}
	}
	form := map[string]string{"subject": subject, "body": body, "bcc_self": boolField(bcc)}
	preview := r.PostFormValue("action") == "preview"
	if len(e) > 0 || preview {
		d := s.emailPreview(st, subject, body)
		d.Previewing = preview
		status := http.StatusOK
		if len(e) > 0 {
			status = http.StatusUnprocessableEntity
		}
		s.render(w, r, status, "settings_email", s.settingsView(r, "email", form, e, d))
		return
	}
	st.EmailSubjectTmpl, st.EmailBodyTmpl, st.BCCSelf = subject, body, bcc
	if err := s.Store.UpdateSettings(r.Context(), st); err != nil {
		s.serverError(w, r, err)
		return
	}
	savedRedirect(w, r, "/settings/email", "saved")
}

func boolField(b bool) string {
	if b {
		return "1"
	}
	return ""
}

// ---------- About ----------

type aboutData struct {
	Version, TimeZone, Now, DataDir string
}

func (s *server) aboutPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "settings_about", s.settingsView(r, "about", nil, nil, aboutData{
		Version:  s.Version,
		TimeZone: s.Location.String(),
		Now:      s.Now().In(s.Location).Format("2006-01-02 15:04 MST"),
		DataDir:  s.DataDir,
	}))
}
