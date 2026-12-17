package api_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinkedFolderRoutes(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "sling")

	otherDir := t.TempDir()
	writeAgentFixture(t, otherDir)
	otherID := addWorkspace(t, base, otherDir, "other")

	folder := t.TempDir()
	code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/linked-folders", map[string]any{
		"path": folder, "agent": "cmo",
	})
	if code != http.StatusCreated {
		t.Fatalf("add %d %v", code, body)
	}
	id, _ := body["id"].(string)
	if id == "" || body["workspace_id"] != wsID || body["workspace"] != "sling" ||
		body["agent_id"] == "" || body["agent"] != "cmo" || body["agent_state"] != "ok" ||
		body["context"] != "pointer" {
		t.Fatalf("link shape %v", body)
	}

	// A missing folder gives 400 validation with details.field.
	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/linked-folders", map[string]any{
		"path": filepath.Join(folder, "missing"), "agent": "cmo",
	})
	if code != http.StatusBadRequest || errCode(body) != "validation" || errDetails(body)["field"] != "path" {
		t.Fatalf("bad path %d %v", code, body)
	}

	// An unknown agent gives details.field agent.
	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/linked-folders", map[string]any{
		"path": t.TempDir(), "agent": "nobody",
	})
	if code != http.StatusBadRequest || errDetails(body)["field"] != "agent" {
		t.Fatalf("bad agent %d %v", code, body)
	}

	// The same path in a second workspace conflicts and names the first.
	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+otherID+"/linked-folders", map[string]any{
		"path": folder, "agent": "cmo",
	})
	if code != http.StatusConflict || errCode(body) != "conflict" {
		t.Fatalf("conflict %d %v", code, body)
	}

	// PATCH changes the context and returns the link.
	patchURL := base + "/v1/workspaces/" + wsID + "/linked-folders/" + id
	code, body, _ = doJSON(t, "PATCH", patchURL, map[string]any{"context": "matches"})
	if code != http.StatusOK || body["context"] != "matches" || body["revision"] != float64(2) {
		t.Fatalf("patch %d %v", code, body)
	}

	// An unknown link is 404, for the right workspace and for another one.
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/"+wsID+"/linked-folders/fld_nope", map[string]any{"context": "full"}); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown fid %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/"+otherID+"/linked-folders/"+id, map[string]any{"context": "full"}); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("other workspace %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/ws_nope/linked-folders/"+id, map[string]any{"context": "full"}); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown workspace %d %v", code, body)
	}

	// GET /v1/linked-folders?path= matches the exact path only.
	realFolder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(realFolder, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders?path="+url.QueryEscape(realFolder), nil)
	if code != http.StatusOK {
		t.Fatalf("list exact %d %v", code, body)
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 || body["truncated"] != false {
		t.Fatalf("exact path items %v", body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders?path="+url.QueryEscape(child), nil)
	if code != http.StatusOK {
		t.Fatalf("list child %d %v", code, body)
	}
	if items, _ := body["items"].([]any); len(items) != 0 {
		t.Fatalf("child matched parent link: %v", body)
	}

	// A run token cannot change a link.
	live := "folder-token-0000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")
	code, body = doScoped(t, "POST", base+"/v1/workspaces/"+wsID+"/linked-folders", live, map[string]any{
		"path": t.TempDir(), "agent": "cmo",
	})
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("run token add %d %v", code, body)
	}
	code, body = doScoped(t, "DELETE", patchURL, live, nil)
	if code != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Fatalf("run token delete %d %v", code, body)
	}

	// DELETE returns {deleted: fid} with no confirm gate.
	code, body, _ = doJSON(t, "DELETE", patchURL, nil)
	if code != http.StatusOK || body["deleted"] != id {
		t.Fatalf("delete %d %v", code, body)
	}
}

func TestFolderResolveRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "sling")
	folder := t.TempDir()

	// A missing or relative path gives 400 validation with details.field path.
	code, body, _ := doJSON(t, "GET", base+"/v1/linked-folders/resolve", nil)
	if code != http.StatusBadRequest || errCode(body) != "validation" || errDetails(body)["field"] != "path" {
		t.Fatalf("missing path %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders/resolve?path=relative/dir", nil)
	if code != http.StatusBadRequest || errCode(body) != "validation" || errDetails(body)["field"] != "path" {
		t.Fatalf("relative path %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders/resolve?path="+url.QueryEscape(folder)+"&context=bogus", nil)
	if code != http.StatusBadRequest || errDetails(body)["field"] != "context" {
		t.Fatalf("bad context %d %v", code, body)
	}

	// No link gives 200 with folder: null.
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders/resolve?path="+url.QueryEscape(folder), nil)
	if code != http.StatusOK {
		t.Fatalf("no link %d %v", code, body)
	}
	if v, ok := body["folder"]; !ok || v != nil {
		t.Fatalf("no link folder = %v (present %v)", v, ok)
	}

	// A linked folder resolves to the pointer text.
	code, link, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/linked-folders", map[string]any{
		"path": folder, "agent": "cmo",
	})
	if code != http.StatusCreated {
		t.Fatalf("add %d %v", code, link)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/linked-folders/resolve?path="+url.QueryEscape(folder)+"&message="+url.QueryEscape("the acme timeout is back"), nil)
	if code != http.StatusOK || body["folder"] == nil || body["context"] != "pointer" {
		t.Fatalf("resolve %d %v", code, body)
	}
	text, _ := body["text"].(string)
	if !strings.Contains(text, `workspace "sling"`) {
		t.Fatalf("text = %q", text)
	}
	if _, ok := body["match"]; ok {
		t.Fatalf("pointer link returned a match: %v", body)
	}
}
