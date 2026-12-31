package manifest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/mail"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Operation is one named, typed action that the daemon runs for an agent or
// a live source. A run never gets the binary or the secrets of an operation.
type Operation struct {
	Name        string            `yaml:"name" json:"name"`
	Label       string            `yaml:"label" json:"label"`
	Description string            `yaml:"description,omitempty" json:"description,omitempty"`
	ReadOnly    bool              `yaml:"readonly" json:"readonly"`
	Default     OpState           `yaml:"default,omitempty" json:"default,omitempty"`
	Command     []string          `yaml:"command" json:"command"`
	Stdin       string            `yaml:"stdin,omitempty" json:"stdin,omitempty"`
	Output      string            `yaml:"output,omitempty" json:"output,omitempty"`
	Input       *InputSchema      `yaml:"input,omitempty" json:"input,omitempty"`
	Expand      *Expand           `yaml:"expand,omitempty" json:"expand,omitempty"`
	Env         map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Timeout     Duration          `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Recipient   *Recipient        `yaml:"recipient,omitempty" json:"recipient,omitempty"`
}

// RecipientKind says what the recipient fields of an operation name.
type RecipientKind string

// Recipient kinds.
const (
	RecipientAddress RecipientKind = "address"
	RecipientRoom    RecipientKind = "room"
)

// Recipient names the inputs of an operation that hold the people or rooms
// the operation messages. Trebi checks them against the contacts of the
// caller before the operation runs. Mime names a string input that holds a
// base64 MIME message; Trebi reads the To, Cc, and Bcc headers of it.
type Recipient struct {
	Fields []string      `yaml:"fields" json:"fields"`
	Kind   RecipientKind `yaml:"kind" json:"kind"`
	Mime   string        `yaml:"mime,omitempty" json:"mime,omitempty"`
}

// OpState is the state of one operation: on, ask, or off.
type OpState string

// InputSchema is the JSON Schema subset of an operation input: an object of
// scalar, enum, string array, and string map fields.
type InputSchema struct {
	Type       string                `yaml:"type" json:"type"`
	Properties map[string]InputField `yaml:"properties,omitempty" json:"properties,omitempty"`
	Required   []string              `yaml:"required,omitempty" json:"required,omitempty"`
}

// InputField is one property of an operation input.
type InputField struct {
	Type        string      `yaml:"type" json:"type"`
	Description string      `yaml:"description,omitempty" json:"description,omitempty"`
	Enum        []string    `yaml:"enum,omitempty" json:"enum,omitempty"`
	MaxLength   int         `yaml:"maxLength,omitempty" json:"maxLength,omitempty"`
	Minimum     *float64    `yaml:"minimum,omitempty" json:"minimum,omitempty"`
	Maximum     *float64    `yaml:"maximum,omitempty" json:"maximum,omitempty"`
	Items       *InputField `yaml:"items,omitempty" json:"items,omitempty"`
}

// Expand turns a map input into repeated argv elements, one group per key.
type Expand struct {
	Field string   `yaml:"field" json:"field"`
	Each  []string `yaml:"each" json:"each"`
}

// InputError lists the problems of one operation input.
type InputError struct {
	Operation string
	Fields    []FieldError
}

// Operation states and formats.
const (
	OpOn  OpState = "on"
	OpAsk OpState = "ask"
	OpOff OpState = "off"

	StdinJSON = "json"
	StdinNone = "none"

	// TypeAny is the type of a list item or of an object value with no rule.
	// Only an action of Trebi has it.
	TypeAny = "any"

	OutputJSON = "json"
	OutputCSV  = "csv"
	OutputText = "text"

	DefaultOpTimeout = 30 * time.Second
	MaxOpTimeout     = 120 * time.Second
)

var (
	opNameRE      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	placeholderRE = regexp.MustCompile(`^\{input\.([a-z][a-z0-9_]{0,31})\}$`)
	expandKeyRE   = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,31}$`)
	braceRE       = regexp.MustCompile(`\{[^{}]*\}`)
)

// OpStates lists the operation states.
func OpStates() []OpState { return []OpState{OpOn, OpAsk, OpOff} }

// Valid reports whether s is a known state.
func (s OpState) Valid() bool { return slices.Contains(OpStates(), s) }

func (e *InputError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		parts = append(parts, f.Field+": "+f.Message)
	}
	return fmt.Sprintf("operation %s: invalid input: %s", e.Operation, strings.Join(parts, "; "))
}

// DefaultState is the manifest default: on for a read-only operation, else
// off.
func (o Operation) DefaultState() OpState {
	if o.Default != "" {
		return o.Default
	}
	if o.ReadOnly {
		return OpOn
	}
	return OpOff
}

