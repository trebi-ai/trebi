// Package requests owns the decision points that a job run opens for a
// person. The run parks; the answer resumes its session.
package requests

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
)

type Type string

const (
	TypeConfirm Type = "confirm"
	TypeReview  Type = "review"
	TypeChoose  Type = "choose"
	TypeForm    Type = "form"
	// TypeSecret asks the user to type a secret value. The daemon makes it
	// for the secret source only, and the value never goes through a request.
	TypeSecret Type = "secret"
	// TypeItems takes one answer for each item of a list. Only an ask step
	// makes it.
	TypeItems Type = "items"
)

type Decision string

const (
	DecisionApprove Decision = "approve"
	DecisionEdit    Decision = "edit"
	DecisionReject  Decision = "reject"
	DecisionRespond Decision = "respond"
	DecisionChoose  Decision = "choose"
	DecisionSubmit  Decision = "submit"
	DecisionExpired Decision = "expired"
	// DecisionAllowOnce and DecisionAllowRun answer a secret exec approval.
	// The first covers the next command. The second covers the run.
	DecisionAllowOnce Decision = "allow_once"
	DecisionAllowRun  Decision = "allow_run"
)

type Status string

const (
	StatusPending   Status = "pending"
	StatusAnswered  Status = "answered"
	StatusExpired   Status = "expired"
	StatusDismissed Status = "dismissed"
	StatusCancelled Status = "cancelled"
)

type DeliveryState string

const (
	DeliveryNone      DeliveryState = "none"
	DeliveryClaimed   DeliveryState = "claimed"
	DeliveryDelivered DeliveryState = "delivered"
	DeliveryFailed    DeliveryState = "failed"
)

// ActionsState tells whether the calls of the answer still run. It is empty
// when the answer plans no call.
type ActionsState string

const (
	// ActionsRunning: a call of the answer is not final, so the run waits.
	ActionsRunning ActionsState = "running"
	// ActionsDone: each call of the answer is final, so the run can continue.
	ActionsDone ActionsState = "done"
)

// Who answered, and through which surface.
const (
	ByUser      = "user"
	ByAssistant = "assistant"
	ViaUI       = "ui"
	ViaCLI      = "cli"
	ViaEmail    = "email"
	ViaAsst     = "assistant"
	ViaDaemon   = "daemon"
)

var (
	ErrNotFound = errors.New("request not found")
	ErrClosed   = errors.New("request is closed")
	ErrConflict = errors.New("request revision changed")
	ErrNotRun   = errors.New("only a job run can create a request")
	ErrRunToken = errors.New("a job run cannot answer a request")
	ErrPlan     = errors.New("requests need Trebi Pro")
	ErrInvalid  = errors.New("invalid request")
	// ErrStepRun refuses a request of a command step: the steps do not wait
	// for its answer.
	ErrStepRun = errors.New(`a command step cannot ask a person. Add an "Ask a person" step before it`)
	// ErrPersonOnly refuses an approval of a send to people by the
	// assistant or by a mail reply. It also refuses the pick of an action
	// that sends to people.
	ErrPersonOnly = errors.New("only the person can approve a send to people")
)

// actionID is the shape of the id of an action.
var actionID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// OperationTargetPrefix starts the target of an operation approval form.
// Only Trebi makes a form with it.
const OperationTargetPrefix = "operation:"

const (
	// TextPlaceholder in a string input of a call gets the final text.
	TextPlaceholder = "{{text}}"
	// HTMLPlaceholder in a string input of a call gets the final text as HTML.
	HTMLPlaceholder = "{{html}}"
)

// FieldError is a validation failure on one field. It wraps ErrInvalid.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }

func (e *FieldError) Unwrap() error { return ErrInvalid }

func invalid(field, format string, args ...any) error {
	return &FieldError{Field: field, Reason: fmt.Sprintf(format, args...)}
}

type Draft struct {
	Format string `json:"format"` // text | markdown
	Text   string `json:"text"`
}

type Option struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	// Group is a short label that the UI shows as a chip, such as "First
	// mail". Draft is the text that the person can change. Calls maps the
	// id of an action to the call of that action for this option.
	Group string          `json:"group,omitempty"`
	Draft *Draft          `json:"draft,omitempty"`
	Calls map[string]Call `json:"calls,omitempty"`
}

