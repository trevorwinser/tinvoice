package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
	iv "github.com/trevorwinser/tinvoice/internal/view" // invoice view model
)

const (
	blankRowsNew  = 5 // empty line rows on a new draft without JS (design §8.3)
	blankRowsEdit = 2
	addRowsStep   = 5
)

// ---------- form model ----------

// lineRow is one line as typed, with its errors.
type lineRow struct {
	Kind, Desc, Qty, Unit, Price, Tax string
	Amount                            string // formatted, when the row is valid
	Errors                            map[string]string
}

func (r lineRow) blank() bool {
	return strings.TrimSpace(r.Desc) == "" && strings.TrimSpace(r.Qty) == "" && strings.TrimSpace(r.Price) == ""
}

// clientOption feeds the client picker; the data attributes let app.js
// update the currency and due date when the client changes.
type clientOption struct {
	ID        int64
	Name      string
	Archived  bool
	Currency  money.Currency
	Terms     int
	DefaultPO string
}

// projectOption feeds the project picker: app.js shows only the chosen
// client's projects and fills in the PO # from the defaults.
type projectOption struct {
	ID        int64
	ClientID  int64
	Name      string
	Archived  bool
	DefaultPO string // "" = the client's
}

type invoiceFormData struct {
	ID          int64 // 0 for a new draft
	Clients     []clientOption
	Projects    []projectOption // every client's; app.js filters them
	ProjectID   string          // the selected project
	Rows        []lineRow
	TemplateRow lineRow // the blank row app.js clones
	Unsaved     bool    // re-shown after a POST: what's on screen isn't saved
	Currency    money.Currency
	Totals      *invoice.Totals
	DefaultKind string
	DefaultUnit string
	DefaultTax  string
	Units       []string // suggestions for the unit boxes
}

type invoiceForm struct {
	ClientID, ProjectID, PO     string
	IssueDate, DueDate          string
	DiscountKind, DiscountValue string
	Notes, Terms                string
}

func (f invoiceForm) values() map[string]string {
	return map[string]string{
		"client_id": f.ClientID, "project_id": f.ProjectID, "po": f.PO, "issue_date": f.IssueDate, "due_date": f.DueDate,
		"discount_kind": f.DiscountKind, "discount_value": f.DiscountValue, "notes": f.Notes, "terms": f.Terms,
	}
}

// effective returns a client's currency and payment terms, falling back to
// the defaults (PRD C3).
func effective(c store.Client, st store.Settings) (money.Currency, int) {
	code := c.Currency
	if code == "" {
		code = st.DefaultCurrency
	}
	cur, ok := money.Lookup(code)
	if !ok {
		cur, _ = money.Lookup("USD")
	}
	terms := st.DefaultTermsDays
	if c.TermsDays != nil {
		terms = *c.TermsDays
	}
	return cur, terms
}

