package harness

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestStampFlipOnly(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	ctx := context.Background()
	svc := New(st, nil, Options{})

	res, err := svc.Stamp(ctx, AuthStatus{Tool: "claude", Status: AuthOK}, SourceLaunch)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Flipped || !res.OK {
		t.Fatalf("%+v", res)
	}
	res, err = svc.Stamp(ctx, AuthStatus{Tool: "claude", Status: AuthOK}, SourceLaunch)
	if err != nil {
		t.Fatal(err)
	}
	if res.Flipped {
		t.Fatal("second ok must not flip")
	}

	n := countTopic(t, st, "harness.updated")
	if n != 1 {
		t.Fatalf("harness.updated count=%d want 1", n)
	}

	res, err = svc.Stamp(ctx, AuthStatus{Tool: "claude", Status: AuthMissing}, SourceProbe)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Flipped || res.OK {
		t.Fatalf("1→0 %+v", res)
	}
	if countTopic(t, st, "harness.updated") != 2 {
		t.Fatal("expected second harness.updated on 1→0")
	}
}

// An unknown login does not count as logged out, and a real loss after it
// still flips the stamp, which raises the alert.
func TestStampUnknown(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	svc := New(st, nil, Options{})
	for i, step := range []struct {
		status  string
		flipped bool
		authOK  sql.NullInt64
	}{
		{AuthOK, true, sql.NullInt64{Int64: 1, Valid: true}},
		{AuthUnknown, true, sql.NullInt64{}},
		{AuthUnknown, false, sql.NullInt64{}},
		{AuthMissing, true, sql.NullInt64{Valid: true}},
		{AuthExpired, false, sql.NullInt64{Valid: true}},
	} {
		res, err := svc.Stamp(t.Context(), AuthStatus{Tool: "opencode", Status: step.status}, SourceProbe)
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.GetState(t.Context(), "opencode")
		if err != nil {
			t.Fatal(err)
		}
		if res.Flipped != step.flipped || got.AuthOK != step.authOK {
			t.Fatalf("step %d (%s): flipped=%v auth_ok=%+v", i, step.status, res.Flipped, got.AuthOK)
		}
	}
	names, err := svc.UnconfirmedNames(t.Context())
	if err != nil || len(names) != 1 {
		t.Fatalf("names %v, %v", names, err)
	}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func countTopic(t *testing.T, st *store.Store, topic string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic=?`, topic).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// failingDriver takes no key.
type failingDriver struct{}

func (failingDriver) ProbeAuth(context.Context, string) AuthStatus { return AuthStatus{} }
func (failingDriver) AuthCaps(string) AuthCaps                     { return AuthCaps{} }
func (failingDriver) LoginAPIKey(context.Context, string, TokenLogin) error {
	return errors.New("no login for a key")
}

// A harness that cannot take a key refuses the login and keeps its login
// mode. omp has no token key.
func TestLoginTokenKeepsModeOnFailure(t *testing.T) {
	isolated(t)
	withConfig(t, "tools:\n  omp:\n    enabled: true\n")
	svc := New(openStore(t), failingDriver{}, Options{})
	if _, err := svc.LoginToken(t.Context(), "omp", TokenLogin{Token: "k"}); err == nil {
		t.Fatal("omp takes no key")
	}
	if p := loadConfig(t).Tools.Pin("omp"); p == nil || p.Auth != "" {
		t.Fatalf("the login mode changed: %+v", p)
	}
}
