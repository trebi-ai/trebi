package artifacts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	ghtml "github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/text"

	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/email"
)

// docParser reads Markdown the way the viewer and the exports do.
//
//nolint:gochecknoglobals // goldmark parsers are safe for concurrent use
var docParser = parser.New(parser.WithExtensions(extension.GFMParser))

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

// maxDocPreview is the largest doc that the daemon renders into the viewer page.
const maxDocPreview = 1 << 20

// docMarker is the place in doc.html where the rendered text goes.
const docMarker = "<!--trebi:doc-->"

// skelHeights is the height in pixels of the skeleton of each element that
// draws a box. An element that is not here, such as t-dataset, draws nothing.
//
//nolint:gochecknoglobals // static table, never mutated
var skelHeights = map[string]int{
	"t-chart": 280, "t-kpi": 88, "t-table": 240, "t-form": 120, "t-ask": 120, "t-param": 40, "t-button": 40, "t-card": 120,
	"t-bars": 160,
}

// docPreview renders the Markdown of a doc into the light DOM of the viewer
// page, so the text shows before the elements load. Each element block
// becomes a skeleton of its height. The HTML passes the sanitizer of the
// export and never holds a t-* tag, so no element upgrades twice. It returns
// nil for a doc larger than maxDocPreview.
func docPreview(src []byte) []byte {
	if len(src) > maxDocPreview {
		return nil
	}
	root := docParser.Parse(src)
	// The doc cannot hold its own hash, and the page bytes stay stable.
	sum := sha256.Sum256(src)
	prefix := "trebi-skel-" + hex.EncodeToString(sum[:8]) + "-"
	var skels []string
	var olds, news []ast.Node
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		cb, ok := n.(*ast.CodeBlock)
		if !ok {
			continue
		}
		element, _, ok := elementFence(cb, src)
		if !ok {
			continue
		}
		olds = append(olds, n)
		h, ok := skelHeight(element, cb.Value.Bytes(src))
		if !ok {
			news = append(news, nil)
			continue
		}
		p := ast.NewParagraph()
		p.AppendChild(ast.NewText(text.NewSingleLineValueFromString(prefix+strconv.Itoa(len(skels)), nil)))
		news = append(news, p)
		skels = append(skels, `<div class="t-skel" data-el="`+element+`" style="height:`+strconv.Itoa(h)+`px"></div>`)
	}
	for i, old := range olds {
		if news[i] == nil {
			root.RemoveChild(old)
		} else {
			root.ReplaceChild(old, news[i])
		}
	}
	var raw bytes.Buffer
	if err := ghtml.New(ghtml.WithExtensions(extension.GFMHTMLRenderer)).Render(&raw, src, root); err != nil {
		return nil
	}
	body := email.SanitizeHTML(raw.String())
	for i, skel := range skels {
		body = strings.Replace(body, "<p>"+prefix+strconv.Itoa(i)+"</p>", skel, 1)
	}
	return []byte("<div data-prerender>" + body + "</div>")
}

// skelHeight gives the skeleton height of a block. A chart takes a numeric
// height from its body. A bars block grows with its rows.
func skelHeight(element string, body []byte) (int, bool) {
	h, ok := skelHeights[element]
	if !ok {
		return h, ok
	}
	switch element {
	case "t-chart":
		var spec struct {
			Height json.Number `json:"height"`
		}
		if json.Unmarshal(body, &spec) == nil {
			if v, err := spec.Height.Float64(); err == nil && v >= 40 && v <= 2000 {
				h = int(v)
			}
		}
	case "t-bars":
		var bars struct {
			Rows []json.RawMessage `json:"rows"`
		}
		if json.Unmarshal(body, &bars) == nil && len(bars.Rows) > 0 {
			h = min(32+26*len(bars.Rows), 2000)
		}
	}
	return h, true
}

