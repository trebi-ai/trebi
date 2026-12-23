package apps

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/schedule"
)

// ScheduleSpec is one entry of the schedules block: when Trebi runs a tool, or sends POST to a path of the service.
type ScheduleSpec struct {
	Name     string `json:"name"`
	When     string `json:"when"`
	Tool     string `json:"tool,omitempty"`
	Call     string `json:"call,omitempty"`
	TimeZone string `json:"timezone,omitempty"`
}

// ScheduleView is one schedule of an app as the pages and the tools read it.
type ScheduleView struct {
	Name        string `json:"name"`
	When        string `json:"when"`
	NextDueAt   string `json:"next_due_at,omitempty"`
	LastFiredAt string `json:"last_fired_at,omitempty"`
	LastResult  string `json:"last_result,omitempty"` // ok, failed, or skipped
}

// ToolResult is the end of a tool run inside the daemon. Output is the start of its stdout.
type ToolResult struct {
	ExitCode   int
	DurationMS int64
	Output     []byte
}

// appSchedules writes and reads the schedule rows of an app. *schedule.Service implements it.
type appSchedules interface {
	SetAppSchedules(ctx context.Context, workspaceID, artifactID string, specs []schedule.AppSchedule) error
	AppScheduleRows(ctx context.Context, artifactID string) ([]schedule.Row, error)
	DeleteArtifact(ctx context.Context, artifactID string) error
}

// The errors of a schedule.
var (
	ErrBadWhen = errors.New(`use "each day at HH:MM", "each monday, thursday at HH:MM", "each weekday at HH:MM", ` +
		`"each month on day N at HH:MM", "each N minutes" (5 or more), "each N hours", or a 5-field cron`)
	ErrNoSchedule   = fmt.Errorf("%w: the app has no such schedule", artifacts.ErrNotFound)
	ErrScheduleBusy = errors.New("two schedules of this app run now; try again later")
	ErrToolTimeout  = errors.New("the tool did not end in time")
	errAppHeld      = fmt.Errorf("%w: its workspace moves now", ErrAppStopped)
)

const (
	maxSchedules       = 20
	maxSchedulesPerApp = 2 // runs at one time
	minScheduleMinutes = 5
	maxToolOutput      = 1 << 20
	maxToolLine        = 64 << 10
	defaultToolTimeout = 10 * time.Minute
	scheduleCallLimit  = 5 * time.Minute
	scheduleFailures   = 3 // failures in a row that raise an Inbox item
	scheduleActor      = "schedule:"

	resultOK      = "ok"
	resultFailed  = "failed"
	resultSkipped = "skipped"
)

