package toolbed

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/agent-toolbed/sessionlog"
	"github.com/trebi-ai/agent-wire/shellcmd"

	"github.com/trebi-ai/trebi/internal/alerts"
)

// FromRuns reads the commands of past runs in place of the session logs.
const FromRuns = "runs"

// seedSince is how far back the seed of the first start reads runs.
const seedSince = 30 * 24 * time.Hour

// ImportOpts configures an import. From names where to read: "runs", or the
// labels of the session logs (claude, codex, shell). Empty is the logs.
type ImportOpts struct {
	From      []string `json:"from,omitempty"`
	UsedSince string   `json:"used_since,omitempty"`
	Select    []string `json:"select,omitempty"`
	DryRun    bool     `json:"dry_run,omitempty"`
}

// ImportResult is the candidates of an import and the tools that it added.
type ImportResult struct {
	Candidates []ImportCandidate `json:"candidates"`
	Added      []string          `json:"added"`
}

// ImportCandidate is one tool that runs or sessions used. Projects are the
// workspaces (runs) or the projects (session logs) that used it.
type ImportCandidate struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Version  string   `json:"version,omitempty"`
	Source   string   `json:"source,omitempty"`
	Sessions int      `json:"sessions"`
	Projects []string `json:"projects"`
}

// groupRuns is the group of a candidate from past runs.
const groupRuns = "runs"

// Import adds the tools that past runs or agent sessions used to the Trebi
// layer. It never installs.
func (s *Service) Import(ctx context.Context, o ImportOpts) (ImportResult, error) {
	defer s.views.clear()
	since, err := parseSince(o.UsedSince)
	if err != nil {
		return ImportResult{}, err
	}
	if err := s.layerOn(); err != nil {
		return ImportResult{}, err
	}
	if slices.Contains(o.From, FromRuns) {
		return s.importRuns(ctx, since, o)
	}
	return s.importLogs(ctx, since, o)
}

// parseSince reads "30d" or a Go duration. Empty is 30 days.
func parseSince(v string) (time.Duration, error) {
	if v == "" {
		return seedSince, nil
	}
	if d, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%w: used_since %q", ErrInvalid, v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: used_since %q", ErrInvalid, v)
	}
	return d, nil
}

// commandUse is the runs and workspaces that ran one command.
type commandUse struct{ runs, workspaces map[string]bool }

// runUse is one tool that past runs used.
type runUse struct {
	cand       ImportCandidate
	workspaces []string
}

// Seed runs once: it finds the tools that past runs used and asks to add
// them to the needs of their workspaces.
func (s *Service) Seed(ctx context.Context) error {
	if s.alerts == nil || s.seedDone(ctx) {
		return nil
	}
	open, err := s.foundItems(ctx)
	if err != nil || len(open) > 0 {
		return err
	}
	uses, err := s.runTools(ctx, seedSince)
	if err != nil {
		return err
	}
	if len(uses) == 0 {
		return s.markSeeded()
	}
	names := make([]string, 0, len(uses))
	lines := make([]string, 0, len(uses))
	for _, u := range uses {
		names = append(names, u.cand.Name)
		lines = append(lines, s.foundLine(ctx, u))
	}
	// The inbox folds new lines, so "; " splits the tools.
	s.raise(ctx, alerts.RaiseOpts{Kind: alerts.KindToolsFound, Subject: alerts.ToolsFoundSubject + strconv.Itoa(len(uses)),
		Body: strings.Join(lines, "; "), Tools: names})
	return nil
}

// foundLine is one tool of the tools_found item: the name, the version, the
// run count, and the workspace names.
func (s *Service) foundLine(ctx context.Context, u runUse) string {
	line := strings.TrimSpace(u.cand.Name + " " + u.cand.Version)
	runs := strconv.Itoa(u.cand.Sessions) + " runs"
	if u.cand.Sessions == 1 {
		runs = "1 run"
	}
	line += " · " + runs
	ws := make([]string, 0, len(u.workspaces))
	for _, id := range u.workspaces {
		name := id
		if s.ws != nil {
			if w, err := s.ws.Get(ctx, id); err == nil && w.Name != "" {
				name = w.Name
			}
		}
		ws = append(ws, name)
	}
	if len(ws) > 0 {
		line += " · " + strings.Join(ws, ", ")
	}
	return line
}

