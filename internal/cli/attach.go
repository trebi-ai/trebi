package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"
)

// wsAttach streams one run over a WebSocket connection. Two server modes:
// screen frames (TUI runs) and normalized events (subprocess runs).
type wsAttach struct {
	conn      *websocket.Conn
	out       io.Writer
	raw       bool // interactive TTY: clear screen per frame, forward keys
	eventMode bool // CLI runtime: one line per normalized event, never clear
}

// readMessages pumps server messages to the terminal until end or error.
func (a *wsAttach) readMessages(errCh chan<- error, done chan<- struct{}) {
	defer close(done)
	for {
		_, msg, err := a.conn.ReadMessage()
		if err != nil {
			errCh <- err
			return
		}
		var m map[string]any
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		switch fmt.Sprint(m["type"]) {
		case "screen":
			a.printScreen(fmt.Sprint(m["data"]))
		case "event":
			a.printEvent(m["data"])
		case "status":
			a.printStatus(m["data"])
		case "ended":
			fmt.Fprintln(a.out, "\n(session ended)")
			errCh <- io.EOF
			return
		case "error":
			errCh <- fmt.Errorf("%v", m["data"])
			return
		}
	}
}

// printEvent renders one normalized wire event as text (Part H: until the UI
// lands, CLI attach prints the event stream).
func (a *wsAttach) printEvent(data any) {
	m, _ := data.(map[string]any)
	if m == nil {
		fmt.Fprintln(a.out, data)
		return
	}
	kind := mapStr(m, "kind")
	text := mapStr(m, "text")
	if text == "" {
		text = mapStr(m, "message")
	}
	if text == "" {
		text = mapStr(m, "question")
	}
	if text != "" {
		fmt.Fprintf(a.out, "[%s] %s\n", kind, text)
		return
	}
	if tool := mapStr(m, "tool"); tool != "" {
		fmt.Fprintf(a.out, "[%s] %s %s\n", kind, tool, mapStr(m, "status"))
		return
	}
	fmt.Fprintf(a.out, "[%s]\n", kind)
}

// printStatus renders the periodic session status frame.
func (a *wsAttach) printStatus(data any) {
	m, _ := data.(map[string]any)
	if m == nil {
		return
	}
	line := mapStr(m, "state")
	if tool := mapStr(m, "tool"); tool != "" {
		line += " · " + tool
	}
	if last := mapStr(m, "last_event_at"); last != "" {
		line += " · last output " + last
	}
	fmt.Fprintf(a.out, "— %s\n", line)
}

func (a *wsAttach) printScreen(data string) {
	// Clear + home when interactive so each frame replaces the previous.
	if a.raw {
		fmt.Fprint(a.out, "\x1b[H\x1b[2J")
	}
	fmt.Fprint(a.out, data)
	if !strings.HasSuffix(data, "\n") {
		fmt.Fprintln(a.out)
	}
}

// forwardKeys sends raw stdin bytes as key events. Ctrl-C detaches.
func (a *wsAttach) forwardKeys(stdin io.Reader, errCh chan<- error) {
	buf := make([]byte, 64)
	for {
		n, err := stdin.Read(buf)
		if n > 0 {
			// Ctrl-C in raw mode: detach without killing remote.
			if n == 1 && buf[0] == 3 {
				errCh <- nil
				return
			}
			_ = a.conn.WriteJSON(map[string]any{"type": "keys", "data": string(buf[:n])}) // disconnect makes further key delivery irrelevant
		}
		if err != nil {
			return
		}
	}
}

// attachAfterLaunch attaches after create/wake. Local attaches to the pane in the terminal; remote
// always uses WS /v1/runs/{id}/attach. CLI-runtime runs never open a pane:
// their attach is the normalized event stream.
func attachAfterLaunch(ctx context.Context, c *cli.Command, client *APIClient, run map[string]any) error {
	runID := mapStr(run, "id")
	if runID == "" {
		return fmt.Errorf("run has no id")
	}
	events := mapStr(run, "runtime") == "cli"
	if attach, ok := run["attach"].(map[string]any); ok && mapStr(attach, "kind") == "events" {
		events = true
	}
	if client.IsRemote() || events {
		return attachWebSocket(ctx, c, client, runID, events)
	}
	session := mapStr(run, "pane_session")
	if session == "" {
		session = client.WaitPaneSession(runID, 5*time.Second)
	}
	// The pane opens in this terminal when the visor serves its socket.
	if _, err := os.Stat(home.VisorSocket()); session != "" && err == nil {
		bin, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find this program: %w", err)
		}
		return syscall.Exec(bin, []string{"trebi", "visor", "session", "attach", session}, os.Environ())
	}
	// Local fallback when session is not ready: WS screen stream.
	return attachWebSocket(ctx, c, client, runID, false)
}

