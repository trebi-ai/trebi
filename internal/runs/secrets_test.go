package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// fakeExpander maps each "secret:NAME" value to vals[NAME]. A locked expander
// fails.
type fakeExpander struct {
	mu     sync.Mutex
	vals   map[string]string
	locked bool
	uses   []secrets.Use
}

func (f *fakeExpander) Expand(_ context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uses = append(f.uses, u)
	if f.locked {
		return secrets.Expanded{}, &secrets.LockedError{Sources: []string{"con_vault"}, Names: []string{"tok"}}
	}
	out := secrets.Expanded{Env: map[string]string{}, Used: map[string]secrets.Secret{}}
	for k, v := range env {
		name, ok := secrets.RefName(v)
		if !ok {
			out.Env[k] = v
			continue
		}
		if val, found := f.vals[name]; found {
			out.Env[k] = val
			out.Used[name] = secrets.Secret(val)
		} else {
			out.Missing = append(out.Missing, name)
		}
	}
	return out, nil
}

func TestCreateAndLaunchResolvesSecrets(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	x := &fakeExpander{vals: map[string]string{"tok": "v-1"}}
	svc.WithSecrets(x)
	dir := t.TempDir()
	run, _, err := svc.CreateAndLaunch(context.Background(), secretLaunch(dir,
		`printf '%s|%s|%s' "$TOKEN" "$PLAIN" "${GONE-unset}" > env.txt; echo "$TREBI_RUN_COMPLETE"`))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "env.txt")); string(got) != "v-1|x|unset" {
		t.Fatalf("env %q", got)
	}
	if len(x.uses) != 1 || x.uses[0].RunID != run.ID || x.uses[0].JobID != "demo" || x.uses[0].Actor != "run" {
		t.Fatalf("uses %+v run %s", x.uses, run.ID)
	}
}

func TestCreateAndLaunchLockedWaits(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	svc.WithSecrets(&fakeExpander{locked: true})
	dir := t.TempDir()
	run, _, err := svc.CreateAndLaunch(context.Background(), secretLaunch(dir, `echo "$TREBI_RUN_COMPLETE" > ran.txt`))
	if !errors.Is(err, secrets.ErrSourceLocked) {
		t.Fatalf("err = %v", err)
	}
	var le *secrets.LockedError
	if !errors.As(err, &le) || le.Sources[0] != "con_vault" {
		t.Fatalf("err = %v", err)
	}
	if run == nil || run.Status != runs.StatusFailed || run.EndReason != runs.EndSecretsLocked {
		t.Fatalf("run %+v", run)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran.txt")); err == nil {
		t.Fatal("the command ran with a locked source")
	}
	if !runs.ValidEndReason(string(runs.EndSecretsLocked)) {
		t.Fatal("secrets_locked is not a valid end reason")
	}
}

func TestResumeResolvesAgain(t *testing.T) {
	t.Parallel()
	fake := `printf %s "$TOKEN" >> token.txt; echo "$TREBI_RUN_COMPLETE"`
	svc, prev, dir := parkedChain(t, fake)
	x := &fakeExpander{vals: map[string]string{"tok": "v-2"}}
	svc.WithSecrets(x)
	base := runs.LaunchOpts{FakeCommand: []string{"sh", "-c", fake}, Env: map[string]string{"TOKEN": "secret:tok"}}
	if _, err := svc.Resume(context.Background(), prev.ID, base, runs.ResumeOpts{Reason: runs.ReasonRequest, Prompt: "answer"}); err != nil {
		t.Fatal(err)
	}
	if len(x.uses) != 1 {
		t.Fatalf("expand calls = %d", len(x.uses))
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "token.txt")); !strings.HasSuffix(string(got), "v-2") {
		t.Fatalf("token %q", got)
	}
}

func secretLaunch(dir, cmd string) runs.LaunchOpts {
	return runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual, WorkingDir: dir,
		},
		Prompt:      "go",
		Env:         map[string]string{"TOKEN": "secret:tok", "PLAIN": "x", "GONE": "secret:gone"},
		FakeCommand: []string{"sh", "-c", cmd},
	}
}

func secretStack(t *testing.T) *runs.Service {
	t.Helper()
	st, err := store.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return runs.New(st, nil, nil)
}