// EffectiveTimeout returns the timeout, or the default.
func (o Operation) EffectiveTimeout() time.Duration {
	if o.Timeout <= 0 {
		return DefaultOpTimeout
	}
	return o.Timeout.Std()
}

// OutputFormat returns the output format, or json.
func (o Operation) OutputFormat() string {
	if o.Output == "" {
		return OutputJSON
	}
	return o.Output
}

// StdinFormat returns the stdin format, or json.
func (o Operation) StdinFormat() string {
	if o.Stdin == "" {
		return StdinJSON
	}
	return o.Stdin
}

// Normalize checks in against the input schema and returns the typed values.
// A string for a number or a boolean field is parsed, so that a CLI k=v input
// works.
func (o Operation) Normalize(in map[string]any) (map[string]any, error) {
	out, errs := o.fields(in, nil)
	if len(errs) > 0 {
		return nil, &InputError{Operation: o.Name, Fields: errs}
	}
	return out, nil
}

// CheckFields gives the unknown, missing, and wrong fields of in. A field in
// open has a value that only the run knows: it counts as given and gets no
// type check.
func (o Operation) CheckFields(in map[string]any, open map[string]bool) []FieldError {
	_, errs := o.fields(in, open)
	return errs
}

// TextFields turns a number or a boolean into its text when the field holds
// text, and one value into a list when the field is a list. An output of a
// step can then fill each text field.
func (o Operation) TextFields(in map[string]any) map[string]any {
	out := maps.Clone(in)
	if o.Input == nil {
		return out
	}
	for k, v := range out {
		f := o.Input.Properties[k]
		if f.Type != "array" {
			out[k] = f.text(v)
			continue
		}
		list, ok := v.([]any)
		if _, texts := v.([]string); texts || v == nil {
			continue
		}
		if !ok {
			list = []any{v}
		}
		item := InputField{Type: "string"}
		if f.Items != nil {
			item = *f.Items
		}
		texts := make([]any, len(list))
		for i, e := range list {
			texts[i] = item.text(e)
		}
		out[k] = texts
	}
	return out
}

// text is the text of a number or a boolean when the field holds text.
func (f InputField) text(v any) any {
	if f.Type != "string" {
		return v
	}
	switch v.(type) {
	case bool, int, int64, float64, json.Number:
		return scalarText(v)
	}
	return v
}

// Argv checks in and builds the argv list. A placeholder is one whole argv
// element, so an input value never splits into more arguments.
func (o Operation) Argv(in map[string]any) ([]string, error) {
	vals, err := o.Normalize(in)
	if err != nil {
		return nil, err
	}
	argv := make([]string, 0, len(o.Command))
	for _, el := range o.Command {
		m := placeholderRE.FindStringSubmatch(el)
		if m == nil {
			argv = append(argv, el)
			continue
		}
		v, ok := vals[m[1]]
		if !ok {
			return nil, &InputError{Operation: o.Name, Fields: []FieldError{{Field: "input." + m[1], Message: "required"}}}
		}
		argv = append(argv, scalarText(v))
	}
	if o.Expand != nil {
		mp, _ := vals[o.Expand.Field].(map[string]any)
		keys := make([]string, 0, len(mp))
		for k := range mp {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			val := scalarText(mp[k])
			for _, el := range o.Expand.Each {
				argv = append(argv, strings.NewReplacer("{key}", k, "{value}", val).Replace(el))
			}
		}
	}
	return argv, nil
}

// StdinBytes returns the bytes for the stdin of the process, or nil.
func (o Operation) StdinBytes(in map[string]any) ([]byte, error) {
	if o.StdinFormat() != StdinJSON {
		return nil, nil
	}
	vals, err := o.Normalize(in)
	if err != nil {
		return nil, err
	}
	return json.Marshal(vals)
}

// Operation returns the operation with the name, or false.
func (m Manifest) Operation(name string) (Operation, bool) {
	if m.Actions == nil {
		return Operation{}, false
	}
	for _, op := range m.Actions.Operations {
		if op.Name == name {
			return op, true
		}
	}
	return Operation{}, false
}

