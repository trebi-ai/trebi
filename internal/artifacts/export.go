package artifacts

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	exast "github.com/yuin/goldmark/v2/extension/ast"
	ghtml "github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/text"

	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/email"
)

// ExportFormat is a file format of a doc export.
type ExportFormat string

const (
	ExportMarkdown ExportFormat = "md"
	ExportHTML     ExportFormat = "html"
	ExportDocx     ExportFormat = "docx"
)

// BlockImage is the picture of one element block. The doc viewer makes it:
// PNG bytes (base64 in JSON), or SVG text.
type BlockImage struct {
	PNG []byte `json:"png,omitempty"`
	SVG string `json:"svg,omitempty"`
}

// ExportOpts is one export. Version 0 is the newest version. Images holds a
// picture for each element block id that the host made with a snapshot.
type ExportOpts struct {
	ID      string
	Version int
	Format  ExportFormat
	Images  map[string]BlockImage
}

// ExportFile is the result of an export.
type ExportFile struct {
	Name string
	MIME string
	Body []byte
}

const (
	exportTableRows = 20
	maxExportImages = 200
	mimeDocx        = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

	// The sanitizer drops other schemes, so a picture goes in as a link to
	// these hosts first. The names never resolve. The export swaps each one for a data URI.
	blockHost = "https://block.invalid/"
	assetHost = "https://asset.invalid/"
)

// Export writes version n of a doc in one format. md gives doc.md, or a zip
// with the assets that it links. html and docx show each element block as its
// image, or as a table of its dataset when it has no image.
func (s *Service) Export(ctx context.Context, o ExportOpts) (ExportFile, error) {
	if !slices.Contains([]ExportFormat{ExportMarkdown, ExportHTML, ExportDocx}, o.Format) {
		return ExportFile{}, invalid("format", "must be md, html, or docx")
	}
	if len(o.Images) > maxExportImages {
		return ExportFile{}, invalid("images", "has more than %d pictures", maxExportImages)
	}
	a, n, src, err := s.docAt(ctx, o.ID, o.Version)
	if err != nil {
		return ExportFile{}, err
	}
	return s.ExportSource(ctx, a, n, src, o.Format, o.Images)
}

// ExportSource writes the doc text src as if it were version n of a, in one
// format: a report fill that is not saved uses it. The assets come from
// version n.
func (s *Service) ExportSource(ctx context.Context, a Artifact, n int, src []byte, f ExportFormat, images map[string]BlockImage) (ExportFile, error) {
	x := exporter{s: s, ctx: ctx, a: a, n: n, src: src, images: images}
	switch f {
	case ExportMarkdown:
		return x.markdown()
	case ExportHTML:
		return x.html()
	}
	return x.docx()
}

// exporter holds one export of one version.
type exporter struct {
	s      *Service
	ctx    context.Context
	a      Artifact
	n      int
	src    []byte
	images map[string]BlockImage
	theme  chart.Theme // the chart images of a mail
}

