package audience_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

type m = audience.Member

func TestByLogin(t *testing.T) {
	t.Parallel()
	people := audience.NewPeople([]audience.Person{
		{Name: "Ana", IDs: []string{"slack:sam@x.com", "tailscale:Ana@x.com"}},
		{Name: "Ben", IDs: []string{"Ben@x.com", "tailscale:ana@x.com"}},
	}, nil)
	for _, c := range []struct{ login, want string }{
		{"ana@x.com", "Ana"}, // the first in workspace order
		{"ben@x.com", "Ben"},
		{"sam@x.com", ""},
		{"", ""},
	} {
		if got, ok := people.ByLogin(c.login); got.Name != c.want || ok != (c.want != "") {
			t.Errorf("%q: %q %v, want %q", c.login, got.Name, ok, c.want)
		}
	}
}

func TestAudienceCovers(t *testing.T) {
	t.Parallel()
	fritz, emma := m("person:fritz"), m("person:emma")
	g1, g2 := audience.RoomMember("con_wa", "g1@g.us"), audience.RoomMember("con_wa", "g2@g.us")
	shared := aud(emma)
	shared.Shared = true
	cases := []struct {
		name   string
		a, v   audience.Audience
		covers bool
	}{
		{"shared covers each viewer", shared, aud(fritz), true},
		{"a pair covers one of them", aud(emma, fritz), aud(fritz), true},
		{"one does not cover a pair", aud(fritz), aud(emma, fritz), false},
		{"an empty viewer", aud(fritz), aud(), false},
		{"a zero audience", audience.Audience{}, aud(fritz), false},
		{"the same room", aud(g1), aud(g1), true},
		{"another room", aud(g1), aud(g2), false},
	}
	for _, c := range cases {
		if got := c.a.Covers(c.v); got != c.covers {
			t.Errorf("%s: Covers = %v, want %v", c.name, got, c.covers)
		}
	}
}

func TestParseRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want audience.Role
		bad  bool
	}{
		{"", audience.RoleMember, false},
		{"member", audience.RoleMember, false},
		{" Member ", audience.RoleMember, false},
		{"admin", audience.RoleAdmin, false},
		{"Admin", audience.RoleAdmin, false},
		{"owner", "", true},
	} {
		got, err := audience.ParseRole(tc.in)
		if got != tc.want || errors.Is(err, audience.ErrRoleInvalid) != tc.bad {
			t.Errorf("ParseRole(%q) = %q, %v; want %q, bad %v", tc.in, got, err, tc.want, tc.bad)
		}
	}
}

func TestPeopleResolve(t *testing.T) {
	t.Parallel()
	p := household()
	cases := []struct {
		name string
		in   []m
		want []m
	}{
		{"phone and LID", []m{"con_wa:5511@s.whatsapp.net", "con_wa:11@lid"}, []m{"person:Fritz"}},
		{"admins", []m{audience.Admins}, []m{"person:Fritz"}},
		{"the address of an admin", []m{"email:fritz@example.com"}, []m{"person:Fritz"}},
		{"household", []m{audience.Household}, []m{"person:Emma", "person:Fritz"}},
		{"no link", []m{"con_wa:99@lid"}, []m{"con_wa:99@lid"}},
		{"slug to id", []m{"con_wa:22@lid"}, []m{"person:Emma"}},
	}
	for _, c := range cases {
		got := p.Resolve(aud(c.in...))
		if !slices.Equal(got.Members, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got.Members, c.want)
		}
		if again := p.Resolve(got); !slices.Equal(again.Members, got.Members) {
			t.Errorf("%s: not idempotent: %v", c.name, again.Members)
		}
	}
	// The role decides who is an admin: a person with no role is a member.
	emma := audience.NewPeople([]audience.Person{{Name: "Emma", IDs: []string{"whatsapp:22@lid"}}}, connID)
	if got := emma.Resolve(aud(audience.Admins)); len(got.Members) != 0 {
		t.Errorf("admins of members only: %v", got.Members)
	}
	if got := emma.Resolve(aud(audience.Household)); !slices.Equal(got.Members, []m{"person:Emma"}) {
		t.Errorf("household of one member: %v", got.Members)
	}
	emmaAdmin := audience.NewPeople([]audience.Person{
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}, Role: audience.RoleAdmin},
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleMember},
	}, connID)
	if got := emmaAdmin.Resolve(aud(audience.Admins)); !slices.Equal(got.Members, []m{"person:Emma"}) {
		t.Errorf("admins by role: %v", got.Members)
	}
	if got := emmaAdmin.Resolve(aud("email:fritz@example.com")); !slices.Equal(got.Members, []m{"person:Fritz"}) {
		t.Errorf("a member keeps the link of the address: %v", got.Members)
	}
}

