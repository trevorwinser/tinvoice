package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project is a piece of work for a client (issue #21). Invoices can name
// one; its code can go into invoice numbers with {PROJECT}, and its default
// PO #, when set, wins over the client's.
type Project struct {
	ID         int64
	ClientID   int64
	Name       string // unique within the client, case-insensitively
	Code       string // unique within the client; "" for none
	DefaultPO  string
	ArchivedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Archived reports whether the project is archived.
func (p Project) Archived() bool { return p.ArchivedAt != nil }

// Project errors. Their text is shown to the user.
var (
	ErrProjectNameTaken  = errors.New("this client already has a project with that name")
	ErrProjectCodeTaken  = errors.New("another of this client's projects already uses this code")
	ErrProjectCodeLocked = errors.New("this project's code is in issued invoice numbers, so it can't be changed")
	ErrProjectMismatch   = errors.New("that project belongs to another client")
)

const projectCols = "id, client_id, name, code, default_po, archived_at, created_at, updated_at"

func scanProject(row interface{ Scan(...any) error }) (Project, error) {
	var p Project
	var code, archived sql.NullString
	var created, updated string
	err := row.Scan(&p.ID, &p.ClientID, &p.Name, &code, &p.DefaultPO, &archived, &created, &updated)
	if err != nil {
		return p, err
	}
	p.Code = code.String
	if archived.Valid {
		t, err := parseTS(archived.String)
		if err != nil {
			return p, err
		}
		p.ArchivedAt = &t
	}
	if p.CreatedAt, err = parseTS(created); err != nil {
		return p, err
	}
	p.UpdatedAt, err = parseTS(updated)
	return p, err
}

// projectErr turns the unique indexes into their errors.
func projectErr(err error) error {
	switch {
	case err == nil:
		return nil
	case strings.Contains(err.Error(), "projects.client_id, projects.code"):
		return ErrProjectCodeTaken
	case strings.Contains(err.Error(), "projects.client_id, projects.name"):
		return ErrProjectNameTaken
	}
	return err
}

func nullCode(code string) any {
	if code == "" {
		return nil
	}
	return strings.ToUpper(code)
}

// CreateProject adds a project to a client.
func (db *DB) CreateProject(ctx context.Context, p Project, now time.Time) (Project, error) {
	res, err := db.W.ExecContext(ctx, `INSERT INTO projects
  (client_id, name, code, default_po, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ClientID, p.Name, nullCode(p.Code), p.DefaultPO, ts(now), ts(now))
	if err != nil {
		return p, projectErr(fmt.Errorf("create project: %w", err))
	}
	id, _ := res.LastInsertId()
	return db.GetProject(ctx, id)
}

// UpdateProject saves a project's name, code and default PO. Like a
// client's, a code in issued numbers can't change.
func (db *DB) UpdateProject(ctx context.Context, p Project, now time.Time) error {
	tx, err := db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var old sql.NullString
	var issued int
	err = tx.QueryRowContext(ctx, `SELECT code, (SELECT count(*) FROM invoices
  WHERE project_id = projects.id AND finalized_at IS NOT NULL) FROM projects WHERE id = ?`, p.ID).Scan(&old, &issued)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if old.Valid && issued > 0 && !strings.EqualFold(old.String, p.Code) {
		return ErrProjectCodeLocked
	}
	res, err := tx.ExecContext(ctx, "UPDATE projects SET name = ?, code = ?, default_po = ?, updated_at = ? WHERE id = ?",
		p.Name, nullCode(p.Code), p.DefaultPO, ts(now), p.ID)
	if err != nil {
		return projectErr(fmt.Errorf("update project: %w", err))
	}
	if err := oneRow(res); err != nil {
		return err
	}
	return tx.Commit()
}

// SetProjectArchived archives (hides from pickers) or restores a project.
func (db *DB) SetProjectArchived(ctx context.Context, id int64, archived bool, now time.Time) error {
	var at any
	if archived {
		at = ts(now)
	}
	res, err := db.W.ExecContext(ctx, "UPDATE projects SET archived_at = ?, updated_at = ? WHERE id = ?", at, ts(now), id)
	if err != nil {
		return err
	}
	return oneRow(res)
}

// GetProject loads one project.
func (db *DB) GetProject(ctx context.Context, id int64) (Project, error) {
	return getProject(ctx, db.R, id)
}

func getProject(ctx context.Context, q querier, id int64) (Project, error) {
	p, err := scanProject(q.QueryRowContext(ctx, "SELECT "+projectCols+" FROM projects WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ProjectHasIssued reports whether a project has finalized invoices, which
// locks its code.
func (db *DB) ProjectHasIssued(ctx context.Context, id int64) (bool, error) {
	var n int
	err := db.R.QueryRowContext(ctx, "SELECT count(*) FROM invoices WHERE project_id = ? AND finalized_at IS NOT NULL", id).Scan(&n)
	return n > 0, err
}

// ListProjects returns a client's projects (or every client's, for
// clientID 0), sorted by name.
func (db *DB) ListProjects(ctx context.Context, clientID int64, includeArchived bool) ([]Project, error) {
	q := "SELECT " + projectCols + " FROM projects WHERE 1=1"
	var args []any
	if clientID != 0 {
		q += " AND client_id = ?"
		args = append(args, clientID)
	}
	if !includeArchived {
		q += " AND archived_at IS NULL"
	}
	q += " ORDER BY name COLLATE NOCASE, id"
	rows, err := db.R.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DefaultPO is the PO # a new invoice starts with: the project's default
// when it has one, otherwise the client's.
func DefaultPO(c Client, p *Project) string {
	if p != nil && p.DefaultPO != "" {
		return p.DefaultPO
	}
	return c.DefaultPO
}
