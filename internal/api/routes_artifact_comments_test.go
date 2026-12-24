package api_test

import (
	"net/http"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
)

func TestArtifactDocCommentRoutes(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "docs")
	q := "?workspace=" + wsID
	code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{
		"workspace": wsID, "name": "plan",
		"files": []any{
			map[string]any{"path": "trebi.json", "content": `{"type":"doc"}`},
			map[string]any{"path": "doc.md", "content": "# Plan\n\nRevenue grew by **ten** percent.\n"},
		},
	})
	if code != 201 {
		t.Fatalf("put doc: %d %v", code, m)
	}

	code, c, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/comments"+q, map[string]any{
		"text": "Check this figure.", "anchor": map[string]any{"quote": "grew by ten percent"},
	})
	id, _ := c["id"].(string)
	if code != 201 || id == "" || c["state"] != "open" || c["author_kind"] != "user" || c["revision"] != float64(1) {
		t.Fatalf("add: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/comments"+q, map[string]any{
		"text": "Nowhere.", "anchor": map[string]any{"quote": "not in the doc"},
	}); code != 422 || errCode(c) != "invalid" {
		t.Fatalf("bad anchor: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/comments"+q, map[string]any{"text": "No anchor."}); code != 422 {
		t.Fatalf("no anchor: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodPost, base+"/v1/artifacts/plan/comments"+q, map[string]any{"text": "Reply.", "parent_id": id}); code != 201 || c["parent_id"] != id {
		t.Fatalf("reply: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts/plan/comments"+q+"&state=open", nil); code != 200 || len(c["items"].([]any)) != 2 {
		t.Fatalf("list: %d %v", code, c)
	}

	patch := func(rev string, body map[string]any) (int, map[string]any) {
		code, m, _ := doJSONHeaders(t, http.MethodPatch, base+"/v1/artifacts/plan/comments/"+id+q, body, map[string]string{"If-Match": rev})
		return code, m
	}
	if code, c = patch("9", map[string]any{"state": "resolved"}); code != 412 || errCode(c) != "precondition_failed" {
		t.Fatalf("stale patch: %d %v", code, c)
	}
	if code, c = patch("1", map[string]any{"state": "resolved"}); code != 200 || c["state"] != "resolved" || c["revision"] != float64(2) {
		t.Fatalf("patch: %d %v", code, c)
	}
	if code, c = patch("2", map[string]any{"state": "nonsense"}); code != 422 {
		t.Fatalf("bad state: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodGet, base+"/v1/artifacts/plan/comments"+q+"&state=open", nil); code != 200 || len(c["items"].([]any)) != 0 {
		t.Fatalf("list open after resolve: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodDelete, base+"/v1/artifacts/plan/comments/"+id+q, nil); code != 200 || c["deleted"] != id {
		t.Fatalf("delete: %d %v", code, c)
	}
	if code, c, _ = doJSON(t, http.MethodDelete, base+"/v1/artifacts/plan/comments/"+id+q, nil); code != 404 {
		t.Fatalf("delete again: %d %v", code, c)
	}
}