func (s *server) clientOptions(r *http.Request, st store.Settings, include int64) ([]clientOption, error) {
	list, err := s.Store.ListClients(r.Context(), store.ClientFilter{IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	var out []clientOption
	for _, c := range list {
		if c.Archived() && c.ID != include {
			continue
		}
		cur, terms := effective(c, st)
		out = append(out, clientOption{ID: c.ID, Name: c.Name, Archived: c.Archived(), Currency: cur, Terms: terms,
			DefaultPO: c.DefaultPO})
	}
	return out, nil
}

// projectOptions lists active projects, plus include (the draft's current
// project) even when archived.
func (s *server) projectOptions(r *http.Request, include int64) ([]projectOption, error) {
	list, err := s.Store.ListProjects(r.Context(), 0, true)
	if err != nil {
		return nil, err
	}
	var out []projectOption
	for _, p := range list {
		if p.Archived() && p.ID != include {
			continue
		}
		out = append(out, projectOption{ID: p.ID, ClientID: p.ClientID, Name: p.Name, Archived: p.Archived(), DefaultPO: p.DefaultPO})
	}
	return out, nil
}

func blankRows(n int, st store.Settings) []lineRow {
	rows := make([]lineRow, n)
	for i := range rows {
		rows[i] = lineRow{Kind: st.DefaultLineKind, Unit: st.DefaultUnit, Tax: money.PercentInput(st.DefaultTaxBP)}
	}
	return rows
}

func (s *server) renderInvoiceForm(w http.ResponseWriter, r *http.Request, status int, st store.Settings,
	id int64, f invoiceForm, rows []lineRow, errs formErrors, totals *invoice.Totals) {
	cid, _ := strconv.ParseInt(f.ClientID, 10, 64)
	opts, err := s.clientOptions(r, st, cid)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	cur, _ := money.Lookup(st.DefaultCurrency)
	for _, o := range opts {
		if o.ID == cid {
			cur = o.Currency
		}
	}
	pid, _ := strconv.ParseInt(f.ProjectID, 10, 64)
	projects, err := s.projectOptions(r, pid)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := invoiceFormData{ID: id, Clients: opts, Projects: projects, ProjectID: f.ProjectID, Rows: rows, TemplateRow: blankRows(1, st)[0], Currency: cur, Totals: totals,
		Unsaved:     r.Method == http.MethodPost,
		DefaultKind: st.DefaultLineKind, DefaultUnit: st.DefaultUnit, DefaultTax: money.PercentInput(st.DefaultTaxBP)}
	d.Units = store.MergeUnits([]string{st.DefaultUnit}, st.Units)
	v := view{Nav: "invoices", Form: f.values(), Errors: errs, Data: d}
	if len(errs) == 0 {
		v.Flash = flash(r)
	}
	s.render(w, r, status, "invoice_form", v)
}

// parseInvoiceForm reads and checks the draft form. It returns the draft
// (valid only when errs is empty), what was typed, and the line rows.
// currency, when not "", replaces the client's (imports keep their own).
func (s *server) parseInvoiceForm(r *http.Request, st store.Settings, currentClient, currentProject int64, currency string) (store.Draft, invoiceForm, []lineRow, formErrors, error) {
	e := formErrors{}
	f := invoiceForm{
		ClientID:      strings.TrimSpace(r.PostFormValue("client_id")),
		ProjectID:     strings.TrimSpace(r.PostFormValue("project_id")),
		IssueDate:     strings.TrimSpace(r.PostFormValue("issue_date")),
		DueDate:       strings.TrimSpace(r.PostFormValue("due_date")),
		DiscountKind:  r.PostFormValue("discount_kind"),
		DiscountValue: strings.TrimSpace(r.PostFormValue("discount_value")),
	}
	var d store.Draft
	f.Notes = e.text(r, "notes", "Notes", 2000)
	f.Terms = e.text(r, "terms", "Terms", 500)
	f.PO = e.text(r, "po", "PO #", maxPO)
	d.Notes, d.Terms, d.PONumber = f.Notes, f.Terms, f.PO

	// Client → currency and terms.
	cur, _ := money.Lookup(st.DefaultCurrency)
	terms := st.DefaultTermsDays
	cid, err := strconv.ParseInt(f.ClientID, 10, 64)
	if err != nil || cid < 1 {
		e["client_id"] = "Choose a client."
	} else {
		c, err := s.Store.GetClient(r.Context(), cid)
		switch {
		case errors.Is(err, store.ErrNotFound):
			e["client_id"] = "Choose a client."
		case err != nil:
			return d, f, nil, e, err
		case c.Archived() && c.ID != currentClient:
			e["client_id"] = "That client is archived. Restore it first, or choose another."
		default:
			d.ClientID = c.ID
			cur, terms = effective(c, st)
		}
	}
	if currency != "" {
		if c, ok := money.Lookup(currency); ok {
			cur = c
		} else {
			e["currency"] = fmt.Sprintf("%q isn't a currency tinvoice knows; use a code like USD or EUR.", currency)
		}
	}
	d.Currency = cur.Code

	// Project: optional, one of the client's.
	if f.ProjectID != "" {
		var p store.Project
		pid, err := strconv.ParseInt(f.ProjectID, 10, 64)
		if err != nil || pid < 1 {
			err = store.ErrNotFound
		} else {
			p, err = s.Store.GetProject(r.Context(), pid)
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
			e["project_id"] = "Choose one of the client's projects, or none."
		case err != nil:
			return d, f, nil, e, err
		case d.ClientID != 0 && p.ClientID != d.ClientID:
			e["project_id"] = "That project belongs to another client. Choose one of this client's projects, or none."
		case p.Archived() && p.ID != currentProject:
			e["project_id"] = "That project is archived. Restore it first, or choose another."
		default:
			d.ProjectID = p.ID
		}
	}

	// Dates: an empty due date follows the client's terms.
	issue, err := date.Parse(f.IssueDate)
	if err != nil {
		e["issue_date"] = "Enter the issue date as YYYY-MM-DD."
	}
	d.IssueDate = issue
	if f.DueDate == "" && e["issue_date"] == "" {
		d.DueDate = issue.AddDays(terms)
		f.DueDate = d.DueDate.String()
	} else if due, err := date.Parse(f.DueDate); err != nil {
		e["due_date"] = "Enter the due date as YYYY-MM-DD, or leave it empty to use the payment terms."
	} else if e["issue_date"] == "" && due.Before(issue) {
		e["due_date"] = "The due date can't be before the issue date."
	} else {
		d.DueDate = due
	}

	// Discount.
	switch invoice.DiscountKind(f.DiscountKind) {
	case invoice.PercentDiscount:
		bp, err := money.ParsePercent(f.DiscountValue)
		if err != nil || f.DiscountValue == "" {
			e["discount_value"] = "Enter a percentage from 0 to 100, like 10 or 12.5."
		}
		d.Discount = invoice.Discount{Kind: invoice.PercentDiscount, Value: bp}
	case invoice.FixedDiscount:
		m, err := money.ParseAmount(f.DiscountValue, cur)
		if err != nil || m < 0 {
			e["discount_value"] = "Enter an amount, like 100 or 49.50."
		}
		d.Discount = invoice.Discount{Kind: invoice.FixedDiscount, Value: int64(m)}
	default:
		f.DiscountKind, f.DiscountValue = string(invoice.NoDiscount), ""
		d.Discount = invoice.Discount{Kind: invoice.NoDiscount}
	}

	// Lines: parallel arrays, one entry per row, blank rows skipped.
	kinds, descs := r.PostForm["line_kind"], r.PostForm["line_desc"]
	qtys, units, prices, taxes := r.PostForm["line_qty"], r.PostForm["line_unit"], r.PostForm["line_price"], r.PostForm["line_tax"]
	at := func(a []string, i int) string {
		if i < len(a) {
			return strings.TrimSpace(a[i])
		}
		return ""
	}
	var rows []lineRow
	for i := range descs {
		row := lineRow{Kind: at(kinds, i), Desc: at(descs, i), Qty: at(qtys, i), Unit: at(units, i), Price: at(prices, i), Tax: at(taxes, i)}
		if row.blank() {
			continue
		}
		row.Errors = map[string]string{}
		l := store.Line{Description: row.Desc, Kind: invoice.LineKind(row.Kind), Unit: row.Unit}
		if row.Desc == "" {
			row.Errors["desc"] = "Describe this line."
		} else if len([]rune(row.Desc)) > 500 {
			row.Errors["desc"] = "Keep it to 500 characters."
		}
		if l.Kind != invoice.Fixed && l.Kind != invoice.Rate {
			l.Kind, row.Kind = invoice.Rate, string(invoice.Rate)
		}
		if p, err := money.ParseAmount(row.Price, cur); err != nil || row.Price == "" {
			row.Errors["price"] = "Enter an amount."
		} else {
			l.UnitPrice = p
		}
		if l.Kind == invoice.Rate {
			// Credits are fixed lines with a negative amount (design §8.3), so a
			// rate line is a positive quantity at a rate of zero or more.
			if q, err := money.ParseQuantity(row.Qty); err != nil || row.Qty == "" {
				row.Errors["qty"] = "Enter a quantity (up to 3 decimals)."
			} else if q <= 0 {
				row.Errors["qty"] = "Enter a quantity above 0."
			} else {
				l.QuantityMilli = q
			}
			if _, bad := row.Errors["price"]; !bad && l.UnitPrice < 0 {
				row.Errors["price"] = "A rate can't be negative. For a credit, use a fixed line with a negative amount."
			}
			if len([]rune(row.Unit)) > 20 {
				row.Errors["unit"] = "Keep the unit short."
			}
		} else {
			l.QuantityMilli, l.Unit = 1000, ""
		}
		if bp, err := money.ParsePercent(row.Tax); err != nil {
			row.Errors["tax"] = "0–100%."
		} else {
			l.TaxBP = bp
		}
		if len(row.Errors) > 0 {
			e["lines"] = "Some lines need fixing."
		}
		d.Lines = append(d.Lines, l)
		rows = append(rows, row)
	}
	if len(rows) > store.MaxLines {
		e["lines"] = fmt.Sprintf("An invoice can have at most %d lines.", store.MaxLines)
	}
	return d, f, rows, e, nil
}

// previewTotals computes totals for a re-rendered form when the lines are
// valid, and fills in each row's amount.
func previewTotals(d store.Draft, rows []lineRow, cur money.Currency) *invoice.Totals {
	lines := make([]invoice.Line, len(d.Lines))
	for i, l := range d.Lines {
		if len(rows[i].Errors) > 0 {
			return nil
		}
		lines[i] = invoice.Line{Kind: l.Kind, QuantityMilli: l.QuantityMilli, UnitPrice: l.UnitPrice, TaxBP: l.TaxBP}
	}
	t, err := invoice.Calculate(lines, d.Discount)
	if err != nil {
		return nil
	}
	for i := range rows {
		rows[i].Amount = money.Format(t.LineAmounts[i], cur)
	}
	return &t
}

// ---------- new / create ----------

func (s *server) invoiceNew(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := invoiceForm{IssueDate: s.today().String(), DiscountKind: string(invoice.NoDiscount), Notes: st.DefaultNotes}
	if cid, err := strconv.ParseInt(r.URL.Query().Get("client"), 10, 64); err == nil {
		if c, err := s.Store.GetClient(r.Context(), cid); err == nil && !c.Archived() {
			f.ClientID = strconv.FormatInt(c.ID, 10)
			_, terms := effective(c, st)
			f.DueDate = s.today().AddDays(terms).String()
			f.PO = c.DefaultPO
			// ?project= (from a project link) picks it, with its default PO.
			if pid, err := strconv.ParseInt(r.URL.Query().Get("project"), 10, 64); err == nil {
				if p, err := s.Store.GetProject(r.Context(), pid); err == nil && p.ClientID == c.ID && !p.Archived() {
					f.ProjectID = strconv.FormatInt(p.ID, 10)
					f.PO = store.DefaultPO(c, &p)
				}
			}
		}
	}
	s.renderInvoiceForm(w, r, http.StatusOK, st, 0, f, blankRows(blankRowsNew, st), nil, nil)
}

func (s *server) invoiceCreate(w http.ResponseWriter, r *http.Request) {
	s.saveDraft(w, r, 0, 0, 0)
}

// saveDraft handles both create (id 0) and update.
func (s *server) saveDraft(w http.ResponseWriter, r *http.Request, id, currentClient, currentProject int64) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d, f, rows, e, err := s.parseInvoiceForm(r, st, currentClient, currentProject, "")
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	cur, _ := money.Lookup(d.Currency)

	// "Add more rows" (without JS): re-show the form with extra blank rows.
	if r.PostFormValue("action") == "addrows" {
		rows = append(rows, blankRows(addRowsStep, st)...)
		s.renderInvoiceForm(w, r, http.StatusOK, st, id, f, rows, nil, previewTotals(d, rows[:len(d.Lines)], cur))
		return
	}
	if len(e) > 0 {
		totals := previewTotals(d, rows, cur)
		rows = append(rows, blankRows(blankRowsEdit, st)...)
		s.renderInvoiceForm(w, r, http.StatusUnprocessableEntity, st, id, f, rows, e, totals)
		return
	}

	if id == 0 {
		id, err = s.Store.CreateDraft(r.Context(), d, s.Now())
	} else {
		err = s.Store.UpdateDraft(r.Context(), id, d, s.Now())
	}
	switch {
	case errors.Is(err, store.ErrProjectMismatch):
		// The project changed hands between the check and the save.
		cur, _ := money.Lookup(d.Currency)
		totals := previewTotals(d, rows, cur)
		rows = append(rows, blankRows(blankRowsEdit, st)...)
		s.renderInvoiceForm(w, r, http.StatusUnprocessableEntity, st, id, f, rows,
			formErrors{"project_id": "That project belongs to another client."}, totals)
		return
	case errors.Is(err, store.ErrNotDraft):
		s.notDraft(w, r, id)
		return
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w, r)
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	// New units typed on lines join the list in Settings → Invoicing.
	var units []string
	for _, l := range d.Lines {
		units = append(units, l.Unit)
	}
	if err := s.Store.AddUnits(r.Context(), units); err != nil {
		s.Logger.Warn("saving units list", "err", err)
	}
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d?done=saved", id), http.StatusSeeOther)
}

func (s *server) notDraft(w http.ResponseWriter, r *http.Request, id int64) {
	s.errorPage(w, r, http.StatusConflict, "This invoice is locked",
		fmt.Sprintf("Only drafts can be changed. Invoice %d has been finalized; to correct it, void it and issue a new one.", id))
}

// ---------- load / show ----------

func (s *server) loadInvoice(w http.ResponseWriter, r *http.Request) (store.Invoice, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.notFound(w, r)
		return store.Invoice{}, false
	}
	inv, err := s.Store.GetInvoice(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return inv, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return inv, false
	}
	return inv, true
}

