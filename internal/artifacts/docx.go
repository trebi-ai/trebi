package artifacts

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"  // image.DecodeConfig reads a GIF
	_ "image/jpeg" // image.DecodeConfig reads a JPEG
	_ "image/png"  // image.DecodeConfig reads a PNG
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	exast "github.com/yuin/goldmark/v2/extension/ast"
)

const (
	nsW   = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsR   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	relNS = "http://schemas.openxmlformats.org/package/2006/relationships"

	emuPerPixel  = 9525
	maxImageEMU  = 6 * 914400 // six inches, the text width
	bulletNumID  = 1
	firstListNum = 2
	pageTextTwip = 9360
)

// docxMedia is one picture of the package.
type docxMedia struct {
	name string
	data []byte
}

// docxWriter writes one Word file: the document body, the pictures, the
// links, and the number of each list.
type docxWriter struct {
	zw     *zip.Writer
	src    []byte
	images map[string]BlockImage
	assets func(path string) ([]byte, string, error)

	body   bytes.Buffer
	media  []docxMedia
	rels   []string // relationship elements of word/document.xml, after the fixed ones
	starts []int    // start value of each ordered list; list k has w:numId firstListNum+k
	drawn  int
}

// docxFmt is the text format of a run.
type docxFmt struct{ bold, italic, strike, code, link bool }

// writeDocx writes root as a Word file. root is a goldmark tree of src in
// which each element block is already an Image (a link to blockHost) or a
// table. images holds the PNG of each block id, and assets reads a file of
// the doc. A picture that Word cannot show becomes its alt text.
func writeDocx(w io.Writer, root ast.Node, src []byte, images map[string]BlockImage, assets func(path string) ([]byte, string, error)) error {
	d := &docxWriter{zw: zip.NewWriter(w), src: src, images: images, assets: assets}
	d.blocks(root, 0)
	return d.finish()
}

func (d *docxWriter) finish() error {
	parts := []struct{ name, body string }{
		{"[Content_Types].xml", docxContentTypes},
		{"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
			`<Relationships xmlns="` + relNS + `"><Relationship Id="rId1" Type="` + nsR + `/officeDocument" Target="word/document.xml"/></Relationships>`},
		{"word/document.xml", d.document()},
		{"word/_rels/document.xml.rels", d.relationships()},
		{"word/styles.xml", docxStyles()},
		{"word/numbering.xml", d.numbering()},
	}
	for _, p := range parts {
		if err := d.put(p.name, []byte(p.body)); err != nil {
			return err
		}
	}
	for _, m := range d.media {
		if err := d.put("word/media/"+m.name, m.data); err != nil {
			return err
		}
	}
	return d.zw.Close()
}

func (d *docxWriter) put(name string, data []byte) error {
	w, err := d.zw.Create(name)
	if err == nil {
		_, err = w.Write(data)
	}
	return err
}

func (d *docxWriter) document() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<w:document xmlns:w="` + nsW + `" xmlns:r="` + nsR + `" xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" ` +
		`xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><w:body>` +
		d.body.String() +
		`<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr>` +
		`</w:body></w:document>`
}

