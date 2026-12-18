package api_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/agent-toolbed/manager"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/toolbed"
)

// routeBed is a bed with fixed rows. Sync finds no download for the tools
// in noSource.
type routeBed struct {
	rows     []atb.Row
	noSource []string
}

func (b *routeBed) Lookup(name string) (atb.Declared, bool) { return atb.Declared{Name: name}, false }

func (b *routeBed) List(context.Context, atb.ListOptions) ([]atb.Row, error) { return b.rows, nil }

func (b *routeBed) Plan(context.Context, atb.SyncOptions) (atb.Plan, error) { return atb.Plan{}, nil }

func (b *routeBed) Sync(_ context.Context, o atb.SyncOptions) (atb.SyncReport, error) {
	var out []atb.Result
	for _, t := range o.Tools {
		a := atb.ActionUseCopy
		if slices.Contains(b.noSource, t) {
			a = atb.ActionNoSource
		}
		out = append(out, atb.Result{Step: atb.Step{Tool: t, Action: a}})
	}
	return atb.SyncReport{Results: out}, nil
}

func (b *routeBed) Hint(context.Context, string) (atb.Hint, error) { return atb.Hint{}, nil }

func (b *routeBed) Mismatches(context.Context) ([]atb.Mismatch, error) { return nil, nil }

func (b *routeBed) Pin(_ context.Context, tool string, _ atb.PinOptions) (atb.PinResult, error) {
	return atb.PinResult{Tool: tool}, nil
}

func (b *routeBed) Doctor(context.Context, atb.DoctorOptions) (atb.Report, error) {
	return atb.Report{}, nil
}

func (b *routeBed) View(context.Context, []string) (string, error) { return "", nil }

func (b *routeBed) PruneViews(time.Duration, time.Time) ([]string, error) { return nil, nil }

func (b *routeBed) Owners(context.Context, []string, []string) (map[string][]manager.Package, error) {
	return nil, nil
}

func (b *routeBed) SkillList(context.Context, atb.SkillListOptions) ([]atb.SkillRow, error) {
	return nil, nil
}

func (b *routeBed) SkillsFor(context.Context, []string) ([]atb.SkillRow, error) {
	return nil, nil
}

func (b *routeBed) WhichMCP(context.Context, string) (atb.WhichMCP, error) {
	return atb.WhichMCP{}, atb.ErrNotFound
}

func (b *routeBed) FoundMCP(context.Context) ([]tbh.FoundMCP, error) { return nil, nil }

func (b *routeBed) Facts() tbh.Facts { return tbh.NewFacts("", "", nil) }

func (b *routeBed) open(context.Context, atb.Options) (toolbed.Bed, error) { return b, nil }

