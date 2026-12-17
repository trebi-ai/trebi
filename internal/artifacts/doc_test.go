package artifacts

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/job"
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

func TestDocPreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		src       string
		want, not []string
	}{
		{name: "markdown renders", src: "# Plan\n\n- one\n- two\n\n| a | b |\n|---|---|\n| 1 | 2 |\n",
			want: []string{"<h1", "Plan</h1>", "<li>one</li>", "<table>", "<td>1</td>"}},
		{name: "chart height", src: "```t-chart #c\n{\"mark\":\"bar\",\"height\":420}\n```\n",
			want: []string{`<div class="t-skel" data-el="t-chart" style="height:420px"></div>`}},
		{name: "chart default height", src: "```t-chart #c\n{\"mark\":\"bar\"}\n```\n", want: []string{`style="height:280px"`}},
		{name: "kpi and table", src: "```t-kpi #k\n{}\n```\n\n```t-table #t\n{}\n```\n",
			want: []string{`data-el="t-kpi" style="height:88px"`, `data-el="t-table" style="height:240px"`}},
		{name: "card", src: "```t-card #c\n{\"heading\":\"A\"}\n```\n", want: []string{`data-el="t-card" style="height:120px"`}},
		{name: "bars rows", src: "```t-bars #b\n{\"rows\":[{\"label\":\"a\"},{\"label\":\"b\"},{\"label\":\"c\"}]}\n```\n", want: []string{`data-el="t-bars" style="height:110px"`}},
		{name: "bars default", src: "```t-bars #b\n{}\n```\n", want: []string{`data-el="t-bars" style="height:160px"`}},
		{name: "dataset gives nothing", src: "Text\n\n```t-dataset #d\n{\"name\":\"deals\"}\n```\n", want: []string{"<p>Text</p>"}, not: []string{"t-skel", "deals"}},
		{name: "script and javascript links go", src: "<script>alert(1)</script>\n\n[x](javascript:alert(1))\n\n<img src=x onerror=alert(1)>\n",
			not: []string{"<script", "javascript:", "onerror"}},
		{name: "a fence in a list stays code", src: "- item\n  ```t-chart #in\n  {}\n  ```\n", want: []string{"<code"}, not: []string{"t-skel"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := string(docPreview([]byte(tc.src)))
			if again := string(docPreview([]byte(tc.src))); again != got {
				t.Fatalf("preview is not stable:\n%s\n%s", got, again)
			}
			if !strings.HasPrefix(got, "<div data-prerender>") || !strings.HasSuffix(got, "</div>") || strings.Contains(got, "<t-") {
				t.Fatalf("got %q", got)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("no %q in %q", w, got)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(got, n) {
					t.Errorf("%q in %q", n, got)
				}
			}
		})
	}
	if got := docPreview(bytes.Repeat([]byte("a"), maxDocPreview+1)); got != nil {
		t.Fatalf("a doc over 1 MiB: %d bytes", len(got))
	}
}

