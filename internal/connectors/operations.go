package connectors

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

var (
	ErrNoOperation      = errors.New("operation not found")
	ErrOperationOff     = errors.New("operation is off")
	ErrNotReadOnly      = errors.New("operation is not read-only")
	ErrConnectorNotKit  = errors.New("the run has no access to this connection")
	ErrOperationTooLong = errors.New("operation output is too large")
	// ErrNoApproval is a call with a StepRequestID that needs no approval.
	// The program did not run.
	ErrNoApproval = errors.New("the operation needs no approval")
	// ErrNotSent is a tool call that failed before it went out.
	ErrNotSent = errors.New("the call did not go out")
	// ErrApprovalTooLong is a tool call with more input than a person can read
	// in an approval.
	ErrApprovalTooLong = errors.New("the inputs are too long for an approval")
)

// ApprovalError is a call in state ask that waits for the user. RequestID
// is "" when no run can park.
type ApprovalError struct {
	Operation string
	RequestID string
}

func (e *ApprovalError) Error() string {
	if e.RequestID == "" {
		return fmt.Sprintf("operation %s needs the approval of the user; ask the user to run it", e.Operation)
	}
	return fmt.Sprintf("operation %s needs the approval of the user: request %s is open; call again after the user approves", e.Operation, e.RequestID)
}

// CallError is a call whose program failed. Stderr holds its first 2000
// characters. ExitCode is -1 for a program that did not exit on its own.
type CallError struct {
	Operation string
	ExitCode  int
	Stderr    string
	TimedOut  bool
}

func (e *CallError) Error() string {
	return fmt.Sprintf("operation %s failed (exit %d): %s", e.Operation, e.ExitCode, e.Stderr)
}

// ExitLoginNeeded is the exit code of an operation program that needs a login
// of a person.
const ExitLoginNeeded = 77

// LoginNeeded reports whether the program needs a login of a person.
func (e *CallError) LoginNeeded() bool { return e.ExitCode == ExitLoginNeeded && !e.TimedOut }

// ExitEndUnknown is the exit code of an operation program that cannot tell
// whether it did its work.
const ExitEndUnknown = 76

// EndUnknown reports whether the program cannot tell if it did its work.
func (e *CallError) EndUnknown() bool { return e.ExitCode == ExitEndUnknown && !e.TimedOut }

// maxOpOutput caps the stdout of one call. CallOpts.MaxOutput can raise it.
const maxOpOutput = 10 << 20

// maxOpStderr caps the stderr text in a CallError.
const maxOpStderr = 2000

// opStopWait is the time that a stopped program has to clean up.
const opStopWait = 5 * time.Second

// maxConfirmSummary caps the summary text of a ConfirmError.
const maxConfirmSummary = 300

// maxApprovalText caps the inputs of a tool call in an approval, as the texts
// of a request are capped.
const maxApprovalText = 256 << 10

// maxSettledOutput caps the output of a call that goes back on a request.
const maxSettledOutput = 16 << 10

// Asker makes and reads the confirm request of a call in state ask.
type Asker interface {
	// UseApproval spends one approval of the run for target. It returns
	// true once for each approved form.
	UseApproval(ctx context.Context, runID, target string) (bool, error)
	Ask(ctx context.Context, a ApprovalAsk) (string, error)
}

// ApprovalAsk is the confirm request of one call in state ask. Target
// names the call, as the target of the confirm form does.
type ApprovalAsk struct {
	RunID, Target, Title, Summary string
	StepRequestID                 string // the id for the request of a step; empty for any other call
	Call                          ApprovalCall
}

// ApprovalCall is what the approval form shows about one call. Sends is
// true when the operation has a recipient; RecipientKind is its kind.
// From is the account of the connection. Input is the input of the call.
type ApprovalCall struct {
	Connection      string
	ConnectionID    string
	ConnectionTitle string
	Operation       string
	OperationLabel  string
	Recipients      []string
	Subject         string
	Text            string
	TextFormat      string
	From            string
	Sends           bool
	RecipientKind   string
	Input           map[string]any
	whole           bool // the summary keeps all of Text
}

// summary is the text of the approval form in user words: the recipients,
// then the start of the text of the call.
func (a ApprovalCall) summary() string {
	var lines []string
	if len(a.Recipients) > 0 {
		lines = append(lines, "To: "+strings.Join(a.Recipients, ", "))
	}
	switch {
	case a.whole:
		lines = append(lines, a.Text)
	case a.Text != "":
		lines = append(lines, shorten(a.Text, maxConfirmSummary))
	}
	return strings.Join(lines, "\n")
}

// RunKit reads the connections that a run can use.
type RunKit interface {
	RunAccess(ctx context.Context, runID string) runs.Access
}

// NotKitError is a call on a connection that the run does not have.
type NotKitError struct {
	ID, Slug, Title string
}

func (e *NotKitError) Error() string {
	return fmt.Sprintf("%v: %s. Add %s to the connectors of the job or agent", ErrConnectorNotKit, e.Title, e.Slug)
}

func (e *NotKitError) Unwrap() error { return ErrConnectorNotKit }

// GrantError is a write call on a connection that the run can only read.
type GrantError struct {
	Title, Slug, Operation string
}

func (e *GrantError) Error() string {
	return fmt.Sprintf("%s started this run, so the run can only read it. %q changes it. To allow changes, add %s to the connectors of the job or agent.", e.Title, e.Operation, e.Slug)
}

func (e *GrantError) Unwrap() error { return ErrConnectorNotKit }

// PersonCall is a call that a person allowed through a request. Key is the
// dedupe key of the outbox row. Ref is opaque: the outbox row carries it
// back to the settler.
type PersonCall struct {
	Workspace, RunID      string
	Sender                workspaces.Sender
	Connection, Operation string
	Input                 map[string]any
	Key                   string
	Ref                   json.RawMessage
}

