package toolbed

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/agent-toolbed/manager"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestMain(m *testing.M) { hometest.Main(m) }

// fakeBed is a bed with fixed answers. It records the options of each open,
// the tools of each sync, and the commands of each owners call.
type fakeBed struct {
	steps      []atb.Step
	sync       func(tools []string) []atb.Result
	rows       []atb.Row
	mismatches []atb.Mismatch
	hint       atb.Hint
	declared   map[string][]atb.LayerName
	specs      map[string]atb.ToolSpec
	logins     *fakeLogins
	owners     map[string][]manager.Package
	ownersErr  error
	skillRows  []atb.SkillRow
	layerTools map[string][]string
	servers    []atb.MCPServer
	which      map[string]atb.WhichMCP
	set        atb.Set
	view       string
	// facts is nil when the bed gives the facts of an empty home. openErr
	// makes each open fail.
	facts   *tbh.Facts
	openErr error

	opens     []atb.Options
	plans     [][]string
	syncs     [][]string
	pinned    []string
	ownerAsks [][]string
	lists     [][]string
}

func (f *fakeBed) Lookup(name string) (atb.Declared, bool) {
	l, ok := f.declared[name]
	// The first layer that names the tool wins, as in the library.
	d := atb.Declared{Name: name, Layers: l, Spec: f.specs[name]}
	if len(l) > 0 {
		d.Layer = l[0]
	}
	return d, ok
}

func (f *fakeBed) Set() atb.Set { return f.set }

func (f *fakeBed) Exact(_ context.Context, e atb.Exact, _ atb.ExactOptions) (atb.ExactCopy, error) {
	return atb.ExactCopy{Name: e.Name, Version: e.Version, Path: "/fake/" + e.Name}, nil
}

func (f *fakeBed) Logins() LoginBed {
	if f.logins == nil {
		return nil
	}
	return f.logins
}

type fakeLogins struct {
	statuses  []atb.MCPStatus
	env       map[string]string
	deleted   []string
	loggedOut []string
	err       error
}

func (l *fakeLogins) MCPStatus(context.Context, []string) ([]atb.MCPStatus, error) {
	return l.statuses, nil
}

func (l *fakeLogins) Login(context.Context, atb.LoginOptions) ([]atb.LoginResult, error) {
	return nil, nil
}

func (l *fakeLogins) Logout(_ context.Context, tool string) error {
	l.loggedOut = append(l.loggedOut, tool)
	return l.err
}

func (l *fakeLogins) SetEnv(_ context.Context, tool, name, value string) error {
	if l.err != nil {
		return l.err
	}
	if l.env == nil {
		l.env = map[string]string{}
	}
	l.env[tool+"/"+name] = value
	return nil
}

func (l *fakeLogins) DeleteEnv(_ context.Context, tool, name string) error {
	if l.err != nil {
		return l.err
	}
	l.deleted = append(l.deleted, tool+"/"+name)
	return nil
}

func (f *fakeBed) List(_ context.Context, o atb.ListOptions) ([]atb.Row, error) {
	f.lists = append(f.lists, o.Tools)
	return f.rows, nil
}

func (f *fakeBed) Plan(_ context.Context, o atb.SyncOptions) (atb.Plan, error) {
	f.plans = append(f.plans, o.Tools)
	var out []atb.Step
	for _, s := range f.steps {
		if len(o.Tools) == 0 || slices.Contains(o.Tools, s.Tool) {
			out = append(out, s)
		}
	}
	return atb.Plan{Steps: out}, nil
}

func (f *fakeBed) Sync(_ context.Context, o atb.SyncOptions) (atb.SyncReport, error) {
	f.syncs = append(f.syncs, o.Tools)
	if f.sync != nil {
		return atb.SyncReport{Results: f.sync(o.Tools)}, nil
	}
	var out []atb.Result
	for _, t := range o.Tools {
		out = append(out, atb.Result{Step: atb.Step{Tool: t, Action: atb.ActionUseCopy}})
	}
	return atb.SyncReport{Results: out}, nil
}

func (f *fakeBed) Hint(context.Context, string) (atb.Hint, error) { return f.hint, nil }

func (f *fakeBed) Mismatches(context.Context) ([]atb.Mismatch, error) {
	return slices.Clone(f.mismatches), nil
}

func (f *fakeBed) Pin(_ context.Context, tool string, _ atb.PinOptions) (atb.PinResult, error) {
	f.pinned = append(f.pinned, tool)
	f.mismatches = slices.DeleteFunc(f.mismatches, func(m atb.Mismatch) bool { return m.Tool == tool })
	return atb.PinResult{Tool: tool}, nil
}

func (f *fakeBed) Doctor(context.Context, atb.DoctorOptions) (atb.Report, error) {
	return atb.Report{}, nil
}

func (f *fakeBed) View(_ context.Context, needs []string) (string, error) {
	if f.view != "" {
		return f.view, nil
	}
	return "/views/" + strings.Join(needs, "-"), nil
}

func (f *fakeBed) PruneViews(time.Duration, time.Time) ([]string, error) { return nil, nil }

func (f *fakeBed) SkillList(context.Context, atb.SkillListOptions) ([]atb.SkillRow, error) {
	return f.skillRows, nil
}

func (f *fakeBed) LayerTools(path string) []string { return f.layerTools[path] }

func (f *fakeBed) SkillsFor(context.Context, []string) ([]atb.SkillRow, error) {
	return f.skillRows, nil
}

func (f *fakeBed) MCPServers(context.Context, atb.MCPServersOptions) ([]atb.MCPServer, error) {
	return f.servers, nil
}

func (f *fakeBed) WhichMCP(_ context.Context, name string) (atb.WhichMCP, error) {
	if w, ok := f.which[name]; ok {
		return w, nil
	}
	return atb.WhichMCP{}, atb.ErrNotFound
}

func (f *fakeBed) FoundMCP(context.Context) ([]tbh.FoundMCP, error) { return nil, nil }

func (f *fakeBed) Facts() tbh.Facts {
	if f.facts != nil {
		return *f.facts
	}
	return tbh.NewFacts("", "", nil)
}

// Managers gives the fake managers of the fixture; most fixtures have none.
func (f *fakeBed) Managers(context.Context) ([]*manager.Manager, error) { return nil, nil }

func (f *fakeBed) Owners(_ context.Context, _, commands []string) (map[string][]manager.Package, error) {
	f.ownerAsks = append(f.ownerAsks, commands)
	if f.ownersErr != nil {
		return nil, f.ownersErr
	}
	out := map[string][]manager.Package{}
	for _, c := range commands {
		if p, ok := f.owners[c]; ok {
			out[c] = p
		}
	}
	return out, nil
}

func (f *fakeBed) open(_ context.Context, o atb.Options) (Bed, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	f.opens = append(f.opens, o)
	return f, nil
}

type fakeWorkspaces map[string]string

func (w fakeWorkspaces) Get(_ context.Context, id string) (*workspaces.Workspace, error) {
	p, ok := w[id]
	if !ok {
		return nil, workspaces.ErrNotFound
	}
	return &workspaces.Workspace{ID: id, Path: p}, nil
}