// Recipients returns the recipient values in input: a string field gives one
// value, a string array gives each item. Other items are skipped. It returns
// nil when the operation has no recipient or the input holds no value.
func (o Operation) Recipients(input map[string]any) []string {
	if o.Recipient == nil {
		return nil
	}
	var out []string
	for _, f := range o.Recipient.Fields {
		switch t := input[f].(type) {
		case string:
			if t = strings.TrimSpace(t); t != "" {
				out = append(out, t)
			}
		case []string:
			for _, s := range t {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		case []any:
			for _, item := range t {
				if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
		}
	}
	return out
}

// MimeError is a recipient mime input that does not decode or parse.
type MimeError struct {
	Field string
	Err   error
}

func (e *MimeError) Error() string {
	return fmt.Sprintf("%s is not a base64 MIME message: %v", e.Field, e.Err)
}

func (e *MimeError) Unwrap() error { return e.Err }

// RecipientValues returns Recipients plus the addresses in the To, Cc, and
// Bcc headers of the mime input. A mime value that does not decode or parse
// gives a *MimeError.
func (o Operation) RecipientValues(input map[string]any) ([]string, error) {
	out := o.Recipients(input)
	if o.Recipient == nil || o.Recipient.Mime == "" {
		return out, nil
	}
	field := o.Recipient.Mime
	raw, _ := input[field].(string)
	raw = strings.Join(strings.Fields(raw), "")
	if raw == "" {
		return out, nil
	}
	data, err := decodeBase64(raw)
	if err != nil {
		return nil, &MimeError{Field: field, Err: err}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return nil, &MimeError{Field: field, Err: err}
	}
	for _, h := range []string{"To", "Cc", "Bcc"} {
		list, err := msg.Header.AddressList(h)
		if errors.Is(err, mail.ErrHeaderNotPresent) {
			continue
		}
		if err != nil {
			return nil, &MimeError{Field: field, Err: fmt.Errorf("%s header: %w", h, err)}
		}
		for _, a := range list {
			if !slices.Contains(out, a.Address) {
				out = append(out, a.Address)
			}
		}
	}
	return out, nil
}

// CallPreview is what a person reads about one call: the recipients, the
// subject, and the text.
type CallPreview struct {
	Recipients []string
	Subject    string
	Text       string
	TextFormat string // text or html
}

// Preview returns the recipients and the text of one call. The text is the
// first input with content of text, body, or message, else html. A mime
// input that does not decode gives a *MimeError.
func (o Operation) Preview(input map[string]any) (CallPreview, error) {
	recipients, err := o.RecipientValues(input)
	if err != nil {
		return CallPreview{}, err
	}
	p := CallPreview{Recipients: recipients, Subject: inputText(input, "subject")}
	for _, f := range []string{"text", "body", "message"} {
		if p.Text = inputText(input, f); p.Text != "" {
			p.TextFormat = "text"
			return p, nil
		}
	}
	if p.Text = inputText(input, "html"); p.Text != "" {
		p.TextFormat = "html"
	}
	return p, nil
}

// fields checks in against the input schema. It gives the typed values and
// the problems in name order.
func (o Operation) fields(in map[string]any, open map[string]bool) (map[string]any, []FieldError) {
	out := map[string]any{}
	var errs []FieldError
	add := func(field, msg string) { errs = append(errs, FieldError{Field: "input." + field, Message: msg}) }
	var props map[string]InputField
	var required []string
	if o.Input != nil {
		props, required = o.Input.Properties, o.Input.Required
	}
	for k, v := range in {
		f, ok := props[k]
		if !ok {
			add(k, "unknown field")
			continue
		}
		if open[k] {
			continue
		}
		val, msg := f.normalize(v)
		if msg != "" {
			add(k, msg)
			continue
		}
		out[k] = val
	}
	for _, k := range required {
		if _, ok := in[k]; !ok {
			add(k, "required")
		}
	}
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	return out, errs
}

// inputText is the text of a string input with no space at its ends.
func inputText(input map[string]any, field string) string {
	s, _ := input[field].(string)
	return strings.TrimSpace(s)
}

// decodeBase64 reads standard and URL-safe base64, with or without padding.
func decodeBase64(s string) ([]byte, error) {
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		var b []byte
		if b, err = enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, err
}

// Operations returns the operations of the manifest.
func (m Manifest) Operations() []Operation {
	if m.Actions == nil {
		return nil
	}
	return m.Actions.Operations
}

// OperationBinaries returns the first argv element of each operation.
func (m Manifest) OperationBinaries() []string {
	var out []string
	for _, op := range m.Operations() {
		if len(op.Command) > 0 && !slices.Contains(out, op.Command[0]) {
			out = append(out, op.Command[0])
		}
	}
	return out
}

func (f InputField) normalize(v any) (any, string) {
	switch f.Type {
	case "string":
		return f.normalizeString(v)
	case "integer", "number":
		return f.normalizeNumber(v)
	case "boolean":
		switch t := v.(type) {
		case bool:
			return t, ""
		case string:
			if b, err := strconv.ParseBool(t); err == nil {
				return b, ""
			}
		}
		return nil, "must be true or false"
	case "array":
		return f.normalizeArray(v)
	case "object":
		return f.normalizeObject(v)
	case TypeAny:
		return v, ""
	}
	return nil, "unknown type " + strconv.Quote(f.Type)
}

func (f InputField) normalizeString(v any) (any, string) {
	s, ok := v.(string)
	if !ok {
		return nil, "must be a string"
	}
	if len(f.Enum) > 0 && !slices.Contains(f.Enum, s) {
		return nil, fmt.Sprintf("%q is not one of %s", s, strings.Join(f.Enum, ", "))
	}
	if f.MaxLength > 0 && len(s) > f.MaxLength {
		return nil, fmt.Sprintf("must be at most %d characters", f.MaxLength)
	}
	return s, ""
}

func (f InputField) normalizeNumber(v any) (any, string) {
	n, ok := number(v)
	if !ok {
		return nil, "must be a number"
	}
	if f.Type == "integer" && n != math.Trunc(n) {
		return nil, "must be an integer"
	}
	if f.Minimum != nil && n < *f.Minimum {
		return nil, fmt.Sprintf("must be at least %v", *f.Minimum)
	}
	if f.Maximum != nil && n > *f.Maximum {
		return nil, fmt.Sprintf("must be at most %v", *f.Maximum)
	}
	if f.Type == "integer" {
		return int64(n), ""
	}
	return n, ""
}

func (f InputField) normalizeArray(v any) (any, string) {
	arr, ok := v.([]any)
	if !ok {
		ss, ok := v.([]string)
		if !ok {
			return nil, "must be a list"
		}
		for _, s := range ss {
			arr = append(arr, s)
		}
	}
	out := make([]any, 0, len(arr))
	item := InputField{Type: "string"}
	if f.Items != nil {
		item = *f.Items
	}
	for i, x := range arr {
		val, msg := item.normalize(x)
		if msg != "" {
			return nil, fmt.Sprintf("item %d %s", i, msg)
		}
		out = append(out, val)
	}
	return out, ""
}

// normalizeObject accepts a flat map of scalar values with key names that
// expand can put in argv. With items of any type, it accepts each map.
func (f InputField) normalizeObject(v any) (any, string) {
	mp, ok := v.(map[string]any)
	if !ok {
		ms, ok := v.(map[string]string)
		if !ok {
			return nil, "must be an object"
		}
		mp = map[string]any{}
		for k, s := range ms {
			mp[k] = s
		}
	}
	if f.Items != nil && f.Items.Type == TypeAny {
		return mp, ""
	}
	out := map[string]any{}
	for k, x := range mp {
		if !expandKeyRE.MatchString(k) {
			return nil, fmt.Sprintf("key %q must match %s", k, expandKeyRE)
		}
		switch x.(type) {
		case string, bool, float64, int, int64, json.Number:
		default:
			return nil, fmt.Sprintf("key %q must have a text, number, or boolean value", k)
		}
		out[k] = x
	}
	return out, ""
}

func number(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}

func scalarText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	case json.Number:
		return t.String()
	}
	return fmt.Sprint(v)
}