// PersonCheck is what Trebi shows about a person call. Outside lists the
// recipients that are not in the contacts of the sender.
type PersonCheck struct {
	ConnectionID, ConnectionTitle, OperationLabel, From string
	Recipients, Outside                                 []string
	Subject                                             string
	Sends                                               bool
	RecipientKind                                       manifest.RecipientKind
}

// SettledCall is the final outcome of a person call. A call that ran has
// Output; a call that did not run has Failure; a canceled row has Canceled.
type SettledCall struct {
	Ref      json.RawMessage
	OutboxID string
	Output   json.RawMessage
	Failure  string
	Canceled bool
}

// CallSettler takes the final outcome of each person call.
type CallSettler interface {
	CallSettled(ctx context.Context, s SettledCall)
}

// Operations runs the named operations of a connection (D13).
type Operations struct {
	svc     *Service
	kit     RunKit
	ask     Asker
	sends   SendGate
	queue   HeldQueue
	settler CallSettler
	jr      *journal.Service
	log     *slog.Logger
}

// HeldQueue stores a held call. The outbox is the queue.
type HeldQueue interface {
	Enqueue(ctx context.Context, r outbox.Row) (outbox.Row, error)
	EnqueueBatch(ctx context.Context, p outbox.Pace, rows []outbox.Row) (string, []outbox.Row, error)
}

// NewOperations builds the runner. The gate and the queue check and hold the
// calls that name a recipient; without them, such a call is not checked.
func NewOperations(svc *Service, kit RunKit, ask Asker, sends SendGate, queue HeldQueue) *Operations {
	return &Operations{svc: svc, kit: kit, ask: ask, sends: sends, queue: queue, log: slog.Default().With("source", "operations")}
}

// WithJournal sets the journal that records each released held call as an
// own message of its run. Nil records nothing.
func (o *Operations) WithJournal(j *journal.Service) *Operations {
	o.jr = j
	return o
}

// WithSettler sets the receiver of the final outcome of a person call. Nil
// settles nothing.
func (o *Operations) WithSettler(s CallSettler) *Operations {
	o.settler = s
	return o
}

// OperationView is one operation with its effective state.
type OperationView struct {
	manifest.Operation
	State   manifest.OpState `json:"state"`
	Default manifest.OpState `json:"default_state"`
	Tool    bool             `json:"tool"` // a tool of the MCP server
}

// List returns the operations and the MCP tools of a connection. With live, it
// asks the MCP server when the last answer is old. An error of the server is
// the error of the list only when the connection has no other operation.
func (o *Operations) List(ctx context.Context, ws, ref string, live bool) ([]OperationView, error) {
	r, err := o.svc.Resolve(ref, ws)
	if err != nil {
		return nil, err
	}
	c, err := o.svc.Lookup(r.ID)
	if err != nil {
		return nil, err
	}
	out := []OperationView{}
	for _, op := range r.Manifest.Operations() {
		out = append(out, OperationView{Operation: op, State: c.opState(op), Default: op.DefaultState()})
	}
	if live && r.hasMCP() {
		_, _, sends := r.StepOperation(SendAction)
		if err := o.svc.askMCP(ctx, r); err != nil && len(out) == 0 && !sends {
			return nil, err
		}
	}
	for _, t := range o.svc.inspectedTools(r) {
		out = append(out, OperationView{Operation: toolOperation(t), State: c.toolState(t.Name), Default: manifest.OpOn, Tool: true})
	}
	return out, nil
}

// SendAction returns the built-in send of a channel connection or of the
// Trebi email, or nil.
func (o *Operations) SendAction(_ context.Context, ws, ref string) (*OperationView, error) {
	a, err := o.svc.StepAction(ws, ref, SendAction)
	switch {
	case a.ID == "":
		return nil, err
	case !a.Builtin:
		return nil, nil // no send, or the send of the manifest, which List gives
	}
	return &OperationView{Operation: a.Op, State: a.State, Default: a.Op.DefaultState()}, nil
}

// Title returns the display title of a connection.
func (o *Operations) Title(ref string) string { return o.svc.Title(ref) }

func (c Connection) opState(op manifest.Operation) manifest.OpState {
	if st, ok := c.Operations[op.Name]; ok && st.Valid() {
		return st
	}
	return op.DefaultState()
}

// SetState writes the state of one operation to the connection file. The
// manifest default clears the override.
func (o *Operations) SetState(ctx context.Context, ref, name string, st manifest.OpState) error {
	if !st.Valid() {
		return &ValidationError{Name: ref, Fields: []FieldError{{Field: "state", Message: "must be on, ask, or off"}}}
	}
	if err := o.svc.GuardMutate(ref); err != nil {
		return err
	}
	o.svc.writeMu.Lock()
	defer o.svc.writeMu.Unlock()
	old, err := o.svc.Lookup(ref)
	if err != nil {
		return err
	}
	r, err := o.svc.Resolve(old.ID, "")
	if err != nil {
		return err
	}
	def := manifest.OpOn
	if op, ok := r.Manifest.Operation(name); ok {
		def = op.DefaultState()
	} else if !o.svc.mcpTool(r, name) {
		return fmt.Errorf("%w: %s", ErrNoOperation, name)
	}
	c := old.clone()
	if st == def {
		delete(c.Operations, name)
	} else {
		if c.Operations == nil {
			c.Operations = map[string]manifest.OpState{}
		}
		c.Operations[name] = st
	}
	if len(c.Operations) == 0 {
		c.Operations = nil
	}
	return o.svc.commit(ctx, c, &old, nil)
}

