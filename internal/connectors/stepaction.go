package connectors

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/job"
)

// SendAction is the name of the built-in action that sends a message.
const SendAction = "send"

// SendOperation is the built-in send action of a channel connection, or of
// the Trebi email. formats are the text formats of the channel. It is the one
// source for validate, the run, and the UI.
func SendOperation(email bool, formats []string) manifest.Operation {
	files := manifest.InputField{Type: "array", Description: "Files of the workspace", Items: &manifest.InputField{Type: "string"}}
	if email {
		return manifest.Operation{
			Name: SendAction, Label: "Send an email", Description: "Send an email from Trebi.", Default: manifest.OpOn,
			Input: &manifest.InputSchema{Type: "object", Required: []string{"to", "subject", "text"}, Properties: map[string]manifest.InputField{
				"to":          {Type: "array", Description: "The email addresses", Items: &manifest.InputField{Type: "string"}},
				"subject":     {Type: "string", Description: "The subject", MaxLength: 500},
				"text":        {Type: "string", Description: "The message as Markdown"},
				"attachments": files,
			}},
		}
	}
	props := map[string]manifest.InputField{
		"to":          {Type: "string", Description: "The id of the room", MaxLength: 500},
		"person":      {Type: "string", Description: "The id of a person, in place of a room", MaxLength: 500},
		"text":        {Type: "string", Description: "The message"},
		"attachments": files,
	}
	if len(formats) > 0 {
		props["format"] = manifest.InputField{Type: "string", Description: "How the text shows", Enum: slices.Clone(formats)}
	}
	return manifest.Operation{Name: SendAction, Label: "Send a message", Description: "Send a message to a room or a person.",
		Default: manifest.OpOn, Input: &manifest.InputSchema{Type: "object", Properties: props}}
}

// StepAction is the action that a step does on a connection, or on the Trebi
// email. Builtin marks the send of Trebi.
type StepAction struct {
	ID, Slug, Title string // the connection
	Op              manifest.Operation
	Builtin         bool
	State           manifest.OpState
}

// CanRepeat reports whether a second call does no harm: a read, or a send
// that finds its stored message.
func (a StepAction) CanRepeat() bool { return a.Builtin || a.Op.ReadOnly }

// StepAction finds the action name of the connection ref. An unknown
// connection gives an empty ID. An unknown action gives the connection only.
func (s *Service) StepAction(wsID, ref, name string) (StepAction, error) {
	out := StepAction{ID: ref, Slug: ref, Title: "Email", Op: SendOperation(true, nil), Builtin: true, State: manifest.OpOn}
	ok, actions := name == SendAction, []string{SendAction}
	if ref != job.EmailConnector {
		r, err := s.Resolve(ref, wsID)
		if err != nil {
			return StepAction{}, fmt.Errorf("this workspace has no connection %s", ref)
		}
		out.ID, out.Slug, out.Title = r.ID, r.Slug, cmp.Or(r.Title, r.Slug)
		out.Op, out.Builtin, ok = r.StepOperation(name)
		actions = r.stepActions()
		if c, err := s.Lookup(r.ID); err == nil && !out.Builtin {
			out.State = c.opState(out.Op)
		}
	}
	if !ok {
		msg := fmt.Sprintf("%s has no action %s", out.Title, name)
		if len(actions) > 0 {
			msg += "; the actions are " + strings.Join(actions, ", ")
		}
		return StepAction{ID: out.ID, Slug: out.Slug, Title: out.Title}, errors.New(msg)
	}
	return out, nil
}

// StepOperation finds the action that a step does: an operation of the
// manifest, else the built-in send of a channel connection.
func (r Resolved) StepOperation(name string) (op manifest.Operation, builtin, ok bool) {
	if op, ok = r.Manifest.Operation(name); ok {
		return op, false, true
	}
	if name != SendAction || !slices.Contains(r.Manifest.Modes(), manifest.ModeReply) {
		return manifest.Operation{}, false, false
	}
	var formats []string
	if r.Manifest.Channel != nil {
		formats = r.Manifest.Channel.Limits.Formats
	}
	return SendOperation(false, formats), true, true
}

// WithApprovals sets the check of the plan for an action that needs an
// approval. With none, validate does not warn.
func (s *Service) WithApprovals(granted func() bool) *Service {
	s.approvals = granted
	return s
}

