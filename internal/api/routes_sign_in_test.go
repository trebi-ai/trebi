package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestPersonSignInRoutes proves who reads and changes the sign-in of a person, that no answer holds a password, and that a person who leaves loses it.
func TestPersonSignInRoutes(t *testing.T) {
	r := newPhoneRig(t)
	// Ada is the admin of each workspace.
	ws := r.s.Workspaces()
	for _, id := range []string{r.home, r.side} {
		w, err := ws.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		people := append(slices.Clone(w.People), audience.Person{Name: "Ada", Role: audience.RoleAdmin})
		if _, err := ws.Patch(t.Context(), id, workspaces.Patch{People: &people}); err != nil {
			t.Fatal(err)
		}
	}
	phone := func(person string) tools.Actor {
		return tools.Actor{Kind: tools.ActorMobile, Name: "mobile:phone", Scopes: []string{"full"}, Person: person}
	}
	var machine, ownPhone, admin = tools.Actor{}, phone("Emma"), phone("Ada")
	run := tools.Actor{Kind: "agent", Name: "ops", RunID: "run1"}
	linked := tools.Actor{Kind: tools.ActorMobile, Name: "machine:studio", Scopes: []string{"full"}}
	assistant := tools.Actor{Kind: "assistant", RunID: "run2"}
	const password = "correct horse"

	set := `{"password":"` + password + `"}`
	for _, c := range []struct {
		name         string
		actor        tools.Actor
		method, path string
		body         string
		status       int
		want         string // a part of the answer
	}{
		{"set here", machine, "PUT", "/v1/people/Emma/password", set, 200, `"changed_by":"user"`},
		{"set own", ownPhone, "PUT", "/v1/people/emma/password", set, 200, `"changed_by":"Emma"`},
		{"set by an admin", admin, "PUT", "/v1/people/Emma/password", set, 200, `"changed_by":"Ada"`},
		{"a member sets another", ownPhone, "PUT", "/v1/people/Fritz/password", set, 403, "forbidden"},
		{"a run sets", run, "PUT", "/v1/people/Emma/password", set, 403, "forbidden"},
		{"a linked machine sets", linked, "PUT", "/v1/people/Emma/password", set, 403, "forbidden"},
		{"the assistant sets", assistant, "PUT", "/v1/people/Emma/password", `{}`, 403, "assistant cannot set"},
		{"a short password", machine, "PUT", "/v1/people/Emma/password", `{"password":"short"}`, 422, `"field":"password"`},
		{"an unknown person", machine, "PUT", "/v1/people/Zed/password", set, 404, "not_found"},

		{"read here", machine, "GET", "/v1/people/Emma/sign-in", "", 200, `"set":true`},
		{"read own", ownPhone, "GET", "/v1/people/Emma/sign-in", "", 200, `"browsers":[]`},
		{"read by an admin", admin, "GET", "/v1/people/Emma/sign-in", "", 200, `"person":"Emma"`},
		{"read by the assistant", assistant, "GET", "/v1/people/Emma/sign-in", "", 200, `"set":true`},
		{"a member reads another", ownPhone, "GET", "/v1/people/Fritz/sign-in", "", 403, "forbidden"},
		{"an admin of one workspace reads another", phone("Greta"), "GET", "/v1/people/Emma/sign-in", "", 403, "forbidden"},
		{"a run reads", run, "GET", "/v1/people/Emma/sign-in", "", 403, "forbidden"},
		{"a linked machine reads", linked, "GET", "/v1/people/Emma/sign-in", "", 403, "forbidden"},

		{"sign out own", ownPhone, "DELETE", "/v1/people/Emma/browsers?confirm=1", "", 200, `"set":true`},
		{"a member signs out another", ownPhone, "DELETE", "/v1/people/Fritz/browsers?confirm=1", "", 403, "forbidden"},
		{"an unknown browser", machine, "DELETE", "/v1/people/Emma/browsers/brs_none?confirm=1", "", 404, "not_found"},
		{"a run signs out", run, "DELETE", "/v1/people/Emma/browsers?confirm=1", "", 403, "forbidden"},
		{"a member removes a password", ownPhone, "DELETE", "/v1/people/Emma/password?confirm=1", "", 403, "forbidden"},
		{"a run removes", run, "DELETE", "/v1/people/Emma/password?confirm=1", "", 403, "forbidden"},
		{"a linked machine removes", linked, "DELETE", "/v1/people/Emma/password?confirm=1", "", 403, "forbidden"},
		{"the assistant removes with no confirm", assistant, "DELETE", "/v1/people/Emma/password", "", 400, `"confirm_required":true`},
		{"the assistant signs out with no confirm", assistant, "DELETE", "/v1/people/Emma/browsers", "", 400, `"confirm_required":true`},
		{"the assistant removes", assistant, "DELETE", "/v1/people/Emma/password?confirm=1", "", 200, `"set":false`},
		{"an admin removes", admin, "DELETE", "/v1/people/Emma/password?confirm=1", "", 200, `"set":false`},
	} {
		code, body := r.as(t, c.actor, c.method, c.path, c.body)
		if code != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want %d with %s", c.name, code, body, c.status, c.want)
		}
		if strings.Contains(body, password) || strings.Contains(body, "pbkdf2") {
			t.Errorf("%s: the answer holds a password: %s", c.name, body)
		}
	}

	// Trebi makes a password and gives it one time.
	code, body := r.as(t, machine, "PUT", "/v1/people/Emma/password", `{}`)
	var made struct {
		Generated string `json:"generated"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || code != http.StatusOK || made.Generated == "" {
		t.Fatalf("a made password: %d %s %v", code, body, err)
	}
	signer := signin.New(r.st, ws, slog.Default())
	_, sess, err := signer.SignIn(t.Context(), signin.Try{Person: "Emma", Password: made.Generated, Browser: "Safari"})
	if err != nil {
		t.Fatal(err)
	}
	if _, body = r.as(t, machine, "GET", "/v1/people/Emma/sign-in", ""); !strings.Contains(body, sess.ID) || strings.Contains(body, made.Generated) {
		t.Errorf("the state: %s", body)
	}
	if code, body = r.as(t, ownPhone, "DELETE", "/v1/people/Emma/browsers/"+sess.ID+"?confirm=1", ""); code != http.StatusOK || strings.Contains(body, sess.ID) {
		t.Errorf("sign out one browser: %d %s", code, body)
	}

	// A person who leaves all workspaces loses the password, also when the name comes back.
	w, err := ws.Get(t.Context(), r.home)
	if err != nil {
		t.Fatal(err)
	}
	stay := slices.DeleteFunc(slices.Clone(w.People), func(p audience.Person) bool { return p.Name == "Emma" })
	for _, people := range [][]audience.Person{stay, w.People} {
		raw, err := json.Marshal(map[string]any{"people": people})
		if err != nil {
			t.Fatal(err)
		}
		if code, body = r.as(t, machine, "PATCH", "/v1/workspaces/"+r.home, string(raw)); code != http.StatusOK {
			t.Fatalf("change the people: %d %s", code, body)
		}
	}
	if _, body = r.as(t, machine, "GET", "/v1/people/Emma/sign-in", ""); !strings.Contains(body, `"set":false`) {
		t.Errorf("after the person left: %s", body)
	}
	// The removal of a workspace does the same for its people.
	if code, body = r.as(t, machine, "PUT", "/v1/people/Greta/password", set); code != http.StatusOK {
		t.Fatalf("set: %d %s", code, body)
	}
	if code, body = r.as(t, machine, "DELETE", "/v1/workspaces/"+r.side+"?confirm=1", ""); code != http.StatusOK {
		t.Fatalf("remove the workspace: %d %s", code, body)
	}
	with, err := signer.WithPassword(t.Context(), []string{"Greta"})
	if err != nil || len(with) != 0 {
		t.Errorf("the password of a removed workspace: %v %v", with, err)
	}
}
