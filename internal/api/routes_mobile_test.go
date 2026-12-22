package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	for _, a := range []*tools.Actor{phone("machine:Studio", ""), phone("mobile:Old phone", "")} {
		if code, body := as(a, http.MethodPatch, roleURL+"Fritz", map[string]any{"role": "member"}); code != http.StatusOK || body["role"] != "member" {
			t.Fatalf("%s on the role route: %d %v", a.Name, code, body)
		}
		if code, body := as(a, http.MethodPatch, roleURL+"Fritz", map[string]any{"role": "admin"}); code != http.StatusOK || body["role"] != "admin" {
			t.Fatalf("%s on the role route again: %d %v", a.Name, code, body)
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
	if _, err := people.AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "other-ws", People: []audience.Person{
		{Name: "Greta", IDs: []string{"greta@example.com"}, Role: audience.RoleAdmin},
	}}); err != nil {
		t.Fatal(err)
	}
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
		{"an admin gives a workspace of another admin", phone("Fritz"), id + "/approve", `{"person":"Greta"}`, http.StatusForbidden},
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
