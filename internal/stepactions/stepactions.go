// Package stepactions does the actions of connections for the steps of a job.
package stepactions

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// maxOutput is the largest output of an action, as for a command step.
const maxOutput = 1 << 20

// Texts of a failed action (D6: plain words).
const (
	textPlan     = "The action needs an approval, and an approval needs Trebi Pro."
	textTimeout  = "The action did not end in its time limit."
	textLost     = "The connection ended before the action gave a result."
	textTooLong  = "The inputs are too long for an approval."
	textUnknown  = " Look at %s before you retry: the action can be done."
	textSendTime = "The message did not go out in the time limit."
	textSending  = " It can still go out."
	textCanceled = "A person canceled the message."
	textNoAgent  = "The job %s has no agent. Move it to an agent to send a message."
)

// Options are the services that the actions use.
type Options struct {
	Runs       *runs.Service
	Connectors *connectors.Service
	Operations *connectors.Operations
	Channels   *channels.Service
	Email      *email.Service
	Outbox     *outbox.Service
	Alerts     *alerts.Service
	Files      *files.Service
	Workspaces *workspaces.Service
	State      *state.Store
	Emit       func(context.Context, store.BusEvent) // sends a bus event
}

// Service does the actions of steps.
type Service struct {
	Options
	log *slog.Logger
}

var _ runs.StepActions = (*Service)(nil)

// sendResult is the output of a send. MessageID is empty when Trebi does not
// know it.
type sendResult struct {
	Sent      bool   `json:"sent"`
	Held      bool   `json:"held"`
	OutboxID  string `json:"outbox_id"`
	MessageID string `json:"message_id,omitempty"`
	InboxID   string `json:"inbox_id,omitempty"`
}

// New builds the service.
func New(o Options) *Service {
	return &Service{Options: o, log: slog.Default().With("source", "step_actions")}
}

// RunAction does the action of one try and gives its output.
func (s *Service) RunAction(ctx context.Context, c runs.ActionCall) (runs.ActionResult, error) {
	a, err := s.action(c)
	if err != nil {
		return runs.ActionResult{}, final(err)
	}
	limit, cancel := context.WithTimeout(ctx, c.Step.ActionLimit())
	defer cancel()
	switch {
	case a.ID == job.RecordsConnector:
		return s.records(limit, c, a)
	case a.ID == job.NotifyConnector:
		return s.notice(limit, c, a)
	case a.Builtin:
		return s.send(ctx, limit, c, a)
	}
	return s.call(limit, c, a)
}

// CanRepeat reports whether a second call of the action does no harm. A tool
// that Trebi does not know after a restart asks its server.
func (s *Service) CanRepeat(ctx context.Context, c runs.ActionCall) bool {
	a, err := s.action(c)
	if err == nil && a.Tool && !a.CanRepeat() {
		if _, err := s.Operations.List(ctx, c.Run.Workspace, a.ID, true); err != nil {
			return false
		}
		a, err = s.action(c)
	}
	return err == nil && a.CanRepeat()
}

// StopAction cancels the message of a stopped step. A message that waits for
// a person stays.
func (s *Service) StopAction(ctx context.Context, c runs.ActionCall) {
	row, err := s.Outbox.ByKey(ctx, sendKey(c))
	if err == nil && row.Status == outbox.StatusPending && row.HoldReason != outbox.HoldNotInContacts {
		_, err = s.Outbox.Cancel(ctx, row.ID)
	}
	if err != nil && !errors.Is(err, outbox.ErrNotFound) && !errors.Is(err, outbox.ErrConflict) {
		s.log.WarnContext(ctx, "cancel the message of a step", "run_id", c.Run.ID, "step", c.Step.ID, "err", err)
	}
}

func (s *Service) action(c runs.ActionCall) (connectors.StepAction, error) {
	return s.Connectors.StepAction(c.Run.Workspace, c.Step.Connection, c.Step.Action)
}

