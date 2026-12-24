package toolbed

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
)

// Ask is one question about a tool: a run that waits for it, or a launch.
type Ask struct {
	ID            string     `json:"id"`
	RunID         string     `json:"run_id"`
	WorkspaceID   string     `json:"workspace_id"`
	JobID         string     `json:"job_id,omitempty"`
	JobName       string     `json:"job_name"`
	Tool          string     `json:"tool"`
	Case          string     `json:"case"`
	Command       string     `json:"command,omitempty"`
	Status        string     `json:"status"`
	DeliveryState string     `json:"delivery_state"`
	InboxID       string     `json:"inbox_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	AnsweredAt    *time.Time `json:"answered_at,omitempty"`
	Revision      int64      `json:"revision"`

	claimedAt *time.Time
}

// Ask statuses.
const (
	AskOpen      = "open"
	AskAdded     = "added"
	AskReady     = "ready"
	AskDismissed = "dismissed"
)

// caseSystem is a launch ask whose tool a system manager installs with no
// root. The install worker takes it and raises no item; the wire shows it as
// needs_admin.
const caseSystem = "system"

// Delivery states of an added ask.
const (
	deliveryNone      = "none"
	deliveryClaimed   = "claimed"
	deliveryDelivered = "delivered"
)

const staleClaim = 2 * time.Minute

const askCols = `id, run_id, workspace_id, COALESCE(job_id,''), COALESCE(job_name,''), tool, ask_case, COALESCE(command,''),
	status, delivery_state, COALESCE(inbox_id,''), created_at, answered_at, claimed_at, revision`

// wire gives the ask as the API shows it.
func (a Ask) wire() Ask {
	if a.Case == caseSystem {
		a.Case = alerts.ToolAskNeedsAdmin
	}
	return a
}

// GetAsk gives one ask.
func (s *Service) GetAsk(ctx context.Context, id string) (Ask, error) {
	a, err := scanAsk(s.st.DB().QueryRowContext(ctx, `SELECT `+askCols+` FROM tool_asks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Ask{}, fmt.Errorf("%w: ask %s", ErrNotFound, id)
	}
	if err != nil {
		return Ask{}, err
	}
	return a.wire(), nil
}

// Installs wakes when a launch waits for a system install.
func (s *Service) Installs() <-chan struct{} { return s.installs }

// RunInstalls installs the tool of each open system ask, with no root. An
// install that fails turns the ask into a needs_admin question.
func (s *Service) RunInstalls(ctx context.Context) {
	open, err := s.asks(ctx, `WHERE ask_case = ? AND status = ? ORDER BY created_at`, caseSystem, AskOpen)
	if err != nil {
		s.log.Warn("tool installs", "err", err)
		return
	}
	for _, a := range open {
		if ctx.Err() != nil {
			return
		}
		ok, err := s.syncTool(ctx, a)
		if ok {
			if _, err := s.answer(ctx, a, AskReady); err != nil {
				s.log.Warn("tool install answer", "tool", a.Tool, "err", err)
			}
			continue
		}
		s.log.Warn("tool install", "tool", a.Tool, "err", err)
		a, err = s.setAsk(ctx, a.ID, AskOpen, map[string]any{"ask_case": alerts.ToolAskNeedsAdmin})
		if err == nil {
			s.raiseAsk(ctx, a, "")
		}
	}
}

// NoteMissing hears a command that a run did not find. When this machine
// has the command or Trebi can get it, it opens one ask for the run and
// raises tool_needed. A typo finds nothing, and nothing happens.
func (s *Service) NoteMissing(ctx context.Context, runID, cmd string) {
	if s.runs == nil || !s.Strict() {
		return
	}
	run, err := s.runs.Get(ctx, runID)
	if err != nil {
		s.log.Warn("tool missing", "run_id", runID, "err", err)
		return
	}
	b, err := s.openBed(ctx, "", nil, "")
	if err != nil {
		s.log.Warn("tool missing", "run_id", runID, "err", err)
		return
	}
	h, err := b.Hint(ctx, cmd)
	if err != nil || len(h.Found) == 0 && len(h.Sources) == 0 {
		return
	}
	a, created, err := s.insertAsk(ctx, Ask{RunID: runID, WorkspaceID: run.Workspace, JobID: run.JobID, JobName: run.JobName,
		Tool: cmd, Case: alerts.ToolAskUndeclared})
	if err != nil || !created {
		return
	}
	subject := alerts.ToolAskSubject + a.ID + "/" + cmd
	body := "Trebi can get " + cmd + "."
	if len(h.Found) > 0 {
		body = strings.TrimSpace(cmd+" "+h.Found[0].Version) + " is on this machine, but the workspace does not list it."
	}
	id := s.raise(ctx, alerts.RaiseOpts{Kind: alerts.KindToolNeeded, Subject: subject, RunID: runID, WorkspaceID: run.Workspace,
		JobID: run.JobID, JobName: run.JobName, Title: "This job needs " + cmd, Body: body, For: alerts.For{Agent: run.JobID}})
	if id != "" {
		_, _ = s.st.DB().ExecContext(ctx, `UPDATE tool_asks SET inbox_id = ? WHERE id = ?`, id, a.ID) //nolint:errcheck // the item link is a hint only
	}
}