func TestToolRoutes(t *testing.T) {
	tb, _, base := startToolServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "media")

	code, body, _ := doJSON(t, "GET", base+"/v1/tools", nil)
	items, _ := body["items"].([]any)
	if code != 200 || len(items) != 1 || body["hooks"] == nil {
		t.Fatalf("list %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/tools/ffmpeg", nil); code != 200 || body["state"] != toolbed.StateReady || body["layer"] != "trebi" {
		t.Fatalf("get %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/tools/nope", nil); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("get missing %d %v", code, body)
	}

	if code, body, _ = doJSON(t, "POST", base+"/v1/tools", map[string]any{"name": "ffmpeg", "workspace": "media"}); code != 200 || body["name"] != "ffmpeg" {
		t.Fatalf("add %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(tb.Home(), "layers", "trebi.yaml")); err != nil {
		t.Fatalf("layer file: %v", err)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/tools", map[string]any{"name": ""}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("add empty %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/tools", map[string]any{"name": "nosuch"}); code != 409 || errCode(body) != "conflict" {
		t.Fatalf("add no source %d %v", code, body)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/tools", nil)
	if needs, _ := body["needs"].([]any); code != 200 || len(needs) != 1 || needs[0] != "ffmpeg" {
		t.Fatalf("workspace needs %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", base+"/v1/tools/ffmpeg", nil)
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if ws, _ := details["workspaces"].([]any); code != 409 || len(ws) != 1 || ws[0] != wsID {
		t.Fatalf("remove in use %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/workspaces/"+wsID+"/tools/ffmpeg", nil); code != 200 {
		t.Fatalf("workspace need remove %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/tools", map[string]any{}); code != 400 {
		t.Fatalf("workspace need add empty %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/tools", map[string]any{"name": "jq"}); code != 200 {
		t.Fatalf("workspace need add %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/tools", map[string]any{"name": "jq"}); code != 200 {
		t.Fatalf("workspace need add again %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "DELETE", base+"/v1/workspaces/"+wsID+"/tools/jq", nil); code != 200 {
		t.Fatalf("workspace need remove jq %d", code)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/tools/ffmpeg", nil); code != 204 {
		t.Fatalf("remove %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/tools/ffmpeg", nil); code != 404 {
		t.Fatalf("remove again %d %v", code, body)
	}

	if code, body, _ = doJSON(t, "POST", base+"/v1/tools/ffmpeg/pin", map[string]any{"keep": true}); code != 200 || body["name"] != "ffmpeg" {
		t.Fatalf("pin %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/tools/sync", map[string]any{"workspace": wsID}); code != 200 || body["tools"] == nil {
		t.Fatalf("sync %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/tools/import", map[string]any{"from": []string{"runs"}, "dry_run": true})
	if _, ok := body["candidates"].([]any); code != 200 || !ok {
		t.Fatalf("import %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/tools/import", map[string]any{"from": []string{"runs"}, "used_since": "x"}); code != 400 {
		t.Fatalf("import bad since %d %v", code, body)
	}
}

func TestToolRoutesLayerOff(t *testing.T) {
	tb, _, base := startToolServer(t)
	if err := os.MkdirAll(tb.Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(atb.NewHome(tb.Home()).Config(), []byte("version: 1\nlayers: [yours]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/tools", map[string]any{"name": "ffmpeg"})
	if code != 409 || errCode(body) != "conflict" {
		t.Fatalf("add %d %v", code, body)
	}
}

// TestToolHookRoutes uses the hooks of the library on the temp HOME.
func TestToolHookRoutes(t *testing.T) {
	_, _, base := startToolServer(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/tools/hooks", nil)
	if code != 200 || body["shell_command"] == nil {
		t.Fatalf("hooks %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", base+"/v1/tools/hooks", map[string]any{}); code != 400 {
		t.Fatalf("hooks set empty %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", base+"/v1/tools/hooks", map[string]any{"on": true}); code != 200 {
		t.Fatalf("hooks on %d %v", code, body)
	}
	if body["state"] != toolbed.HooksOn && body["state"] != toolbed.HooksUnavailable {
		t.Fatalf("hooks on state %v", body)
	}
	if code, body, _ = doJSON(t, "PUT", base+"/v1/tools/hooks", map[string]any{"on": false}); code != 200 {
		t.Fatalf("hooks off %d %v", code, body)
	}
	if body["state"] == toolbed.HooksOn {
		t.Fatalf("hooks off state %v", body)
	}
}

func TestToolAskRoutes(t *testing.T) {
	_, st, base := startToolServer(t)
	wsID := addWorkspace(t, base, t.TempDir(), "media")
	addToolAsk(t, st, "ta_add", wsID, alerts.ToolAskUndeclared)
	addToolAsk(t, st, "ta_check", wsID, alerts.ToolAskNoSource)
	addToolAsk(t, st, "ta_dismiss", wsID, alerts.ToolAskUndeclared)

	if code, body, _ := doJSON(t, "POST", base+"/v1/tools/asks/ta_add/add", nil); code != 200 || body["status"] != toolbed.AskAdded {
		t.Fatalf("add %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/tools/asks/ta_add/add", nil); code != 409 {
		t.Fatalf("add closed %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/tools/asks/ta_check/check", nil); code != 200 || body["status"] != toolbed.AskReady {
		t.Fatalf("check %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/tools/asks/ta_dismiss/dismiss", nil); code != 200 || body["status"] != toolbed.AskDismissed {
		t.Fatalf("dismiss %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", base+"/v1/tools/asks/nope/dismiss", nil); code != 404 {
		t.Fatalf("dismiss missing %d %v", code, body)
	}
}

func startToolServer(t *testing.T) (*toolbed.Service, *store.Store, string) {
	t.Helper()
	var st *store.Store
	s, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	bed := &routeBed{rows: []atb.Row{{Name: "ffmpeg", Version: "8.1.1", Path: "/opt/bin/ffmpeg", Status: atb.StatusPresent, Layer: atb.LayerProduct}},
		noSource: []string{"nosuch"}}
	tb := s.SetToolbed(toolbed.Options{Home: filepath.Join(t.TempDir(), "atb"), Strict: true, Path: "/usr/bin", Open: bed.open})
	return tb, st, base
}

func addToolAsk(t *testing.T, st *store.Store, id, wsID, askCase string) {
	t.Helper()
	if _, err := st.DB().Exec(`INSERT INTO tool_asks (id, run_id, workspace_id, tool, ask_case, status, created_at)
		VALUES (?, ?, ?, 'ffmpeg', ?, 'open', ?)`, id, "run_"+id, wsID, askCase, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
}
