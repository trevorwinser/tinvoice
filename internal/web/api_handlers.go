package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/trevorwinser/tinvoice/internal/api"
	"github.com/trevorwinser/tinvoice/internal/auth"
	"github.com/trevorwinser/tinvoice/internal/date"
	"github.com/trevorwinser/tinvoice/internal/export"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

// The API (issue #22) lives under /api/v1 on the app's own port.
// It takes only `Authorization: Bearer <token>`: the session cookie is
// never looked at, so the browser's sign-in can't be used against it, and
// no CSRF check is needed.

const keyAPIToken ctxKey = 100

// touchEvery is how stale a token's "last used" may get before a request
// updates it, so reads don't each cost a database write.
const touchEvery = time.Minute

func (s *server) apiRoutes() http.Handler {
	mux := http.NewServeMux()
	v := api.Version
	mux.HandleFunc("GET "+v+"/token", s.apiToken)
	mux.HandleFunc("GET "+v+"/clients", s.apiClients)
	mux.HandleFunc("GET "+v+"/clients/{id}", s.apiClient)
	mux.HandleFunc("GET "+v+"/projects", s.apiProjects)
	mux.HandleFunc("GET "+v+"/projects/{id}", s.apiProject)
	mux.HandleFunc("GET "+v+"/invoices", s.apiInvoices)
	mux.HandleFunc("GET "+v+"/invoices/{id}", s.apiInvoice)
	mux.HandleFunc("GET "+v+"/invoices/by-number", s.apiInvoiceByNumber)
	mux.HandleFunc("GET "+v+"/invoices/{id}/pdf", s.apiInvoicePDF)
	mux.HandleFunc("GET "+v+"/invoices/{id}/payments", s.apiInvoicePayments)
	mux.HandleFunc("GET "+v+"/payments", s.apiPayments)
	mux.HandleFunc("GET "+v+"/export/{file}", s.apiExport)
	s.apiWriteRoutes(mux)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			apiError(w, http.StatusMethodNotAllowed, api.CodeMethodNotAllowed,
				r.Method+" isn't accepted here. Help → API lists what each endpoint takes.")
			return
		}
		apiError(w, http.StatusNotFound, api.CodeNotFound, "No such API endpoint.")
	})
	return s.apiRecover(s.apiAuth(mux))
}

// ---------- plumbing ----------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false) // JSON, never embedded in HTML; keeps "<token>" readable
	enc.Encode(v)
}

func apiError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, api.Error{Error: api.ErrorBody{Code: code, Message: message}})
}

func (s *server) apiServerError(w http.ResponseWriter, r *http.Request, err error) {
	s.Logger.Error("API request failed", "method", r.Method, "path", r.URL.Path, "err", err, "request_id", requestID(r))
	apiError(w, http.StatusInternalServerError, api.CodeInternal,
		"tinvoice hit an unexpected error. Details are in the app's logs (request "+requestID(r)+").")
}

func (s *server) apiRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Logger.Error("panic", "err", fmt.Sprint(v), "path", r.URL.Path,
					"request_id", requestID(r), "stack", string(debug.Stack()))
				apiError(w, http.StatusInternalServerError, api.CodeInternal, "tinvoice hit an unexpected error.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// apiAuth admits requests with a valid bearer token.
func (s *server) apiAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		token = strings.TrimSpace(token)
		if !strings.EqualFold(scheme, "Bearer") || token == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tinvoice"`)
			apiError(w, http.StatusUnauthorized, api.CodeUnauthorized,
				"Send an API token as `Authorization: Bearer <token>`. Create one in Settings → API tokens.")
			return
		}
		now := s.Now()
		t, err := s.Store.APITokenByHash(r.Context(), auth.HashToken(token), now)
		if errors.Is(err, store.ErrNotFound) {
			s.Logger.Warn("API request with an unknown, expired or revoked token", "path", r.URL.Path, "remote", r.RemoteAddr)
			w.Header().Set("WWW-Authenticate", `Bearer realm="tinvoice", error="invalid_token"`)
			apiError(w, http.StatusUnauthorized, api.CodeUnauthorized,
				"This API token isn't valid: it's wrong, expired or revoked.")
			return
		}
		if err != nil {
			s.apiServerError(w, r, err)
			return
		}
		if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) >= touchEvery {
			if err := s.Store.TouchAPIToken(r.Context(), t.ID, now); err != nil {
				s.Logger.Warn("record API token use", "err", err)
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyAPIToken, t)))
	})
}