// attachWebSocket streams GET /v1/runs/{id}/attach (screen or events).
func attachWebSocket(ctx context.Context, c *cli.Command, client *APIClient, runID string, events bool) error {
	conn, err := client.DialAttach(runID)
	if err != nil {
		return err
	}
	defer conn.Close()

	w := outWriter(c)
	if events {
		fmt.Fprintf(w, "attached to run %s (events). Ctrl-C to detach.\n", runID)
	} else {
		fmt.Fprintf(w, "attached to run %s (WebSocket). Ctrl-C to detach.\n", runID)
	}

	// Optional raw stdin → key events when stdout is a TTY. Event-mode runs
	// render a transcript; keep the terminal cooked so output is readable.
	stdin := os.Stdin
	raw := false
	if !events && term.IsTerminal(int(stdin.Fd())) {
		if st, err := term.MakeRaw(int(stdin.Fd())); err == nil {
			raw = true
			defer func() { _ = term.Restore(int(stdin.Fd()), st) }() // restore the terminal even when attach exits with an error
		}
	}
	a := &wsAttach{conn: conn, out: w, raw: raw, eventMode: events}

	done := make(chan struct{})
	errCh := make(chan error, 2)
	go a.readMessages(errCh, done)
	if raw {
		go a.forwardKeys(stdin, errCh)
	}

	// Interrupt → detach.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case <-done:
		return nil
	case err := <-errCh:
		if attachEndOK(err) {
			return nil
		}
		return err
	case <-sigCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// attachEndOK reports errors that mean a normal session end.
func attachEndOK(err error) bool {
	if err == nil || err == io.EOF {
		return true
	}
	// websocket close is normal on end
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		return true
	}
	return strings.Contains(err.Error(), "close")
}

func httpToWS(httpURL string) (string, error) {
	u, err := url.Parse(httpURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
		// ok
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	return u.String(), nil
}

// runWatch follows one run to its end and never sends input. A CLI-runtime
// run prints its event stream; a pane run prints only its result.
type runWatch struct {
	client *APIClient
	out    io.Writer
	json   bool
}

// withTimeout ends ctx on Ctrl-C and after timeout; a zero timeout has no limit.
func (w *runWatch) withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, stopSignal := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	if timeout <= 0 {
		return ctx, stopSignal
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return ctx, func() { cancel(); stopSignal() }
}

// resolve maps a run id or a job name to the run to watch. For a job it is
// the live run, else the latest one; next waits for a new run to start.
func (w *runWatch) resolve(ctx context.Context, arg, workspace string, next bool) (string, error) {
	if _, err := ulid.Parse(arg); err == nil && !next {
		return arg, nil
	}
	latest, err := w.latestRun(arg, workspace, "")
	if err != nil {
		return "", err
	}
	if !next {
		if live, err := w.latestRun(arg, workspace, string(runs.StatusRunning)); err != nil || live != "" {
			return live, err
		}
		if latest == "" {
			return "", fmt.Errorf("job %s has no runs; use --next to wait for its next run", arg)
		}
		return latest, nil
	}
	if !w.json {
		fmt.Fprintf(w.out, "waiting for the next run of %s\n", arg)
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", cli.Exit(fmt.Sprintf("no new run of %s started", arg), runExitRunning)
		case <-ticker.C:
		}
		id, err := w.latestRun(arg, workspace, "")
		if err != nil {
			return "", err
		}
		if id != "" && id != latest {
			return id, nil
		}
	}
}

// latestRun returns the id of the newest run of job, or "" when none matches.
func (w *runWatch) latestRun(job, workspace, status string) (string, error) {
	var body struct {
		Runs []map[string]any `json:"runs"`
	}
	q := request.RunsQuery{Job: job, Workspace: workspace, Status: status, Limit: 1}
	if err := w.client.GetJSON(q.Path(), &body); err != nil {
		return "", err
	}
	if len(body.Runs) == 0 {
		return "", nil
	}
	return mapStr(body.Runs[0], "id"), nil
}

