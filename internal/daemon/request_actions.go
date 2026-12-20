package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Errors of a placeholder for the final text in the wrong place of a call.
var (
	errPlaceholder          = errors.New("the final text can only be the whole value of one text field")
	errPlaceholderRecipient = errors.New("the final text cannot go to a recipient")
)

// requestActions joins the actions of a request form to the operations of
// the connections. It checks each bound call when a run makes the form, it
// queues each planned call when the person answers, and it writes the
// outcome of each call back on the request.
type requestActions struct {
	ops  *connectors.Operations
	ob   *outbox.Service
	md   *email.Renderer
	reqs *requests.Service
	log  *slog.Logger
}

var (
	_ requests.ActionRunner  = (*requestActions)(nil)
	_ connectors.CallSettler = (*requestActions)(nil)
)

func newRequestActions(ops *connectors.Operations, ob *outbox.Service, md *email.Renderer, reqs *requests.Service) *requestActions {
	return &requestActions{ops: ops, ob: ob, md: md, reqs: reqs, log: slog.Default().With("source", "request_actions")}
}

// CheckCall checks a call that a form binds and fills the fields that Trebi
// sets. A placeholder for the final text must be the whole value of a text
// field that is no recipient: Trebi refuses it in a list, in an object, and
// in a recipient field.
func (a *requestActions) CheckCall(ctx context.Context, run requests.ActionRun, c requests.Call) (requests.Call, error) {
	for _, v := range c.Input {
		if _, text := v.(string); !text && hasPlaceholder(v) {
			return requests.Call{}, errPlaceholder
		}
	}
	check, err := a.ops.CheckPerson(ctx, connectors.PersonCall{
		Workspace: run.WorkspaceID, RunID: run.RunID, Sender: senderOf(run),
		Connection: c.Connection, Operation: c.Operation, Input: c.Input,
	})
	if err != nil {
		return requests.Call{}, err
	}
	if slices.ContainsFunc(check.Recipients, isPlaceholder) {
		return requests.Call{}, errPlaceholderRecipient
	}
	c.ConnectionID, c.ConnectionTitle, c.OperationLabel = check.ConnectionID, check.ConnectionTitle, check.OperationLabel
	c.Recipients, c.Outside, c.Subject, c.Sends, c.From = check.Recipients, check.Outside, check.Subject, check.Sends, check.From
	c.RecipientKind = string(check.RecipientKind)
	return c, nil
}

// StartCalls queues each planned call as one outbox row. With a pace, the
// calls go into one outbox batch, so they go out one at a time with that
// pace, and each start carries the batch. The worker runs each row as the
// person. A call that Trebi cannot queue comes back with the error that
// refused it.
func (a *requestActions) StartCalls(ctx context.Context, run requests.ActionRun, calls []requests.QueuedCall, pace *outbox.Pace) []requests.CallStart {
	out := make([]requests.CallStart, len(calls))
	person := make([]connectors.PersonCall, 0, len(calls))
	ready := make([]int, 0, len(calls)) // the index in calls of each call with a final input
	for i, qc := range calls {
		out[i].Ref = qc.Ref
		input, err := finalInput(a.md, qc)
		if err != nil {
			out[i].Err = err
			continue
		}
		ref, _ := json.Marshal(qc.Ref) // a plain struct always encodes
		person = append(person, connectors.PersonCall{
			Workspace: run.WorkspaceID, RunID: run.RunID, Sender: senderOf(run),
			Connection: cmp.Or(qc.Call.ConnectionID, qc.Call.Connection), Operation: qc.Call.Operation, Input: input,
			Key: "request:" + qc.Ref.Request + ":" + strconv.Itoa(qc.Ref.Form) + ":" + qc.Ref.Option + ":" + qc.Ref.Action,
			Ref: ref,
		})
		ready = append(ready, i)
	}
	if pace == nil {
		for k, i := range ready {
			row, err := a.ops.QueuePerson(ctx, person[k])
			out[i].OutboxID, out[i].Err = row.ID, err
		}
		return out
	}
	batch, rows, errs := a.ops.QueuePersonBatch(ctx, *pace, person)
	for k, i := range ready {
		if errs[k] != nil {
			out[i].Err = errs[k]
			continue
		}
		// A row that was in the store keeps the batch of its first start.
		out[i].OutboxID, out[i].Batch = rows[k].ID, cmp.Or(rows[k].BatchID, batch)
	}
	return out
}