// execScript gives the shell text of an exec tool input: a JSON object
// with "command", an argv, or the raw text.
func execScript(input string) string {
	var obj struct {
		Command json.RawMessage `json:"command"`
		Cmd     json.RawMessage `json:"cmd"`
	}
	if json.Unmarshal([]byte(input), &obj) == nil {
		raw := obj.Command
		if len(raw) == 0 {
			raw = obj.Cmd
		}
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return str
		}
		var argv []string
		if json.Unmarshal(raw, &argv) == nil {
			return argvScript(argv)
		}
	}
	var argv []string
	if json.Unmarshal([]byte(input), &argv) == nil {
		return argvScript(argv)
	}
	return input
}

// argvScript gives the script of `sh -c <script>`, else the argv joined.
func argvScript(argv []string) string {
	if n := len(argv); n >= 3 && strings.HasPrefix(argv[n-2], "-") && strings.Contains(argv[n-2], "c") {
		return argv[n-1]
	}
	return strings.Join(argv, " ")
}

// runTools maps the exec commands of the runs since then to the packages of
// this machine. A declared tool is not a candidate.
func (s *Service) runTools(ctx context.Context, since time.Duration) ([]runUse, error) {
	uses, err := s.runCommands(ctx, since)
	if err != nil || len(uses) == 0 {
		return nil, err
	}
	b, err := s.openBed(ctx, "", nil, "")
	if err != nil {
		return nil, err
	}
	cmds := make([]string, 0, len(uses))
	for c := range uses {
		cmds = append(cmds, c)
	}
	slices.Sort(cmds)
	owners, err := b.Owners(ctx, nil, cmds)
	if err != nil {
		return nil, err
	}
	byName := map[string]*runUse{}
	var order []string
	for _, c := range cmds {
		pkgs := owners[c]
		if len(pkgs) == 0 {
			continue
		}
		p := pkgs[0]
		if _, ok := b.Lookup(p.Name); ok {
			continue
		}
		ru := byName[p.Name]
		if ru == nil {
			ru = &runUse{cand: ImportCandidate{Name: p.Name, Group: groupRuns, Version: p.Version, Source: p.Source, Projects: []string{}}}
			byName[p.Name] = ru
			order = append(order, p.Name)
		}
		ru.cand.Sessions = max(ru.cand.Sessions, len(uses[c].runs))
		for ws := range uses[c].workspaces {
			if ws != "" && !slices.Contains(ru.workspaces, ws) {
				ru.workspaces = append(ru.workspaces, ws)
			}
		}
	}
	out := make([]runUse, 0, len(order))
	for _, n := range order {
		ru := byName[n]
		slices.Sort(ru.workspaces)
		ru.cand.Projects = append(ru.cand.Projects, ru.workspaces...)
		out = append(out, *ru)
	}
	return out, nil
}

// layerAdder adds an imported tool to the Trebi layer, with no install.
type layerAdder struct{ s *Service }

func (a layerAdder) Add(_ context.Context, name string, o atb.AddOptions) (atb.Change, error) {
	ch := atb.Change{File: a.s.layerPath()}
	if o.DryRun {
		return ch, nil
	}
	err := a.s.editLayer(func(c *atb.Config) (bool, error) {
		ok, err := c.Add(name, atb.ToolSpec{From: o.From, State: o.State})
		ch.Changed = ok
		return ok, err
	})
	return ch, err
}

func (s *Service) importRuns(ctx context.Context, since time.Duration, o ImportOpts) (ImportResult, error) {
	uses, err := s.runTools(ctx, since)
	if err != nil {
		return ImportResult{}, err
	}
	out := ImportResult{Candidates: []ImportCandidate{}, Added: []string{}}
	for _, u := range uses {
		out.Candidates = append(out.Candidates, u.cand)
	}
	if o.DryRun {
		return out, nil
	}
	for _, u := range uses {
		if len(o.Select) > 0 && !slices.Contains(o.Select, u.cand.Name) {
			continue
		}
		if err := s.editLayer(func(c *atb.Config) (bool, error) { return c.Add(u.cand.Name, atb.ToolSpec{}) }); err != nil {
			return out, err
		}
		for _, ws := range u.workspaces {
			if _, err := s.AddNeed(ctx, ws, u.cand.Name); err != nil {
				s.log.Warn("tool import need", "workspace", ws, "tool", u.cand.Name, "err", err)
			}
		}
		out.Added = append(out.Added, u.cand.Name)
	}
	s.closeFound(ctx, "imported")
	if err := s.markSeeded(); err != nil {
		s.log.Warn("tools seed flag", "err", err)
	}
	s.emit(ctx, "tool.updated", "tool", "")
	return out, nil
}

