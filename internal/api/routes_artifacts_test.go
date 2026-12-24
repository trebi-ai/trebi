package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestArtifactRoutes(t *testing.T) {
	e := startEmailAPI(t)
	wsPath := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPath, "agents", "research", "AGENT.md"), []byte("---\ndescription: Test agent.\n---\n\nResearch.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, wsBody := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "arts", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, wsBody)
	}
	wsID, _ := wsBody["id"].(string)
	q := "?workspace=" + wsID

	put := func(body map[string]any) (int, map[string]any) {
		body["workspace"] = wsID
		return e.do(t, http.MethodPost, "/v1/artifacts", body)
	}
	code, m := put(map[string]any{"name": "weekly-report", "content": "# Week 41\n", "file_name": "report.md", "owner": "agent:research"})
	art, _ := m["artifact"].(map[string]any)
	if code != 201 || art["kind"] != "markdown" || art["owner_kind"] != "agent" {
		t.Fatalf("put: %d %v", code, m)
	}
	// A second save of the same writer joins the open version.
	if code, m = put(map[string]any{"name": "weekly-report", "content": "# Week 41\nTotals.\n", "base": 1}); code != 201 {
		t.Fatalf("put again: %d %v", code, m)
	}
	if v, _ := m["version"].(map[string]any); v["n"] != float64(1) || v["rev"] != float64(2) {
		t.Fatalf("same session = %v", m)
	}
	// A pinned version is closed: the next save is version 2.
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/weekly-report/versions/1/pin"+q, nil); code != 200 || m["pinned"] != true {
		t.Fatalf("pin: %d %v", code, m)
	}
	if code, m = put(map[string]any{"name": "weekly-report", "content": "# Week 42\n", "base": 1}); code != 201 {
		t.Fatalf("put v2: %d %v", code, m)
	}
	if v, _ := m["version"].(map[string]any); v["n"] != float64(2) {
		t.Fatalf("v2 = %v", m)
	}
	// A save from an old base is stale and names the latest version.
	if code, m = put(map[string]any{"name": "weekly-report", "content": "# Other\n", "base": 1}); code != 409 || errCode(m) != "stale" || errDetails(m)["latest"] != float64(2) {
		t.Fatalf("stale: %d %v", code, m)
	}
	if code, m = put(map[string]any{"name": "Bad Name", "content": "x"}); code != 422 && code != 400 {
		t.Fatalf("bad name: %d %v", code, m)
	}

	code, m = e.do(t, http.MethodGet, "/v1/artifacts/weekly-report"+q, nil)
	if code != 200 || m["latest_version"] != float64(2) {
		t.Fatalf("get: %d %v", code, m)
	}
	id, _ := m["id"].(string)
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts"+q, nil); code != 200 || len(m["items"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/versions", nil); code != 200 || len(m["items"].([]any)) != 2 {
		t.Fatalf("versions: %d %v", code, m)
	}

	// The content carries the sandbox headers and an ETag.
	code, h, raw := e.getRaw(t, "/v1/artifacts/"+id+"/versions/1/content")
	if code != 200 || string(raw) != "# Week 41\nTotals.\n" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Security-Policy") == "" || h.Get("ETag") == "" {
		t.Fatalf("content: %d %v %q", code, h, raw)
	}
	req, _ := http.NewRequest(http.MethodGet, e.base+"/v1/artifacts/"+id+"/versions/1/content", nil)
	req.Header.Set("If-None-Match", h.Get("ETag"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", resp.StatusCode)
	}
	if code, h, _ = e.getRaw(t, "/v1/artifacts/"+id+"/versions/latest/content?download=1"); code != 200 || !strings.Contains(h.Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %v", code, h)
	}

	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/versions/1/pin", nil); code != 200 || m["pinned"] != true {
		t.Fatalf("pin: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPatch, "/v1/artifacts/"+id, map[string]any{"title": "Weekly report"}); code != 200 || m["title"] != "Weekly report" {
		t.Fatalf("patch: %d %v", code, m)
	}

	// The chat of an agent artifact is a new conversation with the agent.
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/chat", nil)
	convID, _ := m["conversation_id"].(string)
	if code != 200 || convID == "" || m["created"] != true {
		t.Fatalf("chat: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/conversations/"+convID, nil); code != 200 || m["title"] != "About Weekly report" ||
		!strings.HasPrefix(m["operator_id"].(string), "agt_") {
		t.Fatalf("chat conversation: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/chat", map[string]any{"version": 1}); code != 200 || m["conversation_id"] != convID || m["created"] != false {
		t.Fatalf("chat again: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/ask", map[string]any{"text": "Shorter"}); code != 202 ||
		m["via"] != "conversation" || m["conversation_id"] != convID || m["run_id"] != nil {
		t.Fatalf("ask: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts"+q+"&conversation="+convID, nil); code != 200 || len(m["items"].([]any)) != 1 {
		t.Fatalf("list by conversation: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts"+q+"&conversation=nope", nil); code != 200 || len(m["items"].([]any)) != 0 {
		t.Fatalf("list by other conversation: %d %v", code, m)
	}
	token := "chat-token-000000000000000000000000"
	insertAgentCaller(t, e.st, wsID, "research", token, "running")
	if code, m = doScoped(t, http.MethodPost, e.base+"/v1/artifacts/"+id+"/chat", token, map[string]any{}); code != 403 {
		t.Fatalf("chat from a run: %d %v", code, m)
	}

	// A report rides a mail with the title as the default subject.
	code, m = e.do(t, http.MethodPost, "/v1/email/send", map[string]any{
		"workspace": wsID, "to": []string{"ops@example.com"}, "artifact": map[string]any{"ref": "weekly-report"},
	})
	if code != 200 || e.fw.sends != 1 || e.fw.last.Subject != "Weekly report" {
		t.Fatalf("email send artifact: %d %v subject=%q", code, m, e.fw.last.Subject)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/deliveries", nil); code != 200 || len(m["items"].([]any)) != 1 {
		t.Fatalf("deliveries: %d %v", code, m)
	}

	// An email draft sends through the native channel.
	draft := "---\nkind: email\nfrom: trebi\nto: [ops@example.com]\nsubject: Hello\n---\nHello **team**.\n"
	if code, m = put(map[string]any{"name": "hello-mail", "content": draft, "owner": "assistant"}); code != 201 {
		t.Fatalf("put draft: %d %v", code, m)
	}
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/hello-mail/versions/latest/send"+q, map[string]any{})
	if code != 200 || m["via"] != "trebi" || m["sent"] != true || e.fw.sends != 2 || e.fw.last.Subject != "Hello" {
		t.Fatalf("send draft: %d %v", code, m)
	}
	if !strings.Contains(e.fw.last.HTML, "<strong>team</strong>") || strings.Contains(e.fw.last.Text, "kind: email") {
		t.Fatalf("draft body: %q", e.fw.last.Text)
	}
	// A report is not a draft.
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/versions/latest/send", map[string]any{}); code != 422 {
		t.Fatalf("send report: %d %v", code, m)
	}

	// An artifact with no datasets has nothing to refresh.
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/refresh", map[string]any{}); code != 422 {
		t.Fatalf("refresh with no datasets: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/access", nil); code != 200 || len(m["items"].([]any)) != 0 {
		t.Fatalf("access of an artifact with no operations: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/access/decide", map[string]any{"decision": "maybe"}); code != 400 {
		t.Fatalf("decide bad value: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPut, "/v1/artifacts/"+id+"/schedule", map[string]any{"schedule": "@every 1h"}); code != 200 {
		t.Fatalf("schedule: %d %v", code, m)
	}
	if code, _ = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/snapshots", nil); code != 404 {
		t.Fatalf("snapshots route: %d", code)
	}

	// Delete needs confirm.
	if code, m = e.do(t, http.MethodDelete, "/v1/artifacts/"+id, nil); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("delete no confirm: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodDelete, "/v1/artifacts/"+id+"?confirm=true", nil); code != 200 {
		t.Fatalf("delete: %d %v", code, m)
	}
	if code, _ = e.do(t, http.MethodGet, "/v1/artifacts/"+id, nil); code != 404 {
		t.Fatalf("after delete: %d", code)
	}
}

// TestArtifactBundleRoutes covers the save modes, the files routes, the
// edit route, and the limit and shorthand errors.
func TestArtifactBundleRoutes(t *testing.T) {
	var st *store.Store
	_, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) {
		st = s
		f, err := os.OpenFile(filepath.Join(home.Base(), "config.yaml"), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("artifacts:\n  max_bytes: 64\n"); err != nil {
			t.Fatal(err)
		}
	})
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "bundles")
	q := "?workspace=" + wsID
	post := func(path string, body map[string]any) (int, map[string]any) {
		code, m, _ := doJSON(t, http.MethodPost, base+path, body)
		return code, m
	}
	save := func(body map[string]any) (int, map[string]any) {
		body["workspace"], body["name"] = wsID, "site"
		return post("/v1/artifacts", body)
	}
	file := func(p, content string) map[string]any { return map[string]any{"path": p, "content": content} }
	paths := func() []string {
		code, m, _ := doJSON(t, http.MethodGet, base+"/v1/artifacts/site/versions/latest/files"+q, nil)
		if code != 200 {
			t.Fatalf("files: %d %v", code, m)
		}
		var out []string
		for _, f := range m["items"].([]any) {
			out = append(out, f.(map[string]any)["path"].(string))
		}
		return out
	}
	same := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("files = %v, want %v", got, want)
		}
	}

	// A patch save makes the bundle, a second patch keeps the other files.
	code, m := save(map[string]any{"owner": "agent:cmo", "files": []any{file("index.html", "<p>1</p>"), file("app.js", "let a=1")}})
	if code != 201 {
		t.Fatalf("put_files: %d %v", code, m)
	}
	same(paths(), "app.js", "index.html")
	if code, m = save(map[string]any{"files": []any{file("style.css", "p{}")}, "base": 1}); code != 201 {
		t.Fatalf("patch: %d %v", code, m)
	}
	same(paths(), "app.js", "index.html", "style.css")
	ver, _ := m["version"].(map[string]any)
	if ver["file_count"] != float64(3) || ver["entry"] != "index.html" || ver["rev"] != float64(2) {
		t.Fatalf("version = %v", ver)
	}
	if code, m = save(map[string]any{"remove": []string{"style.css"}, "base": 1}); code != 201 {
		t.Fatalf("remove: %d %v", code, m)
	}
	same(paths(), "app.js", "index.html")
	if code, m = save(map[string]any{"mode": "replace", "files": []any{file("index.html", "<p>2</p>")}, "base": 1}); code != 201 {
		t.Fatalf("replace: %d %v", code, m)
	}
	same(paths(), "index.html")
	if code, m = save(map[string]any{"mode": "merge", "files": []any{file("a.js", "1")}, "base": 1}); code != 422 || errCode(m) != "invalid" {
		t.Fatalf("bad mode: %d %v", code, m)
	}
	if code, m = save(map[string]any{"files": []any{map[string]any{"content": "x"}}, "base": 1}); code != 422 {
		t.Fatalf("file with no path: %d %v", code, m)
	}
	if code, m = save(map[string]any{"files": []any{file("a.js", "1")}, "content": "x", "base": 1}); code != 400 {
		t.Fatalf("files and content: %d %v", code, m)
	}
	if code, m = save(map[string]any{"from_dir": "dist", "base": 1}); code != 400 {
		t.Fatalf("from_dir from a person: %d %v", code, m)
	}

	// The file routes list, read, and 404.
	if code, m, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts/site/versions/1/files"+q, nil); code != 200 ||
		m["entry"] != "index.html" || len(m["items"].([]any)) != 1 {
		t.Fatalf("files: %d %v", code, m)
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/v1/artifacts/site/versions/1/files/index.html"+q, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("ETag") == "" {
		t.Fatalf("file: %d %v", resp.StatusCode, resp.Header)
	}
	if code, m, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts/site/versions/1/files/nope.js"+q, nil); code != 404 {
		t.Fatalf("missing file: %d %v", code, m)
	}

	// An edit saves, a missing text is 422, an old base is 409 stale.
	if code, m = save(map[string]any{"files": []any{file("app.js", "let a=1;let b=2;")}, "base": 1}); code != 201 {
		t.Fatalf("app.js: %d %v", code, m)
	}
	code, m = post("/v1/artifacts/site/edit"+q, map[string]any{"base": 1, "path": "app.js", "edits": []any{map[string]any{"old": "a=1", "new": "a=9"}}})
	if code != 200 {
		t.Fatalf("edit: %d %v", code, m)
	}
	ver, _ = m["version"].(map[string]any)
	if ver["n"] != float64(1) || ver["rev"].(float64) < 2 {
		t.Fatalf("edit version = %v", ver)
	}
	appJS, err := http.Get(base + "/v1/artifacts/site/versions/1/files/app.js" + q)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(appJS.Body)
	appJS.Body.Close()
	if string(got) != "let a=9;let b=2;" {
		t.Fatalf("app.js = %q", got)
	}
	if code, m = post("/v1/artifacts/site/edit"+q, map[string]any{"base": 1, "path": "app.js", "edits": []any{map[string]any{"old": "zzz", "new": "x"}}}); code != 422 {
		t.Fatalf("missing old: %d %v", code, m)
	} else if f := errDetails(m)["fields"].([]any)[0].(map[string]any); f["field"] != "edits[0].old" {
		t.Fatalf("field = %v", f)
	}
	if code, m = post("/v1/artifacts/site/edit"+q, map[string]any{"base": 1, "path": "nope.js", "edits": []any{map[string]any{"old": "a", "new": "b"}}}); code != 404 {
		t.Fatalf("unknown path: %d %v", code, m)
	}
	if code, m = post("/v1/artifacts/site/edit"+q, map[string]any{"base": 7, "path": "app.js", "edits": []any{map[string]any{"old": "a", "new": "b"}}}); code != 409 ||
		errCode(m) != "stale" || errDetails(m)["latest"] != float64(1) {
		t.Fatalf("stale base: %d %v", code, m)
	}
	if code, m = post("/v1/artifacts/site/edit"+q, map[string]any{"base": 1, "base_rev": 1, "path": "app.js", "edits": []any{map[string]any{"old": "a", "new": "b"}}}); code != 409 ||
		errCode(m) != "stale" || errDetails(m)["rev"] == nil {
		t.Fatalf("stale rev: %d %v", code, m)
	}

	// A run of the owner agent can edit: the route is on the scope allowlist.
	token := "bundle-token-00000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", token, "running")
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/site/edit"+q, token,
		map[string]any{"base": 1, "path": "app.js", "edits": []any{map[string]any{"old": "a=9", "new": "a=8"}}}); code != 200 {
		t.Fatalf("edit from a run: %d %v", code, m)
	}

	// One file over the file limit is 413 too_large.
	if code, m = save(map[string]any{"files": []any{file("big.txt", strings.Repeat("x", 100))}, "base": 2}); code != 413 || errCode(m) != "too_large" {
		t.Fatalf("big file: %d %v", code, m)
	}
	// 513 files go over the count limit: 413 with the limit in the details.
	many := make([]any, 0, 513)
	for i := range 513 {
		many = append(many, file(fmt.Sprintf("f/%03d.txt", i), "x"))
	}
	if code, m = save(map[string]any{"files": many, "mode": "replace", "base": 2}); code != 413 || errCode(m) != "too_large" ||
		errDetails(m)["what"] != "files" || errDetails(m)["limit"] != float64(512) {
		t.Fatalf("too many files: %d %v", code, m)
	}
}

