package stepexec

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestSpecRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		script string
		exit   int
		note   string // the line that goes first in the log
	}{
		{"ok", "echo out; echo err >&2", 0, ""},
		{"exit 3", "echo out; echo err >&2; exit 3", 3, ""},
		{"a note first", "echo out; echo err >&2", 0, "The condition is true."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := testSpec(t.TempDir(), tc.script)
			s.Note = tc.note
			res := s.Run(context.Background())
			if res.Exit != tc.exit || res.SpawnError != "" || res.TimedOut || res.Killed || res.Signal != "" {
				t.Fatalf("result %+v, want exit %d", res, tc.exit)
			}
			got, found, err := ReadResult(s.ResultPath)
			if err != nil || !found || got.Exit != tc.exit || got.OutBytes != res.OutBytes || got.LogBytes != res.LogBytes {
				t.Fatalf("result file: %+v found %v (err %v), want exit %d and the sizes %+v", got, found, err, tc.exit, res)
			}
			wantLog := "err\n"
			if tc.note != "" {
				wantLog = tc.note + "\n" + wantLog
			}
			if res.OutBytes != 4 || res.LogBytes != int64(len(wantLog)) {
				t.Fatalf("sizes: out %d log %d, want 4 and %d", res.OutBytes, res.LogBytes, len(wantLog))
			}
			assertFile(t, s.OutPath, "out\n")
			assertFile(t, s.LogPath, wantLog)
		})
	}
}

// TestSpecRunDeadline: a limit that passed gives TimedOut with no process,
// and a limit that passes while the script runs ends its process group.
func TestSpecRunDeadline(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	past := testSpec(dir, "echo started > "+filepath.Join(dir, "started"))
	past.Deadline = time.Now().Add(-time.Second)
	if res := past.Run(context.Background()); !res.TimedOut || res.SpawnError != "" || res.Killed {
		t.Fatalf("a limit that passed: %+v, want TimedOut and no spawn error", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "started")); !os.IsNotExist(err) {
		t.Fatalf("the script ran: %v", err)
	}

	pid := filepath.Join(dir, "pid")
	live := testSpec(dir, "echo $$ > "+pid+"; sleep 30")
	live.Deadline = time.Now().Add(waittest.D(300 * time.Millisecond))
	res := live.Run(context.Background())
	if !res.TimedOut || res.SpawnError != "" || res.Killed || res.Exit >= 0 {
		t.Fatalf("a limit while the script runs: %+v, want TimedOut and no exit code", res)
	}
	gone(t, pid)
}

// TestSpecRunRedacts proves that the shim hides the value of a secret of its
// env in both output files.
func TestSpecRunRedacts(t *testing.T) {
	const value = "secret-value-12345"
	t.Setenv("TOKEN", value)
	s := testSpec(t.TempDir(), `echo "token=$TOKEN"; echo "token=$TOKEN" >&2`)
	s.SecretEnv = map[string]string{"TOKEN": "db-pass"}
	if res := s.Run(context.Background()); res.Exit != 0 || res.SpawnError != "" {
		t.Fatalf("result %+v", res)
	}
	for _, path := range []string{s.OutPath, s.LogPath} {
		assertFile(t, path, "token="+redact.Marker("db-pass")+"\n")
		if b, err := os.ReadFile(path); err != nil || strings.Contains(string(b), value) {
			t.Fatalf("%s holds the secret value: %q (err %v)", path, b, err)
		}
	}
}

// TestSpecRunCap proves that each output file stops at LogCap with one
// marker line, and that the script still runs to its end.
func TestSpecRunCap(t *testing.T) {
	t.Parallel()
	s := testSpec(t.TempDir(), `printf 'abcdef\nghi\n'; printf '123456\n789\n' >&2`)
	s.LogCap = 10
	res := s.Run(context.Background())
	if res.Exit != 0 || !res.OutTruncated || !res.LogTruncated {
		t.Fatalf("result %+v, want exit 0 and both files cut", res)
	}
	assertFile(t, s.OutPath, "abcdef\n"+capLine)
	assertFile(t, s.LogPath, "123456\n"+capLine)
	if res.OutBytes != int64(len("abcdef\n"+capLine)) || res.LogBytes != int64(len("123456\n"+capLine)) {
		t.Fatalf("sizes: out %d log %d", res.OutBytes, res.LogBytes)
	}
}

// TestSpecRunStdinClosed: with no StdinPath the script reads the null
// device, so a script that reads its input ends at once.
func TestSpecRunStdinClosed(t *testing.T) {
	t.Parallel()
	s := testSpec(t.TempDir(), "cat")
	if res := s.Run(context.Background()); res.Exit != 0 || res.SpawnError != "" || res.OutBytes != 0 {
		t.Fatalf("cat with a closed input: %+v, want exit 0 and no output", res)
	}
}

