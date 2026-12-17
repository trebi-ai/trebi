// Package folders owns the links of folders on this machine to workspaces,
// and the text that a session in a linked folder gets.
package folders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Context is the amount of workspace context a session in a linked folder gets.
type Context string

const (
	ContextNone    Context = "none"
	ContextPointer Context = "pointer"
	ContextMatches Context = "matches"
	ContextFull    Context = "full"
)

// Valid reports whether c is a known context level.
func (c Context) Valid() bool {
	switch c {
	case ContextNone, ContextPointer, ContextMatches, ContextFull:
		return true
	}
	return false
}

// Link is one linked folder on this machine.
type Link struct {
	ID          string    `json:"id"` // fld_<ulid>
	WorkspaceID string    `json:"workspace_id"`
	Workspace   string    `json:"workspace"` // name
	Path        string    `json:"path"`      // absolute, clean, symlinks resolved
	Name        string    `json:"name"`      // base name of Path
	AgentID     string    `json:"agent_id"`
	Agent       string    `json:"agent"`       // name; "" when missing
	AgentState  string    `json:"agent_state"` // ok | archived | missing
	Context     Context   `json:"context"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	Revision    int64     `json:"revision"`
}

// ListOpts filters List. An empty WorkspaceID lists every workspace; Path is
// an exact match. Limit defaults to 200 and is capped at 500.
type ListOpts struct {
	WorkspaceID string
	Path        string
	Limit       int
}

// AddInput is the body of Add.
type AddInput struct {
	Path    string
	Agent   string
	Context Context
}

// Patch changes the agent and context of one link. A nil field stays as is.
type Patch struct {
	Agent   *string
	Context *Context
}

var (
	ErrNotFound = errors.New("folder link not found")
	ErrInvalid  = errors.New("invalid folder link")
	ErrConflict = errors.New("folder link conflict")
)

// FieldError is a validation failure on one field. It wraps ErrInvalid.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

func (e *FieldError) Unwrap() error { return ErrInvalid }

func fieldErr(field, msg string) error { return &FieldError{Field: field, Msg: msg} }

// conflictError names the workspace that already holds the folder.
type conflictError struct{ msg string }

func (e *conflictError) Error() string { return e.msg }

func (e *conflictError) Unwrap() error { return ErrConflict }

// Service owns the folder links.
type Service struct {
	st  *store.Store
	ws  *workspaces.Service
	log *slog.Logger
}

// New creates the folder link service.
func New(st *store.Store, ws *workspaces.Service) *Service {
	return &Service{st: st, ws: ws, log: slog.Default().With("source", "folders")}
}

// List returns the links sorted by path, plus whether more rows were cut off.
func (s *Service) List(ctx context.Context, o ListOpts) ([]Link, bool, error) {
	limit := o.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	q := `SELECT f.id, f.workspace_id, COALESCE(w.name,''), f.path, f.agent_id, f.context,
		f.created_at, f.updated_at, f.revision
		FROM folder_links f LEFT JOIN workspaces w ON w.id = f.workspace_id WHERE 1=1`
	var args []any
	if o.WorkspaceID != "" {
		q += ` AND f.workspace_id=?`
		args = append(args, o.WorkspaceID)
	}
	if o.Path != "" {
		q += ` AND f.path=?`
		args = append(args, o.Path)
	}
	q += ` ORDER BY f.path, f.id LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list folder links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Link{}
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, false, fmt.Errorf("list folder links: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("list folder links: %w", err)
	}
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	if err := s.decorate(ctx, out); err != nil {
		return nil, false, err
	}
	return out, truncated, nil
}

