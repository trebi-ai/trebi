package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFoldersShow(t *testing.T) {
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	const pointer = `Trebi: this folder is linked to the Trebi workspace "sling".`
	const match = "Trebi: 1 note matches \"acme timeout\" (sling-coder 1), newest Dec 12.\nSearch them: trebi recall \"acme timeout\" -w sling"
	var gotMessage, gotPath, gotContext string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/linked-folders/resolve" {
			http.NotFound(w, r)
			return
		}
		gotPath = r.URL.Query().Get("path")
		gotMessage = r.URL.Query().Get("message")
		gotContext = r.URL.Query().Get("context")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("none") == "1" {
			return
		}
		if filepath.Clean(gotPath) == filepath.Join(real, "nolink") {
			_ = json.NewEncoder(w).Encode(map[string]any{"path": gotPath, "folder": nil, "context": "none", "text": "", "tokens": 0})
			return
		}
		res := map[string]any{
			"path": real, "context": "pointer", "text": pointer, "tokens": 150,
			"folder": map[string]any{
				"id": "fld_1", "workspace_id": "ws1", "workspace": "sling", "path": real,
				"name": filepath.Base(real), "agent_id": "agt_1", "agent": "sling-coder",
				"agent_state": "ok", "context": "pointer", "revision": 1,
			},
		}
		if gotMessage != "" {
			res["match"] = match
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	out, err := runFoldersCLI(t, client, "workspace", "folders", "show", real)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != real {
		t.Fatalf("path = %q, want %q", gotPath, real)
	}
	for _, want := range []string{
		"→ sling (main agent sling-coder) · pointer · about 150 tokens",
		pointer,
		"No match line: the level is pointer.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	out, err = runFoldersCLI(t, client, "workspace", "folders", "show", real, "--message", "the acme timeout is back")
	if err != nil {
		t.Fatal(err)
	}
	if gotMessage != "the acme timeout is back" {
		t.Fatalf("message = %q", gotMessage)
	}
	for _, want := range []string{"Match line:", match} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "No match line") {
		t.Fatalf("match output has a no-match line:\n%s", out)
	}

	out, err = runFoldersCLI(t, client, "workspace", "folders", "show", real, "--context", "full")
	if err != nil {
		t.Fatal(err)
	}
	if gotContext != "full" {
		t.Fatalf("context = %q", gotContext)
	}

	nolink := filepath.Join(real, "nolink")
	if err := os.MkdirAll(nolink, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = runFoldersCLI(t, client, "workspace", "folders", "show", nolink)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No link covers this folder.") {
		t.Fatalf("no link output:\n%s", out)
	}
}
