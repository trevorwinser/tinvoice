package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/trevorwinser/tinvoice/internal/store"
)

// maxPO bounds a PO # (on invoices and as a client's or project's default).
const maxPO = 50

// projectFormData is what the project form needs besides the values.
type projectFormData struct {
	ID          int64 // 0 for a new project
	Client      store.Client
	PerProject  bool   // the number format has {PROJECT}: a code is required
	CodeLocked  bool   // the code is in issued invoice numbers
	NextNumber  string // preview of the project's next invoice number
	ScopeLabel  string // " for 2026" or ""
	NeedConfirm bool   // the next number was lowered
	Return      string // where to go after adding it (the invoice form), "" for the client page
}

// projectReturn is where a new project's form came from: only the invoice
// form, as a path on this site.
func projectReturn(r *http.Request) string {
	ret := r.FormValue("return")
	if ret == "/invoices/new" || strings.HasPrefix(ret, "/invoices/") && strings.HasSuffix(ret, "/edit") && safeNext(ret) == ret {
		return ret
	}
	return ""
}

func projectForm(p store.Project) map[string]string {
	return map[string]string{"name": p.Name, "code": p.Code, "default_po": p.DefaultPO}
}

// parseProject reads and checks the project form.
func parseProject(r *http.Request, perProject bool) (store.Project, map[string]string, formErrors) {
	e := formErrors{}
	var p store.Project
	p.Name = e.text(r, "name", "Name", 200)
	if p.Name == "" && e["name"] == "" {
		e["name"] = "Enter the project's name."
	}
	p.Code = strings.ToUpper(strings.TrimSpace(r.PostFormValue("code")))
	switch {
	case p.Code == "" && perProject:
		e["code"] = "Give this project a code; your invoice numbers include it."
	case p.Code != "" && !clientCodeRe.MatchString(p.Code):
		e["code"] = "Use 2 to 10 letters or digits, like WEB or AO."
	}
	p.DefaultPO = e.text(r, "default_po", "Default PO #", maxPO)
	form := projectForm(p)
	if next, ok := r.PostForm["next_seq"]; ok {
		form["next_seq"] = strings.TrimSpace(next[0])
	}
	return p, form, e
}

// projectNumber previews number n for a client's project, issued today.
func (s *server) projectNumber(ctx context.Context, c store.Client, code string, n int64) string {
	f, err := s.numberFormat(ctx)
	if err != nil || code == "" || !f.PerProject() {
		return ""
	}
	return f.Format(n, s.today(), c.Code, code)
}