// Get returns one link of the workspace.
func (s *Service) Get(ctx context.Context, workspaceRef, id string) (Link, error) {
	ws, err := s.resolveWorkspace(ctx, workspaceRef)
	if err != nil {
		return Link{}, err
	}
	l, err := s.linkRow(ctx, id, ws.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	if err != nil {
		return Link{}, err
	}
	list := []Link{l}
	if err := s.decorate(ctx, list); err != nil {
		return Link{}, err
	}
	return list[0], nil
}

// Add links one folder on this machine to the workspace and emits folder.created.
func (s *Service) Add(ctx context.Context, workspaceRef string, in AddInput) (Link, error) {
	ws, err := s.resolveWorkspace(ctx, workspaceRef)
	if err != nil {
		return Link{}, err
	}
	path, err := resolvePath(in.Path)
	if err != nil {
		return Link{}, err
	}
	row, err := s.validateAgent(ctx, ws.ID, in.Agent)
	if err != nil {
		return Link{}, err
	}
	ctxLevel := in.Context
	if ctxLevel == "" {
		ctxLevel = ContextPointer
	}
	if !ctxLevel.Valid() {
		return Link{}, fieldErr("context", "must be none, pointer, matches, or full")
	}
	var other string
	err = s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(w.name, w.id) FROM folder_links f
		LEFT JOIN workspaces w ON w.id = f.workspace_id WHERE f.path=?`, path).Scan(&other)
	if err == nil {
		return Link{}, &conflictError{msg: displayPath(path) + " is linked to " + other + "."}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Link{}, fmt.Errorf("check folder link path: %w", err)
	}
	now := time.Now().UTC()
	id := "fld_" + strings.ToLower(ulid.Make().String())
	l := Link{
		ID:          id,
		WorkspaceID: ws.ID,
		Workspace:   ws.Name,
		Path:        path,
		Name:        filepath.Base(path),
		AgentID:     row.ID,
		Agent:       row.Name,
		AgentState:  "ok",
		Context:     ctxLevel,
		CreatedAt:   now,
		UpdatedAt:   now,
		Revision:    1,
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO folder_links
			(id, workspace_id, path, agent_id, context, created_at, updated_at, revision)
			VALUES (?,?,?,?,?,?,?,?)`,
			l.ID, l.WorkspaceID, l.Path, l.AgentID, string(l.Context),
			now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), l.Revision)
		return err
	}, store.BusEvent{
		Topic: "folder.created", Entity: "folder", EntityID: l.ID, Action: "created", Revision: 1,
		Attrs: map[string]string{"workspace": ws.ID, "path": path},
	})
	if err != nil {
		return Link{}, fmt.Errorf("add folder link %s: %w", path, err)
	}
	return l, nil
}

// Set changes the agent or context of one link and emits folder.updated.
func (s *Service) Set(ctx context.Context, workspaceRef, id string, p Patch) (Link, error) {
	ws, err := s.resolveWorkspace(ctx, workspaceRef)
	if err != nil {
		return Link{}, err
	}
	if p.Agent == nil && p.Context == nil {
		return Link{}, ErrInvalid
	}
	existing, err := s.linkRow(ctx, id, ws.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	if err != nil {
		return Link{}, err
	}
	agentID := existing.AgentID
	if p.Agent != nil {
		row, err := s.validateAgent(ctx, ws.ID, *p.Agent)
		if err != nil {
			return Link{}, err
		}
		agentID = row.ID
	}
	ctxLevel := existing.Context
	if p.Context != nil {
		ctxLevel = *p.Context
		if ctxLevel == "" {
			ctxLevel = ContextPointer
		}
		if !ctxLevel.Valid() {
			return Link{}, fieldErr("context", "must be none, pointer, matches, or full")
		}
	}
	now := time.Now().UTC()
	rev := existing.Revision + 1
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE folder_links SET agent_id=?, context=?, updated_at=?, revision=?
			WHERE id=? AND workspace_id=?`,
			agentID, string(ctxLevel), now.Format(time.RFC3339Nano), rev, id, ws.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	}, store.BusEvent{
		Topic: "folder.updated", Entity: "folder", EntityID: id, Action: "updated", Revision: rev,
		Attrs: map[string]string{"workspace": ws.ID, "path": existing.Path},
	})
	if err != nil {
		return Link{}, err
	}
	return s.Get(ctx, ws.ID, id)
}

// Remove deletes one link and emits folder.deleted. The folder and the notes stay.
func (s *Service) Remove(ctx context.Context, workspaceRef, id string) error {
	ws, err := s.resolveWorkspace(ctx, workspaceRef)
	if err != nil {
		return err
	}
	existing, err := s.linkRow(ctx, id, ws.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM folder_links WHERE id=? AND workspace_id=?`, id, ws.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	}, store.BusEvent{
		Topic: "folder.deleted", Entity: "folder", EntityID: id, Action: "deleted", Revision: existing.Revision,
		Attrs: map[string]string{"workspace": ws.ID, "path": existing.Path},
	})
	if err != nil {
		return err
	}
	return nil
}