func (w fakeWorkspaces) List(context.Context) ([]workspaces.Workspace, error) {
	var out []workspaces.Workspace
	for id, p := range w {
		out = append(out, workspaces.Workspace{ID: id, Path: p})
	}
	slices.SortFunc(out, func(a, b workspaces.Workspace) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

type fakeRuns struct {
	run       runs.Run
	unparked  []runs.EndReason
	delivered []string
}

func (r *fakeRuns) Get(_ context.Context, id string) (*runs.Run, error) {
	run := r.run
	run.ID = id
	return &run, nil
}

func (r *fakeRuns) Unpark(_ context.Context, _ string, end runs.EndReason) error {
	r.unparked = append(r.unparked, end)
	return nil
}

func (r *fakeRuns) Deliver(_ context.Context, runID string, _ ...runs.ParkDelivery) (runs.DeliverResult, error) {
	r.delivered = append(r.delivered, runID)
	return runs.DeliverResult{}, nil
}

type fixture struct {
	svc  *Service
	bed  *fakeBed
	st   *store.Store
	runs *fakeRuns
	ws   fakeWorkspaces
}

func TestResolveToolsUnionNeeds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	wsFile := filepath.Join(f.ws["ws1"], atb.RepoFileName)
	writeFile(t, wsFile, "needs: [jq]\n")
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, atb.RepoFileName), "needs: [rg, jq]\n")
	runDir := filepath.Join(repo, "src")
	if err := os.Mkdir(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.bed.steps = []atb.Step{{Tool: "jq", Action: atb.ActionUseCopy}, {Tool: "rg", Action: atb.ActionInstall}}

	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", WorkingDir: runDir, JobID: "jb_1"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Needs, []string{"jq", "rg"}) {
		t.Fatalf("needs = %v", v.Needs)
	}
	if !v.Strict || v.Dir != "/views/jq-rg" || v.Floor != Floor || v.SelfDir != home.SelfBinDir() || v.BinDir != "" {
		t.Fatalf("view = %+v", v)
	}
	if v.Env[atb.EnvReadOnly] != "1" || v.Env[atb.EnvHome] != f.svc.Home() {
		t.Fatalf("env = %v", v.Env)
	}
	if o := f.bed.opens[0]; !slices.Equal(o.Needs, []string{wsFile}) || o.WorkDir != runDir {
		t.Fatalf("open = needs %v workdir %s", o.Needs, o.WorkDir)
	}
	if got := f.bed.syncs[0]; !slices.Equal(got, []string{"jq", "rg"}) {
		t.Fatalf("sync = %v", got)
	}
}

func TestResolveToolsNeedsAdmin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [ffmpeg]\n")
	f.bed.steps = []atb.Step{{Tool: "ffmpeg", Action: atb.ActionNeedsRoot, Argv: []string{"sudo", "apt-get", "install", "ffmpeg"}}}
	n := runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobID: "jb_1", JobName: "media/cut"}

	for range 2 {
		_, err := f.svc.ResolveTools(t.Context(), n)
		var te *runs.ToolsMissingError
		if !errors.As(err, &te) || !errors.Is(err, runs.ErrToolsMissing) {
			t.Fatalf("err = %v", err)
		}
		if te.Tools[0] != (runs.MissingTool{Name: "ffmpeg", Case: alerts.ToolAskNeedsAdmin, Command: "sudo apt-get install ffmpeg"}) {
			t.Fatalf("missing = %+v", te.Tools)
		}
	}
	asks, err := f.svc.asks(t.Context(), `WHERE status = ?`, AskOpen)
	if err != nil || len(asks) != 1 || asks[0].Case != alerts.ToolAskNeedsAdmin || asks[0].InboxID == "" {
		t.Fatalf("asks = %+v err %v", asks, err)
	}
	if n := f.items(t, alerts.KindToolNeeded, true); n != 1 {
		t.Fatalf("items = %d", n)
	}
	if len(f.bed.syncs) != 0 {
		t.Fatalf("sync ran: %v", f.bed.syncs)
	}
}

func TestResolveToolsMismatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [himalaya]\n")
	f.bed.steps = []atb.Step{{Tool: "himalaya", Action: atb.ActionUseCopy}}
	f.bed.mismatches = []atb.Mismatch{{Tool: "himalaya", Locked: "1.2.0", Local: "3.0.0"}, {Tool: "gh", Locked: "2.0.0", Local: "2.9.0"}}

	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []runs.ToolMismatch{{Tool: "himalaya", Here: "3.0.0", Lock: "1.2.0"}}
	if !slices.Equal(v.Mismatches, want) {
		t.Fatalf("mismatches = %+v", v.Mismatches)
	}
}

func (f *fixture) items(t *testing.T, kind alerts.Kind, open bool) int {
	t.Helper()
	q := `SELECT COUNT(*) FROM inbox_items WHERE alert_kind = ? AND done_at IS NOT NULL`
	if open {
		q = `SELECT COUNT(*) FROM inbox_items WHERE alert_kind = ? AND done_at IS NULL`
	}
	var n int
	if err := f.st.DB().QueryRow(q, string(kind)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestResolveToolsAppend(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.opts.Strict = false
	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.svc.Home(), "bin")
	if v.Strict || v.Floor != "/usr/bin" || v.Dir != "" || v.BinDir != bin || v.SelfDir != home.SelfBinDir() || len(f.bed.opens) != 0 {
		t.Fatalf("view = %+v opens %d", v, len(f.bed.opens))
	}
	// A stub in <toolbed home>/bin installs its tool, so append mode is not read-only.
	if _, ok := v.Env[atb.EnvReadOnly]; ok || v.Env[atb.EnvHome] != f.svc.Home() {
		t.Fatalf("env = %v", v.Env)
	}

	// A tool that needs an admin does not stop the launch and opens no ask.
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [ffmpeg, jq]\n")
	f.bed.steps = []atb.Step{{Tool: "ffmpeg", Action: atb.ActionNeedsRoot, Argv: []string{"sudo", "apt-get", "install", "ffmpeg"}}}
	v, err = f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Dir != "/views/ffmpeg-jq" || !slices.Equal(v.Needs, []string{"ffmpeg", "jq"}) {
		t.Fatalf("view = %+v", v)
	}
	if asks, err := f.svc.asks(t.Context(), `WHERE status = ?`, AskOpen); err != nil || len(asks) != 0 {
		t.Fatalf("asks = %+v err %v", asks, err)
	}
	if len(f.bed.syncs) != 0 {
		t.Fatalf("sync ran: %v", f.bed.syncs)
	}
}

func TestAddWritesTrebiLayerAndNeed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.rows = []atb.Row{{Name: "ffmpeg", Version: "8.1.1", Path: "/opt/homebrew/bin/ffmpeg", Layer: atb.LayerProduct, Status: atb.StatusPresent}}

	tool, err := f.svc.Add(t.Context(), AddOpts{Name: "ffmpeg", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	if tool.State != StateReady || tool.Layer != "trebi" || !slices.Equal(tool.UsedBy, []string{"ws1"}) {
		t.Fatalf("tool = %+v", tool)
	}
	if !strings.Contains(readFile(t, f.svc.layerPath()), "ffmpeg") {
		t.Fatal("the Trebi layer has no ffmpeg")
	}
	rf, err := atb.LoadRepoFile(filepath.Join(f.ws["ws1"], atb.RepoFileName))
	if err != nil || !slices.Equal(rf.Needs, []string{"ffmpeg"}) {
		t.Fatalf("needs = %v err %v", rf.Needs, err)
	}
	if got := f.bed.syncs[len(f.bed.syncs)-1]; !slices.Equal(got, []string{"ffmpeg"}) {
		t.Fatalf("sync = %v", got)
	}
}

func TestAddKeepsUserLayer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.declared = map[string][]atb.LayerName{"jq": {atb.LayerYours}}
	f.bed.rows = []atb.Row{{Name: "jq", Layer: atb.LayerYours, Status: atb.StatusPresent}}
	if _, err := f.svc.Add(t.Context(), AddOpts{Name: "jq"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.svc.layerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the Trebi layer was written: %v", err)
	}
}

func TestAddLayerOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, atb.NewHome(f.svc.Home()).Config(), "version: 1\nlayers: [yours]\n")
	if _, err := f.svc.Add(t.Context(), AddOpts{Name: "ffmpeg"}); !errors.Is(err, ErrLayerOff) {
		t.Fatalf("err = %v", err)
	}
}