// Action is one button of a review form or a choose form. Detail is one line
// under the button. Call is the call that Trebi runs when the person picks
// the action (a review form only); an action with no call runs nothing.
// Pace puts the calls of the action into one outbox batch with that pace.
// Sends is set by Trebi: a call of the action messages people, so only the
// person can pick it.
type Action struct {
	ID      string           `json:"id"`
	Label   string           `json:"label"`
	Detail  string           `json:"detail,omitempty"`
	Default bool             `json:"default,omitempty"`
	Call    *Call            `json:"call,omitempty"`
	Pace    *outbox.PaceSpec `json:"pace,omitempty"`
	Sends   bool             `json:"sends,omitempty"`
}

// Call is the operation call that an approval form covers, or that an action
// binds. Connection and Operation name the call; Input is its input. Trebi
// sets the other fields. Sends is true when the operation has a recipient,
// and RecipientKind is the kind of that recipient. From is the account of
// the connection. Outside lists the recipients that are not in the contacts
// of the job. Thread is display text that a job sets for a request action.
type Call struct {
	Connection      string         `json:"connection"`
	Operation       string         `json:"operation"`
	Input           map[string]any `json:"input,omitempty"`
	ConnectionID    string         `json:"connection_id,omitempty"`
	ConnectionTitle string         `json:"connection_title,omitempty"`
	OperationLabel  string         `json:"operation_label,omitempty"`
	Recipients      []string       `json:"recipients,omitempty"`
	Outside         []string       `json:"outside,omitempty"`
	Subject         string         `json:"subject,omitempty"`
	Text            string         `json:"text,omitempty"`
	TextFormat      string         `json:"text_format,omitempty"`
	Sends           bool           `json:"sends,omitempty"`
	RecipientKind   string         `json:"recipient_kind,omitempty"`
	From            string         `json:"from,omitempty"`
	Thread          string         `json:"thread,omitempty"`
}

// bare drops the fields that Trebi sets, so a caller cannot supply them.
func (c Call) bare() Call {
	c.ConnectionID, c.ConnectionTitle, c.OperationLabel = "", "", ""
	c.Recipients, c.Outside, c.Subject = nil, nil, ""
	c.Text, c.TextFormat, c.Sends, c.RecipientKind, c.From = "", "", false, "", ""
	return c
}

// hasPlaceholder reports whether a top-level string input of the call is a
// placeholder for the final text.
func (c Call) hasPlaceholder() bool {
	for _, v := range c.Input {
		if s, ok := v.(string); ok && (s == TextPlaceholder || s == HTMLPlaceholder) {
			return true
		}
	}
	return false
}

// validate checks a call that an action binds. path is the field path of the
// call. draft is the text of the form or of the option: a placeholder in the
// input needs it.
func (c Call) validate(path string, draft *Draft) error {
	if utf8.RuneCountInString(c.Thread) > maxThread {
		return invalid(path+".thread", "is longer than %d characters", maxThread)
	}
	if draft == nil && c.hasPlaceholder() {
		return invalid(path, "has a placeholder, so the form or the option needs a draft")
	}
	return nil
}

type Payload struct {
	Draft   *Draft          `json:"draft,omitempty"`
	Options []Option        `json:"options,omitempty"`
	Multi   bool            `json:"multi,omitempty"`
	Schema  json.RawMessage `json:"schema,omitempty"`
	// Secret describes a secret request or a secret approval. It holds no value.
	Secret *secrets.Ask `json:"secret,omitempty"`
	// Operation is the call that an operation approval form covers.
	Operation *Call `json:"operation,omitempty"`
	// Actions are the actions of a review form or a choose form.
	Actions []Action `json:"actions,omitempty"`
	// Items are the rows of an items form, and Fields are the texts of each
	// row that the person can change. With Partial, a row with no decision
	// counts as rejected.
	Items   []Item      `json:"items,omitempty"`
	Fields  []ItemField `json:"fields,omitempty"`
	Partial bool        `json:"partial,omitempty"`
}

// Item is one row of an items form. The one row of a single draft has no
// label.
type Item struct {
	ID     string      `json:"id"`
	Label  string      `json:"label,omitempty"`
	Values []ItemValue `json:"values,omitempty"`
}

// ItemValue is one value of an item as text.
type ItemValue struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// ItemField is one text that the person can change in each item.
type ItemField struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Multiline bool   `json:"multiline,omitempty"`
}

// ItemAnswer is the answer to one item. Fields holds only the changed texts.
type ItemAnswer struct {
	Decision Decision          `json:"decision"`
	Fields   map[string]string `json:"fields,omitempty"`
}