func (s *Service) resolveWorkspace(ctx context.Context, ref string) (*workspaces.Workspace, error) {
	ws, err := s.ws.Resolve(ctx, ref)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, workspaces.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return ws, nil
}

func (s *Service) validateAgent(ctx context.Context, workspaceID, agent string) (workspaces.JobRow, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return workspaces.JobRow{}, fieldErr("agent", "is required")
	}
	row, err := s.ws.ResolveJob(ctx, workspaceID, agent)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, workspaces.ErrNotFound) {
		return workspaces.JobRow{}, fieldErr("agent", "is not an agent of the workspace")
	}
	if err != nil {
		return workspaces.JobRow{}, err
	}
	if row.Kind != "agent" {
		return workspaces.JobRow{}, fieldErr("agent", "is not an agent of the workspace")
	}
	if row.Archived() {
		return workspaces.JobRow{}, fieldErr("agent", "is archived")
	}
	return *row, nil
}

func resolvePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fieldErr("path", "is required")
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		if raw == "~" {
			raw = home
		} else if strings.HasPrefix(raw, "~/") {
			raw = filepath.Join(home, raw[2:])
		}
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fieldErr("path", "is not a valid path")
	}
	abs = filepath.Clean(abs)
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fieldErr("path", "is not an existing folder")
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", fieldErr("path", "is not a folder")
	}
	if real == string(filepath.Separator) {
		return "", fieldErr("path", "cannot link /")
	}
	if home != "" {
		homeClean := filepath.Clean(home)
		homeReal := homeClean
		if h, err := filepath.EvalSymlinks(homeClean); err == nil {
			homeReal = h
		}
		if real == homeClean || real == homeReal {
			return "", fieldErr("path", "cannot link the home folder")
		}
	}
	return real, nil
}

// displayPath shows the home prefix as ~ in messages and CLI output.
func displayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	home = filepath.Clean(home)
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
}

// DisplayPath shows the home prefix as ~.
func DisplayPath(path string) string { return displayPath(path) }

func scanLink(sc interface{ Scan(...any) error }) (Link, error) {
	var l Link
	var context, created, updated string
	if err := sc.Scan(&l.ID, &l.WorkspaceID, &l.Workspace, &l.Path, &l.AgentID, &context,
		&created, &updated, &l.Revision); err != nil {
		return Link{}, err
	}
	l.Name = filepath.Base(l.Path)
	l.Context = Context(context)
	l.CreatedAt = store.ParseTS(created)
	l.UpdatedAt = store.ParseTS(updated)
	return l, nil
}

// linkRow reads one row by id within a workspace. An empty workspaceID matches any.
func (s *Service) linkRow(ctx context.Context, id, workspaceID string) (Link, error) {
	q := `SELECT f.id, f.workspace_id, COALESCE(w.name,''), f.path, f.agent_id, f.context,
		f.created_at, f.updated_at, f.revision
		FROM folder_links f LEFT JOIN workspaces w ON w.id = f.workspace_id WHERE f.id=?`
	args := []any{id}
	if workspaceID != "" {
		q += ` AND f.workspace_id=?`
		args = append(args, workspaceID)
	}
	return scanLink(s.st.DB().QueryRowContext(ctx, q, args...))
}

// decorate fills the agent name and state, with one ListJobs call per workspace.
func (s *Service) decorate(ctx context.Context, list []Link) error {
	byWS := map[string]map[string]workspaces.JobRow{}
	for i := range list {
		wsID := list[i].WorkspaceID
		agents, ok := byWS[wsID]
		if !ok {
			jobs, err := s.ws.ListJobs(ctx, wsID)
			if err != nil {
				return fmt.Errorf("list agents of workspace %s: %w", wsID, err)
			}
			agents = make(map[string]workspaces.JobRow, len(jobs))
			for _, row := range jobs {
				if row.Kind == "agent" {
					agents[row.ID] = row
				}
			}
			byWS[wsID] = agents
		}
		if row, ok := agents[list[i].AgentID]; ok {
			list[i].Agent = row.Name
			if row.Archived() {
				list[i].AgentState = "archived"
			} else {
				list[i].AgentState = "ok"
			}
		} else {
			list[i].Agent = ""
			list[i].AgentState = "missing"
		}
	}
	return nil
}
