package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/waittest"
)

var tinyPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00") //nolint:gochecknoglobals // test fixture

func TestUploadRoutes(t *testing.T) {
	base := startUploadServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "up-ws")
	otherID := addWorkspace(t, base, t.TempDir(), "up-other")
	url := base + "/v1/workspaces/" + wsID + "/uploads"

	code, u := postUpload(t, url, tinyPNG)
	if code != 201 || u["mime"] != "image/png" || u["kind"] != "image" || !strings.HasPrefix(u["id"].(string), "upl_") {
		t.Fatalf("put %d %v", code, u)
	}
	id := u["id"].(string)

	resp, err := http.Get(url + "/" + id)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(b, tinyPNG) {
		t.Fatalf("get %d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}

	for _, c := range []struct{ query, body, name string }{
		{"?name=..%2Fnotes%201.txt", "just some text", "notes 1.txt"},
		{"?name=a.html", "<html><script>1</script></html>", "a.html"},
		{"?name=a.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`, "a.svg"},
		{"", "x", "file"},
	} {
		code, u := postUpload(t, url+c.query, []byte(c.body))
		if code != 201 || u["name"] != c.name || u["kind"] != "file" {
			t.Fatalf("put %q: %d %v", c.name, code, u)
		}
		resp, err := http.Get(url + "/" + u["id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		_, p, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
		if string(b) != c.body || resp.Header.Get("Content-Type") != "application/octet-stream" || p["filename"] != c.name ||
			resp.Header.Get("Content-Security-Policy") != "sandbox" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("get %q: %q %v", c.name, b, resp.Header)
		}
	}
	big := append(append([]byte{}, tinyPNG...), make([]byte, 100)...)
	if code, body := postUpload(t, url, big); code != 413 {
		t.Fatalf("large %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "GET", base+"/v1/workspaces/"+otherID+"/uploads/"+id, nil); code != 404 {
		t.Fatalf("other workspace %d %v", code, body)
	}

	if err := os.WriteFile(filepath.Join(wsDir, "shot.png"), tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := postUpload(t, url+"?path=shot.png", nil); code != 201 || body["mime"] != "image/png" {
		t.Fatalf("path %d %v", code, body)
	}
	if code, body := postUpload(t, url+"?path=../x.png", nil); code != 400 {
		t.Fatalf("outside path %d %v", code, body)
	}
}

// TestConversationSendAttachments: an image and a file with no text reach the
// assistant, and the message and the user event carry both.
func TestConversationSendAttachments(t *testing.T) {
	base := startUploadServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "att-ws")
	otherID := addWorkspace(t, base, t.TempDir(), "att-other")
	writeAssistant(t, wsDir)
	_, u := postUpload(t, base+"/v1/workspaces/"+wsID+"/uploads", tinyPNG)
	id := u["id"].(string)
	_, f := postUpload(t, base+"/v1/workspaces/"+wsID+"/uploads?name=q3.csv", []byte("a,b"))
	_, foreign := postUpload(t, base+"/v1/workspaces/"+otherID+"/uploads", tinyPNG)

	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{"workspace": wsID, "origin_channel": "ui"})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	cid := conv["id"].(string)
	msgs := base + "/v1/conversations/" + cid + "/messages"

	for _, bad := range []string{"upl_missing", foreign["id"].(string), "../etc/passwd"} {
		if code, body, _ := doJSON(t, "POST", msgs, map[string]any{"attachments": []string{bad}}); code != 400 {
			t.Fatalf("attachment %q: %d %v", bad, code, body)
		}
	}
	code, sent, _ := doJSON(t, "POST", msgs, map[string]any{"attachments": []string{id, f["id"].(string)}})
	if code != 201 || sent["delivery"] != "prompted" {
		t.Fatalf("send %d %v", code, sent)
	}
	waittest.Until(t, "session done", func() bool {
		_, c, _ := doJSON(t, "GET", base+"/v1/conversations/"+cid, nil)
		sess, _ := c["session"].(map[string]any)
		return sess != nil && (sess["status"] == assistant.StatusIdle || sess["status"] == assistant.StatusClosed)
	})

	_, body, _ := doJSON(t, "GET", msgs+"?limit=10", nil)
	want := mustJSONString(t, map[string]any{"attachments": []any{id}, "files": []any{
		map[string]any{"id": f["id"], "kind": "file", "name": "q3.csv", "mime": "text/plain", "size": 3},
	}})
	carries := func(v any) bool {
		m, _ := v.(map[string]any)
		return mustJSONString(t, map[string]any{"attachments": m["attachments"], "files": m["files"]}) == want
	}
	if !carries(sent["message"]) || !slices.ContainsFunc(body["messages"].([]any), carries) {
		t.Fatalf("messages lack the files: %v %v", sent, body)
	}
	_, body, _ = doJSON(t, "GET", base+"/v1/conversations/"+cid+"/events", nil)
	if !slices.ContainsFunc(body["events"].([]any), carries) {
		t.Fatalf("user event lacks the files: %v", body)
	}
}

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// startUploadServer starts a server with a 64-byte upload limit.
func startUploadServer(t *testing.T) string {
	t.Helper()
	_, base := startTestServerSeeded(t, api.Options{}, func(*store.Store) {
		f, err := os.OpenFile(filepath.Join(home.Base(), "config.yaml"), os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("uploads:\n  max_bytes: 64\n"); err != nil {
			t.Fatal(err)
		}
	})
	return base
}

func postUpload(t *testing.T, url string, body []byte) (int, map[string]any) {
	t.Helper()
	resp, err := http.Post(url, "application/octet-stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}
