package job

import (
	"errors"
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi/internal/secrets"
)

// Command is the run: text of a step.
type Command string

// QuoteContext is the quote that surrounds a {{ }} part of a command.
type QuoteContext int

// CommandRef is one {{ scope.path }} part of a command. Start and End are the
// bytes of the part in the text.
type CommandRef struct {
	Scope string
	Path  string
	Start int
	End   int
	Quote QuoteContext
}

// commandScan is the state of one scan of a command for its {{ }} parts.
type commandScan struct {
	text   string
	i      int
	quote  QuoteContext
	refs   []CommandRef
	issues []Issue
}

// CommandValues are the values that the {{ }} parts of a command read. The
// run inputs are text; the outputs of the steps keep their type.
type CommandValues struct {
	Inputs map[string]string
	Steps  map[string]map[string]any
	Run    map[string]string
	Item   any // the item of the loop that runs the step
}

// RenderedCommand is a command with each {{ }} part replaced. A secret is an
// env reference and never a value: Env maps TREBI_SECRET_<NAME> to the
// reference that the launch expands, and SecretEnv maps the same key to the
// name of the secret.
type RenderedCommand struct {
	Script    string
	Env       map[string]string
	SecretEnv map[string]string
}

const (
	QuoteNone   QuoteContext = iota // bare text
	QuoteDouble                     // inside "..."
	QuoteSingle                     // inside '...'
)

// The errors of a command that cannot render.
var (
	ErrCommandQuote = errors.New("a value of the command is in single quotes; remove the quotes, Trebi quotes the value")
	ErrCommandRef   = errors.New("the command reads a value that is not there")
)

// Refs lists each {{ scope.path }} part of the command with its quote. The
// scanner follows '...', "..." and a backslash escape outside single quotes.
// It does not parse heredocs or $(...). The issues have no path: the caller
// sets it.
func (c Command) Refs() ([]CommandRef, []Issue) {
	s := commandScan{text: string(c)}
	for ; s.i < len(s.text); s.i++ {
		ch := s.text[s.i]
		switch {
		case s.quote != QuoteSingle && ch == '\\':
			s.i++
		case s.quote.endsWith(ch):
			s.quote = QuoteNone
		case s.quote == QuoteNone && (ch == '\'' || ch == '"'):
			s.quote = quoteOf(ch)
		case strings.HasPrefix(s.text[s.i:], "{{"):
			s.template()
		}
	}
	if s.quote != QuoteNone {
		s.fault(CodeStepInvalid, "a quote does not close")
	}
	return s.refs, s.issues
}

// Render replaces each {{ scope.path }} part of the command with its value.
// The value is one word in the quote of its part: in single quotes when the
// part is bare, and with \, ", $ and the back quote escaped inside double
// quotes. A secret becomes the env key that holds it.
func (c Command) Render(v CommandValues) (RenderedCommand, error) {
	refs, _ := c.Refs()
	out := RenderedCommand{Env: map[string]string{}, SecretEnv: map[string]string{}}
	text := string(c)
	var b strings.Builder
	last := 0
	for _, ref := range refs {
		part, err := v.part(ref)
		if err != nil {
			return RenderedCommand{}, err
		}
		if ref.Scope == "secrets" {
			key := secretEnvKey(ref.Path)
			out.Env[key], out.SecretEnv[key] = secrets.RefPrefix+ref.Path, ref.Path
		}
		b.WriteString(text[last:ref.Start])
		b.WriteString(part)
		last = ref.End
	}
	b.WriteString(text[last:])
	out.Script = b.String()
	return out, nil
}

