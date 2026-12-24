package signin

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

const testPassword = "plum-orbit-carpet-41"

// fakePeople knows a fixed set of names. unread stands for a workspace file that does not load.
type fakePeople struct {
	names  []string
	unread bool
}

func (p *fakePeople) PersonKnown(_ context.Context, name string) (bool, error) {
	if slices.ContainsFunc(p.names, func(n string) bool { return strings.EqualFold(n, name) }) {
		return true, nil
	}
	if p.unread {
		return false, audience.ErrPeopleUnread
	}
	return false, nil
}

func (s *Service) mustSet(t *testing.T, person, password string) {
	t.Helper()
	if _, err := s.SetPassword(t.Context(), person, password, "Fritz"); err != nil {
		t.Fatal(err)
	}
}

func (s *Service) mustSignIn(t *testing.T, try Try) (string, Session) {
	t.Helper()
	token, sess, err := s.SignIn(t.Context(), try)
	if err != nil {
		t.Fatal(err)
	}
	return token, sess
}

func TestSignInPassword(t *testing.T) {
	t.Parallel()
	s, _, _ := newTest(t)
	ctx := t.Context()
	generated, err := s.SetPassword(ctx, "Emma", "", "Fritz")
	if err != nil || generated == "" {
		t.Fatalf("generated %q, err %v", generated, err)
	}
	token, sess := s.mustSignIn(t, Try{Person: "EMMA", Password: generated, Browser: "Safari"})
	if sess.Person != "emma" || token == "" {
		t.Fatalf("session %+v", sess)
	}
	got, err := s.Session(ctx, token)
	if err != nil || got.ID != sess.ID || got.Browser != "Safari" {
		t.Fatalf("session %+v, err %v", got, err)
	}
	for name, try := range map[string]Try{
		"wrong":       {Person: "Emma", Password: "not-the-password"},
		"unknown":     {Person: "Nobody", Password: generated},
		"no password": {Person: "Fritz", Password: generated},
	} {
		if _, _, err := s.SignIn(ctx, try); !errors.Is(err, ErrWrongPassword) || err != ErrWrongPassword { //nolint:errorlint // the answer is the same for each case
			t.Errorf("%s: %v", name, err)
		}
	}
	st, err := s.State(ctx, "Emma")
	if err != nil || !st.Password.Set || st.Password.ChangedBy != "Fritz" || len(st.Browsers) != 1 {
		t.Fatalf("state %+v, err %v", st, err)
	}
	if _, err := s.State(ctx, "Nobody"); !errors.Is(err, ErrPersonUnknown) {
		t.Fatalf("unknown person: %v", err)
	}
	var invalid *artifacts.InvalidError
	if _, err := s.SetPassword(ctx, "Emma", "short", "Fritz"); !errors.As(err, &invalid) || invalid.Fields[0].Field != "password" {
		t.Fatalf("short password: %v", err)
	}
	names, err := s.WithPassword(ctx, []string{"Fritz", "Emma"})
	if err != nil || !slices.Equal(names, []string{"Emma"}) {
		t.Fatalf("with password %v, err %v", names, err)
	}
}

func TestSignInKeep(t *testing.T) {
	t.Parallel()
	s, _, _ := newTest(t)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.mustSet(t, "Emma", testPassword)
	for _, c := range []struct {
		keep bool
		life time.Duration
	}{{true, 30 * 24 * time.Hour}, {false, 12 * time.Hour}} {
		start := now
		token, sess := s.mustSignIn(t, Try{Person: "Emma", Password: testPassword, Keep: c.keep})
		if sess.Kept != c.keep || !sess.ExpiresAt.Equal(start.Add(c.life)) {
			t.Fatalf("keep %v: %+v", c.keep, sess)
		}
		now = start.Add(c.life - time.Second)
		got, err := s.Session(t.Context(), token)
		if err != nil || !got.LastSeenAt.Equal(now) {
			t.Fatalf("keep %v before the end: %+v, %v", c.keep, got, err)
		}
		now = start.Add(c.life)
		if _, err := s.Session(t.Context(), token); !errors.Is(err, ErrNoSession) {
			t.Fatalf("keep %v at the end: %v", c.keep, err)
		}
	}
}

