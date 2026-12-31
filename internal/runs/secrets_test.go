package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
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

func TestRunLogRedacts(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "log-value-12345"}})
	run, _, err := svc.CreateAndLaunch(context.Background(), secretLaunch(t.TempDir(),
		`echo "token=$TOKEN"; echo "$TREBI_RUN_COMPLETE"`))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "log-value-12345") || !strings.Contains(string(data), "token=‹secret:tok›") {
		t.Fatalf("log %q", data)
	}
}

// TestRunLogHidesKey: an agent with a shell can read the file of the recovery
// key, so the log of each run hides it, also of a run with no secret.
func TestRunLogHidesKey(t *testing.T) {
	const key = "0123-4567-89AB-CDEF-GHJK-MNPQ-RSTV-WXYZ"
	short := strings.ReplaceAll(key, "-", "")
	if err := secrets.HomeDir().SetBackupKey(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(filepath.Join(home.SecretsDir(), secrets.BackupKeyName)) })
	svc := secretStack(t)
	svc.WithSecrets(&fakeExpander{})
	o := secretLaunch(t.TempDir(), `echo "key=`+key+` short=`+short+`"; echo "$TREBI_RUN_COMPLETE"`)
	o.Env = nil
	run, _, err := svc.CreateAndLaunch(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home.RunsLogDir(), run.ID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if log := string(data); strings.Contains(log, key) || strings.Contains(log, short) || !strings.Contains(log, "key=‹secret:backup.key› short=‹") {
		t.Fatalf("log %q", data)
	}
	live, err := svc.Create(context.Background(), o.CreateOpts)
	if err != nil {
		t.Fatal(err)
	}
	svc.RebuildRedactors(context.Background())
	if got := svc.Redactor(live.ID).String(key); got != "‹secret:backup.key›" {
		t.Fatalf("after a restart: %q", got)
	}
}

func TestRebuildRedactorsAfterRestart(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, nil)
	run, err := svc.Create(context.Background(), runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tok", "gone"} {
		if _, err := st.DB().Exec(`INSERT INTO secret_activity (id, name, source, kind, run_id, actor, at)
			VALUES (?, ?, 'trebi', 'read', ?, 'run', '2026-01-01T00:00:00Z')`, "act-"+name, name, run.ID); err != nil {
			t.Fatal(err)
		}
	}
	x := &fakeExpander{vals: map[string]string{"tok": "restart-value-12345"}}
	svc.WithSecrets(x)
	svc.RebuildRedactors(context.Background())
	got := svc.Redactor(run.ID).String("a restart-value-12345 b")
	if got != "a ‹secret:tok› b" {
		t.Fatalf("got %q", got)
	}
	for _, u := range x.uses {
		if !u.NoActivity {
			t.Fatalf("a rebuild must not record activity: %+v", u)
		}
	}
}

// forgetExpander records the ForgetRun calls.
type forgetExpander struct {
	fakeExpander
	forgot []string
}

func (f *forgetExpander) ForgetRun(id string) {
	f.mu.Lock()
	f.forgot = append(f.forgot, id)
	f.mu.Unlock()
}

func TestRebuildRedactorsIncludesUse(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := runs.New(st, nil, nil)
	run, err := svc.Create(context.Background(), runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO secret_activity (id, name, source, kind, run_id, actor, at)
		VALUES ('act-1', 'tok', 'trebi', 'use', ?, 'agent', '2026-01-01T00:00:00Z')`, run.ID); err != nil {
		t.Fatal(err)
	}
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "exec-value-12345"}})
	svc.RebuildRedactors(context.Background())
	if got := svc.Redactor(run.ID).String("a exec-value-12345 b"); got != "a ‹secret:tok› b" {
		t.Fatalf("got %q", got)
	}
}

func TestHoldSecretsRedacts(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	svc.HoldSecrets("run1", map[string]secrets.Secret{"tok": "held-value-12345"})
	if got := svc.Redactor("run1").String("x held-value-12345 y"); got != "x ‹secret:tok› y" {
		t.Fatalf("got %q", got)
	}
}

func TestEndOfRunDropsExecGrants(t *testing.T) {
	t.Parallel()
	svc := secretStack(t)
	x := &forgetExpander{}
	svc.WithSecrets(x)
	run, err := svc.Create(context.Background(), runs.CreateOpts{
		WorkspaceID: "ws", JobID: "demo", JobName: "demo", Harness: "fake", Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Terminate(context.Background(), run.ID, runs.StatusFailed, runs.EndFailed, nil); err != nil {
		t.Fatal(err)
	}
	if len(x.forgot) != 1 || x.forgot[0] != run.ID {
		t.Fatalf("forgot %v", x.forgot)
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
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return runs.New(st, nil, nil)
}