var (
	scheduleNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	clockRE        = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])$`)
)

// ParseWhen turns the words of a schedule into a spec for schedule.ParseSpec. Errors: ErrBadWhen.
func ParseWhen(text string) (string, error) { //nolint:gocyclo // one case for each form
	bad := fmt.Errorf("%q: %w", text, ErrBadWhen)
	f := strings.Fields(strings.ToLower(strings.ReplaceAll(text, ",", " , ")))
	if len(f) == 0 {
		return "", bad
	}
	if f[0] != "each" && f[0] != "every" {
		spec := strings.Join(strings.Fields(text), " ")
		if len(strings.Fields(spec)) != 5 || schedule.ParseSpec(spec) != nil {
			return "", bad
		}
		return spec, nil
	}
	f = f[1:]
	if len(f) == 2 {
		n, err := strconv.Atoi(f[0])
		switch unit := strings.TrimSuffix(f[1], "s"); {
		case err == nil && unit == "minute" && n >= minScheduleMinutes:
			return fmt.Sprintf("@every %dm", n), nil
		case err == nil && unit == "hour" && n >= 1:
			return fmt.Sprintf("@every %dh", n), nil
		}
		return "", bad
	}
	if len(f) < 3 || f[len(f)-2] != "at" {
		return "", bad
	}
	clock := clockRE.FindStringSubmatch(f[len(f)-1])
	if clock == nil {
		return "", bad
	}
	hour, _ := strconv.Atoi(clock[1])
	minute, _ := strconv.Atoi(clock[2])
	at := fmt.Sprintf("%d %d", minute, hour)
	switch days := f[:len(f)-2]; {
	case len(days) == 4 && slices.Equal(days[:3], []string{"month", "on", "day"}):
		if n, err := strconv.Atoi(days[3]); err == nil && n >= 1 && n <= 31 {
			return fmt.Sprintf("%s %d * *", at, n), nil
		}
	case len(days) == 1 && days[0] == "day":
		return at + " * * *", nil
	case len(days) == 1 && days[0] == "weekday":
		return at + " * * 1-5", nil
	case len(days)%2 == 1:
		var nums []string
		for i, word := range days {
			if i%2 == 1 {
				if word != "," {
					return "", bad
				}
				continue
			}
			day := slices.IndexFunc([]time.Weekday{0, 1, 2, 3, 4, 5, 6}, func(d time.Weekday) bool { return strings.ToLower(d.String()) == word })
			if day < 0 {
				return "", bad
			}
			nums = append(nums, strconv.Itoa(day))
		}
		return at + " * * " + strings.Join(nums, ","), nil
	}
	return "", bad
}

// checkSchedules checks the schedules block.
func (m Manifest) checkSchedules() []core.FieldError {
	var errs []core.FieldError
	if len(m.Schedules) > maxSchedules {
		errs = append(errs, core.FieldError{Field: "manifest.schedules", Message: fmt.Sprintf("has %d entries; the limit is %d", len(m.Schedules), maxSchedules)})
	}
	seen := map[string]bool{}
	for i, s := range m.Schedules {
		add := func(field, msg string) {
			errs = append(errs, core.FieldError{Field: fmt.Sprintf("manifest.schedules[%d].%s", i, field), Message: msg})
		}
		switch {
		case !scheduleNameRE.MatchString(s.Name):
			add("name", fmt.Sprintf("%q must start with a letter and hold at most 40 of a-z, 0-9, _ and -", s.Name))
		case seen[s.Name]:
			add("name", fmt.Sprintf("%q is the name of another schedule", s.Name))
		}
		seen[s.Name] = true
		if _, err := ParseWhen(s.When); err != nil {
			add("when", err.Error())
		}
		switch {
		case (s.Tool == "") == (s.Call == ""):
			add("tool", "give one of tool and call")
		case s.Tool != "" && !slices.ContainsFunc(m.Tools, func(t Tool) bool { return t.Name == s.Tool }):
			add("tool", fmt.Sprintf("the app has no tool %q", s.Tool))
		case s.Call != "" && !m.routed(s.Call):
			add("call", fmt.Sprintf("%q must be a path under one of service.routes", s.Call))
		}
		if _, err := time.LoadLocation(s.TimeZone); err != nil || s.TimeZone == "Local" {
			add("timezone", fmt.Sprintf("%q is not a time zone, such as Europe/Paris", s.TimeZone))
		}
	}
	return errs
}

// routed reports whether p is a clean path under a route of the service.
func (m Manifest) routed(p string) bool {
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") {
		clean += "/"
	}
	return m.Service != nil && clean == p && !strings.ContainsAny(p, "?#%") &&
		slices.ContainsFunc(m.Service.Routes, func(route string) bool { return strings.HasPrefix(p, route) })
}

// setSchedules writes the schedule rows of the installed version of an app. An install that failed keeps the rows.
func (s *Service) setSchedules(ctx context.Context, id string) {
	if s.opts.Schedules == nil {
		return
	}
	a, err := s.Get(ctx, id)
	if err == nil && installReady(a) {
		specs := make([]schedule.AppSchedule, 0, len(a.Manifest.Schedules))
		for _, sc := range a.Manifest.Schedules {
			spec, perr := ParseWhen(sc.When)
			if perr != nil {
				err = perr
				break
			}
			specs = append(specs, schedule.AppSchedule{Name: sc.Name, Spec: spec, TimeZone: sc.TimeZone})
		}
		if err == nil {
			s.closeScheduleItems(ctx, id, a.Manifest.Schedules)
			err = s.opts.Schedules.SetAppSchedules(ctx, a.Workspace, id, specs)
		}
	}
	if err != nil {
		s.log.ErrorContext(ctx, "app schedules", "artifact_id", id, "err", err)
	}
}

// closeScheduleItems closes the Inbox item of each schedule of the app that keep does not name. Call it before the rows go.
func (s *Service) closeScheduleItems(ctx context.Context, id string, keep []ScheduleSpec) {
	if s.scheduleInbox == nil {
		return
	}
	rows, err := s.opts.Schedules.AppScheduleRows(ctx, id)
	for _, row := range rows {
		if !slices.ContainsFunc(keep, func(sc ScheduleSpec) bool { return sc.Name == row.AppSchedule }) {
			err = errors.Join(err, s.scheduleInbox.ResolveSubject(ctx, scheduleSubject(id, row.AppSchedule), "the app has no such schedule"))
		}
	}
	if err != nil {
		s.log.WarnContext(ctx, "app schedule alerts", "artifact_id", id, "err", err)
	}
}

// scheduleViews gives the schedules of an app with their times and their last result.
func (s *Service) scheduleViews(ctx context.Context, a App) ([]ScheduleView, error) {
	if len(a.Manifest.Schedules) == 0 {
		return nil, nil
	}
	rows := map[string]schedule.Row{}
	if s.opts.Schedules != nil {
		list, err := s.opts.Schedules.AppScheduleRows(ctx, a.ArtifactID)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			rows[r.AppSchedule] = r
		}
	}
	out := make([]ScheduleView, 0, len(a.Manifest.Schedules))
	for _, sc := range a.Manifest.Schedules {
		v := ScheduleView{Name: sc.Name, When: sc.When, NextDueAt: rows[sc.Name].NextDueAt, LastFiredAt: rows[sc.Name].LastFiredAt}
		err := s.st.DB().QueryRowContext(ctx, `SELECT json_extract(attrs_json, '$.result') FROM app_activity
			WHERE artifact_id=? AND kind IN (?,?) AND json_extract(attrs_json, '$.schedule')=? ORDER BY at DESC, id DESC LIMIT 1`,
			a.ArtifactID, ActivityScheduleRun, ActivityScheduleSkipped, sc.Name).Scan(&v.LastResult)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// RunTool runs a tool of an app inside the daemon, with no shell, in its own process group. stdin is its input, or nil. Errors: the errors of ToolLaunch, ErrToolTimeout, and the error of the start.
func (s *Service) RunTool(ctx context.Context, id, tool string, c Caller, stdin io.Reader) (ToolResult, error) {
	launch, used, err := s.ToolLaunch(ctx, id, tool, c, "")
	if err != nil {
		return ToolResult{}, err
	}
	limit := s.opts.ToolTimeout
	if limit <= 0 {
		limit = defaultToolTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	env := append(protocol.BaseEnv(os.Environ()), "PATH="+os.Getenv("PATH"))
	for k, v := range launch.Env {
		env = append(env, k+"="+v)
	}
	out := &toolCapture{}
	cmd := procgroup.Command{Args: launch.Argv, Dir: launch.Dir, Env: env, Stdin: stdin, Stdout: out}
	started := time.Now()
	_, err = cmd.Run(runCtx, 0)
	res := ToolResult{DurationMS: time.Since(started).Milliseconds(), Output: out.kept}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return res, ctx.Err() // Trebi stops
	case runCtx.Err() != nil:
		res.ExitCode, err = -1, ErrToolTimeout
	case errors.As(err, &exit):
		res.ExitCode, err = exit.ExitCode(), nil
	case errors.Is(err, exec.ErrWaitDelay):
		err = nil // the tool ended, and a child of it holds the output
	case err != nil:
		return res, fmt.Errorf("start the tool %s: %w", tool, err)
	}
	out.line()
	secretSet := redact.New(used)
	for i, note := range out.notes {
		out.notes[i] = secretSet.String(note)
	}
	end := ToolEnd{LaunchID: launch.LaunchID, ExitCode: res.ExitCode, DurationMS: res.DurationMS, Activities: out.notes}
	return res, errors.Join(err, s.ToolEnd(context.WithoutCancel(ctx), id, tool, end))
}

// toolCapture keeps the start of the output of a tool, and the notes of its lines.
type toolCapture struct {
	kept, pending []byte
	notes         []string
}

func (t *toolCapture) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p[:min(len(p), maxToolOutput-len(t.kept))]...)
	for _, b := range p {
		switch {
		case b == '\n':
			t.line()
		case len(t.pending) <= maxToolLine:
			t.pending = append(t.pending, b)
		}
	}
	return len(p), nil
}

// line ends the pending line and keeps its note.
func (t *toolCapture) line() {
	if len(t.pending) <= maxToolLine && len(t.notes) < maxToolNotes {
		if note := NoteLine(strings.TrimSpace(string(t.pending))); note != "" {
			t.notes = append(t.notes, note)
		}
	}
	t.pending = t.pending[:0]
}

// MayUse checks that c may use the app, as for a tool. Errors: artifacts.ErrNotFound, ErrNotAllowed.
func (s *Service) MayUse(ctx context.Context, id string, c Caller) error {
	a, err := s.Get(ctx, id)
	if err == nil {
		_, err = s.actor(ctx, a, c)
	}
	return err
}

// ScheduleRunner runs the schedules of the apps: at their time, and when a person or an agent asks.
type ScheduleRunner struct {
	apps    *Service
	backend backends
	inbox   raiser

	ctx    context.Context // ends at Close; each run uses it
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	running map[string]int // runs of each app
}

// NewScheduleRunner makes the runner. backend gives the address of a service, and inbox takes the item of a schedule that fails.
func NewScheduleRunner(s *Service, backend backends, inbox raiser) *ScheduleRunner {
	r := &ScheduleRunner{apps: s, backend: backend, inbox: inbox, running: map[string]int{}}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	s.scheduleInbox = inbox
	return r
}

// Close stops each run and waits for its end.
func (r *ScheduleRunner) Close() {
	r.cancel()
	r.wg.Wait()
}

// Fire runs a schedule at its time. A schedule that cannot run now becomes a row of the activity. A missing app loses its rows.
func (r *ScheduleRunner) Fire(ctx context.Context, id, name string) {
	err := r.Run(ctx, id, name)
	if err == nil {
		return
	}
	log := r.apps.log.With("artifact_id", id, "schedule", name)
	var reason, why string
	switch {
	case errors.Is(err, ErrNoSchedule):
		return // a new version removed it
	case errors.Is(err, artifacts.ErrNotFound):
		if r.apps.opts.Schedules != nil {
			err = r.apps.opts.Schedules.DeleteArtifact(ctx, id)
			if err != nil {
				log.WarnContext(ctx, "app schedule orphan delete", "err", err)
			}
		}
		return
	case errors.Is(err, errAppHeld):
		reason, why = "held", "its workspace moves now"
	case errors.Is(err, ErrAppStopped):
		reason, why = "stopped", "a person stopped the app"
	case errors.Is(err, ErrNeedsApproval), errors.Is(err, ErrApprovalDenied):
		reason, why = "needs_approval", "the app is not allowed yet"
	case errors.Is(err, ErrScheduleBusy):
		reason, why = "busy", "busy"
	default:
		log.WarnContext(ctx, "app schedule", "err", err)
		return
	}
	if err := r.apps.RecordActivity(ctx, id, Activity{Kind: ActivityScheduleSkipped, Actor: scheduleActor + name,
		Text: fmt.Sprintf("Skipped %s: %s", name, why)}, map[string]any{"schedule": name, "reason": reason, "result": resultSkipped}); err != nil {
		log.WarnContext(ctx, "app schedule activity", "err", err)
	}
}

// Run starts a schedule now and returns before its end. Errors: artifacts.ErrNotFound, ErrNoSchedule, ErrAppStopped, ErrNeedsApproval, ErrApprovalDenied, ErrScheduleBusy, and store errors.
func (r *ScheduleRunner) Run(ctx context.Context, id, name string) error {
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(a.Manifest.Schedules, func(s ScheduleSpec) bool { return s.Name == name })
	if i < 0 {
		return ErrNoSchedule
	}
	spec := a.Manifest.Schedules[i]
	if sup := r.apps.sup; sup != nil && sup.heldWorkspace(a) {
		return errAppHeld
	}
	if a.Stopped {
		return ErrAppStopped
	}
	if ap := r.apps.approvals; ap != nil {
		if spec.Call != "" {
			err = ap.CanStart(ctx, a)
		} else {
			err = ap.Check(ctx, id, Needs{Ask: a.Manifest.Capabilities.Ask, Secrets: a.Manifest.Secrets})
		}
		if err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return ErrAppStopped
	}
	if r.running[id] >= maxSchedulesPerApp {
		return ErrScheduleBusy
	}
	r.running[id]++
	r.wg.Go(func() {
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.running[id]--
		}()
		var failure string
		if spec.Call != "" {
			failure = r.call(a, spec)
		} else {
			failure = r.tool(a, spec)
		}
		if r.ctx.Err() == nil { // a stop of Trebi is not a failure of the schedule
			r.record(a, spec, failure)
		}
	})
	return nil
}

// tool runs the tool of a schedule. It gives "" for a success, else why it failed.
func (r *ScheduleRunner) tool(a App, spec ScheduleSpec) string {
	res, err := r.apps.RunTool(r.ctx, a.ArtifactID, spec.Tool, Caller{Schedule: spec.Name}, nil)
	switch {
	case err != nil:
		return err.Error()
	case res.ExitCode != 0:
		return "the tool ended with an error"
	}
	return ""
}

// call sends POST to the path of a schedule on the service. It gives "" for a status of 2xx, else the status or the error.
func (r *ScheduleRunner) call(a App, spec ScheduleSpec) string {
	ctx, cancel := context.WithTimeout(r.ctx, scheduleCallLimit)
	defer cancel()
	if err := a.post(ctx, r.backend, spec.Call, http.Header{"X-Trebi-Schedule": {spec.Name}}, nil); err != nil {
		return err.Error()
	}
	return ""
}

// post sends POST to a path of the service of the app. A status other than 2xx is an error.
func (a App) post(ctx context.Context, backend backends, path string, header http.Header, body []byte) error {
	addr, release, err := backend.Acquire(ctx, a.ArtifactID)
	if err != nil {
		return err
	}
	defer release()
	// The service serves each route under the base path of the app, as for a request of the app address.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+appBase(a.Name)+strings.TrimPrefix(path, "/"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = header
	req.Header.Set("X-Forwarded-Prefix", appsPrefix+a.Name)
	// The app acts for itself: with no role, the service takes the call for a guest.
	req.Header.Set(roleHeader, string(audience.RoleAdmin))
	req.Header.Set(viaHeader, string(ViaLocal))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxToolOutput))
	if resp.StatusCode/100 != 2 {
		return errors.New(resp.Status)
	}
	return nil
}

// record writes the result of a run, and raises or closes the Inbox item of the schedule.
func (r *ScheduleRunner) record(a App, spec ScheduleSpec, failure string) {
	ctx, id := r.ctx, a.ArtifactID
	log := r.apps.log.With("artifact_id", id, "schedule", spec.Name)
	text, result := "Ran "+spec.Name, resultOK
	if failure != "" {
		text, result = spec.Name+" failed: "+failure, resultFailed
	}
	if err := r.apps.RecordActivity(ctx, id, Activity{Kind: ActivityScheduleRun, Actor: scheduleActor + spec.Name, Text: text},
		map[string]any{"schedule": spec.Name, "result": result}); err != nil {
		log.WarnContext(ctx, "app schedule activity", "err", err)
		return
	}
	if r.inbox == nil {
		return
	}
	subject := scheduleSubject(id, spec.Name)
	if failure == "" {
		if err := r.inbox.ResolveSubject(ctx, subject, "the schedule ran"); err != nil {
			log.WarnContext(ctx, "app schedule alert", "err", err)
		}
		return
	}
	var failed int
	if err := r.apps.st.DB().QueryRowContext(ctx, `SELECT count(*) FROM (SELECT json_extract(attrs_json, '$.result') AS result
		FROM app_activity WHERE artifact_id=? AND kind=? AND json_extract(attrs_json, '$.schedule')=? ORDER BY at DESC, id DESC LIMIT ?)
		WHERE result=?`, id, ActivityScheduleRun, spec.Name, scheduleFailures, resultFailed).Scan(&failed); err != nil {
		log.WarnContext(ctx, "app schedule failures", "err", err)
		return
	}
	// A version or a delete during the run can remove the schedule. Its item must not open again.
	now, err := r.apps.Get(ctx, id)
	if failed < scheduleFailures || err != nil || !slices.ContainsFunc(now.Manifest.Schedules, func(s ScheduleSpec) bool { return s.Name == spec.Name }) {
		return
	}
	if _, err := r.inbox.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindAppScheduleFailed, Subject: subject, WorkspaceID: a.Workspace,
		Title: fmt.Sprintf("%s: %s failed %d times", a.Manifest.Title, spec.Name, scheduleFailures),
		Body:  "The last error: " + failure}); err != nil {
		log.WarnContext(ctx, "app schedule alert", "err", err)
	}
}

func scheduleSubject(id, name string) string { return "app/" + id + "/schedule/" + name }
