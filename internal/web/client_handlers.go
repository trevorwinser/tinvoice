package web

import (
	"errors"
	"net/http"
	"net/url"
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
}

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
	}
	if c.TermsDays != nil {
		f["terms_days"] = strconv.Itoa(*c.TermsDays)
	}
	return f
}

func (s *server) renderClientForm(w http.ResponseWriter, r *http.Request, status int, id int64, form map[string]string, errs formErrors) {
	st, err := s.Store.GetSettings(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, status, "client_form", view{Nav: "clients", Form: form, Errors: errs,
		Data: clientFormData{ID: id, DefaultCurrency: st.DefaultCurrency, DefaultTerms: st.DefaultTermsDays}})
}

// parseClient reads and checks the client form (PRD C1, C3).
func parseClient(r *http.Request) (store.Client, map[string]string, formErrors) {
	e := formErrors{}
	var c store.Client
	c.Name = e.text(r, "name", "Name", 200)
	if c.Name == "" && e["name"] == "" {
		e["name"] = "Enter the client's name."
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
	return c, form, e
}

func (s *server) clientNew(w http.ResponseWriter, r *http.Request) {
	s.renderClientForm(w, r, http.StatusOK, 0, clientForm(store.Client{}), nil)
}

func (s *server) clientCreate(w http.ResponseWriter, r *http.Request) {
	c, form, e := parseClient(r)
	if len(e) > 0 {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, 0, form, e)
		return
	}
	c, err := s.Store.CreateClient(r.Context(), c, s.Now())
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
	// PRD C2: their invoices and what they owe.
	d.Invoices, err = s.Store.ListInvoices(r.Context(), store.InvoiceFilter{ClientID: c.ID}, s.today())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	owed := map[string]money.Minor{}
	var codes []string
	for _, inv := range d.Invoices {
		switch inv.Status {
		case invoice.StatusFinalized, invoice.StatusSent, invoice.StatusPartiallyPaid:
			if _, ok := owed[inv.Currency]; !ok {
				codes = append(codes, inv.Currency)
			}
			owed[inv.Currency] += inv.Balance()
		}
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
	c, form, e := parseClient(r)
	if len(e) > 0 {
		s.renderClientForm(w, r, http.StatusUnprocessableEntity, old.ID, form, e)
		return
	}
	c.ID = old.ID
	if err := s.Store.UpdateClient(r.Context(), c, s.Now()); err != nil {
		s.serverError(w, r, err)
		return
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