// CallOpts is one call. RunID is the run that calls; Agent marks a call of
// an agent with no run (an assistant session). Caller is the sender that the
// contact gate checks for an operation with a recipient; nil is a person.
// Artifact marks a call of the page of an artifact. MaxOutput is the largest
// stdout in bytes; the default is 10 MiB. StepRequestID is the id for the
// approval request that a call of a step opens. Such a call only asks: it
// never runs the program.
type CallOpts struct {
	Workspace       string
	Connection      string
	Operation       string
	Input           map[string]any
	RunID           string
	Agent           bool
	RequireReadOnly bool
	MaxOutput       int
	StepRequestID   string
	Item            string // what the call is for; the title of its approval names it
	Caller          *Caller
	Artifact        *ArtifactCaller
}

// ArtifactCaller names the page that makes a call. Confirmed is true after
// the person agreed to this call. Only artifacts.Bridge sets it. Share is the
// id of the hosted share of a viewer, or empty for a page on this machine.
type ArtifactCaller struct {
	ID        string
	Version   int
	Viewer    string
	Share     string
	Confirmed bool
}

// CallerKind is artifact, run, agent or person. The log line of a call has it.
func (c CallOpts) CallerKind() string {
	switch {
	case c.Artifact != nil:
		return "artifact"
	case c.RunID != "":
		return "run"
	case c.Agent:
		return "agent"
	}
	return "person"
}

// ConfirmError is a call of a page in state ask that waits for the person.
// Target names the call, as the target of a confirm request does.
type ConfirmError struct {
	Operation, Title, Summary, Target string
}

func (e *ConfirmError) Error() string {
	return fmt.Sprintf("operation %s needs the confirmation of the user", e.Operation)
}

// Rows is the parsed CSV output.
type Rows struct {
	Columns []string   `json:"columns"`
	Values  [][]string `json:"values"`
}

// CallResult is the output of one call.
type CallResult struct {
	Format string          `json:"format"`
	Output json.RawMessage `json:"output,omitempty"`
	Text   string          `json:"text,omitempty"`
	Rows   *Rows           `json:"rows,omitempty"`
	TookMS int64           `json:"took_ms"`
}

// Call checks the access and the state, then runs the program with an argv
// list and no shell.
func (o *Operations) Call(ctx context.Context, c CallOpts) (CallResult, error) {
	r, op, err := o.resolveCall(ctx, c.Workspace, c.Connection, c.Operation, c.RunID)
	if err != nil {
		return CallResult{}, err
	}
	if c.RequireReadOnly && !op.ReadOnly {
		return CallResult{}, fmt.Errorf("%w: %s", ErrNotReadOnly, op.Name)
	}
	argv, err := op.Argv(c.Input)
	if err != nil {
		return CallResult{}, err
	}
	stdin, err := op.StdinBytes(c.Input)
	if err != nil {
		return CallResult{}, err
	}
	conn, err := o.svc.Lookup(r.ID)
	if err != nil {
		return CallResult{}, err
	}
	if err := o.checkRecipients(ctx, c, r, op); err != nil {
		return CallResult{}, err
	}
	view, err := o.approvalCall(c, r, op)
	if err != nil {
		return CallResult{}, err
	}
	if err := o.gate(ctx, c, r, cmp.Or(op.Label, op.Name), conn.opState(op), argv, stdin, view); err != nil {
		return CallResult{}, err
	}
	return o.run(ctx, c.CallerKind(), r, op, argv, stdin, cmp.Or(c.MaxOutput, maxOpOutput))
}

