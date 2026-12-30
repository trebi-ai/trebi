package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/relay"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// phoneRig is a daemon with two workspaces. Fritz is an admin of home-ws and
// a member of side-ws. Emma is a member of home-ws.
type phoneRig struct {
	s          *Server
	st         *store.Store
	home, side string // workspace ids
}

// call sends a request as the phone of the person with full access.
func (r phoneRig) call(t *testing.T, person, method, path, body string) (int, string) {
	t.Helper()
	return r.as(t, tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: person}, method, path, body)
}

// as sends a request as the actor. An actor with no kind is this machine.
func (r phoneRig) as(t *testing.T, actor tools.Actor, method, path, body string) (int, string) {
	t.Helper()
	// The bus stream ends only with its context.
	limit := waittest.D(30 * time.Second)
	if strings.HasPrefix(path, "/v1/stream") {
		limit = time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	if actor.Kind != "" {
		ctx = tools.WithActor(ctx, actor)
	}
	rec := httptest.NewRecorder()
	r.s.Root().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
	return rec.Code, rec.Body.String()
}

// TestMemberPhoneRoutes: a new route is refused for the phone of a member
// with no other work. A write that opens must be added to this list.
func TestMemberPhoneRoutes(t *testing.T) {
	writes := []string{
		"DELETE /v1/apps/{id}/records/{type}/{rid}",
		"DELETE /v1/conversations/{id}",
		"DELETE /v1/conversations/{id}/messages/{message}/reaction",
		"DELETE /v1/people/{name}/browsers",
		"DELETE /v1/people/{name}/browsers/{id}",
		"PATCH /v1/apps/{id}/records/{type}/{rid}",
		"PATCH /v1/conversations/{id}",
		"PATCH /v1/notify/settings",
		"PATCH /v1/workspaces/{id}/people/{name}",
		"POST /v1/apps/{id}/files",
		"POST /v1/apps/{id}/operations/{op}/call",
		"POST /v1/apps/{id}/records/{type}",
		"POST /v1/artifacts/{id}/versions/{n}/link",
		"POST /v1/conversations",
		"POST /v1/conversations/{id}/interrupt",
		"POST /v1/conversations/{id}/messages",
		"POST /v1/conversations/{id}/read-now",
		"POST /v1/conversations/{id}/view",
		"POST /v1/conversations/{id}/view/results",
		"POST /v1/inbox/apply",
		"POST /v1/mobile/log",
		"POST /v1/questions/{id}/answer",
		"POST /v1/requests/{id}/answer",
		"POST /v1/requests/{id}/dismiss",
		"POST /v1/runs/{id}/approve",
		"POST /v1/speech/transcriptions",
		"POST /v1/workspaces/{id}/uploads",
		"PUT /v1/conversations/{id}/messages/{message}/reaction",
		"PUT /v1/people/{name}/password",
		"PUT /v1/presence",
		"PUT /v1/workspaces/{id}/agents/{name}/notify",
	}
	universe := mcpRouteUniverse(t)
	var got []string
	for route := range memberRoutes {
		if !universe[route] {
			t.Errorf("no such route: %s", route)
		}
		if !strings.HasPrefix(route, "GET ") {
			got = append(got, route)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, writes) {
		t.Errorf("member writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(writes, "\n"))
	}

	rig := newPhoneRig(t)
	wildcard := regexp.MustCompile(`\{[^}]+\}`)
	for route := range universe {
		method, pattern, _ := strings.Cut(route, " ")
		path := wildcard.ReplaceAllString(strings.Replace(pattern, "/v1/workspaces/{id}", "/v1/workspaces/"+rig.home, 1), "x")
		if memberRoutes[route] {
			continue
		}
		if code, body := rig.call(t, "Emma", method, path, `{}`); code != http.StatusForbidden || !strings.Contains(body, memberMessage) {
			t.Errorf("a member uses %s: %d %s", route, code, body)
		}
	}
	for _, path := range []string{"/mcp", "/v1/not-a-route"} {
		if code, body := rig.call(t, "Emma", http.MethodPost, path, `{}`); code != http.StatusForbidden {
			t.Errorf("a member uses %s: %d %s", path, code, body)
		}
	}
}

// TestMemberPhoneScreens: each call of a normal screen of the app works for
// a member.
func TestMemberPhoneScreens(t *testing.T) {
	rig := newPhoneRig(t)
	rig.s.selfCheck = func(context.Context) relay.ConnectionReport {
		return relay.ConnectionReport{Cause: relay.CauseFirewall, TopApp: &relay.FirewallApp{Name: "Busy", Share: 0.8}}
	}
	ws := rig.home
	for _, path := range []string{
		"/v1/system/health", "/v1/system/overview", "/v1/system/connection", "/v1/cloud/status", "/v1/stream",
		"/v1/workspaces", "/v1/workspaces/" + ws, "/v1/workspaces/" + ws + "/agents", "/v1/agents", "/v1/jobs",
		"/v1/conversations", "/v1/conversations?workspace=" + ws, "/v1/inbox", "/v1/requests",
		"/v1/approvals?state=pending", "/v1/artifacts",
	} {
		if code, body := rig.call(t, "Emma", http.MethodGet, path, ""); code != http.StatusOK {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	// The app learns the role from health.
	for person, member := range map[string]bool{"Emma": true, "Fritz": false} {
		_, body := rig.call(t, person, http.MethodGet, "/v1/system/health", "")
		if strings.Contains(body, `"member":true`) != member || strings.Contains(body, `"drafts"`) == member {
			t.Errorf("health of %s: %s", person, body)
		}
		_, body = rig.call(t, person, http.MethodGet, "/v1/system/connection", "")
		if !strings.Contains(body, `"cause":"firewall"`) || strings.Contains(body, "top_app") == member {
			t.Errorf("connection of %s: %s", person, body)
		}
	}
	if code, body := rig.call(t, "Emma", http.MethodPost, "/v1/inbox/apply", `{"op":"read","ids":["x"]}`); code == http.StatusForbidden {
		t.Errorf("mark read: %d %s", code, body)
	}
	// The limits of the agents changed; the frame does not name the harness.
	for _, topic := range []string{"harness.usage_updated", "harness.updated"} {
		if _, err := rig.st.Append(t.Context(), store.BusEvent{Topic: topic, Entity: "harness", EntityID: "claude-x", TraceID: "trace-x",
			Action: "updated", Attrs: map[string]string{"harness": "claude-x", "source": "probe"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, frames := rig.call(t, "Emma", http.MethodGet, "/v1/stream?cursor=0&follow=0", "")
	if !strings.Contains(frames, "harness.usage_updated") || strings.Contains(frames, "harness.updated") ||
		strings.Contains(frames, "claude-x") || strings.Contains(frames, "trace-x") || strings.Contains(frames, "probe") {
		t.Errorf("member frames: %s", frames)
	}
}

// TestConnectionCheckOutlivesRequest: the check of a person who leaves goes
// on, so the next person gets its result.
func TestConnectionCheckOutlivesRequest(t *testing.T) {
	rig := newPhoneRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	var checkErr error
	rig.s.selfCheck = func(ctx context.Context) relay.ConnectionReport {
		cancel()
		checkErr = ctx.Err()
		return relay.ConnectionReport{}
	}
	rig.s.Root().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/system/connection", nil))
	if ctx.Err() == nil || checkErr != nil {
		t.Fatalf("request %v, check %v", ctx.Err(), checkErr)
	}
}

// TestPersonPhoneLimits holds the checks that need more than the route.
func TestPersonPhoneLimits(t *testing.T) {
	rig := newPhoneRig(t)
	conv := conversations.New(rig.st)
	thread := func(ws, channel, key string) string {
		t.Helper()
		c, err := conv.Create(t.Context(), conversations.CreateOpts{Workspace: ws, OriginChannel: channel, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		return "/v1/conversations/" + c.ID
	}
	const cth = "cth_01ARZ3NDEKTSV4RRFFQ69G5FAV"
	emmaApp := thread(rig.home, conversations.ChannelApp, "app:art1:person:Emma:"+cth)
	fritzApp := thread(rig.home, conversations.ChannelApp, "app:art1:person:Fritz:"+cth)
	assistant := thread(rig.home, "ui", "")
	sideChat := thread(rig.side, conversations.ChannelApp, "app:art1:person:Fritz:side")
	if _, err := rig.st.DB().Exec(`INSERT INTO runs (id, status, harness, workspace_id, job_id, trace_id, updated_at, started_at)
		VALUES ('run1','running','fake',?,'','','2026-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, rig.home); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.DB().Exec(`INSERT INTO approvals (id, run_id, status, created_at, revision)
		VALUES ('apr1','run1','pending','2026-12-22T00:00:00Z',1)`); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := rig.st.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"qs_emma", "qs_other"} {
		exec(`INSERT INTO questions (id, workspace_id, family_id, owner_id, text, status, asked_at, expires_at, updated_at)
			VALUES (?,?,'f','o','Which one?','open','2026-12-22T00:00:00Z','2027-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, id, rig.home)
	}
	exec(`INSERT INTO inbox_items (id, kind, subject, title, workspace_id, actions, created_at, updated_at)
		VALUES ('inb1','alert','question/qs_emma','Question',?,?,'2026-12-22T00:00:00Z','2026-12-22T00:00:00Z')`, rig.home,
		`[{"kind":"approve","route":"/v1/runs/run1/approve","label":"Approve"},{"kind":"decide","route":"/v1/apps/a/approval/decide","label":"Allow"}]`)
	exec(`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at) VALUES ('inb1',?,'Emma','member','2026-12-22T00:00:00Z')`, rig.home)
	put := func(ws string) string {
		return `{"workspace":"` + ws + `","name":"page","files":[{"path":"index.html","content":"<p>x</p>"}]}`
	}
	for _, tc := range []struct {
		name, person, method, path, body string
		want                             int
	}{
		{"an admin phone reads the app chat of a member", "Fritz", http.MethodGet, emmaApp, "", http.StatusNotFound},
		{"an admin phone reads those messages", "Fritz", http.MethodGet, emmaApp + "/messages", "", http.StatusNotFound},
		{"an admin phone reads the own app chat", "Fritz", http.MethodGet, fritzApp, "", http.StatusOK},
		{"a member starts an assistant chat", "Emma", http.MethodPost, "/v1/conversations", `{"workspace":"` + rig.home + `","origin_channel":"ui"}`, http.StatusForbidden},
		{"a member of this workspace starts one", "Fritz", http.MethodPost, "/v1/conversations", `{"workspace":"` + rig.side + `","origin_channel":"ui"}`, http.StatusForbidden},
		{"an admin starts an assistant chat", "Fritz", http.MethodPost, "/v1/conversations", `{"workspace":"` + rig.home + `","origin_channel":"ui"}`, http.StatusCreated},
		{"a member talks to the assistant", "Emma", http.MethodPost, assistant + "/messages", `{"text":"add a job"}`, http.StatusForbidden},
		{"a member sends the chat to a channel", "Emma", http.MethodPost, emmaApp + "/messages", `{"text":"hi","connector":"ui","instance":"slack1","room":"C1"}`, http.StatusForbidden},
		{"a partial admin does that where they are not one", "Fritz", http.MethodPost, sideChat + "/messages", `{"text":"hi","connector":"slack","room":"C9"}`, http.StatusForbidden},
		{"a member attaches a workspace file", "Emma", http.MethodPost, emmaApp + "/messages", `{"text":"hi","attachments":["private.png"]}`, http.StatusForbidden},
		{"a member copies a workspace file", "Emma", http.MethodPost, "/v1/workspaces/" + rig.home + "/uploads?path=private.png", "", http.StatusForbidden},
		{"a member reads the question that names them", "Emma", http.MethodGet, "/v1/questions/qs_emma", "", http.StatusOK},
		{"a member reads another question", "Emma", http.MethodGet, "/v1/questions/qs_other", "", http.StatusNotFound},
		{"an admin reads it", "Fritz", http.MethodGet, "/v1/questions/qs_other", "", http.StatusOK},
		{"a member lists approvals of others", "Emma", http.MethodGet, "/v1/approvals", "", http.StatusOK},
		{"a partial admin changes the other workspace", "Fritz", http.MethodDelete, "/v1/workspaces/" + rig.side + "?confirm=1", "", http.StatusForbidden},
		{"a partial admin reads its files", "Fritz", http.MethodGet, "/v1/workspaces/" + rig.side + "/files", "", http.StatusForbidden},
		{"an admin saves where they are not one", "Fritz", http.MethodPost, "/v1/artifacts", put(rig.side), http.StatusForbidden},
		{"a partial admin pairs", "Fritz", http.MethodPost, "/v1/mobile/pairings", `{"person":"Fritz"}`, http.StatusForbidden},
	} {
		code, body := rig.call(t, tc.person, tc.method, tc.path, tc.body)
		if code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, code, body, tc.want)
		}
		if tc.path == "/v1/approvals" && strings.Contains(body, "apr1") {
			t.Errorf("%s: %s", tc.name, body)
		}
	}
	if _, body := rig.call(t, "Fritz", http.MethodGet, "/v1/approvals", ""); !strings.Contains(body, "apr1") {
		t.Errorf("an admin does not see the approval: %s", body)
	}

	if _, body := rig.call(t, "Emma", http.MethodGet, "/v1/inbox/inb1", ""); !strings.Contains(body, "/v1/runs/run1/approve") || strings.Contains(body, "approval/decide") {
		t.Errorf("member actions: %s", body)
	}

	for _, ev := range []store.BusEvent{
		{Topic: "run.updated", Entity: "run", EntityID: "run1"},
		{Topic: "approval.decided", Entity: "approval", EntityID: "apr1", Attrs: map[string]string{"run_id": "run1", "secret_detail": "x"}},
	} {
		if _, err := rig.st.Append(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	_, frames := rig.call(t, "Emma", http.MethodGet, "/v1/stream?cursor=0", "")
	if !strings.Contains(frames, "approval.decided") || strings.Contains(frames, "run.updated") || strings.Contains(frames, "secret_detail") {
		t.Errorf("member frames: %s", frames)
	}
}

// A remote client is a person on an app route, not a run.
func TestAppCallerRemote(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(tools.WithActor(r.Context(), tools.Actor{Kind: tools.ActorRemote, Scopes: []string{"mcp:read"}}))
	if c := appCaller(r); !c.Person || c.RunID != "" {
		t.Fatalf("%+v", c)
	}
}

func newPhoneRig(t *testing.T) phoneRig {
	t.Helper()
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
	ws := workspaces.New(st)
	add := func(name string, people ...audience.Person) string {
		w, err := ws.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: name, People: people})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	person := func(name string, role audience.Role) audience.Person {
		return audience.Person{Name: name, IDs: []string{strings.ToLower(name) + "@example.com"}, Role: role}
	}
	r := phoneRig{st: st}
	r.home = add("home-ws", person("Fritz", audience.RoleAdmin), person("Emma", audience.RoleMember))
	r.side = add("side-ws", person("Greta", audience.RoleAdmin), person("Fritz", audience.RoleMember))
	r.s = New(st, Options{})
	return r
}
