// Package requests owns the decision points that a job run opens for a
// person. The run parks; the answer resumes its session.
package requests

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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
	// ErrPersonOnly refuses an approval of a send to people by the
	// assistant or by a mail reply.
	ErrPersonOnly = errors.New("only the person can approve a send to people")
)

// OperationTargetPrefix starts the target of an operation approval form.
// Only Trebi makes a form with it.
const OperationTargetPrefix = "operation:"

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
}

// Call is the operation call that an approval form covers. Connection and
// Operation name the call; Input is its input. Trebi sets the other
// fields. Sends is true when the operation has a recipient, and
// RecipientKind is the kind of that recipient. From is the account of the
// connection. Thread is display text that a job sets for a request action.
type Call struct {
	Connection      string         `json:"connection"`
	Operation       string         `json:"operation"`
	Input           map[string]any `json:"input,omitempty"`
	ConnectionID    string         `json:"connection_id,omitempty"`
	ConnectionTitle string         `json:"connection_title,omitempty"`
	OperationLabel  string         `json:"operation_label,omitempty"`
	Recipients      []string       `json:"recipients,omitempty"`
	Subject         string         `json:"subject,omitempty"`
	Text            string         `json:"text,omitempty"`
	TextFormat      string         `json:"text_format,omitempty"`
	Sends           bool           `json:"sends,omitempty"`
	RecipientKind   string         `json:"recipient_kind,omitempty"`
	From            string         `json:"from,omitempty"`
	Thread          string         `json:"thread,omitempty"`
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
}

// FormAnswer is the answer of a person to one form.
type FormAnswer struct {
	Decision Decision        `json:"decision"`
	Text     string          `json:"text,omitempty"`
	Message  string          `json:"message,omitempty"`
	Choices  []string        `json:"choices,omitempty"`
	Values   json.RawMessage `json:"values,omitempty"`
	Note     string          `json:"note,omitempty"`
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
	Source          string        `json:"source,omitempty"` // "" from a run, "chain" for a chain limit
	HopID           string        `json:"hop_id,omitempty"`
	TraceID         string        `json:"trace_id,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	UpdatedAt       time.Time     `json:"updated_at"`
	Revision        int           `json:"revision"`
}

const (
	maxTitle   = 200
	maxText    = 256 << 10
	maxOptions = 50
	maxForms   = 10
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
	case TypeSecret:
		return []Decision{DecisionSubmit, DecisionReject}
	}
	return nil
}

// Open reports whether the request still waits for a person.
func (r Request) Open() bool { return r.Status == StatusPending }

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
	return nil
}

// validateSource refuses a form that its source did not make: a secret
// form outside the secret source, and an operation form or an operation
// target outside the operation source.
func (f Form) validateSource(source string) error {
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
	if p.Draft != nil && t != TypeReview {
		return invalid("draft", "is only for a review form")
	}
	if len(p.Options) > 0 && t != TypeChoose {
		return invalid("options", "are only for a choose form")
	}
	if len(p.Schema) > 0 && t != TypeForm {
		return invalid("schema", "is only for a form of type form")
	}
	switch t {
	case TypeReview:
		return p.Draft.validate()
	case TypeChoose:
		return validateOptions(p.Options)
	case TypeForm:
		_, err := ParseSchema(p.Schema)
		return err
	}
	return nil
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
		if f.Type == TypeSecret {
			return nil
		}
		s, err := ParseSchema(f.Payload.Schema)
		if err != nil {
			return err
		}
		return s.ValidateValues(a.Values)
	}
	return nil
}

// validateText refuses the completion line and oversize text in the free
// text fields, so an answer cannot end the resumed turn.
func (a FormAnswer) validateText() error {
	for _, f := range []struct{ name, v string }{{"text", a.Text}, {"message", a.Message}, {"note", a.Note}} {
		if strings.Contains(f.v, runs.CompletionPrefix) {
			return invalid(f.name, "must not contain %s", runs.CompletionPrefix)
		}
		if len(f.v) > maxText {
			return invalid(f.name, "is longer than %d bytes", maxText)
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