func (d *docxWriter) relationships() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" + `<Relationships xmlns="` + relNS + `">`)
	b.WriteString(`<Relationship Id="rIdStyles" Type="` + nsR + `/styles" Target="styles.xml"/>`)
	b.WriteString(`<Relationship Id="rIdNumbering" Type="` + nsR + `/numbering" Target="numbering.xml"/>`)
	for _, r := range d.rels {
		b.WriteString(r)
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

// numbering has one bullet list and one decimal list with a restart for each ordered list of the doc.
func (d *docxWriter) numbering() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" + `<w:numbering xmlns:w="` + nsW + `">`)
	level := func(i int, format, text string) {
		fmt.Fprintf(&b, `<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/>`+
			`<w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`, i, format, text, 720*(i+1))
	}
	b.WriteString(`<w:abstractNum w:abstractNumId="0"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for i := range 9 {
		level(i, "bullet", "•")
	}
	b.WriteString(`</w:abstractNum><w:abstractNum w:abstractNumId="1"><w:multiLevelType w:val="hybridMultilevel"/>`)
	for i := range 9 {
		level(i, "decimal", fmt.Sprintf("%%%d.", i+1))
	}
	b.WriteString(`</w:abstractNum>`)
	fmt.Fprintf(&b, `<w:num w:numId="%d"><w:abstractNumId w:val="0"/></w:num>`, bulletNumID)
	for k, start := range d.starts {
		fmt.Fprintf(&b, `<w:num w:numId="%d"><w:abstractNumId w:val="1"/><w:lvlOverride w:ilvl="0"><w:startOverride w:val="%d"/></w:lvlOverride></w:num>`,
			firstListNum+k, start)
	}
	b.WriteString(`</w:numbering>`)
	return b.String()
}

// blocks writes the children of n. depth is the list nesting.
func (d *docxWriter) blocks(n ast.Node, depth int) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		d.block(c, depth, "")
	}
}

// block writes one block node. style is the paragraph style of its text.
func (d *docxWriter) block(n ast.Node, depth int, style string) {
	switch t := n.(type) {
	case *ast.Heading:
		d.paragraph(n, `<w:pStyle w:val="Heading`+strconv.Itoa(min(max(t.Level, 1), 6))+`"/>`)
	case *ast.Paragraph:
		d.paragraph(n, styleProps(style))
	case *ast.Blockquote:
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			d.block(c, depth, "Quote")
		}
	case *ast.List:
		d.list(t, depth)
	case *ast.CodeBlock:
		d.code(t)
	case *ast.ThematicBreak:
		d.body.WriteString(`<w:p><w:pPr><w:pBdr><w:bottom w:val="single" w:sz="6" w:space="1" w:color="999999"/></w:pBdr></w:pPr></w:p>`)
	case *exast.Table:
		d.table(t)
	}
}

func styleProps(style string) string {
	if style == "" {
		return ""
	}
	return `<w:pStyle w:val="` + style + `"/>`
}

// paragraph writes the inline children of n as one paragraph.
func (d *docxWriter) paragraph(n ast.Node, props string) {
	d.body.WriteString(`<w:p>`)
	if props != "" {
		d.body.WriteString(`<w:pPr>` + props + `</w:pPr>`)
	}
	d.inlines(n, docxFmt{})
	d.body.WriteString(`</w:p>`)
}

func (d *docxWriter) list(l *ast.List, depth int) {
	num := bulletNumID
	if l.IsOrdered() {
		d.starts = append(d.starts, max(l.Start, 1))
		num = firstListNum + len(d.starts) - 1
	}
	for item := l.FirstChild(); item != nil; item = item.NextSibling() {
		first := true
		for c := item.FirstChild(); c != nil; c = c.NextSibling() {
			switch sub := c.(type) {
			case *ast.Paragraph:
				props := fmt.Sprintf(`<w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr>`, min(depth, 8), num)
				if !first {
					props = fmt.Sprintf(`<w:ind w:left="%d"/>`, 720*(depth+1))
				}
				d.body.WriteString(`<w:p><w:pPr>` + props + `</w:pPr>`)
				if first {
					d.body.WriteString(d.taskBox(item))
				}
				d.inlines(c, docxFmt{})
				d.body.WriteString(`</w:p>`)
				first = false
			case *ast.List:
				d.list(sub, depth+1)
			default:
				d.block(c, depth+1, "")
			}
		}
	}
}

// taskBox returns the check box of a GFM task item as a text run.
func (d *docxWriter) taskBox(item ast.Node) string {
	v, ok := item.Attribute("task-status")
	if !ok {
		return ""
	}
	box := "☐ "
	if v.Value(d.src) == "completed" {
		box = "☑ "
	}
	return d.run(box, docxFmt{})
}

// code writes a code block as one paragraph with a line break between lines.
func (d *docxWriter) code(cb *ast.CodeBlock) {
	lines := strings.Split(strings.TrimRight(string(cb.Value.Bytes(d.src)), "\n"), "\n")
	d.body.WriteString(`<w:p><w:pPr><w:pStyle w:val="Code"/></w:pPr>`)
	for i, l := range lines {
		if i > 0 {
			d.body.WriteString(`<w:r><w:br/></w:r>`)
		}
		d.body.WriteString(d.run(l, docxFmt{code: true}))
	}
	d.body.WriteString(`</w:p>`)
}

func (d *docxWriter) table(t *exast.Table) {
	cols := 0
	for c := t.FirstChild(); c != nil; c = c.NextSibling() {
		if h, ok := c.(*exast.TableHeader); ok {
			cols = h.ChildCount()
		}
	}
	if cols == 0 {
		return
	}
	d.body.WriteString(`<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/><w:tblW w:w="0" w:type="auto"/></w:tblPr><w:tblGrid>`)
	for range cols {
		fmt.Fprintf(&d.body, `<w:gridCol w:w="%d"/>`, pageTextTwip/cols)
	}
	d.body.WriteString(`</w:tblGrid>`)
	for c := t.FirstChild(); c != nil; c = c.NextSibling() {
		switch r := c.(type) {
		case *exast.TableHeader:
			d.row(r, true)
		case *exast.TableBody:
			for row := r.FirstChild(); row != nil; row = row.NextSibling() {
				d.row(row, false)
			}
		case *exast.TableRow:
			d.row(r, false)
		}
	}
	d.body.WriteString(`</w:tbl><w:p/>`)
}

func (d *docxWriter) row(row ast.Node, header bool) {
	d.body.WriteString(`<w:tr>`)
	if header {
		d.body.WriteString(`<w:trPr><w:tblHeader/></w:trPr>`)
	}
	for c := row.FirstChild(); c != nil; c = c.NextSibling() {
		cell, ok := c.(*exast.TableCell)
		if !ok {
			continue
		}
		props := ""
		switch cell.Alignment {
		case exast.AlignRight:
			props = `<w:jc w:val="right"/>`
		case exast.AlignCenter:
			props = `<w:jc w:val="center"/>`
		}
		d.body.WriteString(`<w:tc><w:tcPr><w:tcW w:w="0" w:type="auto"/></w:tcPr><w:p>`)
		if props != "" {
			d.body.WriteString(`<w:pPr>` + props + `</w:pPr>`)
		}
		d.inlines(cell, docxFmt{bold: header})
		d.body.WriteString(`</w:p></w:tc>`)
	}
	d.body.WriteString(`</w:tr>`)
}

// inlines writes the inline children of n with the format f.
func (d *docxWriter) inlines(n ast.Node, f docxFmt) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			d.body.WriteString(d.run(t.Value.Value(d.src), f))
			switch {
			case t.HardLineBreak():
				d.body.WriteString(`<w:r><w:br/></w:r>`)
			case t.SoftLineBreak():
				d.body.WriteString(d.run(" ", f))
			}
		case *ast.CodeSpan:
			cf := f
			cf.code = true
			d.body.WriteString(d.run(t.Value.Value(d.src), cf))
		case *ast.Emphasis:
			f.italic = true
			d.inlines(c, f)
			f.italic = false
		case *ast.Strong:
			f.bold = true
			d.inlines(c, f)
			f.bold = false
		case *exast.Strikethrough:
			f.strike = true
			d.inlines(c, f)
			f.strike = false
		case *ast.Link:
			d.link(t.Destination.Value(d.src), f, func(lf docxFmt) { d.inlines(c, lf) })
		case *ast.AutoLink:
			d.link(t.Destination.Value(d.src), f, func(lf docxFmt) { d.body.WriteString(d.run(t.Label.Value(d.src), lf)) })
		case *ast.Image:
			d.image(t)
		}
	}
}

// link writes a hyperlink for an http, https, or mailto destination. Any
// other destination keeps its text without a link.
func (d *docxWriter) link(dest string, f docxFmt, text func(docxFmt)) {
	u, err := url.Parse(dest)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "mailto") {
		text(f)
		return
	}
	id := "rIdLink" + strconv.Itoa(len(d.rels))
	d.rels = append(d.rels, `<Relationship Id="`+id+`" Type="`+nsR+`/hyperlink" Target="`+xmlEscape(dest)+`" TargetMode="External"/>`)
	d.body.WriteString(`<w:hyperlink r:id="` + id + `" w:history="1">`)
	f.link = true
	text(f)
	d.body.WriteString(`</w:hyperlink>`)
}

// image writes a picture inline, or its alt text when Word cannot show it.
func (d *docxWriter) image(img *ast.Image) {
	dest := img.Destination.Value(d.src)
	alt := plainText(img, d.src)
	var data []byte
	if id, ok := strings.CutPrefix(dest, blockHost); ok {
		data = d.images[id].PNG
	} else if p, ok := assetPath(dest); ok && d.assets != nil {
		if raw, _, err := d.assets(p); err == nil {
			data = raw
		}
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width == 0 || cfg.Height == 0 {
		if alt != "" {
			d.body.WriteString(d.run("["+alt+"]", docxFmt{italic: true}))
		}
		return
	}
	d.drawn++
	ext := format
	if format == "jpeg" {
		ext = "jpg"
	}
	name := "image" + strconv.Itoa(d.drawn) + "." + ext
	d.media = append(d.media, docxMedia{name: name, data: data})
	rid := "rIdImg" + strconv.Itoa(d.drawn)
	d.rels = append(d.rels, `<Relationship Id="`+rid+`" Type="`+nsR+`/image" Target="media/`+name+`"/>`)
	cx, cy := int64(cfg.Width)*emuPerPixel, int64(cfg.Height)*emuPerPixel
	if cx > maxImageEMU {
		cy, cx = cy*maxImageEMU/cx, maxImageEMU
	}
	fmt.Fprintf(&d.body, `<w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0"><wp:extent cx="%d" cy="%d"/>`+
		`<wp:docPr id="%d" name="Picture %d" descr="%s"/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture">`+
		`<pic:pic><pic:nvPicPr><pic:cNvPr id="%d" name="%s"/><pic:cNvPicPr/></pic:nvPicPr>`+
		`<pic:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill>`+
		`<pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr>`+
		`</pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`,
		cx, cy, d.drawn, d.drawn, xmlEscape(alt), d.drawn, name, rid, cx, cy)
}