func TestDocPreloads(t *testing.T) {
	t.Parallel()
	g := elements.Preload{V: 1,
		Entries: map[string][]string{"doc.js": {"doc.js", "index.js", "chunks/registry.js", "trebi.js"}},
		Lazy: map[string][]string{
			"markdown":    {"chunks/markdown.js"},
			"data":        {"chunks/hyparquet.js", "chunks/registry.js"},
			"chart":       {"chunks/core.js", "chunks/helper.js"},
			"chart:bar":   {"chunks/bar.js", "chunks/helper.js"},
			"chart:arc":   {"chunks/arc.js"},
			"chart:donut": {"chunks/arc.js"},
		}}
	mod := func(p string) string { return `<link rel="modulepreload" href="/_t/elements@1/` + p + `">` }
	fetch := func(p string) string {
		return `<link rel="preload" as="fetch" crossorigin="anonymous" href="` + p + `">`
	}
	blocks := func(src string) []Block {
		b, errs := ParseDoc([]byte(src))
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		return b
	}
	bar := blocks("```t-chart #c\n{\"mark\":\"bar\",\"data\":\"deals\"}\n```\n\n```t-kpi #k\n{\"data\":\"gone\"}\n```\n")
	got := docPreloads(bar, g, "1", []string{"deals", "other"})
	want := []string{mod("doc.js"), mod("index.js"), mod("chunks/registry.js"), mod("trebi.js"), mod("chunks/markdown.js"),
		mod("chunks/hyparquet.js"), mod("chunks/core.js"), mod("chunks/helper.js"), mod("chunks/bar.js"),
		fetch("doc.md"), fetch("data/deals/_dataset.json")}
	if !slices.Equal(got, want) {
		t.Fatalf("bar and kpi:\n got %q\nwant %q", got, want)
	}
	if again := docPreloads(bar, g, "1", []string{"deals", "other"}); !slices.Equal(again, got) {
		t.Fatal("the order is not stable")
	}

	donut := docPreloads(blocks("```t-chart #c\n{\"mark\":{\"type\":\"donut\"}}\n```\n"), g, "1", nil)
	if !slices.Contains(donut, mod("chunks/arc.js")) || slices.Contains(donut, mod("chunks/bar.js")) {
		t.Fatalf("donut: %q", donut)
	}
	unknown := docPreloads(blocks("```t-chart #c\n{\"mark\":\"spiral\"}\n```\n"), g, "1", nil)
	if !slices.Contains(unknown, mod("chunks/core.js")) || slices.Contains(unknown, mod("chunks/bar.js")) || slices.Contains(unknown, mod("chunks/arc.js")) {
		t.Fatalf("unknown mark: %q", unknown)
	}
	literal := docPreloads(blocks("```t-kpi #k\n{\"text\":\"3\"}\n```\n\n```t-card #c\n{}\n```\n"), g, "1", nil)
	if slices.Contains(literal, mod("chunks/hyparquet.js")) {
		t.Fatalf("literal kpi loads data: %q", literal)
	}
	query := docPreloads(blocks("```t-query #q\n{\"sql\":\"select 1\"}\n```\n"), g, "1", nil)
	if !slices.Contains(query, mod("chunks/hyparquet.js")) {
		t.Fatalf("query loads no data: %q", query)
	}
	text := docPreloads(nil, g, "1", []string{"deals"})
	if slices.Contains(text, mod("chunks/hyparquet.js")) || slices.Contains(text, mod("chunks/core.js")) || len(text) != 6 {
		t.Fatalf("plain text: %q", text)
	}
}

func TestDocViewerPage(t *testing.T) {
	t.Parallel()
	head := []string{`<link rel="modulepreload" href="/_t/elements@1/doc.js">`}
	page := []byte(`<!doctype html><html><head lang="en"><title>d</title></head><body><t-markdown src="doc.md"><!--trebi:doc--></t-markdown></body></html>`)
	got := string(docViewerPage(page, []byte("<div data-prerender><p>Hi</p></div>"), head))
	want := `<!doctype html><html><head lang="en">` + head[0] + `<title>d</title></head><body><t-markdown src="doc.md"><div data-prerender><p>Hi</p></div></t-markdown></body></html>`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	old := []byte(`<!doctype html><html><head><title>d</title></head><body><t-markdown src="doc.md"></t-markdown></body></html>`)
	if got := string(docViewerPage(old, []byte("<p>Hi</p>"), head)); got != `<!doctype html><html><head>`+head[0]+`<title>d</title></head><body><t-markdown src="doc.md"></t-markdown></body></html>` {
		t.Fatalf("no marker: %s", got)
	}
	if got := docViewerPage(page, nil, nil); !bytes.Equal(got, page) {
		t.Fatalf("no preview and no tags: %s", got)
	}
	r := 4
	tag := themeTag(&job.StyleYAML{Accent: "#000000", Palette: []string{"#4b4fd6", "#1d9a6c"}, Font: "IBM Plex Sans", Radius: &r})
	if want := `<style id="trebi-report-theme">html:root:root{--t-chart-1:#4b4fd6;--t-chart-2:#1d9a6c;--t-font-sans:"IBM Plex Sans","Inter Variable","Inter",ui-sans-serif,system-ui,sans-serif;--t-radius:4px;}</style>`; tag != want {
		t.Fatalf("theme tag\n got %s\nwant %s", tag, want)
	}
	if tag := themeTag(&job.StyleYAML{Accent: "#000000"}); tag != "" || themeTag(nil) != "" {
		t.Fatalf("a theme with no page key gives %q", tag)
	}
}
