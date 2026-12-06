package artifacts

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"
)

const exportDoc = "# Q4\n\nSome **bold** text with a [link](https://example.com).\n\n```t-chart #rev\n{\"data\":\"sales\"}\n```\n\n```t-button #go\n{}\n```\n\n<script>alert(1)</script>\n"

func TestExportFormats(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, exportDoc)
	ctx := context.Background()

	md, err := s.Export(ctx, ExportOpts{ID: id, Format: ExportMarkdown})
	if err != nil || md.Name != "report.md" || string(md.Body) != exportDoc || !strings.HasPrefix(md.MIME, "text/markdown") {
		t.Fatalf("md = %q %q %v", md.Name, md.MIME, err)
	}

	page, err := s.Export(ctx, ExportOpts{ID: id, Format: ExportHTML})
	if err != nil || page.Name != "report.html" {
		t.Fatalf("html = %q %v", page.Name, err)
	}
	h := string(page.Body)
	for _, bad := range []string{"<script", "alert(1)", "t-button", "t-chart"} {
		if strings.Contains(h, bad) {
			t.Errorf("html has %q:\n%s", bad, h)
		}
	}
	for _, want := range []string{"<title>Q4 &lt;report&gt;</title>", "<h1>Q4</h1>", "<strong>bold</strong>", `href="https://example.com"`,
		"<table>", "<th>region</th>", "<td>north</td>", `<td style="text-align: right">20</td>`} {
		if !strings.Contains(h, want) {
			t.Errorf("html lacks %q:\n%s", want, h)
		}
	}
}

func TestExportHTMLImages(t *testing.T) {
	t.Parallel()
	pic := testPNG(t, 2, 2)
	s, id := exportRig(t, exportDoc+"\n![logo](assets/ab12cd34-logo.png)\n", "assets/ab12cd34-logo.png", string(pic))
	page, err := s.Export(context.Background(), ExportOpts{ID: id, Format: ExportHTML, Images: map[string]BlockImage{
		"rev": {PNG: pic}, "go": {SVG: `<svg xmlns="http://www.w3.org/2000/svg"/>`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h := string(page.Body)
	if strings.Contains(h, "<table>") || strings.Contains(h, ".invalid") || strings.Contains(h, "<script") {
		t.Fatalf("html:\n%s", h)
	}
	if strings.Count(h, `src="data:image/png;base64,`) != 2 || !strings.Contains(h, `src="data:image/svg+xml;base64,`) {
		t.Fatalf("images are not inline:\n%s", h)
	}
}

func TestExportMarkdownAssets(t *testing.T) {
	t.Parallel()
	pic := testPNG(t, 1, 1)
	s, id := exportRig(t, "# Doc\n\n![a](assets/ab12cd34-a.png)\n\n![gone](assets/none.png)\n", "assets/ab12cd34-a.png", string(pic), "assets/unused.png", "x")
	f, err := s.Export(context.Background(), ExportOpts{ID: id, Format: ExportMarkdown})
	if err != nil || f.Name != "report.zip" || f.MIME != "application/zip" {
		t.Fatalf("export = %q %q %v", f.Name, f.MIME, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(f.Body), int64(len(f.Body)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range zr.File {
		names = append(names, e.Name)
		if e.Name == "assets/ab12cd34-a.png" {
			rc, _ := e.Open()
			got, _ := io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, pic) {
				t.Error("asset bytes differ")
			}
		}
	}
	if strings.Join(names, ",") != "doc.md,assets/ab12cd34-a.png" {
		t.Fatalf("zip = %v", names)
	}
}

func TestExportErrors(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, exportDoc)
	ctx := context.Background()
	var inv *InvalidError
	if _, err := s.Export(ctx, ExportOpts{ID: id, Format: "pdf"}); !errors.As(err, &inv) {
		t.Fatalf("format: %v", err)
	}
	if _, err := s.Export(ctx, ExportOpts{ID: id, Version: 9, Format: ExportHTML}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("version: %v", err)
	}
	plain := newTestService(t, nil, nil)
	if _, err := put(t, plain, Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}, nil, "# x"); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Export(ctx, ExportOpts{ID: mustID(t, plain), Format: ExportHTML}); !errors.As(err, &inv) {
		t.Fatalf("not a doc: %v", err)
	}
}

func TestExportDocx(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, exportDoc)
	f, err := s.Export(context.Background(), ExportOpts{ID: id, Format: ExportDocx, Images: map[string]BlockImage{"rev": {PNG: testPNG(t, 4, 3)}}})
	if err != nil || f.Name != "report.docx" || f.MIME != mimeDocx {
		t.Fatalf("export = %q %q %v", f.Name, f.MIME, err)
	}
	parts := unzipAll(t, f.Body)
	if !strings.Contains(parts["word/document.xml"], "<w:drawing>") || parts["word/media/image1.png"] == "" {
		t.Fatal("the chart image is not in the file")
	}
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// exportRig is a doc with a dataset, an asset, and a chart block.
func exportRig(t *testing.T, body string, files ...string) (*Service, string) {
	t.Helper()
	s := newTestService(t, nil, nil)
	fs := fset("trebi.json", `{"type":"doc","datasets":{"sales":{"write":true}}}`, "doc.md", body)
	fs = append(fs, fset(files...)...)
	v, err := putFiles(t, s, PutOpts{Name: "report", Title: "Q4 <report>", Files: fs})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Append(context.Background(), AppendOpts{ID: v.ArtifactID, Dataset: "sales", Columns: []string{"region", "total"},
		Rows: [][]string{{"north", "10"}, {"south", "20"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s, v.ArtifactID
}