// CallTool calls one MCP tool in a session of its own. An error of the tool is
// a CallError. A call with an end that Trebi does not know is a CallError with
// TimedOut. A call that did not go out is ErrNotSent. The result and each error
// of the server have the secrets of the connection hidden.
func (o *Operations) CallTool(ctx context.Context, c CallOpts) (CallResult, error) {
	r, err := o.svc.Resolve(c.Connection, c.Workspace)
	if err != nil {
		return CallResult{}, err
	}
	if err := o.toolAccess(ctx, c.RunID, r); err != nil {
		return CallResult{}, err
	}
	unknown := fmt.Errorf("%w: %s has no action %s", ErrNoOperation, r.Title, c.Operation)
	if !r.hasMCP() {
		return CallResult{}, unknown
	}
	if err := o.gateTool(ctx, c, r); err != nil {
		return CallResult{}, err
	}
	cs, mask, err := o.svc.openMCP(ctx, r)
	if err != nil {
		return CallResult{}, fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	defer cs.Close() //nolint:errcheck // the call has its end
	t := o.svc.inspectedTool(r, c.Operation)
	if t == nil {
		if err := o.svc.readTools(ctx, r, cs); err != nil {
			return CallResult{}, fmt.Errorf("%w: %s", ErrNotSent, mask.String(err.Error()))
		}
		if t = o.svc.inspectedTool(r, c.Operation); t == nil {
			return CallResult{}, unknown
		}
	}
	args := toolArgs(toolOperation(t), c.Input)
	if errs := checkToolInput(t, args, nil); len(errs) > 0 {
		return CallResult{}, &manifest.InputError{Operation: t.Name, Fields: errs}
	}
	start := time.Now()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
	took := time.Since(start).Milliseconds()
	o.log.InfoContext(ctx, "connector.tool_called", "conn_id", r.ID, "tool", t.Name, "caller_kind", c.CallerKind(), "took_ms", took, "ok", err == nil && !res.IsError)
	if err != nil {
		return CallResult{}, toolCallError(ctx, t.Name, err, mask)
	}
	out, err := toolResult(res, mask)
	if err != nil {
		return CallResult{}, err
	}
	if res.IsError {
		text := cmp.Or(out.Text, string(out.Output), "the tool gave an error with no text")
		return CallResult{}, &CallError{Operation: t.Name, ExitCode: 1, Stderr: shorten(text, maxOpStderr)}
	}
	if limit := cmp.Or(c.MaxOutput, maxOpOutput); len(out.Output)+len(out.Text) > limit {
		return CallResult{}, fmt.Errorf("%w: more than %d bytes", ErrOperationTooLong, limit)
	}
	out.TookMS = took
	return out, nil
}

// heldCall is the stored form of a held operation call. Ref is the opaque
// reference of a person call that goes back to the settler.
type heldCall struct {
	Connection string          `json:"connection"`
	Operation  string          `json:"operation"`
	Input      map[string]any  `json:"input,omitempty"`
	Ref        json.RawMessage `json:"ref,omitempty"`
}

// Register installs the sender of held operation calls on ob. A release is
// the approval, so the sender skips the ask state. It runs the call once.
func (o *Operations) Register(ob *outbox.Service) {
	ob.Register(outbox.KindOperation, operationSender{o}, outbox.Policy{Base: time.Minute, Max: time.Minute, Attempts: 1})
}

// Sender returns the outbox sender of held operation calls.
func (o *Operations) Sender() outbox.Sender { return operationSender{o} }

// CheckPerson checks a call that a person allowed through a request: the
// run can use the connection, the operation exists and is not off, the
// input is valid, and the contacts of the sender allow the recipients. The
// ask state passes, because the answer of the person is the approval. A
// recipient outside the contacts is no error: the form shows it.
func (o *Operations) CheckPerson(ctx context.Context, c PersonCall) (PersonCheck, error) {
	r, op, err := o.resolveCall(ctx, c.Workspace, c.Connection, c.Operation, c.RunID)
	if err != nil {
		return PersonCheck{}, err
	}
	conn, err := o.svc.Lookup(r.ID)
	if err != nil {
		return PersonCheck{}, err
	}
	if conn.opState(op) == manifest.OpOff {
		return PersonCheck{}, errOperationOff(c.Operation, r.Slug)
	}
	input, err := op.Normalize(c.Input)
	if err != nil {
		return PersonCheck{}, err
	}
	view := PersonCheck{
		ConnectionID: r.ID, ConnectionTitle: r.Title, OperationLabel: cmp.Or(op.Label, op.Name), Sends: op.Recipient != nil,
	}
	if op.Recipient != nil {
		view.RecipientKind = op.Recipient.Kind
	}
	p, err := op.Preview(input)
	if err != nil {
		return PersonCheck{}, err
	}
	view.Recipients, view.Subject = p.Recipients, p.Subject
	if acct := o.svc.AuthState(r.ID).Account; acct != nil {
		view.From = cmp.Or(acct.Name, acct.ID)
	}
	policy, v, _, err := o.verdict(ctx, c.Workspace, c.Sender, r, op, input)
	if err != nil {
		return PersonCheck{}, err
	}
	switch v.Decision {
	case contacts.DecisionRefuse:
		return PersonCheck{}, &RecipientError{WorkspaceID: c.Workspace, Caller: Caller{Sender: c.Sender, RunID: c.RunID}, Policy: policy, Outside: v.Outside}
	case contacts.DecisionHold:
		for _, t := range v.Outside {
			view.Outside = append(view.Outside, t.To)
		}
	}
	return view, nil
}

// QueuePerson checks a person call and stores it as one pending outbox row
// with no hold, so the worker runs it once. A repeat key returns the stored
// row.
func (o *Operations) QueuePerson(ctx context.Context, c PersonCall) (outbox.Row, error) {
	check, err := o.CheckPerson(ctx, c)
	if err != nil {
		return outbox.Row{}, err
	}
	if o.queue == nil {
		return outbox.Row{}, errors.New("no queue is available for this call")
	}
	row, err := c.row(check)
	if err != nil {
		return outbox.Row{}, err
	}
	return o.queue.Enqueue(ctx, row)
}

// QueuePersonBatch checks each person call and stores the calls that pass
// as one outbox batch with the pace p, in the order of calls. A call that
// does not pass has its error and no row. errs has one entry for each call:
// its error, or nil when its row is in rows. A store error is the error of
// each call that passed the check.
func (o *Operations) QueuePersonBatch(ctx context.Context, p outbox.Pace, calls []PersonCall) (string, []outbox.Row, []error) {
	errs, rows := make([]error, len(calls)), make([]outbox.Row, 0, len(calls))
	passed := make([]int, 0, len(calls)) // the index in calls of each row
	for i, c := range calls {
		check, err := o.CheckPerson(ctx, c)
		if err != nil {
			errs[i] = err
			continue
		}
		row, err := c.row(check)
		if err != nil {
			errs[i] = err
			continue
		}
		rows, passed = append(rows, row), append(passed, i)
	}
	var batch string
	var stored []outbox.Row
	var err error
	switch {
	case len(rows) == 0:
	case o.queue == nil:
		err = errors.New("no queue is available for this call")
	default:
		batch, stored, err = o.queue.EnqueueBatch(ctx, p, rows)
	}
	if err != nil {
		for _, i := range passed {
			errs[i] = err
		}
		return "", nil, errs
	}
	return batch, stored, errs
}

// toolAccess checks that a run can use the MCP server of a connection. The
// event read grant gives no MCP access.
func (o *Operations) toolAccess(ctx context.Context, runID string, r Resolved) error {
	if runID == "" || o.kit == nil {
		return nil
	}
	access := o.kit.RunAccess(ctx, runID)
	if !access.InKit(r.ID, r.Slug) {
		return notKit(r)
	}
	if access.Checked(r.ID) && r.RawSends() {
		return &CheckedError{Slug: r.Slug}
	}
	return nil
}

// gateTool applies the state of a tool. The approval shows each input.
func (o *Operations) gateTool(ctx context.Context, c CallOpts, r Resolved) error {
	conn, err := o.svc.Lookup(r.ID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(c.Input)
	if err != nil {
		return err
	}
	st, label := conn.toolState(c.Operation), c.Operation
	if t := o.svc.inspectedTool(r, c.Operation); t != nil {
		label = toolOperation(t).Label
	}
	view := ApprovalCall{
		Connection: r.Slug, ConnectionID: r.ID, ConnectionTitle: r.Title, Operation: c.Operation, OperationLabel: label,
		TextFormat: "text", whole: true,
	}
	if st == manifest.OpAsk {
		_, mask, err := o.svc.loginMCP(ctx, r)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotSent, err)
		}
		if err := json.Unmarshal(mask.Bytes(raw), &view.Input); err != nil {
			return err
		}
		if view.Text = inputLines(view.Input); len(view.Text) > maxApprovalText {
			return ErrApprovalTooLong
		}
		if acct := o.svc.AuthState(r.ID).Account; acct != nil {
			view.From = cmp.Or(acct.Name, acct.ID)
		}
	}
	return o.gate(ctx, c, r, label, st, []string{c.Operation, string(raw)}, nil, view)
}

