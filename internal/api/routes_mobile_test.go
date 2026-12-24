package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type phoneCloud struct {
	target  mobile.Target
	revoked []string
}

func (c *phoneCloud) PairTarget() mobile.Target { return c.target }

func (c *phoneCloud) MintClaim(_ context.Context, _ int, ttl time.Duration) (string, time.Time, error) {
	return "trcl_test", time.Now().Add(ttl), nil
}

func (c *phoneCloud) RevokeClient(_ context.Context, id string) error {
	c.revoked = append(c.revoked, id)
	return nil
}

// TestMobileRoutes walks the B6 routes: pair, cancel, list, update, and the
// confirm-gated remove, with their errors and bus events.
func TestMobileRoutes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr

	code, body, _ := doJSON(t, "GET", base+"/v1/mobile/clients", nil)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("no service: %d %v", code, body)
	}

	cloud := &phoneCloud{target: mobile.Target{APIHost: "api.trebi.ai", DeviceID: "dev-1", Machine: "Mac"}}
	svc := mobile.New(st, cloud, phonePeople(t, st))
	s.BindMobile(svc)

	for _, tc := range []struct {
		target mobile.Target
		code   string
	}{
		{mobile.Target{}, "not_linked"},
		{mobile.Target{Linked: true}, "remote_access_required"},
		{mobile.Target{Linked: true, RemoteAccess: true}, "mobile_off"},
	} {
		cloud.target = tc.target
		code, body, _ = doJSON(t, "POST", base+"/v1/mobile/pairings", map[string]any{})
		if code != http.StatusConflict || errCode(body) != tc.code {
			t.Fatalf("want 409 %s: %d %v", tc.code, code, body)
		}
	}
	cloud.target = mobile.Target{APIHost: "api.trebi.ai", DeviceID: "dev-1", Machine: "Mac", Linked: true, RemoteAccess: true, MobileOn: true}

	for _, in := range []map[string]any{{"ttl": "soon"}, {"ttl": "1s"}, {"uses": 11}} {
		code, body, _ = doJSON(t, "POST", base+"/v1/mobile/pairings", in)
		if code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Fatalf("bad input %v: %d %v", in, code, body)
		}
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/mobile/pairings", map[string]any{"name": "iPad", "ttl": "15m", "uses": 2})
	if code != http.StatusCreated {
		t.Fatalf("pair %d %v", code, body)
	}
	offerID, _ := body["id"].(string)
	link, _ := body["link"].(string)
	if offerID == "" || !strings.HasPrefix(link, mobile.PairBase+"#v=1&") || body["uses"] != float64(2) {
		t.Fatalf("offer shape: %v", body)
	}

	code, _, _ = doJSON(t, "DELETE", base+"/v1/mobile/pairings/"+offerID, nil)
	if code != http.StatusNoContent {
		t.Fatalf("cancel %d", code)
	}
	code, body, _ = doJSON(t, "DELETE", base+"/v1/mobile/pairings/"+offerID, nil)
	if code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("cancel again %d %v", code, body)
	}

	o, err := svc.Pair(t.Context(), mobile.PairInput{Person: "Fritz"})
	if err != nil {
		t.Fatal(err)
	}
	psk, _ := svc.OfferPSK(o.ID)
	phone, err := svc.Redeem(t.Context(), o.ID, mobile.Enrollment{CloudClientID: "cl_1", Name: "Pixel", Platform: mobile.PlatformAndroid, PublicKey: bytes.Repeat([]byte{7}, 32)}, psk)
	if err != nil {
		t.Fatal(err)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/mobile/clients", nil)
	items, _ := body["items"].([]any)
	if code != http.StatusOK || len(items) != 1 {
		t.Fatalf("list %d %v", code, body)
	}
	row, _ := items[0].(map[string]any)
	if row["id"] != phone.ID || row["scope"] != "full" || row["platform"] != "android" || row["person"] != "Fritz" {
		t.Fatalf("row: %v", row)
	}
	for _, k := range []string{"psk", "public_key", "cloud_client_id"} {
		if _, ok := row[k]; ok {
			t.Fatalf("list serves %s: %v", k, row)
		}
	}

	code, body, _ = doJSON(t, "PATCH", base+"/v1/mobile/clients/"+phone.ID, map[string]any{"name": "Work phone", "scope": "read"})
	if code != http.StatusOK || body["name"] != "Work phone" || body["scope"] != "read" {
		t.Fatalf("update %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/mobile/clients/"+phone.ID, map[string]any{"scope": "admin"})
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("bad scope %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/mobile/clients/nope", map[string]any{"name": "x"})
	if code != http.StatusNotFound {
		t.Fatalf("update unknown %d %v", code, body)
	}

	code, body, _ = doJSON(t, "DELETE", base+"/v1/mobile/clients/"+phone.ID, nil)
	if code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("remove without confirm %d %v", code, body)
	}
	code, _, _ = doJSON(t, "DELETE", base+"/v1/mobile/clients/"+phone.ID+"?confirm=1", nil)
	if code != http.StatusNoContent {
		t.Fatalf("remove %d", code)
	}
	if len(cloud.revoked) != 1 || cloud.revoked[0] != "cl_1" {
		t.Fatalf("cloud revoke: %v", cloud.revoked)
	}

	for topic, want := range map[string]int{"mobile.paired": 1, "mobile.updated": 1, "mobile.removed": 1} {
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = ?`, topic).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("%s: %d events, want %d", topic, n, want)
		}
	}
}

// TestMobilePairPerson: a link carries the person that the caller names, an
// unknown person is refused, and the phone that pairs with the link gets that
// person. The patch of a phone sets its person.
func TestMobilePairPerson(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr
	cloud := &phoneCloud{target: mobile.Target{APIHost: "api.trebi.ai", DeviceID: "dev-1", Machine: "Mac", Linked: true, RemoteAccess: true, MobileOn: true}}
	svc := mobile.New(st, cloud, phonePeople(t, st))
	s.BindMobile(svc)

	code, body, _ := doJSON(t, "POST", base+"/v1/mobile/pairings", map[string]any{"person": "Nobody"})
	if code != http.StatusBadRequest || errCode(body) != "validation" || errMsg(body) != "person: no workspace has this person" {
		t.Fatalf("unknown person: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/mobile/pairings", map[string]any{"person": "Fritz"})
	if code != http.StatusCreated || body["person"] != "Fritz" {
		t.Fatalf("pair: %d %v", code, body)
	}
	offerID, _ := body["id"].(string)
	psk, _ := svc.OfferPSK(offerID)
	phone, err := svc.Redeem(t.Context(), offerID, mobile.Enrollment{CloudClientID: "cl_p", Name: "Pixel", Platform: mobile.PlatformIOS, PublicKey: bytes.Repeat([]byte{9}, 32)}, psk)
	if err != nil {
		t.Fatal(err)
	}

	// A link with no person is for another machine: that client has none.
	code, body, _ = doJSON(t, "POST", base+"/v1/mobile/pairings", map[string]any{"name": "Studio Mac"})
	if code != http.StatusCreated || body["person"] != nil {
		t.Fatalf("machine link: %d %v", code, body)
	}
	offerID, _ = body["id"].(string)
	psk, _ = svc.OfferPSK(offerID)
	if _, err := svc.Redeem(t.Context(), offerID, mobile.Enrollment{CloudClientID: "cl_m", Platform: mobile.PlatformMachine, PublicKey: bytes.Repeat([]byte{8}, 32)}, psk); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/mobile/clients", nil)
	var persons []string
	for _, item := range body["items"].([]any) {
		row := item.(map[string]any)
		persons = append(persons, fmt.Sprint(row["platform"])+"="+fmt.Sprint(row["person"]))
	}
	slices.Sort(persons)
	if code != http.StatusOK || !slices.Equal(persons, []string{"ios=Fritz", "machine="}) {
		t.Fatalf("list %d: %v", code, persons)
	}

	code, body, _ = doJSON(t, "PATCH", base+"/v1/mobile/clients/"+phone.ID, map[string]any{"person": "Emma"})
	if code != http.StatusOK || body["person"] != "Emma" {
		t.Fatalf("patch person: %d %v", code, body)
	}
	for _, tc := range []struct {
		name, id, person, want string
	}{
		{"unknown person", phone.ID, "Nobody", "person: no workspace has this person"},
		{"no person", phone.ID, "", "person: say who uses this phone"},
	} {
		code, body, _ = doJSON(t, "PATCH", base+"/v1/mobile/clients/"+tc.id, map[string]any{"person": tc.person})
		if code != http.StatusBadRequest || errCode(body) != "validation" || errMsg(body) != tc.want {
			t.Errorf("%s: %d %v", tc.name, code, body)
		}
	}
}

// TestPeopleGateMemberPhone: the phone of a member of the workspace cannot
// change its people or the role of a person. The phone of an admin can. A
// machine has no person and keeps its access, as does a phone that is linked
// to no person.
func TestPeopleGateMemberPhone(t *testing.T) {
	s, base := startTestServer(t)
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": t.TempDir(), "name": "gate-ws", "people": []map[string]any{
			{"name": "Fritz", "ids": []string{"fritz@example.com"}, "role": "admin"},
			{"name": "Emma", "ids": []string{"emma@example.com"}, "role": "member"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("workspace: %d %v", code, ws)
	}
	wsURL := "/v1/workspaces/" + fmt.Sprint(ws["id"])
	roleURL := wsURL + "/people/"
	as := func(a *tools.Actor, method, url string, body any) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, url, bytes.NewReader(raw))
		if a != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *a))
		}
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	phone := func(name, person string) *tools.Actor {
		return &tools.Actor{Kind: tools.ActorMobile, Name: name, Scopes: []string{"full"}, Person: person}
	}
	member := phone("mobile:Emma phone", "Emma")
	flipped := []map[string]any{
		{"name": "Fritz", "ids": []string{"fritz@example.com"}, "role": "member"},
		{"name": "Emma", "ids": []string{"emma@example.com"}, "role": "admin"},
	}
	for _, req := range []struct {
		url  string
		body any
	}{
		{roleURL + "Fritz", map[string]any{"role": "member"}},
		{wsURL, map[string]any{"people": flipped}},
	} {
		if code, body := as(member, http.MethodPatch, req.url, req.body); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Fatalf("a member on %s: %d %v", req.url, code, body)
		}
	}
	for _, req := range []struct {
		method, url string
		body        any
	}{
		{http.MethodPatch, wsURL, map[string]any{"contacts": []string{"emma@example.com"}}},
		{http.MethodPost, "/v1/workspaces", map[string]any{"path": t.TempDir(), "name": "mine", "people": flipped}},
	} {
		if code, body := as(member, req.method, req.url, req.body); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Fatalf("a member on %s %s: %d %v", req.method, req.url, code, body)
		}
	}
	// A read stays open to the member, and the refused writes changed nothing.
	if code, body := as(member, http.MethodGet, wsURL, nil); code != http.StatusOK || body["name"] != "gate-ws" {
		t.Fatalf("a member reads the workspace: %d %v", code, body)
	}
	_, got, _ := doJSON(t, http.MethodGet, base+wsURL, nil)
	if !samePeople(got["people"], []map[string]any{
		{"name": "Fritz", "ids": []string{"fritz@example.com"}, "role": "admin"},
		{"name": "Emma", "ids": []string{"emma@example.com"}, "role": "member"},
	}) {
		t.Fatalf("a refused write changed the people: %v", got["people"])
	}

	if code, body := as(phone("mobile:Fritz phone", "Fritz"), http.MethodPatch, roleURL+"Emma", map[string]any{"role": "admin"}); code != http.StatusOK || body["role"] != "admin" {
		t.Fatalf("an admin on the role route: %d %v", code, body)
	}
	machine := phone("machine:Studio", "")
	if code, body := as(machine, http.MethodPatch, roleURL+"Fritz", map[string]any{"role": "member"}); code != http.StatusOK || body["role"] != "member" {
		t.Fatalf("a machine on the role route: %d %v", code, body)
	}
	if code, body := as(machine, http.MethodPatch, roleURL+"Fritz", map[string]any{"role": "admin"}); code != http.StatusOK || body["role"] != "admin" {
		t.Fatalf("a machine on the role route again: %d %v", code, body)
	}
}

// TestPhoneRunApproval: only the people that the push of an approval goes to
// can answer it from a phone.
func TestPhoneRunApproval(t *testing.T) {
	var st *store.Store
	s, base := startTestServerSeeded(t, api.Options{}, func(opened *store.Store) { st = opened })
	code, ws, _ := doJSON(t, http.MethodPost, base+"/v1/workspaces", map[string]any{
		"path": t.TempDir(), "name": "approve-ws", "people": []map[string]any{
			{"name": "Fritz", "ids": []string{"fritz@example.com"}, "role": "admin"},
			{"name": "Emma", "ids": []string{"emma@example.com"}, "role": "member"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("workspace: %d %v", code, ws)
	}
	if _, err := st.DB().Exec(`INSERT INTO runs (id, status, harness, workspace_id, job_id, trace_id, updated_at, started_at) VALUES ('run1','running','fake',?,'','','2026-08-28T00:00:00Z','2026-08-28T00:00:00Z')`, ws["id"]); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		person string
		want   int
	}{
		{"Emma", http.StatusNotFound},
		{"Stranger", http.StatusNotFound},
		{"Fritz", http.StatusOK},
	} {
		actor := tools.Actor{Kind: tools.ActorMobile, Name: "mobile:" + tc.person, Scopes: []string{"full"}, Person: tc.person}
		req := httptest.NewRequest(http.MethodPost, "/v1/runs/run1/approve", strings.NewReader(`{"decision":"allow"}`))
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req.WithContext(tools.WithActor(req.Context(), actor)))
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.person, rec.Code, rec.Body, tc.want)
		}
	}
}

// TestPairApproveRoutes: an approval needs a person, and only an admin
// answers a pairing request.
func TestPairApproveRoutes(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	people := phonePeople(t, st)
	svc := mobile.New(st, &phoneCloud{target: mobile.Target{MobileOn: true}}, people)
	s.BindMobile(svc)

	as := func(a *tools.Actor, method, url, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/mobile/pairings/pending"+url, strings.NewReader(body))
		if a != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *a))
		}
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	phone := func(person string) *tools.Actor {
		return &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: person}
	}
	ask := func() string {
		t.Helper()
		if _, err := svc.Request(t.Context(), mobile.PairRequest{Name: "Pixel", Platform: mobile.PlatformAndroid, Via: mobile.ViaLocal,
			PublicKey: bytes.Repeat([]byte{3}, 32), Words: [3]string{"ocean", "lamp", "tiger"}}); err != nil {
			t.Fatal(err)
		}
		code, body := as(nil, http.MethodGet, "", "")
		items, _ := body["items"].([]any)
		if code != http.StatusOK || len(items) == 0 {
			t.Fatalf("pending: %d %v", code, body)
		}
		return "/" + items[len(items)-1].(map[string]any)["id"].(string)
	}
	id := ask()
	approve := `{"person":"Fritz"}`
	for _, tc := range []struct {
		name  string
		actor *tools.Actor
		url   string
		body  string
		want  int
	}{
		{"no person", nil, id + "/approve", `{}`, http.StatusBadRequest},
		{"unknown person", nil, id + "/approve", `{"person":"Nobody"}`, http.StatusBadRequest},
		{"unknown request", nil, "/nope/approve", approve, http.StatusNotFound},
		{"a member approves", phone("Emma"), id + "/approve", approve, http.StatusForbidden},
		{"a member denies", phone("Emma"), id + "/deny", "", http.StatusForbidden},
		{"a phone with no person", phone(""), id + "/approve", approve, http.StatusForbidden},
		{"a run", &tools.Actor{Kind: "job", RunID: "run1"}, id + "/approve", approve, http.StatusForbidden},
		{"the assistant with no confirm", &tools.Actor{Kind: "assistant", RunID: "run1"}, id + "/approve", approve, http.StatusBadRequest},
	} {
		if code, body := as(tc.actor, http.MethodPost, tc.url, tc.body); code != tc.want {
			t.Errorf("%s: %d %v, want %d", tc.name, code, body, tc.want)
		}
	}
	if code, body := as(phone("Emma"), http.MethodGet, "", ""); code != http.StatusForbidden {
		t.Fatalf("a member lists: %d %v", code, body)
	}
	code, body := as(phone("Fritz"), http.MethodPost, id+"/approve", `{"person":"Emma","scope":"read","name":"Kitchen"}`)
	if code != http.StatusCreated || body["person"] != "Emma" || body["scope"] != "read" || body["name"] != "Kitchen" || body["psk"] != nil {
		t.Fatalf("an admin approves: %d %v", code, body)
	}
	id = ask()
	if code, body := as(&tools.Actor{Kind: "assistant", RunID: "run1"}, http.MethodPost, id+"/approve?confirm=1", approve); code != http.StatusCreated {
		t.Fatalf("the assistant with confirm: %d %v", code, body)
	}
	id = ask()
	if code, body := as(nil, http.MethodPost, id+"/deny", ""); code != http.StatusNoContent {
		t.Fatalf("deny: %d %v", code, body)
	}
	if code, body := as(nil, http.MethodPost, id+"/approve", approve); code != http.StatusNotFound {
		t.Fatalf("approve after deny: %d %v", code, body)
	}
	// An admin of one workspace only does not see the pairing requests.
	if _, err := people.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "other-ws", People: []audience.Person{
		{Name: "Greta", IDs: []string{"greta@example.com"}, Role: audience.RoleAdmin},
	}}); err != nil {
		t.Fatal(err)
	}
	if code, body := as(phone("Fritz"), http.MethodGet, "", ""); code != http.StatusForbidden {
		t.Fatalf("a partial admin lists: %d %v", code, body)
	}
}

// TestMobileLog: a phone sends its health log and writes only its own one. A
// person on this machine, the assistant, and an admin of each workspace read it.
func TestMobileLog(t *testing.T) {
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
	people := phonePeople(t, st)
	// Greta is an admin of one workspace only, and Emma is a member of both.
	if _, err := people.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "side-ws", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Greta", IDs: []string{"greta@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
	}}); err != nil {
		t.Fatal(err)
	}
	s := api.New(st, api.Options{})
	svc := mobile.New(st, &phoneCloud{target: mobile.Target{Linked: true, RemoteAccess: true, MobileOn: true}}, people)
	s.BindMobile(svc)
	pair := func(person, platform string, key byte) mobile.Client {
		t.Helper()
		offer, err := svc.Pair(t.Context(), mobile.PairInput{Person: person})
		if err != nil {
			t.Fatal(err)
		}
		psk, _ := svc.OfferPSK(offer.ID)
		c, err := svc.Redeem(t.Context(), offer.ID, mobile.Enrollment{CloudClientID: "cl_" + string(key), Platform: platform, PublicKey: bytes.Repeat([]byte{key}, 32)}, psk)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	own := pair("Emma", mobile.PlatformIOS, 'a')
	machine := pair("", mobile.PlatformMachine, 'b')

	actor := func(name, person, scope, clientID string) *tools.Actor {
		return &tools.Actor{Kind: tools.ActorMobile, Name: name, Scopes: []string{scope}, Person: person, ClientID: clientID}
	}
	phone := actor("mobile:iPad", "Emma", "full", own.ID)
	run := &tools.Actor{Kind: "job", RunID: "run1"}
	as := func(a *tools.Actor, method, url, body string) (int, string) {
		req := httptest.NewRequest(method, "/v1/mobile/"+url, strings.NewReader(body))
		if a != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *a))
		}
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	entry := func(kind, text string) string {
		return `{"at":"2026-12-24T10:00:00.5Z","kind":"` + kind + `","text":"` + text + `"}`
	}
	send := func(entries ...string) string { return `{"entries":[` + strings.Join(entries, ",") + `]}` }
	logURL := "clients/" + own.ID + "/log"

	if code, body := as(phone, http.MethodPost, "log", send(entry("app", "1.0.0 ios"), entry("link", "ready direct"))); code != http.StatusNoContent {
		t.Fatalf("send: %d %s", code, body)
	}
	code, body := as(nil, http.MethodGet, logURL, "")
	want := `{"items":[` + entry("app", "1.0.0 ios") + `,` + entry("link", "ready direct") + `]}`
	if code != http.StatusOK || strings.TrimSpace(body) != want {
		t.Fatalf("read: %d %s, want %s", code, body, want)
	}

	for _, tc := range []struct {
		name              string
		actor             *tools.Actor
		method, url, body string
		want              int
		code              string
	}{
		{"a read only phone sends", actor("mobile:iPad", "Emma", "read", own.ID), http.MethodPost, "log", send(entry("app", "x")), 204, ""},
		{"a linked machine sends", actor("machine:Mac", "", "full", machine.ID), http.MethodPost, "log", send(), 403, "forbidden"},
		{"a run sends", run, http.MethodPost, "log", send(), 403, "forbidden"},
		{"this machine sends", nil, http.MethodPost, "log", send(), 403, "forbidden"},
		{"too many entries", phone, http.MethodPost, "log", send(slices.Repeat([]string{entry("app", "x")}, 201)...), 400, "validation"},
		{"a wrong kind", phone, http.MethodPost, "log", send(entry("app", "kept out"), entry("No Kind", "x")), 400, "validation"},
		{"a long text", phone, http.MethodPost, "log", send(entry("app", strings.Repeat("x", 2001))), 400, "validation"},
		{"a large body", phone, http.MethodPost, "log", send(entry("app", strings.Repeat("x", 256<<10))), 413, "too_large"},
		{"a member reads", actor("mobile:iPad", "Emma", "full", own.ID), http.MethodGet, logURL, "", 403, "forbidden"},
		{"an admin of one workspace reads", actor("mobile:iPad", "Greta", "full", own.ID), http.MethodGet, logURL, "", 403, "forbidden"},
		{"an admin of each workspace reads", actor("mobile:iPad", "Fritz", "full", own.ID), http.MethodGet, logURL, "", 200, ""},
		{"a run reads", run, http.MethodGet, logURL, "", 403, "forbidden"},
		{"the assistant reads", &tools.Actor{Kind: "assistant", RunID: "run2"}, http.MethodGet, logURL, "", 200, ""},
		{"no such phone", nil, http.MethodGet, "clients/01NOPE/log", "", 404, "not_found"},
		{"no lines", nil, http.MethodGet, logURL + "?lines=0", "", 400, "validation"},
	} {
		if code, body := as(tc.actor, tc.method, tc.url, tc.body); code != tc.want || !strings.Contains(body, tc.code) {
			t.Errorf("%s: %d %s, want %d %s", tc.name, code, body, tc.want, tc.code)
		}
	}
	// A wrong entry wrote nothing, also not the good one before it.
	if _, body := as(nil, http.MethodGet, logURL+"?lines=1", ""); strings.Contains(body, "kept out") || !strings.Contains(body, `"text":"x"`) {
		t.Errorf("after the wrong entries: %s", body)
	}

	if _, err := os.Stat(home.PhoneLogPath(own.ID)); err != nil {
		t.Fatal(err)
	}
	if code, body := as(nil, http.MethodDelete, "clients/"+own.ID+"?confirm=1", ""); code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", code, body)
	}
	if _, err := os.Stat(home.PhoneLogPath(own.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the log stays after the remove: %v", err)
	}
}

// phonePeople makes a workspace on st that holds Fritz as an admin and Emma
// as a member. The person checks of the phone service read it.
func phonePeople(t *testing.T, st *store.Store) *workspaces.Service {
	t.Helper()
	ws := workspaces.New(st)
	_, err := ws.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "people-ws", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// TestPhoneClientGate: only an admin changes a paired phone, so the phone of a
// member cannot give itself the person of an admin.
func TestPhoneClientGate(t *testing.T) {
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
	s := api.New(st, api.Options{})
	svc := mobile.New(st, &phoneCloud{target: mobile.Target{Linked: true, RemoteAccess: true, MobileOn: true}}, phonePeople(t, st))
	s.BindMobile(svc)
	offer, err := svc.Pair(t.Context(), mobile.PairInput{Person: "Emma"})
	if err != nil {
		t.Fatal(err)
	}
	psk, _ := svc.OfferPSK(offer.ID)
	own, err := svc.Redeem(t.Context(), offer.ID, mobile.Enrollment{CloudClientID: "cl_e", Platform: mobile.PlatformIOS, PublicKey: bytes.Repeat([]byte{7}, 32)}, psk)
	if err != nil {
		t.Fatal(err)
	}

	phone := func(person string) *tools.Actor {
		return &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: person}
	}
	remote := &tools.Actor{Kind: tools.ActorRemote, Scopes: []string{"mcp:read", "mcp:write"}}
	assistant := &tools.Actor{Kind: "assistant", RunID: "run1"}
	as := func(a *tools.Actor, method, url, body string) (int, string) {
		req := httptest.NewRequest(method, "/v1/mobile/"+url, strings.NewReader(body))
		if a != nil {
			req = req.WithContext(tools.WithActor(req.Context(), *a))
		}
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	client := "clients/" + own.ID
	toAdmin := `{"person":"Fritz"}`
	// A tool call of a phone keeps the phone as its actor.
	call := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mobile","arguments":{"action":"update","input":{"id":"`+own.ID+`","person":"Fritz","confirm":true}}}}`))
	call.Header.Set("Content-Type", "application/json")
	call.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	s.Root().ServeHTTP(rec, call.WithContext(tools.WithActor(call.Context(), *phone("Emma"))))
	if !strings.Contains(rec.Body.String(), "forbidden") {
		t.Errorf("a member uses the tool: %d %s", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		name              string
		actor             *tools.Actor
		method, url, body string
		want              int
	}{
		{"a member takes an admin", phone("Emma"), http.MethodPatch, client, toAdmin, http.StatusForbidden},
		{"a member changes the scope", phone("Emma"), http.MethodPatch, client, `{"scope":"read"}`, http.StatusForbidden},
		{"a member renames", phone("Emma"), http.MethodPatch, client, `{"name":"x"}`, http.StatusForbidden},
		{"a member removes", phone("Emma"), http.MethodDelete, client + "?confirm=1", "", http.StatusForbidden},
		{"a member pairs", phone("Emma"), http.MethodPost, "pairings", toAdmin, http.StatusForbidden},
		{"a member cancels", phone("Emma"), http.MethodDelete, "pairings/x", "", http.StatusForbidden},
		{"a phone with no person", phone(""), http.MethodPatch, client, toAdmin, http.StatusForbidden},
		{"a run", &tools.Actor{Kind: "job", RunID: "run2"}, http.MethodPatch, client, toAdmin, http.StatusForbidden},
		{"a remote patch", remote, http.MethodPatch, client, toAdmin, http.StatusForbidden},
		{"a remote pair", remote, http.MethodPost, "pairings", toAdmin, http.StatusForbidden},
		{"the assistant moves a phone", assistant, http.MethodPatch, client, toAdmin, http.StatusBadRequest},
		{"the assistant pairs", assistant, http.MethodPost, "pairings", toAdmin, http.StatusBadRequest},
		{"the assistant renames", assistant, http.MethodPatch, client, `{"name":"Kitchen"}`, http.StatusOK},
		{"the assistant with confirm", assistant, http.MethodPatch, client + "?confirm=1", `{"scope":"read"}`, http.StatusOK},
		{"an admin phone", phone("Fritz"), http.MethodPatch, client, `{"scope":"full"}`, http.StatusOK},
		{"this machine", nil, http.MethodPatch, client, toAdmin, http.StatusOK},
		{"an admin phone removes", phone("Fritz"), http.MethodDelete, client + "?confirm=1", "", http.StatusNoContent},
	} {
		if code, body := as(tc.actor, tc.method, tc.url, tc.body); code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, code, body, tc.want)
		}
	}
}

