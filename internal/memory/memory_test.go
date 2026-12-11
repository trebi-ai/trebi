package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// filledExample is a filled v3 file, byte for byte.
const filledExample = `<!-- trebi memory v3. Keep these two sections in this order. Do not add other "## " headings. -->
# Memory

## Context
Daily monitor. Sends one email when a topic's R value crosses 0.8.
Topics come from ` + "`topics.yaml`" + ` next to this file.

## Lessons
- [2026-08-02 09:00] Skip duplicate alerts within 24h.
- [2026-09-01] The API rate limits at 60 req/min. Back off 10s.
  Retry once.
`

// legacyV2 is a v2 file with a Log section.
const legacyV2 = `<!-- trebi memory v2. Keep these three sections in this order. Do not add other "## " headings. -->
# Memory

## Context
Daily monitor.

## Lessons
- [2026-08-02 09:00] Skip duplicate alerts within 24h.

## Log
<!-- One bullet per event. -->
- [2026-09-13 08:00] topic B crossed 0.8 (R 0.83). Alerted.
- [2026-09-14] topic A 0.41, topic B 0.85. No alert.
  Two topics scanned in 4s.
`

// head is the marker + H1 prefix shared by hand-built inputs.
const head = markerLine + "\n# Memory\n"

func TestParseSkeleton(t *testing.T) {
	t.Parallel()
	doc, issues := Parse(Skeleton())
	if len(issues) != 0 {
		t.Fatalf("skeleton has issues: %v", issues)
	}
	if doc.Context != "" || len(doc.Lessons) != 0 {
		t.Fatalf("skeleton not empty: %+v", doc)
	}
}

func TestParseTwoSections(t *testing.T) {
	t.Parallel()
	doc, issues := Parse([]byte(filledExample))
	if len(issues) != 0 {
		t.Fatalf("filled example has issues: %v", issues)
	}
	wantCtx := "Daily monitor. Sends one email when a topic's R value crosses 0.8.\nTopics come from `topics.yaml` next to this file."
	if doc.Context != wantCtx {
		t.Fatalf("Context = %q", doc.Context)
	}
	if len(doc.Lessons) != 2 {
		t.Fatalf("lessons %d", len(doc.Lessons))
	}
	if doc.Lessons[0].At != "2026-08-02 09:00" || doc.Lessons[0].Line != 9 {
		t.Fatalf("lesson[0] = %+v", doc.Lessons[0])
	}
	if doc.Lessons[1].At != "2026-09-01" || doc.Lessons[1].Line != 10 {
		t.Fatalf("lesson[1] = %+v", doc.Lessons[1])
	}
	if doc.Lessons[1].Text != "The API rate limits at 60 req/min. Back off 10s.\nRetry once." {
		t.Fatalf("lesson[1].Text = %q", doc.Lessons[1].Text)
	}
	// IDs are 8-hex sha256 of section, stamp, text.
	sum := sha256.Sum256([]byte("Lessons\x002026-08-02 09:00\x00Skip duplicate alerts within 24h."))
	if doc.Lessons[0].ID != hex.EncodeToString(sum[:4]) {
		t.Fatalf("lesson[0].ID = %s", doc.Lessons[0].ID)
	}
}

func TestLogSectionIsUnknown(t *testing.T) {
	t.Parallel()
	_, issues := Parse([]byte(legacyV2))
	if iss := issueByCode(t, issues, "unknown_section"); iss.Line != 10 || !strings.Contains(iss.Msg, `"Log"`) {
		t.Fatalf("unknown_section = %+v", iss)
	}
}

