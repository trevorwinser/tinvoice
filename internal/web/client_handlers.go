package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/gmail"
	"github.com/trevorwinser/tinvoice/internal/invoice"
	"github.com/trevorwinser/tinvoice/internal/money"
	"github.com/trevorwinser/tinvoice/internal/store"
)

const maxClientEmails = 20

type clientsData struct {
	Clients      []store.Client
	Q            string
	ShowArchived bool
	Total        int // clients in the list, before searching
}

func (s *server) clientsList(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	archived := r.URL.Query().Get("archived") == "1"
	list, err := s.Store.ListClients(r.Context(), store.ClientFilter{Q: q, IncludeArchived: archived})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	total := len(list)
	if q != "" {
		all, err := s.Store.ListClients(r.Context(), store.ClientFilter{IncludeArchived: archived})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		total = len(all)
	}
	s.render(w, r, http.StatusOK, "clients", view{Nav: "clients", Flash: flash(r),
		Data: clientsData{Clients: list, Q: q, ShowArchived: archived, Total: total}})
}

// clientFormData is what the new/edit form needs besides the values.
type clientFormData struct {
	ID              int64 // 0 for a new client
	DefaultCurrency string
	DefaultTerms    int
	PerClient       bool   // the number format has {CLIENT}: a code is required
	PerProject      bool   // the format has {PROJECT}: next numbers are per project, not per client
	CodeLocked      bool   // the code is in issued invoice numbers
	NextNumber      string // preview of the client's next invoice number (edit, per-client)
	ScopeLabel      string // " for 2026" or ""
	NeedConfirm     bool   // the next number was lowered
}

// clientCodeRe is a client code: 2–10 letters or digits (stored uppercase).
var clientCodeRe = regexp.MustCompile(`^[A-Z0-9]{2,10}$`)

func clientForm(c store.Client) map[string]string {
	f := map[string]string{
		"name":            c.Name,
		"contact_name":    c.ContactName,
		"emails":          strings.Join(c.Emails, "\n"),
		"billing_address": c.BillingAddress,
		"tax_id":          c.TaxID,
		"notes":           c.Notes,
		"currency":        c.Currency,
		"terms_days":      "",
		"code":            c.Code,
		"default_po":      c.DefaultPO,
	}
	if c.TermsDays != nil {
		f["terms_days"] = strconv.Itoa(*c.TermsDays)
	}
	return f
}

func (s *server) renderClientForm(w http.ResponseWriter, r *http.Request, status int, id int64, form map[string]string, errs formErrors) {
	d, err := s.clientFormData(r.Context(), id, form["code"], form["next_seq"])
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d.NeedConfirm = errs["next_seq"] != "" && strings.Contains(errs["next_seq"], "lower")
	if _, ok := form["next_seq"]; !ok && d.PerClient && !d.PerProject && id != 0 {
		next, err := s.Store.NextSeq(r.Context(), store.SeqKey{Client: id, Scope: s.numberScope(r.Context())})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		form["next_seq"] = strconv.FormatInt(next, 10)
		d.NextNumber = s.clientNumber(r.Context(), form["code"], next)
	}
	s.render(w, r, status, "client_form", view{Nav: "clients", Form: form, Errors: errs, Data: d})
}

// clientFormData works out the numbering parts of the client form.
func (s *server) clientFormData(ctx context.Context, id int64, code, next string) (clientFormData, error) {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return clientFormData{}, err
	}
	d := clientFormData{ID: id, DefaultCurrency: st.DefaultCurrency, DefaultTerms: st.DefaultTermsDays}
	f, err := invoice.ParseNumberFormat(st.NumberFormat)
	if err != nil {
		return d, err
	}
	d.PerClient, d.PerProject = f.PerClient(), f.PerProject()
	if f.Yearly() {
		d.ScopeLabel = fmt.Sprintf(" for %d", s.today().Year())
	}
	if id != 0 {
		if d.CodeLocked, err = s.Store.ClientHasIssued(ctx, id); err != nil {
			return d, err
		}
	}
	if n, err := strconv.ParseInt(next, 10, 64); err == nil && n > 0 {
		d.NextNumber = s.clientNumber(ctx, code, n)
	}
	return d, nil
}

// numberScope is today's numbering scope (the year, or 0) for the current format.
func (s *server) numberScope(ctx context.Context) int {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return 0
	}
	f, err := invoice.ParseNumberFormat(st.NumberFormat)
	if err != nil {
		return 0
	}
	return f.Scope(s.today())
}

