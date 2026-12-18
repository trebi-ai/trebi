package toolbed

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestMain(m *testing.M) { hometest.Main(m) }

// fakeBed is a bed with fixed answers. It records the options of each open
// and the tools of each sync.
type fakeBed struct {
	steps      []atb.Step
	sync       func(tools []string) []atb.Result
	rows       []atb.Row
	mismatches []atb.Mismatch
	hint       atb.Hint
	declared   map[string][]atb.LayerName
	owners     map[string][]manager.Package
	skillRows  []atb.SkillRow
	layerTools map[string][]string
	servers    []atb.MCPServer
	logins     *atb.Logins

	opens  []atb.Options
	plans  [][]string
	syncs  [][]string
	pinned []string
}

func (f *fakeBed) Lookup(name string) (atb.Declared, bool) {
	l, ok := f.declared[name]
	return atb.Declared{Name: name, Layers: l}, ok
}

func (f *fakeBed) List(context.Context, atb.ListOptions) ([]atb.Row, error) { return f.rows, nil }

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

func (f *fakeBed) Logins() *atb.Logins { return f.logins }

func (f *fakeBed) WhichMCP(context.Context, string) (atb.WhichMCP, error) {
	return atb.WhichMCP{}, atb.ErrNotFound
}

func (f *fakeBed) FoundMCP(context.Context) ([]tbh.FoundMCP, error) { return nil, nil }

func (f *fakeBed) Facts() tbh.Facts { return tbh.NewFacts("", "", nil) }

func (f *fakeBed) Owners(_ context.Context, _, commands []string) (map[string][]manager.Package, error) {
	out := map[string][]manager.Package{}
	for _, c := range commands {
		if p, ok := f.owners[c]; ok {
			out[c] = p
		}
	}
	return out, nil
}

func (f *fakeBed) open(_ context.Context, o atb.Options) (Bed, error) {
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
	ctx := t.Context()
	if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at)
		VALUES ('r1', 'ws1', 'jb_1', 'complete', 't', ?, ?)`, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO run_events (run_id, at, kind, source, detail_json) VALUES ('r1', ?, 'tool', 'wire', ?)`,
		time.Now().UTC().Format(time.RFC3339Nano), `{"kind":"exec","input":"{\"command\":\"cd /tmp && ffmpeg -i a.mp4 | jq .\"}"}`); err != nil {
		t.Fatal(err)
	}
	f.bed.owners = map[string][]manager.Package{"ffmpeg": {{Manager: "brew", Name: "ffmpeg", Version: "8.1.1"}}}
	res, err := f.svc.Import(ctx, ImportOpts{From: []string{FromRuns}, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].Name != "ffmpeg" || !slices.Equal(res.Candidates[0].Projects, []string{"ws1"}) || len(res.Added) != 0 {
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

func TestSeedListsToolsAndAddsSelection(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.svc.WithWorkspaces(namedWorkspaces{f.ws})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, r := range []struct{ id, cmd string }{{"r1", "ffmpeg -i a.mp4 | jq ."}, {"r2", "ffmpeg -version"}} {
		if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at)
			VALUES (?, 'ws1', 'jb_1', 'complete', 't', ?, ?)`, r.id, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := f.st.DB().ExecContext(ctx, `INSERT INTO run_events (run_id, at, kind, source, detail_json) VALUES (?, ?, 'tool', 'wire', ?)`,
			r.id, now, `{"kind":"exec","input":"{\"command\":\"`+r.cmd+`\"}"}`); err != nil {
			t.Fatal(err)
		}
	}
	f.bed.owners = map[string][]manager.Package{
		"ffmpeg": {{Manager: "brew", Name: "ffmpeg", Version: "8.1.1"}},
		"jq":     {{Manager: "brew", Name: "jq", Version: "1.7.1"}},
	}
	f.svc.seeded.Store(false)
	if err := f.svc.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	var body, actionsJSON string
	if err := f.st.DB().QueryRowContext(ctx, `SELECT body, actions FROM inbox_items WHERE alert_kind = ? AND done_at IS NULL`,
		string(alerts.KindToolsFound)).Scan(&body, &actionsJSON); err != nil {
		t.Fatal(err)
	}
	if want := "ffmpeg 8.1.1 · 2 runs · WS1; jq 1.7.1 · 1 run · WS1"; body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
	var actions []alerts.InboxAction
	if err := json.Unmarshal([]byte(actionsJSON), &actions); err != nil {
		t.Fatal(err)
	}
	if len(actions) != 3 || actions[0].Kind != alerts.ActionReview || actions[0].Route != alerts.ToolsFoundPage || !actions[0].Default ||
		actions[1].Kind != alerts.ActionToolImport || actions[2].Kind != alerts.ActionToolDismiss {
		t.Fatalf("actions = %+v", actions)
	}
	var add ImportOpts
	if err := json.Unmarshal(actions[1].Body, &add); err != nil || !slices.Equal(add.Select, []string{"ffmpeg", "jq"}) || !slices.Equal(add.From, []string{FromRuns}) {
		t.Fatalf("add all body = %s err %v", actions[1].Body, err)
	}
	res, err := f.svc.Import(ctx, ImportOpts{From: []string{FromRuns}, Select: []string{"jq"}})
	if err != nil || !slices.Equal(res.Added, []string{"jq"}) {
		t.Fatalf("import = %+v err %v", res, err)
	}
	got, err := f.svc.Needs(ctx, "ws1")
	if err != nil || !slices.Equal(got.Needs, []string{"jq"}) {
		t.Fatalf("needs = %v err %v", got, err)
	}
	if f.items(t, alerts.KindToolsFound, true) != 0 || f.items(t, alerts.KindToolsFound, false) != 1 || !f.svc.seedDone(ctx) {
		t.Fatal("the import must close the item and end the seed")
	}
}

func TestSeedNoToolsEndsSeed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.svc.opts.Strict = false
	f.svc.seeded.Store(false)
	if err := f.svc.Seed(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !f.svc.seedDone(t.Context()) || f.items(t, alerts.KindToolsFound, true) != 0 {
		t.Fatal("seed with no runs must end with no item")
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
	f.svc.seeded.Store(true)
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
