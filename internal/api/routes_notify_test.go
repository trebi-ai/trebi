package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/tools"
)

// globalRoute sets only the global layer.
type globalRoute []notify.Step

func (globalRoute) JobLayer(context.Context, string, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (globalRoute) AgentLayer(context.Context, string, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (globalRoute) WorkspaceLayer(context.Context, string) notify.LayerValues {
	return notify.LayerValues{}
}

func (g globalRoute) Global() notify.LayerValues {
	return notify.LayerValues{Route: g, RouteSet: true}
}

type noChannels struct{}

func (noChannels) ChannelProblem(string, string) string { return notify.ProblemNoConn }

// TestNotifyRoutes: route shows the problems; test skips each problem step
// and tests only the asked step.
func TestNotifyRoutes(t *testing.T) {
	s, base := startTestServer(t)
	if code, _, _ := doJSON(t, http.MethodGet, base+"/v1/notify/route", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("unbound route: %d", code)
	}
	s.BindRouter(notify.NewResolver(globalRoute{{Via: "whatsapp", To: "+1555"}, {Via: "email", To: "ops@example.com"}}, noChannels{}, nil))

	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/notify/route", nil)
	steps, _ := body["steps"].([]any)
	if code != http.StatusOK || len(steps) != 2 || body["source"] != "global" {
		t.Fatalf("route %d %v", code, body)
	}
	first, _ := steps[0].(map[string]any)
	second, _ := steps[1].(map[string]any)
	if first["problem"] != notify.ProblemNoConn || second["problem"] != notify.ProblemEmail {
		t.Fatalf("problems %v %v", first, second)
	}

	code, body, _ = doJSON(t, http.MethodPost, base+"/v1/notify/test", map[string]any{"step": 1})
	results, _ := body["results"].([]any)
	if code != http.StatusOK || len(results) != 1 {
		t.Fatalf("test %d %v", code, body)
	}
	if r, _ := results[0].(map[string]any); r["status"] != "skipped" || r["error"] != notify.ProblemEmail {
		t.Fatalf("result %v", r)
	}
	if code, _, _ := doJSON(t, http.MethodPost, base+"/v1/notify/test", map[string]any{"step": 5}); code != http.StatusBadRequest {
		t.Fatalf("out of range step: %d", code)
	}
}

// TestNotifySendRoute: a run sends news from its own workspace and as its
// own agent, and the item opens under the updates. Another workspace or
// agent is refused.
func TestNotifySendRoute(t *testing.T) {
	r := startPersonRig(t)
	_, ws, _ := doJSON(t, http.MethodPost, r.base+"/v1/workspaces", map[string]any{"path": t.TempDir(), "name": "house", "people": adminPeople("ops@example.com")})
	wsID, _ := ws["id"].(string)
	execAll(t, r.st, `INSERT INTO runs (id, status, harness, workspace_id, job_id, trace_id, updated_at, started_at) VALUES ('run_1', 'running', 'claude', '`+wsID+`', 'j', 't', 't', 't')`)
	run := &tools.Actor{Kind: "agent", Job: "cmo", RunID: "run_1", WorkspaceID: wsID}
	code, body := r.as(t, run, http.MethodPost, r.base+"/v1/notify/send", map[string]any{"title": "The filter is due", "text": "Order **two**.\n\n- now"})
	ids, _ := body["ids"].([]any)
	if code != http.StatusCreated || len(ids) != 1 {
		t.Fatalf("send: %d %v", code, body)
	}
	_, page := r.as(t, nil, http.MethodGet, r.base+"/v1/inbox?view=updates&workspace="+wsID+"&kind=escalation", nil)
	if got := titles(t, page); len(got) != 1 || got[0] != "The filter is due" {
		t.Fatalf("updates: %v", page)
	}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		body  map[string]any
		want  int
	}{
		{"another workspace", &tools.Actor{Kind: "agent", Job: "cmo", WorkspaceID: "ws_other"}, map[string]any{"workspace": wsID, "title": "x"}, http.StatusForbidden},
		{"another agent", run, map[string]any{"agent": "ellis", "title": "x"}, http.StatusForbidden},
		{"no title", run, map[string]any{}, http.StatusBadRequest},
		{"an unknown person", run, map[string]any{"title": "x", "to": []string{"Nobody"}}, http.StatusBadRequest},
		{"an unknown artifact", run, map[string]any{"title": "x", "artifact": "nope"}, http.StatusNotFound},
		{"no workspace", nil, map[string]any{"title": "x"}, http.StatusBadRequest},
	} {
		if code, body := r.as(t, tc.actor, http.MethodPost, r.base+"/v1/notify/send", tc.body); code != tc.want {
			t.Errorf("%s: %d %v, want %d", tc.name, code, body, tc.want)
		}
	}
	if code, body := r.as(t, nil, http.MethodGet, r.base+"/v1/notify/digest?person=Nobody", nil); code != http.StatusNotFound {
		t.Errorf("the digest of an unknown person: %d %v", code, body)
	}
}

// chatPeople are the people of a workspace, each with chat as the only step.
type chatPeople []string

func (p chatPeople) Persons(context.Context, string) ([]audience.Person, error) {
	out := make([]audience.Person, len(p))
	for i, name := range p {
		out[i] = audience.Person{Name: name, IDs: []string{"chat:" + name}, Role: audience.RoleAdmin,
			Notify: &notify.Rail{Order: []notify.RailStep{{Via: "chat"}}}}
	}
	return out, nil
}

func (p chatPeople) AgentPeople(context.Context, string, string) ([]string, error) { return p, nil }

func (p chatPeople) PlacePeople(context.Context, string, audience.Place, string) ([]string, error) {
	return p, nil
}

type goodSender struct{}

func (goodSender) Deliver(context.Context, outbox.Row) error { return nil }

// TestNotifySendFromChat: news goes out at once to a person who is not in the
// chat of the caller. This server has no email, so other news stays in the
// Inbox. The Inbox does not show who is in the chat.
func TestNotifySendFromChat(t *testing.T) {
	a := newAudienceFixture(t)
	ob := outbox.New(a.e.st)
	ob.Register(outbox.KindChannel, goodSender{}, outbox.Policy{Attempts: 1})
	svc := alerts.New(a.e.st, alerts.Options{People: chatPeople{"Emma", "Fritz", "Larco"}, Outbox: ob})
	a.e.api.BindControlPlane(nil, nil, nil, nil, svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	execAll(t, a.e.st, `UPDATE audiences SET members = members || '`+"\n"+a.inst+`:99@lid' WHERE id = 'aud_fdm'`)
	rig := &personRig{Server: a.e.api}
	actor := func(kind, run, conv string) *tools.Actor {
		return &tools.Actor{Kind: kind, RunID: run, Conversation: conv, Job: "asker", WorkspaceID: a.ws}
	}
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		to    string
		want  string
	}{
		{"the chat of another person", actor("agent", "run-emma", ""), "Fritz", "sent"},
		{"a group with the person", actor("agent", "run-larco", ""), "Fritz", "inbox"},
		{"a group without the person", actor("agent", "run-larco", ""), "Emma", "sent"},
		{"a chat with an unknown member", actor("agent", "run-fritz", ""), "Emma", "inbox"},
		{"the assistant of the admins", actor("assistant", "", "cui"), "Emma", "sent"},
		{"a person at the CLI", nil, "Emma", "inbox"},
	} {
		code, body := rig.as(t, tc.actor, http.MethodPost, "/v1/notify/send", map[string]any{"workspace": a.ws, "title": "Come at eight", "to": []string{tc.to}})
		people, _ := body["people"].([]any)
		if code != http.StatusCreated || len(people) != 1 {
			t.Fatalf("%s: %d %v", tc.name, code, body)
		}
		got, _ := people[0].(map[string]any)
		if got["state"] != tc.want || got["person"] != tc.to || got["text"] == "" {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
		id, _ := got["inbox_id"].(string)
		_, item := rig.as(t, nil, http.MethodGet, "/v1/inbox/"+id, nil)
		if sig, _ := item["signals"].(map[string]any); sig == nil || sig["from"] != nil {
			t.Errorf("%s: the item shows the chat: %v", tc.name, item["signals"])
		}
	}
}