// clientNumber previews number n for a client code, issued today.
func (s *server) clientNumber(ctx context.Context, code string, n int64) string {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return ""
	}
	f, err := invoice.ParseNumberFormat(st.NumberFormat)
	if err != nil || code == "" {
		return ""
	}
	return f.Format(n, s.today(), code, exampleProject)
}

// parseClient reads and checks the client form (PRD C1, C3).
func parseClient(r *http.Request, perClient bool) (store.Client, map[string]string, formErrors) {
	e := formErrors{}
	var c store.Client
	c.Name = e.text(r, "name", "Name", 200)
	if c.Name == "" && e["name"] == "" {
		e["name"] = "Enter the client's name."
	}
	c.Code = strings.ToUpper(strings.TrimSpace(r.PostFormValue("code")))
	switch {
	case c.Code == "" && perClient:
		e["code"] = "Give this client a code; your invoice numbers include it."
	case c.Code != "" && !clientCodeRe.MatchString(c.Code):
		e["code"] = "Use 2 to 10 letters or digits, like ACME or TIM."
	}
	c.ContactName = e.text(r, "contact_name", "Contact name", 200)
	emailsRaw := e.text(r, "emails", "Emails", 5000)
	if e["emails"] == "" {
		list, err := gmail.ParseRecipients(emailsRaw)
		switch {
		case err != nil:
			e["emails"] = capitalize(err.Error()) + ". Put one address on each line."
		case len(list) > maxClientEmails:
			e["emails"] = "Up to 20 addresses."
		default:
			c.Emails = list
		}
	}
	c.DefaultPO = e.text(r, "default_po", "Default PO #", maxPO)
	c.BillingAddress = e.text(r, "billing_address", "Billing address", 1000)
	c.TaxID = e.text(r, "tax_id", "Tax ID", 100)
	c.Notes = e.text(r, "notes", "Notes", 5000)

	currency := strings.TrimSpace(r.PostFormValue("currency"))
	if currency != "" {
		if cur, ok := money.Lookup(currency); ok {
			c.Currency = cur.Code
		} else {
			e["currency"] = "Choose a currency from the list."
		}
	}
	terms := strings.TrimSpace(r.PostFormValue("terms_days"))
	if terms != "" {
		n := e.termsDays("terms_days", terms)
		c.TermsDays = &n
	}

	form := clientForm(c)
	form["name"], form["emails"], form["currency"], form["terms_days"] = c.Name, emailsRaw, currency, terms
	if next, ok := r.PostForm["next_seq"]; ok {
		form["next_seq"] = strings.TrimSpace(next[0])
	}
	return c, form, e
}

func (s *server) clientNew(w http.ResponseWriter, r *http.Request) {
	s.renderClientForm(w, r, http.StatusOK, 0, clientForm(store.Client{}), nil)
}

// perClientNumbers reports whether the number format has {CLIENT}.
func (s *server) perClientNumbers(ctx context.Context) (bool, error) {
	f, err := s.numberFormat(ctx)
	return f.PerClient(), err
}

// numberFormat is the current invoice number format.
func (s *server) numberFormat(ctx context.Context) (invoice.NumberFormat, error) {
	st, err := s.Store.GetSettings(ctx)
	if err != nil {
		return invoice.NumberFormat{}, err
	}
	return invoice.ParseNumberFormat(st.NumberFormat)
}

func (s *server) clientCreate(w http.ResponseWriter, r *http.Request) {
	perClient, err := s.perClientNumbers(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	r.ParseForm()
	c, form, e := parseClient(r, perClient)
	if len(e) > 0 {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, 0, form, e)
		return
	}
	c, err = s.Store.CreateClient(r.Context(), c, s.Now())
	if errors.Is(err, store.ErrCodeTaken) {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, 0, form, formErrors{"code": "Another client already uses this code."})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, "/clients/"+strconv.FormatInt(c.ID, 10)+"?done=created", http.StatusSeeOther)
}

// loadClient reads the {id} path value; it writes a 404 and returns false
// when there's no such client.
func (s *server) loadClient(w http.ResponseWriter, r *http.Request) (store.Client, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.notFound(w, r)
		return store.Client{}, false
	}
	c, err := s.Store.GetClient(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return c, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return c, false
	}
	return c, true
}

type clientData struct {
	Client      store.Client
	Currency    string // effective, with "(default)" when not overridden
	Terms       string
	Invoices    []store.InvoiceRow
	Outstanding []string // balance owed, one entry per currency
	Projects    []store.Project
}