func (x exporter) markdown() (ExportFile, error) {
	linked, err := x.linkedAssets()
	if err != nil {
		return ExportFile{}, err
	}
	if len(linked) == 0 {
		return ExportFile{Name: x.a.Name + ".md", MIME: mdMIME, Body: x.src}, nil
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	put := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err == nil {
			_, err = w.Write(data)
		}
		return err
	}
	if err := put(DocEntry, x.src); err != nil {
		return ExportFile{}, err
	}
	for _, p := range linked {
		data, _, err := x.asset(p)
		if err == nil {
			err = put(p, data)
		}
		if err != nil {
			return ExportFile{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return ExportFile{}, err
	}
	return ExportFile{Name: x.a.Name + ".zip", MIME: "application/zip", Body: buf.Bytes()}, nil
}

// linkedAssets lists the files of assets/ that the doc links and that exist.
func (x exporter) linkedAssets() ([]string, error) {
	var paths []string
	err := ast.Walk(docParser.Parse(x.src), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var dest string
		switch t := n.(type) {
		case *ast.Image:
			dest = t.Destination.Value(x.src)
		case *ast.Link:
			dest = t.Destination.Value(x.src)
		default:
			return ast.WalkContinue, nil
		}
		if p, ok := assetPath(dest); ok && !slices.Contains(paths, p) {
			if _, _, err := x.asset(p); err == nil {
				paths = append(paths, p)
			}
		}
		return ast.WalkContinue, nil
	})
	return paths, err
}

func (x exporter) html() (ExportFile, error) {
	root, statics := x.tree(true)
	swaps := map[string]string{}
	if err := x.pointAssets(root, swaps); err != nil {
		return ExportFile{}, err
	}
	var raw bytes.Buffer
	if err := ghtml.New(ghtml.WithExtensions(extension.GFMHTMLRenderer)).Render(&raw, x.src, root); err != nil {
		return ExportFile{}, fmt.Errorf("render doc: %w", err)
	}
	body := email.SanitizeHTML(raw.String())
	for id, img := range x.images {
		uri := ""
		switch {
		case len(img.PNG) > 0:
			uri = "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.PNG)
		case img.SVG != "":
			uri = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(img.SVG))
		default:
			continue
		}
		swaps[blockHost+id] = uri
	}
	for from, to := range swaps {
		body = strings.ReplaceAll(body, `src="`+html.EscapeString(from)+`"`, `src="`+to+`"`)
	}
	// The sanitizer drops the styles of the static blocks, so they go in after it.
	for mark, block := range statics {
		body = strings.Replace(body, "<p>"+mark+"</p>", `<div class="t-static">`+block+`</div>`, 1)
	}
	page := "<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>" + html.EscapeString(x.a.Title) + "</title>\n" +
		"<style>" + exportCSS + "</style>\n</head>\n<body>\n<main>\n" + body + "</main>\n</body>\n</html>\n"
	return ExportFile{Name: x.a.Name + ".html", MIME: "text/html; charset=utf-8", Body: []byte(page)}, nil
}

const exportCSS = `body{margin:0;font:16px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;color:#1f2328}` +
	`main{max-width:820px;margin:0 auto;padding:32px 24px}img{max-width:100%;height:auto}` +
	`table{border-collapse:collapse}th,td{border:1px solid #d8dee4;padding:4px 10px}pre,code{background:#f1f3f5;border-radius:4px}` +
	`pre{padding:12px;overflow:auto}code{padding:1px 4px}pre code{padding:0}blockquote{margin-left:0;padding-left:16px;border-left:3px solid #d8dee4;color:#59636e}` +
	`.t-static td{border:0;padding:0}`

func (x exporter) docx() (ExportFile, error) {
	root, _ := x.tree(false)
	var buf bytes.Buffer
	if err := writeDocx(&buf, root, x.src, x.images, x.asset); err != nil {
		return ExportFile{}, fmt.Errorf("write docx: %w", err)
	}
	return ExportFile{Name: x.a.Name + ".docx", MIME: mimeDocx, Body: buf.Bytes()}, nil
}

// tree parses the doc and swaps each element block for what a file can show:
// the image of the block, else a table of its dataset, else nothing. The
// picture is an Image node that points at blockHost. For a web page (web), a
// t-card, a t-bars, and a t-kpi with no data get the static form of the mail
// instead (see staticSwaps); statics maps each mark to its HTML.
func (x exporter) tree(web bool) (ast.Node, map[string]string) {
	root := docParser.Parse(x.src)
	var swaps []nodeSwap
	var st *staticSwaps
	if web {
		st = newStaticSwaps(x.src)
	}
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		cb, ok := n.(*ast.CodeBlock)
		if !ok {
			continue
		}
		element, id, ok := elementFence(cb, x.src)
		if !ok {
			continue
		}
		body := cb.Value.Bytes(x.src)
		if st != nil && st.take(n, element, body, &swaps) {
			continue
		}
		img := x.images[id]
		switch {
		case len(img.PNG) > 0 || (web && img.SVG != ""):
			swaps = append(swaps, nodeSwap{n, picture(blockHost+id, id)})
		case element == "t-chart" || element == "t-table":
			swaps = append(swaps, nodeSwap{n, x.dataTable(body)})
		default:
			swaps = append(swaps, nodeSwap{n, nil})
		}
	}
	var statics map[string]string
	if st != nil {
		st.flush(&swaps)
		statics = st.html
	}
	for _, sw := range swaps {
		if sw.new == nil {
			root.RemoveChild(sw.old)
		} else {
			root.ReplaceChild(sw.old, sw.new)
		}
	}
	return root, statics
}