func TestRemoveInUse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, f.svc.layerPath(), "version: 1\ntools:\n  ffmpeg:\n")
	writeFile(t, filepath.Join(f.ws["ws1"], atb.RepoFileName), "needs: [ffmpeg]\n")

	err := f.svc.Remove(t.Context(), "ffmpeg")
	var inUse *InUseError
	if !errors.As(err, &inUse) || !errors.Is(err, ErrInUse) || !slices.Equal(inUse.Workspaces, []string{"ws1"}) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.svc.RemoveNeed(t.Context(), "ws1", "ffmpeg"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Remove(t.Context(), "ffmpeg"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Remove(t.Context(), "ffmpeg"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove = %v", err)
	}
}

func TestNeedsFileKeepsComments(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := filepath.Join(f.ws["ws1"], atb.RepoFileName)
	writeFile(t, path, "# media tools\nneeds:\n  - jq # json\n")
	got, err := f.svc.AddNeed(t.Context(), "ws1", "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Needs, []string{"jq", "ffmpeg"}) {
		t.Fatalf("needs = %v", got.Needs)
	}
	text := readFile(t, path)
	if !strings.Contains(text, "# media tools") || !strings.Contains(text, "# json") {
		t.Fatalf("comments lost:\n%s", text)
	}
	if _, err := f.svc.Needs(t.Context(), "nope"); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("unknown workspace = %v", err)
	}
}

func TestSetHooksHarnessOnly(t *testing.T) {
	t.Parallel()
	claude, codex := &fakeHook{name: "claude", state: tbh.HookMissing}, &fakeHook{name: "codex", state: tbh.HookMissing}
	f := newFixture(t, claude, codex)
	h, err := f.svc.SetHooks(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if claude.adds != 1 || codex.adds != 1 || h.State != HooksOn {
		t.Fatalf("adds = %d %d, state %s", claude.adds, codex.adds, h.State)
	}
	if !strings.HasSuffix(h.ShellCommand, "toolbed hook add --shell zsh") {
		t.Fatalf("shell command = %q", h.ShellCommand)
	}
	codex.state = tbh.HookUntested
	h, err = f.svc.SetHooks(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if h.State != HooksOff || h.Harnesses[1].State != HooksUnavailable {
		t.Fatalf("hooks = %+v", h)
	}
}

func TestHooksThroughLibrary(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	writeFile(t, filepath.Join(userHome, ".claude", "settings.json"), "{}\n")
	writeFile(t, filepath.Join(userHome, ".codex", "config.toml"), "")
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, Options{Home: filepath.Join(t.TempDir(), "toolbed"), Path: "/usr/bin"})

	h, err := svc.SetHooks(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if h.State != HooksOn || h.Harnesses[0].State != HooksOn {
		t.Fatalf("hooks on = %+v", h)
	}
	if got := readFile(t, filepath.Join(userHome, ".claude", "settings.json")); !strings.Contains(got, "toolbed-hook=") {
		t.Fatalf("Claude settings have no hook:\n%s", got)
	}
	h, err = svc.SetHooks(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if h.State != HooksOff {
		t.Fatalf("hooks off = %+v", h)
	}
	if got := readFile(t, filepath.Join(userHome, ".claude", "settings.json")); strings.Contains(got, "toolbed-hook=") {
		t.Fatalf("Claude settings still have the hook:\n%s", got)
	}
}

func TestResolveToolsEnv(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Env["TOOLBED_HOME"] != f.svc.Home() || v.Env["TOOLBED_READ_ONLY"] != "1" {
		t.Fatalf("strict env = %v", v.Env)
	}
	f.svc.opts.Strict = false
	v, err = f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Env["TOOLBED_HOME"] != f.svc.Home() {
		t.Fatalf("append env = %v", v.Env)
	}
	if _, ok := v.Env["TOOLBED_READ_ONLY"]; ok {
		t.Fatalf("append env is read-only: %v", v.Env)
	}
}

func TestCheckOneItemPerChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	writeFile(t, f.svc.layerPath(), "version: 1\ntools:\n  himalaya:\n")
	f.bed.rows = []atb.Row{{Name: "himalaya", Status: atb.StatusPresent}}
	f.bed.mismatches = []atb.Mismatch{{Tool: "himalaya", Locked: "1.2.0", Local: "3.0.0"}, {Tool: "other", Locked: "1", Local: "2"}}
	for range 2 {
		if err := f.svc.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.items(t, alerts.KindToolChanged, true); n != 1 {
		t.Fatalf("open items = %d", n)
	}
	f.bed.mismatches[0].Local = "3.1.0"
	if err := f.svc.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if open, done := f.items(t, alerts.KindToolChanged, true), f.items(t, alerts.KindToolChanged, false); open != 1 || done != 1 {
		t.Fatalf("items open %d done %d", open, done)
	}
	if _, err := f.svc.Pin(t.Context(), "himalaya", false); err != nil {
		t.Fatal(err)
	}
	if n := f.items(t, alerts.KindToolChanged, true); n != 0 {
		t.Fatalf("open items after pin = %d", n)
	}
	if err := f.svc.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.items(t, alerts.KindToolChanged, true); n != 0 {
		t.Fatalf("open items after a check = %d", n)
	}
}

func TestEnsureLinks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	exe := filepath.Join(t.TempDir(), "trebi")
	writeFile(t, exe, "bin")
	selfBin := home.SelfBinDir()
	own := filepath.Join(atb.NewHome(f.svc.Home()).Bin(), atb.SelfCommand)
	old := filepath.Join(selfBin, "agent-toolbed")
	_ = os.Remove(old) // another parallel test can leave a file
	if err := f.svc.EnsureLinks(t.Context(), exe); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(selfBin, "trebi"), filepath.Join(selfBin, atb.SelfCommand), own} {
		if got, err := os.Readlink(p); err != nil || got != exe {
			t.Fatalf("%s -> %q, %v", p, got, err)
		}
	}
	// A regular file at <toolbed home>/bin/toolbed stays.
	_ = os.Remove(own)
	writeFile(t, own, "brew copy")
	if err := f.svc.EnsureLinks(t.Context(), exe); err != nil {
		t.Fatal(err)
	}
	if readFile(t, own) != "brew copy" {
		t.Fatal("the regular file changed")
	}
	// The old agent-toolbed link in the self bin folder goes away.
	if err := os.Symlink("/old/trebi", old); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.EnsureLinks(t.Context(), exe); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old link remains: %v", err)
	}
	// A regular file of that name stays.
	writeFile(t, old, "keep")
	if err := f.svc.EnsureLinks(t.Context(), exe); err != nil {
		t.Fatal(err)
	}
	if readFile(t, old) != "keep" {
		t.Fatal("the old regular file changed")
	}
}