// TestForwardPhoneGate: another machine sees a forwarded call as a machine
// with full access, so the limits of the phone apply before the forward.
func TestForwardPhoneGate(t *testing.T) {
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
	phonePeople(t, st)
	if _, err := st.DB().Exec(`INSERT INTO machines (id, name, is_self, created_at, updated_at) VALUES ('mch_other', 'Studio', 0, '2026-12-22T00:00:00Z', '2026-12-22T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	s := api.New(st, api.Options{})
	// 409 not_connected means that the call passed the gate.
	for _, tc := range []struct {
		name, person, scope, method, url string
		want                             int
	}{
		{"read only writes", "Fritz", "read", http.MethodPost, "/v1/jobs", http.StatusForbidden},
		{"read only reads", "Fritz", "read", http.MethodGet, "/v1/jobs", http.StatusConflict},
		{"a member changes a role", "Emma", "full", http.MethodPatch, "/v1/workspaces/ws1/people/Emma", http.StatusForbidden},
		{"a member changes the people", "Emma", "full", http.MethodPatch, "/v1/workspaces/ws1", http.StatusForbidden},
		{"a member adds a workspace", "Emma", "full", http.MethodPost, "/v1/workspaces", http.StatusForbidden},
		{"a member adds a job", "Emma", "full", http.MethodPost, "/v1/jobs", http.StatusForbidden},
		{"a member uses another machine", "Emma", "full", http.MethodGet, "/v1/jobs", http.StatusForbidden},
		{"a phone with no person", "", "full", http.MethodGet, "/v1/jobs", http.StatusForbidden},
		{"an admin changes a role", "Fritz", "full", http.MethodPatch, "/v1/workspaces/ws1/people/Emma", http.StatusConflict},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(`{}`))
		req.Header.Set("X-Trebi-Machine", "mch_other")
		req = req.WithContext(tools.WithActor(req.Context(), tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{tc.scope}, Person: tc.person}))
		rec := httptest.NewRecorder()
		s.Root().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}