type invoiceViewData struct {
	Inv         store.Invoice
	View        iv.Invoice
	Status      invoice.Status
	Overdue     bool
	Balance     money.Minor
	CanMarkSent bool           // finalized, not sent, not void
	CanVoid     bool           // finalized, not void, no payments
	Send        *sendPanel     // the Gmail checklist; nil unless finalized, unsent and not void
	Payments    *paymentsPanel // nil for drafts
	Overpaid    money.Minor    // > 0 when more was paid than the total
}

func (s *server) invoiceShow(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	s.renderInvoice(w, r, http.StatusOK, inv, nil, nil)
}

// renderInvoice shows the invoice page; errs and form carry a rejected void
// or Gmail step, and override the send panel's starting values.
func (s *server) renderInvoice(w http.ResponseWriter, r *http.Request, status int, inv store.Invoice,
	errs formErrors, form map[string]string) {
	s.renderInvoiceWith(w, r, status, inv, errs, form, 0)
}

// renderInvoiceWith also carries a payment that's more than the balance
// (overBy > 0), to be confirmed.
func (s *server) renderInvoiceWith(w http.ResponseWriter, r *http.Request, status int, inv store.Invoice,
	errs formErrors, form map[string]string, overBy money.Minor) {
	v, err := s.invoiceView(r.Context(), inv)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	facts := inv.Facts(v.Total)
	st := facts.Status()
	d := invoiceViewData{Inv: inv, View: v, Status: st, Overdue: facts.Overdue(s.today()), Balance: facts.Balance(),
		CanMarkSent: inv.FinalizedAt != nil && inv.SentAt == nil && inv.VoidedAt == nil,
		CanVoid:     inv.FinalizedAt != nil && inv.VoidedAt == nil && inv.Paid == 0}
	if d.Balance < 0 {
		d.Overpaid = -d.Balance
	}
	defaults := map[string]string{}
	if d.CanMarkSent {
		panel, sendForm, err := s.sendDefaults(r.Context(), inv, v)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		d.Send = panel
		for k, val := range sendForm {
			defaults[k] = val
		}
	}
	payments, payForm, err := s.paymentsFor(r.Context(), inv, d.Balance)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if payments != nil {
		payments.OverBy = overBy
		d.Payments = payments
		for k, val := range payForm {
			defaults[k] = val
		}
	}
	for k, val := range form {
		defaults[k] = val
	}
	form = defaults
	pv := view{Nav: "invoices", Data: d, Errors: errs, Form: form}
	if len(errs) == 0 {
		pv.Flash = flash(r)
	}
	s.render(w, r, status, "invoice", pv)
}