type fakeHook struct {
	name  string
	state tbh.HookState
	adds  int
}

func (h *fakeHook) Name() string { return h.name }
func (h *fakeHook) Status(context.Context) (tbh.HookStatus, error) {
	return tbh.HookStatus{Target: h.name, State: h.state}, nil
}

func (h *fakeHook) Add(context.Context) (tbh.HookStatus, error) {
	h.adds++
	h.state = tbh.HookInstalled
	return tbh.HookStatus{Target: h.name, State: h.state}, nil
}

func (h *fakeHook) Remove(context.Context) (tbh.HookStatus, error) {
	h.state = tbh.HookMissing
	return tbh.HookStatus{Target: h.name, State: h.state}, nil
}

func TestImportRunsDryRunAndAdd(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.WithRuns(runs.New(f.st, nil, nil))
	ctx := t.Context()
	// The run used ffmpeg. Its row keeps the package that owns the command.
	addUsedRun(t, f.st, "r1", "ws1", time.Now().UTC(),
		toolRow{"ffmpeg", runs.CoverageLocal, `{"manager":"brew","package":"ffmpeg","version":"8.1.1","commands":[{"name":"ffmpeg","count":2}]}`})
	res, err := f.svc.Import(ctx, ImportOpts{From: []string{FromRuns}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []ImportCandidate{{Name: "ffmpeg", Group: FromRuns, Version: "8.1.1", Source: "brew:ffmpeg", Sessions: 1, Projects: []string{"ws1"}}}
	if !reflect.DeepEqual(res.Candidates, want) || len(res.Added) != 0 {
		t.Fatalf("dry run = %+v", res)
	}
	if res, err = f.svc.Import(ctx, ImportOpts{From: []string{FromRuns}}); err != nil || !slices.Equal(res.Added, []string{"ffmpeg"}) {
		t.Fatalf("import = %+v err %v", res, err)
	}
	got, err := f.svc.Needs(ctx, "ws1")
	if err != nil || !slices.Equal(got.Needs, []string{"ffmpeg"}) {
		t.Fatalf("needs = %v err %v", got, err)
	}
}

// namedWorkspaces gives each workspace a name: its ID in capitals.
type namedWorkspaces struct{ fakeWorkspaces }

func (w namedWorkspaces) Get(ctx context.Context, id string) (*workspaces.Workspace, error) {
	ws, err := w.fakeWorkspaces.Get(ctx, id)
	if err == nil {
		ws.Name = strings.ToUpper(id)
	}
	return ws, err
}

func TestToolOfParts(t *testing.T) {
	t.Parallel()
	expiry := time.Date(2027, 1, 12, 9, 0, 0, 0, time.UTC)
	r := atb.Row{
		Name: "slack-cli", Version: "1.4.2", Path: "/bin/slack-cli", Status: atb.StatusPresent,
		MCP:   atb.MCPStdio,
		Login: &atb.LoginResult{Tool: "slack-cli", Kind: atb.LoginOAuth, State: atb.LoginEnded, Detail: expiry.Format(time.RFC3339)},
	}
	parts := toolParts{
		skills: []atb.SkillRow{{
			Name: "slack", Tool: "slack-cli", Status: atb.SkillPlaced, Source: "github:acme/slack-cli",
			Placed: map[tbh.ID]bool{tbh.Claude: true, tbh.Codex: true, tbh.OpenCode: false},
		}},
		mcp: &atb.WhichMCP{
			Server: atb.MCPServer{Tool: "slack-cli", Name: "slack-cli", Kind: atb.MCPStdio, Env: []string{"SLACK_TOKEN"}},
			Placed: []tbh.MCPPlacement{
				{Harness: tbh.Claude, File: "/home/.claude.json", Name: "slack-cli", State: tbh.MCPPlacedOK},
				{Harness: tbh.Codex, File: "/home/.codex/config.toml", Name: "slack-cli", State: tbh.MCPYours},
				{Harness: tbh.Grok, File: "/home/.grok/config.toml", Name: "other", State: tbh.MCPYours},
			},
		},
		login:  atb.LoginOAuth,
		expiry: expiry,
		place:  PlaceTool,
	}
	got := toolOf(r, atb.Step{}, []string{"ws1"}, parts)
	if !got.Here || got.Version != "1.4.2" || len(got.Skills) != 1 {
		t.Fatalf("tool = %+v", got)
	}
	sk := got.Skills[0]
	if sk.Name != "slack" || sk.State != PartPlaced || sk.Source != "github:acme/slack-cli" ||
		!slices.Equal(sk.Apps, []string{"claude", "codex"}) {
		t.Fatalf("skill = %+v", sk)
	}
	if got.MCP == nil || got.MCP.Kind != "token" || got.MCP.State != PartYoursWins ||
		!slices.Equal(got.MCP.Apps, []string{"claude"}) || got.MCP.File != "/home/.claude.json" {
		t.Fatalf("mcp = %+v", got.MCP)
	}
	if got.Login == nil || got.Login.Kind != "oauth" || got.Login.State != LoginExpired ||
		got.Login.Place != PlaceTool || !got.Login.ExpiresAt.Equal(expiry) {
		t.Fatalf("login = %+v", got.Login)
	}

	// A skill-only tool has no version and is here when its skill is placed.
	only := toolOf(atb.Row{Name: "report-style", Version: "1.0.0", Status: atb.StatusMissing},
		atb.Step{Action: atb.ActionNone}, nil, toolParts{
			skills: []atb.SkillRow{{Name: "report-style", Tool: "report-style", Status: atb.SkillPlaced, Placed: map[tbh.ID]bool{tbh.Claude: true}}},
		})
	if only.Version != "" || !only.Here || only.State != StateReady || only.Skills[0].State != PartPlaced {
		t.Fatalf("skill-only = %+v", only)
	}
	// An MCP-only tool that is not placed is not here.
	missing := toolOf(atb.Row{Name: "remote-only", Status: atb.StatusMissing}, atb.Step{}, nil, toolParts{
		mcp: &atb.WhichMCP{Server: atb.MCPServer{Kind: atb.MCPOAuth}, Placed: []tbh.MCPPlacement{{Harness: tbh.Claude, State: tbh.MCPGap}}},
	})
	if missing.Here || missing.MCP == nil || missing.MCP.Kind != "remote" || missing.MCP.State != PartNotPlaced {
		t.Fatalf("mcp-only missing = %+v", missing)
	}
}

func TestToolStateMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		got  string
		want string
	}{
		{skillState(atb.SkillPlaced), PartPlaced},
		{skillState(atb.SkillYours), PartYoursWins},
		{skillState(atb.SkillMismatch), PartChanged},
		{skillState(atb.SkillPartial), PartNotPlaced},
		{skillState(atb.SkillNotPlaced), PartNotPlaced},
		{skillState(atb.SkillMissing), PartNotPlaced},
		{skillState(atb.SkillUntrusted), PartNotPlaced},
		{skillState(atb.SkillClash), PartNotPlaced},
		{mcpPlacementState(tbh.MCPPlacedOK), PartPlaced},
		{mcpPlacementState(tbh.MCPYours), PartYoursWins},
		{mcpPlacementState(tbh.MCPEdited), PartYoursWins},
		{mcpPlacementState(tbh.MCPManual), PartAddByHand},
		{mcpPlacementState(tbh.MCPGap), PartNotPlaced},
		{mcpKindWord(atb.MCPStdio, 0), "local"},
		{mcpKindWord(atb.MCPStdio, 1), "token"},
		{mcpKindWord(atb.MCPBearer, 0), "token"},
		{mcpKindWord(atb.MCPOAuth, 0), "remote"},
		{mcpKindWord(atb.MCPHTTP, 0), "remote"},
		{loginKindWord(atb.LoginCommand), "tool"},
		{loginKindWord(atb.LoginOAuth), "oauth"},
		{loginKindWord(atb.LoginEnv), "token"},
		{loginStateWord(atb.LoginOK), LoginLoggedIn},
		{loginStateWord(atb.LoginNeeded), LoginNeeds},
		{loginStateWord(atb.LoginEnded), LoginExpired},
		{loginStateWord(atb.LoginFailed), LoginUnknown},
		{loginStateWord(atb.LoginSkipped), LoginUnknown},
		{loginStateWord(""), LoginUnknown},
	} {
		if tc.got != tc.want {
			t.Errorf("mapping = %q, want %q", tc.got, tc.want)
		}
	}
	// A login with no result shows as unknown with the declared kind.
	got := toolOf(atb.Row{Name: "himalaya", Path: "/bin/himalaya", Status: atb.StatusPresent}, atb.Step{}, nil,
		toolParts{login: atb.LoginCommand, place: PlaceTrebi})
	if got.Login == nil || got.Login.Kind != "tool" || got.Login.State != LoginUnknown || got.Login.Place != PlaceTrebi {
		t.Fatalf("login no result = %+v", got.Login)
	}
}

func TestToolEnvAndLoginFlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.declared = map[string][]atb.LayerName{"slack-cli": {atb.LayerYours}}
	f.bed.specs = map[string]atb.ToolSpec{
		"slack-cli": {MCP: &atb.MCPSpec{Command: []string{"slack-cli", "mcp"}, Env: []string{"SLACK_TOKEN"}}},
	}
	f.bed.rows = []atb.Row{{Name: "slack-cli", Version: "1.4.2", Path: "/bin/slack-cli", Status: atb.StatusPresent, MCP: atb.MCPStdio}}
	f.bed.logins = &fakeLogins{}
	got, err := f.svc.SetEnv(t.Context(), "slack-cli", "SLACK_TOKEN", "xoxb-secret")
	if err != nil {
		t.Fatal(err)
	}
	if got.Login == nil || got.Login.Kind != "token" || f.bed.logins.env["slack-cli/SLACK_TOKEN"] != "xoxb-secret" {
		t.Fatalf("tool = %+v env = %v", got, f.bed.logins.env)
	}
	body, _ := json.Marshal(got)
	if strings.Contains(string(body), "xoxb-secret") {
		t.Fatalf("reply echoes the value: %s", body)
	}
	if _, err := f.svc.SetEnv(t.Context(), "slack-cli", "NOPE", "v"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad key err = %v", err)
	}
	if _, err := f.svc.DeleteEnv(t.Context(), "slack-cli", "SLACK_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if len(f.bed.logins.deleted) != 1 || f.bed.logins.deleted[0] != "slack-cli/SLACK_TOKEN" {
		t.Fatalf("deleted = %v", f.bed.logins.deleted)
	}
	// Login on a token tool asks for the value instead of starting a flow.
	if _, err := f.svc.Login(t.Context(), "slack-cli"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("token login err = %v", err)
	}
	// A login command with no connector needs a terminal and runs nothing.
	marker := filepath.Join(t.TempDir(), "ran")
	f.bed.declared["himalaya"] = []atb.LayerName{atb.LayerYours}
	f.bed.specs["himalaya"] = atb.ToolSpec{Login: []string{"sh", "-c", "touch " + marker}}
	f.bed.rows = append(f.bed.rows, atb.Row{Name: "himalaya", Version: "1.2.0", Path: "/bin/himalaya", Status: atb.StatusPresent})
	if _, err := f.svc.Login(t.Context(), "himalaya"); !errors.Is(err, ErrNeedsTerminal) {
		t.Fatalf("terminal login err = %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("login command ran: %v", err)
	}
	if _, err := f.svc.Logout(t.Context(), "himalaya"); !errors.Is(err, ErrNeedsTerminal) {
		t.Fatalf("terminal logout err = %v", err)
	}
}

// newFixture builds a strict service with one workspace, ws1, on a temp store.
func TestResolveToolsAgentSet(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agentDir := filepath.Join(f.ws["ws1"], "agents", "cmo")
	writeFile(t, filepath.Join(agentDir, "AGENT.md"), "---\nname: cmo\ndescription: Growth work.\n---\n\nWork.\n")
	set := filepath.Join(agentDir, FileToolbed)
	writeFile(t, set, "version: 1\nneeds: [jq]\ntools:\n  browser:\n    mcp: {command: [browser-mcp]}\n  report-style:\n    skills: {from: \"github:acme/report-style\"}\n")
	f.bed.layerTools = map[string][]string{set: {"browser", "jq", "report-style"}}
	f.bed.skillRows = []atb.SkillRow{
		{Name: "report-style", Tool: "report-style", Path: "/skills/report-style"},
		{Name: "user-only", Tool: "other", Path: "/skills/user-only"},
	}
	f.bed.servers = []atb.MCPServer{
		{Tool: "browser", Name: "browser", Kind: atb.MCPStdio, Command: "/atb/bin/browser-mcp", Args: []string{"--mcp"}},
		{Tool: "other", Name: "other", Kind: atb.MCPStdio, Command: "/atb/bin/other"},
	}
	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobName: "cmo"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Needs, []string{"browser", "jq", "report-style"}) {
		t.Fatalf("needs = %v", v.Needs)
	}
	if len(v.Skills) != 1 || v.Skills[0].Name != "report-style" || v.Skills[0].Dir != "/skills/report-style" {
		t.Fatalf("skills = %+v", v.Skills)
	}
	if len(v.MCP) != 1 || v.MCP[0].Tool != "browser" || v.MCP[0].Server.Name != "browser" || v.MCP[0].Server.Command != "/atb/bin/browser-mcp" || !slices.Equal(v.MCP[0].Server.Args, []string{"--mcp"}) {
		t.Fatalf("mcp = %+v", v.MCP)
	}
	if len(f.bed.opens) == 0 {
		t.Fatal("the bed was not opened")
	}
	layers := f.bed.opens[0].Layers
	if len(layers) != 2 || layers[0].Label != Label || layers[1].Label != "agent" || layers[1].Path != set || layers[1].Name != atb.LayerProduct {
		t.Fatalf("layers = %+v", layers)
	}
}

