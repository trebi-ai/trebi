package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/job"
)

const carSchema = `{"type":"object","required":["city","cars"],"properties":{
  "city":{"type":"string"},
  "cars":{"type":"array","items":{"type":"object","required":["name","price"],"properties":{
    "name":{"type":"string"},"price":{"type":"number"},"year":{"type":"integer"},"photo":{"type":"string"}}}}}}`

const carTemplate = `# Cars in {{.city}}
{{range .cars}}
{{template "card" (dict "heading" .name "subtitle" (brl .price) "facts" (list (dict "label" "Year" "value" .year)))}}
{{end}}
{{template "kpis" (list (dict "label" "Cars" "value" (len .cars)) (dict "label" "Low" "value" (brl 50000) "tone" "good"))}}

{{template "table" (dict "columns" (list (dict "key" "name" "label" "Car") (dict "key" "price" "label" "Price" "align" "right")) "rows" .cars)}}

{{template "callout" (dict "kind" "warning" "text" "Prices change each day.")}}
`

const carData = `{"city":"Curitiba","cars":[{"name":"Fit | EX","price":61900,"year":2019},{"name":"Civic","price":89500.5,"year":2020}]}`

func TestReportNoData(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	v, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles("")})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, s, v.ArtifactID, v.N, DocEntry); got != "This report has no data yet.\n" {
		t.Fatalf("doc %q", got)
	}
	if v.Entry != DocEntry || v.Manifest == nil || v.Manifest.Report == nil {
		t.Fatalf("version %+v", v)
	}
	out, _, err := s.RenderReport(context.Background(), RenderOpts{ID: v.ArtifactID})
	if err != nil || !out.NoData {
		t.Fatalf("render %+v %v", out, err)
	}
	// A fill makes the doc from the data.
	fv, err := s.Fill(context.Background(), FillOpts{ID: v.ArtifactID, Data: []byte(carData), Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, s, v.ArtifactID, fv.N, DocEntry); !strings.Contains(got, "# Cars in Curitiba") {
		t.Fatalf("filled doc %q", got)
	}
	// Render with other data saves nothing.
	out, rv, err := s.RenderReport(context.Background(), RenderOpts{ID: v.ArtifactID, Data: []byte(`{"city":"Lapa","cars":[]}`)})
	if err != nil || !strings.Contains(string(out.Markdown), "# Cars in Lapa") || rv.N != fv.N {
		t.Fatalf("render %s %v", out.Markdown, err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM artifact_versions WHERE artifact_id=?`, v.ArtifactID); n != 1 {
		t.Fatalf("versions %d", n)
	}
}

func TestReportOwnDocRefused(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	_, err := putFiles(t, s, PutOpts{Name: "cars", Files: append(reportFiles(carData), fset(DocEntry, "# Mine\n")...)})
	var inv *InvalidError
	if !errors.As(err, &inv) || inv.Fields[0].Field != "files" {
		t.Fatalf("own doc: %v", err)
	}
	if _, err := putFiles(t, s, PutOpts{Name: "cars", Files: fset(ManifestPath, `{"type":"doc","report":{}}`, DefaultReportTemplate, "x")}); !errors.As(err, &inv) ||
		inv.Fields[0].Field != "files" || !strings.Contains(inv.Fields[0].Message, ReportSchema) {
		t.Fatalf("no schema: %v", err)
	}
}

func TestReportImagesCopied(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.png", "/same.png":
			_, _ = w.Write(pngOf(100, 1))
		case "/big.png":
			_, _ = w.Write(pngOf(maxPhotoBytes+10, 2))
		case "/page.html":
			_, _ = w.Write([]byte("<!doctype html><p>hi</p>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestService(t, nil, nil).WithPhotoClient(srv.Client())
	tmpl := `{{range .cars}}{{template "card" (dict "heading" .name "image" .photo)}}{{end}}`
	files := reportFiles("")
	files[1].Data = []byte(tmpl)
	cars := []map[string]any{}
	for _, p := range []string{"/good.png", "/same.png", "/missing", "/big.png", "/page.html"} {
		cars = append(cars, map[string]any{"name": p, "price": 1, "photo": srv.URL + p})
	}
	cars = append(cars, map[string]any{"name": "local", "price": 1, "photo": "assets/mine.png"})
	data, _ := json.Marshal(map[string]any{"city": "X", "cars": cars})
	v, err := putFiles(t, s, PutOpts{Name: "cars", Files: append(files, FileInput{Path: ReportData, Data: data})})
	if err != nil {
		t.Fatal(err)
	}
	var photos []string
	for _, p := range filePaths(t, s, v.ArtifactID, v.N) {
		if strings.HasPrefix(p, photoPrefix) {
			photos = append(photos, p)
		}
	}
	if len(photos) != 1 || !strings.HasSuffix(photos[0], ".png") || len(photos[0]) != len(photoPrefix)+12+4 {
		t.Fatalf("photos %v", photos)
	}
	blocks, errs := ParseDoc([]byte(readFile(t, s, v.ArtifactID, v.N, DocEntry)))
	if len(errs) > 0 || len(blocks) != 6 {
		t.Fatalf("blocks %v %v", blocks, errs)
	}
	for i, want := range []string{photos[0], photos[0], "", "", "", "assets/mine.png"} {
		var card map[string]any
		_ = json.Unmarshal(blocks[i].Body, &card)
		src, _ := card["image-source"].(string)
		if card["image"] != want || (i < 5 && src != cars[i]["photo"]) || (i == 5 && src != "") {
			t.Errorf("card %d: %v, want image %q", i, card, want)
		}
	}
	// A fill with no photos drops the old copy.
	fv, err := s.Fill(context.Background(), FillOpts{ID: v.ArtifactID, Data: []byte(`{"city":"X","cars":[]}`), Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range filePaths(t, s, v.ArtifactID, fv.N) {
		if strings.HasPrefix(p, photoPrefix) {
			t.Fatalf("old photo %s stays", p)
		}
	}
}

func TestPhotoClientRefusesPrivate(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(pngOf(10, 1)) }))
	defer srv.Close()
	s := newTestService(t, nil, nil)
	if _, err := s.fetchPhoto(context.Background(), srv.URL+"/x.png"); err == nil || !strings.Contains(err.Error(), errPrivateHost.Error()) {
		t.Fatalf("loopback: %v", err)
	}
	if _, err := s.fetchPhoto(context.Background(), "http://example.com/x.png"); err == nil {
		t.Fatal("http is refused")
	}
	for addr, public := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "10.1.2.3": false, "192.168.0.1": false, "172.16.0.1": false, "127.0.0.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != public {
			t.Errorf("%s: public=%v", addr, got)
		}
	}
}

const mailSchema = `{"type":"object","required":["city","cars"],"properties":{"city":{"type":"string"},"avg":{"type":"number"},
  "cars":{"type":"array","items":{"type":"object","required":["name","price"]}}}}`

const mailTemplate = `# Carros em {{.city}}

Encontrei {{len .cars}} carros novos desde ontem.
{{template "kpis" (list (dict "label" "Carros" "value" (len .cars)) (dict "label" "Preço médio" "value" (brl .avg) "delta" "-3,2%" "tone" "good") (dict "label" "Dias no ar" "value" 4 "delta" "+1" "tone" "bad"))}}
{{range .cars}}
{{template "card" (dict "heading" .name "href" .url "subtitle" (brl .price) "badge" .badge "tone" .tone "tag" .gear "image" .photo "facts" (list (dict "label" "Ano" "value" .year) (dict "label" "Km" "value" (num .km)) .fuel) "text" .note)}}
{{end}}
{{template "chart" (dict "title" "Preços" "spec" (dict "mark" "bar" "x" (dict "field" "name") "y" (dict "field" "price")) "values" .cars)}}
`

const mailData = `{"city":"Campinas","avg":92633.33,"cars":[
 {"name":"Honda Civic EXL 2.0","url":"https://example.com/civic","price":98900,"badge":"Baixou R$ 4.000","tone":"good","gear":"Automático","photo":"https://picsum.photos/seed/civic/400/300","year":2019,"km":45210,"fuel":"Flex","note":"Único dono, revisões na **concessionária**."},
 {"name":"Toyota Corolla XEi","url":"https://example.com/corolla","price":104500,"badge":"Novo","tone":"info","gear":"CVT","photo":"https://picsum.photos/seed/corolla/400/300","year":2020,"km":38900,"fuel":"Flex","note":"IPVA 2026 pago."},
 {"name":"VW Jetta Comfortline","url":"https://example.com/jetta","price":74500,"badge":"Preço alto para o km","tone":"warn","gear":"Automático","photo":"https://picsum.photos/seed/jetta/400/300","year":2017,"km":91000,"fuel":"Gasolina","note":"Pneus novos."}]}`

type refuseTransport struct{}

func (refuseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("no network in tests")
}

// TestReportMail: the mail body of a report keeps the cards and the literal
// kpis, and takes the subject, the to, and the theme of the report. A report
// with no data has no mail. With TREBI_SAMPLE_DIR set, the test writes the
// mail and the HTML export there.
func TestReportMail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The photos do not download, so each card keeps its https image-source.
	s := newTestService(t, nil, nil).WithPhotoClient(&http.Client{Transport: refuseTransport{}}).WithCharts(testCharts(t))
	manifest := `{"type":"doc","report":{"locale":"pt-BR","subject":"{{len .cars}} carros em {{.city}}","to":["ana@example.com"],"theme":{"accent":"#b45309"}}}`
	v, err := putFiles(t, s, PutOpts{Name: "carros", Title: "Carros em Campinas",
		Files: fset(ManifestPath, manifest, DefaultReportTemplate, mailTemplate, ReportSchema, mailSchema)})
	if err != nil {
		t.Fatal(err)
	}
	var inv *InvalidError
	if _, err := s.Body(ctx, email.ArtifactRef{ID: v.ArtifactID, Version: v.N}); !errors.As(err, &inv) || inv.Fields[0].Field != "data" {
		t.Fatalf("no data: %v", err)
	}
	fv, err := s.Fill(ctx, FillOpts{ID: v.ArtifactID, Data: []byte(mailData), Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}})
	if err != nil {
		t.Fatal(err)
	}
	ref := email.ArtifactRef{ID: v.ArtifactID, Version: fv.N}
	b, err := s.Body(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if b.Kind != "doc" || b.Subject != "3 carros em Campinas" || len(b.To) != 1 || b.To[0] != "ana@example.com" || b.Style.Accent != "#b45309" {
		t.Fatalf("body %+v", b)
	}
	if n := strings.Count(string(b.Content), "```t-card"); n != 3 || strings.Count(string(b.Content), "```t-kpi") != 3 {
		t.Fatalf("content:\n%s", b.Content)
	}
	if len(b.Images) != 1 || b.Images[0].ContentID != "chart-chart-7" || !bytes.HasPrefix(b.Images[0].Content, []byte("\x89PNG")) {
		t.Fatalf("images %+v\n%s", b.Images, b.Content)
	}
	es := email.New(s.st)
	es.SetPublicURL("https://trebi.example")
	m, err := es.RenderArtifact(ctx, email.SendOpts{Artifact: &ref, RunID: "run_1", FromName: "Ellis",
		By: email.Sender{Kind: email.SenderJob, Name: "ellis/car-hunt"}}, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"border-top:4px solid #b45309", ">Honda Civic EXL 2.0</a>", `src="https://picsum.photos/seed/civic/400/300"`,
		"R$ 98.900,00", ">Baixou R$ 4.000</span>", `Km <strong style="font-weight:600">45.210</strong>`, ">Preço médio<", `width="33%"`,
		"Job ellis/car-hunt", "https://trebi.example/artifacts/" + ref.ID, `<img src="cid:chart-chart-7" width="552" height="220" alt="Preços"`} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("mail lacks %q", want)
		}
	}
	if strings.Contains(m.HTML, photoPrefix) || strings.Contains(m.HTML, "<pre") || m.Subject != "3 carros em Campinas" {
		t.Errorf("mail subject %q, html:\n%s", m.Subject, m.HTML)
	}
	doc, err := s.Export(ctx, ExportOpts{ID: ref.ID, Format: ExportHTML})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(doc.Body), "border-left:4px solid") != 3 {
		t.Errorf("doc export:\n%s", doc.Body)
	}
	if dir := os.Getenv("TREBI_SAMPLE_DIR"); dir != "" {
		for name, body := range map[string][]byte{"sample-mail.html": []byte(m.HTML), "sample-doc.html": doc.Body} {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// reportFiles is a report bundle save with the car template.
func reportFiles(data string) []FileInput {
	files := fset(ManifestPath, `{"type":"doc","report":{"locale":"pt-BR"}}`, DefaultReportTemplate, carTemplate, ReportSchema, carSchema)
	if data != "" {
		files = append(files, FileInput{Path: ReportData, Data: []byte(data)})
	}
	return files
}

// pngOf is a PNG header and n bytes of padding: DetectContentType reads it as image/png.
func pngOf(n int, fill byte) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{fill}, n)...)
}

// TestThemeRoundTrip checks that a theme of a job survives the change to a
// report theme and back.
func TestThemeRoundTrip(t *testing.T) {
	t.Parallel()
	r := 7
	full := job.StyleYAML{
		Accent: "#2563eb", Logo: "https://example.com/logo.png", Footer: "Trebi, Inc.",
		Palette: []string{"#4b4fd6", "#1d9a6c"}, Font: "IBM Plex Sans", Radius: &r,
	}
	if got := styleOf(themeOf(full)); !reflect.DeepEqual(got, full) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, full)
	}
}
