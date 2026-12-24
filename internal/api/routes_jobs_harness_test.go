package api_test

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// TestJobDetailResolvedChoice covers the resolved harness, model, and effort
// of the job detail, each with its source.
func TestJobDetailResolvedChoice(t *testing.T) {
	_, base, _ := startAPI(t)
	_, wsID := harnessWorkspace(t, base)

	code, plain, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fplain?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("get plain %d %v", code, plain)
	}
	for k, want := range map[string]string{
		"resolved_harness": "codex", "harness_source": job.ChoiceAgent,
		"resolved_model": "gpt-5", "model_source": job.ChoiceAgent,
		"effort_source": job.ChoiceDefault,
	} {
		if plain[k] != want {
			t.Fatalf("plain %s=%v want %q: %v", k, plain[k], want, plain)
		}
	}

	// The agent model is for codex, so a claude job does not take it.
	code, pinned, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2Fpinned?workspace="+wsID, nil)
	if code != http.StatusOK {
		t.Fatalf("get pinned %d %v", code, pinned)
	}
	if pinned["resolved_harness"] != "claude" || pinned["harness_source"] != job.ChoiceJob {
		t.Fatalf("pinned harness: %v", pinned)
	}
	if pinned["model_source"] != job.ChoiceDefault || pinned["resolved_model"] == "gpt-5" {
		t.Fatalf("pinned model: %v %v", pinned["resolved_model"], pinned["model_source"])
	}
}

// harnessWorkspace has agent ops (harness codex, model gpt-5) with job
// "plain" (no harness) and job "pinned" (harness claude).
func harnessWorkspace(t *testing.T, base string) (string, string) {
	t.Helper()
	wsDir := t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "ops", "AGENT.md"):         "---\ndescription: Ops agent.\nharness:\n  name: codex\n  model: gpt-5\n---\n\nRun ops.\n",
		filepath.Join(wsDir, "agents", "ops", "plain", "JOB.md"):  "---\ndescription: Plain job.\n---\n\nDo work.\n",
		filepath.Join(wsDir, "agents", "ops", "pinned", "JOB.md"): "---\nharness: claude\n---\n\nDo work.\n",
	})
	return wsDir, addWorkspace(t, base, wsDir, "harness-ws")
}

func listJobs(t *testing.T, base, query string) map[string]map[string]any {
	t.Helper()
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs?"+query, nil)
	if code != http.StatusOK {
		t.Fatalf("list jobs %d %v", code, body)
	}
	out := map[string]map[string]any{}
	items, _ := body["jobs"].([]any)
	for _, it := range items {
		m := it.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}