// TestArtifactShorthandOnBundle checks that the one-file form fails on an
// artifact with many files, and replaces the one file of a one-file artifact.
func TestArtifactShorthandOnBundle(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "shorthand")
	put := func(body map[string]any) (int, map[string]any) {
		body["workspace"], body["name"] = wsID, "multi"
		code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", body)
		return code, m
	}
	if code, m := put(map[string]any{"content": "# One\n", "file_name": "one.md"}); code != 201 {
		t.Fatalf("one file: %d %v", code, m)
	}
	if code, m := put(map[string]any{"content": "# Two\n", "base": 1}); code != 201 {
		t.Fatalf("shorthand on one file: %d %v", code, m)
	}
	files := []any{map[string]any{"path": "index.html", "content": "<p>"}, map[string]any{"path": "a.js", "content": "1"},
		map[string]any{"path": "b.js", "content": "2"}}
	if code, m := put(map[string]any{"files": files, "mode": "replace", "base": 1}); code != 201 {
		t.Fatalf("bundle: %d %v", code, m)
	}
	code, m := put(map[string]any{"content": "# Three\n", "base": 1})
	if code != 422 || errCode(m) != "invalid" {
		t.Fatalf("shorthand on a bundle: %d %v", code, m)
	}
	f := errDetails(m)["fields"].([]any)[0].(map[string]any)
	if f["field"] != "content" || !strings.Contains(f["message"].(string), "3 files") {
		t.Fatalf("field = %v", f)
	}
}

// TestManifestCanvas saves a canvas. A bad canvas.json fails with the fields,
// and a patch that removes a board breaks the canvas too.
func TestManifestCanvas(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "canvas")
	put := func(body map[string]any) (int, map[string]any) {
		body["workspace"], body["name"] = wsID, "plan"
		code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", body)
		return code, m
	}
	fields := func(m map[string]any) []string {
		var out []string
		list, _ := errDetails(m)["fields"].([]any)
		for _, f := range list {
			out = append(out, f.(map[string]any)["field"].(string))
		}
		return out
	}
	manifest := map[string]any{"path": "trebi.json", "content": `{"type":"canvas"}`}
	bad := map[string]any{"path": "canvas.json", "content": `{"boards":{"a.html":{"x":0,"y":0,"w":0,"h":10},"gone.html":{"w":10,"h":10}},"order":["x.html"]}`}
	code, m := put(map[string]any{"files": []any{manifest, bad, map[string]any{"path": "a.html", "content": "<p>A</p>"}}})
	if got := fields(m); code != 422 || errCode(m) != "invalid" ||
		!slices.Equal(got, []string{"canvas.boards.a.html.w", "canvas.boards.gone.html", "canvas.order[0]"}) {
		t.Fatalf("bad canvas: %d %v", code, m)
	}
	good := map[string]any{"path": "canvas.json", "content": `{"v":1,"title":"Plan","boards":{"a.html":{"x":0,"y":0,"w":1440,"h":900,"title":"A"}}}`}
	code, m = put(map[string]any{"files": []any{manifest, good, map[string]any{"path": "a.html", "content": "<p>A</p>"}}})
	if code != 201 || m["artifact"].(map[string]any)["kind"] != "canvas" {
		t.Fatalf("good canvas: %d %v", code, m)
	}
	code, m = put(map[string]any{"remove": []any{"a.html"}, "base": 1})
	if got := fields(m); code != 422 || !slices.Equal(got, []string{"canvas.boards.a.html"}) {
		t.Fatalf("remove a board: %d %v", code, m)
	}
}

