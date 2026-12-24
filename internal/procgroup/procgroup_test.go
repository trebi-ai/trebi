package procgroup

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// TestRestartWanted pins the three policies and the empty one for a failed
// and a clean exit.
func TestRestartWanted(t *testing.T) {
	t.Parallel()
	cases := []struct {
		policy Restart
		failed bool
		want   bool
	}{
		{RestartAlways, false, true},
		{RestartAlways, true, true},
		{RestartOnFailure, false, false},
		{RestartOnFailure, true, true},
		{RestartNever, false, false},
		{RestartNever, true, false},
		{"", false, false},
		{"", true, true},
	}
	for _, c := range cases {
		if got := c.policy.Wanted(c.failed); got != c.want {
			t.Errorf("%q, failed %v: got %v want %v", c.policy, c.failed, got, c.want)
		}
	}
}

// TestRunTimeoutKillsPipeline proves a timeout reaches the pipeline children.
func TestRunTimeoutKillsPipeline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Command{Script: "sleep 30 | cat"}.Run(ctx, 1024)
	if err == nil {
		t.Fatal("want an error after the timeout")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Run returned after %v", d)
	}
}

// TestCommandArgs proves that Args runs a path with spaces and no shell.
func TestCommandArgs(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "a dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(dir, "prog")
	// The program prints its first argument as it is: no shell splits it.
	body := "#!/bin/sh\nprintf 'got:%s' \"$1\"\n"
	if err := os.WriteFile(prog, []byte(body), 0o755); err != nil { //nolint:gosec // the test program must run
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		c    Command
		want string
	}{
		{"a path with a space and an argument with a shell character", Command{Args: []string{prog, "x y; rm -rf no"}}, "got:x y; rm -rf no"},
		{"a shell is a choice of the caller", Command{Args: []string{"sh", "-c", `printf 'shell:%s' "$1"`, "sh", "x y"}}, "shell:x y"},
	} {
		out, err := tc.c.Run(context.Background(), 1024)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if string(out) != tc.want {
			t.Errorf("%s: out %q, want %q", tc.name, out, tc.want)
		}
	}
	both := Command{Script: "true", Args: []string{"true"}}
	wantErr := "procgroup: set Script or Args, not both"
	if _, err := both.Run(context.Background(), 1024); err == nil || err.Error() != wantErr {
		t.Errorf("Script and Args on Run: %v", err)
	}
	if _, _, _, err := both.Start(context.Background()); err == nil || err.Error() != wantErr {
		t.Errorf("Script and Args on Start: %v", err)
	}
}

// TestKillReachesGroup proves Kill ends a child that holds stdout open.
func TestKillReachesGroup(t *testing.T) {
	t.Parallel()
	cmd, stdout, _, err := Command{Script: "sleep 30 | cat"}.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, stdout) // EOF when every writer is gone
		_ = cmd.Wait()                     // the kill makes the exit non-zero
		close(done)
	}()
	if err := Kill(cmd, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the pipeline outlived Kill")
	}
}

// TestKillLeft kills a live group by its Mark, and leaves a pid whose start
// time does not match.
func TestKillLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cmd, _, _, err := Command{Script: "sleep 30 | cat"}.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }() //nolint:errcheck // a killed group fails
	m, err := MarkOf(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if (Mark{PGID: m.PGID, StartMS: m.StartMS - 1000}).KillLeft(ctx) {
		t.Fatal("killed a group with another start time")
	}
	if !m.KillLeft(ctx) {
		t.Fatal("did not kill the group")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the group outlived KillLeft")
	}
}

func TestTreeListeners(t *testing.T) {
	var want []int
	for _, addr := range []string{"127.0.0.1:0", ":0"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		want = append(want, ln.Addr().(*net.TCPAddr).Port)
	}
	tree, err := Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	list, err := tree.Listeners(context.Background(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for i, port := range want {
		if !slices.ContainsFunc(list, func(l Listener) bool { return l.Port == port && (l.IP == "127.0.0.1") == (i == 0) }) {
			t.Errorf("the port %d is not in %+v", port, list)
		}
	}
	if _, err := tree.Listeners(context.Background(), -1); err == nil {
		t.Error("a pid that is not there gives no error")
	}
}