// part is the text that takes the place of one reference of a command.
func (v CommandValues) part(ref CommandRef) (string, error) {
	switch {
	case ref.Quote == QuoteSingle:
		return "", fmt.Errorf("%w: {{ %s.%s }}", ErrCommandQuote, ref.Scope, ref.Path)
	case ref.Scope == "secrets":
		if ref.Quote == QuoteDouble {
			return "${" + secretEnvKey(ref.Path) + "}", nil
		}
		return `"${` + secretEnvKey(ref.Path) + `}"`, nil
	}
	text, err := v.text(ref.Scope, ref.Path)
	if err != nil {
		return "", err
	}
	if ref.Quote == QuoteDouble {
		return escapeDouble(text), nil
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'", nil
}

// text is the value of one reference as plain text.
func (v CommandValues) text(scope, path string) (string, error) {
	switch scope {
	case "inputs":
		return v.Inputs[path], nil
	case "steps":
		val, err := stepValue(v.Steps, "steps."+path, ErrCommandRef)
		return RenderValue(val), err
	case "run":
		return v.Run[path], nil
	case itemScope:
		val, err := itemValue(v.Item, path, ErrCommandRef)
		return RenderValue(val), err
	}
	return "", fmt.Errorf("%w: %s.%s is not a value that a step can read", ErrCommandRef, scope, path)
}

// listCount is the last part of a reference that reads the length of a list.
const listCount = "count"

// stepValue is the output field that the step of a steps.<id>.<field>
// reference gave, or the length of the list of a steps.<id>.<list>.count
// reference. err wraps missing when no step gave it.
func stepValue(steps map[string]map[string]any, ref string, missing error) (any, error) {
	id, field, part := valueRef{path: strings.TrimPrefix(ref, "steps.")}.step()
	val := steps[id][field]
	if list, ok := val.([]any); ok && part == listCount {
		return int64(len(list)), nil
	}
	if val == nil || part != "" {
		return nil, fmt.Errorf("%w: step %s did not give %s", missing, id, ref)
	}
	return val, nil
}

// itemValue is the item of a loop, or one field of it. err wraps missing when
// the item does not have it.
func itemValue(item any, field string, missing error) (any, error) {
	val := item
	if field != "" {
		obj, _ := item.(map[string]any)
		val = obj[field]
	}
	if val == nil {
		return nil, fmt.Errorf("%w: the item has no %s", missing, strings.TrimSuffix(itemScope+"."+field, "."))
	}
	return val, nil
}

// secretEnvKey is the env key that holds the secret of a command. The name is
// upper case, and each character that an env key cannot hold becomes _.
func secretEnvKey(name string) string {
	return "TREBI_SECRET_" + strings.Map(func(r rune) rune {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, strings.ToUpper(name))
}

// escapeDouble puts a backslash before each \, ", $ and back quote, so that
// the text stays one value inside double quotes.
func escapeDouble(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"', '$', '`':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// endsWith reports whether ch closes a quote of the context.
func (q QuoteContext) endsWith(ch byte) bool {
	return (q == QuoteSingle && ch == '\'') || (q == QuoteDouble && ch == '"')
}

// template reads the {{ … }} part at i and moves past it.
func (s *commandScan) template() {
	end := strings.Index(s.text[s.i:], "}}")
	if end < 0 {
		s.fault(CodeStepInvalid, "a {{ }} part does not close")
		s.i++
		return
	}
	if s.quote == QuoteSingle {
		s.fault(CodeStepQuote, "single quotes stop the value; remove the quotes, Trebi quotes the value")
	}
	part := strings.TrimSpace(s.text[s.i+2 : s.i+end])
	scope, path, _ := strings.Cut(part, ".")
	switch scope {
	case "inputs", "steps", "run", "secrets", itemScope:
	default:
		s.fault(CodeStepRef, "{{ "+part+" }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, item.<field>, or secrets.<name>")
	}
	s.refs = append(s.refs, CommandRef{Scope: scope, Path: path, Start: s.i, End: s.i + end + 2, Quote: s.quote})
	s.i += end + 1
}

// fault adds one issue of the text.
func (s *commandScan) fault(code, msg string) {
	s.issues = append(s.issues, Issue{Code: code, Severity: SeverityError, Message: msg})
}

// quoteOf is the quote context that ch opens.
func quoteOf(ch byte) QuoteContext {
	if ch == '\'' {
		return QuoteSingle
	}
	return QuoteDouble
}
