package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/drafts"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

type draftAsker string

func (a draftAsker) Ask(context.Context, string) (decisions.Result, error) {
	return decisions.Result{Raw: []byte(a)}, nil
}

// TestPhoneDraftRights: a member phone gets no more rights through a draft
// than it has directly.
func TestPhoneDraftRights(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	wss := phonePeople(t, st)
	list, err := wss.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wsID := list[0].ID
	srv := api.New(st, api.Options{})
	svc := drafts.New(drafts.Deps{
		Store: st, Workspaces: wss, Files: files.New(0), Conversations: conversations.New(st).WithWorkspaces(wss),
		Ask: draftAsker(`{"name":"invoices","instructions":"Sort.","people":["Fritz"]}`),
	})
	t.Cleanup(svc.Close)
	srv.BindDrafts(svc)
	if _, err := srv.ListenAndServe("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, srv)

	call := func(person string, req request.HTTPRequest, want int) map[string]any {
		t.Helper()
		body, err := json.Marshal(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(req.Method, req.Path, strings.NewReader(string(body)))
		r.RemoteAddr = "127.0.0.1:5000"
		if person != "" {
			r = r.WithContext(tools.WithActor(r.Context(), *phoneOf(person)))
		}
		rec := httptest.NewRecorder()
		srv.Root().ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s %s as %q = %d %s, want %d", req.Method, req.Path, person, rec.Code, rec.Body, want)
		}
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out) // an error reply also is an object
		return out
	}
	ready := func(person string) string {
		t.Helper()
		id := call(person, request.BuildAgentDraft(wsID, "Sort my invoices."), http.StatusAccepted)["id"].(string)
		waittest.Until(t, "draft ready", func() bool {
			return call(person, request.BuildDraftGet(id), http.StatusOK)["status"] == drafts.StatusReady
		})
		return id
	}

	// A draft of this machine is for Fritz. Emma cannot see or accept it.
	local := ready("")
	call("Emma", request.BuildDraftGet(local), http.StatusNotFound)
	call("Emma", request.BuildDraftAccept("agent", local, nil), http.StatusNotFound)
	call("", request.BuildDraftAccept("job", local, nil), http.StatusNotFound)

	// Emma's own proposal cannot name more people.
	own := ready("Emma")
	call("Emma", request.BuildDraftAccept("agent", own, map[string]any{
		"name": "invoices", "instructions": "Sort.", "people": []string{"Emma", "Fritz"},
	}), http.StatusForbidden)

	// Fritz makes an agent for himself. Emma cannot make a job from its thread.
	res := call("Fritz", request.BuildDraftAccept("agent", local, nil), http.StatusOK)
	call("Emma", request.BuildJobDraft(res["conversation"].(string), "daily"), http.StatusNotFound)
}
