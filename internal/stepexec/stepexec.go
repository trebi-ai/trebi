// Package stepexec runs the command of one try of a step and writes what it
// prints and how it ended. It is the program behind `trebi step-exec <spec>`.
// The spec file holds no secret value: the shim reads the values from its own
// env and hides them in the two output files.
package stepexec

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// DefaultLogCap is the most that each output file of a try keeps.
const DefaultLogCap int64 = 10 << 20

// DefaultParseCap is the most that the raw copy of the printed output keeps.
const DefaultParseCap int64 = 1 << 20

// maxLine is the longest line that the output reader accepts.
const maxLine = 4 << 20

// capLine ends a file that reached its size limit.
const capLine = "[trebi: size limit reached; the rest is dropped]\n"

// The causes that end a script from inside the shim.
var (
	errTimeout = errors.New("the step went past its time limit")
	errKilled  = errors.New("the step got a stop signal")
)

// Spec is the work of one try of a step. The daemon writes it before the
// session starts.
type Spec struct {
	RunID      string `json:"run_id"`
	StepID     string `json:"step_id"`
	Try        int    `json:"try"`
	Script     string `json:"script"`
	Dir        string `json:"dir"`
	LogPath    string `json:"log_path"`
	OutPath    string `json:"out_path"`
	ResultPath string `json:"result_path"`
	// StdinPath is the file that the script reads as its input. Empty closes
	// the input: the script reads the null device.
	StdinPath string `json:"stdin_path,omitempty"`
	// ParsePath takes a raw copy of stdout, not redacted, for the outputs and
	// the match. Empty writes no copy.
	ParsePath string            `json:"parse_path,omitempty"`
	ParseCap  int64             `json:"parse_cap,omitempty"`
	Deadline  time.Time         `json:"deadline,omitempty"`
	LogCap    int64             `json:"log_cap,omitempty"`
	SecretEnv map[string]string `json:"secret_env,omitempty"`
	// Note is one line that goes first in the log of the try, before what
	// the command writes. Empty writes none.
	Note string `json:"note,omitempty"`
}

// Result is how a try ended. The shim writes it before it exits.
type Result struct {
	Exit         int       `json:"exit"`
	TimedOut     bool      `json:"timed_out,omitempty"`
	Killed       bool      `json:"killed,omitempty"`
	Signal       string    `json:"signal,omitempty"`
	SpawnError   string    `json:"spawn_error,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at"`
	LogBytes     int64     `json:"log_bytes"`
	LogTruncated bool      `json:"log_truncated,omitempty"`
	OutBytes     int64     `json:"out_bytes"`
	OutTruncated bool      `json:"out_truncated,omitempty"`
	// ParseBytes is the size of stdout. ParseOver is true when it passed
	// ParseCap; the raw copy then holds the first ParseCap bytes.
	ParseBytes int64 `json:"parse_bytes"`
	ParseOver  bool  `json:"parse_over,omitempty"`
}

// ReadSpec reads the spec of a try.
func ReadSpec(path string) (Spec, error) {
	var s Spec
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("read the step spec %s: %w", filepath.Base(path), err)
	}
	return s, nil
}

// Write stores the spec in a file that only the user reads.
func (s Spec) Write(path string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

// ReadResult reads the result of a try. found is false when the file is not
// there yet.
func ReadResult(path string) (res Result, found bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return res, false, nil
	}
	if err != nil {
		return res, false, err
	}
	err = json.Unmarshal(b, &res)
	return res, err == nil, err
}

// Run runs the script of the spec and writes the result file. A zero
// deadline is no limit. A stop signal ends the script and gives Killed.
func (s Spec) Run(parent context.Context) (res Result) {
	res = Result{Exit: -1, StartedAt: time.Now().UTC()}
	defer func() {
		res.EndedAt = time.Now().UTC()
		if err := writeFile(s.ResultPath, marshal(res)); err != nil {
			fmt.Fprintln(os.Stderr, "step-exec:", err)
		}
	}()
	stop, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	go func() {
		select {
		case <-sigs:
			cancel(errKilled)
		case <-stop.Done():
		}
	}()
	ctx := stop
	if !s.Deadline.IsZero() {
		if !time.Now().Before(s.Deadline) {
			res.TimedOut = true // the limit passed before the try could start
			return res
		}
		dctx, dcancel := context.WithDeadlineCause(stop, s.Deadline, errTimeout)
		defer dcancel()
		ctx = dctx
	}
	// A first step makes the folder of its output files.
	in, raw, err := s.openFiles()
	if err != nil {
		res.SpawnError = err.Error()
		return res
	}
	proc := procgroup.Command{Script: s.Script, Dir: s.Dir, Env: os.Environ()}
	if in != nil {
		proc.Stdin = in
		defer in.Close()
	}
	cmd, stdout, stderr, err := proc.Start(ctx)
	if err != nil {
		res.SpawnError = err.Error()
		return res
	}
	red := s.redactor()
	// The copies end when every process that holds the output ends. Then
	// Wait reads the exit state; Wait must not run while the pipes are read.
	var copied sync.WaitGroup
	note := s.Note
	if note != "" && !strings.HasSuffix(note, "\n") {
		note += "\n"
	}
	copied.Go(func() {
		res.OutBytes, res.OutTruncated = copyLines(raw.tee(stdout), s.OutPath, capOf(s.LogCap, DefaultLogCap), red, "")
	})
	copied.Go(func() {
		res.LogBytes, res.LogTruncated = copyLines(stderr, s.LogPath, capOf(s.LogCap, DefaultLogCap), red, note)
	})
	copied.Wait()
	raw.finish(&res)
	werr := cmd.Wait()
	res.TimedOut = errors.Is(context.Cause(ctx), errTimeout) || errors.Is(werr, context.DeadlineExceeded)
	res.Killed = errors.Is(context.Cause(ctx), errKilled)
	if st := cmd.ProcessState; st != nil {
		res.Exit = st.ExitCode()
		if ws, ok := st.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.Signal = ws.Signal().String()
		}
	}
	return res
}