// FormAnswer is the answer of a person to one form. Action is the id of the
// action that the person picked. Edits maps the id of a chosen option to its
// changed text.
type FormAnswer struct {
	Decision Decision          `json:"decision"`
	Text     string            `json:"text,omitempty"`
	Message  string            `json:"message,omitempty"`
	Choices  []string          `json:"choices,omitempty"`
	Values   json.RawMessage   `json:"values,omitempty"`
	Note     string            `json:"note,omitempty"`
	Action   string            `json:"action,omitempty"`
	Edits    map[string]string `json:"edits,omitempty"`
}

// FormAnswerIn is the answer to the form at Idx.
type FormAnswerIn struct {
	Idx int `json:"idx"`
	FormAnswer
}

// Answered tells who closed a request, through which surface, and when.
type Answered struct {
	By  string    `json:"by"`
	Via string    `json:"via"`
	At  time.Time `json:"at"`
}

// ResultStatus is the state of one call that the answer of a form planned.
type ResultStatus string

const (
	ResultPlanned  ResultStatus = "planned" // the answer picked the call
	ResultQueued   ResultStatus = "queued"  // the outbox holds the call
	ResultDone     ResultStatus = "done"
	ResultFailed   ResultStatus = "failed"
	ResultCanceled ResultStatus = "canceled"
	ResultRefused  ResultStatus = "refused" // Trebi did not queue the call
)

// Final reports whether the call ended: done, failed, canceled, or refused.
func (s ResultStatus) Final() bool {
	return s == ResultDone || s == ResultFailed || s == ResultCanceled || s == ResultRefused
}

// ActionResult is the state of one call that the answer of a form planned.
// Option is the option of a choose form that the call is for. Batch is the
// id of the outbox batch of the call. At is the time at which the status
// became final.
type ActionResult struct {
	Option          string          `json:"option,omitempty"`
	Action          string          `json:"action"`
	Connection      string          `json:"connection"`
	ConnectionTitle string          `json:"connection_title,omitempty"`
	Operation       string          `json:"operation"`
	OperationLabel  string          `json:"operation_label,omitempty"`
	Recipients      []string        `json:"recipients,omitempty"`
	Status          ResultStatus    `json:"status"`
	OutboxID        string          `json:"outbox_id,omitempty"`
	Batch           string          `json:"batch,omitempty"`
	Error           string          `json:"error,omitempty"`
	Output          json.RawMessage `json:"output,omitempty"`
	At              *time.Time      `json:"at,omitempty"`
}

// Form is one question of a request. Each form has its own type, payload,
// and answer.
type Form struct {
	Idx          int         `json:"idx"`
	Type         Type        `json:"type"`
	Title        string      `json:"title"`
	Summary      string      `json:"summary,omitempty"`
	Target       string      `json:"target,omitempty"`
	Payload      Payload     `json:"payload"`
	Allow        []Decision  `json:"allow"`
	ReportKind   string      `json:"report_kind,omitempty"`
	ReportSHA256 string      `json:"report_sha256,omitempty"`
	Answer       *FormAnswer `json:"answer,omitempty"`
	// UsedAt is set when a call spent the approval of this form.
	UsedAt *time.Time `json:"used_at,omitempty"`
	// Results are the calls that the picked action planned, one for each.
	Results []ActionResult `json:"results,omitempty"`
}

