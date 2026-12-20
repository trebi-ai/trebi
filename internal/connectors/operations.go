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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
)

var (
	ErrNoOperation      = errors.New("operation not found")
	ErrOperationOff     = errors.New("operation is off")
	ErrNotReadOnly      = errors.New("operation is not read-only")
	ErrConnectorNotKit  = errors.New("the run has no access to this connection")
	ErrOperationTooLong = errors.New("operation output is too large")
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
// characters.
type CallError struct {
	Operation string
	ExitCode  int
	Stderr    string
}

func (e *CallError) Error() string {
	return fmt.Sprintf("operation %s failed (exit %d): %s", e.Operation, e.ExitCode, e.Stderr)
}

// maxOpOutput caps the stdout of one call. CallOpts.MaxOutput can raise it.
const maxOpOutput = 10 << 20

// maxOpStderr caps the stderr text in a CallError.
const maxOpStderr = 2000

// maxConfirmSummary caps the summary text of a ConfirmError.
const maxConfirmSummary = 300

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
}

// summary is the text of the approval form in user words: the recipients,
// then the start of the text of the call.
func (a ApprovalCall) summary() string {
	var lines []string
	if len(a.Recipients) > 0 {
		lines = append(lines, "To: "+strings.Join(a.Recipients, ", "))
	}
	if a.Text != "" {
		lines = append(lines, shorten(a.Text, maxConfirmSummary))
	}
	return strings.Join(lines, "\n")
}

// RunKit reads the connections that a run can use.
type RunKit interface {
	RunAccess(ctx context.Context, runID string) runs.Access
}

// GrantError is a write call on a connection that the run can only read.
type GrantError struct {
	Title, Slug, Operation string
}

func (e *GrantError) Error() string {
	return fmt.Sprintf("%s started this run, so the run can only read it. %q changes it. To allow changes, add %s to the connectors of the job or agent.", e.Title, e.Operation, e.Slug)
}

func (e *GrantError) Unwrap() error { return ErrConnectorNotKit }

// Operations runs the named operations of a connection (D13).
type Operations struct {
	svc   *Service
	kit   RunKit
	ask   Asker
	sends SendGate
	queue HeldQueue
	jr    *journal.Service
	log   *slog.Logger
}

