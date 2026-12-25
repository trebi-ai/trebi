package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnedJobRoutesUseFullPath(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	jobPath := filepath.Join(wsDir, "agents", "keeper", "build", "JOB.md")
	if err := os.MkdirAll(filepath.Dir(jobPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobPath, []byte("---\nharness: fake\n---\n\nBuild.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "owned-routes")

	code, body, _ := doJSON(t, "GET", base+"/v1/jobs/keeper/build?workspace="+wsID, nil)
	if code != http.StatusOK || body["name"] != "keeper/build" {
		t.Fatalf("nested show: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/jobs/keeper/build/run?workspace="+wsID, map[string]any{"harness": "fake"})
	if code != http.StatusCreated {
		t.Fatalf("nested run: %d %v", code, body)
	}

	// Each form of the path passes the confirm gate, which names the job.
	memPath := filepath.Join(filepath.Dir(jobPath), "MEMORY.md")
	const lesson = "## Context\n\nKeep me.\n\n## Lessons\n"
	for _, name := range []string{"keeper/build", "keeper%2Fbuild"} {
		if err := os.WriteFile(memPath, []byte(lesson), 0o644); err != nil {
			t.Fatal(err)
		}
		url := base + "/v1/jobs/" + name + "/memory?workspace=" + wsID
		code, body, _ = doJSON(t, "DELETE", url, nil)
		if code != http.StatusBadRequest || errDetails(body)["confirm_required"] != true || !strings.Contains(errMsg(body), "of job keeper/build;") {
			t.Fatalf("%s: memory reset with no confirm: %d %v", name, code, body)
		}
		if got, err := os.ReadFile(memPath); err != nil || string(got) != lesson {
			t.Fatalf("%s: a refused reset changed the memory: %q %v", name, got, err)
		}
		if code, body, _ = doJSON(t, "DELETE", url+"&confirm=1", nil); code != http.StatusOK {
			t.Fatalf("%s: memory reset: %d %v", name, code, body)
		}
		if got, err := os.ReadFile(memPath); err != nil || strings.Contains(string(got), "Keep me.") {
			t.Fatalf("%s: memory after the reset: %q %v", name, got, err)
		}
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/jobs/keeper/build/nope", nil); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("unknown job route: %d %v", code, body)
	}
}
