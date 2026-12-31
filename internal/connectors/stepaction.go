package connectors

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/state"
)

// maxNamedActions is the most actions that an error names.
const maxNamedActions = 20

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

// NotifyOperation is the built-in action of a step that notifies people.
func NotifyOperation() manifest.Operation {
	return manifest.Operation{
		Name: SendAction, Label: "Notify me", Description: "Notify the people of the job now, or in the daily email.", Default: manifest.OpOn,
		Input: &manifest.InputSchema{Type: "object", Required: []string{"title"}, Properties: map[string]manifest.InputField{
			"title":  {Type: "string", Description: "One line with the news, at most 120 characters"},
			"text":   {Type: "string", Description: "The message as Markdown"},
			"urgent": {Type: "boolean", Description: "Notify now; without it, the news goes into the daily email"},
		}},
	}
}

// RecordsOperations are the built-in actions of a records step, in the order
// of the form.
func RecordsOperations() []manifest.Operation {
	text := func(about string) manifest.InputField { return manifest.InputField{Type: "string", Description: about} }
	free := &manifest.InputField{Type: manifest.TypeAny}
	table := text("The table of the job")
	owner := text("The agent or the job that has the table, when it is not this job")
	key := manifest.InputField{Type: "array", Description: "The columns that make two items the same", Items: &manifest.InputField{Type: "string"}}
	low, high := 1.0, 500.0
	return []manifest.Operation{
		{
			Name: job.RecordsKeepNew, Label: "Keep only new items", Description: "Give the items that the table does not have.", ReadOnly: true,
			Input: &manifest.InputSchema{Type: "object", Required: []string{"table", "items"}, Properties: map[string]manifest.InputField{
				"table": table, "items": {Type: "array", Description: "The list", Items: free}, "key": key,
				"again_after": text("Count an item as new again after this time, for example 6h"), "owner": owner,
			}},
		},
		{
			Name: job.RecordsFind, Label: "Find rows", Description: "Give the rows of a table, the newest first.", ReadOnly: true,
			Input: &manifest.InputSchema{Type: "object", Required: []string{"table"}, Properties: map[string]manifest.InputField{
				"table": table, "where": {Type: "object", Description: "The columns and the value that each must have", Items: free},
				"since": text("Only rows after this time, for example 7d"),
				"limit": {Type: "integer", Description: "The most rows, 50 when it is empty", Minimum: &low, Maximum: &high}, "owner": owner,
			}},
		},
		{
			Name: job.RecordsSave, Label: "Save a row", Description: "Save one row. A row that exists is replaced.", Default: manifest.OpOn,
			Input: &manifest.InputSchema{Type: "object", Required: []string{"table", "key", "values"}, Properties: map[string]manifest.InputField{
				"table": table, "key": key, "values": {Type: "object", Description: "The columns and their values", Items: free},
			}},
		},
	}
}

// StepAction is the action that a step does on a connection, on the Trebi
// email or notifications, or on the records of the job. Builtin marks an action of Trebi, and
// Tool an MCP tool. A tool that Trebi does not know yet has only a name.
type StepAction struct {
	ID, Slug, Title string // the connection
	Type            string // the catalog entry; empty for a connection of Trebi
	Op              manifest.Operation
	Builtin         bool
	Tool            bool
	State           manifest.OpState
	tool            *mcp.Tool
}

// CanRepeat reports whether a second call does no harm: a read, a send that
// finds its stored message, or a save that writes the same row.
func (a StepAction) CanRepeat() bool { return a.Builtin || a.Op.ReadOnly }

