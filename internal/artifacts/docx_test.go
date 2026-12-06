package artifacts

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

const docxSource = "# Title\n\n## Part\n\nText with **bold**, *italic*, ~~gone~~, `code` and [a link](https://example.com?a=1&b=2).\\\nNext line.\n\n" +
	"- one\n- two\n  1. nested\n  2. again\n- [x] done\n\n3. three\n4. four\n\n> quoted\n\n---\n\n```go\nfmt.Println(\"<hi>\")\n```\n\n" +
	"| a | b |\n|---|--:|\n| 1 | 2 |\n| 3 | 4 |\n\n![chart](https://block.invalid/rev)\n\n![none](https://block.invalid/missing)\n"

func TestWriteDocx(t *testing.T) {
	t.Parallel()
	root := docParser.Parse([]byte(docxSource))
	var buf bytes.Buffer
	png := testPNG(t, 1200, 600)
	err := writeDocx(&buf, root, []byte(docxSource), map[string]BlockImage{"rev": {PNG: png}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	parts := unzipAll(t, buf.Bytes())
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/numbering.xml", "word/media/image1.png"} {
		if _, ok := parts[name]; !ok {
			t.Errorf("no part %s", name)
		}
		if strings.HasSuffix(name, ".xml") || strings.HasSuffix(name, ".rels") {
			wellFormed(t, name, parts[name])
		}
	}
	if parts["word/media/image1.png"] != string(png) {
		t.Error("the media differs from the PNG")
	}
	doc := parts["word/document.xml"]
	for _, want := range []string{
		`<w:pStyle w:val="Heading1"/>`, `<w:pStyle w:val="Heading2"/>`,
		`<w:b/>`, `<w:i/>`, `<w:strike/>`, `CodeChar`, `<w:hyperlink r:id="rIdLink0"`,
		`<w:numId w:val="1"/>`, `<w:numId w:val="2"/>`, `<w:numId w:val="3"/>`, `☑ `,
		`<w:pStyle w:val="Quote"/>`, `<w:pStyle w:val="Code"/>`, `fmt.Println(&#34;&lt;hi&gt;&#34;)`,
		`<w:jc w:val="right"/>`, `<w:tblHeader/>`, `<w:drawing>`, `[none]`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml lacks %s", want)
		}
	}
	if got := strings.Count(doc, "<w:tbl>"); got != 1 {
		t.Errorf("%d tables, want 1", got)
	}
	if got := strings.Count(doc, "<w:tr>"); got != 3 {
		t.Errorf("%d rows, want 3", got)
	}
	if !strings.Contains(parts["word/_rels/document.xml.rels"], `Target="https://example.com?a=1&amp;b=2"`) {
		t.Errorf("rels: %s", parts["word/_rels/document.xml.rels"])
	}
	if !strings.Contains(parts["word/numbering.xml"], `<w:startOverride w:val="3"/>`) {
		t.Error("the list that starts at 3 has no start value")
	}
	// 1200 px wide is cut to the text width of six inches.
	if !strings.Contains(doc, `<wp:extent cx="5486400" cy="2743200"/>`) {
		t.Errorf("image size: %s", doc[strings.Index(doc, "<wp:extent"):][:60])
	}
}

func unzipAll(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = string(b)
	}
	return out
}

func wellFormed(t *testing.T, name, doc string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		if _, err := dec.Token(); err != nil {
			if err != io.EOF {
				t.Errorf("%s is not well formed: %v", name, err)
			}
			return
		}
	}
}
