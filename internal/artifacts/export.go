package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/email"
)

// ExportFormat is a file format of a doc export.
type ExportFormat = core.ExportFormat

const (
	ExportMarkdown = core.ExportMarkdown
	ExportHTML     = core.ExportHTML
	ExportDocx     = core.ExportDocx
)

// BlockImage is the picture of one element block. The doc viewer makes it:
// PNG bytes (base64 in JSON), or SVG text.
type BlockImage = core.BlockImage

// ExportOpts is one export. Version 0 is the newest version. Images holds a
// picture for each element block id that the host made with a snapshot.
type ExportOpts struct {
	ID      string
	Version int
	Format  ExportFormat
	Images  map[string]BlockImage
}

// ExportFile is the result of an export.
type ExportFile = core.ExportFile

// mimeDocx is the MIME type of a docx file.
const mimeDocx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

// exportTableRows is the most rows that the table of a dataset shows in a mail.
const exportTableRows = 20

// Export writes version n of a doc in one format. md gives doc.md, or a zip
// with the assets that it links. html and docx show each element block as its
// image, or as a table of its dataset when it has no image.
func (s *Service) Export(ctx context.Context, o ExportOpts) (ExportFile, error) {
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
	files := versionFS{ctx: ctx, store: hostStore{s}, id: a.ID, n: n}
	return core.Export(ctx, core.ExportSource{Name: a.Name, Title: a.Title, Doc: src, Files: files},
		core.ExportOptions{Format: f, Images: images, Static: &mailBlocks{}, Heads: datasetHeads{s: s, a: a}})
}

// versionFS is version n of an artifact as a file system. The export of the
// module reads the assets that the doc links through it.
type versionFS struct {
	ctx   context.Context
	store core.Store
	id    string
	n     int
}

// Open returns one file of the version.
func (f versionFS) Open(name string) (fs.File, error) {
	rc, file, err := f.store.OpenFile(f.ctx, f.id, f.n, name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return &setFile{ReadCloser: rc, info: fileInfo{name: path.Base(name), size: file.SizeBytes}}, nil
}

// mailBlocks gives the static form of the blocks of a mail through the mail
// renderer of trebi. It makes the renderer when the export first asks.
type mailBlocks struct {
	r *email.Renderer
}

// StaticBlock gives the static form of a t-card or a t-bars block.
func (m *mailBlocks) StaticBlock(element string, body []byte) (string, bool) {
	if m.r == nil {
		m.r = email.NewRenderer()
	}
	return m.r.StaticBlock(element, body, email.DefaultTheme())
}

// KPIRow gives the tiles of a row of t-kpi blocks with no data.
func (m *mailBlocks) KPIRow(bodies [][]byte) (string, bool) {
	if m.r == nil {
		m.r = email.NewRenderer()
	}
	return m.r.KPIRow(bodies, email.DefaultTheme())
}

// datasetHeads reads the head of a dataset of an artifact for the export of
// the module.
type datasetHeads struct {
	s *Service
	a Artifact
}

// Head gives the first rows of the head of dataset name.
func (h datasetHeads) Head(ctx context.Context, name string, rows int) (core.Table, bool, error) {
	t, ok := datasetHead(ctx, h.s, h.a, name, rows)
	return t, ok, nil
}

// datasetHead gives the head of dataset name of a: the column names, the
// numeric columns, and at most rows rows. ok is false for no name and for a
// dataset with no head.
func datasetHead(ctx context.Context, s *Service, a Artifact, name string, rows int) (core.Table, bool) {
	if name == "" {
		return core.Table{}, false
	}
	idx, err := s.DatasetIndex(ctx, a.ID, name, 0)
	if err != nil || len(idx.Schema) == 0 || len(idx.Head) == 0 {
		return core.Table{}, false
	}
	var t core.Table
	for _, col := range idx.Schema {
		t.Cols = append(t.Cols, col.Name)
		t.Right = append(t.Right, col.Type == TypeInt64 || col.Type == TypeFloat64 || strings.HasPrefix(string(col.Type), "decimal"))
	}
	for _, r := range idx.Head[:min(len(idx.Head), rows)] {
		row := make([]string, len(idx.Schema))
		for i := range row {
			if i < len(r) {
				row[i] = cellText(r[i])
			}
		}
		t.Rows = append(t.Rows, row)
	}
	return t, true
}

// tableGFM writes the head of a dataset as GitHub Markdown.
func tableGFM(h core.Table) string {
	cell := strings.NewReplacer("|", `\|`, "\r", " ", "\n", " ")
	var b strings.Builder
	line := func(cells []string) {
		for _, c := range cells {
			b.WriteString("| " + cell.Replace(c) + " ")
		}
		b.WriteString("|\n")
	}
	line(h.Cols)
	marks := make([]string, len(h.Cols))
	for i, r := range h.Right {
		marks[i] = "---"
		if r {
			marks[i] = "---:"
		}
	}
	line(marks)
	for _, r := range h.Rows {
		line(r)
	}
	return b.String()
}

// exporter holds what the mail form of one doc needs.
type exporter struct {
	s     *Service
	ctx   context.Context
	a     Artifact
	src   []byte
	theme chart.Theme // the chart images of a mail
}

// MailBody is the mail form of the doc text src as version n of a. out is
// the fill of a report, or nil. A report with no data cannot be sent.
func (s *Service) MailBody(ctx context.Context, a Artifact, n int, src []byte, out *ReportOutput) (email.ArtifactBody, error) {
	b := email.ArtifactBody{Kind: string(KindDoc), Name: a.Name, Title: a.Title, FileName: DocEntry, MIME: mdMIME}
	if out != nil {
		if out.NoData {
			return email.ArtifactBody{}, invalid("data", "report %s has no data yet", a.Name)
		}
		b.Subject, b.To, b.Style = out.Subject, out.To, styleOf(out.Theme)
	}
	x := exporter{s: s, ctx: ctx, a: a, src: src, theme: chart.DefaultTheme()}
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
			if h, ok := datasetHead(x.ctx, x.s, x.a, data, exportTableRows); ok {
				out.WriteString("\n" + tableGFM(h) + "\n")
			} else if h, ok := valuesTable(b.Body); ok {
				out.WriteString("\n" + tableGFM(h) + "\n")
			} else {
				out.WriteString(open)
			}
		case "t-table":
			if h, ok := datasetHead(x.ctx, x.s, x.a, data, exportTableRows); ok {
				out.WriteString("\n" + tableGFM(h) + "\n")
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
func valuesTable(body []byte) (core.Table, bool) {
	c, ok := newChartBody(body)
	if !ok {
		return core.Table{}, false
	}
	var rows []map[string]any
	if json.Unmarshal(c.values, &rows) != nil || len(rows) == 0 {
		return core.Table{}, false
	}
	h := core.Table{Cols: c.fields()}
	if len(h.Cols) == 0 {
		return core.Table{}, false
	}
	h.Right = make([]bool, len(h.Cols))
	for _, r := range rows[:min(len(rows), exportTableRows)] {
		row := make([]string, len(h.Cols))
		for i, col := range h.Cols {
			row[i] = cellText(r[col])
			if _, num := r[col].(float64); num {
				h.Right[i] = true
			}
		}
		h.Rows = append(h.Rows, row)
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