// run writes one run of text.
func (d *docxWriter) run(s string, f docxFmt) string {
	if s == "" {
		return ""
	}
	var props strings.Builder
	switch {
	case f.link:
		props.WriteString(`<w:rStyle w:val="Hyperlink"/>`)
	case f.code:
		props.WriteString(`<w:rStyle w:val="CodeChar"/>`)
	}
	if f.bold {
		props.WriteString(`<w:b/>`)
	}
	if f.italic {
		props.WriteString(`<w:i/>`)
	}
	if f.strike {
		props.WriteString(`<w:strike/>`)
	}
	out := `<w:r>`
	if props.Len() > 0 {
		out += `<w:rPr>` + props.String() + `</w:rPr>`
	}
	return out + `<w:t xml:space="preserve">` + xmlEscape(s) + `</w:t></w:r>`
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s)) // a bytes.Buffer does not fail
	return b.String()
}

// plainText joins the text of the children of n.
func plainText(n ast.Node, src []byte) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			b.WriteString(t.Value.Value(src))
		default:
			b.WriteString(plainText(c, src))
		}
	}
	return b.String()
}

const docxContentTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
	`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
	`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
	`<Default Extension="xml" ContentType="application/xml"/>` +
	`<Default Extension="png" ContentType="image/png"/><Default Extension="jpg" ContentType="image/jpeg"/><Default Extension="gif" ContentType="image/gif"/>` +
	`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
	`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
	`<Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/>` +
	`</Types>`