func apiTokenFrom(r *http.Request) store.APIToken {
	t, _ := r.Context().Value(keyAPIToken).(store.APIToken)
	return t
}

// pathID reads a positive integer path value, answering 404 otherwise.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		apiError(w, http.StatusNotFound, api.CodeNotFound, "Not found.")
		return 0, false
	}
	return id, true
}

// badRequest is an error the caller can fix; its text is shown as is.
type badRequest string

func (e badRequest) Error() string { return string(e) }

// apiFail answers err: a badRequest as 400, ErrNotFound as 404, else 500.
func (s *server) apiFail(w http.ResponseWriter, r *http.Request, err error, what string) {
	var br badRequest
	switch {
	case errors.As(err, &br):
		apiError(w, http.StatusBadRequest, api.CodeBadRequest, br.Error())
	case errors.Is(err, store.ErrNotFound):
		apiError(w, http.StatusNotFound, api.CodeNotFound, "No such "+what+".")
	default:
		s.apiServerError(w, r, err)
	}
}

func boolParam(r *http.Request, name string) (bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, badRequest(fmt.Sprintf("%s must be true or false", name))
	}
	return b, nil
}

func dateParam(r *http.Request, name string) (date.Date, error) {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return date.Date{}, nil
	}
	d, err := date.Parse(v)
	if err != nil {
		return date.Date{}, badRequest(fmt.Sprintf("%s must be a date like 2026-01-31", name))
	}
	return d, nil
}

// resolveClient finds a client by id, code or name (case-insensitive).
func (s *server) resolveClient(ctx context.Context, ref string) (store.Client, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		c, err := s.Store.GetClient(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return c, badRequest(fmt.Sprintf("no client has id %d", id))
		}
		return c, err
	}
	all, err := s.Store.ListClients(ctx, store.ClientFilter{IncludeArchived: true})
	if err != nil {
		return store.Client{}, err
	}
	for _, c := range all {
		if strings.EqualFold(c.Code, ref) || strings.EqualFold(c.Name, ref) {
			return c, nil
		}
	}
	return store.Client{}, badRequest(fmt.Sprintf("no client has the code or name %q", ref))
}

// resolveProject finds a project by id, or by code or name within clientID
// (0 = any client, if only one project matches).
func (s *server) resolveProject(ctx context.Context, ref string, clientID int64) (store.Project, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		p, err := s.Store.GetProject(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return p, badRequest(fmt.Sprintf("no project has id %d", id))
		}
		return p, err
	}
	all, err := s.Store.ListProjects(ctx, clientID, true)
	if err != nil {
		return store.Project{}, err
	}
	var found []store.Project
	for _, p := range all {
		if strings.EqualFold(p.Code, ref) || strings.EqualFold(p.Name, ref) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return store.Project{}, badRequest(fmt.Sprintf("no project has the code or name %q", ref))
	case 1:
		return found[0], nil
	default:
		return store.Project{}, badRequest(fmt.Sprintf("more than one client has a project %q; give the client too", ref))
	}
}

// ---------- conversions ----------

func currencyOf(code string) money.Currency {
	if c, ok := money.Lookup(code); ok {
		return c
	}
	return money.Currency{Code: code, Exponent: 2}
}