// AddAsk adds the tool of an ask to the Trebi layer and to the needs of its
// workspace. A parked run then continues; a waiting launch is released.
func (s *Service) AddAsk(ctx context.Context, id string) (Ask, error) {
	a, err := s.openAsk(ctx, id)
	if err != nil {
		return Ask{}, err
	}
	if _, err := s.Add(ctx, AddOpts{Name: a.Tool, WorkspaceID: a.WorkspaceID}); err != nil {
		if errors.Is(err, ErrLayerOff) {
			s.raise(ctx, alerts.RaiseOpts{Kind: alerts.KindToolNeeded, Subject: alerts.ToolAskSubject + a.ID + "/" + a.Tool,
				RunID: a.RunID, WorkspaceID: a.WorkspaceID, JobID: a.JobID, JobName: a.JobName, For: alerts.For{Agent: a.JobID},
				Hint:    "Add " + a.Tool + " to your own tools, then choose Check again.",
				Actions: alerts.ToolAskActions(alerts.ToolAskSubject+a.ID+"/"+a.Tool, alerts.ToolAskNeedsAdmin)})
		}
		return Ask{}, err
	}
	if a.Case != alerts.ToolAskUndeclared {
		return s.answer(ctx, a, AskReady)
	}
	out, err := s.answer(ctx, a, AskAdded)
	if err != nil {
		return Ask{}, err
	}
	s.wakeRun(ctx, a.RunID)
	return out, nil
}

// CheckAsk gets the tool again, after a person installed it.
func (s *Service) CheckAsk(ctx context.Context, id string) (Ask, error) {
	a, err := s.openAsk(ctx, id)
	if err != nil {
		return Ask{}, err
	}
	ok, err := s.syncTool(ctx, a)
	if !ok {
		if err != nil {
			s.log.Info("tool check", "tool", a.Tool, "err", err)
		}
		return a.wire(), nil
	}
	status := AskReady
	if a.Case == alerts.ToolAskUndeclared {
		status = AskAdded
	}
	out, err := s.answer(ctx, a, status)
	if err != nil {
		return Ask{}, err
	}
	if status == AskAdded {
		s.wakeRun(ctx, a.RunID)
	}
	return out, nil
}

// DismissAsk closes an ask with "Not now". A parked run completes; the
// queue drops a waiting launch.
func (s *Service) DismissAsk(ctx context.Context, id string) (Ask, error) {
	a, err := s.openAsk(ctx, id)
	if err != nil {
		return Ask{}, err
	}
	out, err := s.answer(ctx, a, AskDismissed)
	if err != nil {
		return Ask{}, err
	}
	if a.Case == alerts.ToolAskUndeclared && s.runs != nil {
		if err := s.runs.Unpark(ctx, a.RunID, runs.EndToolDeclined); err != nil && !errors.Is(err, runs.ErrNotParked) {
			s.log.Warn("tool dismiss unpark", "run_id", a.RunID, "err", err)
		}
	}
	return out, nil
}

// Released tells the queue what to do with a launch of the job that waits
// for a tool: release when no ask of the job is open, drop when the last
// answer was "Not now".
func (s *Service) Released(ctx context.Context, workspaceID, jobID string) (release, drop bool) {
	all, err := s.asks(ctx, `WHERE workspace_id = ? AND COALESCE(job_id,'') = ? AND ask_case <> ?
		ORDER BY created_at DESC, id DESC`, workspaceID, jobID, alerts.ToolAskUndeclared)
	if err != nil {
		s.log.Warn("tool released", "job_id", jobID, "err", err)
		return false, false
	}
	if slices.ContainsFunc(all, func(a Ask) bool { return a.Status == AskOpen }) {
		return false, false
	}
	if len(all) > 0 && all[0].Status == AskDismissed {
		return false, true
	}
	return true, false
}

