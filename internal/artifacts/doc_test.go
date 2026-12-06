package artifacts

import (
	"strings"
	"testing"
)

const sampleDoc = "# Title\n\nSome **bold** text and `code` here.\n\n```t-chart #revenue\n{\"type\":\"bar\"}\n```\n\nSome text. Some text.\n\n- item\n  ```t-x #inner\n  {}\n  ```\n\n~~~t-kpi #k1 extra\n{\"v\":1}\n~~~\n\n```go\nfmt.Println()\n```\n\n```t-empty #e\n```\n"

func TestParseDoc(t *testing.T) {
	t.Parallel()
	blocks, errs := ParseDoc([]byte(sampleDoc))
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	var ids []string
	for _, b := range blocks {
		ids = append(ids, b.Element+"#"+b.ID)
	}
	if got := strings.Join(ids, " "); got != "t-chart#revenue t-kpi#k1 t-empty#e" {
		t.Fatalf("blocks: %s", got)
	}
	b := blocks[0]
	if got := sampleDoc[b.Start:b.End]; got != "```t-chart #revenue\n{\"type\":\"bar\"}\n```\n" {
		t.Fatalf("range: %q", got)
	}
	if got := strings.TrimSpace(string(b.Body)); got != `{"type":"bar"}` {
		t.Fatalf("body: %q", got)
	}
	if got := sampleDoc[blocks[1].Start:blocks[1].End]; got != "~~~t-kpi #k1 extra\n{\"v\":1}\n~~~\n" {
		t.Fatalf("range: %q", got)
	}
	if got := sampleDoc[blocks[2].Start:blocks[2].End]; got != "```t-empty #e\n```\n" {
		t.Fatalf("range: %q", got)
	}

	for name, src := range map[string]string{
		"duplicate id": "```t-a #x\n{}\n```\n\n```t-b #x\n{}\n```\n",
		"missing id":   "```t-chart\n{}\n```\n",
		"bad id":       "```t-chart #a.b\n{}\n```\n",
		"bad json":     "```t-chart #c\n{oops\n```\n",
	} {
		if _, errs := ParseDoc([]byte(src)); len(errs) != 1 || errs[0].Field != "content" {
			t.Errorf("%s: errors %v", name, errs)
		}
	}
	if blocks, errs := ParseDoc([]byte("```t-chart #open\n{}")); len(errs) != 0 || len(blocks) != 1 || blocks[0].End != len("```t-chart #open\n{}") {
		t.Errorf("open fence: %v %v", blocks, errs)
	}
}

func TestAnchorFind(t *testing.T) {
	t.Parallel()
	src := []byte(sampleDoc)
	second := strings.LastIndex(sampleDoc, "Some text.")
	tests := []struct {
		name   string
		a      Anchor
		ok     bool
		want   string
		wantAt int
	}{
		{"second of two by suffix", Anchor{Quote: "Some text.", Prefix: "Some text. ", Suffix: "- item"}, true, "Some text.", second},
		{"first without context", Anchor{Quote: "Some text."}, true, "Some text.", strings.Index(sampleDoc, "Some text.")},
		{"prefix picks the second", Anchor{Quote: "Some text.", Prefix: "Some text."}, true, "Some text.", second},
		{"marks are skipped", Anchor{Quote: "Some bold text and code here"}, true, "Some **bold** text and `code` here", strings.Index(sampleDoc, "Some **bold**")},
		{"whole block", Anchor{Block: "revenue"}, true, "```t-chart #revenue\n{\"type\":\"bar\"}\n```\n", strings.Index(sampleDoc, "```t-chart")},
		{"quote in a block", Anchor{Block: "revenue", Quote: "bar"}, true, "bar", strings.Index(sampleDoc, "bar")},
		{"missing quote", Anchor{Quote: "not in the doc"}, false, "", 0},
		{"missing block", Anchor{Block: "nope"}, false, "", 0},
		{"quote outside the block", Anchor{Block: "revenue", Quote: "Title"}, false, "", 0},
		{"empty", Anchor{}, false, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start, end, ok := tc.a.Find(src)
			if ok != tc.ok {
				t.Fatalf("ok = %v", ok)
			}
			if ok && (string(src[start:end]) != tc.want || start != tc.wantAt) {
				t.Fatalf("got %q at %d, want %q at %d", src[start:end], start, tc.want, tc.wantAt)
			}
		})
	}
}