// nodeSwap replaces old with new in the doc tree; a nil new removes old.
type nodeSwap struct{ old, new ast.Node }

// staticSwaps gives the t-card, t-bars, and literal t-kpi blocks of a web
// export the static form of the mail. Each gets a paragraph with a mark, and html maps
// the mark to the markup that replaces it after the sanitizer ran. Adjacent
// literal t-kpi blocks share rows of three tiles, as in a mail.
type staticSwaps struct {
	mail        *email.Renderer
	prefix      string
	html        map[string]string
	kpis        [][]byte
	first, last ast.Node
}

func newStaticSwaps(src []byte) *staticSwaps {
	sum := sha256.Sum256(src)
	return &staticSwaps{mail: email.NewRenderer(), prefix: "trebi-static-" + hex.EncodeToString(sum[:8]) + "-", html: map[string]string{}}
}

// mark stores html and returns the paragraph that stands for it.
func (st *staticSwaps) mark(html string) ast.Node {
	m := st.prefix + strconv.Itoa(len(st.html))
	st.html[m] = html
	p := ast.NewParagraph()
	p.AppendChild(ast.NewText(text.NewSingleLineValueFromString(m, nil)))
	return p
}

// take records the swap of block n when it has a static form.
func (st *staticSwaps) take(n ast.Node, element string, body []byte, swaps *[]nodeSwap) bool {
	switch {
	case element == "t-kpi" && blockDataset(body) == "":
		if _, ok := st.mail.KPIRow([][]byte{body}, email.DefaultTheme()); !ok {
			return false
		}
		if st.last != nil && n.PreviousSibling() == st.last {
			*swaps = append(*swaps, nodeSwap{n, nil})
		} else {
			st.flush(swaps)
			st.first = n
		}
		st.kpis, st.last = append(st.kpis, body), n
		return true
	case element == cardElement || element == "t-bars":
		block, ok := st.mail.StaticBlock(element, body, email.DefaultTheme())
		if ok {
			*swaps = append(*swaps, nodeSwap{n, st.mark(block)})
		}
		return ok
	}
	return false
}

// flush swaps the open row of t-kpi blocks for its tiles.
func (st *staticSwaps) flush(swaps *[]nodeSwap) {
	if row, ok := st.mail.KPIRow(st.kpis, email.DefaultTheme()); ok {
		*swaps = append(*swaps, nodeSwap{st.first, st.mark(row)})
	}
	st.kpis, st.first, st.last = nil, nil, nil
}

func picture(dest, alt string) ast.Node {
	img := ast.NewImage(text.NewSingleLineValueFromString(dest, nil))
	img.AppendChild(ast.NewText(text.NewSingleLineValueFromString(alt, nil)))
	p := ast.NewParagraph()
	p.AppendChild(img)
	return p
}

// dataTable makes a table of the head of the dataset that the block names.
// It returns nil when the block names none or the dataset has no head.
func (x exporter) dataTable(body []byte) ast.Node {
	h, ok := x.head(blockDataset(body))
	if !ok {
		return nil
	}
	cell := func(v string, align exast.Alignment) ast.Node {
		c := exast.NewTableCell(align)
		c.AppendChild(ast.NewText(text.NewSingleLineValueFromString(v, nil)))
		return c
	}
	t := exast.NewTable()
	head := exast.NewTableHeader()
	aligns := make([]exast.Alignment, len(h.cols))
	for i, col := range h.cols {
		aligns[i] = exast.AlignNone
		if h.right[i] {
			aligns[i] = exast.AlignRight
		}
		head.AppendChild(cell(col, aligns[i]))
	}
	t.AppendChild(head)
	tb := exast.NewTableBody()
	for _, r := range h.rows {
		row := exast.NewTableRow()
		for i, v := range r {
			row.AppendChild(cell(v, aligns[i]))
		}
		tb.AppendChild(row)
	}
	t.AppendChild(tb)
	return t
}

