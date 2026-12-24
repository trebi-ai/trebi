package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// artifactServer records the POST bodies of a save or an edit.
type artifactServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	posts  []map[string]any
	paths  []string
	spaces []string // the workspace query of each request
	status int
	reply  string
}

func TestArtifactPutDirBatches(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	t.Setenv("TREBI_RUN_ID", "")
	prev := artifactBatchBytes
	artifactBatchBytes = 1 << 20
	t.Cleanup(func() { artifactBatchBytes = prev })

	dir := t.TempDir()
	chunk := bytes.Repeat([]byte("x"), 400<<10)
	for _, name := range []string{"a.bin", "b.bin", "c/d.bin"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), chunk, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, skip := range []string{".git/HEAD", "node_modules/x/index.js"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, skip)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, skip), []byte("skip"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := newArtifactServer(t)
	if _, err := runCLI(t, s.client(), "artifact", "put", "site", "--dir", dir, "--base", "1", "--mode", "replace", "--remove", "old.js"); err != nil {
		t.Fatal(err)
	}
	if len(s.posts) != 2 {
		t.Fatalf("%d POSTs, want 2", len(s.posts))
	}
	for i, p := range s.posts {
		if p["base"] != float64(1) {
			t.Errorf("POST %d: base = %v", i, p["base"])
		}
	}
	files := func(i int) int { return len(s.posts[i]["files"].([]any)) }
	if files(0) != 2 || files(1) != 1 {
		t.Fatalf("files per POST: %d and %d", files(0), files(1))
	}
	if s.posts[0]["mode"] != "replace" || s.posts[0]["remove"] == nil {
		t.Errorf("first POST: %v", s.posts[0])
	}
	if s.posts[1]["mode"] != "patch" || s.posts[1]["remove"] != nil {
		t.Errorf("second POST: %v", s.posts[1])
	}

	// An app bundle goes in one request, also over artifactBatchBytes: each save runs the check of the app on the whole bundle.
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := t.TempDir()
	for _, name := range []string{"a.bin", "b.bin", "c/d.bin"} {
		write(app, name, string(chunk))
	}
	write(app, "trebi.json", `{"schema":"trebi-app/1","kind":"app","title":"Site","entry":"index.html"}`)
	s.posts = nil
	if _, err := runCLI(t, s.client(), "artifact", "put", "site", "--dir", app); err != nil {
		t.Fatal(err)
	}
	if len(s.posts) != 1 || files(0) != 4 {
		t.Fatalf("an app folder: %d POSTs, want 1 with the 4 files: %v", len(s.posts), s.posts)
	}
	// A bundle over appBundleMaxBytes fails before a request goes out.
	big, err := os.Create(filepath.Join(app, "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err = big.Truncate(appBundleMaxBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err = big.Close(); err != nil {
		t.Fatal(err)
	}
	s.posts = nil
	_, err = runCLI(t, s.client(), "artifact", "put", "site", "--dir", app)
	if err == nil || !strings.Contains(err.Error(), "an app bundle must be one save of at most 46 MiB; remove large files or put them in the data folder") {
		t.Fatalf("a bundle over the limit: %v", err)
	}
	if len(s.posts) != 0 {
		t.Fatalf("%d requests went out for a bundle over the limit", len(s.posts))
	}
}

// The assistant has a run token but no run, so the daemon cannot read its
// paths: it sends the bytes. A run sends the paths.
func TestArtifactPutPathsOnlyInRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.txt")
	for _, c := range []struct {
		name, runID string
		args        []string
		want        func(map[string]any) bool
	}{
		{"assistant dir", "", []string{"--dir", dir}, func(b map[string]any) bool {
			f, _ := b["files"].([]any)
			return b["from_dir"] == nil && len(f) == 1 && f[0].(map[string]any)["content_base64"] == "aGk="
		}},
		{"assistant from", "", []string{"--from", file}, func(b map[string]any) bool {
			return b["from_path"] == nil && b["content_base64"] == "aGk="
		}},
		{"assistant path", "", []string{"--from", file, "--path", "b.txt"}, func(b map[string]any) bool {
			f, _ := b["files"].([]any)
			return len(f) == 1 && f[0].(map[string]any)["from_path"] == nil && f[0].(map[string]any)["content_base64"] == "aGk="
		}},
		{"run dir", "run_1", []string{"--dir", dir}, func(b map[string]any) bool {
			return b["from_dir"] == dir && b["files"] == nil
		}},
		{"run from", "run_1", []string{"--from", file}, func(b map[string]any) bool {
			return b["from_path"] == file && b["content_base64"] == nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TREBI_RUN_TOKEN", "tok")
			t.Setenv("TREBI_RUN_ID", c.runID)
			s := newArtifactServer(t)
			if _, err := runCLI(t, s.client(), append([]string{"artifact", "put", "site"}, c.args...)...); err != nil {
				t.Fatal(err)
			}
			if len(s.posts) != 1 || !c.want(s.posts[0]) {
				t.Fatalf("posts = %v", s.posts)
			}
		})
	}
}

