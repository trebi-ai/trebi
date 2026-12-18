package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/agent-toolbed/manager"
	"github.com/trebi-ai/agent-toolbed/mcpauth"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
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

func (b *routeBed) LayerTools(string) []string { return nil }

func (b *routeBed) SkillsFor(context.Context, []string) ([]atb.SkillRow, error) {
	return nil, nil
}

func (b *routeBed) MCPServers(context.Context, atb.MCPServersOptions) ([]atb.MCPServer, error) {
	return nil, nil
}

func (b *routeBed) Logins() *atb.Logins { return nil }

func (b *routeBed) WhichMCP(context.Context, string) (atb.WhichMCP, error) {
	return atb.WhichMCP{}, atb.ErrNotFound
}

func (b *routeBed) FoundMCP(context.Context) ([]tbh.FoundMCP, error) { return nil, nil }

func (b *routeBed) Facts() tbh.Facts { return tbh.NewFacts("", "", nil) }

func (b *routeBed) open(context.Context, atb.Options) (toolbed.Bed, error) { return b, nil }

func TestAgentToolRoutes(t *testing.T) {
	tb, st, base := startToolServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "media")
	agentDir := filepath.Join(wsDir, "agents", "cmo")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte("---\nname: cmo\ndescription: Growth work.\n---\n\nWork.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(tb.Home(), "toolbed.yaml")
	layerFile := filepath.Join(tb.Home(), "layers", "trebi.yaml")
	for _, p := range []string{userFile, layerFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("version: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	userBefore, _ := os.ReadFile(userFile)
	layerBefore, _ := os.ReadFile(layerFile)
	agentFile := filepath.Join(agentDir, toolbed.FileToolbed)

	code, body, _ := doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/cmo/tools", nil)
	if code != 200 || body["from"] != "agent" || body["file"] != agentFile {
		t.Fatalf("get set %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/nope/tools", nil); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown agent %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/tools", map[string]any{"name": "ffmpeg", "from": "github:acme/ffmpeg"})
	if code != 200 || body["file"] != agentFile || body["from"] != "agent" {
		t.Fatalf("add %d %v", code, body)
	}
	toolsOut, _ := body["tools"].([]any)
	if len(toolsOut) != 1 || toolsOut[0].(map[string]any)["name"] != "ffmpeg" || toolsOut[0].(map[string]any)["source"] != "github:acme/ffmpeg" {
		t.Fatalf("tools %+v", body["tools"])
	}
	cfg, err := atb.LoadConfig(agentFile)
	if err != nil {
		t.Fatal(err)
	}
	if spec := cfg.Tools["ffmpeg"]; string(spec.From) != "github:acme/ffmpeg" {
		t.Fatalf("agent config tools = %+v", cfg.Tools)
	}
	if got, _ := os.ReadFile(userFile); string(got) != string(userBefore) {
		t.Fatalf("user file changed: %s", got)
	}
	if got, _ := os.ReadFile(layerFile); string(got) != string(layerBefore) {
		t.Fatalf("layer file changed: %s", got)
	}
	if evs, err := st.ListBus(t.Context(), 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 1 {
		t.Fatalf("tool.updated after add: %+v %v", evs, err)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/tools", map[string]any{"name": ""}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad add %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/workspaces/"+wsID+"/agents/cmo/tools/nope", nil); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("remove missing %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", base+"/v1/workspaces/"+wsID+"/agents/cmo/tools/ffmpeg", nil)
	if code != 200 || body["file"] != agentFile {
		t.Fatalf("remove %d %v", code, body)
	}
	cfg, err = atb.LoadConfig(agentFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tools) != 0 {
		t.Fatalf("agent config after remove = %+v", cfg.Tools)
	}
	if got, _ := os.ReadFile(userFile); string(got) != string(userBefore) {
		t.Fatalf("user file changed after remove: %s", got)
	}
	if got, _ := os.ReadFile(layerFile); string(got) != string(layerBefore) {
		t.Fatalf("layer file changed after remove: %s", got)
	}
	if evs, err := st.ListBus(t.Context(), 0, []string{"tool.updated"}, 10); err != nil || len(evs) != 2 {
		t.Fatalf("tool.updated after remove: %+v %v", evs, err)
	}
}

// TestToolMCPProxy proves the toolbed MCP proxy checks the run token,
// reads its bearer token from the file store, retries once after a 401, and
// answers a missing login with the Tools page error.
func TestToolMCPProxy(t *testing.T) {
	var st *store.Store
	s, base := startTestServerSeeded(t, api.Options{}, func(st0 *store.Store) { st = st0 })
	wsID := addWorkspace(t, base, t.TempDir(), "media")
	tbHome := filepath.Join(t.TempDir(), "atb")
	if err := os.MkdirAll(tbHome, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := "upstream-secret-token"
	var hits atomic.Int32
	var authorized atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if r.Header.Get(tools.HeaderRunToken) != "" {
			t.Errorf("the run token was forwarded upstream")
		}
		authorized.Store(r.Header.Get("Authorization"))
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	defer upstream.Close()
	cfg := "version: 1\ntools:\n  remote:\n    mcp:\n      url: \"" + upstream.URL + "\"\n      auth: bearer\n      env: [REMOTE_TOKEN]\n  noauth:\n    mcp:\n      url: \"" + upstream.URL + "\"\n      auth: bearer\n      env: [MISSING_TOKEN]\n"
	if err := os.WriteFile(filepath.Join(tbHome, "toolbed.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	authStore, err := mcpauth.OpenStore(atb.NewHome(tbHome).MCPAuth(), mcpauth.StoreOptions{Backend: mcpauth.BackendFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := authStore.SetEnv("remote", "REMOTE_TOKEN", secret); err != nil {
		t.Fatal(err)
	}
	s.SetToolbed(toolbed.Options{Home: tbHome, Strict: true, Path: "/usr/bin"})

	seedRun := func(id, tok string, mcp []string) {
		t.Helper()
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := st.DB().Exec(`INSERT INTO runs
			(id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash)
			VALUES (?,?,?,?,?,?,?,?,?)`, id, wsID, "jb_1", "agent", "running", "trace", now, now, runs.HashActorToken(tok)); err != nil {
			t.Fatal(err)
		}
		if mcp != nil {
			detail, _ := json.Marshal(runs.RunTools{Needs: mcp, MCP: mcp})
			if _, err := st.DB().Exec(`INSERT INTO run_events (run_id, at, kind, source, detail_json) VALUES (?,?,?,?,?)`,
				id, now, "tools", "runner", string(detail)); err != nil {
				t.Fatal(err)
			}
		}
	}
	validTok := "run-token-valid-0000000000000000"
	otherTok := "run-token-other-0000000000000000"
	noAuthTok := "run-token-noauth-000000000000000"
	seedRun("run-valid", validTok, []string{"remote"})
	seedRun("run-other", otherTok, nil)
	seedRun("run-noauth", noAuthTok, []string{"noauth"})

	call := func(tok, tool string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, base+"/v1/tools/"+tool+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set(tools.HeaderRunToken, tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := call("", "remote"); code != http.StatusUnauthorized {
		t.Fatalf("no run token: %d", code)
	}
	if code, _ := call(otherTok, "remote"); code != http.StatusForbidden {
		t.Fatalf("other run token: %d", code)
	}
	code, body := call(validTok, "remote")
	if code != http.StatusOK || !strings.Contains(body, `"result"`) {
		t.Fatalf("valid proxy call: %d %s", code, body)
	}
	if hits.Load() != 2 {
		t.Fatalf("upstream hits = %d, want 2 (one retry after 401)", hits.Load())
	}
	if got, _ := authorized.Load().(string); got != "Bearer "+secret {
		t.Fatalf("upstream Authorization = %q", got)
	}
	code, body = call(noAuthTok, "noauth")
	if code != http.StatusOK || !strings.Contains(body, "Log in to noauth on the Tools page") {
		t.Fatalf("no login proxy call: %d %s", code, body)
	}
}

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
