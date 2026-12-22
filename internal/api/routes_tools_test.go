package api_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	mcpauthtest "github.com/trebi-ai/agent-toolbed/mcpauth/mcpauthtest"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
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
	declared map[string]atb.Declared
	skills   []atb.SkillRow
	which    map[string]atb.WhichMCP
	logins   *routeLogins
}

// instructionBed is a routeBed with fixed answers for the instructions. An
// import, or a scan with fix, that is not a dry run needs the yes of the
// Asker of the bed.
type instructionBed struct {
	*routeBed
	status atb.InstructionsStatus
	report atb.InstructionImportReport
	opts   atb.Options
	// dry is DryRun of each import, sets is the spec of each set, and scans
	// is the options of each scan.
	dry   []bool
	sets  []atb.InstructionSpec
	scans []atb.InstructionScanOptions
	scan  atb.InstructionScan
}

func (b *routeBed) Lookup(name string) (atb.Declared, bool) {
	d, ok := b.declared[name]
	return d, ok
}

func (b *routeBed) SkillList(context.Context, atb.SkillListOptions) ([]atb.SkillRow, error) {
	return b.skills, nil
}

func (b *routeBed) WhichMCP(_ context.Context, name string) (atb.WhichMCP, error) {
	return b.which[name], nil
}

func (b *routeBed) MCPServers(context.Context, atb.MCPServersOptions) ([]atb.MCPServer, error) {
	return nil, nil
}

func (b *routeBed) Logins() toolbed.LoginBed {
	if b.logins == nil {
		return nil
	}
	return b.logins
}

type routeLogins struct {
	statuses  []atb.MCPStatus
	env       map[string]string
	loggedOut []string
}

func (l *routeLogins) MCPStatus(context.Context, []string) ([]atb.MCPStatus, error) {
	return l.statuses, nil
}

func (l *routeLogins) Login(context.Context, atb.LoginOptions) ([]atb.LoginResult, error) {
	return nil, nil
}

func (l *routeLogins) Logout(_ context.Context, tool string) error {
	l.loggedOut = append(l.loggedOut, tool)
	return nil
}

func (l *routeLogins) SetEnv(_ context.Context, tool, name, value string) error {
	if l.env == nil {
		l.env = map[string]string{}
	}
	l.env[tool+"/"+name] = value
	return nil
}

func (l *routeLogins) DeleteEnv(_ context.Context, tool, name string) error {
	delete(l.env, tool+"/"+name)
	return nil
}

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

func (b *routeBed) Exact(context.Context, atb.Exact, atb.ExactOptions) (atb.ExactCopy, error) {
	return atb.ExactCopy{}, nil
}

func (b *routeBed) PruneViews(time.Duration, time.Time) ([]string, error) { return nil, nil }

// Managers gives the managers of the fake bed; it has none.
func (b *routeBed) Managers(context.Context) ([]*manager.Manager, error) { return nil, nil }

func (b *routeBed) Owners(context.Context, []string, []string) (map[string][]manager.Package, error) {
	return nil, nil
}

func (b *routeBed) LayerTools(string) []string { return nil }

func (b *routeBed) SkillsFor(context.Context, []string) ([]atb.SkillRow, error) {
	return b.skills, nil
}

func (b *routeBed) FoundMCP(context.Context) ([]tbh.FoundMCP, error) { return nil, nil }

func (b *routeBed) Facts() tbh.Facts { return tbh.NewFacts("", "", nil) }

func (b *routeBed) open(context.Context, atb.Options) (toolbed.Bed, error) { return b, nil }

func (b *instructionBed) Instructions(context.Context) (atb.InstructionsStatus, error) {
	return b.status, nil
}

func (b *instructionBed) InstructionDiff(_ context.Context, id tbh.ID) ([]atb.InstructionDiff, error) {
	if id != tbh.Codex {
		return []atb.InstructionDiff{}, nil
	}
	return []atb.InstructionDiff{{Harness: id, Path: "/home/u/.codex/AGENTS.md", State: tbh.InstructionDiffers,
		Before: []byte("# One\n"), After: []byte("# Codex\n")}}, nil
}

