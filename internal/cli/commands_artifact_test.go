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

	"github.com/urfave/cli/v3"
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

func TestArtifactPutOneFileForms(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	t.Setenv("TREBI_RUN_ID", "")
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
	// The reply of a refused app check shows the step and its output.
	s.status = http.StatusUnprocessableEntity
	s.reply = `{"error":{"code":"invalid","message":"app check lint failed: F401 unused import","details":{"fields":[{"field":"check.lint","message":"F401 unused import"}],` +
		`"checks":{"passed":false,"steps":[{"step":"lint","status":"fail","command":"uv run --frozen ruff check","exit_code":1,"output":"F401 unused import","took_ms":12}],"took_ms":12}}}}`
	_, err = runCLI(t, s.client(), "artifact", "edit", "site", "--base", "4", "--old", "a", "--new", "b")
	if want := "the app check refused this version: lint failed\nF401 unused import\nFix it, run `trebi app check <dir>`, and save again."; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want the text %q", err, want)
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

// TestArtifactLinkPrintsHostURL prints the host page of the link as well as
// its content link.
func TestArtifactLinkPrintsHostURL(t *testing.T) {
	s := newArtifactServer(t)
	s.status = http.StatusOK
	s.reply = `{"url":"/a/tok.sig/","host_url":"/h/tok.sig/","entry":"index.html","expires_at":"2026-12-06T10:00:00Z"}`
	out, err := runCLI(t, s.client(), "artifact", "link", "site@2")
	if err != nil {
		t.Fatal(err)
	}
	if want := s.srv.URL + "/a/tok.sig/\n" + s.srv.URL + "/h/tok.sig/\n"; out != want {
		t.Fatalf("out %q, want %q", out, want)
	}
	out, err = runCLI(t, s.client(), "artifact", "link", "site", "--json")
	if err != nil || !strings.Contains(out, `"host_url": "/h/tok.sig/"`) {
		t.Fatalf("json %q err %v", out, err)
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

func TestArtifactCommentCommands(t *testing.T) {
	s := newArtifactServer(t)
	s.status = http.StatusCreated
	s.reply = `{"id":"cmt_1","state":"open"}`
	out, err := runCLI(t, s.client(), "artifact", "comment", "add", "plan@2", "Check this.", "--quote", "ten percent", "--block", "rev", "--send")
	if err != nil || strings.TrimSpace(out) != "cmt_1" || s.paths[0] != "POST /v1/artifacts/plan/comments" {
		t.Fatalf("add: %q %v %v", out, s.paths, err)
	}
	anchor, _ := s.posts[0]["anchor"].(map[string]any)
	if s.posts[0]["version"] != float64(2) || s.posts[0]["send"] != true || anchor["quote"] != "ten percent" || anchor["block"] != "rev" {
		t.Fatalf("add body: %v", s.posts[0])
	}
	if _, err = runCLI(t, s.client(), "artifact", "comment", "reply", "plan", "cmt_1", "Fixed."); err != nil ||
		s.posts[1]["parent_id"] != "cmt_1" || s.posts[1]["text"] != "Fixed." || s.posts[1]["anchor"] != nil {
		t.Fatalf("reply: %v %v", s.posts[1], err)
	}
	s.status, s.reply = http.StatusOK, `{"id":"cmt_1","state":"resolved"}`
	if out, err = runCLI(t, s.client(), "artifact", "comment", "resolve", "plan", "cmt_1"); err != nil ||
		!strings.Contains(out, "resolved") || s.paths[2] != "PATCH /v1/artifacts/plan/comments/cmt_1" || s.posts[2]["state"] != "resolved" {
		t.Fatalf("resolve: %q %v %v", out, s.paths, err)
	}
	if _, err = runCLI(t, s.client(), "artifact", "comment", "resolve", "plan", "cmt_1", "--reopen"); err != nil || s.posts[3]["state"] != "open" {
		t.Fatalf("reopen: %v %v", s.posts[3], err)
	}
	s.reply = `{"items":[{"id":"cmt_1","state":"open","author_kind":"user","author":"owner","anchor":{"quote":"ten percent"},"text":"Check this.","orphaned":true},` +
		`{"id":"cmt_2","parent_id":"cmt_1","state":"open","author_kind":"agent","author":"bot","anchor":{"quote":"ten percent"},"text":"Fixed."}]}`
	if out, err = runCLI(t, s.client(), "artifact", "comment", "ls", "plan@3", "--state", "open"); err != nil ||
		s.paths[4] != "GET /v1/artifacts/plan/comments" || !strings.Contains(out, "orphaned") || !strings.Contains(out, "agent:bot") {
		t.Fatalf("ls: %q %v %v", out, s.paths, err)
	}
	s.reply = `{"deleted":"cmt_1"}`
	if _, err = runCLI(t, s.client(), "artifact", "comment", "rm", "plan", "cmt_1"); err != nil || s.paths[5] != "DELETE /v1/artifacts/plan/comments/cmt_1" {
		t.Fatalf("rm: %v %v", s.paths, err)
	}
	if _, err = runCLI(t, s.client(), "artifact", "comment", "add", "plan"); err == nil {
		t.Fatal("add without text must fail")
	}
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

// TestArtifactExportDir: --dir runs the export of the trebi-artifacts CLI
// in-process, so it works with no daemon. Without --dir the command still
// calls the API.
func TestArtifactExportDir(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "doc.md"), []byte("# Plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "plan.md")
	if _, err := runCLI(t, nil, "artifact", "export", "--dir", dir, "--format", "md", "-o", file); err != nil {
		t.Fatalf("export --dir with no daemon: %v", err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "# Plan\n" {
		t.Fatalf("file %q %v", b, err)
	}
	html := filepath.Join(t.TempDir(), "plan.html")
	if _, err := runCLI(t, nil, "artifact", "export", "--dir", dir, "-f", "html", "-o", html); err != nil {
		t.Fatalf("export --dir html: %v", err)
	}
	if b, err := os.ReadFile(html); err != nil || !bytes.HasPrefix(b, []byte("<!doctype html>")) {
		t.Fatalf("html %q %v", b, err)
	}

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		_, _ = w.Write([]byte("# Plan\n"))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	if _, err := runCLI(t, client, "artifact", "export", "plan@2"); err != nil || gotPath != "POST /v1/artifacts/plan/versions/2/export" {
		t.Fatalf("export without --dir: %q %v", gotPath, err)
	}
}

// TestArtifactRenderDir: --dir fills the report of a folder in-process, so it
// works with no daemon. --format and --json are for a saved artifact.
func TestArtifactRenderDir(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	dir := t.TempDir()
	files := map[string]string{
		"trebi.json":     `{"type":"doc","entry":"report.md","report":{"subject":"Cars in {{.city}}"}}`,
		"report.md":      "# Cars\n",
		"report.md.tmpl": "# Cars in {{.city}}\n",
		"schema.json":    `{"type":"object","properties":{"city":{"type":"string"}}}`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(t.TempDir(), "cars.json")
	if err := os.WriteFile(data, []byte(`{"city":"Sé"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, nil, "artifact", "render", "--dir", dir, "--data", data)
	if err != nil || !strings.Contains(out, "subject: Cars in Sé\n") || !strings.Contains(out, "# Cars in Sé") {
		t.Fatalf("render --dir: %q %v", out, err)
	}
	file := filepath.Join(t.TempDir(), "cars.md")
	if out, err = runCLI(t, nil, "artifact", "render", "--dir", dir, "--data", data, "-o", file); err != nil || !strings.Contains(out, "wrote "+file) {
		t.Fatalf("render --dir -o: %q %v", out, err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "# Cars in Sé\n" {
		t.Fatalf("file %q %v", b, err)
	}
	if _, err = runCLI(t, nil, "artifact", "render", "--dir", dir, "--data", data, "--format", "html"); err == nil || !strings.Contains(err.Error(), "--format") {
		t.Fatalf("--format with --dir: %v", err)
	}
	if _, err = runCLI(t, nil, "artifact", "render", "--dir", dir, "--data", data, "--json"); err == nil || !strings.Contains(err.Error(), "--json") {
		t.Fatalf("--json with --dir: %v", err)
	}
}

// TestArtifactCheckOffline: artifact check is a stateless command of the
// trebi-artifacts CLI, so it works with no daemon.
func TestArtifactCheckOffline(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, nil, "artifact", "check", dir); err != nil {
		t.Fatalf("check with no daemon: %v", err)
	}
	if _, err := runCLI(t, nil, "artifact", "check", dir, "--json"); err != nil {
		t.Fatalf("check --json with no daemon: %v", err)
	}
}

// TestArtifactCommandNames: no two artifact subcommands share a name.
func TestArtifactCommandNames(t *testing.T) {
	var artifact *cli.Command
	for _, c := range NewApp(Options{}).Commands {
		if c.Name == "artifact" {
			artifact = c
			break
		}
	}
	if artifact == nil {
		t.Fatal("no artifact command")
	}
	seen := map[string]bool{}
	for _, c := range artifact.Commands {
		for _, name := range append([]string{c.Name}, c.Aliases...) {
			if seen[name] {
				t.Fatalf("two artifact subcommands share the name %q", name)
			}
			seen[name] = true
		}
	}
}

func TestArtifactPutData(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	t.Setenv("TREBI_RUN_ID", "")
	s := newArtifactServer(t)
	dir := t.TempDir()
	yml, list := filepath.Join(dir, "cars.yaml"), filepath.Join(dir, "list.json")
	if err := os.WriteFile(yml, []byte("city: Lapa\ncars: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, []byte("[1]"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, s.client(), "artifact", "put", "cars", "--data", yml, "--note", "daily")
	if err != nil || s.paths[0] != "POST /v1/artifacts/cars/fill" || !strings.Contains(out, "saved site@1") {
		t.Fatalf("fill: %q %v %v", out, s.paths, err)
	}
	data, _ := s.posts[0]["data"].(map[string]any)
	if data["city"] != "Lapa" || s.posts[0]["note"] != "daily" {
		t.Fatalf("body: %v", s.posts[0])
	}
	if _, err = runCLI(t, s.client(), "artifact", "put", "cars", "--data", list); err == nil || !strings.Contains(err.Error(), "object") {
		t.Fatalf("list data: %v", err)
	}
	if _, err = runCLI(t, s.client(), "artifact", "put", "cars", "--data", yml, "--mode", "replace"); err == nil || !strings.Contains(err.Error(), "--mode") {
		t.Fatalf("data with mode: %v", err)
	}
	if len(s.posts) != 1 {
		t.Fatalf("%d POSTs, want 1", len(s.posts))
	}
}

func TestArtifactRender(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	s := newArtifactServer(t)
	s.status, s.reply = http.StatusOK, `{"format":"md","version":2,"subject":"Cars","to":["ana@example.com"],"no_data":false,"content":"# Cars\n"}`
	data := filepath.Join(t.TempDir(), "cars.json")
	if err := os.WriteFile(data, []byte(`{"city":"Sé"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, s.client(), "artifact", "render", "cars@2", "--data", data)
	if err != nil || out != "# Cars\n" || s.paths[0] != "POST /v1/artifacts/cars/versions/2/render" {
		t.Fatalf("render: %q %v %v", out, s.paths, err)
	}
	if d, _ := s.posts[0]["data"].(map[string]any); d["city"] != "Sé" || s.posts[0]["format"] != "md" {
		t.Fatalf("body: %v", s.posts[0])
	}
	file := filepath.Join(t.TempDir(), "cars.html")
	if _, err = runCLI(t, s.client(), "artifact", "render", "cars", "-f", "html", "-o", file); err != nil ||
		s.paths[1] != "POST /v1/artifacts/cars/versions/latest/render" || s.posts[1]["format"] != "html" || s.posts[1]["data"] != nil {
		t.Fatalf("html: %v %v %v", s.paths, s.posts[1], err)
	}
	if b, _ := os.ReadFile(file); string(b) != "# Cars\n" {
		t.Fatalf("file = %q", b)
	}
	if out, err = runCLI(t, s.client(), "artifact", "render", "cars", "--json"); err != nil || !strings.Contains(out, `"subject": "Cars"`) {
		t.Fatalf("json: %q %v", out, err)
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

// TestEmailSendArtifactNoTo: send --artifact with no --to leaves the to to
// the report; a send with neither fails before the request.
func TestEmailSendArtifactNoTo(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "")
	s := newArtifactServer(t)
	s.status, s.reply = http.StatusOK, `{"sent":true,"message_id":"<m@x>","warning":"the subject \"x\" is not used"}`
	out, err := runCLI(t, s.client(), "email", "send", "--workspace", "ws1", "--artifact", "cars")
	if err != nil || !strings.Contains(out, "sent <m@x>") || s.paths[0] != "POST /v1/email/send" {
		t.Fatalf("send: %q %v %v", out, s.paths, err)
	}
	if _, ok := s.posts[0]["to"]; ok || s.posts[0]["artifact"] == nil {
		t.Fatalf("body: %v", s.posts[0])
	}
	if _, err := runCLI(t, s.client(), "email", "send", "--workspace", "ws1", "--subject", "Hi", "--text", "x"); err == nil ||
		!strings.Contains(err.Error(), "--to") || len(s.paths) != 1 {
		t.Fatalf("no to: %v %v", err, s.paths)
	}
}
