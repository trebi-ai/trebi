package job

import "strings"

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

const (
	QuoteNone   QuoteContext = iota // bare text
	QuoteDouble                     // inside "..."
	QuoteSingle                     // inside '...'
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
	case "inputs", "steps", "run", "secrets":
	default:
		s.fault(CodeStepRef, "{{ "+part+" }} is not a value that a step can read; use inputs.<name>, steps.<id>.<field>, run.<key>, or secrets.<name>")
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
