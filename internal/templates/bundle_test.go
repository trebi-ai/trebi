package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trebi-ai/trebi/internal/githublink"
)

const goodDir = "testdata/contract/good"

type tarEnt struct {
	name string
	typ  byte
	data string
	link string
	mode int64
}

const (
	minTemplate = "---\ntitle: Min\n---\n\nText.\n"
	minJob      = "---\ntitle: Weekly\nreport: layout\n---\n\nDo it.\n"
)

// rejectCase is one bad bundle and the check that names its first fault.
type rejectCase struct {
	name, check string
	fixture     bool
	data        func(t *testing.T) []byte
}

func TestReadBundleRejects(t *testing.T) {
	for _, c := range rejectCases() {
		_, err := ReadBundle(bytes.NewReader(c.data(t)))
		var be *BundleError
		if !errors.As(err, &be) || be.Check != c.check {
			t.Errorf("%s: err = %v, want check %s", c.name, err, c.check)
		}
	}

	saved := BundleLimits
	t.Cleanup(func() { BundleLimits = saved })
	valid := buildTar(t, []tarEnt{{name: "manifest.json", data: goodManifestJSON(t, nil)}, {name: "template/TEMPLATE.md", data: strings.Repeat("a", 200)}})
	for _, c := range []struct {
		name string
		lim  func(*githublink.Limits)
	}{
		{"packed", func(l *githublink.Limits) { l.Archive = 50 }},
		{"unpacked", func(l *githublink.Limits) { l.Size = 100 }},
		{"entries", func(l *githublink.Limits) { l.Entries = 1 }},
	} {
		BundleLimits = saved
		c.lim(&BundleLimits)
		_, err := ReadBundle(bytes.NewReader(valid))
		var be *BundleError
		if !errors.As(err, &be) || be.Check != checkTooLarge {
			t.Errorf("%s limit: err = %v", c.name, err)
		}
	}
	BundleLimits = saved
	if _, err := ReadBundle(bytes.NewReader(valid)); err != nil {
		t.Fatalf("the valid bundle fails: %v", err)
	}
}

func TestPackDeterministic(t *testing.T) {
	_, m := loadGood(t)
	var a, b bytes.Buffer
	da, err := Pack(&a, os.DirFS(goodDir), m)
	if err != nil {
		t.Fatal(err)
	}
	db, _ := Pack(&b, os.DirFS(goodDir), m)
	if da != db || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("two packs differ")
	}
	sum := sha256.Sum256(a.Bytes())
	if da != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("digest %s", da)
	}
	tr := tar.NewReader(bytes.NewReader(gunzip(t, a.Bytes())))
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		if hdr.ModTime.Unix() != 0 || hdr.Uid != 0 || hdr.Gid != 0 || (hdr.Mode != 0o644 && hdr.Mode != 0o755) {
			t.Errorf("%s: header %+v", hdr.Name, hdr)
		}
	}
	if names[0] != "manifest.json" || !slices.IsSorted(names[1:]) {
		t.Fatalf("entry order: %v", names)
	}
}