func TestAgentSetLayerOrder(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	homeDir := t.TempDir()
	writeFile(t, filepath.Join(homeDir, "toolbed.yaml"), "version: 1\ntools:\n  jq:\n    from: github:user/jq\n")
	writeFile(t, filepath.Join(homeDir, "layers", "trebi.yaml"), "version: 1\ntools:\n  jq:\n    from: github:trebi/jq\n  codex-tool:\n    from: github:trebi/codex-tool\n")
	agentDir := filepath.Join(t.TempDir(), "agents", "cmo")
	set := filepath.Join(agentDir, FileToolbed)
	writeFile(t, set, "version: 1\ntools:\n  jq:\n    from: github:set/jq\n  codex-tool:\n    from: github:set/codex-tool\n  ffmpeg:\n    from: github:set/ffmpeg\n")
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, atb.RepoFileName), "needs: [ffmpeg]\n")
	svc := newWith(st, func(ctx context.Context, o atb.Options) (Bed, error) { return atb.Open(ctx, o) }, nil,
		Options{Home: homeDir, Path: "/usr/bin"})
	b, err := svc.openBed(t.Context(), repo, nil, set)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ tool, from string }{
		{"jq", "github:user/jq"},
		{"codex-tool", "github:trebi/codex-tool"},
		{"ffmpeg", "github:set/ffmpeg"},
	} {
		d, ok := b.Lookup(tc.tool)
		if !ok {
			t.Fatalf("%s is not declared", tc.tool)
		}
		if got := string(d.Spec.From); got != tc.from {
			t.Errorf("%s source = %q, want %q (layer %s, layers %v)", tc.tool, got, tc.from, d.Layer, d.Layers)
		}
	}
}

func TestTemplateSetFallback(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agentDir := filepath.Join(f.ws["ws1"], "agents", "cmo")
	writeFile(t, filepath.Join(agentDir, "AGENT.md"), "---\nname: cmo\ndescription: Growth work.\n---\n\nWork.\n")
	templateDir := t.TempDir()
	templateSet := filepath.Join(templateDir, FileToolbed)
	writeFile(t, templateSet, "version: 1\ntools:\n  template-tool:\n    from: github:acme/template-tool\n")
	agentSet := filepath.Join(agentDir, FileToolbed)
	f.bed.layerTools = map[string][]string{
		templateSet: {"template-tool"},
		agentSet:    {"agent-tool"},
	}
	v, err := f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobName: "cmo", AgentDir: agentDir, TemplateDir: templateDir})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Needs, []string{"template-tool"}) {
		t.Fatalf("template needs = %v", v.Needs)
	}
	if got := f.bed.opens[len(f.bed.opens)-1].Layers[1].Path; got != templateSet {
		t.Fatalf("template layer = %s", got)
	}
	writeFile(t, agentSet, "version: 1\ntools:\n  agent-tool:\n    from: github:acme/agent-tool\n")
	v, err = f.svc.ResolveTools(t.Context(), runs.ToolNeeds{RunID: "r2", WorkspaceID: "ws1", JobName: "cmo", AgentDir: agentDir, TemplateDir: templateDir})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Needs, []string{"agent-tool"}) {
		t.Fatalf("agent needs = %v", v.Needs)
	}
	if got := f.bed.opens[len(f.bed.opens)-1].Layers[1].Path; got != agentSet {
		t.Fatalf("agent layer = %s", got)
	}
}

