package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
	iv "github.com/trevorwinser/tinvoice/internal/view"
)

// Writes through the API (M14, issue #22): create clients, projects,
// drafts and payments, and import issued invoices (#21). They need a token
// with scope "write", and check their input with the same rules as the
// web forms, which they reuse by handing them the JSON as form values.

// maxJSONBody bounds a write request's body.
const maxJSONBody = 2 << 20

const maxImportSource = 50

func (s *server) apiWriteRoutes(mux *http.ServeMux) {
	v := api.Version
	mux.HandleFunc("POST "+v+"/clients", s.apiWrite(s.apiClientCreate))
	mux.HandleFunc("POST "+v+"/projects", s.apiWrite(s.apiProjectCreate))
	mux.HandleFunc("POST "+v+"/invoices", s.apiWrite(s.apiDraftCreate))
	mux.HandleFunc("POST "+v+"/invoices/import", s.apiWrite(s.apiInvoiceImport))
	mux.HandleFunc("POST "+v+"/invoices/{id}/payments", s.apiWrite(s.apiPaymentCreate))
}

// apiWrite admits tokens with scope "write".
func (s *server) apiWrite(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if apiTokenFrom(r).Scope != store.ScopeWrite {
			apiError(w, http.StatusForbidden, api.CodeForbidden,
				"This token can only read. Create a read-and-write token in Settings → API tokens.")
			return
		}
		h(w, r)
	}
}

// decodeJSON reads the body into v, refusing unknown fields so a typo
// isn't silently ignored. It answers 400 and returns false on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("there's more after the JSON object")
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		msg := "The body must be one JSON object: " + err.Error()
		if errors.As(err, &tooBig) {
			msg = "The request body is too large."
		}
		apiError(w, http.StatusBadRequest, api.CodeBadRequest, msg)
		return false
	}
	return true
}

// formRequest is r carrying vals as its form, for the web forms' parsers.
func formRequest(r *http.Request, vals url.Values) *http.Request {
	fr := r.Clone(r.Context())
	fr.Form, fr.PostForm = vals, vals
	return fr
}

// fieldNames maps the web forms' field names to the API's.
var fieldNames = map[string]string{
	"client_id": "client", "project_id": "project", "po": "po_number",
	"desc": "description", "qty": "quantity", "price": "unit_price", "tax": "tax_rate",
}

func apiField(f string) string {
	if n, ok := fieldNames[f]; ok {
		return n
	}
	return f
}

// apiInvalid answers 422 with each field's problem.
func apiInvalid(w http.ResponseWriter, status int, code string, e formErrors) {
	fields := map[string]string{}
	keys := make([]string, 0, len(e))
	for k, v := range e {
		fields[apiField(k)] = v
		keys = append(keys, apiField(k))
	}
	sort.Strings(keys)
	msg := "Some fields need fixing: " + strings.Join(keys, ", ") + "."
	if len(keys) == 1 {
		msg = keys[0] + ": " + fields[keys[0]]
	}
	writeJSON(w, status, api.Error{Error: api.ErrorBody{Code: code, Message: msg, Fields: fields}})
}

// ---------- clients and projects ----------

func (s *server) apiClientCreate(w http.ResponseWriter, r *http.Request) {
	var in api.ClientInput
	if !decodeJSON(w, r, &in) {
		return
	}
	perClient, err := s.perClientNumbers(r.Context())
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	vals := url.Values{
		"name": {in.Name}, "code": {in.Code}, "default_po": {in.DefaultPO}, "contact_name": {in.ContactName},
		"emails": {strings.Join(in.Emails, "\n")}, "billing_address": {in.BillingAddress}, "tax_id": {in.TaxID},
		"notes": {in.Notes}, "currency": {in.Currency},
	}
	if in.TermsDays != nil {
		vals.Set("terms_days", strconv.Itoa(*in.TermsDays))
	}
	c, _, e := parseClient(formRequest(r, vals), perClient)
	if len(e) > 0 {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, e)
		return
	}
	c, err = s.Store.CreateClient(r.Context(), c, s.Now())
	if errors.Is(err, store.ErrCodeTaken) {
		apiInvalid(w, http.StatusConflict, api.CodeConflict, formErrors{"code": "Another client already uses this code."})
		return
	}
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPIClient(c))
}