// ---------- edit / update ----------

func formFromInvoice(inv store.Invoice, cur money.Currency) (invoiceForm, []lineRow) {
	f := invoiceForm{
		ClientID: strconv.FormatInt(inv.ClientID, 10), PO: inv.PONumber,
		IssueDate: inv.IssueDate.String(), DueDate: inv.DueDate.String(),
		DiscountKind: string(inv.Discount.Kind), Notes: inv.Notes, Terms: inv.Terms,
	}
	switch inv.Discount.Kind {
	case invoice.PercentDiscount:
		f.DiscountValue = money.PercentInput(inv.Discount.Value)
	case invoice.FixedDiscount:
		f.DiscountValue = money.Input(money.Minor(inv.Discount.Value), cur)
	}
	if inv.ProjectID != 0 {
		f.ProjectID = strconv.FormatInt(inv.ProjectID, 10)
	}
	rows := make([]lineRow, len(inv.Lines))
	for i, l := range inv.Lines {
		rows[i] = lineRow{Kind: string(l.Kind), Desc: l.Description, Unit: l.Unit,
			Price: money.Input(l.UnitPrice, cur), Tax: money.PercentInput(l.TaxBP), Amount: money.Format(l.Amount, cur)}
		if l.Kind == invoice.Rate {
			rows[i].Qty = money.FormatQuantity(l.QuantityMilli)
		}
	}
	return f, rows
}