func TestClassifyCommands(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.opts.Strict = false
	ctx := t.Context()
	// bin is the daemon PATH with the copies of this machine. floor stands
	// for the system folders.
	bin, floor := t.TempDir(), t.TempDir()
	f.svc.opts.Path = bin + string(os.PathListSeparator) + floor
	wsFile := filepath.Join(f.ws["ws1"], atb.RepoFileName)
	writeFile(t, wsFile, "needs: [jq, awscli]\n")
	set := filepath.Join(f.ws["ws1"], "agents", "media", FileToolbed)
	writeFile(t, set, "version: 1\ntools:\n  agent-tool:\n    from: github:acme/agent-tool\n")
	f.bed.layerTools = map[string][]string{set: {"agent-tool"}}
	f.bed.declared = map[string][]atb.LayerName{
		"jq": {atb.LayerNeeds}, "awscli": {atb.LayerNeeds},
		"plane-cli": {atb.LayerProduct}, "agent-tool": {atb.LayerProduct},
		"axiom-cli": {atb.LayerYours}, "plane-tui": {atb.LayerInclude},
	}
	f.bed.set = atb.Merge(atb.Layer{Name: atb.LayerInclude, Label: "~/sets/data.yaml",
		Tools: map[string]atb.ToolSpec{"plane-tui": {}}})
	f.bed.owners = map[string][]manager.Package{
		"jq":       {{Manager: "brew", Name: "jq", Version: "1.7.1", Path: filepath.Join(bin, "jq")}},
		"aws":      {{Manager: "brew", Name: "awscli", Version: "2.15.0", Path: filepath.Join(bin, "aws")}},
		"ffmpeg":   {{Manager: "brew", Name: "ffmpeg", Version: "8.1.1", Path: filepath.Join(bin, "ffmpeg")}},
		"nodex":    {{Manager: "npm", Name: "nodex", Version: "1.2.3", Source: "npm:nodex@1.2.3", Path: filepath.Join(bin, "nodex")}},
		"gone-cmd": {{Manager: "brew", Name: "gone-cmd", Version: "3.0.0", Path: "/opt/homebrew/bin/gone-cmd"}},
		// The copy in bin is a hand copy: the owned copy is another file.
		"two-cmd": {{Manager: "brew", Name: "two-cmd", Version: "5.0.0", Path: "/opt/homebrew/bin/two-cmd"}},
	}
	// The rows are what List gives for the commands and their packages.
	f.bed.rows = []atb.Row{
		{Name: "jq", Version: "1.7.1", Layer: atb.LayerNeeds, Status: atb.StatusPresent, Source: "github:jqlang/jq"},
		{Name: "plane-cli", Version: "2.9.0", Layer: atb.LayerProduct, Status: atb.StatusPresent, Source: "github:makeplane/plane-cli"},
		{Name: "ffmpeg", Version: "8.1.1", Status: atb.StatusNotDeclared},
	}
	for _, name := range []string{"jq", "aws", "plane-cli", "agent-tool", "axiom-cli", "plane-tui", "ffmpeg", "nodex", "hand-cmd", "two-cmd"} {
		writeExe(t, filepath.Join(bin, name))
	}
	writeExe(t, filepath.Join(floor, "grep-x"))
	want := map[string]runs.CommandTool{
		"jq":         {Command: "jq", Path: filepath.Join(bin, "jq"), Tool: "jq", Manager: "brew", Package: "jq", Source: "github:jqlang/jq", Version: "1.7.1", Coverage: runs.CoverageWorkspace},
		"aws":        {Command: "aws", Path: filepath.Join(bin, "aws"), Tool: "awscli", Manager: "brew", Package: "awscli", Source: "brew:awscli", Version: "2.15.0", Coverage: runs.CoverageWorkspace},
		"plane-cli":  {Command: "plane-cli", Path: filepath.Join(bin, "plane-cli"), Tool: "plane-cli", Source: "github:makeplane/plane-cli", Version: "2.9.0", Coverage: runs.CoverageTrebi},
		"agent-tool": {Command: "agent-tool", Path: filepath.Join(bin, "agent-tool"), Tool: "agent-tool", Coverage: runs.CoverageTrebi},
		"axiom-cli":  {Command: "axiom-cli", Path: filepath.Join(bin, "axiom-cli"), Tool: "axiom-cli", Layer: "yours", Coverage: runs.CoverageLocal},
		"plane-tui":  {Command: "plane-tui", Path: filepath.Join(bin, "plane-tui"), Tool: "plane-tui", Layer: "~/sets/data.yaml", Coverage: runs.CoverageLocal},
		"ffmpeg":     {Command: "ffmpeg", Path: filepath.Join(bin, "ffmpeg"), Tool: "ffmpeg", Manager: "brew", Package: "ffmpeg", Source: "brew:ffmpeg", Version: "8.1.1", Coverage: runs.CoverageLocal},
		"nodex":      {Command: "nodex", Path: filepath.Join(bin, "nodex"), Tool: "nodex", Manager: "npm", Package: "nodex", Source: "npm:nodex@1.2.3", Version: "1.2.3", Coverage: runs.CoverageLocal},
		"grep-x":     {Command: "grep-x", Path: filepath.Join(floor, "grep-x"), Tool: "grep-x", Coverage: runs.CoverageBasic},
		"hand-cmd":   {Command: "hand-cmd", Path: filepath.Join(bin, "hand-cmd"), Tool: "hand-cmd", Coverage: runs.CoverageLocal},
		"two-cmd":    {Command: "two-cmd", Path: filepath.Join(bin, "two-cmd"), Tool: "two-cmd", Coverage: runs.CoverageLocal},
		"gone-cmd":   {Command: "gone-cmd", Tool: "gone-cmd", Manager: "brew", Package: "gone-cmd", Source: "brew:gone-cmd", Version: "3.0.0", Coverage: runs.CoverageLocal},
	}
	n := runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1", JobID: "jb_1", JobName: "media/cut"}
	cmds := slices.Sorted(maps.Keys(want))
	got, err := f.svc.classifyCommands(ctx, n, cmds, floor)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %d, want %d", len(got), len(want))
	}
	for _, cmd := range cmds {
		if got[cmd] != want[cmd] {
			t.Errorf("%s = %+v, want %+v", cmd, got[cmd], want[cmd])
		}
	}
	// The bed opens with the needs file and the agent set. It answers Owners and List one time.
	if o := f.bed.opens[0]; !slices.Equal(o.Needs, []string{wsFile}) || len(o.Layers) != 2 || o.Layers[1].Path != set {
		t.Fatalf("open = %+v", o)
	}
	if len(f.bed.ownerAsks) != 1 || !slices.Equal(f.bed.ownerAsks[0], cmds) {
		t.Fatalf("owners asks = %v", f.bed.ownerAsks)
	}
	names := append(slices.Sorted(maps.Keys(want)), "awscli")
	slices.Sort(names)
	if len(f.bed.lists) != 1 || !slices.Equal(f.bed.lists[0], names) {
		t.Fatalf("list asks = %v", f.bed.lists)
	}

	// The public method takes Floor: a copy in another folder is not a basic tool.
	got, err = f.svc.ClassifyCommands(ctx, n, []string{"jq", "grep-x"})
	if err != nil || got["jq"].Coverage != runs.CoverageWorkspace || got["grep-x"].Coverage != runs.CoverageLocal {
		t.Fatalf("public rows = %+v, err %v", got, err)
	}

	// A strict run has no daemon PATH: a copy there is not on its PATH.
	f.svc.opts.Strict = true
	writeExe(t, filepath.Join(bin, "strict-cmd"))
	got, err = f.svc.ClassifyCommands(ctx, n, []string{"strict-cmd", ""})
	if err != nil || len(got) != 1 || got["strict-cmd"] != (runs.CommandTool{Command: "strict-cmd", Tool: "strict-cmd", Coverage: runs.CoverageLocal}) {
		t.Fatalf("strict rows = %+v, err %v", got, err)
	}
	// The tool view is on the PATH of a strict run. A link there is the copy of its target.
	view := t.TempDir()
	if err := os.Symlink(filepath.Join(bin, "jq"), filepath.Join(view, "jq")); err != nil {
		t.Fatal(err)
	}
	f.bed.view = view
	got, err = f.svc.ClassifyCommands(ctx, n, []string{"jq"})
	if err != nil || got["jq"] != (runs.CommandTool{Command: "jq", Path: filepath.Join(view, "jq"), Tool: "jq", Manager: "brew", Package: "jq",
		Source: "github:jqlang/jq", Version: "1.7.1", Coverage: runs.CoverageWorkspace}) {
		t.Fatalf("strict view row = %+v, err %v", got["jq"], err)
	}

	// No command opens no bed. An error gives no partial map.
	opens := len(f.bed.opens)
	if got, err = f.svc.ClassifyCommands(ctx, n, nil); err != nil || len(got) != 0 || len(f.bed.opens) != opens {
		t.Fatalf("no commands = %+v, err %v, opens %d", got, err, len(f.bed.opens))
	}
	f.bed.ownersErr = errors.New("no managers")
	if got, err = f.svc.ClassifyCommands(ctx, n, []string{"jq"}); !errors.Is(err, f.bed.ownersErr) || got != nil {
		t.Fatalf("owners error = %v, rows %v", err, got)
	}
	boom := errors.New("boom")
	svc := newWith(f.st, func(context.Context, atb.Options) (Bed, error) { return nil, boom }, nil, f.svc.opts).WithWorkspaces(f.ws)
	if got, err = svc.ClassifyCommands(ctx, n, []string{"jq"}); !errors.Is(err, boom) || got != nil {
		t.Fatalf("open error = %v, rows %v", err, got)
	}
}

// TestClassifyCommandsThroughLibrary runs the classifier on the library
// bed. The PATH holds stubs only, so no manager is there and no copy has
// an owner.
func TestClassifyCommandsThroughLibrary(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	homeDir := t.TempDir()
	writeFile(t, filepath.Join(homeDir, "toolbed.yaml"), "version: 1\ninclude: [sets/data.yaml]\ntools:\n  axiom-cli:\n    from: github:acme/axiom-cli\n")
	writeFile(t, filepath.Join(homeDir, "sets", "data.yaml"), "version: 1\ntools:\n  plane-tui: {}\n")
	writeFile(t, filepath.Join(homeDir, "layers", "trebi.yaml"), "version: 1\ntools:\n  plane-cli:\n    from: github:acme/plane-cli\n")
	wsDir := t.TempDir()
	writeFile(t, filepath.Join(wsDir, atb.RepoFileName), "needs: [jq]\n")
	bin := t.TempDir()
	for _, name := range []string{"jq", "plane-cli", "axiom-cli", "plane-tui"} {
		writeExe(t, filepath.Join(bin, name))
	}
	svc := newWith(st, func(ctx context.Context, o atb.Options) (Bed, error) { return atb.Open(ctx, o) }, nil,
		Options{Home: homeDir, Path: bin}).WithWorkspaces(fakeWorkspaces{"ws1": wsDir})
	n := runs.ToolNeeds{RunID: "r1", WorkspaceID: "ws1"}
	want := map[string]runs.CommandTool{
		"jq":        {Command: "jq", Path: filepath.Join(bin, "jq"), Tool: "jq", Coverage: runs.CoverageWorkspace},
		"plane-cli": {Command: "plane-cli", Path: filepath.Join(bin, "plane-cli"), Tool: "plane-cli", Source: "github:acme/plane-cli", Coverage: runs.CoverageTrebi},
		"axiom-cli": {Command: "axiom-cli", Path: filepath.Join(bin, "axiom-cli"), Tool: "axiom-cli", Source: "github:acme/axiom-cli", Layer: "yours", Coverage: runs.CoverageLocal},
		"plane-tui": {Command: "plane-tui", Path: filepath.Join(bin, "plane-tui"), Tool: "plane-tui", Layer: "sets/data.yaml", Coverage: runs.CoverageLocal},
	}
	got, err := svc.ClassifyCommands(t.Context(), n, slices.Sorted(maps.Keys(want)))
	if err != nil {
		t.Fatal(err)
	}
	for cmd, w := range want {
		if got[cmd] != w {
			t.Errorf("%s = %+v, want %+v", cmd, got[cmd], w)
		}
	}
	// A strict run finds the needs tool in its view, and no other copy.
	svc.opts.Strict = true
	got, err = svc.ClassifyCommands(t.Context(), n, []string{"jq", "plane-cli"})
	if err != nil || got["jq"].Coverage != runs.CoverageWorkspace ||
		!strings.HasPrefix(got["jq"].Path, filepath.Join(homeDir, "cache", "views")) {
		t.Fatalf("strict jq = %+v, err %v", got["jq"], err)
	}
	if w := (runs.CommandTool{Command: "plane-cli", Tool: "plane-cli", Source: "github:acme/plane-cli", Coverage: runs.CoverageLocal}); got["plane-cli"] != w {
		t.Fatalf("strict plane-cli = %+v, want %+v", got["plane-cli"], w)
	}
}

