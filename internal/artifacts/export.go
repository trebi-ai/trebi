package artifacts

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	exast "github.com/yuin/goldmark/v2/extension/ast"
	ghtml "github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/text"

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
	root := x.tree(true)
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
	page := "<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>" + html.EscapeString(x.a.Title) + "</title>\n" +
		"<style>" + exportCSS + "</style>\n</head>\n<body>\n<main>\n" + body + "</main>\n</body>\n</html>\n"
	return ExportFile{Name: x.a.Name + ".html", MIME: "text/html; charset=utf-8", Body: []byte(page)}, nil
}

const exportCSS = `body{margin:0;font:16px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;color:#1f2328}` +
	`main{max-width:820px;margin:0 auto;padding:32px 24px}img{max-width:100%;height:auto}` +
	`table{border-collapse:collapse}th,td{border:1px solid #d8dee4;padding:4px 10px}pre,code{background:#f1f3f5;border-radius:4px}` +
	`pre{padding:12px;overflow:auto}code{padding:1px 4px}pre code{padding:0}blockquote{margin-left:0;padding-left:16px;border-left:3px solid #d8dee4;color:#59636e}`

func (x exporter) docx() (ExportFile, error) {
	root := x.tree(false)
	var buf bytes.Buffer
	if err := writeDocx(&buf, root, x.src, x.images, x.asset); err != nil {
		return ExportFile{}, fmt.Errorf("write docx: %w", err)
	}
	return ExportFile{Name: x.a.Name + ".docx", MIME: mimeDocx, Body: buf.Bytes()}, nil
}

// tree parses the doc and swaps each element block for what a file can show:
// the image of the block, else a table of its dataset, else nothing. The
// picture is an Image node that points at blockHost.
func (x exporter) tree(svgOK bool) ast.Node {
	root := docParser.Parse(x.src)
	type swap struct {
		old ast.Node
		new ast.Node
	}
	var swaps []swap
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		cb, ok := n.(*ast.CodeBlock)
		if !ok {
			continue
		}
		element, id, ok := elementFence(cb, x.src)
		if !ok {
			continue
		}
		img := x.images[id]
		switch {
		case len(img.PNG) > 0 || (svgOK && img.SVG != ""):
			swaps = append(swaps, swap{n, picture(blockHost+id, id)})
		case element == "t-chart" || element == "t-table":
			swaps = append(swaps, swap{n, x.dataTable(cb.Value.Bytes(x.src))})
		default:
			swaps = append(swaps, swap{n, nil})
		}
	}
	for _, sw := range swaps {
		if sw.new == nil {
			root.RemoveChild(sw.old)
		} else {
			root.ReplaceChild(sw.old, sw.new)
		}
	}
	return root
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
	name := blockDataset(body)
	if name == "" {
		return nil
	}
	idx, err := x.s.DatasetIndex(x.ctx, x.a.ID, name, 0)
	if err != nil || len(idx.Schema) == 0 || len(idx.Head) == 0 {
		return nil
	}
	cell := func(v string, align exast.Alignment) ast.Node {
		c := exast.NewTableCell(align)
		c.AppendChild(ast.NewText(text.NewSingleLineValueFromString(v, nil)))
		return c
	}
	t := exast.NewTable()
	head := exast.NewTableHeader()
	aligns := make([]exast.Alignment, len(idx.Schema))
	for i, col := range idx.Schema {
		aligns[i] = exast.AlignNone
		if col.Type == TypeInt64 || col.Type == TypeFloat64 || strings.HasPrefix(string(col.Type), "decimal") {
			aligns[i] = exast.AlignRight
		}
		head.AppendChild(cell(col.Name, aligns[i]))
	}
	t.AppendChild(head)
	tb := exast.NewTableBody()
	for _, r := range idx.Head[:min(len(idx.Head), exportTableRows)] {
		row := exast.NewTableRow()
		for i := range idx.Schema {
			v := ""
			if i < len(r) {
				v = cellText(r[i])
			}
			row.AppendChild(cell(v, aligns[i]))
		}
		tb.AppendChild(row)
	}
	t.AppendChild(tb)
	return t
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