func TestSplitLegacyLog(t *testing.T) {
	t.Parallel()
	rest, entries := SplitLegacyLog([]byte(legacyV2))
	want := markerLine + "\n# Memory\n\n## Context\nDaily monitor.\n\n## Lessons\n- [2026-08-02 09:00] Skip duplicate alerts within 24h.\n"
	if string(rest) != want {
		t.Fatalf("rest:\n%q\nwant:\n%q", rest, want)
	}
	if issues := Validate(rest, Options{}); len(issues) != 0 {
		t.Fatalf("v3 bytes have issues: %v", issues)
	}
	if len(entries) != 2 || entries[0].At != "2026-09-13 08:00" || entries[1].At != "2026-09-14" {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[1].Text != "topic A 0.41, topic B 0.85. No alert.\nTwo topics scanned in 4s." {
		t.Fatalf("continuation lost: %q", entries[1].Text)
	}
	if entries[0].ID == "" || entries[0].ID == entries[1].ID {
		t.Fatalf("ids = %q %q", entries[0].ID, entries[1].ID)
	}
	// A Log in the middle keeps the section after it.
	mid := strings.Replace(legacyV2, "## Lessons\n- [2026-08-02 09:00] Skip duplicate alerts within 24h.\n\n", "", 1) +
		"\n## Lessons\n- [2026-08-02 09:00] keep\n"
	rest, entries = SplitLegacyLog([]byte(mid))
	if len(entries) != 2 || !strings.Contains(string(rest), "## Lessons\n- [2026-08-02 09:00] keep\n") || strings.Contains(string(rest), "## Log") {
		t.Fatalf("mid rest:\n%s\nentries %+v", rest, entries)
	}
	// A v3 file is unchanged.
	rest, entries = SplitLegacyLog([]byte(filledExample))
	if string(rest) != filledExample || entries != nil {
		t.Fatalf("v3 changed: %q %+v", rest, entries)
	}
}

func TestParseOldLedgerIsNotSpecial(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"old ledger": "# Memory\n\nDated notes follow below.\n\n[2026-09-01] First.\n",
		"empty file": "",
		"only text":  "just some notes\n",
	}
	for name, in := range cases {
		doc, issues := Parse([]byte(in))
		if len(doc.Lessons) != 0 {
			t.Fatalf("%s: doc=%+v", name, doc)
		}
		issueByCode(t, issues, "no_marker")
		issueByCode(t, issues, "missing_section")
		issueByCode(t, Validate([]byte(in), Options{}), "missing_section")
	}
	// An old State heading is an unknown section.
	_, issues := Parse([]byte(head + "## Context\n\n## State\nx\n\n## Lessons\n"))
	if issueByCode(t, issues, "unknown_section").Line != 5 {
		t.Fatalf("issues: %v", issues)
	}
}

func TestErrorCodes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		code string
		line int
	}{
		{"no_marker", "# Memory\n\n## Context\nx\n", "no_marker", 1},
		{"stray_heading_head", head + "# Again\n", "stray_heading", 3},
		{"stray_heading_section", head + "## Context\n# X\n", "stray_heading", 4},
		{"stray_text", head + "hello\n", "stray_text", 3},
		{"missing_section", markerLine + "\n## Lessons\n", "missing_section", 2},
		{"unknown_section", head + "## Context\n\n## Notes\nmore\n", "unknown_section", 5},
		{"duplicate_section", head + "## Context\n\n## Lessons\n- [2026-09-01] a\n\n## Lessons\n- [2026-09-02] b\n", "duplicate_section", 8},
		{"section_order", markerLine + "\n## Lessons\n\n## Context\n", "section_order", 2},
		{"bad_entry", head + "## Context\n\n## Lessons\nplain text\n", "bad_entry", 6},
		{"empty_entry", head + "## Context\n\n## Lessons\n- [2026-09-01] \n", "empty_entry", 6},
		{"continuation_no_entry", head + "## Context\n\n## Lessons\n  orphan\n", "bad_entry", 6},
	}
	for _, tc := range cases {
		_, issues := Parse([]byte(tc.in))
		iss := issueByCode(t, issues, tc.code)
		if iss.Line != tc.line {
			t.Errorf("%s: line = %d, want %d (issues %v)", tc.name, iss.Line, tc.line, issues)
		}
	}
}

func TestVerbatimIssueMessages(t *testing.T) {
	t.Parallel()
	// The bad lesson line lands on line 8.
	in := markerLine + "\n# Memory\n\n## Context\nc\n\n## Lessons\nplain text\n"
	_, issues := Parse([]byte(in))
	got := FormatIssues("MEMORY.md", issues)
	want := `MEMORY.md:8: lessons entry must start with "- [YYYY-MM-DD HH:MM] " or "- [YYYY-MM-DD] "`
	if len(got) == 0 || got[0] != want {
		t.Fatalf("bad_entry message = %q", got)
	}

	_, issues = Parse([]byte(markerLine + "\n## Context\n"))
	iss := issueByCode(t, issues, "missing_section")
	if iss.Msg != `missing section "## Lessons" (sections in order: Context, Lessons)` || iss.Line != 2 {
		t.Fatalf("missing_section = %+v", iss)
	}
}

func TestValidateCaps(t *testing.T) {
	t.Parallel()
	if issues := Validate([]byte(filledExample), Options{}); len(issues) != 0 {
		t.Fatalf("valid file reported issues: %v", issues)
	}
	// Input with no marker is never valid.
	issues := Validate([]byte("# Memory\n\n[2026-09-01] x\n"), Options{})
	issueByCode(t, issues, "no_marker")
}

