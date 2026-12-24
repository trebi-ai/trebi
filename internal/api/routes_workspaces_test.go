package api_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceMove(t *testing.T) {
	_, base := startTestServer(t)
	parent := t.TempDir()
	src := filepath.Join(parent, "src")
	if err := os.MkdirAll(filepath.Join(src, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	job := "---\nharness: fake\nworking_dir: " + src + "\n---\n\nDo " + src + "/alpha/run.sh\n"
	if err := os.WriteFile(filepath.Join(src, "alpha", "JOB.md"), []byte(job), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "alpha", "run.sh"), []byte("echo "+src+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, src, "move-ws")
	dest := filepath.Join(parent, "dest")

	code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/move", map[string]any{
		"path": dest, "dry_run": true,
	})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("unconfirmed dry-run %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/move?confirm=1", map[string]any{
		"path": dest, "dry_run": true,
	})
	if code != 200 {
		t.Fatalf("dry-run %d %v", code, body)
	}
	if body["dry_run"] != true {
		t.Fatalf("dry_run flag %v", body)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("dry-run moved src")
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/move?confirm=1", map[string]any{
		"path": dest,
	})
	if code != 200 {
		t.Fatalf("move %d %v", code, body)
	}
	if body["path"] != dest {
		t.Fatalf("path %v", body["path"])
	}
	rewritten, _ := body["rewritten"].([]any)
	if len(rewritten) == 0 {
		t.Fatalf("expected rewritten files: %v", body)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("src still there: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "alpha", "JOB.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), src) {
		t.Fatalf("JOB.md still has old path: %s", got)
	}

	code, show, _ := doJSON(t, "GET", base+"/v1/workspaces/"+wsID, nil)
	if code != 200 || show["path"] != dest {
		t.Fatalf("show %d %v", code, show)
	}
}

// TestWorkspacePatchContacts: the patch writes, reads, and clears the
// workspace trebi.yaml contacts, folds case, and keeps the other keys.
func TestWorkspacePatchContacts(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "allow-ws")
	if err := os.WriteFile(filepath.Join(wsDir, "trebi.yaml"),
		[]byte("assistant:\n  name: Ellis\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, body, _ := doJSON(t, "PATCH", base+"/v1/workspaces/"+wsID,
		map[string]any{"contacts": []string{" Emma@Example.com ", "@Partner.io", "slack-ocral:U0ABC"}})
	if code != 200 {
		t.Fatalf("patch %d %v", code, body)
	}
	got := body["contacts"].([]any)
	if len(got) != 3 || got[0] != "emma@example.com" || got[1] != "@partner.io" || got[2] != "slack-ocral:U0ABC" {
		t.Fatalf("contacts = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join(wsDir, "trebi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "emma@example.com") || !strings.Contains(string(raw), "name: Ellis") {
		t.Fatalf("trebi.yaml = %s", raw)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	if got := body["contacts"].([]any); len(got) != 3 || got[0] != "emma@example.com" {
		t.Fatalf("get contacts = %v", got)
	}

	// The keywords and the old name stay out of the workspace list.
	for _, bad := range []any{[]string{"admins"}, []string{"workspace"}, []string{"allowlist"}, []string{"not an address"}} {
		code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/"+wsID, map[string]any{"contacts": bad})
		if code != 400 {
			t.Fatalf("contacts %v: %d %v", bad, code, body)
		}
		if details := body["error"].(map[string]any)["details"].(map[string]any); details["field"] != "contacts" {
			t.Fatalf("details = %v", details)
		}
	}
	// null clears the list and keeps the rest of the file.
	code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/"+wsID,
		map[string]any{"contacts": nil})
	if code != 200 {
		t.Fatalf("clear %d %v", code, body)
	}
	if got, ok := body["contacts"]; ok && got != nil && len(got.([]any)) != 0 {
		t.Fatalf("cleared contacts = %v", got)
	}
	raw, err = os.ReadFile(filepath.Join(wsDir, "trebi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "contacts") {
		t.Fatalf("trebi.yaml keeps the contacts: %s", raw)
	}
	if !strings.Contains(string(raw), "name: Ellis") {
		t.Fatalf("trebi.yaml lost the assistant block: %s", raw)
	}
}