func docxStyles() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<w:styles xmlns:w="` + nsW + `">` +
		`<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:cs="Calibri"/><w:sz w:val="22"/></w:rPr></w:rPrDefault>` +
		`<w:pPrDefault><w:pPr><w:spacing w:after="120" w:line="276" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:qFormat/></w:style>` +
		docxHeadings() +
		`<w:style w:type="paragraph" w:styleId="Quote"><w:name w:val="Quote"/><w:basedOn w:val="Normal"/><w:qFormat/>` +
		`<w:pPr><w:ind w:left="720"/></w:pPr><w:rPr><w:i/><w:color w:val="59636E"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Code"><w:name w:val="Code"/><w:basedOn w:val="Normal"/>` +
		`<w:pPr><w:shd w:val="clear" w:color="auto" w:fill="F1F3F5"/><w:spacing w:after="120" w:line="240" w:lineRule="auto"/></w:pPr>` +
		`<w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="20"/></w:rPr></w:style>` +
		`<w:style w:type="character" w:styleId="CodeChar"><w:name w:val="Code Char"/>` +
		`<w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="20"/><w:shd w:val="clear" w:color="auto" w:fill="F1F3F5"/></w:rPr></w:style>` +
		`<w:style w:type="character" w:styleId="Hyperlink"><w:name w:val="Hyperlink"/><w:rPr><w:color w:val="2563EB"/><w:u w:val="single"/></w:rPr></w:style>` +
		`<w:style w:type="table" w:default="1" w:styleId="TableNormal"><w:name w:val="Normal Table"/><w:tblPr><w:tblInd w:w="0" w:type="dxa"/>` +
		`<w:tblCellMar><w:top w:w="0" w:type="dxa"/><w:left w:w="108" w:type="dxa"/><w:bottom w:w="0" w:type="dxa"/><w:right w:w="108" w:type="dxa"/></w:tblCellMar></w:tblPr></w:style>` +
		`<w:style w:type="table" w:styleId="TableGrid"><w:name w:val="Table Grid"/><w:basedOn w:val="TableNormal"/><w:tblPr><w:tblBorders>` +
		`<w:top w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:left w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:bottom w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:right w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:insideH w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/><w:insideV w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`</w:tblBorders></w:tblPr></w:style>` +
		`</w:styles>`
}

// docxHeadings is the six heading styles. Size is in half points.
func docxHeadings() string {
	var b strings.Builder
	for i, size := range []int{40, 32, 28, 26, 24, 22} {
		fmt.Fprintf(&b, `<w:style w:type="paragraph" w:styleId="Heading%d"><w:name w:val="heading %d"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:qFormat/>`+
			`<w:pPr><w:keepNext/><w:spacing w:before="240" w:after="120"/><w:outlineLvl w:val="%d"/></w:pPr><w:rPr><w:b/><w:sz w:val="%d"/></w:rPr></w:style>`,
			i+1, i+1, i, size)
	}
	return b.String()
}