func (b *instructionBed) ImportInstructions(ctx context.Context, _ tbh.ID, o atb.ImportInstructionsOptions) (atb.InstructionImportReport, error) {
	b.dry = append(b.dry, o.DryRun)
	if o.DryRun {
		return b.report, nil
	}
	if err := b.agreed(ctx); err != nil {
		return atb.InstructionImportReport{}, err
	}
	return b.report, nil
}

// ScanInstructions lists one fix with fix. A dry run names no backup.
func (b *instructionBed) ScanInstructions(ctx context.Context, o atb.InstructionScanOptions) (atb.InstructionScan, error) {
	b.scans = append(b.scans, o)
	scan := atb.InstructionScan{Root: b.scan.Root, Files: b.scan.Files}
	if o.Fix {
		fix := atb.InstructionFix{Path: "/repo/CLAUDE.md"}
		if !o.DryRun {
			if err := b.agreed(ctx); err != nil {
				return atb.InstructionScan{}, err
			}
			fix.Backup = "/atb/backups/1/CLAUDE.md"
		}
		scan.Fixed = []atb.InstructionFix{fix}
	}
	return scan, nil
}

func (b *instructionBed) SetInstructions(_ context.Context, spec atb.InstructionSpec, _ atb.SetInstructionsOptions) (atb.InstructionImportReport, error) {
	b.sets = append(b.sets, spec)
	return b.report, nil
}

// agreed asks the Asker of the bed, as the library does before a write.
func (b *instructionBed) agreed(ctx context.Context) error {
	ok, err := b.opts.Asker.Confirm(ctx, atb.Question{Kind: atb.AskApplyPlan})
	if err != nil || !ok {
		return fmt.Errorf("the Asker gave %v, %v", ok, err)
	}
	return nil
}

func (b *instructionBed) open(_ context.Context, o atb.Options) (toolbed.Bed, error) {
	b.opts = o
	return b, nil
}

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

