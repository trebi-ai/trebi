package artifacts

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

const claudeSample = `import { useState } from "react";
import { LineChart, Line } from "recharts";
import { Plus } from "lucide-react";
import { Card, CardContent } from "@/components/ui/card";

export default function App() {
  const [n, setN] = useState(0);
  return (
    <Card>
      <CardContent>
        <button onClick={() => setN(n + 1)}><Plus /> {n}</button>
        <LineChart width={200} height={100} data={[{ v: n }]}><Line dataKey="v" /></LineChart>
      </CardContent>
    </Card>
  );
}
`

func TestJSXBuild(t *testing.T) {
	t.Parallel()
	b := NewJSXBuilder(testImportMap())
	cases := []struct {
		name      string
		files     map[string]string
		entry     string
		wantJS    []string // in the output
		wantCSS   bool
		wantField string // field of the first error
		wantMsg   string // part of its message
	}{
		{
			name:   "claude sample",
			files:  map[string]string{"App.jsx": claudeSample},
			entry:  "App.jsx",
			wantJS: []string{`from "react"`, `from "recharts"`, `from "lucide-react"`, `from "@/components/ui/card"`, `from "react/jsx-runtime"`, "export"},
		},
		{
			name: "tsx types strip",
			files: map[string]string{"App.tsx": `import { useState } from "react";
type Props = { label?: string };
export default function App({ label = "x" }: Props) {
  const [n] = useState<number>(1);
  return <p>{label}{n}</p>;
}
`},
			entry:  "App.tsx",
			wantJS: []string{`from "react"`},
		},
		{
			name: "relative import bundles",
			files: map[string]string{
				"App.jsx":        `import Chart from "./chart.jsx"; import data from "./data/rows.json"; export default function App() { return <Chart rows={data} />; }`,
				"chart.jsx":      `export default function Chart({ rows }) { return <p>CHART_MARK {rows.length}</p>; }`,
				"data/rows.json": `[1,2,3]`,
			},
			entry:  "App.jsx",
			wantJS: []string{"CHART_MARK"},
		},
		{
			name: "folder import without extension and css",
			files: map[string]string{
				"src/App.jsx":        `import "./app.css"; import { Box } from "./parts"; export default function App() { return <Box />; }`,
				"src/app.css":        `.a { color: red }`,
				"src/parts/index.js": `export const Box = () => null;`,
			},
			entry:   "src/App.jsx",
			wantCSS: true,
		},
		{
			name:      "unknown package",
			files:     map[string]string{"App.jsx": "import x from \"left-pad\";\nexport default function App() { return x; }\n"},
			entry:     "App.jsx",
			wantField: "files.App.jsx:1:15",
			wantMsg:   "package left-pad is not available in Trebi; use one of: ",
		},
		{
			name:      "missing relative file",
			files:     map[string]string{"App.jsx": "import x from \"./nope\";\nexport default x;\n"},
			entry:     "App.jsx",
			wantField: "files.App.jsx:1:15",
			wantMsg:   `file "nope" is not in the bundle`,
		},
		{
			name:      "syntax error",
			files:     map[string]string{"App.jsx": "import { useState } from \"react\";\n\nexport default function App() {\n  return <div>\n}\n"},
			entry:     "App.jsx",
			wantField: "files.App.jsx:6:1",
			wantMsg:   "Unexpected end of file",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			files := map[string][]byte{}
			for p, s := range c.files {
				files[p] = []byte(s)
			}
			out, err := b.Build(context.Background(), files, c.entry)
			if c.wantField != "" {
				var inv *InvalidError
				if !errors.As(err, &inv) || len(inv.Fields) == 0 {
					t.Fatalf("err = %v, want InvalidError", err)
				}
				f := inv.Fields[0]
				if f.Field != c.wantField {
					t.Fatalf("field = %q, want %q (%v)", f.Field, c.wantField, inv)
				}
				if !strings.Contains(f.Message, c.wantMsg) {
					t.Fatalf("message = %q, want %q", f.Message, c.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.wantJS {
				if !strings.Contains(string(out.JS), w) {
					t.Errorf("output misses %q:\n%s", w, out.JS)
				}
			}
			if (len(out.CSS) > 0) != c.wantCSS {
				t.Errorf("css = %q, want css %v", out.CSS, c.wantCSS)
			}
		})
	}
}

func TestJSXBuildPackageList(t *testing.T) {
	t.Parallel()
	_, err := NewJSXBuilder(testImportMap()).Build(context.Background(),
		map[string][]byte{"App.jsx": []byte(`import "left-pad";`)}, "App.jsx")
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatal(err)
	}
	for _, want := range []string{"react", "recharts", "three", "@/components/ui/<name>"} {
		if !strings.Contains(inv.Fields[0].Message, want) {
			t.Errorf("list misses %s: %s", want, inv.Fields[0].Message)
		}
	}
	if strings.Contains(inv.Fields[0].Message, "ui/card") {
		t.Errorf("list names a ui component: %s", inv.Fields[0].Message)
	}
}

func TestJSXPage(t *testing.T) {
	t.Parallel()
	b := NewJSXBuilder(testImportMap())
	page := string(b.Page(`A <b> & "c"`, Build{JS: []byte("x"), CSS: []byte("y")}))
	for _, want := range []string{
		`<title>A &lt;b&gt; &amp; &#34;c&#34;</title>`,
		`<script type="importmap">{"imports":{`,
		`href="/_t/react@1/theme.css"`, `href="__build/app.css"`, `<script src="/_t/react@1/tailwind.js"></script>`,
		`<div id="root"></div>`, `import { mount } from "/_t/react@1/boot.js"`, `import * as page from "./__build/app.js"`,
		`mount(page, document.getElementById("root"))`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page misses %s:\n%s", want, page)
		}
	}
	if strings.Contains(string(b.Page("t", Build{JS: []byte("x")})), "app.css") {
		t.Error("page links a style file that does not exist")
	}
}

