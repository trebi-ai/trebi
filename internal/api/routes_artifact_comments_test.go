package api_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"strings"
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

func TestArtifactDocExportRoute(t *testing.T) {
	_, base := startTestServerSeeded(t, api.Options{}, nil)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "docs")
	q := "?workspace=" + wsID
	if code, m, _ := doJSON(t, http.MethodPost, base+"/v1/artifacts", map[string]any{
		"workspace": wsID, "name": "plan",
		"files": []any{
			map[string]any{"path": "trebi.json", "content": `{"type":"doc"}`},
			map[string]any{"path": "doc.md", "content": "# Plan\n\nText.\n"},
		},
	}); code != 201 {
		t.Fatalf("put doc: %d %v", code, m)
	}
	export := func(format string) (*http.Response, []byte) {
		t.Helper()
		resp, err := http.Post(base+"/v1/artifacts/plan/versions/latest/export"+q, "application/json", strings.NewReader(`{"format":"`+format+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	cases := []struct{ format, mime, file string }{
		{"md", "text/markdown", "plan.md"},
		{"html", "text/html", "plan.html"},
		{"docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "plan.docx"},
	}
	for _, tc := range cases {
		resp, body := export(tc.format)
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), tc.mime) ||
			!strings.Contains(resp.Header.Get("Content-Disposition"), tc.file) || len(body) == 0 {
			t.Fatalf("%s: %d %q %q", tc.format, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"))
		}
		if tc.format == "docx" {
			if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err != nil {
				t.Fatalf("docx is not a zip: %v", err)
			}
		}
	}
	if resp, _ := export("pdf"); resp.StatusCode != 422 {
		t.Fatalf("bad format = %d", resp.StatusCode)
	}
}