// headTable is the head of one dataset as text: the column names, the
// numeric columns, and at most exportTableRows rows.
type headTable struct {
	cols  []string
	right []bool
	rows  [][]string
}

// head reads the head of dataset name. ok is false for no name and for a
// dataset with no head.
func (x exporter) head(name string) (headTable, bool) {
	if name == "" {
		return headTable{}, false
	}
	idx, err := x.s.DatasetIndex(x.ctx, x.a.ID, name, 0)
	if err != nil || len(idx.Schema) == 0 || len(idx.Head) == 0 {
		return headTable{}, false
	}
	var h headTable
	for _, col := range idx.Schema {
		h.cols = append(h.cols, col.Name)
		h.right = append(h.right, col.Type == TypeInt64 || col.Type == TypeFloat64 || strings.HasPrefix(string(col.Type), "decimal"))
	}
	for _, r := range idx.Head[:min(len(idx.Head), exportTableRows)] {
		row := make([]string, len(idx.Schema))
		for i := range row {
			if i < len(r) {
				row[i] = cellText(r[i])
			}
		}
		h.rows = append(h.rows, row)
	}
	return h, true
}

// gfm writes the table as GitHub Markdown.
func (h headTable) gfm() string {
	cell := strings.NewReplacer("|", `\|`, "\r", " ", "\n", " ")
	var b strings.Builder
	line := func(cells []string) {
		for _, c := range cells {
			b.WriteString("| " + cell.Replace(c) + " ")
		}
		b.WriteString("|\n")
	}
	line(h.cols)
	marks := make([]string, len(h.cols))
	for i, r := range h.right {
		marks[i] = "---"
		if r {
			marks[i] = "---:"
		}
	}
	line(marks)
	for _, r := range h.rows {
		line(r)
	}
	return b.String()
}

// MailBody is the mail form of the doc text src as version n of a. out is
// the fill of a report, or nil. A report with no data cannot be sent.
func (s *Service) MailBody(ctx context.Context, a Artifact, n int, src []byte, out *ReportOutput) (email.ArtifactBody, error) {
	b := email.ArtifactBody{Kind: string(KindDoc), Name: a.Name, Title: a.Title, FileName: DocEntry, MIME: mdMIME}
	if out != nil {
		if out.NoData {
			return email.ArtifactBody{}, invalid("data", "report %s has no data yet", a.Name)
		}
		b.Subject, b.To, b.Style = out.Subject, out.To, out.Theme
	}
	x := exporter{s: s, ctx: ctx, a: a, n: n, src: src, theme: chart.DefaultTheme()}
	if out != nil {
		if len(out.Theme.Palette) > 0 {
			x.theme.Palette = out.Theme.Palette
		}
		x.theme.Locale = cmp.Or(out.Locale, x.theme.Locale)
	}
	b.Content, b.Images = x.mail()
	return b, nil
}

// The chart images of one mail. 8 images leave room for the full copy of
// the mail and one more file within email.MaxAttachments.
const (
	maxMailCharts    = 8
	maxMailChartRows = 5000
	mailChartWidth   = 552
	mailChartHeight  = 220
)