// operations checks actions.operations.
func (v *validator) operations(a *Actions) {
	seen := map[string]bool{}
	var cliBins []string
	if a.CLI != nil {
		for _, c := range a.CLI.Commands {
			cliBins = append(cliBins, filepath.Base(c))
		}
	}
	for i, op := range a.Operations {
		base := fmt.Sprintf("actions.operations[%d]", i)
		if seen[op.Name] {
			v.add(base+".name", "duplicate "+op.Name)
		}
		seen[op.Name] = true
		v.operation(base, op)
		if len(op.Command) > 0 && slices.Contains(cliBins, filepath.Base(op.Command[0])) {
			v.add(base+".command", "an operation binary must not also be a run command")
		}
	}
}

func (v *validator) operation(base string, op Operation) {
	if !opNameRE.MatchString(op.Name) {
		v.add(base+".name", "must match "+opNameRE.String())
	}
	if strings.TrimSpace(op.Label) == "" {
		v.add(base+".label", "required")
	}
	if op.Default != "" && !op.Default.Valid() {
		v.add(base+".default", "must be on, ask, or off")
	}
	switch op.Stdin {
	case "", StdinJSON, StdinNone:
	default:
		v.add(base+".stdin", "must be json or none")
	}
	switch op.Output {
	case "", OutputJSON, OutputCSV, OutputText:
	default:
		v.add(base+".output", "must be json, csv, or text")
	}
	if op.Timeout < 0 || op.Timeout.Std() > MaxOpTimeout {
		v.add(base+".timeout", "must be at most 120s")
	}
	for k := range op.Env {
		if !envKeyRE.MatchString(k) {
			v.add(base+".env", fmt.Sprintf("key %q must match %s", k, envKeyRE))
		}
	}
	v.operationInput(base, op)
	v.operationRecipient(base, op)
	v.operationExpand(base, op)
	v.operationCommand(base, op)
}