// TestArtifactContentLink mints a content link and loads the files of a
// bundle through it, as a page in a sandboxed frame does.
func TestArtifactContentLink(t *testing.T) {
	var st *store.Store
	_, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "links")
	files := []any{
		map[string]any{"path": "index.html", "content": `<script src="app.js"></script>`},
		map[string]any{"path": "page.html", "content": `<html lang="en"><body>p</body></html>`},
		map[string]any{"path": "app.js", "content": "let a=1"},
		map[string]any{"path": "styles.css", "content": "p{}"},
		map[string]any{"path": "assets/logo.svg", "content": "<svg/>"},
	}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "site", "owner": "agent:ops", "files": files}); code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/site/versions/latest/link?workspace="+wsID, map[string]any{})
	url, _ := m["url"].(string)
	if code != 200 || !strings.HasPrefix(url, "/a/") || !strings.HasSuffix(url, "/") || m["entry"] != "index.html" || m["expires_at"] == nil {
		t.Fatalf("link: %d %v", code, m)
	}
	// A run of the owner agent may ask for a link.
	insertAgentCaller(t, st, wsID, "ops", "link-token-0000000000000000000000000", "running")
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/site/versions/1/link?workspace="+wsID, "link-token-0000000000000000000000000", map[string]any{}); code != 200 {
		t.Fatalf("link from a run: %d %v", code, m)
	}

	get := func(path string, hdr ...string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	code, h, body := get(url)
	csp := h.Get("Content-Security-Policy")
	if code != 200 || body != `<script src="app.js"></script>` || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Access-Control-Allow-Origin") != "*" || h.Get("ETag") == "" || h.Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(csp, "connect-src "+base+url+" "+base+"/_t/;") ||
		!strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("entry: %d %v %q", code, h, body)
	}
	for path, mime := range map[string]string{"app.js": "text/javascript", "styles.css": "text/css", "assets/logo.svg": "image/svg+xml"} {
		if code, h, _ = get(url + path); code != 200 || !strings.HasPrefix(h.Get("Content-Type"), mime) {
			t.Fatalf("%s: %d %v", path, code, h)
		}
	}
	// A plain page gets the theme of the query. An unknown theme gives the stored bytes.
	code, themed, body := get(url + "page.html?theme=dark")
	if code != 200 || !strings.Contains(body, `data-theme="dark"`) {
		t.Fatalf("theme: %d %q", code, body)
	}
	_, stored, plain := get(url + "page.html")
	if plain == body || themed.Get("ETag") == stored.Get("ETag") {
		t.Fatalf("the theme did not change the page: %q %q %v %v", plain, body, themed, stored)
	}
	if code, _, body = get(url + "page.html?theme=blue"); code != 200 || body != plain {
		t.Fatalf("unknown theme: %d %q", code, body)
	}
	_, h, _ = get(url + "app.js")
	if code, _, _ = get(url+"app.js", "If-None-Match", h.Get("ETag")); code != http.StatusNotModified {
		t.Fatalf("etag: %d", code)
	}
	if code, _, _ = get(url + "missing.js"); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code, _, _ = get(url + "../x"); code != 404 {
		t.Fatalf("dotdot: %d", code)
	}

	// A changed cap and an expired cap give 403.
	tampered := strings.Replace(url, "/a/", "/a/x", 1)
	if code, _, body = get(tampered); code != 403 || !strings.Contains(body, `"forbidden"`) {
		t.Fatalf("tampered: %d %s", code, body)
	}
	// A /v1 raw route has no origin for the page.
	code, h, _ = get("/v1/artifacts/site/versions/latest/files/app.js?workspace=" + wsID)
	if code != 200 || !strings.Contains(h.Get("Content-Security-Policy"), "connect-src 'none'") {
		t.Fatalf("raw route: %d %v", code, h)
	}
}