func (s *server) apiProjectCreate(w http.ResponseWriter, r *http.Request) {
	var in api.ProjectInput
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	if strings.TrimSpace(in.Client) == "" {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, formErrors{"client": "Give the client's id, code or name."})
		return
	}
	c, err := s.resolveClient(ctx, in.Client)
	var br badRequest
	if errors.As(err, &br) {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, formErrors{"client": capitalize(br.Error()) + "."})
		return
	}
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	f, err := s.numberFormat(ctx)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	vals := url.Values{"name": {in.Name}, "code": {in.Code}, "default_po": {in.DefaultPO}}
	p, _, e := parseProject(formRequest(r, vals), f.PerProject())
	if len(e) > 0 {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, e)
		return
	}
	p.ClientID = c.ID
	p, err = s.Store.CreateProject(ctx, p, s.Now())
	if err != nil {
		if projectErrors(err, e) {
			apiInvalid(w, http.StatusConflict, api.CodeConflict, e)
			return
		}
		s.apiServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toAPIProject(p, c.Name))
}

// ---------- drafts and imports ----------

// draftValues turns a DraftInput into the invoice form's values, filling
// in the defaults the new-invoice page would. It reports problems with the
// client and project references in e.
func (s *server) draftValues(r *http.Request, in api.DraftInput, st store.Settings, defaultTax string, e formErrors) (url.Values, store.Client, store.Project, error) {
	ctx := r.Context()
	vals := url.Values{}
	var c store.Client
	var p store.Project
	var br badRequest
	if strings.TrimSpace(in.Client) == "" {
		e["client_id"] = "Give the client's id, code or name."
	} else if cl, err := s.resolveClient(ctx, in.Client); errors.As(err, &br) {
		e["client_id"] = capitalize(br.Error()) + "."
	} else if err != nil {
		return nil, c, p, err
	} else {
		c = cl
		vals.Set("client_id", strconv.FormatInt(c.ID, 10))
	}
	if strings.TrimSpace(in.Project) != "" && c.ID != 0 {
		pr, err := s.resolveProject(ctx, in.Project, c.ID)
		switch {
		case errors.As(err, &br):
			e["project_id"] = capitalize(br.Error()) + " for this client."
		case err != nil:
			return nil, c, p, err
		default:
			p = pr
			vals.Set("project_id", strconv.FormatInt(p.ID, 10))
		}
	}

	issue := strings.TrimSpace(in.IssueDate)
	if issue == "" {
		issue = s.today().String()
	}
	vals.Set("issue_date", issue)
	vals.Set("due_date", in.DueDate) // empty follows the client's terms
	switch {
	case in.PONumber != nil:
		vals.Set("po", *in.PONumber)
	case p.ID != 0:
		vals.Set("po", store.DefaultPO(c, &p))
	default:
		vals.Set("po", c.DefaultPO)
	}
	if in.Notes != nil {
		vals.Set("notes", *in.Notes)
	} else {
		vals.Set("notes", st.DefaultNotes)
	}
	if in.Terms != nil {
		vals.Set("terms", *in.Terms)
	}
	if in.Discount != nil {
		vals.Set("discount_kind", in.Discount.Kind)
		vals.Set("discount_value", in.Discount.Value)
	}
	if len(in.Lines) == 0 {
		e["lines"] = "Add at least one line."
	}
	for _, l := range in.Lines {
		kind, qty, tax := l.Kind, l.Quantity, l.TaxRate
		if kind == "" {
			kind = "rate"
		}
		if strings.TrimSpace(qty) == "" {
			qty = "1"
		}
		if strings.TrimSpace(tax) == "" {
			tax = defaultTax
		}
		vals.Add("line_kind", kind)
		vals.Add("line_desc", l.Description)
		vals.Add("line_qty", qty)
		vals.Add("line_unit", l.Unit)
		vals.Add("line_price", l.UnitPrice)
		vals.Add("line_tax", tax)
	}
	return vals, c, p, nil
}

