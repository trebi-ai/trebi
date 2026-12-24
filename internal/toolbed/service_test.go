package toolbed

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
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
func (f *fakeBed) ScanSkills(context.Context, atb.ScanOptions) (atb.SkillScan, error) {
	return atb.SkillScan{}, nil
}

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

// A sync gets the skill and the server of a tool, and changes no file of a
// harness.
func TestSyncWritesNoHarnessFile(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	writeFile(t, filepath.Join(user, ".claude.json"), "{}")
	writeFile(t, filepath.Join(user, ".claude", "settings.json"), "{}")
	writeFile(t, filepath.Join(user, ".codex", "config.toml"), "model = \"m\"\n")
	writeFile(t, filepath.Join(user, "src", "notes", "SKILL.md"), "---\nname: notes\ndescription: d\n---\n")
	bed := filepath.Join(t.TempDir(), "toolbed")
	writeFile(t, filepath.Join(bed, "toolbed.yaml"), "version: 1\ntools:\n  notes:\n    skills: {from: \"local:~/src/notes\"}\n    mcp:\n      url: https://mcp.example.com/mcp\n")
	files := func() map[string]string {
		out := map[string]string{}
		if err := filepath.WalkDir(user, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, _ := os.ReadFile(p) // a link to a folder has no content
			out[p] = string(b)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := files()
	svc := newWith(st, func(ctx context.Context, o atb.Options) (Bed, error) { return atb.Open(ctx, o) }, nil, Options{Home: bed, Path: "/usr/bin"})
	if _, err := svc.Sync(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bed, "skills", "notes", "SKILL.md")); err != nil {
		t.Fatalf("the sync does not get the skill: %v", err)
	}
	if after := files(); !maps.Equal(after, before) {
		t.Fatalf("files of the user\nbefore %v\nafter  %v", before, after)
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