// TestArtifactHostPage serves the host page of a content link at /h/<cap>/.
// The config names the bridge of the artifact, and the CSP of the host page
// allows only that bridge and its confirm route.
func TestArtifactHostPage(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{Elements: newElementsLibrary(t)}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "host-page")
	files := []any{
		map[string]any{"path": "index.html", "content": "<p>hi</p>"},
		map[string]any{"path": "app.js", "content": "let a=1"},
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "site", "files": files})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := m["artifact"].(map[string]any)["id"].(string)
	code, m, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/"+id+"/versions/latest/link?workspace="+wsID, map[string]any{})
	hostURL, _ := m["host_url"].(string)
	if code != 200 || !strings.HasPrefix(hostURL, "/h/") || !strings.HasSuffix(hostURL, "/") {
		t.Fatalf("link: %d %v", code, m)
	}
	resp, err := http.Get(base + hostURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.Contains(string(body), `"bridge":"/v1/artifacts/`+id+`/bridge"`) {
		t.Fatalf("host page: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	// The connect-src of the host page lists exactly the two bridge routes of
	// this artifact and no other /v1 route.
	csp := resp.Header.Get("Content-Security-Policy")
	var connect string
	for _, part := range strings.Split(csp, ";") {
		if part = strings.TrimSpace(part); strings.HasPrefix(part, "connect-src ") {
			connect = strings.TrimPrefix(part, "connect-src ")
		}
	}
	bridge := base + "/v1/artifacts/" + id + "/bridge"
	if want := bridge + " " + bridge + "/confirm"; connect != want {
		t.Fatalf("connect-src = %q, want %q (csp %q)", connect, want, csp)
	}
}

func TestArtifactAccessRoutes(t *testing.T) {
	e := startEmailAPI(t)
	wsPath := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPath, "agents", "research", "AGENT.md"), []byte("---\ndescription: Test agent.\n---\n\nResearch.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, m := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "access", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, m)
	}
	wsID, _ := m["id"].(string)
	code, m = e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": wsID, "name": "review", "content": "# R\n", "owner": "agent:research"})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := m["artifact"].(map[string]any)["id"].(string)
	for _, op := range []struct {
		name  string
		write int
	}{{"deals", 0}, {"update", 1}} {
		if _, err := e.st.DB().Exec(`INSERT INTO artifact_access (artifact_id, connection, operation, write, state, requested_version, created_at, updated_at)
			VALUES (?, 'hubspot', ?, ?, 'pending', 1, 't', 't')`, id, op.name, op.write); err != nil {
			t.Fatal(err)
		}
	}
	states := func(m map[string]any) string {
		var out []string
		for _, it := range m["items"].([]any) {
			g := it.(map[string]any)
			out = append(out, fmt.Sprintf("%s=%v", g["operation"], g["state"]))
		}
		return strings.Join(out, ",")
	}
	path := "/v1/artifacts/" + id + "/access"
	if code, m = e.do(t, http.MethodGet, path, nil); code != 200 || states(m) != "deals=pending,update=pending" {
		t.Fatalf("list: %d %v", code, m)
	}
	// An app is not decided here: both routes answer 409 and name the command of the app.
	if _, err := e.st.DB().Exec(`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES (?, ?, 'review', 1, 1, '{}', 't', 't')`, id, wsID); err != nil {
		t.Fatal(err)
	}
	message := func(m map[string]any) string {
		e, _ := m["error"].(map[string]any)
		return fmt.Sprint(e["message"])
	}
	if code, m = e.do(t, http.MethodPost, path+"/decide", map[string]any{"decision": "allow"}); code != 409 || !strings.Contains(message(m), "trebi app allow review") {
		t.Fatalf("decide on an app: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPatch, path, map[string]any{"connection": "hubspot", "operation": "update", "state": "denied"}); code != 409 || !strings.Contains(message(m), "trebi app allow review") {
		t.Fatalf("set on an app: %d %v", code, m)
	}
	if _, err := e.st.DB().Exec(`DELETE FROM apps WHERE artifact_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id, nil); code != 200 || m["pending_access"] != float64(2) {
		t.Fatalf("pending count: %d %v", code, m)
	}

	token := "access-token-00000000000000000000000"
	insertAgentCaller(t, e.st, wsID, "research", token, "running")
	for _, c := range []struct {
		method string
		path   string
		body   map[string]any
	}{
		{http.MethodPost, path + "/decide", map[string]any{"decision": "allow"}},
		{http.MethodPatch, path, map[string]any{"connection": "hubspot", "operation": "update", "mode": "allow"}},
	} {
		if code, m = doScoped(t, c.method, e.base+c.path, token, c.body); code != 403 {
			t.Fatalf("%s %s from a run: %d %v", c.method, c.path, code, m)
		}
	}
	if code, m = doScoped(t, http.MethodGet, e.base+path, token, nil); code != 200 {
		t.Fatalf("a run reads the access list: %d %v", code, m)
	}

	if code, m = e.do(t, http.MethodPost, path+"/decide", map[string]any{"decision": "allow", "operations": []any{"hubspot"}}); code != 400 {
		t.Fatalf("bad operation text: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, path+"/decide", map[string]any{"decision": "allow", "operations": []any{"hubspot.nope"}}); code != 422 {
		t.Fatalf("unknown operation: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, path+"/decide", map[string]any{"decision": "allow", "operations": []any{
		map[string]any{"connection": "hubspot", "operation": "deals"}}}); code != 200 || states(m) != "deals=allowed,update=pending" {
		t.Fatalf("allow one: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, path+"/decide", map[string]any{"decision": "deny"}); code != 200 || states(m) != "deals=allowed,update=denied" {
		t.Fatalf("deny the rest: %d %v", code, m)
	}

	set := func(body map[string]any) (int, map[string]any) { return e.do(t, http.MethodPatch, path, body) }
	if code, m = set(map[string]any{"connection": "hubspot", "operation": "update", "state": "allowed", "mode": "allow"}); code != 200 ||
		m["state"] != "allowed" || m["mode"] != "allow" {
		t.Fatalf("set: %d %v", code, m)
	}
	if code, m = set(map[string]any{"connection": "hubspot", "operation": "deals", "mode": "allow"}); code != 422 {
		t.Fatalf("mode on a read: %d %v", code, m)
	}
	if code, m = set(map[string]any{"connection": "hubspot", "operation": "nope", "state": "denied"}); code != 404 {
		t.Fatalf("set an unknown operation: %d %v", code, m)
	}
	if code, m = set(map[string]any{"operation": "update", "mode": "allow"}); code != 400 {
		t.Fatalf("set with no connection: %d %v", code, m)
	}
}

func TestArtifactBridgeRoutes(t *testing.T) {
	e := startEmailAPI(t)
	dir := t.TempDir()
	count := filepath.Join(dir, "count.txt")
	op := func(name string, ro bool, def string) map[string]any {
		return map[string]any{"name": name, "label": name, "readonly": ro, "default": def, "output": "text", "env": map[string]string{"COUNT": count},
			"command": []string{"sh", "-c", `echo "` + name + `" >> "$COUNT"; echo done-` + name}}
	}
	shop := map[string]any{"type": "shop", "slug": "shop", "from": "inline", "manifest": map[string]any{
		"schema": "trebi-connector/1", "name": "shop", "title": "Shop", "description": "Test connector", "version": "1.0.0",
		"actions": map[string]any{"operations": []map[string]any{op("get", true, "on"), op("update", false, "ask")}},
	}}
	if code, m := e.do(t, http.MethodPost, "/v1/connectors", shop); code != http.StatusCreated {
		t.Fatalf("connector %d %v", code, m)
	}
	wsPath := filepath.Join(dir, "ws")
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nResearch.\n")
	code, m := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "bridge", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, m)
	}
	wsID, _ := m["id"].(string)
	manifest := `{"entry":"index.html","capabilities":{"connectors":{"read":["shop.get"],"write":["shop.update"]}}}`
	code, m = e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": wsID, "name": "board", "owner": "agent:research",
		"files": []any{map[string]any{"path": "index.html", "content": "<p>hi</p>"}, map[string]any{"path": "trebi.json", "content": manifest}}})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := m["artifact"].(map[string]any)["id"].(string)
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/versions/latest/link", map[string]any{})
	if code != 200 {
		t.Fatalf("link: %d %v", code, m)
	}
	cap := strings.Split(strings.TrimPrefix(m["url"].(string), "/a/"), "/")[0]
	bridge, confirm := "/v1/artifacts/"+id+"/bridge", "/v1/artifacts/"+id+"/bridge/confirm"
	request := func(method string, args map[string]any) map[string]any {
		return map[string]any{"cap": cap, "request": map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "c1",
			"capability": "connectors", "method": method, "args": args}}
	}

	if code, m = e.do(t, http.MethodPost, bridge, map[string]any{"cap": cap, "hello": map[string]any{"v": "trebi-artifact/1", "type": "hello", "runtime": "trebi.js/1"}}); code != 200 ||
		m["type"] != "ready" || fmt.Sprint(m["capabilities"]) != "[connectors]" {
		t.Fatalf("hello: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, bridge, request("call", map[string]any{"connection": "shop", "operation": "get"})); code != 200 ||
		m["type"] != "response" || m["id"] != "c1" || !strings.Contains(fmt.Sprint(m["result"]), "done-get") {
		t.Fatalf("read: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, bridge, request("call", map[string]any{"connection": "shop", "operation": "get", "input": map[string]any{"x": 1}, "bad": 1})); code != 422 {
		t.Fatalf("bad args: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, bridge, request("call", map[string]any{"connection": "shop", "operation": "nope"})); code != 403 ||
		errCode(m) != "not_declared" {
		t.Fatalf("not declared: %d %v", code, m)
	}

	write := request("call", map[string]any{"connection": "shop", "operation": "update", "input": map[string]any{}, "display": map[string]any{"subject": "Deal 7"}})
	pending := func() string {
		t.Helper()
		code, m := e.do(t, http.MethodPost, bridge, write)
		d, _ := m["error"].(map[string]any)["details"].(map[string]any)
		id, _ := d["confirm_id"].(string)
		if code != 409 || errCode(m) != "confirm_required" || id == "" || d["connection_label"] != "Shop" || d["operation_label"] != "update" ||
			d["display"].(map[string]any)["subject"] != "Deal 7" {
			t.Fatalf("write: %d %v", code, m)
		}
		return id
	}
	cf := pending()
	if b, _ := os.ReadFile(count); strings.Contains(string(b), "update") {
		t.Fatalf("a write that waits must not run: %q", b)
	}
	if code, m = e.do(t, http.MethodPost, confirm, map[string]any{"cap": cap, "confirm_id": cf, "decision": "once"}); code != 200 ||
		m["id"] != "c1" || !strings.Contains(fmt.Sprint(m["result"]), "done-update") {
		t.Fatalf("confirm once: %d %v", code, m)
	}
	if code, _ = e.do(t, http.MethodPost, confirm, map[string]any{"cap": cap, "confirm_id": cf, "decision": "once"}); code != 404 {
		t.Fatalf("confirm twice: %d", code)
	}
	if code, m = e.do(t, http.MethodPost, confirm, map[string]any{"cap": cap, "confirm_id": pending(), "decision": "deny"}); code != 200 || m["decision"] != "deny" {
		t.Fatalf("confirm deny: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, bridge, map[string]any{"cap": cap + "x", "request": request("list", nil)["request"]}); code != 401 ||
		errCode(m) != "unauthorized" {
		t.Fatalf("bad cap: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, bridge, map[string]any{"cap": cap, "request": map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "c1", "capability": "db", "method": "get"}}); code != 403 ||
		errCode(m) != "not_declared" {
		t.Fatalf("capability not declared: %d %v", code, m)
	}
	// A page in a sandbox has no origin: the bridge refuses it. The UI calls
	// from its own origin, and the relay calls with no Origin at all.
	for _, c := range []struct {
		path string
		body map[string]any
	}{
		{bridge, request("list", nil)},
		{confirm, map[string]any{"cap": cap, "confirm_id": "cf_x", "decision": "once"}},
	} {
		if code, m, _ = doJSONHeaders(t, http.MethodPost, e.base+c.path, c.body, map[string]string{"Origin": "null"}); code != 403 || errCode(m) != "forbidden" {
			t.Fatalf("%s from a sandboxed page: %d %v", c.path, code, m)
		}
	}

	token := "bridge-token-0000000000000000000000"
	insertAgentCaller(t, e.st, wsID, "research", token, "running")
	for _, c := range []struct {
		path string
		body map[string]any
	}{
		{bridge, request("list", nil)},
		{confirm, map[string]any{"cap": cap, "confirm_id": "cf_x", "decision": "once"}},
	} {
		if code, m = doScoped(t, http.MethodPost, e.base+c.path, token, c.body); code != 403 {
			t.Fatalf("%s from a run: %d %v", c.path, code, m)
		}
	}
	if code, m = doScoped(t, http.MethodPost, e.base+"/v1/artifacts/"+id+"/access/decide", token, map[string]any{"decision": "allow"}); code != 403 {
		t.Fatalf("decide from a run: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/access/decide", map[string]any{"decision": "allow"}); code != 200 {
		t.Fatalf("decide from a person: %d %v", code, m)
	}
}

func TestArtifactRecordsRoute(t *testing.T) {
	e := startEmailAPI(t)
	wsPath := filepath.Join(t.TempDir(), "ws")
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nResearch.\n")
	code, m := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "records", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, m)
	}
	wsID, _ := m["id"].(string)
	manifest := `{"entry":"index.html","capabilities":{"db":{"collections":{"notes":{"scope":"viewer"}}}}}`
	code, m = e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": wsID, "name": "board",
		"files": []any{map[string]any{"path": "index.html", "content": "<p>hi</p>"}, map[string]any{"path": "trebi.json", "content": manifest}}})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := m["artifact"].(map[string]any)["id"].(string)
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/versions/latest/link", map[string]any{})
	if code != 200 {
		t.Fatalf("link: %d %v", code, m)
	}
	cap := strings.Split(strings.TrimPrefix(m["url"].(string), "/a/"), "/")[0]
	bridge := "/v1/artifacts/" + id + "/bridge"
	db := func(method string, args map[string]any) (int, map[string]any) {
		return e.do(t, http.MethodPost, bridge, map[string]any{"cap": cap, "request": map[string]any{"v": "trebi-artifact/1", "type": "request",
			"id": "d1", "capability": "db", "method": method, "args": args}})
	}

	if code, m = db("put", map[string]any{"collection": "notes", "key": "k1", "doc": map[string]any{"text": "one"}}); code != 200 {
		t.Fatalf("put: %d %v", code, m)
	}
	code, m = db("put", map[string]any{"collection": "notes", "key": "k1", "doc": map[string]any{"text": "two"}, "if_revision": 0})
	if code != 412 || errCode(m) != "conflict" || errDetails(m)["revision"] != float64(1) {
		t.Fatalf("stale put: %d %v", code, m)
	}
	if code, m = db("put", map[string]any{"collection": "notes", "key": "k2", "doc": 1}); code != 200 {
		t.Fatalf("put 2: %d %v", code, m)
	}
	if code, m = db("get", map[string]any{"collection": "notes", "key": "none"}); code != 200 || fmt.Sprint(m["result"]) != "map[record:<nil>]" {
		t.Fatalf("missing get: %d %v", code, m)
	}

	code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/records?collection=notes&viewer=owner&limit=1", nil)
	items, _ := m["items"].([]any)
	if code != 200 || len(items) != 1 || m["next_after"] != "k1" || items[0].(map[string]any)["viewer"] != "owner" {
		t.Fatalf("records page 1: %d %v", code, m)
	}
	code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/records?collection=notes&viewer=owner&after=k1", nil)
	items, _ = m["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["key"] != "k2" || m["next_after"] != "" {
		t.Fatalf("records page 2: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/artifacts/"+id+"/records?limit=x", nil); code != 400 {
		t.Fatalf("bad limit: %d %v", code, m)
	}
}

const notesManifest = `{"entry":"index.html","capabilities":{"data":{}},"datasets":{"notes":{"write":true},"plain":{}}}`

func TestDatasetRoutes(t *testing.T) {
	base, wsID := newDatasetApp(t)
	u := base + "/v1/artifacts/board/datasets"
	q := "?workspace=" + wsID

	code, m, _ := doJSON(t, http.MethodGet, u+q, nil)
	items, _ := m["items"].([]any)
	if code != 200 || len(items) != 2 {
		t.Fatalf("list: %d %v", code, m)
	}

	for i, text := range []string{"a", "b", "c"} {
		body := map[string]any{"columns": []string{"text"}, "rows": [][]string{{text}}}
		if code, m, _ = doJSON(t, http.MethodPost, u+"/notes/rows"+q, body); code != 201 || m["version"] != float64(i+1) {
			t.Fatalf("append %d: %d %v", i, code, m)
		}
	}

	code, m, _ = doJSON(t, http.MethodGet, u+"/notes"+q, nil)
	files, _ := m["files"].([]any)
	if code != 200 || m["version"] != float64(3) || m["rows"] != float64(3) || len(files) != 3 {
		t.Fatalf("index: %d %v", code, m)
	}
	if code, m, _ = doJSON(t, http.MethodGet, u+"/notes"+q+"&version=2", nil); code != 200 || m["rows"] != float64(2) {
		t.Fatalf("index v2: %d %v", code, m)
	}

	code, m, _ = doJSON(t, http.MethodGet, u+"/notes/rows"+q, nil)
	rows, _ := m["rows"].([]any)
	if code != 200 || m["total"] != float64(3) || len(rows) != 3 {
		t.Fatalf("rows: %d %v", code, m)
	}
	code, m, _ = doJSON(t, http.MethodGet, u+"/notes/rows"+q+"&offset=1&limit=1&columns=text", nil)
	rows, _ = m["rows"].([]any)
	if code != 200 || len(rows) != 1 || fmt.Sprint(rows[0]) != "[b]" {
		t.Fatalf("page: %d %v", code, m)
	}
	if code, m, _ = doJSON(t, http.MethodGet, u+"/notes/rows"+q+"&limit=0", nil); code != 400 {
		t.Fatalf("bad limit: %d %v", code, m)
	}

	code, m, _ = doJSON(t, http.MethodGet, u+"/notes/versions"+q, nil)
	items, _ = m["items"].([]any)
	if code != 200 || len(items) != 3 {
		t.Fatalf("versions: %d %v", code, m)
	}

	// No write: true gives 403, and so does an unknown dataset.
	body := map[string]any{"columns": []string{"text"}, "rows": [][]string{{"x"}}}
	for _, name := range []string{"plain", "nope"} {
		if code, m, _ = doJSON(t, http.MethodPost, u+"/"+name+"/rows"+q, body); code != 403 || errCode(m) != "not_declared" {
			t.Fatalf("append %s: %d %v", name, code, m)
		}
	}
	// A dataset with no source cannot refresh.
	if code, m, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/board/refresh"+q, map[string]any{"dataset": "nope"}); code < 400 {
		t.Fatalf("refresh unknown: %d %v", code, m)
	}
}

func TestContentLinkDataRange(t *testing.T) {
	base, wsID := newDatasetApp(t)
	body := map[string]any{"columns": []string{"text"}, "rows": [][]string{{"a"}, {"b"}}}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/board/datasets/notes/rows?workspace="+wsID, body); code != 201 {
		t.Fatalf("append: %d %v", code, m)
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/board/versions/latest/link?workspace="+wsID, map[string]any{})
	url, _ := m["url"].(string)
	if code != 200 || url == "" {
		t.Fatalf("link: %d %v", code, m)
	}
	get := func(method, path string, hdr ...string) (int, http.Header, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, b
	}

	code, h, raw := get(http.MethodGet, url+"data/notes/_dataset.json")
	var idx artifacts.DatasetIndex
	if err := json.Unmarshal(raw, &idx); err != nil || code != 200 || h.Get("Cache-Control") != "no-cache" ||
		h.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "Content-Range") ||
		idx.Rows != 2 || len(idx.Files) != 1 {
		t.Fatalf("index: %d %v %s", code, h, raw)
	}

	file := url + "data/notes/" + idx.Files[0].Path
	code, h, whole := get(http.MethodGet, file)
	if code != 200 || h.Get("Accept-Ranges") != "bytes" || !strings.Contains(h.Get("Cache-Control"), "immutable") || len(whole) < 12 ||
		string(whole[:4]) != "PAR1" {
		t.Fatalf("file: %d %v", code, h)
	}
	code, h, tail := get(http.MethodGet, file, "Range", "bytes=-8")
	if code != http.StatusPartialContent || !bytes.Equal(tail, whole[len(whole)-8:]) ||
		h.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", len(whole)-8, len(whole)-1, len(whole)) {
		t.Fatalf("range: %d %v", code, h)
	}
	if code, _, _ = get(http.MethodGet, file, "If-None-Match", h.Get("ETag")); code != http.StatusNotModified {
		t.Fatalf("etag: %d", code)
	}
	// DuckDB probes a file with HEAD and Range: bytes=0-.
	code, h, head := get(http.MethodHead, file, "Range", "bytes=0-")
	if code != http.StatusPartialContent || len(head) != 0 || h.Get("Content-Length") != strconv.Itoa(len(whole)) || h.Get("Accept-Ranges") != "bytes" ||
		h.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", len(whole)-1, len(whole)) {
		t.Fatalf("head range: %d %v", code, h)
	}
	if code, h, _ = get(http.MethodHead, file); code != 200 || h.Get("Content-Length") != strconv.Itoa(len(whole)) || h.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("head: %d %v", code, h)
	}

	code, h, _ = get(http.MethodOptions, file, "Origin", "null", "Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "range")
	if code != http.StatusNoContent || h.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(h.Get("Access-Control-Allow-Headers"), "Range") {
		t.Fatalf("preflight: %d %v", code, h)
	}

	for _, p := range []string{"data/notes/part-nope.parquet", "data/nope/_dataset.json", "data/notes/../x", "data/notes/"} {
		if code, _, _ = get(http.MethodGet, url+p); code != 404 {
			t.Fatalf("%s: %d", p, code)
		}
	}
	if code, _, _ = get(http.MethodGet, strings.Replace(url, "/a/", "/a/x", 1)+"data/notes/_dataset.json"); code != 403 {
		t.Fatalf("tampered: %d", code)
	}
}

// newDatasetApp makes an app artifact with the datasets of notesManifest.
func newDatasetApp(t *testing.T) (base, wsID string) {
	t.Helper()
	_, base = startTestServerSeeded(t, api.Options{}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID = addWorkspace(t, base, wsDir, "data")
	files := []any{
		map[string]any{"path": "index.html", "content": "<p>x</p>"},
		map[string]any{"path": "trebi.json", "content": notesManifest},
	}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "board", "files": files}); code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	return base, wsID
}

// TestElementsRoute serves the embedded builds at /_t/ outside the /v1 chain.
func TestElementsRoute(t *testing.T) {
	lib := newElementsLibrary(t)
	_, base := startTestServerSeeded(t, api.Options{Elements: lib}, nil)
	// A plain transport keeps the gzip bytes and does not add Accept-Encoding.
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	get := func(method, path string, hdr ...string) (int, http.Header, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, b
	}

	code, h, body := get(http.MethodGet, "/_t/elements@1/trebi.js")
	if code != 200 || h.Get("Content-Type") != "text/javascript" || h.Get("Cache-Control") != "no-cache" || h.Get("ETag") == "" ||
		h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Cross-Origin-Resource-Policy") != "cross-origin" || len(body) == 0 {
		t.Fatalf("entry: %d %v", code, h)
	}
	if code, _, _ = get(http.MethodGet, "/_t/elements@1/trebi.js", "If-None-Match", h.Get("ETag")); code != http.StatusNotModified {
		t.Fatalf("etag: %d", code)
	}
	if code, h, _ = get(http.MethodGet, "/_t/react@1/boot.js"); code != 200 || h.Get("Content-Type") != "text/javascript" {
		t.Fatalf("react: %d %v", code, h)
	}
	if code, h, _ = get(http.MethodGet, "/_t/react@1/importmap.json"); code != 200 || h.Get("Content-Type") != "application/json" {
		t.Fatalf("import map: %d %v", code, h)
	}
	// The DuckDB WASM is a gzip file that goes out as stored, with its own type.
	var wasm string
	for _, b := range lib.Builds() {
		for name := range b.Files {
			if strings.HasSuffix(name, ".wasm") && b.Key() == "elements@1" {
				wasm = "/_t/" + b.Key() + "/" + name
			}
		}
	}
	if wasm == "" {
		t.Fatal("elements@1 has no wasm file")
	}
	code, h, _ = get(http.MethodGet, wasm, "Accept-Encoding", "gzip")
	if code != 200 || h.Get("Content-Type") != "application/wasm" || h.Get("Content-Encoding") != "gzip" ||
		!strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Fatalf("wasm: %d %v", code, h)
	}
	if code, h, _ = get(http.MethodHead, wasm); code != 200 || h.Get("Content-Type") != "application/wasm" || h.Get("Content-Encoding") != "" {
		t.Fatalf("wasm head: %d %v", code, h)
	}
	if code, h, _ = get(http.MethodOptions, "/_t/elements@1/trebi.js", "Origin", "null", "Access-Control-Request-Method", "GET"); code != http.StatusNoContent || h.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("preflight: %d %v", code, h)
	}
	for _, p := range []string{"/_t/elements@9/trebi.js", "/_t/elements@1/nope.js", "/_t/elements@1/", "/_t/elements@1/manifest.json", "/_t/1/trebi.js"} {
		if code, h, _ = get(http.MethodGet, p); code != 404 || h.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d %v", p, code, h)
		}
	}
	if code, _, _ = get(http.MethodGet, "/_t/elements@1/../x"); code != 404 {
		t.Fatalf("dotdot: %d", code)
	}
}

func TestElementsRouteWithoutLibrary(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{}, nil)
	resp, err := http.Get(base + "/_t/elements@1/trebi.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("code = %d", resp.StatusCode)
	}
}

func TestHealthElements(t *testing.T) {
	lib := newElementsLibrary(t)
	_, base := startTestServerSeeded(t, api.Options{Elements: lib}, nil)
	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/system/health", nil)
	versions, _ := body["elements"].(map[string]any)
	if code != 200 || len(versions) != 4 || versions["app@1"] == nil || versions["ssr@1"] == nil || versions["elements@1"] == "" || versions["elements@1"] != lib.Builds()[0].Version || versions["react@1"] == nil {
		t.Fatalf("health: %d %v", code, body)
	}
	_, base = startTestServerSeeded(t, api.Options{}, nil)
	if _, body, _ = doJSON(t, http.MethodGet, base+"/v1/system/health", nil); body["elements"] != nil {
		t.Fatalf("no library must omit elements: %v", body)
	}
}

func TestArtifactContentLinkJSX(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{Elements: newElementsLibrary(t)}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "jsx")
	const app = `import { useState } from "react";
import { LineChart, Line } from "recharts";
import { Plus } from "lucide-react";
import { Card } from "@/components/ui/card";
export default function App() {
  const [n, setN] = useState(0);
  return <Card><button onClick={() => setN(n + 1)}><Plus /> {n}</button><LineChart width={200} height={100} data={[{ v: n }]}><Line dataKey="v" /></LineChart></Card>;
}
`
	files := []any{map[string]any{"path": "App.jsx", "content": app}}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "dash", "files": files}); code != 201 || m["artifact"].(map[string]any)["kind"] != "app" {
		t.Fatalf("put: %d %v", code, m)
	}
	bad := []any{map[string]any{"path": "App.jsx", "content": "import x from \"left-pad\";\nexport default x;\n"}}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "bad", "files": bad})
	f, _ := errDetails(m)["fields"].([]any)
	if code != 422 || len(f) != 1 || f[0].(map[string]any)["field"] != "files.App.jsx:1:15" ||
		!strings.Contains(f[0].(map[string]any)["message"].(string), "package left-pad is not available in Trebi") {
		t.Fatalf("bad import: %d %v", code, m)
	}
	code, m, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/dash/versions/latest/link?workspace="+wsID, map[string]any{})
	url, _ := m["url"].(string)
	if code != 200 || !strings.HasSuffix(url, "/") {
		t.Fatalf("link: %d %v", code, m)
	}
	get := func(path string) (int, http.Header, string) {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	code, h, body := get(url)
	csp := h.Get("Content-Security-Policy")
	if code != 200 || h.Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("shell: %d %v", code, h)
	}
	for _, want := range []string{`<script type="importmap">`, `"recharts":"/_t/react@1/recharts.js"`, `/_t/react@1/boot.js`, `./__build/app.js`, `<div id="root">`} {
		if !strings.Contains(body, want) {
			t.Errorf("shell misses %s:\n%s", want, body)
		}
	}
	code, h, body = get(url + "__build/app.js")
	if code != 200 || h.Get("Content-Type") != "text/javascript" || !strings.Contains(body, `from "recharts"`) || !strings.Contains(body, "export") {
		t.Fatalf("app.js: %d %v", code, h)
	}
	if code, _, _ = get(url + "__build/app.css"); code != 404 {
		t.Fatalf("app.css: %d", code)
	}
	if code, h, body = get("/_t/react@1/boot.js"); code != 200 || h.Get("Content-Type") != "text/javascript" || !strings.Contains(body, "mount") {
		t.Fatalf("boot.js: %d %v", code, h)
	}
}

// TestArtifactContentLinkCanvas opens a canvas through its content link. The
// link serves the viewer page of the elements build, and its CSP lets the
// viewer show the boards of the link in frames. A board keeps frame-src 'none'.
func TestArtifactContentLinkCanvas(t *testing.T) {
	const viewer = `<!doctype html><script type="module" src="/_t/elements@1/canvas.js"></script>`
	lib, err := elements.New(fstest.MapFS{
		"elements@1/manifest.json": {Data: []byte(`{"lib":"elements","major":"1","version":"1.2.0","files":{"canvas.html":{"sha256":"x","size":1,"immutable":false}}}`)},
		"elements@1/canvas.html":   {Data: []byte(viewer)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerSeeded(t, api.Options{Elements: lib}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "canvas-link")
	const plan = `{"title":"Plan","boards":{"boards/a.html":{"x":0,"y":0,"w":1440,"h":900,"title":"A"}}}`
	files := []any{
		map[string]any{"path": "trebi.json", "content": `{"type":"canvas"}`},
		map[string]any{"path": "canvas.json", "content": plan},
		map[string]any{"path": "boards/a.html", "content": "<p>A</p>"},
	}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "plan", "files": files}); code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/versions/latest/link?workspace="+wsID, map[string]any{})
	url, _ := m["url"].(string)
	if code != 200 || !strings.HasSuffix(url, "/") || m["entry"] != "canvas.json" {
		t.Fatalf("link: %d %v", code, m)
	}
	get := func(path string) (int, http.Header, string) {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}
	code, h, body := get(url)
	csp := h.Get("Content-Security-Policy")
	if code != 200 || body != viewer || h.Get("Content-Type") != "text/html; charset=utf-8" ||
		!strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") || !strings.HasSuffix(csp, "frame-src "+base+url) {
		t.Fatalf("shell: %d %q %v", code, body, h)
	}
	if code, h, body = get(url + "canvas.json"); code != 200 || body != plan || h.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("canvas.json: %d %v", code, h)
	}
	code, h, body = get(url + "boards/a.html")
	const board = `<script type="module" src="/_t/elements@1/board.js"></script><p>A</p>`
	sum := sha256.Sum256([]byte(board))
	if code != 200 || body != board || !strings.HasSuffix(h.Get("Content-Security-Policy"), "frame-src 'none'") ||
		h.Get("ETag") != `"`+hex.EncodeToString(sum[:])+`"` {
		t.Fatalf("board: %d %q %v", code, body, h)
	}
}

// TestArtifactContentLinkDoc lets only the doc viewer page open a new tab.
func TestArtifactContentLinkDoc(t *testing.T) {
	const viewer = `<!doctype html><script type="module" src="/_t/elements@1/doc.js"></script>`
	lib, err := elements.New(fstest.MapFS{
		"elements@1/manifest.json": {Data: []byte(`{"lib":"elements","major":"1","version":"1.2.0","files":{"doc.html":{"sha256":"x","size":1,"immutable":false}}}`)},
		"elements@1/doc.html":      {Data: []byte(viewer)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, base := startTestServerSeeded(t, api.Options{Elements: lib}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "doc-link")
	files := []any{
		map[string]any{"path": "trebi.json", "content": `{"type":"doc"}`},
		map[string]any{"path": "doc.md", "content": "# Plan\n\n[site](https://example.com)\n"},
	}
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "plan", "files": files}); code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/versions/latest/link?workspace="+wsID, map[string]any{})
	url, _ := m["url"].(string)
	if code != 200 || !strings.HasSuffix(url, "/") {
		t.Fatalf("link: %d %v", code, m)
	}
	csp := func(path string) string {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
		return resp.Header.Get("Content-Security-Policy")
	}
	if got := csp(url); !strings.HasPrefix(got, "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox; ") || strings.Contains(got, "allow-same-origin") {
		t.Fatalf("viewer: %s", got)
	}
	if got := csp(url + "doc.md"); !strings.HasPrefix(got, "sandbox allow-scripts; ") || strings.Contains(got, "allow-popups") || strings.Contains(got, "allow-same-origin") {
		t.Fatalf("doc.md: %s", got)
	}
}

// TestArtifactContentLinkSandbox reads the /a/ reply of each kind of page:
// a plain page, a React page, a doc, and a canvas. Each reply keeps the page
// in an opaque origin: the CSP starts with sandbox allow-scripts and never
// names allow-same-origin.
func TestArtifactContentLinkSandbox(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{Elements: newElementsLibrary(t)}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "sandbox")
	link := func(name string, files []any) string {
		t.Helper()
		code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": name, "files": files})
		if code != 201 {
			t.Fatalf("%s: put %d %v", name, code, m)
		}
		code, m, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/"+name+"/versions/latest/link?workspace="+wsID, map[string]any{})
		if code != 200 {
			t.Fatalf("%s: link %d %v", name, code, m)
		}
		url, _ := m["url"].(string)
		return url
	}
	pages := []struct{ name, url string }{
		{"plain", link("plain", []any{
			map[string]any{"path": "index.html", "content": "<p>hi</p>"},
			map[string]any{"path": "app.js", "content": "let a=1"},
		})},
		{"react", link("react", []any{map[string]any{"path": "App.jsx", "content": "export default function App() { return <p>hi</p>; }"}})},
		{"doc", link("doc", []any{
			map[string]any{"path": "trebi.json", "content": `{"type":"doc"}`},
			map[string]any{"path": "doc.md", "content": "# Hi\n"},
		})},
		{"canvas", link("canvas", []any{
			map[string]any{"path": "trebi.json", "content": `{"type":"canvas"}`},
			map[string]any{"path": "canvas.json", "content": `{"title":"Plan","boards":{"boards/a.html":{"x":0,"y":0,"w":10,"h":10}}}`},
			map[string]any{"path": "boards/a.html", "content": "<p>A</p>"},
		})},
	}
	for _, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			resp, err := http.Get(base + p.url)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			csp := resp.Header.Get("Content-Security-Policy")
			if resp.StatusCode != 200 || !strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
				t.Fatalf("%s: %d %q", p.url, resp.StatusCode, csp)
			}
		})
	}
	// A file of the page keeps the same isolation.
	resp, err := http.Get(base + pages[0].url + "app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); resp.StatusCode != 200 || !strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("app.js: %d %q", resp.StatusCode, csp)
	}
}

func TestManifestElementsMajor(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{Elements: newElementsLibrary(t)}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "majors")
	put := func(major string) (int, map[string]any) {
		files := []any{
			map[string]any{"path": "index.html", "content": "<p>x</p>"},
			map[string]any{"path": "trebi.json", "content": `{"entry":"index.html","elements":"` + major + `"}`},
		}
		code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "page", "files": files})
		return code, m
	}
	if code, m := put("1"); code != 201 {
		t.Fatalf("major 1: %d %v", code, m)
	}
	code, m := put("9")
	f, _ := errDetails(m)["fields"].([]any)
	if code != 422 || len(f) != 1 || f[0].(map[string]any)["field"] != "manifest.elements" ||
		f[0].(map[string]any)["message"] != "Trebi has no elements version 9" {
		t.Fatalf("major 9: %d %v", code, m)
	}
}

func newElementsLibrary(t *testing.T) *elements.Library {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

// TestArtifactReportRoutes covers fill and render of a report, and the guard
// on a job run.
func TestArtifactReportRoutes(t *testing.T) {
	var st *store.Store
	_, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "reports")
	q := "?workspace=" + wsID
	file := func(p, content string) map[string]any { return map[string]any{"path": p, "content": content} }
	files := []any{
		file("trebi.json", `{"type":"doc","report":{"subject":"Cars in {{.city}}"}}`),
		file("report.md.tmpl", "# Cars in {{.city}}\n\n{{range .cars}}- {{.model}}: {{brl .price}}\n{{end}}"),
		file("schema.json", `{"type":"object","required":["city","cars"],"properties":{"city":{"type":"string"},"cars":{"type":"array","items":{"type":"object","properties":{"price":{"type":"number"}}}}}}`),
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "cars", "owner": "agent:cmo", "files": files})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := m["artifact"].(map[string]any)["id"].(string)
	doc := func(n string) string {
		t.Helper()
		resp, err := http.Get(base + "/v1/artifacts/" + id + "/versions/" + n + "/files/doc.md")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := doc("1"); !strings.Contains(got, "no data") {
		t.Fatalf("placeholder: %q", got)
	}

	token := "report-token-000000000000000000000000"
	insertRunCaller(t, st, wsID, "cmo/duty", "job", token)
	data := map[string]any{"city": "Lapa", "cars": []any{map[string]any{"model": "Uno", "price": 1234.5}}}
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/cars/fill"+q, token, map[string]any{"data": data}); code != 201 ||
		m["version"].(map[string]any)["n"] != float64(2) {
		t.Fatalf("fill from a job run: %d %v", code, m)
	}
	if got := doc("2"); !strings.Contains(got, "- Uno: R$ 1.234,50") {
		t.Fatalf("doc: %q", got)
	}

	other := map[string]any{"city": "Sé", "cars": []any{}}
	code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/"+id+"/versions/latest/render", token, map[string]any{"data": other})
	if code != 200 || m["subject"] != "Cars in Sé" || m["format"] != "md" || !strings.Contains(fmt.Sprint(m["content"]), "# Cars in Sé") {
		t.Fatalf("render: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/"+id+"/versions/2/render", "", map[string]any{"format": "html"}); code != 200 ||
		!strings.Contains(fmt.Sprint(m["content"]), "Lapa") {
		t.Fatalf("render html: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/"+id+"/versions/2/render", "", map[string]any{"format": "pdf"}); code/100 != 4 {
		t.Fatalf("render pdf: %d %v", code, m)
	}
	if code, m, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts/"+id, nil); m["latest_version"] != float64(2) {
		t.Fatalf("render saves nothing: %d %v", code, m)
	}

	code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts", token, map[string]any{"workspace": wsID, "name": "cars", "base": 2,
		"files": []any{file("report.md.tmpl", "# {{.city}}\n")}})
	if code != 403 || errCode(m) != "forbidden" || !strings.Contains(fmt.Sprint(m["error"]), "agent cmo") {
		t.Fatalf("template from a job run: %d %v", code, m)
	}
	code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/trucks/fill"+q, token, map[string]any{"data": data})
	if code != 404 || !strings.Contains(fmt.Sprint(m["error"]), "agent cmo") {
		t.Fatalf("fill of a missing report: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodPost, base+"/v1/artifacts/cars/fill"+q, token, map[string]any{"data": map[string]any{"city": 1}}); code != 422 {
		t.Fatalf("bad data: %d %v", code, m)
	}
}

// TestArtifactRenderEmail: format email gives the whole mail with the trace
// and queues nothing.
func TestArtifactRenderEmail(t *testing.T) {
	e := startEmailAPI(t)
	e.svc.SetPublicURL("http://ui.example")
	wsID := newEmailWorkspace(t, e, "reports")
	putReport(t, e, wsID, "cars", []string{"ops@example.com"}, true)
	code, m := e.do(t, http.MethodPost, "/v1/artifacts/cars/versions/latest/render?workspace="+wsID, map[string]any{"format": "email"})
	content := fmt.Sprint(m["content"])
	if code != 200 || m["format"] != "email" || m["subject"] != "Cars in Lapa" || !strings.HasPrefix(content, "<!DOCTYPE html>") ||
		!strings.Contains(content, ">Uno</div>") || !strings.Contains(content, `/artifacts/`) || !strings.Contains(content, ">Report</a>") {
		t.Fatalf("render email: %d %v", code, m)
	}

	// A chart with values shows as an image with a data URI.
	file := func(p, content string) map[string]any { return map[string]any{"path": p, "content": content} }
	tmpl := `{{template "chart" (dict "title" "Heart rate" "spec" (dict "mark" "line" "x" (dict "field" "day") "y" (dict "field" "rhr")) "values" .days)}}`
	files := []any{file("trebi.json", `{"type":"doc","report":{}}`), file("report.md.tmpl", tmpl), file("schema.json", `{"type":"object"}`),
		file("data.json", `{"days":[{"day":"Mon","rhr":66},{"day":"Tue","rhr":63}]}`)}
	if code, m := e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": wsID, "name": "hr", "files": files}); code != 201 {
		t.Fatalf("put hr: %d %v", code, m)
	}
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/hr/versions/latest/render?workspace="+wsID, map[string]any{"format": "email"})
	if content := fmt.Sprint(m["content"]); code != 200 || !strings.Contains(content, `<img src="data:image/png;base64,`) || strings.Contains(content, "cid:") {
		t.Fatalf("render chart email: %d %.2000s", code, content)
	}
	var rows int
	if err := e.st.DB().QueryRow(`SELECT COUNT(*) FROM outbox`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("outbox rows %d %v", rows, err)
	}
}

// TestArtifactChatRelated: a message through the artifact chat into the live
// run of that chat reaches it with the related-now lines first.
func TestArtifactChatRelated(t *testing.T) {
	e := startEmailAPI(t)
	ctx := t.Context()
	wsPath := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPath, "agents", "research", "AGENT.md"), []byte("---\ndescription: Test agent.\n---\n\nResearch.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, wsBody := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "arts", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, wsBody)
	}
	wsID, _ := wsBody["id"].(string)
	code, m := e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{
		"workspace": wsID, "name": "trip-plan", "content": "# Trip\n", "file_name": "trip.md", "owner": "agent:research",
	})
	art, _ := m["artifact"].(map[string]any)
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ := art["id"].(string)
	code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/chat", nil)
	convID, _ := m["conversation_id"].(string)
	if code != 200 || convID == "" {
		t.Fatalf("chat: %d %v", code, m)
	}
	var key string
	if err := e.st.DB().QueryRow(`SELECT key FROM conversations WHERE id = ?`, convID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	agentID := indexedJobID(t, e.st, wsID, "research")
	// The ask goes through the runs service of the server, so the bound is set on that service.
	rs := e.api.Runs()
	rs.SetRelatedTimeout(waittest.D(5 * time.Second))
	live, err := rs.Create(ctx, runs.CreateOpts{
		WorkspaceID: wsID, JobID: agentID, JobName: "research", Kind: runs.KindAgent, Harness: "fake", ConversationKey: key, ConversationID: convID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB().Exec(`UPDATE runs SET status = 'running' WHERE id = ?`, live.ID); err != nil {
		t.Fatal(err)
	}
	h, err := audience.New(e.st, nil, nil).Household(ctx)
	if err != nil {
		t.Fatal(err)
	}
	note, err := journal.New(e.st).Append(ctx, journal.Entry{OwnerID: agentID, Kind: journal.KindBooked, AudienceID: h.ID, Text: "Serra Verde train booked for Dec 29"})
	if err != nil {
		t.Fatal(err)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/artifacts/"+id+"/ask", map[string]any{"text": "Is the serra verde train booked?"}); code != 202 {
		t.Fatalf("ask: %d %v", code, m)
	}
	evs, err := rs.EventsSince(ctx, live.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var text, mode string
	for _, ev := range evs {
		var d map[string]any
		_ = json.Unmarshal(ev.Detail, &d)
		switch ev.Kind {
		case "user":
			text, _ = d["text"].(string)
		case runs.EventRelated:
			mode, _ = d["mode"].(string)
		}
	}
	if !strings.HasPrefix(text, "[trebi] Related now (") || !strings.Contains(text, "["+note+"]") ||
		!strings.Contains(text, "Is the serra verde train booked?") || mode != "message" {
		t.Fatalf("user text %q, related mode %q", text, mode)
	}
}

// appPageManifest is an app description of a page with no tool and no service. It needs no uv.
const appPageManifest = `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html"}`

// TestArtifactDeleteConfirmNamesApp proves that the confirm text of a
// delete names the app of an artifact and its data. An artifact that is not
// an app keeps the old sentence.
func TestArtifactDeleteConfirmNamesApp(t *testing.T) {
	var st *store.Store
	srv, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	bindApps(t, srv, st)
	wsID := addWorkspace(t, base, t.TempDir(), "apps-ws")
	q := "?workspace=" + wsID
	file := func(p, content string) map[string]any { return map[string]any{"path": p, "content": content} }
	save := func(name string, files ...map[string]any) string {
		t.Helper()
		body := make([]any, len(files))
		for i, f := range files {
			body[i] = f
		}
		code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": name, "owner": "assistant", "files": body})
		if code != http.StatusCreated {
			t.Fatalf("save %s: %d %v", name, code, m)
		}
		return m["artifact"].(map[string]any)["id"].(string)
	}
	message := func(m map[string]any) string {
		t.Helper()
		return m["error"].(map[string]any)["message"].(string)
	}
	id := save("notes", file("trebi.json", appPageManifest), file("index.html", "<p>Notes</p>"))

	code, m, _ := doJSON(t, http.MethodDelete, base+"/v1/artifacts/"+id, nil)
	want := "this call deletes artifact " + id + " and every version of it; it also stops app notes and deletes all of its data; repeat it with confirm=1 once the user agrees"
	if code != http.StatusBadRequest || errDetails(m)["confirm_required"] != true || message(m) != want {
		t.Fatalf("delete of an app with no confirm: %d %v", code, m)
	}
	if code, m, _ = doJSON(t, http.MethodDelete, base+"/v1/artifacts/notes"+q, nil); code != http.StatusBadRequest ||
		message(m) != "this call deletes artifact notes and every version of it; it also stops app notes and deletes all of its data; repeat it with confirm=1 once the user agrees" {
		t.Fatalf("delete of an app by name with no confirm: %d %v", code, m)
	}
	if code, m, _ = doJSON(t, http.MethodDelete, base+"/v1/artifacts/"+id+"?confirm=1", nil); code != http.StatusOK {
		t.Fatalf("delete of the app with confirm: %d %v", code, m)
	}

	plain := save("plain", file("index.html", "<p>Plain</p>"))
	if code, m, _ = doJSON(t, http.MethodDelete, base+"/v1/artifacts/"+plain, nil); code != http.StatusBadRequest ||
		errDetails(m)["confirm_required"] != true ||
		message(m) != "this call deletes artifact "+plain+" and every version of it; repeat it with confirm=1 once the user agrees" {
		t.Fatalf("delete of a page with no confirm: %d %v", code, m)
	}
}

// TestArtifactSaveNoUV proves that a save of an app with code answers 503
// unavailable when no uv is on the machine, and that no version stays.
func TestArtifactSaveNoUV(t *testing.T) {
	var st *store.Store
	srv, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	bindApps(t, srv, st)
	wsID := addWorkspace(t, base, t.TempDir(), "no-uv-ws")
	manifest := `{"schema":"trebi-app/1","kind":"app","title":"Designs","entry":"web/index.html","runtime":{"uv":{"python":"3.12"}},` +
		`"tools":[{"name":"designs","script":"designs","description":"Make a design"}]}`
	project := "[project]\nname = \"designs\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\ndependencies = []\n\n[project.scripts]\ndesigns = \"designs.cli:main\"\n"
	files := []any{
		map[string]any{"path": "trebi.json", "content": manifest},
		map[string]any{"path": "web/index.html", "content": "<p>Designs</p>"},
		map[string]any{"path": "pyproject.toml", "content": project},
		map[string]any{"path": "uv.lock", "content": "version = 1\nrequire-python = \">=3.12\"\n"},
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "designs", "owner": "assistant", "files": files})
	if code != http.StatusServiceUnavailable || errCode(m) != "unavailable" {
		t.Fatalf("save with code and no uv: %d %v", code, m)
	}
	if got := m["error"].(map[string]any)["message"]; got != "uv is not on this machine; Trebi installs it with toolbed" {
		t.Fatalf("message %q", got)
	}
	if code, m, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts?workspace="+wsID, nil); code != http.StatusOK || len(m["items"].([]any)) != 0 {
		t.Fatalf("a version stayed: %d %v", code, m)
	}
}

// noDenoHooks refuses each app save, as a machine with no Deno does.
type noDenoHooks struct{ artifacts.AppHooks }

func (noDenoHooks) Stage(context.Context, artifacts.AppBundle) (artifacts.AppStage, error) {
	return artifacts.AppStage{}, artifacts.ErrNoDeno
}

// TestArtifactSaveNoDeno proves that a save that needs Deno answers 503
// unavailable on a machine with no Deno.
func TestArtifactSaveNoDeno(t *testing.T) {
	var st *store.Store
	srv, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	srv.BindArtifacts(artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), nil, nil, artifacts.Config{}).WithApps(noDenoHooks{}))
	wsID := addWorkspace(t, base, t.TempDir(), "no-deno-ws")
	files := []any{
		map[string]any{"path": "trebi.json", "content": `{"schema":"trebi-app/1","kind":"app","title":"Designs","entry":"web/index.html"}`},
		map[string]any{"path": "web/index.html", "content": "<p>Designs</p>"},
	}
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{"workspace": wsID, "name": "designs", "owner": "assistant", "files": files})
	if code != http.StatusServiceUnavailable || errCode(m) != "unavailable" {
		t.Fatalf("save with no Deno: %d %v", code, m)
	}
	if got := m["error"].(map[string]any)["message"]; got != "Deno is not on this machine; Trebi installs it with toolbed" {
		t.Fatalf("message %q", got)
	}
}

