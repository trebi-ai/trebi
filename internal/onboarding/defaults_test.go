package onboarding_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/onboarding"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type fakeHarnesses struct {
	loggedIn []string
	turnedOn []string
}

func (f *fakeHarnesses) LoggedIn(context.Context) ([]string, error) { return f.loggedIn, nil }

func (f *fakeHarnesses) TurnOn(_ context.Context, name string) error {
	f.turnedOn = append(f.turnedOn, name)
	return nil
}

func TestApplyDefaultsHarness(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		loggedIn []string
		choose   bool
		harness  string
	}{
		{name: "none", choose: true},
		{name: "one", loggedIn: []string{"claude"}, harness: "claude"},
		{name: "two", loggedIn: []string{"claude", "codex"}, choose: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, h := applyDefaults(t, filepath.Join(t.TempDir(), "trebi"), tc.loggedIn...)
			if out.Choose != tc.choose || out.Harness != tc.harness {
				t.Fatalf("defaults = %+v", out)
			}
			wantOn := 0
			if tc.harness != "" {
				wantOn = 1
			}
			if len(h.turnedOn) != wantOn || (wantOn == 1 && h.turnedOn[0] != tc.harness) {
				t.Fatalf("turned on %v", h.turnedOn)
			}
		})
	}
}

func TestApplyDefaultsWorkspaceUnderHome(t *testing.T) {
	t.Parallel()
	out, _ := applyDefaults(t, "")
	home, _ := os.UserHomeDir()
	if out.Workspace == nil || out.Workspace.Name != "Personal" {
		t.Fatalf("workspace = %+v", out.Workspace)
	}
	if want := filepath.Join(home, "trebi", "Personal"); out.Workspace.Path != want {
		t.Fatalf("path = %s, want %s", out.Workspace.Path, want)
	}
	if !strings.HasPrefix(out.Workspace.Path, home) {
		t.Fatalf("path %s is outside the test home %s", out.Workspace.Path, home)
	}
	if info, err := os.Stat(out.Workspace.Path); err != nil || !info.IsDir() {
		t.Fatalf("folder: %v", err)
	}
}

func TestApplyDefaultsIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	ws := workspaces.New(st).WithRoot(filepath.Join(t.TempDir(), "trebi"))
	svc := onboarding.New(st)
	h := &fakeHarnesses{}

	first, err := svc.ApplyDefaults(ctx, ws, h, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.ApplyDefaults(ctx, ws, h, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	list, err := ws.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("workspaces = %d %v", len(list), err)
	}
	if first.Workspace.ID != second.Workspace.ID {
		t.Fatalf("ids differ: %s %s", first.Workspace.ID, second.Workspace.ID)
	}
	if got, _ := svc.Get(ctx); got.WorkspaceID != first.Workspace.ID {
		t.Fatalf("state workspace = %q", got.WorkspaceID)
	}

	// A workspace that the user deletes comes back at the next run of setup.
	if err := ws.Remove(ctx, first.Workspace.ID, true); err != nil {
		t.Fatal(err)
	}
	third, err := svc.ApplyDefaults(ctx, ws, h, "me@example.com")
	if err != nil || third.Workspace == nil {
		t.Fatalf("after remove: %+v %v", third, err)
	}
}

// applyDefaults runs ApplyDefaults with the workspace root in root. An empty
// root keeps the default root under HOME, which the whole test binary shares.
func applyDefaults(t *testing.T, root string, loggedIn ...string) (onboarding.Defaults, *fakeHarnesses) {
	t.Helper()
	st := openTest(t)
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(home, "trebi")
	}
	ws := workspaces.New(st).WithRoot(root)
	h := &fakeHarnesses{loggedIn: loggedIn}
	out, err := onboarding.New(st).ApplyDefaults(context.Background(), ws, h, "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return out, h
}

func TestApplyDefaultsAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		first   string // admin of the first call
		second  string // admin of the second call
		wantErr error
		admins  []string
	}{
		{"new workspace takes the admin", "Me@Example.com", "", nil, []string{"me@example.com"}},
		{"no admin", "", "", onboarding.ErrInvalid, nil},
		{"bad admin", "admins", "", workspaces.ErrAdminInvalid, nil},
		{"existing workspace keeps the admin", "me@example.com", "", nil, []string{"me@example.com"}},
		{"second admin moves to the front", "me@example.com", "you@example.com", nil, []string{"you@example.com", "me@example.com"}},
		{"same admin again", "me@example.com", "ME@example.com", nil, []string{"me@example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openTest(t)
			ws := workspaces.New(st).WithRoot(filepath.Join(t.TempDir(), "trebi"))
			svc := onboarding.New(st)
			out, err := svc.ApplyDefaults(ctx, ws, &fakeHarnesses{}, tc.first)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if list, _ := ws.List(ctx); len(list) != 0 {
					t.Fatalf("a workspace was made: %+v", list)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.second != "" {
				if out, err = svc.ApplyDefaults(ctx, ws, &fakeHarnesses{}, tc.second); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(out.Workspace.Admins, tc.admins) {
				t.Fatalf("admins = %v, want %v", out.Workspace.Admins, tc.admins)
			}
		})
	}
}