// row is the pending outbox row of a person call, with no hold.
func (c PersonCall) row(check PersonCheck) (outbox.Row, error) {
	parts, err := json.Marshal(heldCall{Connection: check.ConnectionID, Operation: c.Operation, Input: c.Input, Ref: c.Ref})
	if err != nil {
		return outbox.Row{}, err
	}
	return outbox.Row{
		Kind: outbox.KindOperation, Purpose: outbox.PurposeSend,
		WorkspaceID: c.Workspace, Instance: check.ConnectionID, Recipients: strings.Join(check.Recipients, ", "),
		Subject: c.Operation, Parts: parts, RunID: c.RunID, DedupeKey: c.Key, MaxAttempts: 1,
	}, nil
}

// resolveCall resolves the connection of one call and checks that the run
// can use the connection and call the operation. A call with no run, or
// with no kit, has no access check.
func (o *Operations) resolveCall(ctx context.Context, workspace, connection, operation, runID string) (Resolved, manifest.Operation, error) {
	r, err := o.svc.Resolve(connection, workspace)
	if err != nil {
		return Resolved{}, manifest.Operation{}, err
	}
	var access runs.Access
	checked := runID != "" && o.kit != nil
	if checked {
		access = o.kit.RunAccess(ctx, runID)
		if !access.InKit(r.ID, r.Slug) && !access.Granted(r.ID, r.Slug) {
			return Resolved{}, manifest.Operation{}, notKit(r)
		}
	}
	op, ok := r.Manifest.Operation(operation)
	if !ok {
		return Resolved{}, manifest.Operation{}, fmt.Errorf("%w: %s has no operation %s", ErrNoOperation, r.Slug, operation)
	}
	if checked && !access.Allows(r.ID, r.Slug, op.ReadOnly) {
		return Resolved{}, manifest.Operation{}, &GrantError{Title: r.Title, Slug: r.Slug, Operation: cmp.Or(op.Label, op.Name)}
	}
	return r, op, nil
}

// approvalCall is what the approval form of one call shows. A mime input
// that does not decode gives a *MimeError.
func (o *Operations) approvalCall(c CallOpts, r Resolved, op manifest.Operation) (ApprovalCall, error) {
	view := ApprovalCall{
		Connection: r.Slug, ConnectionID: r.ID, ConnectionTitle: r.Title,
		Operation: op.Name, OperationLabel: cmp.Or(op.Label, op.Name),
		Sends: op.Recipient != nil, Input: c.Input,
	}
	if op.Recipient != nil {
		view.RecipientKind = string(op.Recipient.Kind)
	}
	p, err := op.Preview(c.Input)
	if err != nil {
		return ApprovalCall{}, err
	}
	view.Recipients, view.Subject, view.Text, view.TextFormat = p.Recipients, p.Subject, p.Text, p.TextFormat
	if acct := o.svc.AuthState(r.ID).Account; acct != nil {
		view.From = cmp.Or(acct.Name, acct.ID)
	}
	return view, nil
}

// checkRecipients runs the contact gate for an operation with a recipient.
// A recipient outside the contacts refuses the call, or holds it for a
// person.
func (o *Operations) checkRecipients(ctx context.Context, c CallOpts, r Resolved, op manifest.Operation) error {
	if op.Recipient == nil || c.Caller == nil || o.sends == nil {
		return nil
	}
	policy, v, values, err := o.verdict(ctx, c.Workspace, c.Caller.Sender, r, op, c.Input)
	if err != nil {
		return err
	}
	switch v.Decision {
	case contacts.DecisionRefuse:
		return &RecipientError{WorkspaceID: c.Workspace, Caller: *c.Caller, Policy: policy, Outside: v.Outside}
	case contacts.DecisionHold:
		return o.hold(ctx, c, r, policy, v.Outside, values)
	}
	return nil
}

