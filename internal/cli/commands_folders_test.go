package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestFoldersAddUsesCwd(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	wantPath, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var gotPath, gotMethod, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/v1/linked-folders/apps" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"apps": []any{
				map[string]any{"name": "claude", "label": "Claude Code", "state": "on"},
				map[string]any{"name": "codex", "label": "Codex", "state": "on"},
				map[string]any{"name": "gemini", "label": "Gemini CLI", "state": "unsupported"},
			}})
			return
		}
		gotMethod, gotURL = r.Method, r.URL.Path
		var body struct {
			Path    string `json:"path"`
			Agent   string `json:"agent"`
			Context string `json:"context"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPath = body.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "fld_1", "workspace_id": "ws1", "workspace": "sling", "path": body.Path,
			"name": filepath.Base(body.Path), "agent_id": "agt_1", "agent": body.Agent,
			"agent_state": "ok", "context": "pointer", "revision": 1,
		})
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runFoldersCLI(t, client, "workspace", "folders", "add", "-w", "sling", "--agent", "sling-coder")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotMethod != http.MethodPost || gotURL != "/v1/workspaces/sling/linked-folders" {
		t.Fatalf("request %s %s", gotMethod, gotURL)
	}
	if gotPath != wantPath {
		t.Fatalf("path = %q, want cwd %q", gotPath, wantPath)
	}
	if !strings.Contains(out, "✓ Linked") || !strings.Contains(out, "New sessions get: pointer. Claude Code and Codex get it.") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestFolderHookClaudeOutput(t *testing.T) {
	var gotPath, gotApp, gotEvent, gotMessage string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/linked-folders/resolve" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		gotPath, gotApp, gotEvent, gotMessage = q.Get("path"), q.Get("app"), q.Get("event"), q.Get("message")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path":"/tmp/project","folder":null,"context":"pointer","text":"Trebi: this folder is linked.","tokens":10}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	dir := t.TempDir()
	payload := `{"cwd":"` + dir + `","hook_event_name":"SessionStart","source":"startup","session_id":"s1"}`
	out, err := runFolderHookCLI(t, client, payload, "workspace", "folders", "hook", "--app", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "Trebi: this folder is linked." {
		t.Fatalf("output = %q", out)
	}
	if gotPath != dir || gotApp != "claude" || gotEvent != "start" || gotMessage != "" {
		t.Fatalf("query path=%q app=%q event=%q message=%q", gotPath, gotApp, gotEvent, gotMessage)
	}
}

func TestFolderHookCodexOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path":"/tmp/project","folder":null,"context":"pointer","text":"Trebi: this folder is linked.","tokens":10}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	dir := t.TempDir()
	payload := `{"cwd":"` + dir + `","hook_event_name":"SessionStart","source":"startup","session_id":"s1"}`
	out, err := runFolderHookCLI(t, client, payload, "workspace", "folders", "hook", "--app", "codex")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout is not JSON: %q: %v", out, err)
	}
	if got.HookSpecificOutput.HookEventName != "SessionStart" || got.HookSpecificOutput.AdditionalContext != "Trebi: this folder is linked." {
		t.Fatalf("output = %q", out)
	}
}

func TestFolderHookTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	dir := t.TempDir()
	payload := `{"cwd":"` + dir + `","hook_event_name":"SessionStart"}`
	start := time.Now()
	out, err := runFolderHookCLI(t, client, payload, "workspace", "folders", "hook", "--app", "claude")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if out != "" {
		t.Fatalf("output = %q, want empty", out)
	}
	if elapsed >= waittest.D(time.Second) {
		t.Fatalf("hook took %v, want less than %v", elapsed, waittest.D(time.Second))
	}
}

func TestFolderHookDaemonDown(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	var buf bytes.Buffer
	app := NewApp(Options{})
	app.Reader = strings.NewReader(`{"cwd":"` + dir + `","hook_event_name":"SessionStart"}`)
	app.Writer = &buf
	app.ErrWriter = &buf
	err := app.Run(context.Background(), []string{"trebi", "workspace", "folders", "hook", "--app", "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("output = %q, want empty", buf.String())
	}
}

func runFoldersCLI(t *testing.T, client *APIClient, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	app := NewApp(Options{})
	app.Writer = &buf
	app.ErrWriter = &buf
	prev := app.Before
	app.Before = func(ctx context.Context, c *cli.Command) (context.Context, error) {
		if prev != nil {
			ctx, _ = prev(ctx, c)
		}
		st := appStateFor(c)
		st.client = client
		st.clientErr = nil
		st.localClient = client
		st.localClientErr = nil
		return ctx, nil
	}
	err := app.Run(context.Background(), append([]string{"trebi"}, args...))
	return buf.String(), err
}

func runFolderHookCLI(t *testing.T, client *APIClient, input string, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	app := NewApp(Options{})
	app.Reader = strings.NewReader(input)
	app.Writer = &buf
	app.ErrWriter = &buf
	prev := app.Before
	app.Before = func(ctx context.Context, c *cli.Command) (context.Context, error) {
		if prev != nil {
			ctx, _ = prev(ctx, c)
		}
		st := appStateFor(c)
		st.client = client
		st.clientErr = nil
		st.localClient = client
		st.localClientErr = nil
		return ctx, nil
	}
	err := app.Run(context.Background(), append([]string{"trebi"}, args...))
	return buf.String(), err
}
