package apps

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/signin"
)

var accessPeople = fakePeople{
	{Name: "Ana", Role: audience.RoleAdmin},
	{Name: "Ben", Role: audience.RoleMember},
	{Name: "Emma", Role: audience.RoleMember},
}

func TestAppOpensFor(t *testing.T) {
	t.Parallel()
	ben := audience.Person{Name: "Ben", Role: audience.RoleMember}
	for _, c := range []struct {
		name string
		to   OpenTo
		p    audience.Person
		want bool
	}{
		{"everyone", OpenTo{Everyone: true}, ben, true},
		{"listed in another case", OpenTo{People: []string{"BEN"}}, ben, true},
		{"not listed", OpenTo{People: []string{"Emma"}}, ben, false},
		{"admin", OpenTo{People: []string{"Emma"}}, audience.Person{Name: "Ana", Role: audience.RoleAdmin}, true},
		{"empty list", OpenTo{}, ben, false},
	} {
		if got := (App{OpenTo: c.to}).OpensFor(c.p); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestSetOpenTo(t *testing.T) {
	ctx := context.Background()
	r, id, other := accessRig(t)
	if v, err := r.apps.View(ctx, id); err != nil || !v.OpenTo.Everyone || len(v.OpenTo.People) != 0 || v.GuestPassword.Set {
		t.Fatalf("a new app: %+v %v", v.OpenTo, err)
	}
	var invalid *artifacts.InvalidError
	if err := r.apps.SetOpenTo(ctx, id, OpenTo{People: []string{"Ben", "Zed"}}); !errors.As(err, &invalid) || invalid.Fields[0].Field != "people[1]" {
		t.Fatalf("an unknown name: %v", err)
	}
	if err := r.apps.SetOpenTo(ctx, "art_none", OpenTo{}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an unknown app: %v", err)
	}
	if err := r.apps.SetOpenTo(ctx, id, OpenTo{People: []string{"emma", "Emma"}}); err != nil {
		t.Fatal(err)
	}
	evs, err := r.st.ListBus(ctx, 0, []string{"artifact.updated"}, 10)
	if err != nil || len(evs) != 1 || evs[0].ID != id || evs[0].Revision != 2 {
		t.Fatalf("frames: %+v %v", evs, err)
	}
	if closed, err := r.apps.ClosedTo(ctx, "Ben"); err != nil || !slices.Equal(closed, []string{id}) {
		t.Fatalf("closed to Ben: %v %v", closed, err)
	}
	if closed, err := r.apps.ClosedTo(ctx, "ana"); err != nil || len(closed) != 0 {
		t.Fatalf("closed to an admin: %v %v", closed, err)
	}
	if closed, err := r.apps.ClosedTo(ctx, "Zed"); err != nil || !slices.Equal(closed, []string{id, other}) {
		t.Fatalf("closed to a person of no workspace: %v %v", closed, err)
	}

	nextVersion(t, r.appServices, id, notifyFiles(t, map[string]any{"to": []string{"admins"}}), userOrigin)
	if _, err := r.apps.Rename(ctx, id, "garage", userOrigin); err != nil {
		t.Fatal(err)
	}
	v, err := r.apps.View(ctx, id)
	if err != nil || v.Name != "garage" || v.OpenTo.Everyone || !slices.Equal(v.OpenTo.People, []string{"Emma"}) {
		t.Fatalf("after a new version and a rename: %+v %v", v.OpenTo, err)
	}
	// A person who left the workspace is not in the view.
	r.apps.WithPeople(accessPeople[:2])
	if v, err = r.apps.View(ctx, id); err != nil || len(v.OpenTo.People) != 0 {
		t.Fatalf("a removed person: %+v %v", v.OpenTo, err)
	}
}

func TestGuestPasswordEndsGuests(t *testing.T) {
	ctx := context.Background()
	r, id, other := accessRig(t)
	svc := signin.New(r.st, nil, slog.Default())
	guest := func(artifactID, password string) string {
		t.Helper()
		a, err := r.apps.Get(ctx, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		token, _, err := svc.SignIn(ctx, signin.Try{Password: password, Guest: &signin.GuestTry{ArtifactID: artifactID, Hash: a.guest.Hash}})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	open := func(token string) bool {
		_, err := svc.Session(ctx, token)
		return err == nil
	}
	made, err := r.apps.SetGuestPassword(ctx, id, "", "Ana")
	if err != nil || made == "" {
		t.Fatalf("made %q %v", made, err)
	}
	if generated, err := r.apps.SetGuestPassword(ctx, other, "movie-night-2026", "Ana"); err != nil || generated != "" {
		t.Fatalf("set %q %v", generated, err)
	}
	var invalid *artifacts.InvalidError
	if _, err := r.apps.SetGuestPassword(ctx, id, "short", "Ana"); !errors.As(err, &invalid) {
		t.Fatalf("a short password: %v", err)
	}
	if v, err := r.apps.View(ctx, id); err != nil || !v.GuestPassword.Set || v.GuestPassword.ChangedAt == "" {
		t.Fatalf("view: %+v %v", v.GuestPassword, err)
	}
	car, movies := guest(id, made), guest(other, "movie-night-2026")
	if _, err := r.apps.SetGuestPassword(ctx, id, "another-password", "Ana"); err != nil {
		t.Fatal(err)
	}
	if open(car) || !open(movies) {
		t.Fatalf("after a change: %v %v", open(car), open(movies))
	}
	car = guest(id, "another-password")
	if err := r.apps.RemoveGuestPassword(ctx, id); err != nil {
		t.Fatal(err)
	}
	if open(car) || !open(movies) {
		t.Fatalf("after a removal: %v %v", open(car), open(movies))
	}
	if _, _, err := svc.SignIn(ctx, signin.Try{Password: "another-password", Guest: &signin.GuestTry{ArtifactID: id}}); !errors.Is(err, signin.ErrWrongPassword) {
		t.Fatalf("a removed password: %v", err)
	}
}

// accessRig is two apps of a workspace with people.
func accessRig(t *testing.T) (*approvalRig, string, string) {
	t.Helper()
	r := newApprovalRig(t, false, nil)
	r.apps.WithPeople(accessPeople)
	ids := make([]string, 0, 2)
	for _, name := range []string{"car-care", "movies"} {
		v, err := saveAs(r.appServices, "ws1", name, notifyFiles(t, map[string]any{"to": []string{"everyone"}}), userOrigin)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, v.ArtifactID)
	}
	return r, ids[0], ids[1]
}
