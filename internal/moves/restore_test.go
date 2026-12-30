package moves

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// target is a machine that gets a move.
type target struct {
	st   *store.Store
	home string
	root string
	svc  *Service
}

// tarEntry is one entry of an archive that a test makes by hand.
type tarEntry struct {
	name, body string
	kind       byte
	link       string
}

const wsRow = `{"id":"w1","name":"One","handle":"one","path":"/src/one","created_at":"t","updated_at":"t"}` + "\n"

// TestImportRefusesPaths: a path that goes out of its folder, and a place that
// is not for an archive, refuse the archive. Nothing stays of it.
func TestImportRefusesPaths(t *testing.T) {
	g := newTarget(t)
	for _, e := range []tarEntry{
		{name: "workspace/../x"},
		{name: "workspace//etc/x"},
		{name: "home/../x"},
		{name: "home/secrets/x"},
		{name: "home/logs/runs/../../secrets/TOKEN"},
		{name: "skills/acme/../kept/SKILL.md"},
		{name: "home/logs/runs/l", kind: tar.TypeSymlink, link: "/elsewhere"},
		{name: "home/apps/art_a", kind: tar.TypeDir},
		{name: "home/apps/art_a/v1/x"},
		{name: "home/apps/art_a/tmp/x"},
		{name: "home/apps/art_a/logs/service.jsonl"},
		{name: "home/apps/art_a/process.json"},
		{name: "home/apps/.staging/s1/data/x"},
		{name: "home/apps/art_a/database/x"},
		{name: "home/apps/art_a/data/link", kind: tar.TypeSymlink, link: "/elsewhere"},
		{name: "skills/../x/SKILL.md"},
		{name: "skills/acme"},
		{name: "skills/./acme/SKILL.md"},
		{name: "skills//SKILL.md"},
		{name: "skills/acme/link", kind: tar.TypeSymlink, link: "/elsewhere"},
	} {
		_, err := g.svc.Import(context.Background(), moveArchive(t, store.SchemaVersion, tarEntry{name: "workspace/a.txt"}, e))
		if !errors.Is(err, ErrVersion) {
			t.Errorf("%s: %v, want ErrVersion", e.name, err)
		}
		if got := files(t, g.root); len(got) != 0 {
			t.Errorf("%s: the folder keeps %v", e.name, got)
		}
		if got := files(t, g.home); len(got) != 0 {
			t.Errorf("%s: the home keeps %v", e.name, got)
		}
	}
}

// TestImportLinkOut: a link that goes out of the workspace comes back as it
// was, but nothing is written through it.
func TestImportLinkOut(t *testing.T) {
	g, out := newTarget(t), t.TempDir()
	_, err := g.svc.Import(context.Background(), moveArchive(t, store.SchemaVersion,
		tarEntry{name: "workspace/out", kind: tar.TypeSymlink, link: out},
		tarEntry{name: "workspace/out/deep", kind: tar.TypeSymlink, link: "x"}))
	if err == nil {
		t.Fatal("a link below a link gives no error")
	}
	if got := files(t, out); len(got) != 0 {
		t.Fatalf("the archive wrote %v", got)
	}
	if _, err := g.svc.Import(context.Background(), moveArchive(t, store.SchemaVersion, tarEntry{name: "workspace/out", kind: tar.TypeSymlink, link: out})); err != nil {
		t.Fatal(err)
	}
	if got := files(t, g.root); got["one/out"] != out {
		t.Fatalf("the link: %v", got)
	}
}

// TestImportHomeFiles: data of an app, a log, and a skill go to their places.
// A skill and a log that are here stay as they are. A fault removes only what
// the import made.
func TestImportHomeFiles(t *testing.T) {
	g := newTarget(t)
	writeFiles(t, g.home, map[string]string{"skills/kept/SKILL.md": "mine", "logs/runs/r1.log": "mine"})
	before := files(t, g.home)
	archive := func() *bytes.Buffer {
		return moveArchive(t, store.SchemaVersion,
			tarEntry{name: "home/apps/art_a/data", kind: tar.TypeDir},
			tarEntry{name: "home/apps/art_a/data/designs/a.step", body: "x"},
			tarEntry{name: "home/logs/runs/r1.log", body: "theirs"},
			tarEntry{name: "home/logs/runs/r2.log", body: "x"},
			tarEntry{name: "skills/acme/SKILL.md", body: "# acme"},
			tarEntry{name: "skills/acme/notes/x.md", body: "x"},
			tarEntry{name: "skills/kept/SKILL.md", body: "theirs"})
	}
	g.svc.opts.FailRestore = true
	if _, err := g.svc.Import(context.Background(), archive()); err == nil {
		t.Fatal("the fault gives no error")
	}
	if got := files(t, g.home); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("the home after a fault: %v", got)
	}
	g.svc.opts.FailRestore = false
	res, err := g.svc.Import(context.Background(), archive())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(res.SkillsAdded, res.SkillsKept) != "[acme] [kept]" {
		t.Fatalf("added %v kept %v", res.SkillsAdded, res.SkillsKept)
	}
	want := map[string]string{"skills/kept/SKILL.md": "mine", "logs/runs/r1.log": "mine", "logs/runs/r2.log": "x",
		"skills/acme/SKILL.md": "# acme", "skills/acme/notes/x.md": "x", "apps/art_a/data/designs/a.step": "x"}
	if got := files(t, g.home); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the home: %v", got)
	}
}