func newFixture(t *testing.T, hooks ...hookTarget) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &fixture{bed: &fakeBed{}, st: st, runs: &fakeRuns{run: runs.Run{Workspace: "ws1", JobID: "jb_1", JobName: "media/cut"}},
		ws: fakeWorkspaces{"ws1": t.TempDir()}}
	f.svc = newWith(st, f.bed.open, hooks, Options{Home: filepath.Join(t.TempDir(), "atb"), Strict: true, Path: "/usr/bin"}).
		WithWorkspaces(f.ws).WithRuns(f.runs).WithAlerts(alerts.New(st, alerts.Options{}))
	return f
}

func TestPlaceSkillWritesTrebiLayer(t *testing.T) {
	dir := t.TempDir()
	homeDir := filepath.Join(dir, "home")
	trebiHome := filepath.Join(dir, "trebi")
	t.Setenv("HOME", homeDir)
	t.Setenv("TREBI_HOME", trebiHome)
	if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(trebiHome, "skills", "foo")
	writeFile(t, filepath.Join(src, "SKILL.md"), "---\nname: foo\ndescription: Foo.\n---\n# Foo\n")
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, Options{Home: home.ToolbedDir(), Path: os.Getenv("PATH")})
	if err := svc.PlaceSkill(t.Context(), "foo", src, []tbh.ID{tbh.Claude}); err != nil {
		t.Fatal(err)
	}
	layer := readFile(t, filepath.Join(svc.Home(), "layers", "trebi.yaml"))
	if !strings.Contains(layer, "foo:") || !strings.Contains(layer, "local:"+src) || !strings.Contains(layer, "claude") {
		t.Fatalf("layer =\n%s", layer)
	}
	link := filepath.Join(homeDir, ".claude", "skills", "foo")
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("user link: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(home.HarnessDir("claude"), "skills", "foo")); err == nil {
		t.Fatal("Trebi wrote its own harness link")
	}
}

// TestSkillHarnessesHasSkillFolder: SkillHarnesses gives only the harnesses
// that read a skill folder that toolbed can write.
// The harness package of agent-toolbed has no input for test folders, so the
// test uses the folders of agent-wire. A bed that does not open gives its
// error.
func TestSkillHarnessesHasSkillFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	facts := tbh.NewFacts(t.TempDir(), "", nil)
	f.bed.facts = &facts
	got, err := f.svc.SkillHarnesses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// claude-desktop reads no skill folder. The only folder of cursor is for the vendor.
	want := map[tbh.ID]bool{tbh.Claude: false, tbh.Codex: false, tbh.OpenCode: false, tbh.OMP: false, tbh.Grok: false, tbh.Pi: false}
	if !maps.Equal(got, want) {
		t.Fatalf("SkillHarnesses = %v, want %v", got, want)
	}
	if len(f.bed.opens) != 1 {
		t.Fatalf("opens = %d, want 1", len(f.bed.opens))
	}

	f.bed.openErr = errors.New("no bed")
	if _, err := f.svc.SkillHarnesses(t.Context()); !errors.Is(err, f.bed.openErr) {
		t.Fatalf("err = %v, want the error of the open", err)
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// writeExe puts an empty program at path.
func writeExe(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// toolRow is one used tool of a seeded run: the coverage that the run
// stored and the detail_json of its row.
type toolRow struct {
	name     string
	coverage runs.Coverage
	detail   string
}

// addUsedRun stores one finished run of a workspace that used tools, as the
// fold of a session does. The used set of the run is final. Each tool is one
// row with two calls.
func addUsedRun(t *testing.T, st *store.Store, id, workspace string, at time.Time, tools ...toolRow) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, resources_at)
		VALUES (?, ?, 'jb_1', 'complete', 't', ?, ?, ?)`, id, workspace, ts, ts, ts); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if _, err := st.DB().Exec(`INSERT INTO run_resources (run_id, part, kind, name, calls, how, exact, coverage, first_at, detail_json)
			VALUES (?, 'session:s', 'tool', ?, 2, 'command', 1, ?, ?, ?)`, id, tool.name, string(tool.coverage), ts, tool.detail); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFindTools(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.opts.Strict = false
	bin := t.TempDir()
	f.svc.opts.Path = bin + string(os.PathListSeparator) + "/usr/bin:/bin"
	writeFile(t, filepath.Join(bin, "jq"), "#!/bin/sh\n")
	f.bed.rows = []atb.Row{{Name: "jq", Version: "1.7.1", Path: filepath.Join(bin, "jq"), Status: atb.StatusPresent}}
	tests := []struct {
		name, source, want string
	}{
		{"jq", "", machines.CheckFound},
		{"ffmpeg", "github:acme/ffmpeg@1.0.0", machines.CheckCanGet},
		{"poppler", "", machines.CheckMissing},
		{"broken", "not a source", machines.CheckMissing},
	}
	var needs []machines.NeedTool
	for _, tt := range tests {
		needs = append(needs, machines.NeedTool{Name: tt.name, Commands: []string{tt.name}, Source: tt.source, Runs: 3})
	}
	got, err := f.svc.FindTools(t.Context(), needs, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, tt := range tests {
		if got[i].Kind != machines.CheckKindTool || got[i].Name != tt.name || got[i].State != tt.want || got[i].Runs != 3 {
			t.Errorf("%s = %+v, want %s", tt.name, got[i], tt.want)
		}
	}
	if got[0].Path == "" || got[0].Version != "1.7.1" {
		t.Errorf("the found tool has no path or version: %+v", got[0])
	}
}

func TestFindToolsMCP(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.bed.servers = []atb.MCPServer{{Name: "linear", Command: "linear"}}
	got, err := f.svc.FindTools(t.Context(), nil, []machines.NeedMCP{{Name: "linear", Runs: 2}, {Name: "nodux"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []machines.CheckItem{
		{Kind: machines.CheckKindMCP, Name: "linear", State: machines.CheckFound, Runs: 2},
		{Kind: machines.CheckKindMCP, Name: "nodux", State: machines.CheckMissing},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("items = %+v, want %+v", got, want)
	}
}

func TestServiceExactNoStore(t *testing.T) {
	s := New(nil, Options{Open: func(context.Context, atb.Options) (Bed, error) { return &fakeBed{}, nil }})
	path, err := s.Exact(t.Context(), atb.Exact{Name: "deno", Version: "2.9.9"}, true)
	if err != nil || path != "/fake/deno" {
		t.Fatalf("path %q, err %v", path, err)
	}
}