func (s *Service) asks(ctx context.Context, where string, args ...any) ([]Ask, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT `+askCols+` FROM tool_asks `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ask
	for rows.Next() {
		a, err := scanAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) fmtNow() string { return s.now().UTC().Format(time.RFC3339Nano) }

// insertAsk stores a new open ask. A second ask for the same run and tool
// gives the open one.
func (s *Service) insertAsk(ctx context.Context, a Ask) (Ask, bool, error) {
	if open, err := s.asks(ctx, `WHERE run_id = ? AND tool = ? AND status = ?`, a.RunID, a.Tool, AskOpen); err != nil || len(open) > 0 {
		if err != nil {
			return Ask{}, false, err
		}
		return open[0], false, nil
	}
	a.ID, a.Status, a.DeliveryState, a.Revision = "tas_"+ulid.Make().String(), AskOpen, deliveryNone, 1
	a.CreatedAt = s.now().UTC()
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tool_asks (id, run_id, workspace_id, job_id, job_name, tool, ask_case, command,
			status, delivery_state, revision, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,1,?)`,
			a.ID, a.RunID, a.WorkspaceID, store.NullStr(a.JobID), store.NullStr(a.JobName), a.Tool, a.Case,
			store.NullStr(a.Command), a.Status, a.DeliveryState, a.CreatedAt.Format(time.RFC3339Nano))
		return err
	}, store.BusEvent{Topic: "tool_ask.created", Entity: "tool_ask", EntityID: a.ID, Action: "created", Revision: 1})
	if err != nil {
		return Ask{}, false, err
	}
	return a, true, nil
}

// setAsk changes the status, case, or inbox item of an ask. from limits the
// change to an ask in that status; empty accepts any.
func (s *Service) setAsk(ctx context.Context, id, from string, set map[string]any) (Ask, error) {
	cols := make([]string, 0, len(set))
	args := make([]any, 0, len(set)+2)
	for _, k := range []string{"status", "ask_case", "command", "inbox_id", "delivery_state", "claimed_at", "answered_at"} {
		if v, ok := set[k]; ok {
			cols = append(cols, k+" = ?")
			args = append(args, v)
		}
	}
	q := `UPDATE tool_asks SET ` + strings.Join(cols, ", ") + `, revision = revision + 1 WHERE id = ?`
	args = append(args, id)
	if from != "" {
		q += ` AND status = ?`
		args = append(args, from)
	}
	var rev int64
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrAskClosed
		}
		return tx.QueryRowContext(ctx, `SELECT revision FROM tool_asks WHERE id = ?`, id).Scan(&rev)
	}, store.BusEvent{Topic: "tool_ask.updated", Entity: "tool_ask", EntityID: id, Action: "updated"})
	if err != nil {
		return Ask{}, err
	}
	return s.GetAsk(ctx, id)
}

// launchAsk opens the ask of a tool that stops a launch: one per job and
// tool while it is open. A system install goes to the worker with no item.
func (s *Service) launchAsk(ctx context.Context, n runs.ToolNeeds, st atb.Step) runs.MissingTool {
	askCase := alerts.ToolAskNoSource
	switch st.Action {
	case atb.ActionNeedsRoot:
		askCase = alerts.ToolAskNeedsAdmin
	case atb.ActionSystem:
		askCase = caseSystem
	}
	cmd := strings.Join(st.Argv, " ")
	mt := runs.MissingTool{Name: st.Tool, Case: askCase, Command: cmd}
	if askCase == caseSystem {
		mt.Case = alerts.ToolAskNeedsAdmin
	}
	open, err := s.asks(ctx, `WHERE workspace_id = ? AND COALESCE(job_id,'') = ? AND tool = ? AND status = ?`,
		n.WorkspaceID, n.JobID, st.Tool, AskOpen)
	if err != nil {
		s.log.Warn("tool ask", "tool", st.Tool, "err", err)
		return mt
	}
	if len(open) > 0 {
		if askCase == caseSystem {
			s.wakeInstalls()
		}
		return mt
	}
	a, _, err := s.insertAsk(ctx, Ask{RunID: n.RunID, WorkspaceID: n.WorkspaceID, JobID: n.JobID, JobName: n.JobName,
		Tool: st.Tool, Case: askCase, Command: cmd})
	if err != nil {
		s.log.Warn("tool ask", "tool", st.Tool, "err", err)
		return mt
	}
	if askCase == caseSystem {
		s.wakeInstalls()
		return mt
	}
	s.raiseAsk(ctx, a, st.Version)
	return mt
}

