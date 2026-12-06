package cli

import (
	"bytes"
	"encoding/json"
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
	status int
	reply  string
}

func TestArtifactPutDirBatches(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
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
}

func TestArtifactPutOneFileForms(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	s := newArtifactServer(t)
	file := filepath.Join(t.TempDir(), "app.js")
	if err := os.WriteFile(file, []byte("1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		args []string
		in   string
		want func(map[string]any) bool
	}{
		{"path with from", []string{"--from", file, "--path", "lib/app.js"}, "", func(b map[string]any) bool {
			f, _ := b["files"].([]any)
			return len(f) == 1 && f[0].(map[string]any)["path"] == "lib/app.js" && b["content_base64"] == nil
		}},
		{"path with stdin", []string{"--path", "x.txt"}, "hi", func(b map[string]any) bool {
			f, _ := b["files"].([]any)
			return len(f) == 1 && f[0].(map[string]any)["content_base64"] == "aGk="
		}},
		{"remove only", []string{"--remove", "a.js", "--base", "2"}, "", func(b map[string]any) bool {
			return b["files"] == nil && b["content_base64"] == nil && b["base"] == float64(2)
		}},
		{"mode with from", []string{"--from", file, "--mode", "replace"}, "", func(b map[string]any) bool {
			f, _ := b["files"].([]any)
			return len(f) == 1 && f[0].(map[string]any)["path"] == "app.js" && b["mode"] == "replace"
		}},
		{"shorthand", []string{"--from", file}, "", func(b map[string]any) bool {
			return b["files"] == nil && b["file_name"] == "app.js" && b["mode"] == nil
		}},
	} {
		s.posts = nil
		stdin(t, c.in)
		if _, err := runCLI(t, s.client(), append([]string{"artifact", "put", "site"}, c.args...)...); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(s.posts) != 1 || !c.want(s.posts[0]) {
			t.Errorf("%s: %v", c.name, s.posts)
		}
	}
	stdin(t, "x")
	if _, err := runCLI(t, s.client(), "artifact", "put", "site", "--mode", "replace"); err == nil {
		t.Error("--mode with no file must fail")
	}
}

func TestArtifactEditFlags(t *testing.T) {
	s := newArtifactServer(t)
	edits := filepath.Join(t.TempDir(), "edits.json")
	if err := os.WriteFile(edits, []byte(`[{"old":"f1","new":"g1"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, s.client(), "artifact", "edit", "site@3", "--path", "app.js", "--edits", edits,
		"--old", "a", "--new", "b", "--old", "c", "--new", "d", "--base-rev", "2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "saved site@1") || len(s.posts) != 1 || s.paths[0] != "POST /v1/artifacts/site/edit" {
		t.Fatalf("out %q paths %v", out, s.paths)
	}
	b, _ := json.Marshal(s.posts[0]["edits"])
	if string(b) != `[{"new":"g1","old":"f1"},{"new":"b","old":"a"},{"new":"d","old":"c"}]` {
		t.Fatalf("edits = %s", b)
	}
	if s.posts[0]["base"] != float64(3) || s.posts[0]["base_rev"] != float64(2) || s.posts[0]["path"] != "app.js" {
		t.Fatalf("body = %v", s.posts[0])
	}
	for _, bad := range [][]string{
		{"edit", "site", "--old", "a", "--new", "b"},                              // no base
		{"edit", "site", "--base", "1", "--old", "a"},                             // old without new
		{"edit", "site", "--base", "1"},                                           // no edits
		{"edit", "site", "--base", "1", "--old", "a", "--new", "b", "--old", "c"}, // unpaired
	} {
		s.posts = nil
		if _, err := runCLI(t, s.client(), append([]string{"artifact"}, bad...)...); err == nil || len(s.posts) != 0 {
			t.Errorf("%v: err %v, %d POSTs", bad, err, len(s.posts))
		}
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
}

func TestArtifactFilesAndCat(t *testing.T) {
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.EscapedPath())
		if strings.HasSuffix(r.URL.Path, "/files") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"path":"index.html","sha256":"x","size_bytes":4,"mime":"text/html"},{"path":"app.js","sha256":"y","size_bytes":2,"mime":"text/javascript"}],"entry":"index.html"}`))
			return
		}
		_, _ = w.Write([]byte("body"))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "artifact", "files", "site@2")
	if err != nil || !strings.Contains(out, "index.html") || !strings.Contains(out, "yes") {
		t.Fatalf("files: %q %v", out, err)
	}
	if out, err = runCLI(t, client, "artifact", "cat", "site@2", "assets/a b.svg"); err != nil || out != "body" {
		t.Fatalf("cat: %q %v", out, err)
	}
	want := []string{"/v1/artifacts/site/versions/2/files", "/v1/artifacts/site/versions/2/files/assets/a%20b.svg"}
	if len(gotPaths) != 2 || gotPaths[0] != want[0] || gotPaths[1] != want[1] {
		t.Fatalf("paths %v", gotPaths)
	}
}

func TestArtifactLink(t *testing.T) {
	s := newArtifactServer(t)
	s.status = http.StatusOK
	s.reply = `{"url":"/a/tok.sig/","entry":"index.html","expires_at":"2026-12-06T10:00:00Z"}`
	out, err := runCLI(t, s.client(), "artifact", "link", "site@2")
	if err != nil || strings.TrimSpace(out) != s.srv.URL+"/a/tok.sig/" || s.paths[0] != "POST /v1/artifacts/site/versions/2/link" {
		t.Fatalf("out %q paths %v err %v", out, s.paths, err)
	}
	if out, err = runCLI(t, s.client(), "artifact", "link", "site", "--json"); err != nil || !strings.Contains(out, s.srv.URL+"/a/tok.sig/") ||
		s.paths[1] != "POST /v1/artifacts/site/versions/latest/link" {
		t.Fatalf("json %q paths %v err %v", out, s.paths, err)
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

// stdin makes os.Stdin read text until the end of the test.
func stdin(t *testing.T, text string) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	prev := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = prev; _ = f.Close() })
}