// mail is the doc text for a mail, which runs no scripts. A t-card, a t-bars,
// and a t-kpi with no data stay: the mail renders them. A t-chart with inline
// values or a small dataset becomes an inline PNG; images holds them. Another
// t-chart, and a t-table, with a dataset becomes a table of its head; a
// t-chart with values and no image becomes a table of the values. Any other
// t-table or t-chart, and a t-kpi with data, become a link to the doc. Any
// other element drops.
func (x exporter) mail() ([]byte, []email.SendAttachment) {
	blocks, _ := ParseDoc(x.src)
	open := "\n[Open in Trebi](" + email.ArtifactLinkMark + ")\n"
	var out bytes.Buffer
	var images []email.SendAttachment
	last := 0
	for _, b := range blocks {
		out.Write(x.src[last:b.Start])
		last = b.End
		data := blockDataset(b.Body)
		switch b.Element {
		case cardElement, "t-bars":
			out.Write(x.src[b.Start:b.End])
		case "t-kpi":
			if data == "" {
				out.Write(x.src[b.Start:b.End])
			} else {
				out.WriteString(open)
			}
		case "t-chart":
			if len(images) < maxMailCharts {
				if fence, img, ok := x.chartImage(b); ok {
					out.WriteString(fence)
					images = append(images, img)
					continue
				}
			}
			if h, ok := x.head(data); ok {
				out.WriteString("\n" + h.gfm() + "\n")
			} else if h, ok := x.valuesTable(b.Body); ok {
				out.WriteString("\n" + h.gfm() + "\n")
			} else {
				out.WriteString(open)
			}
		case "t-table":
			if h, ok := x.head(data); ok {
				out.WriteString("\n" + h.gfm() + "\n")
			} else {
				out.WriteString(open)
			}
		}
	}
	out.Write(x.src[last:])
	return out.Bytes(), images
}

// chartBody is a t-chart block body: the spec plus the block keys.
type chartBody struct {
	spec   map[string]json.RawMessage // without values and height
	values json.RawMessage
	height int
}

func newChartBody(body []byte) (chartBody, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		return chartBody{}, false
	}
	c := chartBody{values: m["values"], spec: m}
	var h float64
	if json.Unmarshal(m["height"], &h) == nil && h > 0 {
		c.height = int(h)
	}
	delete(m, "values")
	delete(m, "height")
	return c, true
}