// TestToolInstructionRoutes uses a fake instruction bed. The service asks
// the library through the Asker of the bed only when the request has
// confirm; without it, the dry run is the plan of the reply.
func TestToolInstructionRoutes(t *testing.T) {
	const (
		claude = "/home/u/.claude/CLAUDE.md"
		codex  = "/home/u/.codex/AGENTS.md"
		one    = "/atb/instructions/AGENTS.md"
	)
	bed := &instructionBed{
		status: atb.InstructionsStatus{Source: atb.SkillSource(atb.SkillOwn), Copy: one, Files: []tbh.InstructionFile{
			{Harness: tbh.Claude, Path: claude, State: tbh.InstructionLinked, Installed: true, Target: true},
			{Harness: tbh.Codex, Path: codex, State: tbh.InstructionDiffers, Installed: true, Target: true, Note: "the file has other text; it stays"},
		}},
		report: atb.InstructionImportReport{Harness: tbh.Claude, From: claude, Copy: one,
			Sync: []tbh.InstructionChange{{Harness: tbh.Claude, Path: claude, Action: tbh.InstructionReplace}}},
		scan: atb.InstructionScan{Root: "/repo", Files: []atb.RepoInstructionFile{{Path: "CLAUDE.md", Name: "CLAUDE.md", State: atb.RepoInstructionDiffers, Extra: 1}}},
	}
	_, _, base := startToolBedServer(t, bed.open)
	rows := func(body map[string]any, key string) []map[string]any {
		items, _ := body[key].([]any)
		out := make([]map[string]any, len(items))
		for i, it := range items {
			out[i], _ = it.(map[string]any)
		}
		return out
	}
	lastSet := func() atb.InstructionSpec { return bed.sets[len(bed.sets)-1] }
	tests := []struct {
		name, method, path string
		body               map[string]any
		want               int
		code               string
		check              func(t *testing.T, body map[string]any)
	}{
		{"status", "GET", "/v1/tools/instructions", nil, 200, "", func(t *testing.T, body map[string]any) {
			files := rows(body, "files")
			if body["source"] != "own" || body["copy"] != one || len(files) != 2 ||
				files[0]["harness"] != "claude" || files[0]["state"] != "linked" || files[1]["note"] == "" {
				t.Fatalf("status = %v", body)
			}
		}},
		{"each difference", "GET", "/v1/tools/instructions/diff", nil, 200, "", func(t *testing.T, body map[string]any) {
			if items, ok := body["items"].([]any); !ok || len(items) != 0 {
				t.Fatalf("items = %v, want an empty list", body["items"])
			}
		}},
		{"one difference", "GET", "/v1/tools/instructions/diff?harness=codex", nil, 200, "", func(t *testing.T, body map[string]any) {
			items := rows(body, "items")
			after := base64.StdEncoding.EncodeToString([]byte("# Codex\n"))
			if len(items) != 1 || items[0]["harness"] != "codex" || items[0]["path"] != codex || items[0]["after"] != after {
				t.Fatalf("items = %v", body["items"])
			}
		}},
		{"unknown harness in diff", "GET", "/v1/tools/instructions/diff?harness=nope", nil, 400, "validation", nil},
		{"set", "PUT", "/v1/tools/instructions", map[string]any{"from": "own", "harnesses": []any{"claude", "codex"}}, 200, "", func(t *testing.T, _ map[string]any) {
			if set := lastSet(); set.From != atb.SkillSource(atb.SkillOwn) || !slices.Equal(set.Harnesses, []tbh.ID{tbh.Claude, tbh.Codex}) {
				t.Fatalf("set = %+v", set)
			}
		}},
		{"set off", "PUT", "/v1/tools/instructions", map[string]any{"off": true}, 200, "", func(t *testing.T, _ map[string]any) {
			if set := lastSet(); set.From != "" || len(set.Harnesses) != 0 {
				t.Fatalf("off = %+v", set)
			}
		}},
		{"set with no source", "PUT", "/v1/tools/instructions", map[string]any{}, 400, "validation", nil},
		{"import with no confirm", "POST", "/v1/tools/instructions/import", map[string]any{"harness": "claude"}, 400, "validation", func(t *testing.T, body map[string]any) {
			d := errDetails(body)
			plan, _ := d["plan"].(map[string]any)
			msg, _ := body["error"].(map[string]any)["message"].(string)
			if d["confirm_required"] != true || plan["from"] != claude || !strings.Contains(msg, "confirm: true") {
				t.Fatalf("reply = %v", body)
			}
		}},
		{"import dry run", "POST", "/v1/tools/instructions/import", map[string]any{"harness": "claude", "dry_run": true}, 200, "", nil},
		{"import with confirm", "POST", "/v1/tools/instructions/import", map[string]any{"harness": "claude", "confirm": true}, 200, "", func(t *testing.T, body map[string]any) {
			if body["harness"] != "claude" || !slices.Equal(bed.dry, []bool{true, true, false}) {
				t.Fatalf("reply = %v, imports = %v", body, bed.dry)
			}
		}},
		{"import of an unknown harness", "POST", "/v1/tools/instructions/import", map[string]any{"harness": "nope", "confirm": true}, 400, "validation", nil},
		{"scan", "POST", "/v1/tools/instructions/scan", map[string]any{"root": "/repo"}, 200, "", func(t *testing.T, body map[string]any) {
			last := bed.scans[len(bed.scans)-1]
			if body["root"] != "/repo" || last.Root != "/repo" || last.Fix || !last.DryRun || body["fixed"] != nil {
				t.Fatalf("scan = %v, options = %+v", body, last)
			}
		}},
		{"scan with fix and no confirm", "POST", "/v1/tools/instructions/scan", map[string]any{"root": "/repo", "fix": true}, 400, "validation", func(t *testing.T, body map[string]any) {
			d := errDetails(body)
			plan, _ := d["plan"].(map[string]any)
			if fixed, _ := plan["fixed"].([]any); d["confirm_required"] != true || plan["root"] != "/repo" || len(fixed) != 1 ||
				fixed[0].(map[string]any)["backup"] != "" {
				t.Fatalf("reply = %v", body)
			}
		}},
		{"scan with fix and confirm", "POST", "/v1/tools/instructions/scan", map[string]any{"root": "/repo", "fix": true, "confirm": true}, 200, "", func(t *testing.T, body map[string]any) {
			last := bed.scans[len(bed.scans)-1]
			fixed, _ := body["fixed"].([]any)
			if last.Root != "/repo" || !last.Fix || last.DryRun || len(fixed) != 1 ||
				fixed[0].(map[string]any)["backup"] != "/atb/backups/1/CLAUDE.md" {
				t.Fatalf("scan = %v, options = %+v", body, last)
			}
		}},
		{"scan with a relative root", "POST", "/v1/tools/instructions/scan", map[string]any{"root": "repo"}, 400, "validation", nil},
		{"scan with no root", "POST", "/v1/tools/instructions/scan", map[string]any{}, 400, "validation", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := doJSON(t, tc.method, base+tc.path, tc.body)
			if code != tc.want || (tc.code != "" && errCode(body) != tc.code) {
				t.Fatalf("got %d %v, want %d %s", code, body, tc.want, tc.code)
			}
			if tc.check != nil {
				tc.check(t, body)
			}
		})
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

func TestToolLoginOAuth(t *testing.T) {
	srv := mcpauthtest.New(t, mcpauthtest.Options{DCR: true})
	bed := &routeBed{
		rows: []atb.Row{{Name: "granola-mcp", Status: atb.StatusPresent, MCP: atb.MCPOAuth}},
		declared: map[string]atb.Declared{"granola-mcp": {Name: "granola-mcp",
			Spec: atb.ToolSpec{MCP: &atb.MCPSpec{URL: srv.MCPURL(), Auth: atb.MCPAuthOAuth}}}},
		logins: &routeLogins{},
	}
	_, _, base := startToolBedServer(t, bed.open)
	code, body, _ := doJSON(t, "POST", base+"/v1/tools/granola-mcp/login", nil)
	loginURL, _ := body["url"].(string)
	if code != 200 || loginURL == "" {
		t.Fatalf("login = %d %v", code, body)
	}
	ret, err := srv.Authorize(loginURL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(base + "/login/done?" + ret.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(page), "You are logged in to granola-mcp") {
		t.Fatalf("return = %d %s", resp.StatusCode, page)
	}
	// The file store of the temporary folder gets the token.
	store, err := mcpauth.OpenStore(atb.NewHome(home.ToolbedDir()).MCPAuth(), mcpauth.StoreOptions{Path: os.Getenv("PATH")})
	if err != nil {
		t.Fatal(err)
	}
	key, err := mcpauth.KeyFor(srv.MCPURL())
	if err != nil {
		t.Fatal(err)
	}
	client := mcpauth.NewClient(store, nil, mcpauth.Config{})
	if st, err := client.Status(key); err != nil || !st.LoggedIn {
		t.Fatalf("token status = %+v err %v", st, err)
	}
	// A second return is not open any more.
	if resp, err = http.Get(base + "/login/done?" + ret.RawQuery); err != nil {
		t.Fatal(err)
	}
	page, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 404 || !strings.Contains(string(page), "This login is not open") {
		t.Fatalf("second return = %d %s", resp.StatusCode, page)
	}
}

func TestToolLoginNeedsTerminal(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	bed := &routeBed{
		rows: []atb.Row{{Name: "himalaya", Version: "1.2.0", Path: "/bin/himalaya", Status: atb.StatusPresent}},
		declared: map[string]atb.Declared{"himalaya": {Name: "himalaya",
			Spec: atb.ToolSpec{Login: []string{"sh", "-c", "touch " + marker}}}},
		logins: &routeLogins{},
	}
	_, _, base := startToolBedServer(t, bed.open)
	code, body, _ := doJSON(t, "POST", base+"/v1/tools/himalaya/login", nil)
	msg, _ := body["error"].(map[string]any)["message"].(string)
	if code != 409 || errCode(body) != "conflict" || msg != "Log in from a terminal with toolbed login himalaya" {
		t.Fatalf("login = %d %v", code, body)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("login command ran: %v", err)
	}
}

func TestToolEnvSetNeverEchoes(t *testing.T) {
	bed := &routeBed{
		rows: []atb.Row{{Name: "slack-cli", Version: "1.4.2", Path: "/bin/slack-cli", Status: atb.StatusPresent, MCP: atb.MCPStdio}},
		declared: map[string]atb.Declared{"slack-cli": {Name: "slack-cli",
			Spec: atb.ToolSpec{MCP: &atb.MCPSpec{Command: []string{"slack-cli", "mcp"}, Env: []string{"SLACK_TOKEN"}}}}},
		logins: &routeLogins{},
	}
	s, _, base := startToolBedServer(t, bed.open)
	const value = "xoxb-do-not-echo"
	code, body, _ := doJSON(t, "PUT", base+"/v1/tools/slack-cli/env/SLACK_TOKEN", map[string]any{"value": value})
	raw, _ := json.Marshal(body)
	if code != 200 || strings.Contains(string(raw), value) || bed.logins.env["slack-cli/SLACK_TOKEN"] != value {
		t.Fatalf("set = %d %s env %v", code, body, bed.logins.env)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/tools/slack-cli", nil)
	raw, _ = json.Marshal(body)
	login, _ := body["login"].(map[string]any)
	if code != 200 || login["kind"] != "token" || strings.Contains(string(raw), value) {
		t.Fatalf("get = %d %s", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", base+"/v1/tools/slack-cli/env/OTHER", map[string]any{"value": "x"}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad key = %d %v", code, body)
	}
	// /mcp refuses a raw value and a value_file.
	reg := tools.NewRegistry(s)
	if res := reg.Call(t.Context(), "tool", "env_set", tools.Input{"name": "slack-cli", "key": "SLACK_TOKEN", "value": value}); res.Status != 400 || !strings.Contains(string(res.Body), "do not send the value") {
		t.Fatalf("mcp raw value = %+v %s", res, res.Body)
	}
	path := filepath.Join(t.TempDir(), "token.txt")
	if err := os.WriteFile(path, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := reg.Call(t.Context(), "tool", "env_set", tools.Input{"name": "slack-cli", "key": "SLACK_TOKEN", "value_file": path}); res.Status != 400 || !strings.Contains(string(res.Body), "value_file works only") {
		t.Fatalf("mcp remote value_file = %+v %s", res, res.Body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/tools/slack-cli/env/SLACK_TOKEN", nil); code != 200 {
		t.Fatalf("remove = %d %v", code, body)
	}
}

func startToolBedServer(t *testing.T, open func(context.Context, atb.Options) (toolbed.Bed, error)) (*api.Server, *toolbed.Service, string) {
	t.Helper()
	var st *store.Store
	s, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	_ = st
	tb := s.SetToolbed(toolbed.Options{Home: home.ToolbedDir(), Strict: true, Path: "/usr/bin", Open: open})
	return s, tb, base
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

func TestToolsUsedRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	for _, query := range []string{"", "?workspace=ws_none", "?workspace=ws_none&since=7d", "?since=168h"} {
		code, body, _ := doJSON(t, "GET", base+"/v1/tools/used"+query, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /v1/tools/used%s: %d %v", query, code, body)
		}
		if since, _ := body["since"].(string); since == "" {
			t.Fatalf("GET /v1/tools/used%s: since is absent: %v", query, body)
		}
		for _, key := range []string{"tools", "workspaces"} {
			if _, ok := body[key].([]any); !ok {
				t.Fatalf("GET /v1/tools/used%s: %s = %v, want a list", query, key, body[key])
			}
		}
	}
	for _, query := range []string{"?since=abc", "?since=0d", "?since=-1h"} {
		code, body, _ := doJSON(t, "GET", base+"/v1/tools/used"+query, nil)
		if code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Fatalf("GET /v1/tools/used%s: %d %v, want 400 validation", query, code, body)
		}
	}
}