// raiseAsk raises the tool_needed item of an ask and keeps its id.
func (s *Service) raiseAsk(ctx context.Context, a Ask, version string) {
	subject := alerts.ToolAskSubject + a.ID + "/" + a.Tool
	o := alerts.RaiseOpts{Kind: alerts.KindToolNeeded, Subject: subject, RunID: a.RunID, WorkspaceID: a.WorkspaceID,
		JobID: a.JobID, JobName: a.JobName, Title: "This job needs " + a.Tool, For: alerts.For{Agent: a.JobID},
		Actions: alerts.ToolAskActions(subject, a.wire().Case)}
	tool := strings.TrimSpace(a.Tool + " " + version)
	switch a.wire().Case {
	case alerts.ToolAskNeedsAdmin:
		o.Body = "Trebi cannot install " + tool + " without admin rights. The step is: " + a.Command
		o.Hint = "Ask the person who looks after this machine to run this step. Then choose Check again."
	case alerts.ToolAskNoSource:
		o.Body = "Trebi cannot find a download of " + tool + " for this machine."
	}
	id := s.raise(ctx, o)
	if id == "" {
		return
	}
	if _, err := s.st.DB().ExecContext(ctx, `UPDATE tool_asks SET inbox_id = ? WHERE id = ?`, id, a.ID); err != nil {
		s.log.Warn("tool ask item", "ask_id", a.ID, "err", err)
	}
}

func (s *Service) wakeInstalls() {
	select {
	case s.installs <- struct{}{}:
	default:
	}
}

// syncTool gets the tool of an ask with the needs of its workspace. It gives
// true when the tool is on this machine now.
func (s *Service) syncTool(ctx context.Context, a Ask) (bool, error) {
	defer s.views.clear()
	var needs []string
	if f, err := s.needsFile(ctx, a.WorkspaceID); err == nil {
		needs = nonEmpty(f)
	}
	b, err := s.openBed(ctx, "", needs, "")
	if err != nil {
		return false, err
	}
	rep, err := b.Sync(ctx, atb.SyncOptions{NoPlace: true, Tools: []string{a.Tool}})
	if err != nil {
		return false, err
	}
	for _, r := range rep.Results {
		if r.Step.Tool != a.Tool {
			continue
		}
		if r.Err != nil {
			return false, r.Err
		}
		switch r.Step.Action {
		case atb.ActionNeedsRoot, atb.ActionNoSource:
			return false, fmt.Errorf("%s: %s", a.Tool, r.Step.Action)
		}
		return true, nil
	}
	return false, fmt.Errorf("%w: %s", ErrNotFound, a.Tool)
}

// answer closes an ask with status and resolves its item.
func (s *Service) answer(ctx context.Context, a Ask, status string) (Ask, error) {
	set := map[string]any{"status": status, "answered_at": s.fmtNow()}
	out, err := s.setAsk(ctx, a.ID, AskOpen, set)
	if err != nil {
		return Ask{}, err
	}
	s.resolve(ctx, alerts.ToolAskSubject+a.ID+"/"+a.Tool, status)
	return out, nil
}