// watch prints the progress of runID until it ends or ctx ends, then the
// result. The exit code follows runExitCode.
func (w *runWatch) watch(ctx context.Context, runID string) error {
	var run map[string]any
	if err := w.client.GetJSON(request.BuildRunGetPath(runID, 0), &run); err != nil {
		return err
	}
	events := mapStr(run, "runtime") == "cli"
	if attach, ok := run["attach"].(map[string]any); ok && mapStr(attach, "kind") == "events" {
		events = true
	}
	if !w.json {
		fmt.Fprintf(w.out, "watching run %s (%s). Ctrl-C stops watching; the run continues.\n", runID, mapStr(run, "job"))
	}
	if !runs.Status(mapStr(run, "status")).IsTerminal() {
		switch mapStr(run, "runtime") {
		case runs.RuntimeSteps:
			// A step run has no event stream: each step prints one line.
			if err := w.followSteps(ctx, runID); err != nil {
				return err
			}
		default:
			if events {
				if err := w.stream(ctx, runID); err != nil {
					return err
				}
			}
		}
	}
	// The remaining time bounds a pane run; a stopped watch polls once.
	remaining := time.Duration(0)
	if deadline, ok := ctx.Deadline(); ok {
		remaining = max(time.Until(deadline), time.Nanosecond)
	}
	if ctx.Err() != nil {
		remaining = time.Nanosecond
	}
	run, err := w.client.WaitRun(context.Background(), runID, remaining)
	if err != nil {
		return err
	}
	if w.json {
		if err := json.NewEncoder(w.out).Encode(run); err != nil {
			return err
		}
	} else {
		printRunEnd(w.out, run)
	}
	return exitForRun(run)
}

// stream prints the attach event stream of runID until the run ends or ctx
// ends. Status frames print only when the session state changes.
func (w *runWatch) stream(ctx context.Context, runID string) error {
	conn, err := w.client.DialAttach(runID)
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close() // unblocks ReadMessage; the stream is over
		case <-done:
		}
	}()
	printer := &wsAttach{out: w.out, eventMode: true}
	state := ""
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil || attachEndOK(err) {
				return nil
			}
			return err
		}
		var m map[string]any
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		switch fmt.Sprint(m["type"]) {
		case "event":
			w.emit(msg, func() { printer.printEvent(m["data"]) })
		case "status":
			data, _ := m["data"].(map[string]any)
			if s := mapStr(data, "state"); s != state {
				state = s
				w.emit(msg, func() { printer.printStatus(data) })
			}
		case "ended":
			return nil
		case "error":
			return fmt.Errorf("%v", m["data"])
		}
	}
}

// followSteps prints one line for each step of a step run when its newest
// try ends, and one when it asks a person. It reads the steps of the run once and on each bus frame of
// the run, and returns when the run ends or ctx ends.
func (w *runWatch) followSteps(ctx context.Context, runID string) error {
	p := &stepPrint{out: w.out, json: w.json, runID: runID, shown: map[string]bool{}, failed: map[string]int{}}
	read := func() error {
		var body runStepsReply
		if err := w.client.GetJSON(request.BuildRunStepsPath(runID, 0), &body); err != nil {
			return err
		}
		p.lines(body.Steps)
		return nil
	}
	if err := read(); err != nil {
		return err
	}
	ended := errors.New("the run ended")
	err := w.client.StreamEvents(ctx, "/v1/stream?topics=run.step.started,run.step.ended,step.asked,run.updated,run.failed,run.skipped&follow=1",
		func(ev store.StreamEvent) error {
			if ev.Entity != "run" || ev.ID != runID {
				return nil
			}
			if stepRunEnded(ev) {
				_ = read() // the last frames and the end of the run can be one read apart
				return ended
			}
			return read()
		})
	if errors.Is(err, ended) || errors.Is(err, io.EOF) || ctx.Err() != nil {
		return nil
	}
	return err
}

