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

	"github.com/trebi-ai/trebi/internal/email"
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

func TestMailMarkdown(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, "# Q4\n")
	ctx := context.Background()
	a, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	open := "[Open in Trebi](" + email.ArtifactLinkMark + ")"
	for _, tc := range []struct {
		name, src string
		want, not []string
	}{
		{"table with a dataset", "```t-table #t\n{\"data\":\"sales\"}\n```\n",
			[]string{"| region | total |\n| --- | ---: |\n| north | 10 |\n| south | 20 |\n"}, []string{"t-table", open}},
		{"chart with a dataset", "Text.\n```t-chart #c\n{\"data\":\"sales\"}\n```\n", []string{"Text.\n\n| region |"}, []string{"t-chart"}},
		{"chart with no data", "```t-chart #c\n{\"mark\":\"bar\"}\n```\n", []string{open}, []string{"t-chart"}},
		{"kpi with data", "```t-kpi #k\n{\"data\":\"sales\"}\n```\n", []string{open}, []string{"t-kpi"}},
		{"literal kpi and card stay", "```t-kpi #k\n{\"text\":\"3\"}\n```\n\n```t-card #c\n{\"heading\":\"A\"}\n```\n",
			[]string{"```t-kpi #k\n{\"text\":\"3\"}\n```\n", "```t-card #c\n{\"heading\":\"A\"}\n```\n"}, []string{open}},
		{"form drops", "Before.\n\n```t-form #f\n{}\n```\n\nAfter.\n", []string{"Before.\n\n\nAfter.\n"}, []string{"t-form", open}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := s.MailBody(ctx, a, a.LatestVersion, []byte(tc.src), nil)
			if err != nil || b.Kind != "doc" {
				t.Fatalf("body %+v %v", b, err)
			}
			got := string(b.Content)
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
	var inv *InvalidError
	if _, err := s.MailBody(ctx, a, a.LatestVersion, []byte("x"), &ReportOutput{NoData: true}); !errors.As(err, &inv) {
		t.Fatalf("no data: %v", err)
	}
}

func TestExportHTMLStaticBlocks(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, "# Cars\n\n```t-card #c\n{\"heading\":\"Civic\",\"tone\":\"bad\",\"image\":\"assets/x.png\",\"image-source\":\"https://img.example/c.jpg\"}\n```\n\n"+
		"```t-kpi #k\n{\"text\":\"3\",\"label\":\"Cars\"}\n```\n\n```t-kpi #d\n{\"data\":\"sales\"}\n```\n")
	page, err := s.Export(context.Background(), ExportOpts{ID: id, Format: ExportHTML})
	if err != nil {
		t.Fatal(err)
	}
	h := string(page.Body)
	for _, want := range []string{">Civic</div>", "border-left:4px solid #d1242f", "border-radius:6px", `src="https://img.example/c.jpg"`, ">Cars</div>", ">3</div>"} {
		if !strings.Contains(h, want) {
			t.Errorf("html lacks %q:\n%s", want, h)
		}
	}
	for _, bad := range []string{"t-card", "t-kpi", "trebi-static", "assets/x.png"} {
		if strings.Contains(h, bad) {
			t.Errorf("html has %q:\n%s", bad, h)
		}
	}
	if n := strings.Count(h, `class="tb-tile"`); n != 2 {
		t.Errorf("static blocks = %d, want 2 (the card and one kpi)", n)
	}
}