// fields are the columns that the spec reads: the field of each encoding,
// in the channel order x, color, y, size, theta, and then the filter keys.
func (c chartBody) fields() []string {
	var out []string
	add := func(f string) {
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	for _, ch := range []string{"x", "color", "y", "size", "theta"} {
		var e struct {
			Field string `json:"field"`
		}
		if json.Unmarshal(c.spec[ch], &e) == nil {
			add(e.Field)
		}
	}
	var filter map[string]json.RawMessage
	if json.Unmarshal(c.spec["filter"], &filter) == nil {
		keys := slices.Sorted(maps.Keys(filter))
		for _, k := range keys {
			add(k)
		}
	}
	return out
}

// chartImage draws block b as a PNG. It returns the fence that replaces the
// block and the inline file. ok is false when the block has no rows or the
// draw fails; a failure is logged.
func (x exporter) chartImage(b Block) (string, email.SendAttachment, bool) {
	c, ok := newChartBody(b.Body)
	if !ok || x.s.charts == nil {
		return "", email.SendAttachment{}, false
	}
	rows, ok := x.chartRows(c)
	if !ok {
		return "", email.SendAttachment{}, false
	}
	spec, err := json.Marshal(c.spec)
	if err != nil {
		return "", email.SendAttachment{}, false
	}
	height := mailChartHeight
	if c.height > 0 {
		height = min(max(c.height, 60), 800)
	}
	png, err := x.s.charts.PNG(x.ctx, spec, rows, x.theme, mailChartWidth, height)
	if err != nil {
		x.s.log.WarnContext(x.ctx, "artifacts.chart_png", "artifact_id", x.a.ID, "block", b.ID, "err", err)
		return "", email.SendAttachment{}, false
	}
	id := b.ID
	if len(id) > 58 {
		id = id[:58]
	}
	cid := "chart-" + id
	var title string
	_ = json.Unmarshal(c.spec["title"], &title) // a chart with no title shows its id
	img, err := json.Marshal(map[string]any{"src": "cid:" + cid, "alt": cmp.Or(title, b.ID), "width": mailChartWidth, "height": height})
	if err != nil {
		return "", email.SendAttachment{}, false
	}
	fence := "```t-chart #" + b.ID + "\n" + string(img) + "\n```\n"
	return fence, email.SendAttachment{Name: cid + ".png", Type: "image/png", Content: png, ContentID: cid}, true
}

// columns are the fields of the chart that the dataset schema has.
func (c chartBody) columns(schema []Column) []string {
	var cols []string
	for _, f := range c.fields() {
		if slices.ContainsFunc(schema, func(col Column) bool { return col.Name == f }) {
			cols = append(cols, f)
		}
	}
	return cols
}

// chartRows gives the rows of a chart as a JSON list of objects: the inline
// values, else the rows of its dataset. ok is false when the dataset has more
// than maxMailChartRows rows or does not read.
func (x exporter) chartRows(c chartBody) (json.RawMessage, bool) {
	if len(c.values) > 0 && string(c.values) != "null" {
		return c.values, true
	}
	var name string
	if json.Unmarshal(c.spec["data"], &name) != nil || name == "" {
		return nil, false
	}
	idx, err := x.s.DatasetIndex(x.ctx, x.a.ID, name, 0)
	if err != nil || idx.Rows > maxMailChartRows {
		return nil, false
	}
	cols := c.columns(idx.Schema)
	if len(cols) == 0 {
		return nil, false
	}
	rows := make([]map[string]any, 0, idx.Rows)
	for off := 0; int64(off) < idx.Rows; {
		page, err := x.s.DatasetRows(x.ctx, x.a.ID, name, RowsOpts{Version: idx.Version, Offset: off, Limit: maxRowsLimit, Columns: cols})
		if err != nil || len(page.Rows) == 0 {
			return nil, false
		}
		for _, r := range page.Rows {
			obj := make(map[string]any, len(page.Schema))
			for i, col := range page.Schema {
				if i < len(r) {
					obj[col.Name] = r[i]
				}
			}
			rows = append(rows, obj)
		}
		off += len(page.Rows)
	}
	out, err := json.Marshal(rows)
	return out, err == nil
}

// valuesTable is the table of the inline values of a chart: the spec fields
// as columns, at most exportTableRows rows. ok is false with no values.
func (x exporter) valuesTable(body []byte) (headTable, bool) {
	c, ok := newChartBody(body)
	if !ok {
		return headTable{}, false
	}
	var rows []map[string]any
	if json.Unmarshal(c.values, &rows) != nil || len(rows) == 0 {
		return headTable{}, false
	}
	h := headTable{cols: c.fields()}
	if len(h.cols) == 0 {
		return headTable{}, false
	}
	h.right = make([]bool, len(h.cols))
	for _, r := range rows[:min(len(rows), exportTableRows)] {
		row := make([]string, len(h.cols))
		for i, col := range h.cols {
			row[i] = cellText(r[col])
			if _, num := r[col].(float64); num {
				h.right[i] = true
			}
		}
		h.rows = append(h.rows, row)
	}
	return h, true
}

func cellText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// blockDataset reads the dataset name from the JSON body of a block.
func blockDataset(body []byte) string {
	var spec struct {
		Data string `json:"data"`
	}
	_ = json.Unmarshal(body, &spec) // an invalid body has no dataset
	return spec.Data
}

// asset reads one file under assets/ of the exported version.
func (x exporter) asset(p string) ([]byte, string, error) {
	if _, ok := assetPath(p); !ok {
		return nil, "", ErrNotFound
	}
	rc, f, err := x.s.OpenFile(x.ctx, x.a.ID, x.n, p)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), f.MIME, nil
}

// pointAssets sends each image under assets/ to an assetHost link and notes
// the data URI that replaces it after the sanitizer ran. A link that no file
// answers stays as it is.
func (x exporter) pointAssets(root ast.Node, swaps map[string]string) error {
	return ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		img, ok := n.(*ast.Image)
		if !entering || !ok {
			return ast.WalkContinue, nil
		}
		p, ok := assetPath(img.Destination.Value(x.src))
		if !ok {
			return ast.WalkContinue, nil
		}
		data, mime, err := x.asset(p)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return ast.WalkContinue, nil
			}
			return ast.WalkStop, err
		}
		link := assetHost + strconv.Itoa(len(swaps))
		swaps[link] = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
		img.Destination = text.NewSingleLineValueFromString(link, nil)
		return ast.WalkContinue, nil
	})
}

// assetPath returns the file path of a link into assets/.
func assetPath(dest string) (string, bool) {
	p, err := url.PathUnescape(dest)
	if err != nil || !strings.HasPrefix(p, AssetFolder) || strings.Contains(p, "..") {
		return "", false
	}
	return p, true
}