// stepRunEnded reports whether a bus frame ends the run: the failure and
// the skip topics, or an update to a status that is final.
func stepRunEnded(ev store.StreamEvent) bool {
	if ev.Topic == "run.failed" || ev.Topic == "run.skipped" {
		return true
	}
	if ev.Topic != "run.updated" || len(ev.Attrs) == 0 {
		return false
	}
	var attrs struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(ev.Attrs, &attrs) == nil && runs.Status(attrs.Status) != "" && runs.Status(attrs.Status).IsTerminal()
}

// stepPrint prints the step lines of one step run. A step prints its line
// when its newest try ends; a failed try that gets another try prints a
// line of its own.
type stepPrint struct {
	out    io.Writer
	json   bool
	runID  string
	shown  map[string]bool // step id: its end line is out
	failed map[string]int  // step id: the failed try that the last line named
	asked  string          // the request that the last waiting line named
	began  bool
}

// lines prints what is new in views.
func (p *stepPrint) lines(views []runs.RunStepView) {
	if !p.began {
		p.began = true
		if !p.json {
			fmt.Fprintf(p.out, "run %s started · %d steps\n", p.runID, len(views))
		}
	}
	for _, v := range views {
		if len(v.Tries) == 0 {
			continue
		}
		for _, it := range v.Items {
			id := job.ItemStepID(v.Step, it.Item)
			// With --json, the line of the loop step holds its items.
			if p.json || p.shown[id] || it.Status == runs.StepRunning || it.Status == runs.StepPending || it.Status == runs.StepNotRun {
				continue
			}
			p.shown[id] = true
			fmt.Fprintln(p.out, itemLine(v, it))
		}
		last := v.Tries[len(v.Tries)-1]
		if v.Waiting && p.asked != v.RequestID {
			p.asked = v.RequestID
			p.emit(v, fmt.Sprintf("… %d %s %s", v.Index, v.Step, stepWaits(v)))
		}
		if last.Status == runs.StepRunning {
			continue
		}
		if last.Status == runs.StepFailed && last.RetryAt != nil {
			if p.failed[v.Step] < last.Try {
				p.failed[v.Step] = last.Try
				p.emit(v, fmt.Sprintf("✕ %d %s try %d of %d failed", v.Index, v.Step, last.Try, v.MaxTries))
			}
			continue
		}
		if !p.shown[v.Step] {
			p.shown[v.Step] = true
			p.emit(v, stepLine(v))
		}
	}
}

// stepLine is the end line of a step.
func stepLine(v runs.RunStepView) string {
	parts := []string{stepMark(v.Status), strconv.Itoa(v.Index), v.Step}
	if v.Name != "" {
		parts = append(parts, v.Name)
	}
	if d := stepDuration(v); d != "" {
		parts = append(parts, d)
	}
	if text := stepResult(v); text != "" {
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

// itemLine is the end line of an item of a loop step.
func itemLine(v runs.RunStepView, it runs.RunItemView) string {
	parts := []string{stepMark(it.Status), strconv.Itoa(v.Index), v.Step, "item", strconv.Itoa(it.Item)}
	for _, text := range []string{it.Name, formatDurationMS(float64(it.DurationMS)), itemResult(it)} {
		if text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, " ")
}

// itemResult tells the step that an item is at, or where and why it failed.
func itemResult(it runs.RunItemView) string {
	if it.AtStep == "" {
		return it.Error
	}
	return strings.TrimSuffix("at "+it.AtStep+": "+it.Error, ": ")
}

// stepWaits tells how to answer a step that waits for a person.
func stepWaits(v runs.RunStepView) string { return "waits for you: trebi request show " + v.RequestID }

// stepMark is the mark of the status of a step.
func stepMark(status runs.StepStatus) string {
	switch status {
	case runs.StepOK:
		return "✓"
	case runs.StepFailed:
		return "✕"
	case runs.StepCopied:
		return "↻"
	}
	return "–"
}

// emit writes the step as a JSON line, else the text.
func (p *stepPrint) emit(v runs.RunStepView, text string) {
	if p.json {
		_ = json.NewEncoder(p.out).Encode(v)
		return
	}
	fmt.Fprintln(p.out, text)
}

// emit writes the raw frame in JSON mode, else calls text.
func (w *runWatch) emit(raw []byte, text func()) {
	if w.json {
		fmt.Fprintln(w.out, string(raw))
		return
	}
	text()
}