func TestPeopleLookup(t *testing.T) {
	t.Parallel()
	p := household()
	for _, name := range []string{"Fritz", "fritz", " FRITZ "} {
		person, ok := p.Lookup(name)
		if !ok || person.Name != "Fritz" || !person.Admin() {
			t.Errorf("Lookup(%q) = %+v, %v", name, person, ok)
		}
	}
	if person, ok := p.Lookup("Emma"); !ok || person.Role != audience.RoleMember {
		t.Errorf("Lookup(Emma) = %+v, %v", person, ok)
	}
	if person, ok := p.Lookup("Nobody"); ok {
		t.Errorf("Lookup(Nobody) = %+v, %v", person, ok)
	}
	if names := p.AdminNames(); !slices.Equal(names, []string{"Fritz"}) {
		t.Errorf("AdminNames = %v", names)
	}
	persons := p.Persons()
	persons[0].Name = "Changed"
	if p.Persons()[0].Name != "Fritz" {
		t.Error("Persons must give a copy")
	}
	if _, ok := (audience.People{}).Lookup("Fritz"); ok {
		t.Error("Lookup on no people must find nobody")
	}
	if got := audience.AdminPerson(" Fritz ", "fritz@example.com"); got.Name != "Fritz" || !got.Admin() ||
		!slices.Equal(got.IDs, []string{"fritz@example.com"}) {
		t.Errorf("AdminPerson = %+v", got)
	}
	if got := audience.AdminPerson("", "me@example.com"); got.Name != "me" {
		t.Errorf("AdminPerson name = %q", got.Name)
	}
}

func TestPeopleName(t *testing.T) {
	t.Parallel()
	p := household()
	for member, want := range map[m]string{
		"con_wa:22@lid": "Emma", audience.Admins: "", audience.Household: "", "con_wa:99@lid": "",
	} {
		if got := p.Name(member); got != want {
			t.Errorf("Name(%s) = %q, want %q", member, got, want)
		}
	}
}

type fakePeople struct{}

