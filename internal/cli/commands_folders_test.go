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

	"github.com/urfave/cli/v3"
)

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
	if !strings.Contains(out, "✓ Linked") || !strings.Contains(out, "New sessions get: pointer.") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestFoldersSetNeedsOwnLink(t *testing.T) {
	parent := t.TempDir()
	parentReal, err := filepath.EvalSymlinks(parent)
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "marketing-queries")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	childReal, err := filepath.EvalSymlinks(child)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query().Get("path")
		if q != "" {
			_, _ = w.Write([]byte(`{"items":[],"truncated":false}`))
			return
		}
		row := map[string]any{
			"id": "fld_1", "workspace_id": "ws1", "workspace": "sling", "path": parentReal,
			"name": filepath.Base(parentReal), "agent_id": "agt_1", "agent": "sling-coder",
			"agent_state": "ok", "context": "pointer", "revision": 1,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{row}, "truncated": false})
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	_, err = runFoldersCLI(t, client, "workspace", "folders", "set", childReal, "--context", "matches")
	if err == nil {
		t.Fatal("expected error for a folder with no own link")
	}
	if !strings.Contains(err.Error(), "This folder has no own link.") || !strings.Contains(err.Error(), parentReal) {
		t.Fatalf("err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || !strings.HasPrefix(paths[0], "/v1/linked-folders?path=") || paths[1] != "/v1/linked-folders?" {
		t.Fatalf("requests = %v", paths)
	}
}

func TestFoldersLsShowsHome(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	folder := filepath.Join(homeDir, "Projects", "sling-workspace")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/linked-folders" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		row := map[string]any{
			"id": "fld_1", "workspace_id": "ws1", "workspace": "sling", "path": folder,
			"name": "sling-workspace", "agent_id": "agt_1", "agent": "sling-coder",
			"agent_state": "ok", "context": "pointer", "revision": 1,
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{row}, "truncated": false})
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runFoldersCLI(t, client, "workspace", "folders", "ls", "--all")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"FOLDER", "AGENT", "CONTEXT", "~/Projects/sling-workspace", "sling-coder", "pointer"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, homeDir) {
		t.Fatalf("home prefix not shortened:\n%s", out)
	}
}
