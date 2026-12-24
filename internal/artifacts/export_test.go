package artifacts

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/chart"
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

// testCharts is a chart renderer over the embedded elements build.
func testCharts(t *testing.T) *chart.Renderer {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	return chart.New(lib)
}