// lineErrors adds each line row's problems to e as "lines[i].field".
func lineErrors(rows []lineRow, e formErrors) {
	for i, row := range rows {
		for f, msg := range row.Errors {
			e[fmt.Sprintf("lines[%d].%s", i, apiField(f))] = msg
		}
	}
	if len(rows) > 0 && e["lines"] == "Some lines need fixing." {
		delete(e, "lines")
	}
}

func (s *server) apiDraftCreate(w http.ResponseWriter, r *http.Request) {
	var in api.DraftInput
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	e := formErrors{}
	vals, _, _, err := s.draftValues(r, in, st, money.PercentInput(st.DefaultTaxBP), e)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	d, _, rows, fe, err := s.parseInvoiceForm(formRequest(r, vals), st, 0, 0, "")
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	mergeErrors(e, fe)
	lineErrors(rows, e)
	if len(e) > 0 {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, e)
		return
	}
	id, err := s.Store.CreateDraft(ctx, d, s.Now())
	if errors.Is(err, store.ErrProjectMismatch) {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, formErrors{"project": "That project belongs to another client."})
		return
	}
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	var units []string
	for _, l := range d.Lines {
		units = append(units, l.Unit)
	}
	if err := s.Store.AddUnits(ctx, units); err != nil {
		s.Logger.Warn("saving units list", "err", err)
	}
	s.writeAPIInvoiceStatus(w, r, id, http.StatusCreated)
}

// mergeErrors adds the form's errors to e, keeping e's own when both
// have one for a field (e's are about the references, which come first).
func mergeErrors(e, more formErrors) {
	for k, v := range more {
		if _, ok := e[k]; !ok {
			e[k] = v
		}
	}
}

