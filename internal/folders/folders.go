// Package folders owns the links of folders on this machine to workspaces,
// and the text that a session in a linked folder gets.
package folders

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/memory"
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
	Sessions7d  int       `json:"sessions_7d"`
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
	ErrNotFound    = errors.New("folder link not found")
	ErrInvalid     = errors.New("invalid folder link")
	ErrConflict    = errors.New("folder link conflict")
	ErrUnsupported = errors.New("Gemini CLI has no session start step.") //nolint:staticcheck // user-facing sentence
)

// FieldError is a validation failure on one field. It wraps ErrInvalid.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

func (e *FieldError) Unwrap() error { return ErrInvalid }

// DisplayPath shows the home prefix as ~.
func DisplayPath(path string) string { return displayPath(path) }

// conflictError names the workspace that already holds the folder.
type conflictError struct{ msg string }

func (e *conflictError) Error() string { return e.msg }

func (e *conflictError) Unwrap() error { return ErrConflict }

// Service owns the folder links.
type Service struct {
	st        *store.Store
	ws        *workspaces.Service
	jr        *journal.Service
	apps      *Apps
	relConfig config.RelatedValues
	log       *slog.Logger
}

// New creates the folder link service. A nil apps means no session step.
func New(st *store.Store, ws *workspaces.Service, jr *journal.Service, apps *Apps) *Service {
	return &Service{
		st: st, ws: ws, jr: jr, apps: apps,
		relConfig: config.RelatedDefaults{}.Resolved(),
		log:       slog.Default().With("source", "folders"),
	}
}

func fieldErr(field, msg string) error { return &FieldError{Field: field, Msg: msg} }

// SetRelatedConfig sets the defaults.related values of the loaded config.
func (s *Service) SetRelatedConfig(v config.RelatedValues) { s.relConfig = v }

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
	prevPrompt, firstAdd := false, false
	if s.apps != nil {
		prevPrompt = s.wantPrompt(ctx)
		if _, ok, err := s.st.GetFlag(appsSetFlag); err != nil {
			s.log.Warn("read folder apps flag", "err", err)
		} else if !ok {
			firstAdd = true
		}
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
	if s.apps != nil {
		newPrompt := s.wantPrompt(ctx)
		switch {
		case firstAdd:
			s.activateApps(ctx, newPrompt)
		case newPrompt != prevPrompt:
			s.repair(ctx)
		}
	}
	return l, nil
}