func (s *server) renderProjectForm(w http.ResponseWriter, r *http.Request, status int, c store.Client, id int64,
	form map[string]string, errs formErrors) {
	ctx := r.Context()
	f, err := s.numberFormat(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	d := projectFormData{ID: id, Client: c, PerProject: f.PerProject()}
	if id == 0 {
		d.Return = projectReturn(r)
	}
	if f.Yearly() {
		d.ScopeLabel = fmt.Sprintf(" for %d", s.today().Year())
	}
	if id != 0 {
		if d.CodeLocked, err = s.Store.ProjectHasIssued(ctx, id); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	d.NeedConfirm = strings.Contains(errs["next_seq"], "lower")
	if d.PerProject && id != 0 {
		if _, ok := form["next_seq"]; !ok {
			next, err := s.Store.NextSeq(ctx, store.SeqKey{Client: c.ID, Project: id, Scope: f.Scope(s.today())})
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			form["next_seq"] = strconv.FormatInt(next, 10)
		}
		if n, err := strconv.ParseInt(form["next_seq"], 10, 64); err == nil && n > 0 {
			d.NextNumber = s.projectNumber(ctx, c, form["code"], n)
		}
	}
	s.render(w, r, status, "project_form", view{Nav: "clients", Form: form, Errors: errs, Data: d})
}

// loadProject reads the {id} path value, with its client.
func (s *server) loadProject(w http.ResponseWriter, r *http.Request) (store.Project, store.Client, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.notFound(w, r)
		return store.Project{}, store.Client{}, false
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return p, store.Client{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return p, store.Client{}, false
	}
	c, err := s.Store.GetClient(r.Context(), p.ClientID)
	if err != nil {
		s.serverError(w, r, err)
		return p, c, false
	}
	return p, c, true
}

func projectErrors(err error, e formErrors) bool {
	switch {
	case errors.Is(err, store.ErrProjectNameTaken):
		e["name"] = "This client already has a project with that name."
	case errors.Is(err, store.ErrProjectCodeTaken):
		e["code"] = "Another of this client's projects already uses this code."
	case errors.Is(err, store.ErrProjectCodeLocked):
		e["code"] = "This code is in issued invoice numbers, so it can't change."
	default:
		return false
	}
	return true
}

func (s *server) projectNew(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	s.renderProjectForm(w, r, http.StatusOK, c, 0, projectForm(store.Project{}), nil)
}

func (s *server) projectCreate(w http.ResponseWriter, r *http.Request) {
	c, ok := s.loadClient(w, r)
	if !ok {
		return
	}
	f, err := s.numberFormat(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	r.ParseForm()
	p, form, e := parseProject(r, f.PerProject())
	if len(e) == 0 {
		p.ClientID = c.ID
		p, err = s.Store.CreateProject(r.Context(), p, s.Now())
		if err != nil && !projectErrors(err, e) {
			s.serverError(w, r, err)
			return
		}
	}
	if len(e) > 0 {
		s.renderProjectForm(w, r, http.StatusUnprocessableEntity, c, 0, form, e)
		return
	}
	switch ret := projectReturn(r); ret {
	case "":
		http.Redirect(w, r, fmt.Sprintf("/clients/%d?done=projectadded#projects", c.ID), http.StatusSeeOther)
	case "/invoices/new":
		// Back to a new invoice for this client, with the project chosen.
		http.Redirect(w, r, fmt.Sprintf("/invoices/new?client=%d&project=%d", c.ID, p.ID), http.StatusSeeOther)
	default:
		http.Redirect(w, r, ret+"?done=projectadded", http.StatusSeeOther)
	}
}

func (s *server) projectEdit(w http.ResponseWriter, r *http.Request) {
	p, c, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.renderProjectForm(w, r, http.StatusOK, c, p.ID, projectForm(p), nil)
}

func (s *server) projectUpdate(w http.ResponseWriter, r *http.Request) {
	old, c, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	f, err := s.numberFormat(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	r.ParseForm()
	p, form, e := parseProject(r, f.PerProject())
	p.ID, p.ClientID = old.ID, old.ClientID

	// The project's next number, with the same care as a client's.
	key := store.SeqKey{Client: c.ID, Project: p.ID, Scope: f.Scope(s.today())}
	var next, current int64
	if f.PerProject() && e["code"] == "" {
		if current, err = s.Store.NextSeq(ctx, key); err != nil {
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
				number := s.projectNumber(ctx, c, p.Code, n)
				if used, err := s.Store.InvoiceNumberUsed(ctx, number); err != nil {
					s.serverError(w, r, err)
					return
				} else if used {
					e["next_seq"] = fmt.Sprintf("%s is already used by an invoice. Choose a higher number.", number)
				} else if n < current && r.PostFormValue("confirm_lower") != "1" {
					e["next_seq"] = fmt.Sprintf("This is lower than the current next number (%d), so later invoices may run into numbers already issued. Tick the box below to confirm.", current)
				}
			}
		}
	}
	if len(e) == 0 {
		err = s.Store.UpdateProject(ctx, p, s.Now())
		if errors.Is(err, store.ErrProjectCodeLocked) {
			form["code"] = old.Code
		}
		if err != nil && !projectErrors(err, e) {
			s.serverError(w, r, err)
			return
		}
	}
	if len(e) > 0 {
		s.renderProjectForm(w, r, http.StatusUnprocessableEntity, c, old.ID, form, e)
		return
	}
	if f.PerProject() && next != current {
		if err := s.Store.SetNextSeq(ctx, key, next); err != nil {
			s.serverError(w, r, err)
			return
		}
		s.Logger.Info("project's next invoice number changed", "project", p.ID, "from", current, "to", next)
	}
	http.Redirect(w, r, fmt.Sprintf("/clients/%d?done=projectsaved#projects", c.ID), http.StatusSeeOther)
}

func (s *server) projectArchive(w http.ResponseWriter, r *http.Request) {
	p, c, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	archive := r.PostFormValue("archived") == "1"
	if err := s.Store.SetProjectArchived(r.Context(), p.ID, archive, s.Now()); err != nil {
		s.serverError(w, r, err)
		return
	}
	done := "projectrestored"
	if archive {
		done = "projectarchived"
	}
	http.Redirect(w, r, fmt.Sprintf("/clients/%d?done=%s#projects", c.ID, done), http.StatusSeeOther)
}
