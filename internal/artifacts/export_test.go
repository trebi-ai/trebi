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
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/job"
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

func TestMailChartImages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, id := exportRig(t, "# Q4\n")
	s.WithCharts(testCharts(t))
	a, err := s.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	values := "```t-chart #hr\n{\"mark\":\"line\",\"title\":\"Heart rate\",\"x\":{\"field\":\"day\",\"sort\":\"data\"},\"y\":{\"field\":\"rhr\"},\"height\":180," +
		"\"values\":[{\"day\":\"Mon\",\"rhr\":66},{\"day\":\"Tue\",\"rhr\":63}]}\n```\n"
	data := "```t-chart #sales\n{\"mark\":\"bar\",\"data\":\"sales\",\"x\":{\"field\":\"region\"},\"y\":{\"field\":\"total\"}}\n```\n"
	bars := "```t-bars #b\n{\"rows\":[{\"label\":\"a\",\"value\":1}]}\n```\n"
	b, err := s.MailBody(ctx, a, a.LatestVersion, []byte(values+"\n"+data+"\n"+bars), &ReportOutput{Locale: "pt-BR", Theme: themeOf(job.StyleYAML{Palette: []string{"#123456"}})})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b.Content)
	for _, w := range []string{
		"```t-chart #hr\n{\"alt\":\"Heart rate\",\"height\":180,\"src\":\"cid:chart-hr\",\"width\":552}\n```\n",
		"```t-chart #sales\n{\"alt\":\"sales\",\"height\":220,\"src\":\"cid:chart-sales\",\"width\":552}\n```\n",
		bars,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in\n%s", w, got)
		}
	}
	if len(b.Images) != 2 || b.Images[0].ContentID != "chart-hr" || b.Images[0].Name != "chart-hr.png" || b.Images[1].ContentID != "chart-sales" {
		t.Fatalf("images %+v", b.Images)
	}
	for _, img := range b.Images {
		p, err := png.Decode(bytes.NewReader(img.Content))
		if err != nil || p.Bounds().Dx() != 2*mailChartWidth {
			t.Fatalf("%s: %v", img.Name, err)
		}
	}

	// Nine charts give eight images and one table.
	var nine strings.Builder
	for i := range 9 {
		nine.WriteString(strings.Replace(values, "#hr", "#c"+strconv.Itoa(i), 1) + "\n")
	}
	if b, err = s.MailBody(ctx, a, a.LatestVersion, []byte(nine.String()), nil); err != nil {
		t.Fatal(err)
	}
	if len(b.Images) != maxMailCharts || !strings.Contains(string(b.Content), "| day | rhr |\n| --- | ---: |\n| Mon | 66 |\n| Tue | 63 |\n") {
		t.Errorf("nine charts: %d images\n%s", len(b.Images), b.Content)
	}

	// A dataset over maxMailChartRows gives the head table.
	rows := make([][]string, maxMailChartRows)
	for i := range rows {
		rows[i] = []string{"r" + strconv.Itoa(i), "1"}
	}
	if _, err := s.Append(ctx, AppendOpts{ID: id, Dataset: "sales", Columns: []string{"region", "total"}, Rows: rows}); err != nil {
		t.Fatal(err)
	}
	if b, err = s.MailBody(ctx, a, a.LatestVersion, []byte(data), nil); err != nil {
		t.Fatal(err)
	}
	if len(b.Images) != 0 || !strings.Contains(string(b.Content), "| region | total |\n") {
		t.Errorf("big dataset: %d images\n%s", len(b.Images), b.Content)
	}

	// A renderer with no bundle gives the table of the values.
	f, fid := exportRig(t, "# Q4\n")
	f.WithCharts(chart.New(noBundle{}))
	fa, err := f.Get(ctx, fid)
	if err != nil {
		t.Fatal(err)
	}
	byKind := "```t-chart #m\n{\"mark\":\"bar\",\"y\":{\"field\":\"n\"},\"color\":{\"field\":\"kind\"},\"x\":{\"field\":\"day\"},\"values\":[{\"day\":\"Mon\",\"kind\":\"a|b\",\"n\":2}]}\n```\n"
	if b, err = f.MailBody(ctx, fa, fa.LatestVersion, []byte(byKind), nil); err != nil {
		t.Fatal(err)
	}
	if len(b.Images) != 0 || !strings.Contains(string(b.Content), "| day | kind | n |\n| --- | --- | ---: |\n| Mon | a\\|b | 2 |\n") {
		t.Errorf("no bundle:\n%s", b.Content)
	}
}

func TestExportHTMLStaticBlocks(t *testing.T) {
	t.Parallel()
	s, id := exportRig(t, "# Cars\n\n```t-card #c\n{\"heading\":\"Civic\",\"tone\":\"bad\",\"href\":\"https://cars.example/1\",\"image\":\"assets/x.png\",\"image-source\":\"https://img.example/c.jpg\"}\n```\n\n"+
		"```t-kpi #k\n{\"text\":\"3\",\"label\":\"Cars\"}\n```\n\n```t-kpi #d\n{\"data\":\"sales\"}\n```\n\n"+
		"```t-bars #b\n{\"title\":\"Hours\",\"color\":3,\"rows\":[{\"label\":\"Mon\",\"value\":5}]}\n```\n")
	page, err := s.Export(context.Background(), ExportOpts{ID: id, Format: ExportHTML})
	if err != nil {
		t.Fatal(err)
	}
	h := string(page.Body)
	for _, want := range []string{">Civic</a>", ">Hours<", "background:#2668b8;", "border-left:4px solid #d1242f", "border-radius:6px", `src="https://img.example/c.jpg"`, `<a href="https://cars.example/1" target="_blank" rel="noopener" style="display:block"><img src="https://img.example/c.jpg"`, ">Cars</div>", ">3</div>"} {
		if !strings.Contains(h, want) {
			t.Errorf("html lacks %q:\n%s", want, h)
		}
	}
	for _, bad := range []string{"t-card", "t-kpi", "t-bars", "trebi-static", "assets/x.png"} {
		if strings.Contains(h, bad) {
			t.Errorf("html has %q:\n%s", bad, h)
		}
	}
	if n := strings.Count(h, `class="tb-tile"`); n != 2 {
		t.Errorf("static blocks = %d, want 2 (the card and one kpi)", n)
	}
}

// testCharts is a chart renderer over the embedded elements build.
func testCharts(t *testing.T) *chart.Renderer {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	return chart.New(lib)
}

// noBundle is an elements source with no chart bundle.
type noBundle struct{}

func (noBundle) ReadFile(string, string) ([]byte, error) { return nil, ErrNotFound }

// unzipAll reads each file of a zip into a map.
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