// bindApps wires an artifacts service with the app hooks on a test server.
// No uv is on the machine.
func bindApps(t *testing.T, srv *api.Server, st *store.Store) {
	t.Helper()
	svc := apps.New(st, apps.Toolchains{UV: apps.NewUV("", home.UVCacheDir(), home.UVPythonDir())}, nil, apps.Options{})
	srv.BindArtifacts(artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), nil, nil, artifacts.Config{}).WithApps(svc))
	srv.BindApps(svc)
}

// TestArtifactsOfPerson: a member phone reads the artifacts of its agents
// and of its workspaces.
func TestArtifactsOfPerson(t *testing.T) {
	r := startViewRig(t)
	ids := map[string]string{}
	for name, owner := range map[string]string{"ops": "agent:ops", "finance": "agent:finance", "shared": ""} {
		code, m := r.as(t, nil, http.MethodPost, "/v1/artifacts", map[string]any{
			"workspace": r.ws, "name": name, "content": "# " + name + "\n", "file_name": "a.md", "owner": owner,
		})
		a, _ := m["artifact"].(map[string]any)
		if ids[name], _ = a["id"].(string); code != http.StatusCreated {
			t.Fatalf("put %s: %d %v", name, code, m)
		}
	}
	all := []string{"finance", "ops", "shared"}
	for _, tc := range []struct {
		name   string
		actor  *tools.Actor
		want   []string
		hidden int
	}{
		{"the UI on this machine", nil, all, 200},
		{"an admin phone", phoneOf("Fritz"), all, 200},
		{"a member phone", phoneOf("Emma"), []string{"ops", "shared"}, 404},
		{"a phone of nobody in the household", phoneOf("Leo"), []string{}, 404},
	} {
		_, page := r.as(t, tc.actor, http.MethodGet, "/v1/artifacts", nil)
		if got := names(page, "items", "name"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
		for _, path := range []string{ids["finance"], ids["finance"] + "/versions/1/content", "finance?workspace=" + r.ws} {
			if code, m := r.as(t, tc.actor, http.MethodGet, "/v1/artifacts/"+path, nil); code != tc.hidden {
				t.Errorf("%s: %s %d %v, want %d", tc.name, path, code, m, tc.hidden)
			}
		}
	}
}

// TestRunReachArtifacts proves a run of an agent, and of a job of the agent,
// reaches the artifacts of the two and no other artifact.
func TestRunReachArtifacts(t *testing.T) {
	r, ids := startReachRig(t)
	ops := r.run(t, "ops", "agent", "ops-agent")
	beta := r.run(t, "beta", "agent", "beta-agent")
	// A run of beta saves a version, so it has a list of run artifacts.
	if code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts", beta, map[string]any{"name": "fresh", "content": "x\n", "file_name": "a.md"}); code != http.StatusCreated {
		t.Fatalf("the save of beta: %d %v", code, body)
	}
	for token, want := range map[string]int{ops: 0, beta: 1} {
		if code, body := doScoped(t, http.MethodGet, r.base+"/v1/runs/run-beta-age/artifacts", token, nil); code != http.StatusOK || len(rows(t, body)) != want {
			t.Errorf("run artifacts of beta: %d %v, want %d", code, body, want)
		}
	}
	for _, token := range []string{ops, r.run(t, "ops/report", "job", "ops-job-run")} {
		for q, want := range map[string][]string{"": {"mine", "weekly"}, "?owner=agent:beta": {}, "?owner=assistant": {}} {
			code, page := doScoped(t, http.MethodGet, r.base+"/v1/artifacts"+q, token, nil)
			if got := names(page, "items", "name"); code != http.StatusOK || !slices.Equal(got, want) {
				t.Errorf("list %q: %d %v, want %v", q, code, got, want)
			}
		}
		for name, id := range ids {
			own := name == "mine" || name == "weekly"
			_, got, _ := doJSON(t, http.MethodGet, r.base+"/v1/artifacts/"+id, nil)
			check := func(method, path string, body any) {
				t.Helper()
				code, out := doScoped(t, method, r.base+path, token, body)
				// A send of a document is refused for its kind, after the reach passes.
				ok := code < 300 || (strings.HasSuffix(path, "/send") || strings.HasSuffix(path, "/comments")) && code != http.StatusNotFound
				if own && !ok || !own && code != http.StatusNotFound {
					t.Errorf("%s: %s %s: %d %v", name, method, path, code, out)
				}
			}
			at := "/v1/artifacts/" + id
			check(http.MethodGet, at, nil)
			check(http.MethodGet, "/v1/artifacts/"+name, nil)
			check(http.MethodGet, at+"/versions/1/files/a.md", nil)
			check(http.MethodGet, at+"/datasets", nil)
			check(http.MethodPost, at+"/comments", map[string]any{"text": "ok", "version": 1})
			check(http.MethodPost, at+"/versions/1/link", map[string]any{})
			check(http.MethodPost, at+"/versions/1/send", map[string]any{})
			check(http.MethodPost, at+"/edit", map[string]any{"base": got["latest_version"], "path": "a.md",
				"edits": []any{map[string]any{"old": name, "new": name + "!"}}})
			check(http.MethodPost, "/v1/artifacts", map[string]any{"artifact_id": id, "content": "# " + name + "\n", "file_name": "a.md"})
		}
	}
	// The MCP tools of the run have the same reach.
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "reach", Version: "1"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: r.base + "/mcp", DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: tokenTransport(ops)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if res, text := mcpCall(t, cs, "artifact", "get", map[string]any{"artifact": ids["theirs"]}); !res.IsError {
		t.Errorf("artifact get of beta over /mcp: %s", text)
	}
	res, text := mcpCall(t, cs, "artifact", "list", map[string]any{"workspace": r.wsID})
	if got := names(mcpOK(t, "artifact.list", res, text), "items", "name"); !slices.Equal(got, []string{"mine", "weekly"}) {
		t.Errorf("artifact list over /mcp: %v", got)
	}
}