func (s *server) clientShow(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := clientData{Client: c, Currency: c.Currency, Terms: ""}
	if d.Currency == "" {
		d.Currency = st.DefaultCurrency + " (default)"
	}
	if c.TermsDays != nil {
		d.Terms = netTerms(*c.TermsDays)
	} else {
		d.Terms = netTerms(st.DefaultTermsDays) + " (default)"
	}
	if d.Projects, err = s.Store.ListProjects(r.Context(), c.ID, true); err != nil {
		s.serverError(w, r, err)
		return
	}
	// PRD C2: their invoices and what they owe.
	d.Invoices, err = s.Store.ListInvoices(r.Context(), store.InvoiceFilter{ClientID: c.ID}, s.today())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	owed := store.Outstanding(d.Invoices)
	var codes []string
	for code := range owed {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		if cur, ok := money.Lookup(code); ok {
			d.Outstanding = append(d.Outstanding, money.Format(owed[code], cur))
		}
	}
	s.render(w, r, http.StatusOK, "client", view{Nav: "clients", Flash: flash(r), Data: d})
}

func netTerms(days int) string {
	if days == 0 {
		return "Due on receipt"
	}
	return "Net " + strconv.Itoa(days)
}

func (s *server) clientEdit(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	s.renderClientForm(w, r, http.StatusOK, c.ID, clientForm(c), nil)
}

func (s *server) clientUpdate(w http.ResponseWriter, r *http.Request) {
	old, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	perClient, err := s.perClientNumbers(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	r.ParseForm()
	c, form, e := parseClient(r, perClient)
	c.ID = old.ID

	// The client's next number, with the same care as Settings → Invoicing.
	// With {PROJECT} the numbers count per project instead (project pages).
	f, err := s.numberFormat(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	perClient = perClient && !f.PerProject()
	var next, current int64
	if perClient && e["code"] == "" {
		scope := s.numberScope(ctx)
		if current, err = s.Store.NextSeq(ctx, store.SeqKey{Client: c.ID, Scope: scope}); err != nil {
			s.serverError(w, r, err)
			return
		}
		next = current
		if raw, ok := form["next_seq"]; ok {
			n, err := strconv.ParseInt(raw, 10, 64)
			switch {
			case err != nil || n < 1 || n > 999_999_999:
				e["next_seq"] = "Enter a whole number, 1 or more."
			default:
				next = n
				if used, err := s.Store.InvoiceNumberUsed(ctx, s.clientNumber(ctx, c.Code, n)); err != nil {
					s.serverError(w, r, err)
					return
				} else if used {
					e["next_seq"] = fmt.Sprintf("%s is already used by an invoice. Choose a higher number.", s.clientNumber(ctx, c.Code, n))
				} else if n < current && r.PostFormValue("confirm_lower") != "1" {
					e["next_seq"] = fmt.Sprintf("This is lower than the current next number (%d), so later invoices may run into numbers already issued. Tick the box below to confirm.", current)
				}
			}
		}
	}
	if len(e) > 0 {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, old.ID, form, e)
		return
	}
	err = s.Store.UpdateClient(ctx, c, s.Now())
	switch {
	case errors.Is(err, store.ErrCodeTaken):
		e["code"] = "Another client already uses this code."
	case errors.Is(err, store.ErrCodeLocked):
		e["code"] = "This code is in issued invoice numbers, so it can't change."
		form["code"] = old.Code
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	if len(e) > 0 {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, old.ID, form, e)
		return
	}
	if perClient && next != current {
		if err := s.Store.SetNextSeq(ctx, store.SeqKey{Client: c.ID, Scope: s.numberScope(ctx)}, next); err != nil {
			s.serverError(w, r, err)
			return
		}
		s.Logger.Info("client's next invoice number changed", "client", c.ID, "from", current, "to", next)
	}
	http.Redirect(w, r, "/clients/"+strconv.FormatInt(c.ID, 10)+"?done=saved", http.StatusSeeOther)
}

func (s *server) clientArchive(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	archive := r.PostFormValue("archived") == "1"
	if err := s.Store.SetClientArchived(r.Context(), c.ID, archive, s.Now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	done := "restored"
	if archive {
		done = "archived"
	}
	http.Redirect(w, r, "/clients/"+strconv.FormatInt(c.ID, 10)+"?"+url.Values{"done": {done}}.Encode(), http.StatusSeeOther)
}