// Set changes the agent or context of one link and emits folder.updated.
func (s *Service) Set(ctx context.Context, workspaceRef, id string, p Patch) (Link, error) { //nolint:gocyclo // one branch per patch field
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
	prevPrompt := false
	if s.apps != nil {
		prevPrompt = s.wantPrompt(ctx)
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
	if s.apps != nil && s.wantPrompt(ctx) != prevPrompt {
		s.repair(ctx)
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
	prevPrompt := false
	if s.apps != nil {
		prevPrompt = s.wantPrompt(ctx)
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
	if s.apps != nil && s.wantPrompt(ctx) != prevPrompt {
		s.repair(ctx)
	}
	return nil
}

const appsSetFlag = "folders.apps_set"

// Apps gives the session start step of each AI app.
func (s *Service) Apps(ctx context.Context) ([]App, error) {
	if s.apps == nil {
		return []App{}, nil
	}
	return s.apps.List(ctx, s.wantPrompt(ctx))
}

// SetApp turns the step of one AI app on or off and emits folder_apps.updated.
func (s *Service) SetApp(ctx context.Context, name AppName, on bool) ([]App, error) {
	if s.apps == nil {
		return nil, errors.New("folder apps are not configured")
	}
	wantPrompt := s.wantPrompt(ctx)
	if _, err := s.apps.Set(ctx, name, on, wantPrompt); err != nil {
		return nil, err
	}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO system_flags (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, appsSetFlag, "1")
		return err
	}, store.BusEvent{
		Topic: "folder_apps.updated", Entity: "folder_apps", EntityID: string(name), Action: "updated",
	})
	if err != nil {
		return nil, err
	}
	return s.apps.List(ctx, wantPrompt)
}

// Repair rewrites the session start steps of the apps that are on or outdated.
func (s *Service) Repair(ctx context.Context) error {
	if s.apps == nil {
		return nil
	}
	changed, err := s.apps.Sync(ctx, s.wantPrompt(ctx))
	if err != nil {
		return err
	}
	for _, name := range changed {
		if _, err := s.st.Append(ctx, store.BusEvent{
			Topic: "folder_apps.updated", Entity: "folder_apps", EntityID: string(name), Action: "updated",
		}); err != nil {
			return err
		}
	}
	return nil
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

// ResolveQuery is the input of Resolve. Path is absolute. Message is a user
// prompt, or "" at session start. Context previews another level; "" takes
// the level of the link. Detail adds Sizes and MatchExample.
type ResolveQuery struct {
	Path    string
	Message string
	Context Context
	Detail  bool
	// App, Event, and Source name the harness, its hook event (start or
	// prompt), and the session start source (startup, resume, clear, compact).
	// A start with Source "" or startup counts one folder session.
	App    string
	Event  string
	Source string
}

// Sizes are the token counts of the pointer and full texts.
type Sizes struct {
	Pointer int `json:"pointer"`
	Full    int `json:"full"`
}

// Resolution is the text that a session in the folder gets.
type Resolution struct {
	Path         string  `json:"path"`
	Folder       *Link   `json:"folder"`
	Context      Context `json:"context"`
	Text         string  `json:"text"`
	Tokens       int     `json:"tokens"`
	Match        string  `json:"match,omitempty"`
	MatchSkipped string  `json:"match_skipped,omitempty"`
	Sizes        *Sizes  `json:"sizes,omitempty"`
	MatchExample string  `json:"match_example,omitempty"`
}

const (
	// matchWindow is the window of a linked folder match. A session looks for
	// older work than a live chat does.
	matchWindow = 90 * 24 * time.Hour
	// matchLines is the match cap; it equals journal.hotSearchLimit, so "20+"
	// means the search hit its cap.
	matchLines = 20
	// matchTimeout bounds the match of one message.
	matchTimeout = 200 * time.Millisecond
	// fullNotesMax caps the note lines of the full text.
	fullNotesMax = 2048
)

// Resolve returns the text of the link that covers q.Path, plus the match line
// when the level is matches and q.Message is not empty.
func (s *Service) Resolve(ctx context.Context, q ResolveQuery) (Resolution, error) { //nolint:gocyclo // one branch per resolution level
	raw := strings.TrimSpace(q.Path)
	if raw == "" {
		return Resolution{}, fieldErr("path", "is required")
	}
	if !filepath.IsAbs(raw) {
		return Resolution{}, fieldErr("path", "must be absolute")
	}
	if q.Context != "" && !q.Context.Valid() {
		return Resolution{}, fieldErr("context", "must be none, pointer, matches, or full")
	}
	// A timed-out match leaves the text in place. Read the link and build the
	// text without the caller deadline, and apply the deadline to the match.
	rctx := context.WithoutCancel(ctx)
	path := filepath.Clean(raw)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	res := Resolution{Path: path, Context: ContextNone}
	link, err := s.findLink(rctx, path)
	if err != nil {
		return Resolution{}, err
	}
	if link == nil {
		return res, nil
	}
	if app := strings.TrimSpace(q.App); app != "" && q.Event == "start" && (q.Source == "" || q.Source == "startup") {
		if _, err := s.st.DB().ExecContext(rctx,
			`INSERT INTO folder_sessions (folder_id, app, at) VALUES (?,?,?)`,
			link.ID, app, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			s.log.Warn("count folder session", "err", err)
		}
	}
	list := []Link{*link}
	if err := s.decorate(rctx, list); err != nil {
		return Resolution{}, err
	}
	link = &list[0]
	res.Folder = link
	level := link.Context
	if q.Context != "" {
		level = q.Context
	}
	res.Context = level
	ws, err := s.ws.Get(rctx, link.WorkspaceID)
	if err != nil {
		return Resolution{}, err
	}
	if ws.ArchivedAt != nil {
		return res, nil
	}
	switch level {
	case ContextNone:
	case ContextPointer, ContextMatches:
		res.Text, _, _, err = s.pointer(rctx, *link, ws)
		if err != nil {
			return Resolution{}, err
		}
	case ContextFull:
		res.Text, err = s.fullText(rctx, *link, ws)
		if err != nil {
			return Resolution{}, err
		}
	}
	res.Tokens = tokenCount(res.Text)
	if level == ContextMatches && strings.TrimSpace(q.Message) != "" {
		res.Match, res.MatchSkipped = s.match(ctx, *link, ws, q.Message)
	}
	if q.Detail {
		ptr, mainName, _, err := s.pointer(rctx, *link, ws)
		if err != nil {
			return Resolution{}, err
		}
		full, err := s.fullText(rctx, *link, ws)
		if err != nil {
			return Resolution{}, err
		}
		res.Sizes = &Sizes{Pointer: tokenCount(ptr), Full: tokenCount(full)}
		res.MatchExample = matchExample(mainName, s.otherAgents(rctx, *link), ws.Name, time.Now())
	}
	return res, nil
}

// PruneSessions deletes the folder session rows older than before and returns
// the number of rows deleted.
func (s *Service) PruneSessions(ctx context.Context, before time.Time) (int64, error) {
	r, err := s.st.DB().ExecContext(ctx, `DELETE FROM folder_sessions WHERE at < ?`,
		before.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("prune folder sessions: %w", err)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune folder sessions: %w", err)
	}
	return n, nil
}

// wantPrompt reports whether any link uses the matches level.
func (s *Service) wantPrompt(ctx context.Context) bool {
	var one int
	err := s.st.DB().QueryRowContext(ctx, `SELECT 1 FROM folder_links WHERE context=? LIMIT 1`, string(ContextMatches)).Scan(&one)
	return err == nil && one == 1
}

// activateApps turns on each app on this machine on the first link.
func (s *Service) activateApps(ctx context.Context, wantPrompt bool) {
	list, err := s.apps.List(ctx, wantPrompt)
	if err != nil {
		s.log.Warn("list folder apps", "err", err)
	}
	for _, app := range list {
		if !app.Found || app.Name == AppGemini || app.State == AppOn || app.State == AppUntrusted {
			continue
		}
		if _, err := s.apps.Set(ctx, app.Name, true, wantPrompt); err != nil {
			s.log.Warn("turn on folder app", "app", string(app.Name), "err", err)
			continue
		}
		if _, err := s.st.Append(ctx, store.BusEvent{
			Topic: "folder_apps.updated", Entity: "folder_apps", EntityID: string(app.Name), Action: "updated",
		}); err != nil {
			s.log.Warn("emit folder_apps.updated", "err", err)
		}
	}
	if err := s.st.SetFlag(appsSetFlag, "1"); err != nil {
		s.log.Warn("set folder apps flag", "err", err)
	}
}

// repair calls Repair and logs a failure, since the link write already landed.
func (s *Service) repair(ctx context.Context) {
	if err := s.Repair(ctx); err != nil {
		s.log.Warn("repair folder apps", "err", err)
	}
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

// findLink returns the link with the longest path that covers path, or nil.
func (s *Service) findLink(ctx context.Context, path string) (*Link, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT f.id, f.workspace_id, COALESCE(w.name,''), f.path, f.agent_id, f.context,
		f.created_at, f.updated_at, f.revision
		FROM folder_links f LEFT JOIN workspaces w ON w.id = f.workspace_id
		ORDER BY LENGTH(f.path) DESC, f.path`)
	if err != nil {
		return nil, fmt.Errorf("find folder link: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, fmt.Errorf("find folder link: %w", err)
		}
		if path == l.Path || strings.HasPrefix(path, l.Path+"/") {
			return &l, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("find folder link: %w", err)
	}
	return nil, nil
}

// pointer returns the pointer text of the link, its active main agent name
// ("" when archived or missing), and the main agent row.
func (s *Service) pointer(ctx context.Context, l Link, ws *workspaces.Workspace) (text, main string, row *workspaces.JobRow, err error) {
	jobs, err := s.ws.ListJobs(ctx, l.WorkspaceID)
	if err != nil {
		return "", "", nil, err
	}
	var active []string
	for i := range jobs {
		j := &jobs[i]
		if j.Kind != "agent" || j.Archived() {
			continue
		}
		if j.ID == l.AgentID {
			main, row = j.Name, j
			continue
		}
		active = append(active, j.Name)
	}
	if row == nil {
		for i := range jobs {
			if jobs[i].ID == l.AgentID && jobs[i].Kind == "agent" {
				row = &jobs[i]
				break
			}
		}
	}
	slices.Sort(active)
	return pointerText(ws.Name, main, active), main, row, nil
}

// otherAgents returns the active agent names of the link's workspace, except
// the main agent, sorted by name.
func (s *Service) otherAgents(ctx context.Context, l Link) []string {
	jobs, err := s.ws.ListJobs(ctx, l.WorkspaceID)
	if err != nil {
		return nil
	}
	var names []string
	for _, j := range jobs {
		if j.Kind != "agent" || j.Archived() || j.ID == l.AgentID {
			continue
		}
		names = append(names, j.Name)
	}
	slices.Sort(names)
	return names
}

// pointerText renders the fixed pointer text.
func pointerText(ws, main string, others []string) string {
	wsCommand := wsArg(ws)
	agent := main
	if agent == "" {
		agent = "<agent>"
	}
	var agents []string
	if main != "" {
		agents = append(agents, main+" (main)")
	}
	if len(others) > 0 {
		agents = append(agents, others...)
	}
	if len(agents) == 0 {
		agents = []string{"<agent>"}
	}
	recall := `  trebi recall "<words>" -w ` + wsCommand
	show := `  trebi recall show <id>`
	pad := max(len(recall), len(show)) + 6
	var b strings.Builder
	fmt.Fprintf(&b, "Trebi: this folder is linked to the Trebi workspace \"%s\".\n", ws)
	fmt.Fprintf(&b, "Trebi keeps the notes, decisions, and records of its agents: %s.\n", strings.Join(agents, ", "))
	b.WriteString("Do not read them now. Search them only when the user names something\n")
	b.WriteString("that you do not know: a customer, a past fix, a decision, an earlier run.\n")
	for _, row := range []struct{ cmd, note string }{
		{recall, "search all agents of the workspace"},
		{show, "read one hit in full"},
	} {
		b.WriteString(row.cmd)
		b.WriteString(strings.Repeat(" ", pad-len(row.cmd)))
		b.WriteString(row.note)
		b.WriteString("\n")
	}
	b.WriteString("To record a result or a decision:\n")
	fmt.Fprintf(&b, "  trebi note \"<text>\" --kind done -w %s --owner %s\n", wsCommand, agent)
	b.WriteString("To ask an agent to do something later:\n")
	fmt.Fprintf(&b, "  trebi follow-up add %s \"<what>\" --in 7d -w %s\n", agent, wsCommand)
	b.WriteString("The Trebi MCP tools do the same: journal (recall, show, note) and follow_up (add).")
	return b.String()
}

// matchExample builds the example match line for Detail.
func matchExample(main string, others []string, ws string, now time.Time) string {
	if main == "" {
		main = "<agent>"
	}
	at := now.AddDate(0, 0, -5)
	res := journal.HotResult{Terms: []string{"acme", "timeout"}}
	if len(others) > 0 {
		res.Lines = []journal.HotLine{
			{Owner: main, At: at}, {Owner: main, At: at}, {Owner: others[0], At: at},
		}
	} else {
		res.Lines = []journal.HotLine{{Owner: main, At: at}, {Owner: main, At: at}, {Owner: main, At: at}}
	}
	return matchLine(res, ws, now)
}

// fullText renders the full text of the link: the pointer, the memory of the
// main agent, and its newest 10 notes.
func (s *Service) fullText(ctx context.Context, l Link, ws *workspaces.Workspace) (string, error) {
	ptr, mainName, row, err := s.pointer(ctx, l, ws)
	if err != nil {
		return "", err
	}
	mainLabel := cmp.Or(mainName, l.Agent)
	if mainLabel == "" {
		mainLabel = "<agent>"
	}
	var rendered string
	if row != nil {
		def := config.DefaultMemory()
		if c, err := config.Load(); err == nil && c != nil {
			def = c.Defaults.Memory
		}
		opt := job.MemoryConfig{}
		if j, _ := job.ParseFile(row.Path); j != nil {
			opt = j.MemoryOpts
		}
		maxBytes := opt.Resolve(def).MaxBytes
		data, err := os.ReadFile(filepath.Join(filepath.Dir(row.Path), "MEMORY.md"))
		if err != nil {
			data = memory.Skeleton()
		}
		doc, _ := memory.Parse(data)
		rendered = memory.Render(doc)
		if maxBytes > 0 && len(rendered) > maxBytes {
			rendered = cutUTF8(rendered, maxBytes) +
				fmt.Sprintf("\n(cut at %d KB; read it all with trebi agent memory show %s -w %s)",
					(maxBytes+1023)/1024, mainLabel, wsArg(ws.Name))
		}
	} else {
		rendered = memory.Render(nil)
	}
	var b strings.Builder
	b.WriteString(ptr)
	b.WriteString("\n\n# Memory of " + mainLabel + "\n")
	b.WriteString(strings.TrimRight(rendered, "\n"))
	b.WriteString("\n\n# Newest notes")
	if s.jr != nil {
		notes, err := s.jr.Recent(ctx, l.AgentID, journal.ReadScope{}, 10)
		if err != nil {
			return "", err
		}
		used := 0
		for _, n := range notes {
			line := "\n" + journal.NoteLine(n)
			if used+len(line) > fullNotesMax {
				break
			}
			used += len(line)
			b.WriteString(line)
		}
	}
	return b.String(), nil
}

// match runs the journal word match of one message.
func (s *Service) match(ctx context.Context, l Link, ws *workspaces.Workspace, message string) (line, skipped string) {
	if s.jr == nil {
		return "", "error"
	}
	now := time.Now()
	tctx, cancel := context.WithTimeout(ctx, matchTimeout)
	defer cancel()
	if err := tctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "", "timeout"
		}
		return "", "error"
	}
	cfg := journal.HotConfig{
		Window: matchWindow, MaxLines: matchLines,
		NoteRunes: s.relConfig.NoteRunes, RareRatio: s.relConfig.RareRatio, RareMinDocs: s.relConfig.RareMinDocs,
		CommonRatio: s.relConfig.CommonRatio, MinNormal: s.relConfig.MinNormal, MaxTerms: s.relConfig.MaxTerms,
	}
	res, err := s.jr.Hot(tctx, journal.HotQuery{
		WorkspaceID: l.WorkspaceID, Scope: journal.ReadScope{}, Text: message,
		Now: now, Config: cfg, CountOnly: true,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(tctx.Err(), context.DeadlineExceeded) {
			return "", "timeout"
		}
		return "", "error"
	}
	if len(res.Lines) == 0 {
		return "", ""
	}
	return matchLine(res, ws.Name, now), ""
}

// matchLine renders the count line and the recall command of a match.
func matchLine(res journal.HotResult, ws string, now time.Time) string {
	var words []string
	for _, t := range res.Terms {
		if len(words) == 4 {
			break
		}
		words = append(words, t)
	}
	phrase := strings.Join(words, " ")
	counts := map[string]int{}
	for _, l := range res.Lines {
		counts[l.Owner]++
	}
	type ownerCount struct {
		name  string
		count int
	}
	owners := make([]ownerCount, 0, len(counts))
	for name, n := range counts {
		owners = append(owners, ownerCount{name: name, count: n})
	}
	slices.SortFunc(owners, func(a, b ownerCount) int {
		if c := cmp.Compare(b.count, a.count); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	var parts []string
	for i, o := range owners {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("%d others", len(owners)-3))
			break
		}
		parts = append(parts, fmt.Sprintf("%s %d", o.name, o.count))
	}
	n := len(res.Lines)
	var verb string
	switch {
	case n >= matchLines:
		verb = fmt.Sprintf("%d+ notes match", matchLines)
	case n == 1:
		verb = "1 note matches"
	default:
		verb = fmt.Sprintf("%d notes match", n)
	}
	newest := res.Lines[0].At
	for _, l := range res.Lines[1:] {
		if l.At.After(newest) {
			newest = l.At
		}
	}
	date := newest.Local().Format("Jan 2")
	if newest.Local().Year() != now.Local().Year() {
		date = newest.Local().Format("Jan 2, 2006")
	}
	first := fmt.Sprintf("Trebi: %s \"%s\" (%s), newest %s.", verb, phrase, strings.Join(parts, ", "), date)
	return first + "\nSearch them: trebi recall \"" + phrase + "\" -w " + wsArg(ws)
}

func wsArg(ws string) string {
	if strings.Contains(ws, " ") {
		return `"` + ws + `"`
	}
	return ws
}

func tokenCount(s string) int { return (len(s) + 3) / 4 }

func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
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

// decorate fills the agent name and state, with one ListJobs call per workspace,
// and the count of sessions in the last 7 days.
func (s *Service) decorate(ctx context.Context, list []Link) error {
	since := time.Now().UTC().Add(-7 * 24 * time.Hour).Format(time.RFC3339Nano)
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT folder_id, COUNT(*) FROM folder_sessions WHERE at >= ? GROUP BY folder_id`, since)
	if err != nil {
		return fmt.Errorf("count folder sessions: %w", err)
	}
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			_ = rows.Close()
			return fmt.Errorf("count folder sessions: %w", err)
		}
		counts[id] = n
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("count folder sessions: %w", err)
	}
	_ = rows.Close()
	for i := range list {
		list[i].Sessions7d = counts[list[i].ID]
	}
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