// HeldQueue stores a held call. The outbox is the queue.
type HeldQueue interface {
	Enqueue(ctx context.Context, r outbox.Row) (outbox.Row, error)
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

// OperationView is one operation with its effective state.
type OperationView struct {
	manifest.Operation
	State   manifest.OpState `json:"state"`
	Default manifest.OpState `json:"default_state"`
}

// List returns the operations of a connection.
func (o *Operations) List(_ context.Context, ws, ref string) ([]OperationView, error) {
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
	for _, t := range o.svc.inspectedTools(r) {
		out = append(out, OperationView{Operation: manifest.Operation{Name: t.Name, Label: cmp.Or(t.Title, t.Name), Description: t.Description}, State: c.toolState(t.Name), Default: manifest.OpOn})
	}
	return out, nil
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
// stdout in bytes; the default is 10 MiB.
type CallOpts struct {
	Workspace       string
	Connection      string
	Operation       string
	Input           map[string]any
	RunID           string
	Agent           bool
	RequireReadOnly bool
	MaxOutput       int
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
	r, err := o.svc.Resolve(c.Connection, c.Workspace)
	if err != nil {
		return CallResult{}, err
	}
	var access runs.Access
	checked := c.RunID != "" && o.kit != nil
	if checked {
		access = o.kit.RunAccess(ctx, c.RunID)
		if !access.InKit(r.ID, r.Slug) && !access.Granted(r.ID, r.Slug) {
			return CallResult{}, notKit(r)
		}
	}
	op, ok := r.Manifest.Operation(c.Operation)
	if !ok {
		return CallResult{}, fmt.Errorf("%w: %s has no operation %s", ErrNoOperation, r.Slug, c.Operation)
	}
	if checked && !access.Allows(r.ID, r.Slug, op.ReadOnly) {
		return CallResult{}, &GrantError{Title: r.Title, Slug: r.Slug, Operation: cmp.Or(op.Label, op.Name)}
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

// heldCall is the stored form of a held operation call.
type heldCall struct {
	Connection string         `json:"connection"`
	Operation  string         `json:"operation"`
	Input      map[string]any `json:"input,omitempty"`
}

// Register installs the sender of held operation calls on ob. A release is
// the approval, so the sender skips the ask state. It runs the call once.
func (o *Operations) Register(ob *outbox.Service) {
	ob.Register(outbox.KindOperation, operationSender{o}, outbox.Policy{Base: time.Minute, Max: time.Minute, Attempts: 1})
}

// Sender returns the outbox sender of held operation calls.
func (o *Operations) Sender() outbox.Sender { return operationSender{o} }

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
// A recipient that the input leaves out counts as one unknown target. The To,
// Cc, and Bcc headers of a recipient mime input count as address targets.
func (o *Operations) checkRecipients(ctx context.Context, c CallOpts, r Resolved, op manifest.Operation) error {
	if op.Recipient == nil || c.Caller == nil || o.sends == nil {
		return nil
	}
	values, err := op.RecipientValues(c.Input)
	if err != nil {
		return err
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
	policy, v, err := o.sends.CheckSend(ctx, c.Workspace, c.Caller.Sender, targets)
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

func (s operationSender) Deliver(ctx context.Context, row outbox.Row) error {
	var h heldCall
	if err := json.Unmarshal(row.Parts, &h); err != nil {
		return outbox.Permanent{Err: fmt.Errorf("held call: %w", err)}
	}
	o := s.ops
	r, err := o.svc.Resolve(h.Connection, row.WorkspaceID)
	if err != nil {
		return outbox.Permanent{Err: err}
	}
	op, ok := r.Manifest.Operation(h.Operation)
	if !ok {
		return outbox.Permanent{Err: fmt.Errorf("%w: %s has no operation %s", ErrNoOperation, r.Slug, h.Operation)}
	}
	conn, err := o.svc.Lookup(r.ID)
	if err != nil {
		return outbox.Permanent{Err: err}
	}
	if conn.opState(op) == manifest.OpOff {
		return outbox.Permanent{Err: fmt.Errorf("%w: %s of %s; the user can turn it on in the connection settings", ErrOperationOff, h.Operation, r.Slug)}
	}
	argv, err := op.Argv(h.Input)
	if err != nil {
		return outbox.Permanent{Err: err}
	}
	stdin, err := op.StdinBytes(h.Input)
	if err != nil {
		return outbox.Permanent{Err: err}
	}
	if _, err = o.run(ctx, "person", r, op, argv, stdin, maxOpOutput); err != nil {
		return err
	}
	o.journalHeld(ctx, row, r.ID, op, h.Input)
	return nil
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
		return nil
	case manifest.OpOff:
		return fmt.Errorf("%w: %s of %s; the user can turn it on in the connection settings", ErrOperationOff, c.Operation, r.Slug)
	}
	target := callTarget(r.ID, c.Operation, argv, stdin)
	title := fmt.Sprintf("%s from %s?", label, r.Title)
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
	ok, err := o.ask.UseApproval(ctx, c.RunID, target)
	if err != nil || ok {
		return err
	}
	id, err := o.ask.Ask(ctx, ApprovalAsk{RunID: c.RunID, Target: target, Title: title, Summary: view.summary(), Call: view})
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
	if text == "" {
		text = err.Error()
	}
	return &CallError{Operation: op.Name, ExitCode: code, Stderr: text}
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

// notKit is the error of a call on a connection that the run cannot use.
func notKit(r Resolved) error {
	return fmt.Errorf("%w: %s. Add %s to the connectors of the job or agent", ErrConnectorNotKit, r.Title, r.Slug)
}

// shorten cuts s to n bytes at a character boundary and marks the cut.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