// Main runs the program of the shim. When args are the args of the shim
// (exe, step-exec, spec), it runs the spec and gives true with the exit code
// 0. The result file holds the real exit code.
func Main(args []string) (int, bool) {
	if len(args) != 3 || args[1] != "step-exec" {
		return 0, false
	}
	spec, err := ReadSpec(args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "step-exec:", err)
		return 1, true
	}
	spec.Run(context.Background())
	return 0, true
}

// capOf is a size limit of the spec: the value that it sets, else def.
func capOf(set, def int64) int64 {
	if set > 0 {
		return set
	}
	return def
}

// openFiles makes the folders of the output files, opens the input file of
// the script and starts the raw copy of the printed output. A spec that sets
// no path gives nil for that file.
func (s Spec) openFiles() (*os.File, *rawCopy, error) {
	for _, p := range []string{s.OutPath, s.LogPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, nil, err
		}
	}
	var in *os.File
	var err error
	if s.StdinPath != "" {
		if in, err = os.Open(s.StdinPath); err != nil {
			return nil, nil, err
		}
	}
	return in, newRawCopy(s.ParsePath, capOf(s.ParseCap, DefaultParseCap)), nil
}

// redactor hides the values of the secrets of the env of the shim.
func (s Spec) redactor() *redact.Set {
	used := make(map[string]secrets.Secret, len(s.SecretEnv))
	for k, name := range s.SecretEnv {
		if v, ok := os.LookupEnv(k); ok {
			used[name] = secrets.Secret(v)
		}
	}
	return redact.New(used)
}

// copyLines writes the lines of r to path, redacted, up to cap bytes. head is
// one line that goes first, as it is. It reads on after the limit, so the
// writer never blocks. It gives the size of the file and whether the limit
// cut it.
func copyLines(r io.Reader, path string, limit int64, red *redact.Set, head string) (int64, bool) {
	var n int64
	var truncated bool
	defer func() {
		_, _ = io.Copy(io.Discard, r) // a line over maxLine, or a file that could not open
	}()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	if head != "" {
		_, _ = w.WriteString(head)
		n = int64(len(head))
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		line := red.Bytes(sc.Bytes())
		size := int64(len(line)) + 1
		if n+size > limit {
			if !truncated {
				_, _ = w.WriteString(capLine)
				n += int64(len(capLine))
				truncated = true
			}
			continue
		}
		_, _ = w.Write(line)
		_ = w.WriteByte('\n')
		n += size
	}
	_ = w.Flush()
	return n, truncated
}

// rawCopy takes the bytes of stdout as they come. It writes the first limit
// bytes to its file, not redacted, and counts all of them. A file that did
// not open only counts. A nil copy takes nothing.
type rawCopy struct {
	f                 *os.File
	w                 *bufio.Writer
	limit, n, written int64
}

// newRawCopy starts the raw copy at path. An empty path gives no copy.
func newRawCopy(path string, limit int64) *rawCopy {
	if path == "" {
		return nil
	}
	c := &rawCopy{limit: limit}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); err == nil {
		c.f, c.w = f, bufio.NewWriter(f)
	}
	return c
}

func (c *rawCopy) Write(p []byte) (int, error) {
	n := len(p)
	c.n += int64(n)
	if room := c.limit - c.written; c.w != nil && room > 0 {
		head := p[:min(room, int64(n))]
		c.written += int64(len(head))
		_, _ = c.w.Write(head) // bufio keeps the error for close
	}
	return n, nil
}

// tee gives a reader that sends each byte of r to the copy.
func (c *rawCopy) tee(r io.Reader) io.Reader {
	if c == nil {
		return r
	}
	return io.TeeReader(r, c)
}

// finish puts the size of stdout on res, then closes the copy.
func (c *rawCopy) finish(res *Result) {
	if c == nil {
		return
	}
	res.ParseBytes, res.ParseOver = c.n, c.n > c.limit
	if c.f == nil {
		return
	}
	// A short file fails the outputs read; nothing here can change that.
	_ = c.w.Flush()
	_ = c.f.Close()
}

// writeFile writes b to path through a temp file and a rename, so a crash
// never leaves half a file. The file is for the user only.
func writeFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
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
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name) // the write failed; nothing to keep
		return fmt.Errorf("write %s: %w", filepath.Base(path), werr)
	}
	return nil
}

func marshal(v any) []byte {
	b, _ := json.Marshal(v) //nolint:errchkjson // a plain struct
	return b
}
