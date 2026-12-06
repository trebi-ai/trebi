package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
)

// DocEntry is the entry file of a doc when the manifest names none.
const DocEntry = "doc.md"

// Block is one element block of a doc: a top-level fence such as
// "```t-chart #revenue". Start and End are byte offsets of the whole fence,
// from the start of its first line to the end of its last line.
type Block struct {
	ID      string
	Element string
	Body    []byte
	Start   int
	End     int
}

// docParser reads Markdown the way the viewer and the exports do.
//
//nolint:gochecknoglobals // goldmark parsers are safe for concurrent use
var docParser = parser.New(parser.WithExtensions(extension.GFMParser))

var blockIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ParseDoc finds the element blocks of a doc. Only top-level fences count: a
// fence inside a list or a quote stays plain code. Each error names the line.
func ParseDoc(src []byte) ([]Block, []FieldError) {
	return parseDocTree(docParser.Parse(src), src)
}

func parseDocTree(root ast.Node, src []byte) ([]Block, []FieldError) {
	var blocks []Block
	var errs []FieldError
	seen := map[string]bool{}
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		cb, ok := n.(*ast.CodeBlock)
		if !ok {
			continue
		}
		element, id, ok := elementFence(cb, src)
		if !ok {
			continue
		}
		start := lineStart(src, cb.Pos())
		line := 1 + bytes.Count(src[:start], []byte("\n"))
		b := Block{ID: id, Element: element, Start: start, End: fenceEnd(src, cb), Body: cb.Value.Bytes(src)}
		switch {
		case b.ID == "":
			errs = append(errs, FieldError{Field: "content", Message: fmt.Sprintf("line %d: the %s block has no id; write ```%s #name", line, b.Element, b.Element)})
		case !blockIDRE.MatchString(b.ID):
			errs = append(errs, FieldError{Field: "content", Message: fmt.Sprintf("line %d: the block id %q must use a to z, A to Z, 0 to 9, _ and -", line, b.ID)})
		case seen[b.ID]:
			errs = append(errs, FieldError{Field: "content", Message: fmt.Sprintf("line %d: the block id %q is used twice", line, b.ID)})
		}
		seen[b.ID] = true
		if body := bytes.TrimSpace(b.Body); len(body) > 0 && !json.Valid(body) {
			errs = append(errs, FieldError{Field: "content", Message: fmt.Sprintf("line %d: the body of block #%s is not valid JSON", line, b.ID)})
		}
		blocks = append(blocks, b)
	}
	return blocks, errs
}

// elementFence reads the info string of a fenced block. ok is false for a
// fence that is not an element block. id is empty when the fence has none.
func elementFence(cb *ast.CodeBlock, src []byte) (element, id string, ok bool) {
	if cb.CodeBlockKind != ast.CodeBlockKindFenced {
		return "", "", false
	}
	fields := strings.Fields(cb.Info.Value(src))
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "t-") {
		return "", "", false
	}
	for _, f := range fields[1:] {
		if v, found := strings.CutPrefix(f, "#"); found {
			return fields[0], v, true
		}
	}
	return fields[0], "", true
}

// findBlock returns the block with id.
func findBlock(blocks []Block, id string) (Block, bool) {
	for _, b := range blocks {
		if b.ID == id {
			return b, true
		}
	}
	return Block{}, false
}

func lineStart(src []byte, pos int) int {
	pos = max(0, min(pos, len(src)))
	return bytes.LastIndexByte(src[:pos], '\n') + 1
}

// fenceEnd returns the offset after the closing fence line of cb. An open
// fence ends at the end of the source.
func fenceEnd(src []byte, cb *ast.CodeBlock) int {
	segs := cb.Value.Segments()
	var pos int
	if len(segs) > 0 {
		pos = segs[len(segs)-1].Stop
	} else {
		// No body: the closing fence follows the info line.
		pos = cb.Info.Index().Stop
		if nl := bytes.IndexByte(src[pos:], '\n'); nl >= 0 {
			pos += nl + 1
		} else {
			return len(src)
		}
	}
	if pos > len(src) {
		return len(src)
	}
	rest := src[pos:]
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	if !isFenceLine(line) {
		return len(src)
	}
	return pos + len(line) + min(1, len(rest)-len(line))
}

func isFenceLine(line []byte) bool {
	t := bytes.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return false
	}
	return len(bytes.TrimSpace(bytes.TrimLeft(t, string(t[0])))) == 0
}

// Anchor points at a place in a doc. A text range is a quote with the text
// before and after it, which tells equal quotes apart. Block set with no
// Quote means the whole block. Quote with Block set searches that block only.
type Anchor struct {
	Block  string `json:"block,omitempty"`
	Quote  string `json:"quote,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
}

// Empty reports whether a points at nothing.
func (a Anchor) Empty() bool { return a.Block == "" && a.Quote == "" }

// Find returns the byte range of the anchor in src. A quote matches the text
// without Markdown marks, so a quote of the rendered text finds its source.
func (a Anchor) Find(src []byte) (start, end int, ok bool) {
	lo, hi := 0, len(src)
	if a.Block != "" {
		blocks, _ := ParseDoc(src)
		b, found := findBlock(blocks, a.Block)
		if !found {
			return 0, 0, false
		}
		if a.Quote == "" {
			return b.Start, b.End, true
		}
		lo, hi = b.Start, b.End
	}
	q := normalizeText(a.Quote)
	if q == "" {
		return 0, 0, false
	}
	plain, pos := projectText(src[lo:hi])
	prefix, suffix := normalizeText(a.Prefix), normalizeText(a.Suffix)
	best, bestScore := -1, -1
	for from := 0; ; {
		i := strings.Index(plain[from:], q)
		if i < 0 {
			break
		}
		i += from
		score := 0
		if prefix != "" && strings.HasSuffix(strings.TrimRight(plain[:i], " "), prefix) {
			score++
		}
		if suffix != "" && strings.HasPrefix(strings.TrimLeft(plain[i+len(q):], " "), suffix) {
			score++
		}
		if score > bestScore {
			best, bestScore = i, score
		}
		from = i + 1
	}
	if best < 0 {
		return 0, 0, false
	}
	return lo + pos[best], lo + pos[best+len(q)-1] + 1, true
}

// normalizeText strips Markdown marks from s and collapses its spaces.
func normalizeText(s string) string {
	plain, _ := projectText([]byte(s))
	return strings.TrimSpace(plain)
}

// projectText returns src without emphasis marks, code ticks, link syntax and
// repeated spaces. pos maps each byte of the result to its offset in src.
func projectText(src []byte) (string, []int) {
	var out []byte
	var pos []int
	space := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case strings.IndexByte("*_`~[", c) >= 0:
			continue
		case c == ']' && i+1 < len(src) && src[i+1] == '(':
			if j := bytes.IndexByte(src[i:], ')'); j >= 0 {
				i += j
			}
			continue
		case strings.IndexByte(" \t\n\r", c) >= 0:
			if !space {
				out, pos = append(out, ' '), append(pos, i)
			}
			space = true
			continue
		}
		space = false
		out, pos = append(out, c), append(pos, i)
	}
	return string(out), pos
}
