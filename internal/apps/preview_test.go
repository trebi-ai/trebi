package apps

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestPreview(t *testing.T) {
	t.Parallel()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "service "+r.URL.Path+" "+r.Header.Get("X-Forwarded-Prefix"))
	}))
	t.Cleanup(service.Close)
	u, err := url.Parse(service.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, p, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	page := previewServer(t, "shop", shopManifest, shopFiles(), PreviewOptions{ServicePort: port})
	views := previewServer(t, "car", carManifest, map[string]string{"web/map.js": "export {}"}, PreviewOptions{})
	for name, tc := range map[string]struct {
		base, path, body string
		code             int
		want             string
	}{
		"the entry":     {page, "/apps/shop/", "", 200, "<h1>Shop</h1>"},
		"a route":       {page, "/apps/shop/api/items", "", 200, "service /apps/shop/api/items /apps/shop"},
		"the look":      {page, "/apps/shop/_trebi/design.css", "", 200, "--t-"},
		"the library":   {page, "/_t/app@1/probe.js", "", 200, "__trebiProbe"},
		"hello":         {page, "/apps/shop/_trebi/bridge", `{"hello":{}}`, 200, `"capabilities":[]`},
		"a call":        {page, "/apps/shop/_trebi/bridge", `{"request":{}}`, 200, "not_allowed"},
		"another app":   {page, "/apps/other/", "", 404, ""},
		"the API":       {page, "/v1/apps", "", 404, ""},
		"no records":    {page, "/apps/shop/_trebi/records/item", "", 404, ""},
		"a views page":  {views, "/apps/car/", "", 200, `"title":"Car care"`},
		"a view module": {views, "/apps/car/web/map.js", "", 200, "export"},
		"not of views":  {views, "/apps/car/trebi.json", "", 404, ""},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := previewGet(t, tc.base, tc.path, tc.body)
			if code != tc.code || !strings.Contains(body, tc.want) || strings.Contains(body, "capture.js") {
				t.Errorf("%s: %d %.200s, want %d with %q", tc.path, code, body, tc.code, tc.want)
			}
		})
	}
}

func TestCheckDataSamplesAndCopies(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	ctx := context.Background()
	m := mustManifest(t, carManifest)

	// A new app gets sample records that each view can show.
	db, err := checkData(ctx, "", "car", m, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h, done := previewRecords("car", db, m)
	defer done()
	base := previewServer(t, "car", carManifest, map[string]string{"web/map.js": ""}, PreviewOptions{Records: h})
	for _, typ := range []string{"car", "service"} {
		code, body := previewGet(t, base, "/apps/car/_trebi/records/"+typ, "")
		if code != 200 || strings.Count(body, `"id":"`+typ+"-") != sampleCount {
			t.Fatalf("the sample records of %s: %d %.300s", typ, code, body)
		}
	}

	// The check has no service, so its records have no people.
	if code, body := previewGet(t, base, "/apps/car/_trebi/records", ""); code != 200 {
		t.Fatalf("the record types: %d %.300s", code, body)
	}

	// The store takes a path of a file only after an upload, so the samples enter theirs.
	photos := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Car","entry":"index.html","records":{`+
		`"car":{"fields":{"photo":{"type":"image","required":true},"sheet":{"type":"file"}}}}}`)
	pdb, err := checkData(ctx, "", "car", photos, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ph, pdone := previewRecords("car", pdb, photos)
	defer pdone()
	pbase := previewServer(t, "car", carManifest, nil, PreviewOptions{Records: ph})
	if code, body := previewGet(t, pbase, "/apps/car/_trebi/records/car", ""); code != 200 || strings.Count(body, `"id":"car-`) != sampleCount {
		t.Fatalf("the sample records with files: %d %.300s", code, body)
	}
	for _, p := range []string{"files/sample/car.photo.png", "files/car/1.jpg", "_trebi/files/files/car/1.jpg"} {
		if code, _ := previewGet(t, pbase, "/apps/car/"+p, ""); code != 200 {
			t.Errorf("%s: %d", p, code)
		}
	}

	// An app with records gets a copy, and its data does not change.
	live := m.recordsPath("art1")
	if err := os.MkdirAll(home.AppDataDir("art1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := records.Prepare(ctx, live, m.Records); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := checkData(ctx, "art1", "car", m, t.TempDir())
	if err != nil || copied == live {
		t.Fatal(copied, err)
	}
	if after, err := os.ReadFile(live); err != nil || string(after) != string(before) {
		t.Fatalf("the data of the app changed: %v", err)
	}
}

func previewGet(t *testing.T, base, path, body string) (int, string) {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(t.Context(), method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(raw)
}

func previewServer(t *testing.T, name, manifest string, files map[string]string, o PreviewOptions) string {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	o.Files, o.Elements = os.DirFS(writeBundle(t, files)), lib
	srv := httptest.NewServer(NewPreview(App{Name: name, Manifest: mustManifest(t, manifest)}, o))
	t.Cleanup(srv.Close)
	return srv.URL
}