func (v *validator) operationInput(base string, op Operation) {
	in := op.Input
	if in == nil {
		return
	}
	if in.Type != "object" {
		v.add(base+".input.type", "must be object")
	}
	for name, f := range in.Properties {
		field := base + ".input.properties." + name
		if !opNameRE.MatchString(name) {
			v.add(field, "name must match "+opNameRE.String())
		}
		if f.Items != nil && f.Items.Type != "string" {
			v.add(field+".items.type", "must be string")
		}
		switch f.Type {
		case "string", "integer", "number", "boolean", "object", "array":
		default:
			v.add(field+".type", "must be string, integer, number, boolean, array, or object")
		}
		if len(f.Enum) > 0 && f.Type != "string" {
			v.add(field+".enum", "needs type string")
		}
	}
	for _, r := range in.Required {
		if _, ok := in.Properties[r]; !ok {
			v.add(base+".input.required", "unknown field "+strconv.Quote(r))
		}
	}
}

func (v *validator) operationRecipient(base string, op Operation) {
	r := op.Recipient
	if r == nil {
		return
	}
	if r.Kind != RecipientAddress && r.Kind != RecipientRoom {
		v.add(base+".recipient.kind", "use address or room")
	}
	if op.ReadOnly {
		v.add(base+".recipient", "a readonly operation cannot have a recipient")
	}
	for _, name := range r.Fields {
		field := base + ".recipient.fields"
		var f InputField
		var ok bool
		if op.Input != nil {
			f, ok = op.Input.Properties[name]
		}
		switch {
		case !ok:
			v.add(field, fmt.Sprintf("%q is not an input of %s", name, op.Name))
		case f.Type == "string" || (f.Type == "array" && (f.Items == nil || f.Items.Type == "string")):
		default:
			v.add(field, fmt.Sprintf("%q has type %s; a recipient input is a string or an array of strings", name, f.Type))
		}
	}
	if r.Mime == "" {
		return
	}
	field := base + ".recipient.mime"
	var f InputField
	var ok bool
	if op.Input != nil {
		f, ok = op.Input.Properties[r.Mime]
	}
	switch {
	case r.Kind != RecipientAddress:
		v.add(field, "use mime only with kind address")
	case !ok:
		v.add(field, fmt.Sprintf("%q is not an input of %s", r.Mime, op.Name))
	case f.Type != "string":
		v.add(field, fmt.Sprintf("%q has type %s; a mime input is a string", r.Mime, f.Type))
	}
}

func (v *validator) operationExpand(base string, op Operation) {
	e := op.Expand
	if e == nil {
		return
	}
	var f InputField
	var ok bool
	if op.Input != nil {
		f, ok = op.Input.Properties[e.Field]
	}
	if !ok || f.Type != "object" {
		v.add(base+".expand.field", "needs an input field of type object")
	}
	if len(e.Each) == 0 {
		v.add(base+".expand.each", "needs at least one entry")
	}
	for _, el := range e.Each {
		for _, tok := range braceRE.FindAllString(el, -1) {
			if tok != "{key}" && tok != "{value}" {
				v.add(base+".expand.each", "unknown placeholder "+tok)
			}
		}
	}
}

func (v *validator) operationCommand(base string, op Operation) {
	if len(op.Command) == 0 || strings.TrimSpace(op.Command[0]) == "" {
		v.add(base+".command", "needs a program")
		return
	}
	if strings.Contains(op.Command[0], "{") {
		v.add(base+".command", "the program must not be a placeholder")
	}
	for i, el := range op.Command[1:] {
		field := fmt.Sprintf("%s.command[%d]", base, i+1)
		m := placeholderRE.FindStringSubmatch(el)
		if m == nil {
			if strings.Contains(el, "{input.") {
				v.add(field, "a placeholder must be a whole argv element")
			}
			continue
		}
		var f InputField
		var ok bool
		if op.Input != nil {
			f, ok = op.Input.Properties[m[1]]
		}
		switch {
		case !ok:
			v.add(field, "unknown input field "+strconv.Quote(m[1]))
		case f.Type == "array" || f.Type == "object":
			v.add(field, "a placeholder needs a text, number, or boolean field")
		case !slices.Contains(op.Input.Required, m[1]):
			v.add(field, "a placeholder field must be required")
		}
	}
}