type Request struct {
	ID              string        `json:"id"`
	RunID           string        `json:"run_id"`
	WorkspaceID     string        `json:"workspace"`
	JobID           string        `json:"job_id"`
	JobName         string        `json:"job_name"`
	Kind            string        `json:"kind"`
	SessionID       string        `json:"session_id,omitempty"`
	Harness         string        `json:"harness,omitempty"`
	Runtime         string        `json:"runtime,omitempty"`
	WorkingDir      string        `json:"working_dir,omitempty"`
	ConversationKey string        `json:"conversation_key,omitempty"`
	ConversationID  string        `json:"conversation_id,omitempty"`
	Title           string        `json:"title"`
	Summary         string        `json:"summary,omitempty"`
	Turn            int           `json:"turn"`
	Forms           []Form        `json:"forms"`
	Status          Status        `json:"status"`
	Answered        *Answered     `json:"answered,omitempty"`
	ExpiresAt       *time.Time    `json:"expires_at,omitempty"`
	DeliveryState   DeliveryState `json:"delivery_state"`
	ClaimedAt       *time.Time    `json:"-"`
	DeliveryPath    string        `json:"delivery_path,omitempty"`
	DeliveredRunID  string        `json:"delivered_run_id,omitempty"`
	DeliveredTurn   int           `json:"delivered_turn,omitempty"`
	DeliveryError   string        `json:"delivery_error,omitempty"`
	// ActionsState is "running" while a call of the answer is not final,
	// and "done" after that. It is empty when the answer plans no call.
	ActionsState ActionsState `json:"actions_state,omitempty"`
	// Payment says that the request is about money: a payment or an order.
	Payment bool `json:"payment,omitempty"`
	// Urgent says that the agent marks the request urgent.
	Urgent    bool      `json:"urgent,omitempty"`
	Source    string    `json:"source,omitempty"` // "" from a run, else a Source constant
	HopID     string    `json:"hop_id,omitempty"`
	TraceID   string    `json:"trace_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Revision  int       `json:"revision"`
}

const (
	maxTitle   = 200
	maxText    = 256 << 10
	maxOptions = 50
	maxForms   = 10
	maxActions = 5
	// maxOptionText is the size of the draft of one option.
	maxOptionText = 64 << 10
	maxDetail     = 200 // characters of the detail of an action
	maxGroup      = 40  // characters of the group of an option
	maxThread     = 300 // characters of the thread of a call
	// maxItemsText is the size of all the texts of an items form.
	maxItemsText = 1 << 20
)

// decisions lists what each type supports, in display order.
func (t Type) decisions() []Decision {
	switch t {
	case TypeConfirm:
		return []Decision{DecisionApprove, DecisionReject, DecisionRespond}
	case TypeReview:
		return []Decision{DecisionApprove, DecisionEdit, DecisionReject, DecisionRespond}
	case TypeChoose:
		return []Decision{DecisionChoose, DecisionReject, DecisionRespond}
	case TypeForm:
		return []Decision{DecisionSubmit, DecisionReject, DecisionRespond}
	case TypeSecret, TypeItems:
		return []Decision{DecisionSubmit, DecisionReject}
	}
	return nil
}

// Open reports whether the request still waits for a person.
func (r Request) Open() bool { return r.Status == StatusPending }

// YesNo reports whether approve or reject answers the whole open request
// with no other input.
func (r Request) YesNo() bool {
	if !r.Open() || len(r.Forms) != 1 {
		return false
	}
	f := r.Forms[0]
	return f.Type == TypeConfirm && len(f.Payload.Actions) == 0 &&
		slices.Contains(f.Allow, DecisionApprove) && slices.Contains(f.Allow, DecisionReject)
}

// Validate checks the request title and each form. It fills the Allow list
// of a form with the type default when it is empty.
func (r *Request) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return invalid("title", "is required")
	}
	if len(r.Title) > maxTitle {
		return invalid("title", "is longer than %d bytes", maxTitle)
	}
	if len(r.Forms) == 0 {
		return invalid("forms", "needs at least one form")
	}
	if len(r.Forms) > maxForms {
		return invalid("forms", "has more than %d forms", maxForms)
	}
	for i := range r.Forms {
		err := r.Forms[i].validateSource(r.Source)
		if err == nil {
			err = r.Forms[i].Validate()
		}
		if err != nil {
			var fe *FieldError
			if errors.As(err, &fe) {
				return invalid(fmt.Sprintf("forms[%d].%s", r.Forms[i].Idx, fe.Field), "%s", fe.Reason)
			}
			return err
		}
	}
	return nil
}

// ValidateAnswers checks that in has exactly one valid answer for each form.
func (r *Request) ValidateAnswers(in []FormAnswerIn) error {
	byIdx := map[int]FormAnswerIn{}
	var problems []string
	for _, a := range in {
		if _, dup := byIdx[a.Idx]; dup {
			problems = append(problems, fmt.Sprintf("form %d is answered twice", a.Idx))
		}
		byIdx[a.Idx] = a
	}
	for _, f := range r.Forms {
		a, ok := byIdx[f.Idx]
		if !ok {
			problems = append(problems, fmt.Sprintf("form %d has no answer", f.Idx))
			continue
		}
		delete(byIdx, f.Idx)
		if err := a.ValidateFor(f); err != nil {
			problems = append(problems, fmt.Sprintf("form %d: %v", f.Idx, err))
		}
	}
	for idx := range byIdx {
		problems = append(problems, fmt.Sprintf("form %d does not exist", idx))
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return invalid("forms", "%s", strings.Join(problems, "; "))
	}
	return nil
}

// refusesSubmit reports whether an answer submits a secret form. Only the
// daemon closes a secret form that way.
func (r *Request) refusesSubmit(in []FormAnswerIn) bool {
	for _, a := range in {
		if a.Decision != DecisionSubmit {
			continue
		}
		for _, f := range r.Forms {
			if f.Idx == a.Idx && f.Type == TypeSecret {
				return true
			}
		}
	}
	return false
}

// planActions plans the calls of the answers: one result in state planned
// for each call that the picked action of an answer binds. The key is the
// index of the form.
func (r Request) planActions(in []FormAnswerIn) map[int][]ActionResult {
	plan := map[int][]ActionResult{}
	for _, a := range in {
		for _, f := range r.Forms {
			if f.Idx != a.Idx {
				continue
			}
			if res := f.plan(a.FormAnswer); len(res) > 0 {
				plan[f.Idx] = res
			}
		}
	}
	return plan
}

// Validate checks the type, the payload, and the allowed decisions. It fills
// Allow with the type default when it is empty.
func (f *Form) Validate() error {
	supported := f.Type.decisions()
	if supported == nil {
		return invalid("type", "must be confirm, review, choose, or form")
	}
	if strings.TrimSpace(f.Title) == "" {
		return invalid("title", "is required")
	}
	if len(f.Title) > maxTitle {
		return invalid("title", "is longer than %d bytes", maxTitle)
	}
	if err := f.Payload.validate(f.Type); err != nil {
		return err
	}
	if len(f.Allow) == 0 {
		f.Allow = supported
		return nil
	}
	for _, d := range f.Allow {
		execDecision := d == DecisionAllowOnce || d == DecisionAllowRun
		if execDecision && f.Type == TypeConfirm && f.Payload.Secret != nil {
			continue
		}
		if !slices.Contains(supported, d) {
			return invalid("allow", "%s is not a decision of a %s form", d, f.Type)
		}
	}
	if len(f.Payload.Actions) > 0 && !f.allowsAction() {
		want := "approve or edit"
		if f.Type == TypeChoose {
			want = "choose"
		}
		return invalid("allow", "a form with actions must allow %s", want)
	}
	return nil
}

// allowsAction reports whether Allow has a decision that picks an action of
// the form.
func (f Form) allowsAction() bool {
	if f.Type == TypeChoose {
		return slices.Contains(f.Allow, DecisionChoose)
	}
	return slices.Contains(f.Allow, DecisionApprove) || slices.Contains(f.Allow, DecisionEdit)
}

// plan lists the calls that the action of answer a binds, as results in
// state planned: the call of the action, or the call of each chosen option
// for the action.
func (f Form) plan(a FormAnswer) []ActionResult {
	p := f.Payload
	var out []ActionResult
	for _, bc := range p.calls() {
		res := ActionResult{
			Action: p.Actions[bc.action].ID, Connection: bc.call.ConnectionID, ConnectionTitle: bc.call.ConnectionTitle,
			Operation: bc.call.Operation, OperationLabel: bc.call.OperationLabel, Recipients: bc.call.Recipients,
			Status: ResultPlanned,
		}
		if bc.option >= 0 {
			res.Option = p.Options[bc.option].ID
			if !slices.Contains(a.Choices, res.Option) {
				continue
			}
		}
		if res.Action != a.Action {
			continue
		}
		if res.Connection == "" {
			res.Connection = bc.call.Connection // no runner checked the call
		}
		out = append(out, res)
	}
	return out
}

// validateSource refuses a form that its source did not make: a secret
// form outside the secret source, and an operation form or an operation
// target outside the operation source, or an items form outside a step.
func (f Form) validateSource(source string) error {
	if f.Type == TypeItems && source != SourceStep {
		return invalid("type", "only an ask step makes a form of items")
	}
	if (f.Type == TypeSecret || f.Payload.Secret != nil) && source != SourceSecret {
		return invalid("secret", "only the daemon makes a secret form")
	}
	if source == SourceOperation {
		return nil
	}
	if f.Payload.Operation != nil {
		return invalid("operation", "only Trebi makes an operation form")
	}
	if strings.HasPrefix(f.Target, OperationTargetPrefix) {
		return invalid("target", "the prefix operation: is for Trebi only")
	}
	return nil
}

func (p Payload) validate(t Type) error {
	if p.Secret != nil && t != TypeSecret && t != TypeConfirm {
		return invalid("secret", "is only for a secret form or a confirm form")
	}
	if t == TypeSecret {
		if p.Secret == nil || len(p.Secret.Names) != 1 {
			return invalid("secret", "needs one name")
		}
	}
	if err := p.validateFields(t); err != nil {
		return err
	}
	switch t {
	case TypeReview:
		if err := p.Draft.validate(); err != nil {
			return err
		}
	case TypeChoose:
		if err := validateOptions(p.Options); err != nil {
			return err
		}
	case TypeForm:
		_, err := ParseSchema(p.Schema)
		return err
	case TypeItems:
		return p.validateItems()
	default:
		return nil
	}
	return p.validateActions(t)
}

// validateFields refuses a field on a form type that does not take it.
func (p Payload) validateFields(t Type) error {
	if p.Draft != nil && t != TypeReview {
		return invalid("draft", "is only for a review form")
	}
	if len(p.Options) > 0 && t != TypeChoose {
		return invalid("options", "are only for a choose form")
	}
	if len(p.Schema) > 0 && t != TypeForm {
		return invalid("schema", "is only for a form of type form")
	}
	if len(p.Actions) > 0 && t != TypeReview && t != TypeChoose {
		return invalid("actions", "are only for a review form or a choose form")
	}
	if (len(p.Items) > 0 || len(p.Fields) > 0 || p.Partial) && t != TypeItems {
		return invalid("items", "are only for a form of items")
	}
	return nil
}

// validateItems checks the rows of an items form.
func (p Payload) validateItems() error {
	if n := len(p.Items); n == 0 || n > job.MaxAskItems {
		return invalid("items", "needs 1 to %d entries", job.MaxAskItems)
	}
	seen, size := map[string]bool{}, 0
	for i, it := range p.Items {
		switch {
		case it.ID == "" || it.Label == "" && len(p.Items) > 1:
			return invalid(fmt.Sprintf("items[%d]", i), "needs an id and a label")
		case seen[it.ID]:
			return invalid(fmt.Sprintf("items[%d].id", i), "%q is used twice", it.ID)
		}
		seen[it.ID] = true
		size += len(it.Label)
		for _, v := range it.Values {
			size += len(v.Name) + len(v.Text)
		}
	}
	if size > maxItemsText {
		return invalid("items", "are longer than %d bytes", maxItemsText)
	}
	return nil
}

// validateActions checks the actions of the form, the options, and each call
// that an action binds.
func (p Payload) validateActions(t Type) error {
	ids, err := p.validateActionList(t)
	if err != nil {
		return err
	}
	for i := range p.Options {
		if err := p.Options[i].validate(i, ids); err != nil {
			return err
		}
	}
	for _, bc := range p.calls() {
		if err := bc.call.validate(bc.path, bc.draft); err != nil {
			return err
		}
	}
	return nil
}

// validateActionList checks the actions of the form. The first action is the
// default when no action is. It returns the ids of the actions.
func (p Payload) validateActionList(t Type) (map[string]bool, error) {
	if len(p.Actions) > maxActions {
		return nil, invalid("actions", "has more than %d entries", maxActions)
	}
	ids, def := map[string]bool{}, -1
	for i, a := range p.Actions {
		if err := a.validate(i, ids, t); err != nil {
			return nil, err
		}
		if a.Default {
			if def >= 0 {
				return nil, invalid("actions", "at most one action can be the default")
			}
			def = i
		}
		ids[a.ID] = true
	}
	if len(p.Actions) > 0 && def < 0 {
		p.Actions[0].Default = true
	}
	return ids, nil
}

// validate checks the action at index i of a form of type t. ids are the ids
// of the actions before it.
func (a Action) validate(i int, ids map[string]bool, t Type) error {
	path := fmt.Sprintf("actions[%d]", i)
	switch {
	case !actionID.MatchString(a.ID):
		return invalid(path+".id", "must start with a letter, use lower-case letters, digits, or _, and have at most 32 characters")
	case ids[a.ID]:
		return invalid(path+".id", "%q is used twice", a.ID)
	case strings.TrimSpace(a.Label) == "":
		return invalid(path+".label", "is required")
	case utf8.RuneCountInString(a.Detail) > maxDetail:
		return invalid(path+".detail", "is longer than %d characters", maxDetail)
	case a.Call != nil && t == TypeChoose:
		return invalid(path+".call", "is only for an action of a review form")
	}
	if a.Pace == nil {
		return nil
	}
	// The shape only: the zone of the user applies at the start of the calls.
	if _, err := a.Pace.Parse("UTC"); err != nil {
		return invalid(path+".pace", "%s", err)
	}
	return nil
}

// validate checks the group, the draft, and the calls of the option at index
// i. ids are the ids of the actions of the form.
func (o Option) validate(i int, ids map[string]bool) error {
	path := fmt.Sprintf("options[%d]", i)
	if utf8.RuneCountInString(o.Group) > maxGroup {
		return invalid(path+".group", "is longer than %d characters", maxGroup)
	}
	if o.Draft != nil {
		if err := o.Draft.validate(); err != nil {
			var fe *FieldError
			if errors.As(err, &fe) {
				return invalid(path+"."+fe.Field, "%s", fe.Reason)
			}
			return err
		}
		if len(o.Draft.Text) > maxOptionText {
			return invalid(path+".draft.text", "is longer than %d bytes", maxOptionText)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(o.Calls)) {
		if !ids[id] {
			return invalid(path+".calls."+id, "is not an action of this form")
		}
	}
	return nil
}

// boundCall is one call that an action of a form binds.
type boundCall struct {
	path   string // the field path of the call in the form
	action int    // the index of the action
	option int    // the index of the option, or -1 for the call of the action
	call   Call
	draft  *Draft // the text that a placeholder of the call takes
}

// calls lists each call that an action of the form binds, in the order of
// the actions.
func (p Payload) calls() []boundCall {
	out := make([]boundCall, 0, len(p.Actions))
	for i, a := range p.Actions {
		if a.Call != nil {
			out = append(out, boundCall{path: fmt.Sprintf("actions[%d].call", i), action: i, option: -1, call: *a.Call, draft: p.Draft})
		}
	}
	for i := range p.Options {
		for j, a := range p.Actions {
			if c, ok := p.Options[i].Calls[a.ID]; ok {
				out = append(out, boundCall{
					path: fmt.Sprintf("options[%d].calls.%s", i, a.ID), action: j, option: i, call: c, draft: p.Options[i].Draft,
				})
			}
		}
	}
	return out
}

// setCall stores c as the call of bc.
func (p *Payload) setCall(bc boundCall, c Call) {
	if bc.option < 0 {
		p.Actions[bc.action].Call = &c
		return
	}
	p.Options[bc.option].Calls[p.Actions[bc.action].ID] = c
}

// action is the action of the form with that id.
func (p Payload) action(id string) (Action, bool) {
	for _, a := range p.Actions {
		if a.ID == id {
			return a, true
		}
	}
	return Action{}, false
}

// option is the option of the form with that id.
func (p Payload) option(id string) (Option, bool) {
	for _, o := range p.Options {
		if o.ID == id {
			return o, true
		}
	}
	return Option{}, false
}

// validate checks a review draft and sets the default format.
func (d *Draft) validate() error {
	if d == nil {
		return invalid("draft", "is required for a review form")
	}
	if d.Format == "" {
		d.Format = "text"
	}
	if d.Format != "text" && d.Format != "markdown" {
		return invalid("draft.format", "must be text or markdown")
	}
	if len(d.Text) > maxText {
		return invalid("draft.text", "is longer than %d bytes", maxText)
	}
	return nil
}

func validateOptions(opts []Option) error {
	if len(opts) == 0 {
		return invalid("options", "are required for a choose form")
	}
	if len(opts) > maxOptions {
		return invalid("options", "has more than %d entries", maxOptions)
	}
	seen := map[string]bool{}
	for i, o := range opts {
		if o.ID == "" || o.Label == "" {
			return invalid(fmt.Sprintf("options[%d]", i), "needs an id and a label")
		}
		if seen[o.ID] {
			return invalid(fmt.Sprintf("options[%d].id", i), "%q is used twice", o.ID)
		}
		seen[o.ID] = true
	}
	return nil
}

// ValidateFor checks an answer against the decision table and the allowed
// decisions of f.
func (a FormAnswer) ValidateFor(f Form) error {
	if a.Decision == DecisionExpired {
		return invalid("decision", "expired is set by the daemon")
	}
	if !slices.Contains(f.Allow, a.Decision) {
		return invalid("decision", "%s is not allowed for this form", a.Decision)
	}
	if err := a.validateAction(f.Payload); err != nil {
		return err
	}
	if err := a.validateText(); err != nil {
		return err
	}
	switch a.Decision {
	case DecisionEdit:
		if a.Text == "" {
			return invalid("text", "is required for edit")
		}
		if f.Payload.Draft != nil && a.Text == f.Payload.Draft.Text {
			return invalid("text", "is equal to the draft; use approve")
		}
	case DecisionRespond:
		if strings.TrimSpace(a.Message) == "" {
			return invalid("message", "is required for respond")
		}
	case DecisionChoose:
		return a.validateChoices(f.Payload)
	case DecisionSubmit:
		switch f.Type {
		case TypeSecret:
			return nil
		case TypeItems:
			_, err := a.items(f.Payload)
			return err
		}
		s, err := ParseSchema(f.Payload.Schema)
		if err != nil {
			return err
		}
		return s.ValidateValues(a.Values)
	}
	return nil
}

// items reads the answer to each item of an items form by the id of the item,
// and checks it against p. A row with no decision has no entry.
func (a FormAnswer) items(p Payload) (map[string]ItemAnswer, error) {
	in := map[string]ItemAnswer{}
	if len(bytes.TrimSpace(a.Values)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(a.Values))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			return nil, invalid("values", "must be an object of item id to {decision, fields}, and each field is a text")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(in)) {
		if !slices.ContainsFunc(p.Items, func(it Item) bool { return it.ID == id }) {
			return nil, invalid("values."+id, "is not an item of the form")
		}
		row := in[id]
		switch row.Decision {
		case DecisionApprove:
		case "", DecisionReject:
			if len(row.Fields) > 0 {
				return nil, invalid("values."+id, "only an approved item takes changed fields")
			}
			if row.Decision == "" {
				delete(in, id)
			}
		default:
			return nil, invalid("values."+id+".decision", "must be approve or reject")
		}
		for name, text := range row.Fields {
			if !slices.ContainsFunc(p.Fields, func(f ItemField) bool { return f.Name == name }) {
				return nil, invalid("values."+id+".fields."+name, "is not a field of the form")
			}
			if len(text) > maxText {
				return nil, invalid("values."+id+".fields."+name, "is longer than %d bytes", maxText)
			}
		}
	}
	for _, it := range p.Items {
		if _, ok := in[it.ID]; !ok && !p.Partial {
			return nil, invalid("values."+it.ID, "needs approve or reject")
		}
	}
	return in, nil
}

// validateText refuses the completion line and oversize text in the free
// text fields, so an answer cannot end the resumed turn.
func (a FormAnswer) validateText() error {
	fields := []struct{ name, v string }{{"text", a.Text}, {"message", a.Message}, {"note", a.Note}}
	for _, id := range slices.Sorted(maps.Keys(a.Edits)) {
		fields = append(fields, struct{ name, v string }{"edits." + id, a.Edits[id]})
	}
	for _, f := range fields {
		if strings.Contains(f.v, runs.CompletionPrefix) {
			return invalid(f.name, "must not contain %s", runs.CompletionPrefix)
		}
		if len(f.v) > maxText {
			return invalid(f.name, "is longer than %d bytes", maxText)
		}
	}
	return nil
}

// picks reports whether the decision picks an action of the form.
func (a FormAnswer) picks() bool {
	return a.Decision == DecisionApprove || a.Decision == DecisionEdit || a.Decision == DecisionChoose
}

// validateAction checks the action and the edits of an answer. A form with
// actions needs an action for a decision that picks one, and refuses an
// action for the other decisions.
func (a FormAnswer) validateAction(p Payload) error {
	_, known := p.action(a.Action)
	switch {
	case a.Action == "" && a.picks() && len(p.Actions) > 0:
		return invalid("action", "is required for a form with actions")
	case a.Action == "":
	case !a.picks():
		return invalid("action", "is not allowed for %s", a.Decision)
	case !known:
		return invalid("action", "%q is not an action of this form", a.Action)
	}
	return a.validateEdits(p)
}

// validateEdits checks the changed texts of a choose answer: each key is a
// chosen option with a draft, and each text differs from that draft.
func (a FormAnswer) validateEdits(p Payload) error {
	if len(a.Edits) == 0 {
		return nil
	}
	if a.Decision != DecisionChoose {
		return invalid("edits", "are only for a choose decision")
	}
	for _, id := range slices.Sorted(maps.Keys(a.Edits)) {
		o, _ := p.option(id)
		text := a.Edits[id]
		switch {
		case !slices.Contains(a.Choices, id):
			return invalid("edits", "%s is not a chosen option", id)
		case o.Draft == nil:
			return invalid("edits", "%s has no draft", id)
		case text == o.Draft.Text:
			return invalid("edits", "%s is equal to the draft", id)
		case strings.TrimSpace(text) == "":
			return invalid("edits", "%s is empty", id)
		}
	}
	return nil
}

func (a FormAnswer) validateChoices(p Payload) error {
	if len(a.Choices) == 0 {
		return invalid("choices", "needs at least one option id")
	}
	if len(a.Choices) > 1 && !p.Multi {
		return invalid("choices", "only one option is allowed")
	}
	for _, c := range a.Choices {
		if !slices.ContainsFunc(p.Options, func(o Option) bool { return o.ID == c }) {
			return invalid("choices", "unknown option %q", c)
		}
	}
	return nil
}