func TestCommentsAndH3(t *testing.T) {
	t.Parallel()
	in := head + "<!-- a comment -->\n\n## Context\n### Subhead\nText.\n<!-- inline note -->\n\n## Lessons\n<!-- wait -->\n- [2026-09-01] lesson\n- [2026-09-02] second\n<!-- trailing -->\n"
	doc, issues := Parse([]byte(in))
	if len(issues) != 0 {
		t.Fatalf("issues: %v", issues)
	}
	if doc.Context != "### Subhead\nText." {
		t.Fatalf("Context = %q", doc.Context)
	}
	if len(doc.Lessons) != 2 {
		t.Fatalf("entries: %+v", doc.Lessons)
	}
}

func TestFencedHeadingStillError(t *testing.T) {
	t.Parallel()
	// Documented limit: the parser is line-based, so "## " inside a fence
	// in Context is still a section heading.
	in := head + "## Context\n```\n## not a section\n```\n\n## Lessons\n"
	_, issues := Parse([]byte(in))
	if issueByCode(t, issues, "unknown_section").Line != 5 {
		t.Fatalf("issues: %v", issues)
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"filled example": filledExample,
		"skeleton":       string(Skeleton()),
	} {
		doc, issues := Parse([]byte(in))
		if len(issues) != 0 {
			t.Fatalf("%s: issues %v", name, issues)
		}
		if out := string(doc.Marshal()); out != in {
			t.Errorf("%s: round trip mismatch:\n%q\n%q", name, in, out)
		}
	}
	// Trailing whitespace inside Context survives the round trip. Empty
	// sections re-emit their comments, so the input carries them.
	in := markerLine + "\n# Memory\n\n## Context\nline one  \nline two\n\n## Lessons\n" + sectionComments["Lessons"] + "\n"
	doc, _ := Parse([]byte(in))
	if doc.Context != "line one  \nline two" {
		t.Fatalf("Context = %q", doc.Context)
	}
	if out := string(doc.Marshal()); out != in {
		t.Errorf("whitespace round trip:\n%q\n%q", in, out)
	}
}

func TestAddRemove(t *testing.T) {
	t.Parallel()
	doc := &Doc{}
	stampRe := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$`)
	lesson := doc.AddLesson("", "back off on 429")
	if !stampRe.MatchString(lesson.At) {
		t.Fatalf("AddLesson stamped %q", lesson.At)
	}
	// A doc built by hand marshals with comments in empty sections only.
	out := string(doc.Marshal())
	if !strings.Contains(out, "## Context\n"+sectionComments["Context"]) {
		t.Fatalf("empty Context kept no comment:\n%s", out)
	}
	if !strings.Contains(out, "- ["+lesson.At+"] back off on 429") {
		t.Fatalf("lesson entry missing:\n%s", out)
	}
	if doc.Remove("log", lesson.ID) || doc.Remove("context", lesson.ID) {
		t.Fatal("Remove of another section returned true")
	}
	if doc.Remove("lessons", "00000000") {
		t.Fatal("Remove unknown id returned true")
	}
	if !doc.Remove("lessons", lesson.ID) || len(doc.Lessons) != 0 {
		t.Fatalf("Remove lesson failed: %+v", doc.Lessons)
	}
}

func TestRenderTwoSections(t *testing.T) {
	t.Parallel()
	doc, _ := Parse([]byte(filledExample))
	out := Render(doc)
	if !strings.HasPrefix(out, "## Context\nDaily monitor.") {
		t.Fatalf("prefix:\n%s", out)
	}
	if strings.Contains(out, "## Log") || strings.Contains(out, "## State") {
		t.Fatalf("v3 render has another section:\n%s", out)
	}
	// Lessons are newest first.
	if strings.Index(out, "[2026-09-01]") > strings.Index(out, "[2026-08-02 09:00]") {
		t.Fatalf("lessons not newest first:\n%s", out)
	}
	if empty := Render(&Doc{}); strings.Count(empty, "(empty)") != 2 {
		t.Fatalf("empty render:\n%s", empty)
	}
}

func TestSkeletonV3(t *testing.T) {
	t.Parallel()
	sk := string(Skeleton())
	if !strings.HasPrefix(sk, `<!-- trebi memory v3. Keep these two sections in this order.`) {
		t.Fatalf("marker:\n%s", sk)
	}
	if strings.Contains(sk, "## Log") || !strings.Contains(sk, "## Context\n") || !strings.Contains(sk, "## Lessons\n") {
		t.Fatalf("sections:\n%s", sk)
	}
}

func TestProtocolRequireNote(t *testing.T) {
	t.Parallel()
	base := Protocol(Options{}, ProtocolInfo{})
	for _, want := range []string{
		"Keep its two sections in order: Context, Lessons.",
		"Keep records in `trebi state`.",
		"`trebi note \"<text>\" --kind done|decided|booked|asked|note`",
		"`trebi recall \"<words>\"`",
		"record it with `trebi question ask` after the send",
	} {
		if !strings.Contains(base, want) {
			t.Fatalf("protocol lacks %q: %q", want, base)
		}
	}
	gate := "When this run sends a message, changes a record, or saves an artifact, write at least one note before you print the completion line."
	if strings.Contains(base, gate) || strings.Contains(base, "Log") || strings.Contains(base, "Trim it") {
		t.Fatalf("plain protocol: %q", base)
	}
	if p := Protocol(Options{RequireNote: true}, ProtocolInfo{}); !strings.Contains(p, gate) {
		t.Fatalf("require_note protocol: %q", p)
	}
	cases := []struct {
		name string
		opt  Options
		info ProtocolInfo
		want []string
		not  []string
	}{
		{"over cap", Options{MaxBytes: 16384}, ProtocolInfo{PromptBytes: 41 * 1024}, []string{"Memory is 41 KB in the prompt; the cap is 16 KB. Trim it this run."}, nil},
		{"under cap", Options{MaxBytes: 16384}, ProtocolInfo{PromptBytes: 100}, nil, []string{"Trim it"}},
		{"cap off", Options{}, ProtocolInfo{PromptBytes: 1 << 20}, nil, []string{"Trim it"}},
	}
	for _, tc := range cases {
		p := Protocol(tc.opt, tc.info)
		for _, w := range tc.want {
			if !strings.Contains(p, w) {
				t.Errorf("%s: lacks %q: %q", tc.name, w, p)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(p, n) {
				t.Errorf("%s: has %q: %q", tc.name, n, p)
			}
		}
	}
	doc, _ := Parse([]byte(filledExample))
	if got := NewProtocolInfo(doc); got.PromptBytes != len(Render(doc)) {
		t.Fatalf("NewProtocolInfo = %+v", got)
	}
}