// TestSpecRunStdinFile: with a StdinPath the script reads that file, and a
// file that is not there is a spawn error.
func TestSpecRunStdinFile(t *testing.T) {
	t.Parallel()
	s := testSpec(t.TempDir(), "cat")
	s.StdinPath = filepath.Join(s.Dir, "in.json")
	if err := os.WriteFile(s.StdinPath, []byte(`{"n":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := s.Run(context.Background()); res.Exit != 0 || res.SpawnError != "" {
		t.Fatalf("cat with an input file: %+v", res)
	}
	assertFile(t, s.OutPath, `{"n":3}`+"\n")
	s.StdinPath = filepath.Join(s.Dir, "missing")
	if res := s.Run(context.Background()); res.SpawnError == "" || res.Exit >= 0 {
		t.Fatalf("an input file that is not there: %+v, want a spawn error", res)
	}
}

// TestSpecRunParseCopy: ParsePath holds the raw stdout, with no redaction,
// and OutPath holds the redacted copy. ParseCap cuts the raw copy and sets
// ParseOver.
func TestSpecRunParseCopy(t *testing.T) {
	const value = "secret-value-12345"
	t.Setenv("TOKEN", value)
	s := testSpec(t.TempDir(), `echo "$TOKEN"; echo err >&2`)
	s.SecretEnv = map[string]string{"TOKEN": "db-pass"}
	s.ParsePath = filepath.Join(s.Dir, "try.raw")
	res := s.Run(context.Background())
	if res.Exit != 0 || res.SpawnError != "" || res.ParseOver || res.ParseBytes != int64(len(value)+1) {
		t.Fatalf("result %+v, want exit 0 and %d parsed bytes", res, len(value)+1)
	}
	assertFile(t, s.ParsePath, value+"\n")
	assertFile(t, s.OutPath, redact.Marker("db-pass")+"\n")
	assertFile(t, s.LogPath, "err\n")

	s = testSpec(t.TempDir(), "printf 'abcdef\\n'")
	s.ParsePath, s.ParseCap = filepath.Join(s.Dir, "try.raw"), 3
	res = s.Run(context.Background())
	if res.Exit != 0 || !res.ParseOver || res.ParseBytes != 7 || res.OutTruncated {
		t.Fatalf("result over the cap: %+v, want ParseOver with 7 bytes", res)
	}
	assertFile(t, s.ParsePath, "abc")
	assertFile(t, s.OutPath, "abcdef\n")
}

// TestMainArgs proves that Main runs the spec of the shim args and reports
// the other arg lists as not its own.
func TestMainArgs(t *testing.T) {
	t.Parallel()
	if _, ok := Main([]string{"trebi", "runs"}); ok {
		t.Fatal("Main took args that are not the args of the shim")
	}
	dir := t.TempDir()
	s := testSpec(dir, "echo out; exit 3")
	if err := s.Write(filepath.Join(dir, "spec.json")); err != nil {
		t.Fatal(err)
	}
	back, err := ReadSpec(filepath.Join(dir, "spec.json"))
	if err != nil || back.Script != s.Script || back.OutPath != s.OutPath {
		t.Fatalf("spec round trip: %+v (err %v)", back, err)
	}
	code, ok := Main([]string{"trebi", "step-exec", filepath.Join(dir, "spec.json")})
	if !ok || code != 0 {
		t.Fatalf("Main gave %d %v, want 0 true", code, ok)
	}
	assertFile(t, s.OutPath, "out\n")
	if res, found, err := ReadResult(s.ResultPath); err != nil || !found || res.Exit != 3 {
		t.Fatalf("result file: %+v found %v (err %v), want exit 3", res, found, err)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("%s: %q (err %v), want %q", filepath.Base(path), b, err, want)
	}
}

// gone waits until the process group of the shell that wrote pid is gone.
func gone(t *testing.T, pid string) {
	t.Helper()
	b, err := os.ReadFile(pid)
	if err != nil {
		t.Fatalf("the script wrote no pid: %v", err)
	}
	id, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the process group of the script is gone", func() bool {
		return syscall.Kill(id, 0) == syscall.ESRCH
	})
}

// testSpec is a spec in dir that runs script.
func testSpec(dir, script string) Spec {
	return Spec{Script: script, Dir: dir,
		LogPath: filepath.Join(dir, "try.log"), OutPath: filepath.Join(dir, "try.out"), ResultPath: filepath.Join(dir, "try.result.json")}
}