func (fakePeople) PeopleOf(context.Context, string) ([]audience.Person, error) {
	return []audience.Person{
		{Name: "Fritz", IDs: []string{"whatsapp:11@lid", "fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}, Role: audience.RoleMember},
	}, nil
}

func TestServiceStamp(t *testing.T) {
	t.Parallel()
	_, svc := newService(t)
	ctx := t.Context()
	place := audience.Place{Instance: "con_wa", Room: "g1@g.us"}
	a, err := svc.Stamp(ctx, place, []m{"con_wa:11@lid", "con_wa:22@lid"})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := svc.Stamp(ctx, place, []m{"con_wa:22@lid", "con_wa:11@lid", "con_wa:11@lid"}); again != a {
		t.Fatalf("the same set gave %s and %s", a, again)
	}
	b, err := svc.Stamp(ctx, place, []m{"con_wa:11@lid", "con_wa:22@lid", "con_wa:33@lid"})
	if err != nil || b == a {
		t.Fatalf("a new member: %s (err %v)", b, err)
	}
	if cur, err := svc.Current(ctx, place); err != nil || cur.ID != b || len(cur.Members) != 3 {
		t.Fatalf("current %+v (err %v), want %s", cur, err, b)
	}
	if back, _ := svc.Stamp(ctx, place, []m{"con_wa:11@lid", "con_wa:22@lid"}); back != a {
		t.Fatalf("the old set gave %s, want %s", back, a)
	}
	if cur, _ := svc.Current(ctx, place); cur.ID != a {
		t.Fatalf("current after the old set %s, want %s", cur.ID, a)
	}
	if _, err := svc.Stamp(ctx, place, nil); err == nil {
		t.Fatal("no members must fail")
	}
	if _, err := svc.Current(ctx, audience.Place{Instance: "con_wa", Room: "none"}); err != audience.ErrNotFound {
		t.Fatalf("unknown place: %v", err)
	}
}

// TestPlacePeople: the people of a place are the persons of its newest
// member set. The tokens admins and household expand, a linked id gives its
// person, and an id with no link gives nobody.
func TestPlacePeople(t *testing.T) {
	t.Parallel()
	_, svc := newService(t)
	ctx := t.Context()
	room := func(name string) audience.Place { return audience.Place{Instance: "con_wa", Room: name} }
	for _, tc := range []struct {
		name string
		set  []m
		want []string
	}{
		{"admins", []m{audience.Admins}, []string{"Fritz"}},
		{"household", []m{audience.Household}, []string{"Emma", "Fritz"}},
		{"a linked id and an id with no link", []m{"con_wa:22@lid", "con_wa:99@lid"}, []string{"Emma"}},
		{"ids with no link", []m{"con_wa:99@lid", audience.RoomMember("con_wa", "g1")}, []string{}},
	} {
		place := room(tc.name)
		if _, err := svc.Stamp(ctx, place, tc.set); err != nil {
			t.Fatal(err)
		}
		got, err := svc.PlacePeople(ctx, "w", place)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: people %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	// Only the newest member set counts.
	place := room("g1@g.us")
	if _, err := svc.Stamp(ctx, place, []m{"con_wa:22@lid", audience.Admins}); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.PlacePeople(ctx, "w", place); !slices.Equal(got, []string{"Emma", "Fritz"}) {
		t.Fatalf("two people: %v", got)
	}
	if _, err := svc.Stamp(ctx, place, []m{"con_wa:11@lid"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.PlacePeople(ctx, "w", place); !slices.Equal(got, []string{"Fritz"}) {
		t.Fatalf("after a new set: %v, want [Fritz]", got)
	}
	if _, err := svc.PlacePeople(ctx, "w", room("none")); !errors.Is(err, audience.ErrNotFound) {
		t.Fatalf("a place with no audience: %v, want ErrNotFound", err)
	}
}

func TestServiceNarrowUnion(t *testing.T) {
	t.Parallel()
	_, svc := newService(t)
	ctx := t.Context()
	place := audience.Place{Instance: "con_wa", Room: "g1@g.us"}
	ab, _ := svc.Stamp(ctx, place, []m{"a", "b"})
	bc, _ := svc.Stamp(ctx, audience.Place{Instance: "ui", Room: "c1"}, []m{"b", "c"})
	members := func(id string) []m {
		a, err := svc.Get(ctx, "w", id)
		if err != nil {
			t.Fatal(err)
		}
		return a.Members
	}
	n, err := svc.Narrow(ctx, ab, bc)
	if err != nil || !slices.Equal(members(n), []m{"b"}) {
		t.Fatalf("narrow: %v (err %v)", members(n), err)
	}
	if a, _ := svc.Get(ctx, "w", n); a.Place != place {
		t.Fatalf("narrow place %+v, want the current place", a.Place)
	}
	u, err := svc.Union(ctx, []string{ab, bc})
	if err != nil || !slices.Equal(members(u), []m{"a", "b", "c"}) {
		t.Fatalf("union: %v (err %v)", members(u), err)
	}
	if got, _ := svc.Narrow(ctx, "", bc); got != bc {
		t.Fatalf(`Narrow("", x) = %s`, got)
	}
	if got, _ := svc.Narrow(ctx, audience.Legacy, bc); got != audience.Legacy {
		t.Fatalf("Narrow(Legacy, x) = %s", got)
	}
	d, _ := svc.Stamp(ctx, place, []m{"d"})
	if got, _ := svc.Narrow(ctx, ab, d); got != audience.Legacy {
		t.Fatalf("a disjoint narrow = %s, want legacy", got)
	}
	h, err := svc.Household(ctx)
	if err != nil || h.ID == "" || !slices.Equal(h.Members, []m{audience.Household}) {
		t.Fatalf("household %+v (err %v)", h, err)
	}
}

func TestServiceFillLegacy(t *testing.T) {
	t.Parallel()
	st, svc := newService(t)
	ctx := t.Context()
	exec(t, st,
		// c1 has one window, the room g1. c2 has g1 and a second window.
		`INSERT INTO conversations (id, workspace_id, key, created_at, updated_at, audience_id) VALUES ('c1','w','k1','t','t','legacy'), ('c2','w','k2','t','t','legacy')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES
			('h1','c1','whatsapp','con_wa','g1','t'), ('h2','c2','whatsapp','con_wa','g1','t'), ('h3','c2','slack','con_sl','s1','t')`,
		`INSERT INTO conversation_messages (id, conversation_id, role, text, created_at, audience_id) VALUES ('m1','c1','user','x','t','legacy'), ('m2','c2','user','y','t','legacy')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, conversation_id, audience_id) VALUES ('r1','w','j','ok','t','t','t','c1','legacy')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, audience_id) VALUES
			('e1','whatsapp','con_wa','t','t','g1','legacy'), ('e2','whatsapp','con_wa','t','t','g2','legacy')`,
	)
	place := audience.Place{Instance: "con_wa", Room: "g1"}
	id, err := svc.Stamp(ctx, place, []m{"con_wa:11@lid"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := svc.FillLegacy(ctx, place, id)
	if err != nil || n != 4 {
		t.Fatalf("first fill: %d (err %v), want 4", n, err)
	}
	if n, err := svc.FillLegacy(ctx, place, id); err != nil || n != 0 {
		t.Fatalf("second fill: %d (err %v), want 0", n, err)
	}
	for _, c := range []struct{ table, id, want string }{
		{"events", "e1", id}, {"conversations", "c1", id}, {"conversation_messages", "m1", id}, {"runs", "r1", id},
		{"events", "e2", audience.Legacy}, {"conversations", "c2", audience.Legacy}, {"conversation_messages", "m2", audience.Legacy},
	} {
		var got string
		if err := st.DB().QueryRow(`SELECT audience_id FROM `+c.table+` WHERE id = ?`, c.id).Scan(&got); err != nil || got != c.want {
			t.Errorf("%s %s: %q (err %v), want %q", c.table, c.id, got, err, c.want)
		}
	}
	if _, err := svc.FillLegacy(ctx, audience.Place{Instance: "con_wa"}, id); err == nil {
		t.Fatal("a fill with no room must fail")
	}
}

func TestServiceVisible(t *testing.T) {
	t.Parallel()
	_, svc := newService(t)
	ctx := t.Context()
	emmaDM := audience.Place{Instance: "con_wa", Room: "22@lid"}
	emma, _ := svc.Stamp(ctx, emmaDM, []m{"con_wa:22@lid"})
	fritz, _ := svc.Stamp(ctx, audience.Place{Instance: "con_wa", Room: "11@lid"}, []m{"con_wa:11@lid"})
	ui, _ := svc.Stamp(ctx, audience.UIPlace("c1"), []m{audience.Admins})
	viewer := aud("con_wa:11@lid")
	v, err := svc.Visible(ctx, "w", viewer)
	if err != nil {
		t.Fatal(err)
	}
	if v.Allows(emma) || !v.Allows(fritz) || !v.Allows(ui) {
		t.Fatalf("before the share: emma %v fritz %v ui %v", v.Allows(emma), v.Allows(fritz), v.Allows(ui))
	}
	if err := svc.SetShared(ctx, "w", emmaDM, true, "admins"); err != nil {
		t.Fatal(err)
	}
	if v, _ = svc.Visible(ctx, "w", viewer); !v.Allows(emma) {
		t.Fatal("a shared chat must be visible")
	}
	if other, _ := svc.Visible(ctx, "other", viewer); other.Allows(emma) {
		t.Fatal("a share of one workspace must not open the room in another")
	}
	if v.Allows("") || v.Allows(audience.Legacy) || v.All() {
		t.Fatal(`"" and legacy must never be visible`)
	}
	if ids := v.IDs(); !slices.IsSorted(ids) || len(ids) != 3 {
		t.Fatalf("ids %v", ids)
	}
	if err := svc.SetShared(ctx, "w", emmaDM, false, "admins"); err != nil {
		t.Fatal(err)
	}
	if v, _ = svc.Visible(ctx, "w", viewer); v.Allows(emma) {
		t.Fatal("an un-shared chat must close again")
	}
}

func TestServiceSetSharedEmitsRoomUpdated(t *testing.T) {
	t.Parallel()
	st, svc := newService(t)
	ctx := t.Context()
	place := audience.Place{Instance: "con_wa", Room: "22@lid"}
	if err := svc.SetShared(ctx, "w", place, true, "admins"); err != nil {
		t.Fatal(err)
	}
	evs, err := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"room.updated"}, Exact: true})
	if err != nil || len(evs) != 1 {
		t.Fatalf("bus rows %d (err %v)", len(evs), err)
	}
	shares, err := svc.Shares(ctx, "w")
	if err != nil || len(shares) != 1 || shares[0].By != "admins" || shares[0].Place != place {
		t.Fatalf("shares %+v (err %v)", shares, err)
	}
	if a, _ := svc.Stamp(ctx, place, []m{"con_wa:22@lid"}); a != "" {
		if got, _ := svc.Get(ctx, "w", a); !got.Shared {
			t.Fatal("Get must fill Shared")
		}
	}
	// A failed write leaves no bus row: the share and the frame are one transaction.
	if err := svc.SetShared(ctx, "w", audience.Place{Instance: "con_wa"}, true, "admins"); err == nil {
		t.Fatal("a share with no room must fail")
	}
	if evs, _ := st.ListBusWith(ctx, store.ListBusOpts{Topics: []string{"room.updated"}, Exact: true}); len(evs) != 1 {
		t.Fatalf("bus rows after a failed share: %d", len(evs))
	}
}

func TestServiceRooms(t *testing.T) {
	t.Parallel()
	st, svc := newService(t)
	ctx := t.Context()
	exec(t, st,
		`INSERT INTO conversations (id, workspace_id, key, title, created_at, updated_at) VALUES ('cdm','w','k1',NULL,'t','t'), ('cg','w','k2',NULL,'t','t'), ('cui','w','k3','Trip plan','t','t')`,
		`INSERT INTO conversation_channels (id, conversation_id, connector, instance, room, created_at) VALUES
			('h1','cdm','whatsapp','con_wa','22@lid','t'), ('h2','cg','whatsapp','con_wa','g1@g.us','t')`,
		`INSERT INTO events (id, connector, instance, received_at, trace_id, room, raw_json) VALUES
			('e1','whatsapp','con_wa','2026-12-01','t','22@lid','{"room":{"id":"22@lid","kind":"dm","name":"Emma"}}'),
			('e2','whatsapp','con_wa','2026-12-01','t','g1@g.us','{"room":{"id":"g1@g.us","kind":"group","name":"Larco Finance"}}')`,
	)
	if _, err := svc.Stamp(ctx, audience.UIPlace("cui"), []m{audience.Admins}); err != nil {
		t.Fatal(err)
	}
	rooms, err := svc.Rooms(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rooms {
		got[r.Room] = r.Kind
	}
	want := map[string]string{"22@lid": "direct", "g1@g.us": "group", "cui": "trebi"}
	if len(got) != len(want) {
		t.Fatalf("rooms %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("room %s: %q, want %q", k, got[k], v)
		}
	}
}

func aud(members ...m) audience.Audience { return audience.Audience{Members: members} }

func connID(slug string) string {
	if slug == "whatsapp" {
		return "con_wa"
	}
	return ""
}

func household() audience.People {
	return audience.NewPeople([]audience.Person{
		{Name: "Fritz", IDs: []string{"whatsapp:5511@s.whatsapp.net", "whatsapp:11@lid", "fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}},
	}, connID)
}

func newService(t *testing.T) (*store.Store, *audience.Service) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, audience.New(st, fakePeople{}, connID)
}

func exec(t *testing.T, st *store.Store, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
