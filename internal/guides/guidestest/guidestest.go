// Package guidestest reads the trebi commands in the guides, so that a test can check them.
package guidestest

import (
	"regexp"
	"strings"
	"unicode"
)

// Invocation is one trebi command in a code block of a guide.
type Invocation struct {
	File string
	Line int
	Raw  string
	// Words are the words after trebi, with no flags and no flag values.
	Words []string
	// Flags are the flag names with no dashes.
	Flags []string
}

var fenceRE = regexp.MustCompile("(?s)```[a-zA-Z0-9_-]*\\r?\\n(.*?)```")

// Invocations gives each trebi command in the code blocks of the guide src.
func Invocations(path, src string) []Invocation {
	var out []Invocation
	for _, m := range fenceRE.FindAllStringSubmatchIndex(src, -1) {
		body := src[m[2]:m[3]]
		start := 1 + strings.Count(src[:m[2]], "\n")
		offset := 0
		for _, logical := range splitLogicalLines(body) {
			lineNo := start + strings.Count(body[:min(offset, len(body))], "\n")
			offset += len(logical) + 1
			cmd := trebiCommand(logical)
			if cmd == "" {
				continue
			}
			words, flags := splitTrebi(cmd)
			out = append(out, Invocation{File: path, Line: lineNo, Raw: cmd, Words: words, Flags: flags})
		}
	}
	return out
}

func splitLogicalLines(body string) []string {
	raw := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var out []string
	var buf string
	for _, ln := range raw {
		trim := strings.TrimRight(ln, " \t")
		if strings.HasSuffix(trim, "\\") {
			buf += strings.TrimSuffix(trim, "\\") + " "
			continue
		}
		out = append(out, buf+ln)
		buf = ""
	}
	if buf != "" {
		out = append(out, buf)
	}
	return out
}

func trebiCommand(line string) string {
	line = stripHashComment(line)
	idx := indexCommand(line, "trebi")
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(line[idx:])
}

func indexCommand(line, name string) int {
	for i := 0; i <= len(line)-len(name); i++ {
		if i > 0 {
			prev := rune(line[i-1])
			if unicode.IsLetter(prev) || unicode.IsDigit(prev) || prev == '_' || prev == '-' {
				continue
			}
		}
		if line[i:i+len(name)] != name {
			continue
		}
		end := i + len(name)
		if end < len(line) {
			next := rune(line[end])
			if unicode.IsLetter(next) || unicode.IsDigit(next) || next == '_' || next == '-' {
				continue
			}
		}
		return i
	}
	return -1
}

func stripHashComment(line string) string {
	inQ := rune(0)
	for i, r := range line {
		switch {
		case inQ != 0:
			if r == inQ {
				inQ = 0
			}
		case r == '"' || r == '\'':
			inQ = r
		case r == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

// boolFlags take no value, so the next word is a word of the command.
var boolFlags = map[string]bool{ //nolint:gochecknoglobals // read-only
	"json": true, "test": true, "attach": true, "create": true, "use": true,
	"force": true, "purge": true, "raw": true, "replay": true, "stat": true,
	"check": true, "live": true, "follow": true, "yes": true, "token-stdin": true,
	"git-enabled": true, "fix": true, "detailed": true, "schedule": true,
	"skip-check": true, "tree": true, "yaml": true, "service": true,
}

func splitTrebi(cmd string) (words, flags []string) {
	toks := tokenize(cmd)
	i := 0
	if len(toks) > 0 && toks[0] == "trebi" {
		i = 1
	}
	for i < len(toks) {
		t := toks[i]
		if t == "--" {
			break
		}
		if strings.HasPrefix(t, "-") {
			name, _, hadEq := strings.Cut(strings.TrimLeft(t, "-"), "=")
			flags = append(flags, name)
			i++
			if !hadEq && !boolFlags[name] && i < len(toks) && !strings.HasPrefix(toks[i], "-") {
				i++
			}
			continue
		}
		words = append(words, t)
		i++
	}
	return words, flags
}

func tokenize(s string) []string {
	var toks []string
	var b strings.Builder
	quote := rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				b.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case unicode.IsSpace(r):
			if b.Len() > 0 {
				toks = append(toks, b.String())
				b.Reset()
			}
		default:
			b.WriteRune(r)
		}
	}
	if b.Len() > 0 {
		toks = append(toks, b.String())
	}
	return toks
}
