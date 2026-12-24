package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

// TestPhoneDraftRights: a member phone makes no draft and accepts none.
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

	// Only an admin makes an agent or a job.
	local := ready("")
	call("Emma", request.BuildDraftGet(local), http.StatusForbidden)
	call("Emma", request.BuildDraftAccept("agent", local, nil), http.StatusForbidden)
	call("Emma", request.BuildAgentDraft(wsID, "Sort my invoices."), http.StatusForbidden)

	res := call("Fritz", request.BuildDraftAccept("agent", local, nil), http.StatusOK)
	mine := call("Fritz", request.HTTPRequest{Method: http.MethodGet, Path: request.BuildConversationsListPath("", "", "", "", "", 0, false)}, http.StatusOK)
	if got := names(mine, "conversations", "id"); !slices.Equal(got, []string{res["conversation"].(string)}) {
		t.Errorf("the list of the accepter: %v", got)
	}
	call("Emma", request.BuildJobDraft(res["conversation"].(string), "daily"), http.StatusForbidden)
}