func (s *Service) importLogs(ctx context.Context, since time.Duration, o ImportOpts) (ImportResult, error) {
	b, err := s.openBed(ctx, "", nil, "")
	if err != nil {
		return ImportResult{}, err
	}
	bed, ok := b.(*atb.Bed)
	if !ok {
		return ImportResult{}, fmt.Errorf("%w: the import of session logs needs the library bed", ErrInvalid)
	}
	userHome, _ := os.UserHomeDir()
	im := atb.NewImporter(atb.ImporterDeps{
		Owners: bed, Sources: bed, Adder: layerAdder{s}, Declared: bed,
		Projects: atb.NewProjectResolver(userHome, []string{os.TempDir()}), UserHome: userHome,
		LogEnv: sessionlog.Env{ClaudeConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"), CodexHome: os.Getenv("CODEX_HOME"), HistFile: os.Getenv("HISTFILE")},
		Logger: s.log,
	})
	plan, err := im.Plan(ctx, atb.ImportSpec{Since: s.now().Add(-since), UsedBy: o.From})
	if err != nil {
		return ImportResult{}, mapInvalid(err)
	}
	out := ImportResult{Candidates: []ImportCandidate{}, Added: []string{}}
	for _, c := range plan.Candidates {
		ic := ImportCandidate{Name: c.Name, Group: string(c.Group), Version: c.Version, Source: c.Source, Sessions: c.Sessions, Projects: []string{}}
		for _, p := range c.Projects {
			ic.Projects = append(ic.Projects, p.Name)
		}
		out.Candidates = append(out.Candidates, ic)
	}
	sel := plan.Defaults()
	if len(o.Select) > 0 {
		if sel, err = plan.Select(o.Select); err != nil {
			return ImportResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	res, err := im.Apply(ctx, plan, sel, o.DryRun)
	if err != nil {
		return ImportResult{}, err
	}
	if !o.DryRun {
		out.Added = append(out.Added, res.Tools...)
		s.emit(ctx, "tool.updated", "tool", "")
	}
	return out, nil
}

// seededFlag marks the end of the seed in system_flags.
const seededFlag = "toolbed.seeded"

func (s *Service) markSeeded() error {
	s.seeded.Store(true)
	return s.st.SetFlag(seededFlag, "1")
}

// seedDone reports whether the seed ended: the flag, or a tools_found item
// that a person closed.
func (s *Service) seedDone(ctx context.Context) bool {
	if s.seeded.Load() {
		return true
	}
	if _, ok, err := s.st.GetFlag(seededFlag); err == nil && ok {
		s.seeded.Store(true)
		return true
	}
	var n int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE alert_kind = ? AND done_at IS NOT NULL`,
		string(alerts.KindToolsFound)).Scan(&n); err != nil || n == 0 {
		return false
	}
	if err := s.markSeeded(); err != nil {
		s.log.Warn("tools seed flag", "err", err)
	}
	return true
}

// foundItems gives the subjects of the open tools_found items.
func (s *Service) foundItems(ctx context.Context) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT subject FROM inbox_items WHERE alert_kind = ? AND done_at IS NULL`,
		string(alerts.KindToolsFound))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			return nil, err
		}
		out = append(out, subject)
	}
	return out, rows.Err()
}

func (s *Service) closeFound(ctx context.Context, how string) {
	open, err := s.foundItems(ctx)
	if err != nil {
		s.log.Warn("tools found", "err", err)
	}
	for _, subject := range open {
		s.resolve(ctx, subject, how)
	}
}

// runCommands gives the bare commands that the exec steps of the runs since
// then ran.
func (s *Service) runCommands(ctx context.Context, since time.Duration) (map[string]*commandUse, error) {
	from := s.now().Add(-since).UTC().Format(time.RFC3339Nano)
	rows, err := s.st.DB().QueryContext(ctx, `SELECT e.run_id, r.workspace_id, e.detail_json FROM run_events e
		JOIN runs r ON r.id = e.run_id WHERE e.kind = 'tool' AND e.at >= ?`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	uses := map[string]*commandUse{}
	for rows.Next() {
		var runID, wsID string
		var detailJSON []byte
		if err := rows.Scan(&runID, &wsID, &detailJSON); err != nil {
			return nil, err
		}
		var d map[string]string
		if json.Unmarshal(detailJSON, &d) != nil || d["kind"] != "exec" {
			continue
		}
		for _, u := range shellcmd.Script(execScript(d["input"])).Uses("") {
			if u.Path != "" {
				continue
			}
			x := uses[u.Name]
			if x == nil {
				x = &commandUse{runs: map[string]bool{}, workspaces: map[string]bool{}}
				uses[u.Name] = x
			}
			x.runs[runID] = true
			x.workspaces[wsID] = true
		}
	}
	return uses, rows.Err()
}