// StepAction finds the action name of the connection ref. An unknown
// connection gives an empty ID. An unknown action gives the connection only. It
// makes no request to an MCP server.
func (s *Service) StepAction(wsID, ref, name string) (StepAction, error) {
	out := StepAction{ID: ref, Slug: ref, Title: "Email", Op: SendOperation(true, nil), Builtin: true, State: manifest.OpOn}
	ok, actions := name == SendAction, []string{SendAction}
	switch ref {
	case job.EmailConnector:
	case job.NotifyConnector:
		out.Title, out.Op = "Notifications", NotifyOperation()
	case job.RecordsConnector:
		out.Title, ok, actions = "Records", false, nil
		for _, op := range RecordsOperations() {
			actions = append(actions, op.Name)
			if op.Name == name {
				out.Op, ok = op, true
			}
		}
	default:
		r, err := s.Resolve(ref, wsID)
		if err != nil {
			return StepAction{}, fmt.Errorf("this workspace has no connection %s", ref)
		}
		out.ID, out.Slug, out.Title, out.Type = r.ID, r.Slug, cmp.Or(r.Title, r.Slug), r.Type
		out.Op, out.Builtin, ok = r.StepOperation(name)
		actions = r.stepActions()
		if !ok && s.mcpTool(r, name) {
			out.Op, out.Tool, ok = manifest.Operation{Name: name, Label: name, Default: manifest.OpOn}, true, true
			if out.tool = s.inspectedTool(r, name); out.tool != nil {
				out.Op = toolOperation(out.tool)
			}
		}
		for _, t := range s.inspectedTools(r) {
			actions = append(actions, t.Name)
		}
		c, err := s.Lookup(r.ID)
		switch {
		case err != nil || out.Builtin:
		case out.Tool:
			out.State = c.toolState(name)
		default:
			out.State = c.opState(out.Op)
		}
	}
	if !ok {
		msg := fmt.Sprintf("%s has no action %s", out.Title, name)
		if n := len(actions); n > 0 && n <= maxNamedActions {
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
// inputs. With live, it asks each MCP server that a step uses for its tools.
// Without live, it knows the tools of the last answer only.
func (s *Service) StepActionIssues(ctx context.Context, wsID, name string, j *job.Job, live bool) job.IssueList {
	if j == nil || !slices.ContainsFunc(j.Steps.All(), func(st job.Step) bool { return st.Type() == job.StepAction }) {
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
	for _, st := range j.Steps.All() {
		// A step with a missing key has an issue of the file.
		if st.Type() != job.StepAction || st.Connection == "" || st.Action == "" {
			continue
		}
		for _, is := range s.stepActionIssues(ctx, wsID, st, names, live) {
			is.Path = "steps." + st.ID + "." + is.Path
			is.Message = "step " + st.ID + ": " + is.Message
			out = append(out, is)
		}
	}
	return out
}

// stepActionIssues checks one action step. names are the connections of the
// job and its agent. The path of an issue starts at the step.
func (s *Service) stepActionIssues(ctx context.Context, wsID string, st job.Step, names []string, live bool) job.IssueList {
	issue := func(path, code, sev, msg string) job.IssueList {
		return job.IssueList{{Path: path, Code: code, Severity: sev, Message: msg}}
	}
	a, err := s.StepAction(wsID, st.Connection, st.Action)
	if a.ID == "" {
		return issue("connection", job.CodeStepConnection, job.SeverityError, err.Error())
	}
	own := a.ID == job.RecordsConnector || a.ID == job.NotifyConnector
	if !own && !slices.Contains(names, a.ID) && !slices.Contains(names, a.Slug) {
		return issue("connection", job.CodeStepConnection, job.SeverityError,
			fmt.Sprintf("the job has no access to %s; add %s to the connectors of the job or its agent", a.Title, a.Slug))
	}
	if live && (a.Tool || err != nil) {
		a, err = s.askStepAction(ctx, wsID, st)
	}
	var silent *MCPError
	switch {
	case errors.As(err, &silent):
		return issue("action", job.CodeStepAction, job.SeverityWarning, err.Error()+". Trebi did not check this step.")
	case err != nil:
		return issue("action", job.CodeStepAction, job.SeverityError, err.Error())
	}
	var out job.IssueList
	if text := s.stepActionWarning(a); text != "" {
		out = issue("action", job.CodeStepAction, job.SeverityWarning, text)
	}
	for _, e := range a.inputErrors(st) {
		field := strings.TrimPrefix(e.Field, "input.")
		out = append(out, issue("inputs."+field, job.CodeStepActionInput, job.SeverityError, field+": "+e.Message)...)
	}
	return out
}

// stepActionWarning tells why the step of a cannot do the action now. It is ""
// when it can.
func (s *Service) stepActionWarning(a StepAction) string {
	label := cmp.Or(a.Op.Label, a.Op.Name)
	switch {
	case a.State == manifest.OpOff:
		return fmt.Sprintf("%s is turned off on %s, so the step fails; turn it on at the connection", label, a.Title)
	case a.State == manifest.OpAsk && s.approvals != nil && !s.approvals():
		return fmt.Sprintf("%s on %s needs an approval, and an approval needs Trebi Pro", label, a.Title)
	}
	return ""
}

// askStepAction is StepAction after the MCP server of the connection gave its
// tools. A server that does not answer gives an *MCPError.
func (s *Service) askStepAction(ctx context.Context, wsID string, st job.Step) (StepAction, error) {
	if r, err := s.Resolve(st.Connection, wsID); err == nil && r.hasMCP() {
		if err := s.askMCP(ctx, r); err != nil {
			return StepAction{}, err
		}
	}
	return s.StepAction(wsID, st.Connection, st.Action)
}

// inputErrors checks the inputs of the step st against the action.
func (a StepAction) inputErrors(st job.Step) []manifest.FieldError {
	in, open := map[string]any{}, map[string]bool{}
	for _, f := range st.Inputs {
		in[f.Name], open[f.Name] = f.Value, f.Open()
	}
	var errs []manifest.FieldError
	switch {
	case !a.Tool:
		errs = a.Op.CheckFields(a.Op.TextFields(in), open)
	case a.tool != nil:
		errs = checkToolInput(a.tool, toolArgs(a.Op, in), open)
	}
	switch {
	case a.Type == "browser" && a.Op.Name == "run_script":
		// Text from a page or a mail must not run as code in the browser of the user.
		if text, _ := in["script"].(string); open["script"] || strings.Contains(text, "{{") {
			errs = append(errs, manifest.FieldError{Field: "script", Message: "cannot take a value from the run; put the value in values, and read it as values.<name>"})
		}
	case a.ID == job.RecordsConnector:
		errs = append(errs, recordsErrors(in, open)...)
	case a.Builtin && a.ID != job.EmailConnector && a.ID != job.NotifyConnector:
		errs = append(errs, channelSendErrors(in)...)
	}
	return errs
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

// recordsErrors are the rules of a records step that a schema of fields
// cannot say. A value that only the run knows gets no check.
func recordsErrors(in map[string]any, open map[string]bool) []manifest.FieldError {
	var out []manifest.FieldError
	add := func(field, msg string) { out = append(out, manifest.FieldError{Field: field, Message: msg}) }
	if t, ok := in["table"].(string); ok && !open["table"] && state.CheckCollection(t) != nil {
		add("table", "start with a small letter, then use small letters, digits, - and _; at most 48 characters")
	}
	for _, k := range []string{"again_after", "since"} {
		t, ok := in[k].(string)
		if !ok || open[k] {
			continue
		}
		if _, err := state.ParseTime(t, time.Now(), nil, func() (time.Time, bool) { return time.Now(), true }); err != nil {
			add(k, "is not a time; use for example 6h, 7d or 2w")
		}
	}
	values, ok := in["values"].(map[string]any)
	if !ok || open["key"] {
		return out
	}
	names, ok := in["key"].([]any)
	if !ok {
		names = []any{in["key"]}
	}
	for _, n := range names {
		if name, ok := n.(string); ok && values[name] == nil {
			add("key", name+" is not in values")
		}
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