// TestImportRefusesAppName: the name of an app is unique on a machine.
func TestImportRefusesAppName(t *testing.T) {
	g := newTarget(t)
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_here', 'w9', 'assistant', 'notes', 'Notes', 'app', 1, 't', 't')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES ('art_here', 'w9', 'notes', 1, 1, '{}', 't', 't')`,
	} {
		if _, err := g.st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_, err := g.svc.Import(context.Background(), moveArchive(t, store.SchemaVersion,
		tarEntry{name: "tables/artifacts.jsonl", body: `{"id":"art_a","workspace_id":"w1","owner_kind":"assistant","name":"notes","title":"Notes","kind":"app","latest_version":1,"created_at":"t","updated_at":"t"}` + "\n"},
		tarEntry{name: "tables/apps.jsonl", body: `{"artifact_id":"art_a","workspace_id":"w1","name":"notes","version":1,"rev":1,"manifest_json":"{}","created_at":"t","updated_at":"t"}` + "\n"}))
	if !errors.Is(err, ErrAppName) || !strings.Contains(err.Error(), "notes") {
		t.Fatalf("a name that is on the machine: %v, want ErrAppName with the name", err)
	}
	if n := countRows(t, g.st, `SELECT COUNT(*) FROM workspaces`); n != 0 {
		t.Fatalf("%d workspaces after the refusal", n)
	}
}

// TestImportOldSchema: rows of an old store come in as the present one has
// them, with the data steps of the schema.
func TestImportOldSchema(t *testing.T) {
	g := newTarget(t)
	_, err := g.svc.Import(context.Background(), moveArchive(t, 80,
		tarEntry{name: "tables/artifacts.jsonl", body: `{"id":"art_1","workspace_id":"w1","owner_kind":"assistant","name":"r","title":"R","kind":"page","latest_version":2,"created_at":"t","updated_at":"t"}` + "\n"},
		tarEntry{name: "tables/artifact_versions.jsonl", body: `{"artifact_id":"art_1","n":2,"sha256":"aa","size_bytes":5,"mime":"text/html","file_name":"r.html","origin_kind":"assistant","created_at":"t0"}` + "\n"}))
	if err != nil {
		t.Fatal(err)
	}
	var path, sum string
	if err := g.st.DB().QueryRow(`SELECT path, sha256 FROM artifact_files WHERE artifact_id = 'art_1' AND n = 2`).Scan(&path, &sum); err != nil || path != "r.html" || sum != "aa" {
		t.Fatalf("the file of the version: %s %s (err %v)", path, sum, err)
	}
}

// TestRestoreMemory: an import holds one row at a time.
func TestRestoreMemory(t *testing.T) {
	const rows = 200_000
	var body strings.Builder
	for i := range rows {
		fmt.Fprintf(&body, `{"id":%d,"run_id":"r1","at":"t","kind":"k","detail_json":"%0200d"}`+"\n", i+1, i)
	}
	archive := moveArchive(t, store.SchemaVersion,
		tarEntry{name: "tables/runs.jsonl", body: `{"id":"r1","workspace_id":"w1","job_id":"j1","status":"complete","trace_id":"r1","started_at":"t","updated_at":"t"}` + "\n"},
		tarEntry{name: "tables/run_events.jsonl", body: body.String()})
	body.Reset()
	g := newTarget(t)
	stop, peak := make(chan struct{}), make(chan uint64)
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	go func() { // ends when the test closes stop
		var top uint64
		for {
			select {
			case <-stop:
				peak <- top
				return
			case <-time.After(5 * time.Millisecond):
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				top = max(top, m.HeapAlloc)
			}
		}
	}()
	_, err := g.svc.Import(context.Background(), archive)
	close(stop)
	if grow := int64(<-peak) - int64(before.HeapAlloc); grow > 64<<20 {
		t.Errorf("the heap grew %d MiB", grow>>20)
	}
	if err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, g.st, `SELECT COUNT(*) FROM run_events`); n != rows {
		t.Fatalf("%d rows", n)
	}
}

func newTarget(t testing.TB) *target {
	t.Helper()
	g := &target{st: openMoveStore(t), home: t.TempDir(), root: t.TempDir()}
	g.svc = New(g.st, workspaces.New(g.st).WithRoot(g.root), Options{Home: g.home, Secrets: secrets.Dir(filepath.Join(g.home, "secrets"))})
	t.Cleanup(g.svc.Close)
	return g
}

// moveTo moves a workspace of src to a new machine and gives its store.
func moveTo(t *testing.T, src *store.Store, wsID string) *store.Store {
	t.Helper()
	var buf bytes.Buffer
	p := packer{st: src, home: t.TempDir()}
	if _, err := p.pack(context.Background(), &buf, Manifest{MoveID: "mv_1", Workspace: WorkspaceInfo{ID: wsID}}, nil); err != nil {
		t.Fatal(err)
	}
	g := newTarget(t)
	if _, err := g.svc.Import(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	return g.st
}

// moveArchive is an archive with a workspace row and the entries.
func moveArchive(t testing.TB, schema int, entries ...tarEntry) *bytes.Buffer {
	t.Helper()
	m, err := json.Marshal(Manifest{Version: Version, MoveID: "mv_1", Workspace: WorkspaceInfo{ID: "w1", Name: "One", Path: "/src/one"}, Home: "/src/home", Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range append([]tarEntry{{name: "manifest.json", body: string(m)}, {name: "tables/workspaces.jsonl", body: wsRow}}, entries...) {
		h := &tar.Header{Name: e.name, Typeflag: cmp.Or(e.kind, tar.TypeReg), Mode: 0o700, Size: int64(len(e.body)), Linkname: e.link}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

// files gives the content of each file under dir, by relative path.
func files(t testing.TB, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			out[rel], err = os.Readlink(p)
			return err
		}
		b, err := os.ReadFile(p)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
