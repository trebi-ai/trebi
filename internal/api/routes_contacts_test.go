package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/runs"
)

// contactsFixture is a workspace with one agent that has a contact, and
// two jobs of that agent.
type contactsFixture struct {
	e    *emailAPIServer
	ws   string
	path string
}

// token inserts a running run of kind and returns its token.
func (f contactsFixture) token(t *testing.T, run, kind, name string) string {
	t.Helper()
	tok := "run-token-" + run + "-000000000000000000"
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.e.st.DB().Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		run, f.ws, indexedJobID(t, f.e.st, f.ws, name), kind, "running", "trace", now, now,
		runs.HashActorToken(tok)); err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f contactsFixture) send(t *testing.T, tok, addr string) (int, map[string]any) {
	t.Helper()
	return doScoped(t, http.MethodPost, f.e.base+"/v1/email/send", tok, map[string]any{
		"workspace": f.ws, "to": []string{addr}, "subject": "s", "text": "t",
	})
}

func TestEmailSendAgentOutsideContactsRefused(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-agent", "agent", "research")
	for _, addr := range []string{"a@x.io", "ops@example.com"} {
		if code, m := f.send(t, tok, addr); code != http.StatusOK {
			t.Fatalf("send to %s: %d %v", addr, code, m)
		}
	}
	// The agent list has no workspace keyword, so a job contact stays out.
	code, m := f.send(t, tok, "j@x.io")
	if code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("outside contact: %d %v", code, m)
	}
	if held := f.heldItems(t); len(held) != 0 {
		t.Fatalf("a refused send is held: %v", held)
	}
	details, _ := m["error"].(map[string]any)["details"].(map[string]any)
	if details["recipient"] != "j@x.io" || !strings.Contains(strings.Join(anyStrings(details["fix"]), "\n"), "contacts in AGENT.md of research") {
		t.Fatalf("details = %v", details)
	}
	page, err := f.e.api.Alerts().List(t.Context(), alerts.ListOpts{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var raised int
	for _, item := range page.Items {
		if item.AlertKind == string(alerts.KindRecipientRefused) {
			raised++
		}
	}
	if raised != 1 {
		t.Fatalf("recipient_refused alerts = %d, want 1", raised)
	}
}

func TestEmailSendSiblingJobRefused(t *testing.T) {
	f := newContactsFixture(t)
	sibling := f.token(t, "run-sibling", "job", "research/sibling")
	if code, m := f.send(t, sibling, "a@x.io"); code != http.StatusOK {
		t.Fatalf("agent contact: %d %v", code, m)
	}
	if code, m := f.send(t, sibling, "j@x.io"); code != http.StatusBadRequest {
		t.Fatalf("contact of the other job: %d %v", code, m)
	}
}

// TestDraftSendByRunGated: a run that sends a draft passes the same gate as
// an email send. A person send has no gate.
func TestDraftSendByRunGated(t *testing.T) {
	f := newContactsFixture(t)
	draft := func(name, to string) {
		t.Helper()
		code, m := f.e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{
			"workspace": f.ws, "name": name, "owner": "agent:research",
			"content": "---\nkind: email\nfrom: trebi\nto: [" + to + "]\nsubject: Hello\n---\nHello.\n",
		})
		if code != http.StatusCreated {
			t.Fatalf("draft %s: %d %v", name, code, m)
		}
	}
	draft("inside", "a@x.io")
	draft("outside", "stranger@example.net")
	tok := f.token(t, "run-draft", "agent", "research")
	url := f.e.base + "/v1/artifacts/%s/versions/latest/send?workspace=" + f.ws
	post := func(name string) (int, map[string]any) {
		return doScoped(t, http.MethodPost, strings.Replace(url, "%s", name, 1), tok, map[string]any{})
	}
	if code, m := post("inside"); code != http.StatusOK {
		t.Fatalf("run send inside: %d %v", code, m)
	}
	if code, m := post("outside"); code != http.StatusBadRequest {
		t.Fatalf("run send outside: %d %v", code, m)
	}
}

func TestJobPatchContactsByRunForbidden(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-job", "job", "research/digest")
	code, m := doScoped(t, http.MethodPatch, f.e.base+"/v1/jobs/research/digest?workspace="+f.ws, tok,
		map[string]any{"contacts": []string{"j@x.io", "evil@x.io"}})
	if code != http.StatusForbidden {
		t.Fatalf("widen by run: %d %v", code, m)
	}
	// A patch that keeps the list is no change.
	code, m = doScoped(t, http.MethodPatch, f.e.base+"/v1/jobs/research/digest?workspace="+f.ws, tok,
		map[string]any{"contacts": []string{"J@x.io"}})
	if code != http.StatusOK {
		t.Fatalf("same list by run: %d %v", code, m)
	}
}

// TestAgentPatchContactsByAgentProposes: an agent run that widens its own
// contacts creates a proposal and the file stays as it is.
func TestAgentPatchContactsByAgentProposes(t *testing.T) {
	f := newContactsFixture(t)
	tok := f.token(t, "run-propose", "agent", "research")
	code, m := doScoped(t, http.MethodPatch, f.e.base+"/v1/workspaces/"+f.ws+"/agents/research", tok,
		map[string]any{"contacts": []string{"a@x.io", "evil@x.io"}})
	if code != http.StatusAccepted || m["proposal_id"] == "" {
		t.Fatalf("agent patch: %d %v", code, m)
	}
	raw, err := os.ReadFile(filepath.Join(f.path, "agents", "research", "AGENT.md"))
	if err != nil || strings.Contains(string(raw), "evil@x.io") {
		t.Fatalf("AGENT.md = %q, %v", raw, err)
	}
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, item := range list {
		out[i], _ = item.(string)
	}
	return out
}

func newContactsFixture(t *testing.T) contactsFixture {
	t.Helper()
	e := startEmailAPI(t)
	wsPath := filepath.Join(t.TempDir(), "ws")
	writeTestFile(t, filepath.Join(wsPath, "TREBI.md"), "---\nharness: fake\n---\n\nAssistant.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [a@x.io]\ncontacts_other: block\n---\n\nResearch.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "asker", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [a@x.io]\n---\n\nAsker.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "other", "AGENT.md"),
		"---\ndescription: Test agent.\ncontacts: [a@x.io]\n---\n\nAnother asker.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "asker", "digest", "JOB.md"),
		"---\nharness: fake\ncontacts: [j@x.io]\n---\n\nDo work.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "digest", "JOB.md"),
		"---\nharness: fake\ncontacts: [j@x.io]\n---\n\nDo work.\n")
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "sibling", "JOB.md"),
		"---\nharness: fake\n---\n\nDo work.\n")
	code, body := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "contacts", "people": adminPeople("ops@example.com")})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, body)
	}
	id, _ := body["id"].(string)
	return contactsFixture{e: e, ws: id, path: wsPath}
}