func (s *server) apiInvoiceImport(w http.ResponseWriter, r *http.Request) {
	var in api.InvoiceImport
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	e := formErrors{}
	in.Number = strings.TrimSpace(in.Number)
	switch {
	case in.Number == "":
		e["number"] = "Give the invoice's number."
	case utf8.RuneCountInString(in.Number) > store.MaxNumberLen:
		e["number"] = fmt.Sprintf("Keep it to %d characters.", store.MaxNumberLen)
	case strings.ContainsAny(in.Number, "\r\n\t"):
		e["number"] = "A number can't contain line breaks or tabs."
	}
	if in.IssueDate == "" {
		e["issue_date"] = "Give the date it was issued, as YYYY-MM-DD."
	}
	in.VoidReason = strings.TrimSpace(in.VoidReason)
	if utf8.RuneCountInString(in.VoidReason) > maxVoidReason {
		e["void_reason"] = fmt.Sprintf("Keep it to %d characters.", maxVoidReason)
	}
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = "api"
	}
	if utf8.RuneCountInString(source) > maxImportSource {
		e["source"] = fmt.Sprintf("Keep it to %d characters.", maxImportSource)
	}

	vals, c, p, err := s.draftValues(r, in.DraftInput, st, "0", e)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	currency := strings.ToUpper(strings.TrimSpace(in.Currency))
	// Archived clients and projects are fine: old invoices are often theirs.
	d, _, rows, fe, err := s.parseInvoiceForm(formRequest(r, vals), st, c.ID, p.ID, currency)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	mergeErrors(e, fe)
	lineErrors(rows, e)

	im := store.Import{Draft: d, Number: in.Number, Sent: in.Sent == nil || *in.Sent,
		VoidReason: in.VoidReason, Source: source}
	cur, _ := money.Lookup(d.Currency)
	for i, pin := range in.Payments {
		pay, pe := parsePayment(map[string]string{
			"paid_on": strings.TrimSpace(pin.PaidOn), "amount": strings.TrimSpace(pin.Amount),
			"method": strings.TrimSpace(pin.Method), "note": strings.TrimSpace(pin.Note),
		}, cur, s.today())
		for f, msg := range pe {
			e[fmt.Sprintf("payments[%d].%s", i, f)] = msg
		}
		im.Payments = append(im.Payments, pay)
	}
	if im.VoidReason != "" && len(im.Payments) > 0 {
		e["void_reason"] = "A void invoice can't have payments."
	}
	if len(e) == 0 && strings.TrimSpace(in.ExpectedTotal) != "" {
		want, err := money.ParseAmount(in.ExpectedTotal, cur)
		total, terr := (store.Invoice{Lines: d.Lines, Discount: d.Discount}).Totals()
		switch {
		case err != nil:
			e["expected_total"] = "Give the total as an amount, like 1234.50."
		case terr != nil:
			e["lines"] = capitalize(terr.Error()) + "."
		case total.Total != want:
			e["expected_total"] = fmt.Sprintf("The lines add up to %s, not %s. Nothing was imported.",
				money.Plain(total.Total, cur), money.Plain(want, cur))
		}
	}
	if len(e) > 0 {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, e)
		return
	}

	inv, err := s.Store.ImportInvoice(ctx, im, s.Now(), s.PDFsDir, func(fin store.Invoice) ([]byte, error) {
		v, err := iv.Build(fin, store.Snapshot{})
		if err != nil {
			return nil, err
		}
		return s.renderPDF(v)
	})
	switch {
	case errors.Is(err, store.ErrNumberExists):
		apiError(w, http.StatusConflict, api.CodeNumberExists, fmt.Sprintf("Invoice %s already exists; nothing was imported.", in.Number))
	case errors.Is(err, store.ErrNegativeTotal), errors.Is(err, store.ErrNoLines), errors.Is(err, store.ErrHasPayments):
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, formErrors{"lines": capitalize(err.Error()) + "."})
	case errors.Is(err, store.ErrProjectMismatch):
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, formErrors{"project": "That project belongs to another client."})
	case err != nil:
		s.apiServerError(w, r, err)
	default:
		s.Logger.Info("invoice imported", "number", inv.Number, "source", source)
		s.writeAPIInvoiceStatus(w, r, inv.ID, http.StatusCreated)
	}
}

// ---------- payments ----------

func (s *server) apiPaymentCreate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in api.PaymentInput
	if !decodeJSON(w, r, &in) {
		return
	}
	ctx := r.Context()
	inv, err := s.Store.GetInvoice(ctx, id)
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	cur := currencyOf(inv.Currency)
	p, e := parsePayment(map[string]string{
		"paid_on": strings.TrimSpace(in.PaidOn), "amount": strings.TrimSpace(in.Amount),
		"method": strings.TrimSpace(in.Method), "note": strings.TrimSpace(in.Note),
	}, cur, s.today())
	if len(e) > 0 {
		apiInvalid(w, http.StatusUnprocessableEntity, api.CodeInvalid, e)
		return
	}
	p.InvoiceID = inv.ID
	pid, err := s.Store.AddPayment(ctx, p, s.Now())
	switch {
	case errors.Is(err, store.ErrIsDraft), errors.Is(err, store.ErrVoided):
		apiError(w, http.StatusConflict, api.CodeConflict, capitalize(err.Error())+"; it can't take payments.")
		return
	case err != nil:
		s.apiFail(w, r, err, "invoice")
		return
	}
	p.ID, p.CreatedAt = pid, s.Now()
	writeJSON(w, http.StatusCreated, toAPIPayment(p, inv.Number, inv.ClientName, inv.Currency))
}
