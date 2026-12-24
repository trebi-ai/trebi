package harness

import (
	"context"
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