// CallState is the state of the result of a queued call, read from its
// outbox row. A row that waits or sends is a call still queued.
func (a *requestActions) CallState(ctx context.Context, outboxID string) (requests.ResultStatus, error) {
	row, err := a.ob.Get(ctx, outboxID)
	if err != nil {
		return "", err
	}
	switch row.Status {
	case outbox.StatusSent:
		return requests.ResultDone, nil
	case outbox.StatusFailed:
		return requests.ResultFailed, nil
	case outbox.StatusCanceled:
		return requests.ResultCanceled, nil
	}
	return requests.ResultQueued, nil
}

// CallSettled writes the outcome of a person call on the result of its
// request. An error is logged: the worker of the outbox goes on.
func (a *requestActions) CallSettled(ctx context.Context, s connectors.SettledCall) {
	var ref requests.ActionRef
	if err := json.Unmarshal(s.Ref, &ref); err != nil {
		a.log.ErrorContext(ctx, "request action settle", "outbox_id", s.OutboxID, "err", err)
		return
	}
	st, failure := requests.ResultDone, s.Failure
	if s.Canceled {
		st, failure = requests.ResultCanceled, ""
	} else if s.Failure != "" {
		st = requests.ResultFailed
	}
	if err := a.reqs.SettleAction(ctx, ref, s.OutboxID, st, s.Output, failure); err != nil {
		a.log.ErrorContext(ctx, "request action settle", "request_id", ref.Request, "outbox_id", s.OutboxID, "err", err)
	}
}

// finalInput is the input of a call with the final text in the place of
// each placeholder. {{text}} gets the text. {{html}} gets the text as an
// HTML fragment: Markdown goes through the mail renderer, and plain text is
// escaped with a line break for each new line.
func finalInput(md *email.Renderer, qc requests.QueuedCall) (map[string]any, error) {
	html := ""
	for _, v := range qc.Call.Input {
		if v == requests.HTMLPlaceholder {
			var err error
			if html, err = textHTMLFragment(md, qc.Text, qc.Format); err != nil {
				return nil, err
			}
			break
		}
	}
	out := make(map[string]any, len(qc.Call.Input))
	maps.Copy(out, qc.Call.Input)
	for k, v := range qc.Call.Input {
		switch v {
		case requests.TextPlaceholder:
			out[k] = qc.Text
		case requests.HTMLPlaceholder:
			out[k] = html
		}
	}
	return out, nil
}

// textHTMLFragment is text as an HTML fragment in the format of its draft.
func textHTMLFragment(md *email.Renderer, text, format string) (string, error) {
	if format == "markdown" {
		return md.Fragment(text)
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = template.HTMLEscapeString(l)
	}
	return strings.Join(lines, "<br>\n"), nil
}

// hasPlaceholder reports whether a value of an input holds a placeholder
// for the final text inside a list or an object.
func hasPlaceholder(v any) bool {
	switch t := v.(type) {
	case string:
		return isPlaceholder(t)
	case []any:
		return slices.ContainsFunc(t, hasPlaceholder)
	case []string:
		return slices.ContainsFunc(t, isPlaceholder)
	case map[string]any:
		for _, x := range t {
			if hasPlaceholder(x) {
				return true
			}
		}
	case map[string]string:
		for _, x := range t {
			if isPlaceholder(x) {
				return true
			}
		}
	}
	return false
}

// isPlaceholder reports whether a string is a placeholder for the final text.
func isPlaceholder(s string) bool {
	return s == requests.TextPlaceholder || s == requests.HTMLPlaceholder
}

// senderOf is the sender of the contact gate for the run of a request: the
// job that asks with its agent, the agent, or the assistant.
func senderOf(run requests.ActionRun) workspaces.Sender {
	switch run.Kind {
	case runs.KindAgent:
		return workspaces.Sender{Kind: workspaces.SenderAgent, Agent: run.JobName}
	case runs.KindJob:
		return workspaces.Sender{Kind: workspaces.SenderJob, Agent: job.OwnerOf(run.JobName), Job: run.JobName}
	case dispatch.KindAssistant:
		return workspaces.Sender{Kind: workspaces.SenderAssistant}
	}
	return workspaces.Sender{Kind: workspaces.SenderPerson}
}
