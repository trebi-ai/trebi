package moves

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// fakeMachines names one target machine.
type fakeMachines struct{ m machines.Machine }

func (f fakeMachines) Get(_ context.Context, id string) (machines.Machine, error) {
	if id == f.m.ID {
		return f.m, nil
	}
	return machines.Machine{}, machines.ErrNotFound
}

func (f fakeMachines) List(context.Context) ([]machines.Machine, error) {
	return []machines.Machine{f.m}, nil
}

func (f fakeMachines) Self(context.Context) (machines.Machine, error) {
	return machines.Machine{ID: "mch_src", IsSelf: true}, nil
}

// fakeUsage gives the usage of the workspace of a check.
type fakeUsage struct{ u *runs.WorkspaceUsage }

func (f fakeUsage) WorkspaceUsage(context.Context, string, time.Duration) (*runs.WorkspaceUsage, error) {
	return f.u, nil
}

// fakeTools writes down the sources of a fix and the syncs of a restore.
type fakeTools struct {
	sources map[string]string
	synced  []string
	err     error
}

func (f *fakeTools) SetSources(_ context.Context, _ string, sources map[string]string) error {
	if f.err != nil {
		return f.err
	}
	f.sources = sources
	return nil
}

func (f *fakeTools) Sync(_ context.Context, workspaceID string) (toolbed.SyncResult, error) {
	f.synced = append(f.synced, workspaceID)
	return toolbed.SyncResult{Tools: []toolbed.SyncTool{
		{Name: "jq", Case: "install"}, {Name: "poppler", Error: "brew is busy"}, {Name: "gh", Case: "use_copy"}, {Name: "nss", Case: "needs_root"},
	}}, nil
}

// answerTransport answers each request with one status and one body.
type answerTransport struct {
	status int
	body   string
	req    *http.Request
}

func (a *answerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	a.req = r
	rec := &http.Response{StatusCode: a.status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(a.body))}
	return rec, nil
}