func TestIsJSXEntry(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]bool{"App.jsx": true, "a/B.TSX": true, "x.js": false, "x.html": false, "jsx": false} {
		if core.IsJSXEntry(p) != want {
			t.Errorf("core.IsJSXEntry(%q) = %v", p, !want)
		}
	}
}

func TestPutJSX(t *testing.T) {
	t.Parallel()
	s := newJSXService(t)
	v, err := putFiles(t, s, PutOpts{Name: "dash", Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Get(context.Background(), v.ArtifactID)
	if err != nil || a.Kind != KindApp || v.Entry != "App.jsx" {
		t.Fatalf("artifact = %+v entry %q, %v", a, v.Entry, err)
	}
	sha := buildSHA(t, s, v.ArtifactID, 1)
	if sha == "" {
		t.Fatal("build_sha256 is empty")
	}
	if got := filePaths(t, s, v.ArtifactID, 1); len(got) != 1 || got[0] != "App.jsx" {
		t.Fatalf("files = %v; the build must stay out of the bundle", got)
	}

	// A compile error saves nothing.
	_, err = putFiles(t, s, PutOpts{Name: "dash", ArtifactID: v.ArtifactID, Files: []FileInput{{Path: "App.jsx", Data: []byte("export default () => <div>\n")}}})
	var inv *InvalidError
	if !errors.As(err, &inv) || !strings.HasPrefix(inv.Fields[0].Field, "files.App.jsx:") {
		t.Fatalf("err = %v", err)
	}
	if a, _ = s.Get(context.Background(), v.ArtifactID); a.LatestVersion != 1 {
		t.Fatalf("latest = %d after a failed save", a.LatestVersion)
	}
	if got := buildSHA(t, s, v.ArtifactID, 1); got != sha {
		t.Fatalf("build changed after a failed save: %s", got)
	}

	// A save into the open session version replaces the build.
	v2, err := putFiles(t, s, PutOpts{Name: "dash", ArtifactID: v.ArtifactID, Files: []FileInput{{Path: "App.jsx", Data: []byte("export default () => <p>two</p>;\n")}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := buildSHA(t, s, v2.ArtifactID, v2.N); got == "" || got == sha {
		t.Fatalf("build_sha256 after an update = %q", got)
	}

	// A path under __build/ is reserved. A page of another kind has no build.
	_, err = putFiles(t, s, PutOpts{Name: "other", Files: []FileInput{{Path: "App.jsx", Data: []byte("x")}, {Path: "__build/app.js", Data: []byte("x")}}})
	if !errors.As(err, &inv) || !strings.Contains(inv.Fields[0].Message, "reserved") {
		t.Fatalf("reserved path: %v", err)
	}
	h, err := putFiles(t, s, PutOpts{Name: "page", Files: []FileInput{{Path: "index.html", Data: []byte("<p>x</p>")}}})
	if err != nil || buildSHA(t, s, h.ArtifactID, 1) != "" {
		t.Fatalf("html build %q, %v", buildSHA(t, s, h.ArtifactID, 1), err)
	}
	code, err := putFiles(t, s, PutOpts{Name: "src", Kind: KindCode, Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil || buildSHA(t, s, code.ArtifactID, 1) != "" {
		t.Fatalf("code kind: %v", err)
	}
}

func TestPutJSXBundle(t *testing.T) {
	t.Parallel()
	s := newJSXService(t)
	v, err := putFiles(t, s, PutOpts{Name: "multi", Files: []FileInput{
		{Path: "src/App.jsx", Data: []byte(`import C from "./chart"; export default () => <C />;`)},
		{Path: "src/chart.jsx", Data: []byte(`export default () => <p>CHART_MARK</p>;`)},
		{Path: "trebi.json", Data: []byte(`{"entry":"src/App.jsx"}`)},
	}})
	if err != nil || buildSHA(t, s, v.ArtifactID, 1) == "" {
		t.Fatalf("bundle: %v", err)
	}
	// An edit of the imported file rebuilds.
	if _, err := putFiles(t, s, PutOpts{Name: "multi", ArtifactID: v.ArtifactID, Files: []FileInput{{Path: "src/chart.jsx", Data: []byte(`export default () => <p>NEW_MARK</p>;`)}}}); err != nil {
		t.Fatal(err)
	}
	l, err := s.Link(context.Background(), v.ArtifactID, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/") {
		t.Fatalf("link = %+v, %v", l, err)
	}
	rc, _, _, err := s.OpenLink(context.Background(), strings.Split(l.URL, "/")[2], buildJS, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !strings.Contains(string(got), "NEW_MARK") || strings.Contains(string(got), "CHART_MARK") {
		t.Fatalf("build output:\n%s", got)
	}
}

func TestOpenLinkJSX(t *testing.T) {
	t.Parallel()
	s := newJSXService(t)
	ctx := context.Background()
	v, err := putFiles(t, s, PutOpts{Name: "dash", Title: "Sales <1>", Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	if err != nil || !strings.HasSuffix(l.URL, "/") {
		t.Fatalf("link = %+v, %v", l, err)
	}
	tok := strings.Split(l.URL, "/")[2]
	read := func(p string) (string, File, error) {
		rc, f, _, err := s.OpenLink(ctx, tok, p, OpenOpts{})
		if err != nil {
			return "", File{}, err
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b), f, nil
	}
	shell, f, err := read("")
	if err != nil || f.MIME != "text/html; charset=utf-8" || f.SizeBytes != int64(len(shell)) || f.SHA256 == "" ||
		!strings.Contains(shell, "<title>Sales &lt;1&gt;</title>") || !strings.Contains(shell, `"/_t/react@1/boot.js"`) {
		t.Fatalf("shell: %+v %v\n%s", f, err, shell)
	}
	js, f, err := read(buildJS)
	if err != nil || f.MIME != "text/javascript" || !strings.Contains(js, "recharts") {
		t.Fatalf("app.js: %+v %v", f, err)
	}
	if _, _, err := read(buildCSS); !errors.Is(err, ErrNotFound) {
		t.Fatalf("app.css without styles: %v", err)
	}
	if src, _, err := read("App.jsx"); err != nil || src != claudeSample {
		t.Fatalf("source: %v", err)
	}
}

func TestOpenLinkJSXBuildsOldVersion(t *testing.T) {
	t.Parallel()
	s := newJSXService(t)
	ctx := context.Background()
	v, err := putFiles(t, s, PutOpts{Name: "old", Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.DB().Exec(`UPDATE artifact_versions SET build_sha256 = ''`); err != nil {
		t.Fatal(err)
	}
	l, _ := s.Link(ctx, v.ArtifactID, 0, "ui", 0)
	rc, _, _, err := s.OpenLink(ctx, strings.Split(l.URL, "/")[2], buildJS, OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if buildSHA(t, s, v.ArtifactID, 1) == "" {
		t.Fatal("the first read did not store the build")
	}
}

func TestPruneKeepsBuild(t *testing.T) {
	t.Parallel()
	s := newJSXService(t)
	v, err := putFiles(t, s, PutOpts{Name: "dash", Files: []FileInput{{Path: "App.jsx", Data: []byte(claudeSample)}}})
	if err != nil {
		t.Fatal(err)
	}
	sha := buildSHA(t, s, v.ArtifactID, 1)
	if _, err := s.Prune(context.Background(), time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.blobs.Open(sha); err != nil {
		t.Fatalf("Prune removed the build blob: %v", err)
	}
}

// esbuild tries "./<entry>" first. A file of that name on disk must not matter.
func TestJSXBuildIgnoresDisk(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "App.jsx"), []byte("export default 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	out, err := NewJSXBuilder(testImportMap()).Build(context.Background(),
		map[string][]byte{"App.jsx": []byte("export default 2;")}, "App.jsx")
	if err != nil || !strings.Contains(string(out.JS), "2") || strings.Contains(string(out.JS), "default 1") {
		t.Fatalf("out = %s, err = %v", out.JS, err)
	}
}

func testImportMap() ImportMap {
	return ImportMap{Imports: map[string]string{
		"react":                  "/_t/react@1/react.js",
		"react/jsx-runtime":      "/_t/react@1/jsx-runtime.js",
		"recharts":               "/_t/react@1/recharts.js",
		"lucide-react":           "/_t/react@1/lucide-react.js",
		"@/components/ui/card":   "/_t/react@1/ui/card.js",
		"@/components/ui/button": "/_t/react@1/ui/button.js",
		"three":                  "https://cdn.jsdelivr.net/npm/three@0.128.0/+esm",
		"@trebi/runtime":         "/_t/elements@1/trebi.js",
	}}
}

func newJSXService(t *testing.T) *Service {
	t.Helper()
	s := newTestService(t, nil, nil).WithJSX(NewJSXBuilder(testImportMap()))
	s.WithLinker(NewLinker([]byte("0123456789abcdef0123456789abcdef")))
	return s
}

func buildSHA(t *testing.T, s *Service, id string, n int) string {
	t.Helper()
	var sha string
	if err := s.st.DB().QueryRow(`SELECT build_sha256 FROM artifact_versions WHERE artifact_id=? AND n=?`, id, n).Scan(&sha); err != nil {
		t.Fatal(err)
	}
	return sha
}