// call runs an operation of the manifest or an MCP tool.
func (s *Service) call(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (runs.ActionResult, error) {
	who := caller(c.Run)
	opts := connectors.CallOpts{
		Workspace: c.Run.Workspace, Connection: a.ID, Operation: a.Op.Name, Input: c.Input,
		RunID: c.Run.ID, Agent: true, Caller: &who, MaxOutput: maxOutput, StepRequestID: c.RequestID, Item: c.Item,
	}
	do := s.Operations.CallTool
	if !a.Tool {
		do, opts.Input = s.Operations.Call, a.Op.TextFields(c.Input)
	}
	res, err := do(ctx, opts)
	if err != nil {
		if known, kerr := s.action(c); kerr == nil {
			a = known // the call can be the first answer of the server
		}
		return s.callEnd(ctx, c, a, err)
	}
	out, err := output(res)
	if err != nil {
		return runs.ActionResult{}, final(err)
	}
	return runs.ActionResult{Output: out}, nil
}

// callEnd maps the error of an operation call to the end of the try.
func (s *Service) callEnd(ctx context.Context, c runs.ActionCall, a connectors.StepAction, err error) (runs.ActionResult, error) {
	var (
		ask     *connectors.ApprovalError
		held    *connectors.HeldError
		refused *connectors.RecipientError
		failed  *connectors.CallError
	)
	switch {
	case errors.Is(err, requests.ErrStepRun), errors.As(err, &ask):
		return runs.ActionResult{NeedsApproval: true}, nil
	case errors.Is(err, connectors.ErrNoApproval):
		return runs.ActionResult{}, nil
	case errors.As(err, &held):
		return s.held(ctx, held.OutboxID, held.InboxID), nil
	case errors.As(err, &refused):
		return runs.ActionResult{}, s.refuse(ctx, refused, true)
	case errors.Is(err, connectors.ErrNotSent):
		return runs.ActionResult{}, &runs.ActionError{Text: err.Error(), TimedOut: ctx.Err() != nil}
	case errors.Is(err, connectors.ErrApprovalTooLong):
		return runs.ActionResult{}, &runs.ActionError{Text: textTooLong, Final: true}
	case errors.Is(err, requests.ErrPlan):
		return runs.ActionResult{}, &runs.ActionError{Text: textPlan, Final: true}
	case errors.As(err, &failed) && failed.LoginNeeded():
		return runs.ActionResult{}, &runs.ActionError{Text: failed.Stderr, Login: true, Final: true}
	case errors.As(err, &failed) && failed.ExitCode >= 0 && !failed.TimedOut && !failed.EndUnknown():
		return runs.ActionResult{}, &runs.ActionError{Text: failed.Stderr, ExitCode: &failed.ExitCode}
	case errors.As(err, &failed), ctx.Err() != nil:
		out := &runs.ActionError{Text: textTimeout, TimedOut: true, Final: !a.CanRepeat()}
		switch {
		case failed != nil && failed.EndUnknown():
			out.Text, out.ExitCode, out.TimedOut = strings.TrimSuffix(failed.Stderr, ".")+".", &failed.ExitCode, false
		case a.Tool && ctx.Err() == nil:
			out.Text, out.TimedOut = textLost, false
		}
		if out.Final {
			out.Text += fmt.Sprintf(textUnknown, a.Title)
		}
		return runs.ActionResult{}, out
	case errors.Is(err, connectors.ErrConnectorNotKit):
		return runs.ActionResult{}, notKit(a, err)
	}
	return runs.ActionResult{}, &runs.ActionError{Text: err.Error(), Final: refusedCall(err) || !a.CanRepeat()}
}

// notice notifies the people of the job one time in a run. A repeat of the step
// finds the item and sends nothing.
func (s *Service) notice(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (runs.ActionResult, error) {
	in, err := a.Op.Normalize(a.Op.TextFields(c.Input))
	if err != nil {
		return runs.ActionResult{}, final(err)
	}
	key := "step:" + c.Run.ID + ":" + c.Step.ID
	ids, err := s.Alerts.NoticeOf(ctx, c.Run.ID, key)
	if err == nil && len(ids) == 0 {
		n := alerts.Notice{Workspace: c.Run.Workspace, Agent: job.OwnerOf(c.Run.JobName), JobID: c.Run.JobID, RunID: c.Run.ID, Key: key}
		n.Title, _ = in["title"].(string)
		n.Text, _ = in["text"].(string)
		n.Urgent, _ = in["urgent"].(bool)
		var res alerts.NoticeResult
		res, err = s.Alerts.Notify(ctx, n)
		ids = res.IDs
	}
	switch {
	case errors.Is(err, alerts.ErrInvalid):
		return runs.ActionResult{}, final(err)
	case err != nil:
		return runs.ActionResult{}, failure(err)
	}
	out, err := json.Marshal(map[string]any{"sent": true, "ids": ids})
	return runs.ActionResult{Output: out}, err
}

// send sends one message, or goes on with the stored message of the step.
// The attempts run in ctx, because an attempt that stops in the middle is
// unsafe to repeat; limit ends the wait only.
func (s *Service) send(ctx, limit context.Context, c runs.ActionCall, a connectors.StepAction) (runs.ActionResult, error) {
	if job.OwnerOf(c.Run.JobName) == "" {
		return runs.ActionResult{}, &runs.ActionError{Text: fmt.Sprintf(textNoAgent, c.Run.JobName), Final: true}
	}
	if !s.Runs.RunAccess(ctx, c.Run.ID).InKit(a.ID, a.Slug) {
		return runs.ActionResult{}, notKit(a, &connectors.NotKitError{ID: a.ID, Slug: a.Slug, Title: a.Title})
	}
	var out sendResult
	row, err := s.Outbox.ByKey(ctx, sendKey(c))
	switch {
	case errors.Is(err, outbox.ErrNotFound):
		if a.ID == job.EmailConnector {
			out, err = s.sendEmail(ctx, c, a)
		} else {
			out, err = s.sendChannel(ctx, c, a)
		}
	case err == nil:
		out.OutboxID, err = row.ID, s.sendAgain(ctx, c, row)
	}
	if err != nil {
		return runs.ActionResult{}, failure(err)
	}
	row, err = s.Outbox.Wait(limit, out.OutboxID)
	if err != nil && ctx.Err() == nil && limit.Err() != nil {
		row, err = s.overTime(ctx, out.OutboxID)
	}
	if err != nil {
		return runs.ActionResult{}, failure(err)
	}
	return s.sendEnd(ctx, a, row, out)
}

// sendChannel makes the first send of the step to a room or a person.
func (s *Service) sendChannel(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (sendResult, error) {
	in, list, err := s.sendInput(ctx, c, a)
	if err != nil {
		return sendResult{}, err
	}
	who := caller(c.Run)
	text := func(k string) string { v, _ := in[k].(string); return v }
	opts := channels.SendOpts{
		WorkspaceID: c.Run.Workspace, Connection: a.ID, Room: text("to"), Person: text("person"), Text: text("text"),
		Format: text("format"), RunID: c.Run.ID, Key: stepKey(c), Caller: &who,
	}
	for _, f := range list {
		opts.Attachments = append(opts.Attachments, channels.File{Name: f.Name, Content: f.Content})
	}
	res, err := s.Channels.Send(ctx, opts)
	var refused *connectors.RecipientError
	switch {
	case errors.As(err, &refused):
		return sendResult{}, s.refuse(ctx, refused, true)
	case errors.Is(err, channels.ErrInvalid), errors.Is(err, channels.ErrFeature), errors.Is(err, channels.ErrNotChannel):
		return sendResult{}, final(err)
	case err != nil:
		return sendResult{}, err
	}
	out := sendResult{OutboxID: res.OutboxID, InboxID: res.InboxID}
	if len(res.MessageIDs) > 0 {
		out.MessageID = res.MessageIDs[0]
	}
	return out, nil
}

// sendEmail makes the first send of the step as an email.
func (s *Service) sendEmail(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (sendResult, error) {
	in, list, err := s.sendInput(ctx, c, a)
	if err != nil {
		return sendResult{}, err
	}
	ws, err := s.Workspaces.Get(ctx, c.Run.Workspace)
	if err != nil {
		return sendResult{}, err
	}
	if s.Email.Configured() {
		if _, err := s.Email.EnsureAddress(ctx, ws.ID, ws.Handle); err != nil {
			return sendResult{}, err
		}
	}
	opts := email.SendOpts{
		WorkspaceID: ws.ID, Agent: job.OwnerOf(c.Run.JobName), RunID: c.Run.ID, DedupeKey: sendKey(c),
		By: email.Sender{Kind: email.SenderJob, Name: c.Run.JobName}, Attachments: list,
	}
	opts.Subject, _ = in["subject"].(string)
	opts.Text, _ = in["text"].(string)
	var targets []contacts.Target
	for _, addr := range texts(in["to"]) {
		opts.To, targets = append(opts.To, addr), append(targets, contacts.Email(addr))
	}
	if len(targets) == 0 {
		return sendResult{}, final(errors.New("to has no address"))
	}
	who := caller(c.Run)
	policy, v, err := s.Workspaces.CheckSend(ctx, ws, who.Sender, targets)
	if err != nil {
		return sendResult{}, err
	}
	switch v.Decision {
	case contacts.DecisionRefuse:
		return sendResult{}, s.refuse(ctx, &connectors.RecipientError{WorkspaceID: ws.ID, Caller: who, Policy: policy, Outside: v.Outside}, false)
	case contacts.DecisionHold:
		opts.Hold, opts.HoldAgent = outbox.HoldNotInContacts, policy.Agent
	}
	opts.FromName = s.Workspaces.MailName(ctx, ws, opts.Agent)
	queued, err := s.Email.Send(ctx, opts)
	switch {
	case errors.Is(err, email.ErrContent), errors.Is(err, email.ErrNotConfigured):
		return sendResult{}, final(err)
	case err != nil:
		return sendResult{}, err
	}
	out := sendResult{OutboxID: queued.OutboxID, MessageID: queued.MessageID}
	if opts.Hold == "" {
		_, err = s.Outbox.SendNow(ctx, queued.OutboxID)
		return out, err
	}
	row, err := s.Outbox.Get(ctx, queued.OutboxID)
	if err != nil {
		return out, err
	}
	if out.InboxID, err = s.Alerts.RaiseSendHeld(ctx, connectors.NewHeldSend(row, c.Run.JobName, v.Outside, connectors.ChannelInfo{})); err != nil {
		s.log.WarnContext(ctx, "email send held", "outbox_id", row.ID, "err", err)
	}
	return out, nil
}

// sendInput checks the inputs of a send and reads its files.
func (s *Service) sendInput(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (map[string]any, []email.SendAttachment, error) {
	in, err := a.Op.Normalize(a.Op.TextFields(c.Input))
	if err != nil {
		return nil, nil, final(err)
	}
	paths := texts(in["attachments"])
	if len(paths) > email.MaxAttachments {
		return nil, nil, final(fmt.Errorf("at most %d files", email.MaxAttachments))
	}
	if len(paths) == 0 {
		return in, nil, nil
	}
	ws, err := s.Workspaces.Get(ctx, c.Run.Workspace)
	if err != nil {
		return nil, nil, err
	}
	list := make([]email.SendAttachment, 0, len(paths))
	for _, p := range paths {
		b, info, err := s.Files.Read(ctx, ws.Path, p)
		if err != nil {
			return nil, nil, final(fmt.Errorf("workspace file %s: %w", p, err))
		}
		list = append(list, email.SendAttachment{Name: path.Base(info.Path), Content: b})
	}
	return in, list, nil
}

// sendAgain goes on with the stored message of the step. It never makes a
// second one.
func (s *Service) sendAgain(ctx context.Context, c runs.ActionCall, row outbox.Row) error {
	switch {
	case row.Status == outbox.StatusFailed, row.Status == outbox.StatusCanceled && c.AfterTimeout:
		if _, err := s.Outbox.Retry(ctx, row.ID); err != nil {
			if errors.Is(err, outbox.ErrHeld) {
				return nil // a person decided on this message
			}
			return err
		}
	case row.Status != outbox.StatusPending, row.HoldReason != "":
		return nil
	}
	_, err := s.Outbox.SendNow(ctx, row.ID)
	return err
}

// overTime cancels a message at the time limit, so that it does not go out
// after the step. It gives the row when the message has its end already.
func (s *Service) overTime(ctx context.Context, id string) (outbox.Row, error) {
	out := &runs.ActionError{Text: textSendTime, TimedOut: true}
	for {
		_, err := s.Outbox.Cancel(ctx, id)
		if err == nil {
			return outbox.Row{}, out
		}
		if !errors.Is(err, outbox.ErrConflict) {
			return outbox.Row{}, err
		}
		row, err := s.Outbox.Get(ctx, id)
		switch {
		case err == nil && row.Status == outbox.StatusPending:
			continue // the attempt ended between the two calls
		case err == nil && row.Status == outbox.StatusSending:
			out.Text += textSending
			return outbox.Row{}, out
		}
		return row, err
	}
}

// sendEnd maps the row of a message to the end of the try.
func (s *Service) sendEnd(ctx context.Context, a connectors.StepAction, row outbox.Row, out sendResult) (runs.ActionResult, error) {
	switch {
	case row.HoldReason == outbox.HoldAuthRequired:
		if _, err := s.Outbox.Cancel(ctx, row.ID); err != nil && !errors.Is(err, outbox.ErrConflict) {
			return runs.ActionResult{}, failure(err)
		}
		return runs.ActionResult{}, final(fmt.Errorf("%s needs a login", a.Title))
	case row.Status == outbox.StatusPending: // held for a person
		return s.held(ctx, row.ID, out.InboxID), nil
	case row.Status == outbox.StatusFailed:
		return runs.ActionResult{}, failure(errors.New(cmp.Or(row.ErrorMessage, "the message did not go out")))
	case row.Status == outbox.StatusCanceled:
		return runs.ActionResult{}, &runs.ActionError{Text: textCanceled, Final: true}
	}
	if out.Sent = true; out.MessageID == "" && row.EmailRowID != "" {
		if m, err := s.Email.GetMessage(ctx, row.EmailRowID); err == nil {
			out.MessageID = m.MessageID
		}
	}
	out.InboxID = ""
	return runs.ActionResult{Output: out.json()}, nil
}

// held is the result of a message that waits for a person.
func (s *Service) held(ctx context.Context, outboxID, inboxID string) runs.ActionResult {
	if inboxID == "" {
		inboxID = s.Alerts.HeldItem(ctx, outboxID)
	}
	out := sendResult{Held: true, OutboxID: outboxID, InboxID: inboxID}
	return runs.ActionResult{Output: out.json(), HeldID: cmp.Or(inboxID, outboxID)}
}

// refuse opens the inbox item of a refused recipient and gives the error.
func (s *Service) refuse(ctx context.Context, e *connectors.RecipientError, channel bool) error {
	s.Alerts.RaiseRecipientRefused(ctx, alerts.RecipientRefused{
		WorkspaceID: e.WorkspaceID, RunID: e.Caller.RunID, Sender: e.Caller.Sender, Outside: e.Outside,
		Channel: channel, HeldThread: e.Held && e.Thread,
	})
	return final(e)
}

func (r sendResult) json() []byte {
	b, _ := json.Marshal(r) // plain values always encode
	return b
}

// output is the output of a call as one JSON object. A list becomes its items
// with its text and their number. Another output becomes its text with the
// number of its rows or lines.
func output(res connectors.CallResult) ([]byte, error) {
	text, count := res.Text, 0
	switch {
	case res.Rows != nil:
		var b bytes.Buffer
		w := csv.NewWriter(&b)
		if err := w.WriteAll(append([][]string{res.Rows.Columns}, res.Rows.Values...)); err != nil {
			return nil, err
		}
		text, count = b.String(), len(res.Rows.Values)
	case len(res.Output) > 0 && res.Output[0] == '{':
		return res.Output, nil
	case len(res.Output) > 0:
		text, count = string(res.Output), 1
		var items []json.RawMessage
		if json.Unmarshal(res.Output, &items) == nil {
			return json.Marshal(map[string]any{"items": items, "text": text, "count": len(items)})
		}
	default:
		for line := range strings.Lines(text) {
			if strings.TrimSpace(line) != "" {
				count++
			}
		}
	}
	if text == "" {
		return []byte("{}"), nil
	}
	return json.Marshal(map[string]any{"text": text, "count": count})
}

// texts gives the entries of a list of texts.
func texts(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		if t, ok := e.(string); ok && strings.TrimSpace(t) != "" {
			out = append(out, t)
		}
	}
	return out
}

func caller(run *runs.Run) connectors.Caller {
	return connectors.Caller{RunID: run.ID,
		Sender: workspaces.Sender{Kind: workspaces.SenderJob, Agent: job.OwnerOf(run.JobName), Job: run.JobName}}
}

// stepKey and sendKey name the one message of a step in the outbox.
func stepKey(c runs.ActionCall) string { return "step:" + c.Step.ID }
func sendKey(c runs.ActionCall) string { return "send:" + c.Run.ID + ":" + stepKey(c) }

func final(err error) error { return &runs.ActionError{Text: err.Error(), Final: true} }

// failure is a failed try that can get another try.
func failure(err error) error {
	var ae *runs.ActionError
	if errors.As(err, &ae) {
		return ae
	}
	return &runs.ActionError{Text: err.Error()}
}

func notKit(a connectors.StepAction, err error) error {
	return &runs.ActionError{Text: err.Error(), Final: true, Refused: &runs.AccessEntry{ID: a.ID, Slug: a.Slug, Title: a.Title}}
}

// refusedCall reports an error that each try of the same call gives again.
func refusedCall(err error) bool {
	var input *manifest.InputError
	var mime *manifest.MimeError
	return errors.Is(err, connectors.ErrOperationOff) || errors.Is(err, connectors.ErrNoOperation) ||
		errors.Is(err, connectors.ErrOperationTooLong) || errors.As(err, &input) || errors.As(err, &mime)
}