// openAsk gives an ask that is still open.
func (s *Service) openAsk(ctx context.Context, id string) (Ask, error) {
	a, err := scanAsk(s.st.DB().QueryRowContext(ctx, `SELECT `+askCols+` FROM tool_asks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Ask{}, fmt.Errorf("%w: ask %s", ErrNotFound, id)
	}
	if err != nil {
		return Ask{}, err
	}
	if a.Status != AskOpen {
		return Ask{}, fmt.Errorf("%w: %s is %s", ErrAskClosed, id, a.Status)
	}
	return a, nil
}

func (s *Service) wakeRun(ctx context.Context, runID string) {
	if s.runs == nil {
		return
	}
	if _, err := s.runs.Deliver(ctx, runID); err != nil {
		s.log.Warn("tool ask wake", "run_id", runID, "err", err)
	}
}

// Gate is the park gate of the tool asks: a run that waits for a tool parks,
// and continues when the tool is added.
type Gate struct{ svc *Service }

func NewGate(svc *Service) *Gate { return &Gate{svc: svc} }

var _ runs.ParkGate = (*Gate)(nil)

func scanAsk(sc interface{ Scan(...any) error }) (Ask, error) {
	var a Ask
	var created string
	var answered, claimed sql.NullString
	if err := sc.Scan(&a.ID, &a.RunID, &a.WorkspaceID, &a.JobID, &a.JobName, &a.Tool, &a.Case, &a.Command,
		&a.Status, &a.DeliveryState, &a.InboxID, &created, &answered, &claimed, &a.Revision); err != nil {
		return Ask{}, err
	}
	a.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if t, err := time.Parse(time.RFC3339Nano, answered.String); answered.Valid && err == nil {
		a.AnsweredAt = &t
	}
	if t, err := time.Parse(time.RFC3339Nano, claimed.String); claimed.Valid && err == nil {
		a.claimedAt = &t
	}
	return a, nil
}

func (g *Gate) Name() string { return runs.GateTool }

func (g *Gate) Open(ctx context.Context, runID string) (waiting, ready bool, err error) {
	var w, r int
	err = g.svc.st.DB().QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN status = ? AND delivery_state = ? THEN 1 ELSE 0 END),0)
		FROM tool_asks WHERE run_id = ? AND ask_case = ?`,
		AskOpen, AskAdded, deliveryNone, runID, alerts.ToolAskUndeclared).Scan(&w, &r)
	return w > 0, r > 0, err
}

func (g *Gate) RunEnded(context.Context, string, runs.Status) {}

func (g *Gate) Claim(ctx context.Context, runID string) ([]runs.ParkDelivery, error) {
	s := g.svc
	res, err := s.st.DB().ExecContext(ctx, `UPDATE tool_asks SET delivery_state = ?, claimed_at = ?
		WHERE run_id = ? AND status = ? AND delivery_state = ?
		AND NOT EXISTS (SELECT 1 FROM tool_asks p WHERE p.run_id = ? AND p.status = ? AND p.ask_case = ?)`,
		deliveryClaimed, s.fmtNow(), runID, AskAdded, deliveryNone, runID, AskOpen, alerts.ToolAskUndeclared)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	claimed, err := s.asks(ctx, `WHERE run_id = ? AND delivery_state = ? ORDER BY created_at, id`, runID, deliveryClaimed)
	if err != nil || len(claimed) == 0 {
		return nil, err
	}
	d := runs.ParkDelivery{Gate: runs.GateTool, At: claimed[0].CreatedAt, Reason: runs.ReasonResume}
	var names []string
	for _, a := range claimed {
		d.IDs = append(d.IDs, a.ID)
		names = append(names, a.Tool)
	}
	verb := "is"
	if len(names) > 1 {
		verb = "are"
	}
	d.Prompt = strings.Join(names, ", ") + " " + verb + " now on this machine. Continue the task."
	return []runs.ParkDelivery{d}, nil
}

func (g *Gate) Settle(ctx context.Context, _ string, ds []runs.ParkDelivery, res runs.ResumeResult) error {
	state := deliveryDelivered
	if res.Err != nil {
		state = deliveryNone
	}
	for _, d := range ds {
		for _, id := range d.IDs {
			if _, err := g.svc.st.DB().ExecContext(ctx, `UPDATE tool_asks SET delivery_state = ?, claimed_at = NULL
				WHERE id = ? AND delivery_state = ?`, state, id, deliveryClaimed); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Gate) Stale(ctx context.Context) ([]string, error) {
	s := g.svc
	claimed, err := s.asks(ctx, `WHERE delivery_state = ?`, deliveryClaimed)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().Add(-staleClaim)
	for _, a := range claimed {
		if a.claimedAt != nil && a.claimedAt.After(cutoff) {
			continue
		}
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE tool_asks SET delivery_state = ?, claimed_at = NULL
			WHERE id = ? AND delivery_state = ?`, deliveryNone, a.ID, deliveryClaimed); err != nil {
			return nil, err
		}
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT DISTINCT run_id FROM tool_asks WHERE status = ? AND delivery_state = ?`,
		AskAdded, deliveryNone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// StrictHint is the prompt text of a run with a strict PATH.
const StrictHint = "Trebi gives you only the tools of this workspace. When a command is not found, do not install it and do not look for another copy. Name the tool that you need and end your turn. Trebi asks the user and continues this run."

// PromptHint tells a fresh run what to do when a command is not found.
func (g *Gate) PromptHint(context.Context, runs.LaunchOpts) string {
	if !g.svc.Strict() {
		return ""
	}
	return StrictHint
}