// verdict runs the contact gate for an operation with a recipient and
// returns its policy, its verdict, and the recipient values of the input.
// A recipient that the input leaves out counts as one unknown target. The
// To, Cc, and Bcc headers of a recipient mime input count as address
// targets. With no recipient or no gate, the verdict is empty.
func (o *Operations) verdict(ctx context.Context, workspace string, who workspaces.Sender, r Resolved, op manifest.Operation, input map[string]any) (contacts.Policy, contacts.Verdict, []string, error) {
	if op.Recipient == nil || o.sends == nil {
		return contacts.Policy{}, contacts.Verdict{}, nil, nil
	}
	values, err := op.RecipientValues(input)
	if err != nil {
		return contacts.Policy{}, contacts.Verdict{}, nil, err
	}
	shown := values
	if len(values) == 0 {
		shown = []string{"(unknown)"}
	}
	targets := make([]contacts.Target, 0, len(shown))
	for _, v := range shown {
		t := contacts.Target{Via: r.Slug, To: v}
		t.Addr = op.Recipient.Kind == manifest.RecipientAddress
		targets = append(targets, t)
	}
	policy, v, err := o.sends.CheckSend(ctx, workspace, who, targets)
	return policy, v, values, err
}

// hold stores the call as a held row and raises the approval item.
func (o *Operations) hold(ctx context.Context, c CallOpts, r Resolved, policy contacts.Policy, outside []contacts.Target, recipients []string) error {
	if o.queue == nil {
		return errors.New("a person must approve this call, and no queue is available")
	}
	parts, err := json.Marshal(heldCall{Connection: r.ID, Operation: c.Operation, Input: c.Input})
	if err != nil {
		return err
	}
	row, err := o.queue.Enqueue(ctx, outbox.Row{
		Kind: outbox.KindOperation, Purpose: outbox.PurposeSend,
		WorkspaceID: c.Workspace, Instance: r.ID, Recipients: strings.Join(recipients, ", "),
		Subject: c.Operation, Parts: parts, RunID: c.RunID, Agent: policy.Agent,
		HoldReason: outbox.HoldNotInContacts, MaxAttempts: 1,
	})
	if err != nil {
		return err
	}
	inbox, err := o.sends.RaiseHeld(ctx, NewHeldSend(row, c.Caller.JobName(), outside, ChannelInfo{Title: r.Title}))
	if err != nil {
		o.log.WarnContext(ctx, "operation held", "outbox_id", row.ID, "error", err.Error())
	}
	return &HeldError{OutboxID: row.ID, InboxID: inbox}
}