// StepActionIssues checks each step that does an action of a connection: the
// connection, the access of the job at the index name, the action, and its
// inputs.
func (s *Service) StepActionIssues(ctx context.Context, wsID, name string, j *job.Job) job.IssueList {
	if j == nil || !slices.ContainsFunc(j.Steps, func(st job.Step) bool { return st.Type() == job.StepAction }) {
		return nil
	}
	names := slices.Clone(j.Connectors)
	if s.ws != nil {
		// A new job has no row yet, so the kit comes from the agent of its name.
		if kit := s.ws.OwnerKit(ctx, wsID, cmp.Or(job.OwnerOf(name), name)); kit != nil {
			names = append(names, kit.Connectors...)
		}
	}
	var out job.IssueList
	for _, st := range j.Steps {
		// A step with a missing key has an issue of the file.
		if st.Type() != job.StepAction || st.Connection == "" || st.Action == "" {
			continue
		}
		for _, is := range s.stepActionIssues(wsID, st, names) {
			is.Path = "steps." + st.ID + "." + is.Path
			is.Message = "step " + st.ID + ": " + is.Message
			out = append(out, is)
		}
	}
	return out
}

// stepActionIssues checks one action step. names are the connections of the
// job and its agent. The path of an issue starts at the step.
func (s *Service) stepActionIssues(wsID string, st job.Step, names []string) job.IssueList {
	issue := func(path, code, sev, msg string) job.IssueList {
		return job.IssueList{{Path: path, Code: code, Severity: sev, Message: msg}}
	}
	a, err := s.StepAction(wsID, st.Connection, st.Action)
	if a.ID == "" {
		return issue("connection", job.CodeStepConnection, job.SeverityError, err.Error())
	}
	if !slices.Contains(names, a.ID) && !slices.Contains(names, a.Slug) {
		return issue("connection", job.CodeStepConnection, job.SeverityError,
			fmt.Sprintf("the job has no access to %s; add %s to the connectors of the job or its agent", a.Title, a.Slug))
	}
	if err != nil {
		return issue("action", job.CodeStepAction, job.SeverityError, err.Error())
	}
	label := cmp.Or(a.Op.Label, a.Op.Name)
	var out job.IssueList
	switch {
	case a.State == manifest.OpOff:
		out = issue("action", job.CodeStepAction, job.SeverityWarning,
			fmt.Sprintf("%s is turned off on %s, so the step fails; turn it on at the connection", label, a.Title))
	case a.State == manifest.OpAsk && s.approvals != nil && !s.approvals():
		out = issue("action", job.CodeStepAction, job.SeverityWarning,
			fmt.Sprintf("%s on %s needs an approval, and an approval needs Trebi Pro", label, a.Title))
	}
	in, open := map[string]any{}, map[string]bool{}
	for _, f := range st.Inputs {
		in[f.Name], open[f.Name] = f.Value, f.Open()
	}
	errs := a.Op.CheckFields(a.Op.TextFields(in), open)
	if a.Builtin && a.ID != job.EmailConnector {
		errs = append(errs, channelSendErrors(in)...)
	}
	for _, e := range errs {
		field := strings.TrimPrefix(e.Field, "input.")
		out = append(out, issue("inputs."+field, job.CodeStepActionInput, job.SeverityError, field+": "+e.Message)...)
	}
	return out
}

// stepActions lists the names of the actions that a step can do.
func (r Resolved) stepActions() []string {
	var out []string
	for _, op := range r.Manifest.Operations() {
		out = append(out, op.Name)
	}
	if _, builtin, _ := r.StepOperation(SendAction); builtin {
		out = append(out, SendAction)
	}
	return out
}

// channelSendErrors are the rules of a channel message that a schema of
// fields cannot say.
func channelSendErrors(in map[string]any) []manifest.FieldError {
	has := func(k string) bool { _, ok := in[k]; return ok }
	var out []manifest.FieldError
	switch {
	case has("to") && has("person"):
		out = append(out, manifest.FieldError{Field: "person", Message: "use only one of to and person"})
	case !has("to") && !has("person"):
		out = append(out, manifest.FieldError{Field: "to", Message: "required"})
	}
	if !has("text") && !has("attachments") {
		out = append(out, manifest.FieldError{Field: "text", Message: "required"})
	}
	return out
}
