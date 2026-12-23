// Package procgroup runs commands in their own process group, so a timeout
// or a stop reaches every child, not only the leader. A command is `sh -c
// Script`, or the program that Args names, with no shell. The package also
// holds the parts of a supervisor that more than one kind of program uses:
// the restart policy, the backoff between restarts, and the record of a
// started group.
package procgroup

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

const defaultWaitDelay = 2 * time.Second

// Command runs `sh -c Script`, or Args[0] with Args[1:], in its own process
// group.
type Command struct {
	Script string
	// Args runs Args[0] with Args[1:] and no shell. Set Script or Args, not both.
	Args      []string
	Dir       string
	Env       []string
	Stdin     io.Reader
	Stdout    io.Writer     // set: Run sends stdout here, and returns stderr only
	WaitDelay time.Duration // zero means 2s
}

// errBoth is a Command that sets Script and Args.
var errBoth = errors.New("procgroup: set Script or Args, not both")

// Start starts the command with stdout and stderr pipes. When ctx ends, the
// group gets SIGTERM, then SIGKILL after half of WaitDelay.
func (c Command) Start(ctx context.Context) (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	cmd, err := c.command(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	return cmd, stdout, stderr, nil
}

// Run runs the command to its end and returns the combined output. The
// output keeps the first max bytes; the rest is read and dropped.
func (c Command) Run(ctx context.Context, max int) ([]byte, error) {
	cmd, err := c.command(ctx)
	if err != nil {
		return nil, err
	}
	out := &capped{max: max}
	cmd.Stdout = out
	cmd.Stderr = out
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	err = cmd.Run()
	return out.buf.Bytes(), err
}

// command builds the exec.Cmd. Args runs with no shell, so a path can hold spaces.
func (c Command) command(ctx context.Context) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	switch {
	case c.Script != "" && len(c.Args) > 0:
		return nil, errBoth
	case len(c.Args) > 0:
		cmd = exec.CommandContext(ctx, c.Args[0], c.Args[1:]...)
	default:
		cmd = exec.CommandContext(ctx, "sh", "-c", c.Script)
	}
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	cmd.Stdin = c.Stdin
	cmd.WaitDelay = c.WaitDelay
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = defaultWaitDelay
	}
	setGroup(cmd)
	return cmd, nil
}

// Mark names a started process group: its pgid and the start time of its
// leader. A new daemon uses it to find a group that an old daemon left.
type Mark struct {
	PGID    int   `json:"pgid"`
	StartMS int64 `json:"start_ms"`
}

// MarkOf returns the Mark of a started command.
func MarkOf(ctx context.Context, cmd *exec.Cmd) (Mark, error) {
	p, err := process.NewProcessWithContext(ctx, int32(cmd.Process.Pid)) //nolint:gosec // a pid fits in int32
	if err != nil {
		return Mark{}, err
	}
	ms, err := p.CreateTimeWithContext(ctx)
	if err != nil {
		return Mark{}, err
	}
	return Mark{PGID: cmd.Process.Pid, StartMS: ms}, nil
}

// alive reports if the leader of m still runs with the same start time, so
// the pid is not a new process that reuses the number.
func (m Mark) alive(ctx context.Context) bool {
	p, err := process.NewProcessWithContext(ctx, int32(m.PGID)) //nolint:gosec // a pid fits in int32
	if err != nil {
		return false
	}
	ms, err := p.CreateTimeWithContext(ctx)
	return err == nil && ms == m.StartMS
}

// Tree is one snapshot of the process table: each process with its children.
type Tree struct {
	procs map[int32]*process.Process
	kids  map[int32][]*process.Process
}

// Snapshot lists all processes and their parents once.
func Snapshot(ctx context.Context) (*Tree, error) {
	procs, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil, err
	}
	t := &Tree{procs: make(map[int32]*process.Process, len(procs)), kids: map[int32][]*process.Process{}}
	for _, p := range procs {
		t.procs[p.Pid] = p
		if ppid, err := p.PpidWithContext(ctx); err == nil {
			t.kids[ppid] = append(t.kids[ppid], p)
		}
	}
	return t, nil
}