func TestNewPasswordEndsSessions(t *testing.T) {
	t.Parallel()
	s, _, _ := newTest(t)
	ctx := t.Context()
	s.mustSet(t, "Emma", testPassword)
	s.mustSet(t, "Fritz", testPassword)
	emma1, _ := s.mustSignIn(t, Try{Person: "Emma", Password: testPassword})
	emma2, _ := s.mustSignIn(t, Try{Person: "Emma", Password: testPassword})
	fritz, _ := s.mustSignIn(t, Try{Person: "Fritz", Password: testPassword})
	s.mustSet(t, "emma", "another-password-22")
	for _, token := range []string{emma1, emma2} {
		if _, err := s.Session(ctx, token); !errors.Is(err, ErrNoSession) {
			t.Fatalf("session of the old password: %v", err)
		}
	}
	if _, err := s.Session(ctx, fritz); err != nil {
		t.Fatalf("session of another person: %v", err)
	}
	if err := s.RemovePassword(ctx, "Fritz"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, fritz); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session after a removal: %v", err)
	}

	token, sess := s.mustSignIn(t, Try{Person: "Emma", Password: "another-password-22"})
	if err := s.SignOut(ctx, "Fritz", sess.ID); !errors.Is(err, ErrNoSession) {
		t.Fatalf("sign out of another person: %v", err)
	}
	if err := s.SignOut(ctx, "Emma", sess.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session after a sign-out: %v", err)
	}
	token, _ = s.mustSignIn(t, Try{Person: "Emma", Password: "another-password-22"})
	if err := s.EndToken(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session after the sign-out of the page: %v", err)
	}
}

func TestSignInLimit(t *testing.T) {
	t.Parallel()
	s, _, _ := newTest(t)
	ctx := t.Context()
	s.mustSet(t, "Emma", testPassword)
	open, _ := s.mustSignIn(t, Try{Client: "anna@example.com", Person: "Emma", Password: testPassword})
	for range 9 {
		if _, _, err := s.SignIn(ctx, Try{Client: "anna@example.com", Person: "Emma", Password: "wrong-password"}); !errors.Is(err, ErrWrongPassword) {
			t.Fatal(err)
		}
	}
	var rate *artifacts.RateLimitError
	if _, _, err := s.SignIn(ctx, Try{Client: "anna@example.com", Person: "Emma", Password: testPassword}); !errors.As(err, &rate) || rate.RetryAfter <= 0 {
		t.Fatalf("try 11: %v", err)
	}
	s.mustSignIn(t, Try{Client: "ben@example.com", Person: "Emma", Password: testPassword})
	if _, err := s.Session(ctx, open); err != nil {
		t.Fatalf("open session: %v", err)
	}
}

func TestPeopleRemoved(t *testing.T) {
	t.Parallel()
	s, people, _ := newTest(t)
	ctx := t.Context()
	s.mustSet(t, "Emma", testPassword)
	s.mustSet(t, "Fritz", testPassword)
	token, _ := s.mustSignIn(t, Try{Person: "Emma", Password: testPassword})
	has := func() []string {
		t.Helper()
		names, err := s.WithPassword(ctx, []string{"Emma", "Fritz"})
		if err != nil {
			t.Fatal(err)
		}
		return names
	}

	people.names, people.unread = []string{"Fritz"}, true
	if err := s.PeopleRemoved(ctx, []string{"Emma"}); err != nil {
		t.Fatal(err)
	}
	if got := has(); len(got) != 2 {
		t.Fatalf("a file that does not load: %v", got)
	}
	people.unread = false
	// Fritz is still in another workspace.
	if err := s.PeopleRemoved(ctx, []string{"Emma", "Fritz"}); err != nil {
		t.Fatal(err)
	}
	if got := has(); !slices.Equal(got, []string{"Fritz"}) {
		t.Fatalf("passwords: %v", got)
	}
	if _, err := s.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("session of a removed person: %v", err)
	}
}

func TestStoreHoldsNoSecret(t *testing.T) {
	t.Parallel()
	s, _, st := newTest(t)
	s.mustSet(t, "Emma", testPassword)
	token, _ := s.mustSignIn(t, Try{Person: "Emma", Password: testPassword, Browser: "Safari"})
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token %d bytes, %v", len(raw), err)
	}
	var all strings.Builder
	for _, q := range []string{
		`SELECT person || hash || changed_by FROM person_passwords`,
		`SELECT id || token_sha256 || person || browser FROM browser_sessions`,
		`SELECT coalesce(entity_id,'') || coalesce(attrs_json,'') FROM event_log`,
	} {
		rows, err := st.DB().Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			all.WriteString(line + "\n")
		}
		_ = rows.Close()
	}
	for _, secret := range []string{testPassword, token} {
		if strings.Contains(all.String(), secret) {
			t.Fatalf("the store holds a secret:\n%s", all.String())
		}
	}
	if !strings.Contains(all.String(), `"change":"signed_in"`) || !strings.Contains(all.String(), "pbkdf2-sha256$600000$") {
		t.Fatalf("rows:\n%s", all.String())
	}
	if passwordMatches(noHash, "") || passwordMatches(noHash, testPassword) || len(strings.Split(noHash, "$")) != 4 {
		t.Fatal("noHash matches")
	}
}

func newTest(t *testing.T) (*Service, *fakePeople, *store.Store) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	people := &fakePeople{names: []string{"Emma", "Fritz"}}
	return New(st, people, slog.Default()), people, st
}