// TestMoveCheckReportsGaps: each item gets the action that solves its gap,
// and the counts follow the actions.
func TestMoveCheckReportsGaps(t *testing.T) {
	usage := &runs.WorkspaceUsage{
		Since: time.Now().UTC().Add(-30 * 24 * time.Hour),
		Tools: []runs.ToolUse{
			{Name: "nodex", Source: "npm:nodex@1.2.3", Commands: []runs.CommandCount{{Name: "nodex"}}},
			{Name: "jq", Source: "github:jqlang/jq", Commands: []runs.CommandCount{{Name: "jq"}}},
			{Name: "linear-cli", Source: "github:acme/linear-cli", Commands: []runs.CommandCount{{Name: "linear-cli"}}},
			{Name: "acme-cli", Commands: []runs.CommandCount{{Name: "acme-cli"}}},
		},
		MCP:        []runs.UsageItem{{Name: "linear", Tool: "linear-cli"}, {Name: "browser", Tool: "browser-cli"}},
		Skills:     []runs.UsageItem{{Name: "axiom", Scope: skills.ScopeGlobal, Hash: "h1"}},
		Connectors: []runs.UsageItem{{Name: "con_1", ID: "con_1", Slug: "discord", Title: "Discord"}},
	}
	answer := `{"machine":"Studio","version":"v1","items":[
		{"kind":"tool","name":"nodex","state":"has_source","runs":0},
		{"kind":"tool","name":"jq","state":"has_source"},
		{"kind":"tool","name":"linear-cli","state":"has_source"},
		{"kind":"tool","name":"acme-cli","state":"missing"},
		{"kind":"mcp","name":"linear","state":"missing"},
		{"kind":"mcp","name":"browser","state":"missing"},
		{"kind":"skill","name":"axiom","state":"missing"},
		{"kind":"connector","name":"discord","state":"logged_out"}]}`
	tr := &answerTransport{status: http.StatusOK, body: answer}
	svc, wsID, ws := newCheckRig(t, tr, nil, usage, nil)
	// The tool file of the workspace lists jq with its source: the target
	// gets it with the move, so there is nothing left to do for it.
	if err := os.WriteFile(filepath.Join(ws.Path, atb.RepoFileName), []byte("needs: [jq]\ntools:\n  jq:\n    from: github:jqlang/jq\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check, err := svc.Check(t.Context(), wsID, "Studio", 0)
	if err != nil {
		t.Fatal(err)
	}
	// To fix: nodex, linear-cli and linear (get), acme-cli and browser (by hand), axiom (copy).
	if check.State != CheckFix || check.Machine != "Studio" || check.MachineID != "mch_tgt" || check.Fix != 6 || check.Notes != 1 {
		t.Fatalf("check: %+v", check)
	}
	// linear comes with linear-cli, that the target can get. No tool brings browser.
	want := map[string]CheckAction{"nodex": ActionGet, "jq": ActionNone, "linear-cli": ActionGet, "acme-cli": ActionByHand,
		"linear": ActionGet, "browser": ActionByHand, "axiom": ActionCopy, "discord": ActionLogin}
	for _, it := range check.Items {
		if it.Action != want[it.Name] {
			t.Errorf("%s: action %s, want %s", it.Name, it.Action, want[it.Name])
		}
	}
	if jq := check.Items[1]; jq.Detail != "listed" || jq.Source != "github:jqlang/jq" {
		t.Errorf("a listed tool: %+v", jq)
	}
	if tr.req == nil || tr.req.URL.Path != "/v1/machines/self/check" || tr.req.Method != http.MethodPost {
		t.Fatalf("the request to the target: %+v", tr.req)
	}
}

// TestMoveCheckReady: nothing to do gives ready, and the window is the
// default of 30 days.
func TestMoveCheckReady(t *testing.T) {
	usage := &runs.WorkspaceUsage{Since: time.Now().UTC().Add(-30 * 24 * time.Hour), Connectors: []runs.UsageItem{{Name: "con_1", Slug: "discord"}}}
	tr := &answerTransport{status: http.StatusOK, body: `{"items":[{"kind":"connector","name":"discord","state":"found"}]}`}
	svc, wsID, _ := newCheckRig(t, tr, nil, usage, nil)
	check, err := svc.Check(t.Context(), wsID, "mch_tgt", 0)
	if err != nil || check.State != CheckReady || check.Fix != 0 || check.Notes != 0 {
		t.Fatalf("check: %v %+v", err, check)
	}
	if it := check.Items[0]; it.Action != ActionNone {
		t.Errorf("a found connector: %+v", it)
	}
}

// TestMoveCheckUnknown: the other machine can be offline, run an older
// Trebi, or answer with an error. Each one is an answer with its reason.
func TestMoveCheckUnknown(t *testing.T) {
	usage := &runs.WorkspaceUsage{}
	tests := []struct {
		name    string
		tr      *answerTransport
		dialErr error
		reason  string
	}{
		{"offline", nil, errors.New("no link"), ReasonOffline},
		{"update needed", &answerTransport{status: http.StatusNotFound}, nil, ReasonUpdateNeeded},
		{"error", &answerTransport{status: http.StatusInternalServerError, body: "store is locked"}, nil, ReasonError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, wsID, _ := newCheckRig(t, tt.tr, tt.dialErr, usage, nil)
			check, err := svc.Check(t.Context(), wsID, "Studio", 0)
			if err != nil || check.State != CheckUnknown || check.Reason != tt.reason || len(check.Items) != 0 {
				t.Fatalf("check: %v %+v", err, check)
			}
		})
	}
}

// TestMoveCheckRefusals: the check refuses the same machines as a move, and
// nothing else.
func TestMoveCheckRefusals(t *testing.T) {
	usage := &runs.WorkspaceUsage{}
	svc, wsID, _ := newCheckRig(t, &answerTransport{status: http.StatusOK, body: `{"items":[]}`}, nil, usage, nil)
	if _, err := svc.Check(t.Context(), wsID, "nope", 0); !errors.Is(err, machines.ErrNotFound) {
		t.Errorf("an unknown machine: %v", err)
	}
	if _, err := svc.Check(t.Context(), "ws_missing", "Studio", 0); err == nil {
		t.Error("an unknown workspace gives no error")
	}
}

// TestMoveFixGetsTools: the fix writes each named tool that the other
// machine can get with its source, and refuses a list with no such tool.
func TestMoveFixGetsTools(t *testing.T) {
	usage := &runs.WorkspaceUsage{Tools: []runs.ToolUse{
		{Name: "nodex", Source: "npm:nodex@1.2.3"}, {Name: "jq", Source: "github:jqlang/jq"}, {Name: "acme-cli"},
	}}
	tr := &answerTransport{status: http.StatusOK, body: `{"items":[{"kind":"tool","name":"nodex","state":"has_source"},{"kind":"tool","name":"jq","state":"has_source"},{"kind":"tool","name":"acme-cli","state":"missing"}]}`}
	tools := &fakeTools{}
	svc, wsID, _ := newCheckRig(t, tr, nil, usage, tools)
	res, err := svc.Fix(t.Context(), wsID, "Studio", []string{"nodex", "jq", "acme-cli"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 2 || res.Tools[0].Name != "jq" || res.Tools[0].Source != "github:jqlang/jq" || res.Tools[1].Name != "nodex" {
		t.Fatalf("fix: %+v", res)
	}
	if tools.sources["nodex"] != "npm:nodex@1.2.3" || tools.sources["jq"] != "github:jqlang/jq" || len(tools.sources) != 2 {
		t.Errorf("the sources written: %v", tools.sources)
	}
	if _, err := svc.Fix(t.Context(), wsID, "Studio", []string{"acme-cli"}, 0); !errors.Is(err, ErrNothingToFix) {
		t.Errorf("a fix with no tool that the machine can get: %v, want %v", err, ErrNothingToFix)
	}
	// Each tool that the machine can get, with no name.
	if res, err = svc.Fix(t.Context(), wsID, "Studio", nil, 0); err != nil || len(res.Tools) != 2 {
		t.Fatalf("the fix with no name: %v %+v", err, res)
	}
}

// TestSyncToolsAfterRestore: a restore gets the tools of the workspace. A
// failed tool is in the reply and does not fail the restore.
func TestSyncToolsAfterRestore(t *testing.T) {
	tools := &fakeTools{}
	svc, _, _ := newCheckRig(t, nil, nil, &runs.WorkspaceUsage{}, tools)
	sync, err := svc.syncTools(t.Context(), "ws_1")
	if err != nil || sync.got != 1 || !slices.Equal(sync.failed, []string{"poppler", "nss"}) || len(tools.synced) != 1 {
		t.Fatalf("sync: %v %+v %v", err, sync, tools.synced)
	}
	bare, _, _ := newCheckRig(t, nil, nil, &runs.WorkspaceUsage{}, nil)
	if sync, err := bare.syncTools(t.Context(), "ws_1"); err != nil || sync.got != 0 {
		t.Fatalf("a restore with no tool service: %v %+v", err, sync)
	}
}

func newCheckRig(t *testing.T, tr http.RoundTripper, dialErr error, usage *runs.WorkspaceUsage, tools *fakeTools) (*Service, string, *workspaces.Workspace) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dev := "dev_tgt"
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := st.DB().Exec(`INSERT INTO machines (id, name, device_id, is_self, created_at, updated_at) VALUES (?, 'Studio', ?, 0, ?, ?)`,
		"mch_tgt", dev, now, now); err != nil {
		t.Fatal(err)
	}
	ws := workspaces.New(st)
	dir := t.TempDir()
	if _, err := ws.Add(context.Background(), dir, "acme"); err != nil {
		t.Fatal(err)
	}
	list, err := ws.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("workspaces: %v %v", list, err)
	}
	got, err := ws.Get(context.Background(), list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var lister toolLister
	if tools != nil {
		lister = tools
	}
	svc := New(st, ws, Options{
		Home: t.TempDir(), Secrets: secretsDir(t), Usage: fakeUsage{u: usage},
		Machines: fakeMachines{m: machines.Machine{ID: "mch_tgt", Name: "Studio", DeviceID: &dev}},
		Tools:    lister,
		Dial: func(context.Context, string) (http.RoundTripper, error) {
			if dialErr != nil {
				return nil, dialErr
			}
			return tr, nil
		},
	})
	t.Cleanup(svc.Close)
	return svc, got.ID, got
}

// secretsDir is a secrets folder of the test home.
func secretsDir(t *testing.T) secrets.Dir {
	t.Helper()
	dir := secrets.Dir(filepath.Join(t.TempDir(), "secrets"))
	return dir
}