// themeTag is the style tag that sets the page tokens of a report theme:
// the chart palette, the font, and the radius. html:root:root wins over the
// light and dark rules of the elements CSS. It is "" when t sets none. Save
// validated the values (a font has no quote), so they go into the CSS as
// they are.
func themeTag(t *Theme) string {
	if t == nil {
		return ""
	}
	var css strings.Builder
	for i, c := range t.Palette {
		fmt.Fprintf(&css, "--t-chart-%d:%s;", i+1, c)
	}
	if t.Font != "" {
		fmt.Fprintf(&css, `--t-font-sans:"%s","Inter Variable","Inter",ui-sans-serif,system-ui,sans-serif;`, t.Font)
	}
	if t.Radius != nil {
		fmt.Fprintf(&css, "--t-radius:%dpx;", *t.Radius)
	}
	if css.Len() == 0 {
		return ""
	}
	return `<style id="trebi-report-theme">html:root:root{` + css.String() + `}</style>`
}

// dataElements are the elements that read a dataset.
//
//nolint:gochecknoglobals // static table, never mutated
var dataElements = []string{"t-chart", "t-table", "t-kpi", "t-dataset", "t-query", "t-param"}

// docPreloads gives the head tags that start the downloads of a doc viewer
// page early: modulepreload for the doc closure, the markdown part, the data
// part when a block reads data, and the chart parts of each chart mark; and a
// fetch preload of doc.md and of the index of each dataset that a block names
// and the artifact has. g is the preload graph of build elements@major.
func docPreloads(blocks []Block, g elements.Preload, major string, datasets []string) []string {
	var mods, fetches []string
	add := func(list *[]string, paths ...string) {
		for _, p := range paths {
			if !slices.Contains(*list, p) {
				*list = append(*list, p)
			}
		}
	}
	add(&mods, g.Entries["doc.js"]...)
	add(&mods, g.Lazy["markdown"]...)
	add(&fetches, DocEntry)
	var marks []string
	data, chart := false, false
	for _, b := range blocks {
		// A literal t-kpi (no data) needs no data part.
		data = data || (slices.Contains(dataElements, b.Element) && (b.Element != "t-kpi" || blockDataset(b.Body) != ""))
		names, mark := blockRefs(b)
		for _, n := range names {
			if n != "" && slices.Contains(datasets, n) {
				add(&fetches, "data/"+n+"/_dataset.json")
			}
		}
		if b.Element == "t-chart" {
			chart = true
			if mark != "" {
				add(&marks, mark)
			}
		}
	}
	if data {
		add(&mods, g.Lazy["data"]...)
	}
	if chart {
		add(&mods, g.Lazy["chart"]...)
	}
	for _, m := range marks {
		add(&mods, g.Lazy["chart:"+m]...)
	}
	tags := make([]string, 0, len(mods)+len(fetches))
	for _, p := range mods {
		tags = append(tags, `<link rel="modulepreload" href="/_t/elements@`+major+`/`+p+`">`)
	}
	for _, p := range fetches {
		tags = append(tags, `<link rel="preload" as="fetch" crossorigin="anonymous" href="`+p+`">`)
	}
	return tags
}

// blockRefs reads the dataset names that a block body can name, and the mark
// of a chart. A name can also be a t-query result; the caller keeps only the
// datasets of the artifact.
func blockRefs(b Block) (names []string, mark string) {
	var body struct {
		Data    string          `json:"data"`
		Dataset string          `json:"dataset"`
		From    string          `json:"from"`
		Name    string          `json:"name"`
		Mark    json.RawMessage `json:"mark"`
	}
	_ = json.Unmarshal(b.Body, &body) // an invalid body names nothing
	names = []string{body.Data, body.Dataset, body.From}
	if b.Element == "t-dataset" {
		names = append(names, body.Name)
	}
	if b.Element == "t-chart" {
		mark = chartMark(body.Mark)
	}
	return names, mark
}

// chartMark reads the mark of a chart spec: a name, or an object with a type.
func chartMark(raw json.RawMessage) string {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		return name
	}
	var obj struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &obj) // an invalid mark gives the core chart part only
	return obj.Type
}

// docViewerPage puts the head tags into the doc viewer page and the
// rendered text in place of its marker. A page with no marker (an older
// build) gets only the head tags.
func docViewerPage(page, preview []byte, head []string) []byte {
	if len(preview) > 0 {
		if i := bytes.Index(page, []byte(docMarker)); i >= 0 {
			out := make([]byte, 0, len(page)+len(preview))
			out = append(out, page[:i]...)
			out = append(out, preview...)
			page = append(out, page[i+len(docMarker):]...)
		}
	}
	if len(head) == 0 {
		return page
	}
	return injectHead(page, []byte(strings.Join(head, "")))
}