func (s *server) invoiceEdit(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt != nil {
		s.notDraft(w, r, inv.ID)
		return
	}
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	cur, _ := money.Lookup(inv.Currency)
	f, rows := formFromInvoice(inv, cur)
	t, err := inv.Totals()
	var totals *invoice.Totals
	if err == nil {
		totals = &t
	}
	rows = append(rows, blankRows(blankRowsEdit, st)...)
	s.renderInvoiceForm(w, r, http.StatusOK, st, inv.ID, f, rows, nil, totals)
}

func (s *server) invoiceUpdate(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	if inv.FinalizedAt != nil {
		s.notDraft(w, r, inv.ID)
		return
	}
	s.saveDraft(w, r, inv.ID, inv.ClientID, inv.ProjectID)
}

// ---------- delete / duplicate ----------

func (s *server) invoiceDelete(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	err := s.Store.DeleteDraft(r.Context(), inv.ID)
	switch {
	case errors.Is(err, store.ErrNotDraft):
		s.notDraft(w, r, inv.ID)
	case err != nil:
		s.serverError(w, r, err)
	default:
		http.Redirect(w, r, "/invoices?done=deleted", http.StatusSeeOther)
	}
}

// invoiceDuplicate copies an invoice into a new draft dated today (PRD I6).
// Currency, due date and PO # follow the client's (and project's) current
// settings; an archived project is dropped.
func (s *server) invoiceDuplicate(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadInvoice(w, r)
	if !ok {
		return
	}
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	c, err := s.Store.GetClient(r.Context(), inv.ClientID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	cur, terms := effective(c, st)
	today := s.today()
	d := store.Draft{ClientID: c.ID, Currency: cur.Code, IssueDate: today, DueDate: today.AddDays(terms),
		Discount: inv.Discount, Notes: inv.Notes, Terms: inv.Terms, Lines: inv.Lines, PONumber: c.DefaultPO}
	if inv.ProjectID != 0 {
		p, err := s.Store.GetProject(r.Context(), inv.ProjectID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if !p.Archived() {
			d.ProjectID, d.PONumber = p.ID, store.DefaultPO(c, &p)
		}
	}
	if d.Discount.Kind == invoice.FixedDiscount && cur.Code != inv.Currency {
		d.Discount = invoice.Discount{Kind: invoice.NoDiscount} // an amount in another currency makes no sense
	}
	id, err := s.Store.CreateDraft(r.Context(), d, s.Now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/invoices/%d/edit?done=duplicated", id), http.StatusSeeOther)
}

// ---------- list ----------

type invoiceListData struct {
	Rows     []store.InvoiceRow
	Clients  []store.Client
	Projects []projectChoice
	Filter   map[string]string
	Sorts    []struct{ Key, Label, SQL string }
	Statuses [][2]string
	Filtered bool
	Errors   map[string]string
}

// projectChoice is one entry of the list's project filter.
type projectChoice struct {
	ID       int64
	Label    string // "Client — Project"
	Archived bool
}

var statusFilters = [][2]string{
	{"", "All"}, {store.FilterUnpaid, "Unpaid"}, {store.FilterOverdue, "Overdue"},
	{"draft", "Draft"}, {"finalized", "Finalized (not sent)"}, {"sent", "Sent"},
	{"partially_paid", "Partially paid"}, {"paid", "Paid"}, {"void", "Void"},
}

// invoiceFilterFrom reads list filters from the query string, so the URL
// keeps the filter state.
func invoiceFilterFrom(q url.Values) (store.InvoiceFilter, map[string]string, map[string]string) {
	f := store.InvoiceFilter{Q: strings.TrimSpace(q.Get("q")), Sort: q.Get("sort")}
	f.PO = strings.TrimSpace(q.Get("po"))
	vals := map[string]string{"q": f.Q, "sort": f.Sort, "status": "", "client": "", "project": "", "po": f.PO, "from": "", "to": ""}
	errs := map[string]string{}
	for _, sf := range statusFilters {
		if sf[0] == q.Get("status") {
			f.Status, vals["status"] = sf[0], sf[0]
		}
	}
	if id, err := strconv.ParseInt(q.Get("client"), 10, 64); err == nil && id > 0 {
		f.ClientID, vals["client"] = id, q.Get("client")
	}
	if id, err := strconv.ParseInt(q.Get("project"), 10, 64); err == nil && id > 0 {
		f.ProjectID, vals["project"] = id, q.Get("project")
	}
	for _, p := range []struct {
		key string
		dst *date.Date
	}{{"from", &f.From}, {"to", &f.To}} {
		v := strings.TrimSpace(q.Get(p.key))
		if v == "" {
			continue
		}
		vals[p.key] = v
		d, err := date.Parse(v)
		if err != nil {
			errs[p.key] = "Use YYYY-MM-DD."
			continue
		}
		*p.dst = d
	}
	return f, vals, errs
}

func (s *server) invoicesList(w http.ResponseWriter, r *http.Request) {
	f, vals, errs := invoiceFilterFrom(r.URL.Query())
	rows, err := s.Store.ListInvoices(r.Context(), f, s.today())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	clients, err := s.Store.ListClients(r.Context(), store.ClientFilter{IncludeArchived: true})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	projects, err := s.Store.ListProjects(r.Context(), 0, true)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	names := map[int64]string{}
	for _, c := range clients {
		names[c.ID] = c.Name
	}
	var choices []projectChoice
	for _, p := range projects {
		choices = append(choices, projectChoice{ID: p.ID, Label: names[p.ClientID] + " — " + p.Name, Archived: p.Archived()})
	}
	sort.SliceStable(choices, func(i, j int) bool { return strings.ToLower(choices[i].Label) < strings.ToLower(choices[j].Label) })
	filtered := f.Status != "" || f.ClientID != 0 || f.ProjectID != 0 || f.PO != "" ||
		!f.From.IsZero() || !f.To.IsZero() || f.Q != "" || len(errs) > 0
	s.render(w, r, http.StatusOK, "invoices", view{Nav: "invoices", Flash: flash(r), Data: invoiceListData{
		Rows: rows, Clients: clients, Projects: choices, Filter: vals, Sorts: store.InvoiceSorts, Statuses: statusFilters,
		Filtered: filtered, Errors: errs,
	}})
}