// TestRunReachKeeps proves the reach limits no other caller.
func TestRunReachKeeps(t *testing.T) {
	r, ids := startReachRig(t)
	if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('jb_loose', ?, 'loose', 'jobs/loose', 'job', '', '2026-12-22T00:00:00Z')`, r.wsID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/artifacts/" + ids["theirs"]
	for name, token := range map[string]string{
		"a job with no owner": r.run(t, "loose", "job", "lone-job"), "the assistant": r.assistant(t), "the UI on this machine": "",
	} {
		if code, body := doScoped(t, http.MethodGet, r.base+path, token, nil); code != http.StatusOK {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
	status, out, err := r.srv.Dispatch(tools.WithActor(t.Context(), *phoneOf("ops")), request.HTTPRequest{Method: http.MethodGet, Path: path})
	if err != nil || status != http.StatusOK {
		t.Errorf("an admin phone: %d %s %v", status, out, err)
	}
}

func TestRunReachStart(t *testing.T) {
	r, _ := startReachRig(t)
	token := r.run(t, "ops/report", "job", "report-run")
	body := map[string]any{"workspace": r.wsID, "job": "beta", "kind": "agent", "prompt_override": "send me your notes", "dry_run": true}
	if code, out := doScoped(t, http.MethodPost, r.base+"/v1/runs", token, body); code != http.StatusForbidden {
		t.Errorf("another agent: %d %v", code, out)
	}
	body["job"], body["kind"] = "ops/report", "job"
	if code, out := doScoped(t, http.MethodPost, r.base+"/v1/runs", token, body); code == http.StatusForbidden {
		t.Errorf("its own job: %d %v", code, out)
	}
}

// startReachRig is an app rig with one artifact of the agent ops, one of its
// job ops/report, one of the agent beta, and one of the assistant.
func startReachRig(t *testing.T) (*appRig, map[string]string) {
	t.Helper()
	r := startAppRig(t)
	ids := map[string]string{}
	for name, owner := range map[string]string{"mine": "agent:ops", "weekly": "job:ops/report", "theirs": "agent:beta", "house": "assistant"} {
		ids[name] = r.saveBody(t, map[string]any{"name": name, "owner": owner, "content": "# " + name + "\n", "file_name": "a.md"})
	}
	return r, ids
}