// HeldRecipients returns the recipient values of a held operation row: the
// fields and the mime headers of the stored input. A row whose input does not
// read gives the stored recipient text.
func HeldRecipients(row outbox.Row, op manifest.Operation) []string {
	var h heldCall
	if json.Unmarshal(row.Parts, &h) == nil {
		if values, err := op.RecipientValues(h.Input); err == nil && len(values) > 0 {
			return values
		}
	}
	var out []string
	for _, v := range strings.Split(row.Recipients, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

type operationSender struct{ ops *Operations }

// Deliver runs a held call once as the person. A person call settles here
// with its final outcome.
func (s operationSender) Deliver(ctx context.Context, row outbox.Row) error {
	var h heldCall
	if err := json.Unmarshal(row.Parts, &h); err != nil {
		return outbox.Permanent{Err: fmt.Errorf("held call: %w", err)}
	}
	res, err := s.ops.deliver(ctx, row, h)
	s.ops.settle(ctx, row.ID, h.Ref, res, err)
	return err
}

// Changed is the outbox Watcher of the kind. A canceled person call settles
// as canceled: a person stopped its row.
func (s operationSender) Changed(ctx context.Context, row outbox.Row) {
	var h heldCall
	if row.Status != outbox.StatusCanceled || s.ops.settler == nil || json.Unmarshal(row.Parts, &h) != nil || len(h.Ref) == 0 {
		return
	}
	s.ops.settler.CallSettled(ctx, SettledCall{Ref: h.Ref, OutboxID: row.ID, Canceled: true})
}

// deliver runs the call of a held row as the person and records it in the
// journal of its run. An error that no retry can fix is Permanent.
func (o *Operations) deliver(ctx context.Context, row outbox.Row, h heldCall) (CallResult, error) {
	r, err := o.svc.Resolve(h.Connection, row.WorkspaceID)
	if err != nil {
		return CallResult{}, outbox.Permanent{Err: err}
	}
	op, ok := r.Manifest.Operation(h.Operation)
	if !ok {
		return CallResult{}, outbox.Permanent{Err: fmt.Errorf("%w: %s has no operation %s", ErrNoOperation, r.Slug, h.Operation)}
	}
	conn, err := o.svc.Lookup(r.ID)
	if err != nil {
		return CallResult{}, outbox.Permanent{Err: err}
	}
	if conn.opState(op) == manifest.OpOff {
		return CallResult{}, outbox.Permanent{Err: errOperationOff(h.Operation, r.Slug)}
	}
	argv, err := op.Argv(h.Input)
	if err != nil {
		return CallResult{}, outbox.Permanent{Err: err}
	}
	stdin, err := op.StdinBytes(h.Input)
	if err != nil {
		return CallResult{}, outbox.Permanent{Err: err}
	}
	res, err := o.run(ctx, "person", r, op, argv, stdin, maxOpOutput)
	if err != nil {
		return CallResult{}, err
	}
	o.journalHeld(ctx, row, r.ID, op, h.Input)
	return res, nil
}

// settle gives the settler the final outcome of a person call: the output
// of a call that ran, or the error of one that did not run. A context error
// is a shutdown: the row goes back to the queue and nothing settles.
func (o *Operations) settle(ctx context.Context, outboxID string, ref json.RawMessage, res CallResult, err error) {
	if len(ref) == 0 || o.settler == nil {
		return
	}
	if err != nil && (ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return
	}
	out := SettledCall{Ref: ref, OutboxID: outboxID, Output: settledOutput(res)}
	if err != nil {
		out.Output, out.Failure = nil, err.Error()
	}
	o.settler.CallSettled(ctx, out)
}

// journalHeld records a released held call as an own message of its run.
// The outbox row has no body, so the text names the operation, the
// recipients, and the text input. The call is done, so an error is only
// logged.
func (o *Operations) journalHeld(ctx context.Context, row outbox.Row, instance string, op manifest.Operation, input map[string]any) {
	if o.jr == nil {
		return
	}
	text := op.Name
	if to := HeldRecipients(row, op); len(to) > 0 {
		text += " to " + strings.Join(to, ", ")
	}
	if p, err := op.Preview(input); err == nil && p.Text != "" {
		text += ": " + p.Text
	}
	err := o.svc.st.WithTx(ctx, func(tx *sql.Tx) error {
		e := journal.Entry{
			WorkspaceID: row.WorkspaceID, RunID: row.RunID,
			Place: audience.Place{Instance: instance, Room: row.Room}, Ref: row.ID, Text: text,
		}
		if row.Room != "" {
			conv, _, err := o.jr.PlaceConversation(ctx, tx, row.WorkspaceID, instance, row.Room, row.Thread)
			if err != nil {
				return err
			}
			e.ConversationID = conv.ID
		}
		if row.RunID == "" {
			e.OwnerID = row.WorkspaceID
		}
		_, err := o.jr.AppendOutTx(ctx, tx, e)
		return err
	})
	if err != nil {
		o.log.WarnContext(ctx, "journal held call", "outbox_id", row.ID, "run_id", row.RunID, "err", err)
	}
}

// inputLines shows each input as a line "name: value".
func inputLines(in map[string]any) string {
	lines := make([]string, 0, len(in))
	for _, k := range slices.Sorted(maps.Keys(in)) {
		v, ok := in[k].(string)
		if !ok {
			var b strings.Builder
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(in[k]) // it comes from JSON
			v = strings.TrimSpace(b.String())
		}
		lines = append(lines, k+": "+v)
	}
	return strings.Join(lines, "\n")
}

// toolCallError is the end of a tool call with no result. An answer of the
// server is an error of the tool. A refused connection is a call that did not
// go out. The end of each other call is not known.
func toolCallError(ctx context.Context, tool string, err error, mask *redact.Set) error {
	text := shorten(mask.String(err.Error()), maxOpStderr)
	var dial *net.OpError
	if errors.As(err, &dial) && dial.Op == "dial" {
		return fmt.Errorf("%w: %s", ErrNotSent, text)
	}
	out := &CallError{Operation: tool, ExitCode: -1, Stderr: text, TimedOut: true}
	var answer *jsonrpc.Error
	if ctx.Err() == nil && errors.As(err, &answer) && !slices.Contains(localRPCCodes, answer.Code) {
		out.ExitCode, out.TimedOut = 1, false
	}
	return out
}

// localRPCCodes are the errors that the MCP library makes when it loses the
// server: client closing, server closing, and rejected by the transport.
var localRPCCodes = []int64{-32003, -32004, -32005} //nolint:gochecknoglobals // fixed list, never mutated

// toolResult is the structured result of a tool, else its one text that is a
// JSON object or a list, else its texts.
func toolResult(res *mcp.CallToolResult, mask *redact.Set) (CallResult, error) {
	if res.StructuredContent != nil {
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return CallResult{}, err
		}
		return CallResult{Format: manifest.OutputJSON, Output: mask.Bytes(raw)}, nil
	}
	var texts []string
	for _, part := range res.Content {
		switch p := part.(type) {
		case *mcp.TextContent:
			texts = append(texts, p.Text)
		case *mcp.EmbeddedResource:
			if p.Resource != nil && p.Resource.Text != "" {
				texts = append(texts, p.Resource.Text)
			}
		}
	}
	if len(texts) == 1 {
		one := bytes.TrimSpace([]byte(texts[0]))
		if len(one) > 0 && (one[0] == '{' || one[0] == '[') && json.Valid(one) {
			return CallResult{Format: manifest.OutputJSON, Output: mask.Bytes(one)}, nil
		}
	}
	return CallResult{Format: manifest.OutputText, Text: mask.String(strings.Join(texts, "\n"))}, nil
}

// callTarget names one call of one operation: the same argv and the same
// stdin give the same target.
func callTarget(connID, op string, argv []string, stdin []byte) string {
	sum := sha256.Sum256([]byte(strings.Join(argv, "\x00") + "\x00\x00" + string(stdin)))
	return "operation:" + connID + "/" + op + "/" + hex.EncodeToString(sum[:16])
}

// gate applies the state. A person passes ask. A run passes ask when an
// approval of the same call is not used yet; else the run asks for it. A
// page needs the confirmation of the person in the host shell.
func (o *Operations) gate(ctx context.Context, c CallOpts, r Resolved, label string, st manifest.OpState, argv []string, stdin []byte, view ApprovalCall) error {
	switch st {
	case manifest.OpOn:
		if c.StepRequestID != "" {
			return ErrNoApproval
		}
		return nil
	case manifest.OpOff:
		return errOperationOff(c.Operation, r.Slug)
	}
	target := callTarget(r.ID, c.Operation, argv, stdin)
	title := label + " from " + r.Title
	if c.Item != "" {
		title += " for " + c.Item
	}
	title += "?"
	if c.Artifact != nil {
		if c.Artifact.Confirmed {
			return nil
		}
		return &ConfirmError{Operation: c.Operation, Target: target, Title: title, Summary: view.summary()}
	}
	if c.RunID == "" && !c.Agent {
		return nil
	}
	if c.RunID == "" || o.ask == nil {
		return &ApprovalError{Operation: c.Operation}
	}
	if c.StepRequestID == "" {
		if ok, err := o.ask.UseApproval(ctx, c.RunID, target); err != nil || ok {
			return err
		}
	}
	id, err := o.ask.Ask(ctx, ApprovalAsk{RunID: c.RunID, StepRequestID: c.StepRequestID, Target: target, Title: title, Summary: view.summary(), Call: view})
	if err != nil {
		return err
	}
	return &ApprovalError{Operation: c.Operation, RequestID: id}
}

// run starts the program of op. kind is the caller kind of the log line.
func (o *Operations) run(ctx context.Context, kind string, r Resolved, op manifest.Operation, argv []string, stdin []byte, maxOut int) (CallResult, error) {
	env, missing, err := o.svc.Env(ctx, r)
	if err != nil {
		return CallResult{}, err
	}
	o.svc.logMissingSecrets(r.Slug, missing)
	r.folderEnv(env)
	for k, v := range op.Env {
		env[k] = v
	}
	path := r.PathEnv(os.Getenv("PATH"))
	bin := argv[0]
	if dir := r.BinDir(); dir != "" && !strings.Contains(bin, "/") {
		if _, err := os.Stat(filepath.Join(dir, bin)); err == nil {
			bin = filepath.Join(dir, bin)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, op.EffectiveTimeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv[1:]...) //nolint:gosec // argv from a reviewed manifest; no shell
	cmd.Cancel, cmd.WaitDelay = func() error { return cmd.Process.Signal(syscall.SIGTERM) }, opStopWait
	cmd.Dir = r.WorkDir()
	cmd.Env = []string{"PATH=" + path, "HOME=" + os.Getenv("HOME"), "LANG=C.UTF-8", "TMPDIR=" + os.TempDir()}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout capped
	stdout.max = maxOut
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := os.MkdirAll(r.StateDir(), 0o700); err != nil {
		return CallResult{}, err
	}
	start := time.Now()
	err = cmd.Run()
	took := time.Since(start).Milliseconds()
	if stdout.over {
		return CallResult{}, fmt.Errorf("%w: more than %d bytes", ErrOperationTooLong, maxOut)
	}
	if err != nil {
		return CallResult{}, o.callError(ctx, r.ID, op, err, stderr.String())
	}
	res, err := decodeOutput(op, stdout.buf.Bytes())
	if err != nil {
		return CallResult{}, err
	}
	res.TookMS = took
	o.log.InfoContext(ctx, "connector.operation_called", "conn_id", r.ID, "operation", op.Name, "caller_kind", kind, "took_ms", took)
	return res, nil
}

// callError turns a failed operation process into a CallError and logs its
// stderr to the connection log.
func (o *Operations) callError(ctx context.Context, connID string, op manifest.Operation, err error, stderr string) error {
	text := strings.TrimSpace(stderr)
	for _, line := range strings.Split(text, "\n") {
		o.svc.appendLog(connID, "stderr", op.Name+": "+line)
	}
	if ctx.Err() != nil {
		text = fmt.Sprintf("timed out after %s", op.EffectiveTimeout())
	}
	if len(text) > maxOpStderr {
		text = text[:maxOpStderr]
	}
	code := -1
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	switch {
	case text != "":
	case code == ExitLoginNeeded:
		text = "Log in, then run again."
	default:
		text = err.Error()
	}
	return &CallError{Operation: op.Name, ExitCode: code, Stderr: text, TimedOut: ctx.Err() != nil}
}

// decodeOutput parses stdout in the output format of op.
func decodeOutput(op manifest.Operation, out []byte) (CallResult, error) {
	res := CallResult{Format: op.OutputFormat()}
	switch res.Format {
	case manifest.OutputCSV:
		cr := csv.NewReader(bytes.NewReader(out))
		cr.FieldsPerRecord = -1
		recs, err := cr.ReadAll()
		if err != nil {
			return CallResult{}, fmt.Errorf("operation %s: output is not CSV: %w", op.Name, err)
		}
		rows := &Rows{Columns: []string{}, Values: [][]string{}}
		if len(recs) > 0 {
			rows.Columns, rows.Values = recs[0], recs[1:]
		}
		res.Rows = rows
	case manifest.OutputJSON:
		if t := bytes.TrimSpace(out); len(t) > 0 {
			if !json.Valid(t) {
				return CallResult{}, fmt.Errorf("operation %s: output is not JSON", op.Name)
			}
			res.Output = t
		}
	default:
		res.Text = string(out)
	}
	return res, nil
}

// settledOutput is the output of a call that goes back on a request: the
// JSON output, the rows of a CSV output, or the text as a JSON string. An
// output above 16 KiB is left out.
func settledOutput(res CallResult) json.RawMessage {
	var out json.RawMessage
	switch {
	case len(res.Output) > 0:
		out = res.Output
	case res.Rows != nil:
		b, _ := json.Marshal(res.Rows) // plain value types always encode
		out = b
	case res.Text != "":
		b, _ := json.Marshal(res.Text) // a string always encodes
		out = b
	}
	if len(out) > maxSettledOutput {
		return nil
	}
	return out
}

// capped is a writer that keeps max bytes and reports more.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		return 0, io.ErrShortWrite
	}
	return c.buf.Write(p)
}

// errOperationOff is the refusal of a call of an operation in state off.
func errOperationOff(operation, slug string) error {
	return fmt.Errorf("%w: %s of %s; the user can turn it on in the connection settings", ErrOperationOff, operation, slug)
}

// notKit is the error of a call on a connection that the run cannot use.
func notKit(r Resolved) error {
	return &NotKitError{ID: r.ID, Slug: r.Slug, Title: r.Title}
}

// shorten cuts s to n bytes at a character boundary and marks the cut.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