func TestPackContractFixture(t *testing.T) {
	_, m := loadGood(t)
	var buf bytes.Buffer
	if _, err := Pack(&buf, os.DirFS(goodDir), m); err != nil {
		t.Fatal(err)
	}
	manifestJSON, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if updateFixtures() {
		// Verify runs on another machine: print the files; scripts/contract-fixtures.py style decoding is by hand.
		out := map[string][]byte{"good.trebi-template": buf.Bytes(), "good.manifest.json": manifestJSON,
			"bad-toolbed-local.trebi-template": badToolbedBundle(t)}
		for _, c := range rejectCases() {
			if c.fixture {
				out["bad-"+c.name+".trebi-template"] = c.data(t)
			}
		}
		for name, data := range out {
			if err := os.WriteFile(filepath.Join("testdata/contract", name), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Skip("fixtures printed")
	}
	want, err := os.ReadFile("testdata/contract/good.trebi-template")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gunzip(t, want), gunzip(t, buf.Bytes())) {
		t.Fatal("the tar bytes differ from good.trebi-template; only for a format change; see updateFixtures")
	}
	if wantJSON, _ := os.ReadFile("testdata/contract/good.manifest.json"); !bytes.Equal(wantJSON, manifestJSON) {
		t.Fatal("manifest.json differs from good.manifest.json")
	}

	b, err := ReadBundle(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if !b.Manifest.MemorySeed || !slices.Contains(b.Manifest.ReportLayouts, "weekly") || b.Manifest.Publisher != "Acme" {
		t.Fatalf("manifest %+v", b.Manifest)
	}
	if !slices.Contains(b.Manifest.Connectors, ManifestConnector{Name: "email", Type: "email"}) ||
		!slices.Contains(b.Manifest.Connectors, ManifestConnector{Name: "slack", Type: "slack", Send: "direct"}) {
		t.Fatalf("connectors %+v", b.Manifest.Connectors)
	}
	for _, p := range []string{"MEMORY.md", "jobs/weekly/layout/trebi.json", "jobs/weekly/layout/example.json", "skills/notes/scripts/save.sh", FileToolbed} {
		if _, err := fs.Stat(b.Tree, p); err != nil {
			t.Errorf("bundle misses %s", p)
		}
	}
	if info, _ := fs.Stat(b.Tree, "skills/notes/scripts/save.sh"); info.Mode()&0o111 == 0 {
		t.Error("the executable bit is lost")
	}
	if _, err := fs.Stat(b.Tree, PublishFileName); err == nil {
		t.Error("the publish file is in the bundle")
	}
	text, _ := fs.ReadFile(b.Tree, FileTemplate)
	if strings.Contains(string(text), "id:") || strings.Contains(string(text), "from:") || !strings.Contains(string(text), "Plan the week") {
		t.Errorf("TEMPLATE.md = %s", text)
	}
	_, errs := Lint(b.Tree, "weekly-planner")
	if len(errs) != 2 || errs[0].Status != ResultPass || errs[1].Group != "toolbed" || errs[1].Status != ResultPass {
		t.Errorf("lint %+v", errs)
	}
	if !slices.Equal(b.Manifest.Tools, []string{"jq", "report-style"}) {
		t.Errorf("manifest tools %v", b.Manifest.Tools)
	}
}

func TestBundleAllowsToolbedYAML(t *testing.T) {
	t.Parallel()
	tree := fstest.MapFS{
		"TEMPLATE.md": {Data: []byte("---\ntitle: T\n---\n\nBody.\n")},
		FileToolbed:   {Data: []byte("needs: [jq]\n")},
	}
	tpl, err := LoadFS(tree, "t")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Pack(&buf, tree, tpl.Manifest("1.0.0", nil)); err != nil {
		t.Fatal(err)
	}
	b, err := ReadBundle(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(b.Tree, FileToolbed); err != nil {
		t.Fatalf("toolbed.yaml is not in the bundle: %v", err)
	}
	if !slices.Equal(b.Manifest.Tools, []string{"jq"}) {
		t.Fatalf("tools = %v", b.Manifest.Tools)
	}
}

func TestLintRefusesLocalSource(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"local:~/skills/x", "local:/abs/x", "own"} {
		tree := fstest.MapFS{
			"TEMPLATE.md": {Data: []byte("---\ntitle: T\n---\n\nBody.\n")},
			FileToolbed:   {Data: []byte("version: 1\ntools:\n  x:\n    skills: {from: \"" + src + "\"}\n")},
		}
		_, rows := Lint(tree, "t")
		found := false
		for _, row := range rows {
			if row.Group == "toolbed" && row.Status == ResultFail {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: lint = %+v", src, rows)
		}
	}
}

func TestPackLeavesOutPrivate(t *testing.T) {
	tree := fstest.MapFS{
		"TEMPLATE.md":                  {Data: []byte("---\nid: tpl_0123456789\ntitle: T\nfrom:\n  source: global\n  name: t\n  revision: 1\n---\n\nBody.\n")},
		"MEMORY.md":                    {Data: []byte("# seed\n")},
		"notes.txt":                    {Data: []byte("x")},
		".hidden":                      {Data: []byte("x")},
		"trebi-template.yaml":          {Data: []byte("version: 1.0.0\n")},
		"jobs/x/JOB.md":                {Data: []byte("---\nreport: layout\n---\n\nGo.\n")},
		"jobs/x/MEMORY.md":             {Data: []byte("x")},
		"jobs/x/layout/trebi.json":     {Data: []byte("{}")},
		"jobs/x/layout/notes.txt":      {Data: []byte("x")},
		"jobs/x/old-report/trebi.json": {Data: []byte("{}")},
		"skills/s/SKILL.md":            {Data: []byte("s")},
		"skills/s/.secret":             {Data: []byte("x")},
		"skills/s/refs/a.md":           {Data: []byte("a")},
		"skills/readme.md":             {Data: []byte("x")},
	}
	var buf bytes.Buffer
	if _, err := Pack(&buf, tree, Manifest{Format: BundleFormat, Name: "t", Title: "T", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	b, err := ReadBundle(&buf)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	_ = fs.WalkDir(b.Tree, ".", func(p string, d fs.DirEntry, _ error) error {
		if d.Type().IsRegular() {
			got = append(got, p)
		}
		return nil
	})
	want := []string{"MEMORY.md", "TEMPLATE.md", "jobs/x/JOB.md", "jobs/x/layout/trebi.json", "skills/s/SKILL.md", "skills/s/refs/a.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	text, _ := fs.ReadFile(b.Tree, FileTemplate)
	if string(text) != "---\ntitle: T\n---\n\nBody.\n" {
		t.Fatalf("TEMPLATE.md = %q", text)
	}
}

func TestManifestMatchesFiles(t *testing.T) {
	tpl, m := loadGood(t)
	if rows := CompareManifest(m, tpl, nil); len(rows) != 0 {
		t.Fatalf("rows %+v", rows)
	}
	m.Jobs = m.Jobs[:1]
	rows := CompareManifest(m, tpl, nil)
	if len(rows) != 1 || rows[0].Check != "manifest_mismatch" || rows[0].Field != "jobs" || rows[0].Status != ResultFail {
		t.Fatalf("rows %+v", rows)
	}
	m.Trust, m.Publisher = TrustOfficial, "Other"
	if rows = CompareManifest(m, tpl, nil); len(rows) != 1 {
		t.Fatalf("trust or publisher counted: %+v", rows)
	}
}

func TestManifestConnectorTypes(t *testing.T) {
	tree := fstest.MapFS{"TEMPLATE.md": {Data: []byte("---\ntitle: T\ndefaults:\n  kit:\n    connectors: [gmail-2, email]\n---\n\nx\n")}}
	tpl, err := LoadFS(tree, "t")
	if err != nil {
		t.Fatal(err)
	}
	m := tpl.Manifest("1.0.0", map[string]string{"gmail-2": "gmail"})
	want := []ManifestConnector{{Name: "email", Type: "email"}, {Name: "gmail-2", Type: "gmail"}}
	if !slices.Equal(m.Connectors, want) {
		t.Fatalf("connectors %+v", m.Connectors)
	}
}

func TestManifestTriggersJSON(t *testing.T) {
	tree := fstest.MapFS{
		"TEMPLATE.md":   {Data: []byte("---\ntitle: T\n---\n\nx\n")},
		"jobs/a/JOB.md": {Data: []byte("---\ntitle: A\nsuggested_triggers:\n  - cron: \"0 9 * * 1\"\n    timezone: Europe/Paris\n---\n\nGo.\n")},
	}
	tpl, err := LoadFS(tree, "t")
	if err != nil {
		t.Fatal(err)
	}
	data, err := tpl.Manifest("1.0.0", nil).JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\"suggested_triggers\": [\n        {\n          \"cron\": \"0 9 * * 1\",\n          \"timezone\": \"Europe/Paris\"\n        }") || strings.Contains(string(data), "every") {
		t.Fatalf("json:\n%s", data)
	}
	if _, err := decodeManifest(data); err != nil {
		t.Fatalf("schema: %v", err)
	}
}

func TestPublishFileStrict(t *testing.T) {
	base := func(pub string) fstest.MapFS {
		return fstest.MapFS{"TEMPLATE.md": {Data: []byte(minTemplate)}, PublishFileName: {Data: []byte(pub)}}
	}
	tpl, err := LoadFS(base("version: 1.0.0\npublisher: Acme\nfeatured: true\n"), "t")
	if err != nil || tpl.Publish == nil || tpl.Publish.Version != "1.0.0" || !tpl.Publish.Featured {
		t.Fatalf("good file: %+v %v", tpl.Publish, err)
	}
	for _, bad := range []string{"version: 1.0.0\nbogus: 1\n", "version: one\n", "anything: [goes"} {
		_, err := LoadFS(base(bad), "t")
		var inv *InvalidError
		if !errors.As(err, &inv) || inv.Issues[0].Code != "template_file_invalid" || !strings.HasPrefix(inv.Issues[0].Path, PublishFileName) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestSchemaFixtures(t *testing.T) {
	data, err := os.ReadFile("testdata/contract/good.manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeManifest(data); err != nil {
		t.Fatalf("good manifest: %v", err)
	}
	raw, err := os.ReadFile("testdata/contract/good.trebi-template")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBundle(bytes.NewReader(raw)); err != nil {
		t.Fatalf("good bundle: %v", err)
	}
	badRaw, err := os.ReadFile("testdata/contract/bad-toolbed-local.trebi-template")
	if err != nil {
		t.Fatalf("bad-toolbed-local fixture: %v", err)
	}
	badBundle, err := ReadBundle(bytes.NewReader(badRaw))
	if err != nil {
		t.Fatalf("bad-toolbed-local bundle: %v", err)
	}
	if _, rows := Lint(badBundle.Tree, "weekly-planner"); !slices.ContainsFunc(rows, func(r CheckResult) bool {
		return r.Group == "toolbed" && r.Status == ResultFail
	}) {
		t.Errorf("bad-toolbed-local lint = %+v", rows)
	}
	for _, c := range rejectCases() {
		if !c.fixture {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("testdata/contract", "bad-"+c.name+".trebi-template"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = ReadBundle(bytes.NewReader(raw))
		var be *BundleError
		if !errors.As(err, &be) || be.Check != c.check {
			t.Errorf("bad-%s: err = %v, want %s", c.name, err, c.check)
		}
	}
	files, _ := filepath.Glob("testdata/contract/bad-*.trebi-template")
	if len(files) == 0 {
		t.Fatal("no bad fixture")
	}
}

// badToolbedBundle is the good bundle with a tool set that names a local
// skill, so the toolbed check refuses it.
func badToolbedBundle(t *testing.T) []byte {
	t.Helper()
	tree := fstest.MapFS{}
	root := os.DirFS(goodDir)
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, rerr := fs.ReadFile(root, p)
		if rerr != nil {
			return rerr
		}
		tree[p] = &fstest.MapFile{Data: data, Mode: d.Type()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tree[FileToolbed] = &fstest.MapFile{Data: []byte("version: 1\ntools:\n  report-style:\n    skills: {from: \"local:~/skills/report-style\"}\n")}
	tpl, err := LoadFS(tree, "weekly-planner")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Pack(&buf, tree, tpl.Manifest(tpl.Publish.Version, nil)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// updateFixtures is on while testdata/contract/update.flag exists. A format
// change needs it; delete the file again before you commit.
func updateFixtures() bool {
	_, err := os.Stat("testdata/contract/update.flag")
	return err == nil
}

func gunzip(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func loadGood(t *testing.T) (*Template, Manifest) {
	t.Helper()
	tpl, err := LoadFS(os.DirFS(goodDir), "weekly-planner")
	if err != nil {
		t.Fatal(err)
	}
	return tpl, tpl.Manifest(tpl.Publish.Version, nil)
}

// buildTar writes a gzip tar of raw entries. A zero typ is a regular file.
func buildTar(t *testing.T, ents []tarEnt) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Typeflag: typ, Name: e.name, Linkname: e.link, Mode: mode, Format: tar.FormatUSTAR}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func goodManifestJSON(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	_, good := loadGood(t)
	data, err := good.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(m)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func rejectCases() []rejectCase {
	body := func(extra ...tarEnt) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			ents := []tarEnt{{name: "manifest.json", data: goodManifestJSON(t, nil)}, {name: "template/TEMPLATE.md", data: minTemplate}, {name: "template/jobs/weekly/JOB.md", data: minJob}}
			return buildTar(t, append(ents, extra...))
		}
	}
	manifest := func(mutate func(map[string]any)) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			return buildTar(t, []tarEnt{{name: "manifest.json", data: goodManifestJSON(t, mutate)}, {name: "template/TEMPLATE.md", data: minTemplate}})
		}
	}
	return []rejectCase{
		{"not-gzip", checkArchive, true, func(*testing.T) []byte { return []byte("this is not a bundle") }},
		{"manifest-not-first", checkManifestFirst, true, func(t *testing.T) []byte {
			return buildTar(t, []tarEnt{{name: "template/TEMPLATE.md", data: minTemplate}, {name: "manifest.json", data: goodManifestJSON(t, nil)}})
		}},
		{"format", checkManifestForm, true, manifest(func(m map[string]any) { m["format"] = "trebi-template/2" })},
		{"unknown-key", checkManifestShape, true, manifest(func(m map[string]any) { m["extra"] = 1 })},
		{"version", checkManifestShape, true, manifest(func(m map[string]any) { m["version"] = "1.0" })},
		{"parent-path", checkPath, true, body(tarEnt{name: "template/../x", data: "x"})},
		{"absolute-path", checkPath, true, body(tarEnt{name: "/abs", data: "x"})},
		{"symlink", checkEntryType, true, body(tarEnt{name: "template/skills/s/link", typ: tar.TypeSymlink, link: "/etc/passwd"})},
		{"hard-link", checkEntryType, true, body(tarEnt{name: "template/skills/s/link", typ: tar.TypeLink, link: "template/TEMPLATE.md"})},
		{"device", checkEntryType, true, body(tarEnt{name: "template/skills/s/dev", typ: tar.TypeChar})},
		{"duplicate", checkDuplicate, true, body(tarEnt{name: "template/TEMPLATE.md", data: minTemplate})},
		{"outside-layout", checkLayout, true, body(tarEnt{name: "template/notes.txt", data: "x"})},
		{"unnamed-report", checkLayout, true, body(tarEnt{name: "template/jobs/weekly/other/trebi.json", data: "{}"})},
	}
}