func optID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func toAPIClient(c store.Client) api.Client {
	emails := c.Emails
	if emails == nil {
		emails = []string{}
	}
	return api.Client{
		ID: c.ID, Name: c.Name, Code: c.Code, DefaultPO: c.DefaultPO, ContactName: c.ContactName,
		Emails: emails, BillingAddress: c.BillingAddress, TaxID: c.TaxID, Notes: c.Notes,
		Currency: c.Currency, TermsDays: c.TermsDays, Archived: c.Archived(),
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func toAPIProject(p store.Project, clientName string) api.Project {
	return api.Project{
		ID: p.ID, ClientID: p.ClientID, ClientName: clientName, Name: p.Name, Code: p.Code,
		DefaultPO: p.DefaultPO, Archived: p.Archived(), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

func toAPISummary(inv store.Invoice, status invoice.Status, total money.Minor, overdue bool) api.InvoiceSummary {
	cur := currencyOf(inv.Currency)
	return api.InvoiceSummary{
		ID: inv.ID, Number: inv.Number, Status: string(status), Overdue: overdue,
		ClientID: inv.ClientID, ClientName: inv.ClientName,
		ProjectID: optID(inv.ProjectID), ProjectName: inv.ProjectName, PONumber: inv.PONumber,
		Currency: inv.Currency, IssueDate: inv.IssueDate.String(), DueDate: inv.DueDate.String(),
		Total: money.Plain(total, cur), Paid: money.Plain(inv.Paid, cur), Balance: money.Plain(total-inv.Paid, cur),
		FinalizedAt: inv.FinalizedAt, SentAt: inv.SentAt, VoidedAt: inv.VoidedAt, VoidReason: inv.VoidReason,
		Imported: inv.ImportedFrom,
	}
}

func toAPIPayment(p store.Payment, number, client, currency string) api.Payment {
	return api.Payment{
		ID: p.ID, InvoiceID: p.InvoiceID, InvoiceNumber: number, ClientName: client,
		PaidOn: p.PaidOn.String(), Amount: money.Plain(p.Amount, currencyOf(currency)), Currency: currency,
		Method: p.Method, Note: p.Note, CreatedAt: p.CreatedAt,
	}
}

// ---------- handlers ----------

func (s *server) apiToken(w http.ResponseWriter, r *http.Request) {
	t := apiTokenFrom(r)
	writeJSON(w, http.StatusOK, api.Token{
		Name: t.Name, Prefix: t.Prefix, Scope: t.Scope, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt,
		ServerVersion: s.Version,
	})
}

func (s *server) apiClients(w http.ResponseWriter, r *http.Request) {
	archived, err := boolParam(r, "archived")
	if err != nil {
		s.apiFail(w, r, err, "")
		return
	}
	cs, err := s.Store.ListClients(r.Context(), store.ClientFilter{Q: r.URL.Query().Get("q"), IncludeArchived: archived})
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := api.List[api.Client]{Data: make([]api.Client, 0, len(cs))}
	for _, c := range cs {
		out.Data = append(out.Data, toAPIClient(c))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) apiClient(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	c, err := s.Store.GetClient(r.Context(), id)
	if err != nil {
		s.apiFail(w, r, err, "client")
		return
	}
	ps, err := s.Store.ListProjects(r.Context(), c.ID, true)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := toAPIClient(c)
	out.Projects = make([]api.Project, 0, len(ps))
	for _, p := range ps {
		out.Projects = append(out.Projects, toAPIProject(p, c.Name))
	}
	writeJSON(w, http.StatusOK, out)
}

// clientNames maps every client's id to its name.
func (s *server) clientNames(ctx context.Context) (map[int64]string, error) {
	cs, err := s.Store.ListClients(ctx, store.ClientFilter{IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(cs))
	for _, c := range cs {
		names[c.ID] = c.Name
	}
	return names, nil
}

func (s *server) apiProjects(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	archived, err := boolParam(r, "archived")
	if err != nil {
		s.apiFail(w, r, err, "")
		return
	}
	var clientID int64
	if ref := r.URL.Query().Get("client"); ref != "" {
		c, err := s.resolveClient(ctx, ref)
		if err != nil {
			s.apiFail(w, r, err, "client")
			return
		}
		clientID = c.ID
	}
	ps, err := s.Store.ListProjects(ctx, clientID, archived)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	names, err := s.clientNames(ctx)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := api.List[api.Project]{Data: make([]api.Project, 0, len(ps))}
	for _, p := range ps {
		out.Data = append(out.Data, toAPIProject(p, names[p.ClientID]))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) apiProject(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		s.apiFail(w, r, err, "project")
		return
	}
	c, err := s.Store.GetClient(r.Context(), p.ClientID)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toAPIProject(p, c.Name))
}

// invoiceFilter reads the list filters: status, client and project (id,
// code or name), po, from, to, q and sort.
func (s *server) invoiceFilter(r *http.Request) (store.InvoiceFilter, error) {
	ctx := r.Context()
	q := r.URL.Query()
	f := store.InvoiceFilter{PO: q.Get("po"), Q: q.Get("q"), Sort: q.Get("sort")}
	if st := q.Get("status"); st != "" {
		switch invoice.Status(st) {
		case invoice.StatusDraft, invoice.StatusFinalized, invoice.StatusSent,
			invoice.StatusPartiallyPaid, invoice.StatusPaid, invoice.StatusVoid:
		default:
			if st != store.FilterUnpaid && st != store.FilterOverdue {
				return f, badRequest("status must be one of draft, finalized, sent, partially_paid, paid, void, unpaid, overdue")
			}
		}
		f.Status = st
	}
	if f.Sort != "" {
		known := false
		var keys []string
		for _, so := range store.InvoiceSorts {
			known = known || so.Key == f.Sort
			keys = append(keys, so.Key)
		}
		if !known {
			return f, badRequest("sort must be one of " + strings.Join(keys, ", "))
		}
	}
	if ref := q.Get("client"); ref != "" {
		c, err := s.resolveClient(ctx, ref)
		if err != nil {
			return f, err
		}
		f.ClientID = c.ID
	}
	if ref := q.Get("project"); ref != "" {
		p, err := s.resolveProject(ctx, ref, f.ClientID)
		if err != nil {
			return f, err
		}
		f.ProjectID = p.ID
	}
	var err error
	if f.From, err = dateParam(r, "from"); err != nil {
		return f, err
	}
	if f.To, err = dateParam(r, "to"); err != nil {
		return f, err
	}
	return f, nil
}

func (s *server) apiInvoices(w http.ResponseWriter, r *http.Request) {
	f, err := s.invoiceFilter(r)
	if err != nil {
		s.apiFail(w, r, err, "")
		return
	}
	rows, err := s.Store.ListInvoices(r.Context(), f, s.today())
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := api.List[api.InvoiceSummary]{Data: make([]api.InvoiceSummary, 0, len(rows))}
	for _, row := range rows {
		out.Data = append(out.Data, toAPISummary(row.Invoice, row.Status, row.Total, row.Overdue))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) apiInvoice(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s.writeAPIInvoice(w, r, id)
}

// apiInvoiceByNumber looks an invoice up by its number, given as the query
// parameter number (numbers can hold characters that don't fit in a path).
func (s *server) apiInvoiceByNumber(w http.ResponseWriter, r *http.Request) {
	number := strings.TrimSpace(r.URL.Query().Get("number"))
	if number == "" {
		apiError(w, http.StatusBadRequest, api.CodeBadRequest, "give the invoice number as ?number=")
		return
	}
	id, err := s.Store.InvoiceIDByNumber(r.Context(), number)
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	s.writeAPIInvoice(w, r, id)
}

func (s *server) writeAPIInvoice(w http.ResponseWriter, r *http.Request, id int64) {
	s.writeAPIInvoiceStatus(w, r, id, http.StatusOK)
}

func (s *server) writeAPIInvoiceStatus(w http.ResponseWriter, r *http.Request, id int64, status int) {
	ctx := r.Context()
	inv, err := s.Store.GetInvoice(ctx, id)
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	var t invoice.Totals
	if inv.Frozen != nil {
		t = *inv.Frozen
	} else if t, err = inv.Totals(); err != nil {
		s.apiServerError(w, r, fmt.Errorf("invoice %d: %w", inv.ID, err))
		return
	}
	pays, err := s.Store.ListPayments(ctx, inv.ID)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	facts := inv.Facts(t.Total)
	cur := currencyOf(inv.Currency)
	out := api.Invoice{
		InvoiceSummary: toAPISummary(inv, facts.Status(), t.Total, facts.Overdue(s.today())),
		Subtotal:       money.Plain(t.Subtotal, cur),
		Discount:       money.Plain(t.Discount, cur),
		Tax:            money.Plain(t.Tax, cur),
		Notes:          inv.Notes,
		Terms:          inv.Terms,
		Lines:          make([]api.Line, 0, len(inv.Lines)),
		Payments:       make([]api.Payment, 0, len(pays)),
	}
	for _, l := range inv.Lines {
		out.Lines = append(out.Lines, api.Line{
			Description: l.Description, Kind: string(l.Kind), Quantity: money.FormatQuantity(l.QuantityMilli),
			Unit: l.Unit, UnitPrice: money.Plain(l.UnitPrice, cur), TaxRate: money.PercentInput(l.TaxBP),
			Amount: money.Plain(l.Amount, cur),
		})
	}
	for _, p := range pays {
		out.Payments = append(out.Payments, toAPIPayment(p, inv.Number, inv.ClientName, inv.Currency))
	}
	writeJSON(w, status, out)
}

func (s *server) apiInvoicePDF(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inv, err := s.Store.GetInvoice(r.Context(), id)
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	switch err := s.writePDF(w, r, inv, "attachment"); {
	case errors.Is(err, errPDFMissing):
		apiError(w, http.StatusInternalServerError, api.CodePDFMissing,
			"The PDF for "+inv.Number+" isn't in the data folder's pdfs directory. Restore it from a backup.")
	case err != nil:
		s.apiServerError(w, r, err)
	}
}

func (s *server) apiInvoicePayments(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	inv, err := s.Store.GetInvoice(r.Context(), id)
	if err != nil {
		s.apiFail(w, r, err, "invoice")
		return
	}
	pays, err := s.Store.ListPayments(r.Context(), inv.ID)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := api.List[api.Payment]{Data: make([]api.Payment, 0, len(pays))}
	for _, p := range pays {
		out.Data = append(out.Data, toAPIPayment(p, inv.Number, inv.ClientName, inv.Currency))
	}
	writeJSON(w, http.StatusOK, out)
}

// apiPayments lists payments, oldest first: from and to bound the payment
// date; client (id, code or name) narrows to one client.
func (s *server) apiPayments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	from, err := dateParam(r, "from")
	if err != nil {
		s.apiFail(w, r, err, "")
		return
	}
	to, err := dateParam(r, "to")
	if err != nil {
		s.apiFail(w, r, err, "")
		return
	}
	var clientID int64
	if ref := r.URL.Query().Get("client"); ref != "" {
		c, err := s.resolveClient(ctx, ref)
		if err != nil {
			s.apiFail(w, r, err, "client")
			return
		}
		clientID = c.ID
	}
	recs, err := s.Store.ListPaymentRecords(ctx, from, to)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	out := api.List[api.Payment]{Data: make([]api.Payment, 0, len(recs))}
	for _, p := range recs {
		if clientID != 0 && p.ClientID != clientID {
			continue
		}
		out.Data = append(out.Data, toAPIPayment(p.Payment, p.Number, p.Client, p.Currency))
	}
	writeJSON(w, http.StatusOK, out)
}

// apiExport serves the CSV exports, as Settings → Export & backup does:
// /api/v1/export/{table}.csv or /api/v1/export/all.zip, with ?from=&to=.
func (s *server) apiExport(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if !exportable(file) {
		names := make([]string, 0, len(export.Tables)+1)
		for _, t := range export.Tables {
			names = append(names, t.Name+".csv")
		}
		apiError(w, http.StatusNotFound, api.CodeNotFound, "No such export. There are "+strings.Join(append(names, "all.zip"), ", ")+".")
		return
	}
	from, to, errs := parseRange(strings.TrimSpace(r.URL.Query().Get("from")), strings.TrimSpace(r.URL.Query().Get("to")))
	if len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, api.Error{Error: api.ErrorBody{Code: api.CodeBadRequest,
			Message: "from and to must be dates like 2026-01-31, with to on or after from.", Fields: errs}})
		return
	}
	var b bytes.Buffer
	ctype, name, err := s.exportFile(r.Context(), &b, file, from, to)
	if err != nil {
		s.apiServerError(w, r, err)
		return
	}
	sendFile(w, ctype, name, b.Bytes())
}