func TestArtifactStaleHint(t *testing.T) {
	s := newArtifactServer(t)
	s.status = http.StatusConflict
	s.reply = `{"error":{"code":"stale","message":"x","details":{"latest":4,"rev":3}}}`
	_, err := runCLI(t, s.client(), "artifact", "edit", "site", "--base", "4", "--old", "a", "--new", "b")
	if err == nil || !strings.Contains(err.Error(), "--base 4 --base-rev 3") {
		t.Fatalf("err = %v", err)
	}
	s.reply = `{"error":{"code":"stale","message":"x","details":{"latest":5}}}`
	_, err = runCLI(t, s.client(), "artifact", "edit", "site", "--base", "4", "--old", "a", "--new", "b")
	if err == nil || !strings.Contains(err.Error(), "version 5 is newer") {
		t.Fatalf("err = %v", err)
	}
	// The reply of a refused app check shows the step and its output.
	s.status = http.StatusUnprocessableEntity
	s.reply = `{"error":{"code":"invalid","message":"app check lint failed: F401 unused import","details":{"fields":[{"field":"check.lint","message":"F401 unused import"}],` +
		`"checks":{"passed":false,"steps":[{"step":"lint","status":"fail","command":"uv run --frozen ruff check","exit_code":1,"output":"F401 unused import","took_ms":12}],"took_ms":12}}}}`
	_, err = runCLI(t, s.client(), "artifact", "edit", "site", "--base", "4", "--old", "a", "--new", "b")
	if want := "the app check refused this version: lint failed\nF401 unused import\nFix it and save again."; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want the text %q", err, want)
	}
}

func newArtifactServer(t *testing.T) *artifactServer {
	t.Helper()
	s := &artifactServer{status: http.StatusCreated,
		reply: `{"artifact":{"id":"art_1","name":"site"},"version":{"n":1,"rev":1}}`}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.posts = append(s.posts, body)
		s.paths = append(s.paths, r.Method+" "+r.URL.Path)
		s.spaces = append(s.spaces, r.URL.Query().Get("workspace"))
		status, reply := s.status, s.reply
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *artifactServer) client() *APIClient {
	return &APIClient{base: s.srv.URL, httpClient: s.srv.Client()}
}

func TestArtifactExportCommand(t *testing.T) {
	var gotPath, gotFormat string
	reply := "# Plan\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPath, gotFormat = r.Method+" "+r.URL.Path, fmt.Sprint(body["format"])
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "artifact", "export", "plan@2")
	if err != nil || out != reply || gotPath != "POST /v1/artifacts/plan/versions/2/export" || gotFormat != "md" {
		t.Fatalf("md: %q %q %q %v", out, gotPath, gotFormat, err)
	}
	if _, err = runCLI(t, client, "artifact", "export", "plan", "--format", "docx"); err == nil {
		t.Fatal("docx without --out must fail")
	}
	reply = "PK\x03\x04zip"
	if _, err = runCLI(t, client, "artifact", "export", "plan"); err == nil || !strings.Contains(err.Error(), "zip") {
		t.Fatalf("zip to stdout: %v", err)
	}
	file := filepath.Join(t.TempDir(), "plan.docx")
	if _, err = runCLI(t, client, "artifact", "export", "plan", "--format", "docx", "-o", file); err != nil || gotFormat != "docx" {
		t.Fatalf("docx: %q %v", gotFormat, err)
	}
	if b, _ := os.ReadFile(file); string(b) != reply {
		t.Fatalf("file = %q", b)
	}
}

// TestArtifactRootWorkspace: the -w before "artifact" reaches the request,
// and the -w after the command wins over it.
func TestArtifactRootWorkspace(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	t.Setenv("TREBI_WORKSPACE", "")
	s := newArtifactServer(t)
	s.status, s.reply = http.StatusOK, `{"format":"md","version":1,"content":"# Cars\n"}`
	if _, err := runCLI(t, s.client(), "-w", "ws1", "artifact", "render", "cars"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, s.client(), "-w", "ws1", "artifact", "render", "cars", "-w", "ws2"); err != nil {
		t.Fatal(err)
	}
	if len(s.spaces) != 2 || s.spaces[0] != "ws1" || s.spaces[1] != "ws2" {
		t.Fatalf("workspaces = %v", s.spaces)
	}
}
