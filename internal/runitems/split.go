// Package runitems lists the skills, MCP servers, and instructions of this
// machine and of Trebi, keeps which harnesses give them to runs, and puts
// them together for a run. It never changes a harness file.
package runitems

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Section is one part of an instruction file. Head is its heading line, with
// the empty headings before it. Text is the rest. The sections together are
// the file again.
type Section struct {
	Name, Head, Text string
	BodyHash         string // hash of Text
	Lines            int    // lines of Text
	Whole            bool   // the file has no heading
}

var (
	fenceLine   = regexp.MustCompile("^ {0,3}(```|~~~)")
	headingLine = regexp.MustCompile(`^ {0,3}(?:#[ \t]+|##[ \t]*)([^#\s].*?)[ \t#]*$`)
)

// Split cuts file at each # and ## heading outside a code block. label names
// the file for a file with no heading.
func Split(file []byte, label string) []Section { //nolint:gocyclo // one pass over the lines, one over the parts
	text := strings.ReplaceAll(strings.ReplaceAll(string(file), "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	lastFence := map[string]int{}
	for n, l := range lines {
		if m := fenceLine.FindStringSubmatch(l); m != nil {
			lastFence[m[1]] = n
		}
	}
	type part struct {
		name, head string
		body       []string
	}
	parts := []*part{{}}
	open := ""
	for n, l := range lines {
		mark := ""
		if m := fenceLine.FindStringSubmatch(l); m != nil {
			mark = m[1]
		}
		switch {
		case open != "":
			if mark == open {
				open = ""
			}
		case mark != "" && lastFence[mark] > n: // a block that never ends is plain text
			open = mark
		default:
			if m := headingLine.FindStringSubmatch(l); m != nil {
				parts = append(parts, &part{name: m[1], head: l})
				continue
			}
		}
		last := parts[len(parts)-1]
		last.body = append(last.body, l)
	}

	var out []Section
	carry := "" // a heading with no text goes with the next section
	for _, p := range parts {
		body := strings.TrimSpace(strings.Join(p.body, "\n"))
		if body == "" {
			if p.head != "" {
				carry += p.head + "\n"
			}
			continue
		}
		out = append(out, Section{Name: p.name, Head: carry + p.head, Text: body})
		carry = ""
	}
	if all := strings.TrimSpace(text); len(out) == 0 && all != "" {
		out = append(out, Section{Text: all})
	} else if carry != "" {
		out[len(out)-1].Text += "\n" + strings.TrimSpace(carry)
	}

	seen := map[string]int{}
	for i := range out {
		s := &out[i]
		s.Whole = len(out) == 1 && s.Head == ""
		if s.Whole {
			s.Name = "All of " + label
		} else if s.Name == "" {
			s.Name = "Start of the file"
		}
		seen[s.Name]++
		if n := seen[s.Name]; n > 1 {
			s.Name = fmt.Sprintf("%s (%d)", s.Name, n)
		}
		s.Lines = strings.Count(s.Text, "\n") + 1
		s.BodyHash = hashOf(s.Text)
	}
	return out
}

// full is the section as it stands in the file.
func (s Section) full() string {
	if s.Head == "" {
		return s.Text
	}
	return s.Head + "\n" + s.Text
}

func hashOf(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}