// RSS returns the resident memory in bytes of pid and its descendants. The
// started pid is the shell, so the real program is often a child.
func (t *Tree) RSS(ctx context.Context, pid int) (uint64, error) {
	var total uint64
	err := t.each(pid, func(p *process.Process) {
		if m, err := p.MemoryInfoWithContext(ctx); err == nil {
			total += m.RSS
		}
	})
	return total, err
}

// Listener is the local address of a TCP socket that listens. IP is "*" or an
// unspecified address for a socket on all addresses.
type Listener struct {
	IP   string
	Port int
}

// Listeners returns the TCP listeners of pid and its descendants, sorted. On
// macOS it runs lsof.
func (t *Tree) Listeners(ctx context.Context, pid int) ([]Listener, error) {
	var out []Listener
	var failed error
	if err := t.each(pid, func(p *process.Process) {
		conns, err := net.ConnectionsPidWithContext(ctx, "tcp", p.Pid)
		failed = cmp.Or(failed, err)
		for _, c := range conns {
			if c.Status == "LISTEN" {
				out = append(out, Listener{IP: c.Laddr.IP, Port: int(c.Laddr.Port)})
			}
		}
	}); err != nil {
		return nil, err
	}
	if failed != nil {
		return nil, failed
	}
	slices.SortFunc(out, func(a, b Listener) int { return cmp.Or(cmp.Compare(a.IP, b.IP), cmp.Compare(a.Port, b.Port)) })
	return slices.Compact(out), nil // a child can inherit the socket of its parent
}

// each visits pid and its descendants.
func (t *Tree) each(pid int, visit func(*process.Process)) error {
	root, ok := t.procs[int32(pid)] //nolint:gosec // a pid fits in int32
	if !ok {
		return fmt.Errorf("process %d not found", pid)
	}
	for queue := []*process.Process{root}; len(queue) > 0; queue = queue[1:] {
		p := queue[0]
		visit(p)
		queue = append(queue, t.kids[p.Pid]...)
	}
	return nil
}

// capped is a writer that keeps the first max bytes. exec serializes the
// writes when Stdout and Stderr are the same writer.
type capped struct {
	buf bytes.Buffer
	max int
}

func (w *capped) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Restart is the policy that decides if a program comes back after its exit.
type Restart string

const (
	RestartAlways    Restart = "always"
	RestartOnFailure Restart = "on-failure"
	RestartNever     Restart = "never"
)

// Wanted applies the restart policy to one exit. failed is true when the
// program ended with an error. A policy that is not known is on-failure.
func (r Restart) Wanted(failed bool) bool {
	switch r {
	case RestartAlways:
		return true
	case RestartNever:
		return false
	default: // on-failure
		return failed
	}
}

// Backoff is the wait between two restarts of a program. The wait doubles
// with each restart.
type Backoff struct {
	Base time.Duration // the wait before the first restart
	Cap  time.Duration // the longest wait
}

// Delay is the wait before restart number attempt: Base, doubled for each
// restart after the first, and never more than Cap. The value stops at
// Cap, so no base and no attempt can overflow.
func (b Backoff) Delay(attempt int) time.Duration {
	d := b.Base
	for i := 1; i < attempt && d < b.Cap; i++ {
		d *= 2
	}
	return min(d, b.Cap)
}

// MarkFile is the file that records the process group of the last started
// program.
type MarkFile string

// Save writes m to the file with mode 0600 through a temp file and a
// rename, so a crash never leaves half a file. It makes the parent folder.
func (f MarkFile) Save(m Mark) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := filepath.Dir(string(f))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(string(f))+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, 0o600)
	}
	if werr == nil {
		werr = os.Rename(name, string(f))
	}
	if werr != nil {
		_ = os.Remove(name) // best effort; the write already failed
		return fmt.Errorf("write %s: %w", filepath.Base(string(f)), werr)
	}
	return nil
}

// Take reads and removes the record. It is false when there is no record.
func (f MarkFile) Take() (Mark, bool) {
	path := string(f)
	data, err := os.ReadFile(path)
	if err != nil {
		return Mark{}, false
	}
	_ = os.Remove(path) // a record that stays is checked again at the next boot
	var m Mark
	if json.Unmarshal(data, &m) != nil {
		return Mark{}, false
	}
	return m, true
}