func TestV1MarkerPasses(t *testing.T) {
	t.Parallel()
	v1 := strings.Replace(filledExample, markerLine,
		`<!-- trebi memory v2. Keep these three sections in this order. Do not add other "## " headings. -->`, 1)
	if issues := Validate([]byte(v1), Options{}); len(issues) != 0 {
		t.Fatalf("v2 marker: %v", issues)
	}
	doc, _ := Parse([]byte(v1))
	if !strings.HasPrefix(string(doc.Marshal()), markerLine) {
		t.Fatal("Marshal does not write the v3 marker")
	}
}

func TestPromptSizeCap(t *testing.T) {
	t.Parallel()
	doc := &Doc{Context: strings.Repeat("c", 2000)}
	doc.AddLesson("2026-09-01", strings.Repeat("x", 1000))
	data := doc.Marshal()
	opt := Options{MaxBytes: 1024}
	iss := issueByCode(t, Validate(data, opt), "too_large")
	parsed, _ := Parse(data)
	total := len(Render(parsed))
	want := fmt.Sprintf("memory is %d KB in the prompt (Context 2 KB, Lessons 1 KB); the cap is 1 KB. "+
		"Trim it to 1 KB or less, so that the next runs have room. "+
		"Trim it in this order: 1. Lessons: merge duplicates, make each lesson one short rule, remove lessons that Context or the job file now covers. "+
		"2. Context: move instructions to the job file. Move records to `trebi state`.", (total+1023)/1024)
	if iss.Msg != want {
		t.Fatalf("too_large:\n%s\nwant:\n%s", iss.Msg, want)
	}
	opt.MaxBytes = total
	if issues := Validate(data, opt); hasCode(issues, "too_large") {
		t.Fatalf("cap at render size failed: %v", issues)
	}
	opt.MaxBytes = 0
	if hasCode(Validate(data, opt), "too_large") {
		t.Fatal("max_bytes 0 reported too_large")
	}
}

func TestHash(t *testing.T) {
	t.Parallel()
	data := []byte("hello memory")
	sum := sha256.Sum256(data)
	if got := Hash(data); got != hex.EncodeToString(sum[:16]) {
		t.Fatalf("Hash = %s", got)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(filledExample))
	f.Add(Skeleton())
	f.Add([]byte("# Memory\n\n[2026-09-01] x\n"))
	f.Add([]byte(legacyV2))
	f.Add([]byte("## Log\n- [2026-09-01]\n  cont\n\x00\xff"))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, _ := Parse(data)
		_ = Validate(data, Options{MaxBytes: 4096})
		_ = Render(doc)
		_ = doc.Marshal()
		_, _ = SplitLegacyLog(data)
	})
}

func issueByCode(t *testing.T, issues []Issue, code string) Issue {
	t.Helper()
	for _, iss := range issues {
		if iss.Code == code {
			return iss
		}
	}
	t.Fatalf("issue %q not found in %v", code, issues)
	return Issue{}
}

func hasCode(issues []Issue, code string) bool {
	for _, iss := range issues {
		if iss.Code == code {
			return true
		}
	}
	return false
}
