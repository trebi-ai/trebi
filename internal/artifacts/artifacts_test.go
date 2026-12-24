package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestBlobs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := NewBlobs(dir, 10)
	sha1, n, err := b.Put(strings.NewReader("hello"))
	if err != nil || n != 5 {
		t.Fatalf("put %v %d", err, n)
	}
	sha2, _, err := b.Put(strings.NewReader("hello"))
	if err != nil || sha2 != sha1 || blobCount(t, b) != 1 {
		t.Fatalf("dedupe %s %s %v", sha1, sha2, err)
	}
	if _, _, err := b.Put(strings.NewReader("hello world!")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over limit: %v", err)
	}
	b.rename = func(string, string) error { return errors.New("crash") }
	if _, _, err := b.Put(strings.NewReader("other")); err == nil {
		t.Fatal("a failed rename must fail")
	}
	b.rename = os.Rename
	if err := os.WriteFile(filepath.Join(dir, tempPrefix+"left"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if blobCount(t, b) != 1 {
		t.Fatal("walk must skip temp files")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) && e.Name() != tempPrefix+"left" {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
	if _, _, err := b.Open("../../etc/passwd"); !errors.Is(err, ErrBadSHA) {
		t.Fatalf("bad sha: %v", err)
	}
	rc, size, err := b.Open(sha1)
	if err != nil || size != 5 {
		t.Fatalf("open %v %d", err, size)
	}
	_ = rc.Close()
}

func TestDetectKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, head string
		want       Kind
	}{
		{"report.md", "# Hi", KindMarkdown},
		{"draft.md", "---\nkind: email\nto: a@b.c\n---\nhi", KindEmail},
		{"draft.md", "---\ntitle: x\n---\nhi", KindMarkdown},
		{"r.HTML", "<p>", KindHTML},
		{"d.csv", "a,b", KindTable},
		{"d.tsv", "a\tb", KindTable},
		{"d.json", "{}", KindJSON},
		{"q.sql", "select 1", KindCode},
		{"i.svg", "<svg>", KindSVG},
		{"i.png", "\x89PNG\r\n\x1a\n", KindImage},
		{"f.pdf", "%PDF", KindPDF},
		{"deck.pptx", "PK", KindFile},
		{"blob", "\x00\x01", KindFile},
	}
	for _, tc := range cases {
		if got, _ := DetectKind(tc.name, []byte(tc.head)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestParseDraft(t *testing.T) {
	t.Parallel()
	ok := "---\nkind: email\nto: [Ann <ann@x.com>]\ncc: bob@x.com, cy@x.com\nsubject: Hello\nin_reply_to: <a1@x.com>\n---\nBody **here**\n"
	d, errs := ParseDraft([]byte(ok))
	if len(errs) != 0 || d.From != FromTrebi || len(d.Cc) != 2 || d.Body != "Body **here**\n" {
		t.Fatalf("draft %+v %v", d, errs)
	}
	bad := []struct{ header, field string }{
		{"kind: email\nsubject: x", "to"},
		{"kind: email\nto: not-an-address\nsubject: x", "to"},
		{"kind: email\nto: a@x.com", "subject"},
		{"kind: email\nto: a@x.com\nsubject: x\nfrom: Bad Name", "from"},
		{"kind: email\nto: a@x.com\nsubject: x\nin_reply_to: abc", "in_reply_to"},
		{"kind: email\nto: a@x.com\nsubject: x\ncc: nope", "cc"},
	}
	for _, tc := range bad {
		_, errs := ParseDraft([]byte("---\n" + tc.header + "\n---\nbody"))
		if len(errs) != 1 || errs[0].Field != tc.field {
			t.Errorf("%q: errors %v, want one on %s", tc.header, errs, tc.field)
		}
	}
	if errs := KindJSON.Validate([]byte("{")); len(errs) != 1 {
		t.Fatal("bad JSON must fail")
	}
	if errs := KindTable.Validate([]byte("a,\"b\n")); len(errs) != 0 {
		t.Fatalf("lazy quotes: %v", errs)
	}
}

func TestPutStale(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	runA := Origin{Kind: OriginRun, RunID: "run-a", OwnerKind: OwnerJob, OwnerID: "job1"}
	user := Origin{Kind: OriginUser, OwnerKind: OwnerJob, OwnerID: "job1"}
	for i := range 2 {
		v, err := put(t, s, runA, nil, "v"+string(rune('1'+i)))
		if err != nil || v.N != 1 || v.Rev != i+1 {
			t.Fatalf("save %d: %v %+v", i, err, v)
		}
	}
	if _, err := put(t, s, user, nil, "user"); err == nil {
		t.Fatal("a user save with no base over a run version must be stale")
	}
	one := 1
	if v, err := put(t, s, user, &one, "user"); err != nil || v.N != 2 {
		t.Fatalf("user save: %v %+v", err, v)
	}
	var se *StaleError
	if _, err := put(t, s, runA, nil, "again"); !errors.As(err, &se) || se.Latest != 2 {
		t.Fatalf("want StaleError{2}, got %v", err)
	}
	two := 2
	if v, err := put(t, s, runA, &two, "again"); err != nil || v.N != 3 {
		t.Fatalf("base 2: %v %+v", err, v)
	}
	if _, err := put(t, s, runA, &two, "again"); !errors.As(err, &se) || se.Latest != 3 {
		t.Fatalf("old base: %v", err)
	}
	rev := 1
	save := func(body string) error {
		_, err := s.Put(context.Background(), PutOpts{Workspace: "ws1", Name: "weekly", Origin: runA, BaseRev: &rev,
			Files: []FileInput{{Path: "weekly.md", Data: []byte(body)}}})
		return err
	}
	if err := save("x"); err != nil {
		t.Fatalf("base_rev 1 is current: %v", err)
	}
	if err := save("y"); !errors.As(err, &se) || se.Latest != 3 || se.Rev != 2 {
		t.Fatalf("a base_rev below the newest rev must be stale: %v", err)
	}
	a, n, err := s.Resolve(context.Background(), "ws1", Origin{}, "weekly@2")
	if err != nil || n != 2 || a.LatestVersion != 3 || a.VersionCount != 3 || a.Latest == nil || a.Latest.N != 3 || a.Latest.Rev != 2 {
		t.Fatalf("resolve %+v %d %v", a, n, err)
	}
	var topics []string
	rows, _ := s.st.DB().Query(`SELECT topic FROM event_log ORDER BY seq`)
	for rows.Next() {
		var tp string
		_ = rows.Scan(&tp)
		topics = append(topics, tp)
	}
	_ = rows.Close()
	if !slices.Equal(topics, []string{"artifact.created", "artifact.updated", "artifact.updated", "artifact.updated", "artifact.updated"}) {
		t.Fatalf("topics %v", topics)
	}
}

// TestPutRenameRefused proves that a rename needs an artifact, and that only an app can change its name.
func TestPutRenameRefused(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	ctx := context.Background()
	user := Origin{Kind: OriginUser, Author: OriginUser, OwnerKind: OwnerAssistant}
	v, err := put(t, s, user, nil, "hello")
	if err != nil {
		t.Fatal(err)
	}
	var inv *InvalidError
	_, err = s.Put(ctx, PutOpts{Workspace: "ws1", Name: "weekly", Rename: "other", Origin: user,
		Files: []FileInput{{Path: "weekly.md", Data: []byte("x")}}})
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "name" || inv.Fields[0].Message != "a rename needs the artifact" {
		t.Fatalf("a rename with no artifact: %v", err)
	}
	one := v.N
	_, err = s.Put(ctx, PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &one, Rename: "other", Origin: user,
		Files: []FileInput{{Path: "weekly.md", Data: []byte("x")}}})
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "name" || inv.Fields[0].Message != "only an app can change its name" {
		t.Fatalf("a rename of a doc artifact: %v", err)
	}
	// A bad new name is refused before the save.
	_, err = s.Put(ctx, PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &one, Rename: "Bad Name", Origin: user,
		Files: []FileInput{{Path: "weekly.md", Data: []byte("x")}}})
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "name" || inv.Fields[0].Message != "must match [a-z0-9][a-z0-9-]{0,62}" {
		t.Fatalf("a rename with a bad name: %v", err)
	}
	a, err := s.Get(ctx, v.ArtifactID)
	if err != nil || a.Name != "weekly" || a.LatestVersion != 1 {
		t.Fatalf("the artifact after the refused renames: %+v %v", a, err)
	}
}

func TestPutConcurrent(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	o := Origin{Kind: OriginRun, RunID: "r", OwnerKind: OwnerAssistant}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := put(t, s, o, nil, strings.Repeat("x", i+1))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	vs, err := s.Versions(context.Background(), mustID(t, s))
	if err != nil || len(vs) != 1 || vs[0].N != 1 || vs[0].Rev != 8 {
		t.Fatalf("one run is one version: %+v %v", vs, err)
	}
}

func TestPutFromPath(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte("<p>hi</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := PutOpts{Workspace: "ws1", Name: "report", WorkingDir: dir, Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}}
	from := func(rel string) PutOpts {
		p := o
		p.Files = []FileInput{{FromPath: rel}}
		return p
	}
	v, err := s.Put(context.Background(), from(filepath.Join(dir, "report.html")))
	if err != nil || v.FileName != "report.html" || v.MIME != "text/html; charset=utf-8" || v.Entry != "report.html" {
		t.Fatalf("put %+v %v", v, err)
	}
	for _, rel := range []string{"../x.html", "missing.html", "/etc/hosts"} {
		var ie *InvalidError
		if _, err := s.Put(context.Background(), from(rel)); !errors.As(err, &ie) || ie.Fields[0].Field != "from_path" {
			t.Fatalf("%s: %v", rel, err)
		}
	}
	noDir := from("report.html")
	noDir.WorkingDir = ""
	if _, err := s.Put(context.Background(), noDir); err == nil {
		t.Fatal("a save with no working dir must fail")
	}
	bad := from("report.html")
	bad.Name = "Bad Name"
	if _, err := s.Put(context.Background(), bad); err == nil {
		t.Fatal("a bad name must fail")
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	ctx := context.Background()
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	for i := 1; i <= 14; i++ {
		tick(s, time.Hour)
		if _, err := put(t, s, user, nil, strings.Repeat("v", i)); err != nil {
			t.Fatal(err)
		}
	}
	id := mustID(t, s)
	for _, n := range []int{2, 3} {
		if err := s.Pin(ctx, id, n, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.st.DB().Exec(`INSERT INTO email_messages (id, direction, disposition, created_at, artifact_id, artifact_version)
  VALUES ('m1','out','sent','2026-10-10T00:00:00Z',?,4)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.DB().Exec(`UPDATE artifacts SET keep_versions = 4`); err != nil {
		t.Fatal(err)
	}
	// Only a file of version 1 names this blob: pruning version 1 frees it.
	only := strings.Repeat("v", 1)
	orphanOld, _, _ := s.blobs.Put(strings.NewReader("orphan-old"))
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(s.blobs.path(orphanOld), old, old); err != nil {
		t.Fatal(err)
	}
	orphanNew, _, _ := s.blobs.Put(strings.NewReader("orphan-new"))
	shaOnly, _, _ := s.blobs.Put(strings.NewReader(only))
	if err := os.Chtimes(s.blobs.path(shaOnly), old, old); err != nil {
		t.Fatal(err)
	}
	stats, err := s.Prune(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	vs, _ := s.Versions(ctx, id)
	var ns []int
	for _, v := range vs {
		ns = append(ns, v.N)
	}
	// 14, 13, 12, 11 are the 4 newest; 2 and 3 are pinned and 4 was sent.
	if !slices.Equal(ns, []int{14, 13, 12, 11, 4, 3, 2}) || stats.Versions != 7 {
		t.Fatalf("kept %v, stats %+v", ns, stats)
	}
	if s.blobs.Has(orphanOld) || !s.blobs.Has(orphanNew) {
		t.Fatal("orphan blobs: the old must go, the new must stay")
	}
	if s.blobs.Has(shaOnly) {
		t.Fatal("a blob of a pruned version must go")
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM artifact_files WHERE n = 1`); n != 0 {
		t.Fatalf("file rows of a pruned version: %d", n)
	}
	d, _ := s.Deliveries(ctx, id)
	if len(d) != 1 || d[0].Version != 4 {
		t.Fatalf("deliveries %+v", d)
	}
}

type fakeRuns struct{ run runs.Run }

func (f fakeRuns) Get(context.Context, string) (*runs.Run, error) { r := f.run; return &r, nil }

type fakeJobs struct{ row workspaces.JobRow }

func (f fakeJobs) JobByID(context.Context, string) (*workspaces.JobRow, error) {
	r := f.row
	return &r, nil
}

type fakeMark struct{ got []runs.MarkOpts }

func (f *fakeMark) Mark(_ context.Context, o runs.MarkOpts) (*runs.Run, error) {
	f.got = append(f.got, o)
	return &runs.Run{}, nil
}

type fakeAlerts struct {
	got      []alerts.RaiseOpts
	resolved []string
}

func (f *fakeAlerts) ResolveSubject(_ context.Context, subject, _ string) error {
	f.resolved = append(f.resolved, subject)
	return nil
}

func (f *fakeAlerts) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	f.got = append(f.got, o)
	return "a1", nil
}

func TestRunGate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	jobPath := filepath.Join(dir, "JOB.md")
	md := "---\nharness: claude\nartifacts:\n  - path: report.html\n  - {path: data.csv, name: sales}\n---\nbody\n"
	if err := os.WriteFile(jobPath, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte("<p>hi</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := runs.Run{ID: "run1", Workspace: "ws1", JobID: "job1", JobName: "weekly", Kind: "job", WorkingDir: dir}
	s := newTestService(t, fakeRuns{run}, fakeJobs{workspaces.JobRow{ID: "job1", Path: jobPath}})
	m, al := &fakeMark{}, &fakeAlerts{}
	g := NewRunGate(s, m, al)
	g.RunEnded(context.Background(), "run1", runs.StatusFailed)
	if refs, _ := s.ByRun(context.Background(), "run1"); len(refs) != 0 {
		t.Fatal("a failed run saves nothing")
	}
	g.RunEnded(context.Background(), "run1", runs.StatusComplete)
	refs, _ := s.ByRun(context.Background(), "run1")
	if len(refs) != 1 || refs[0].Name != "report" || refs[0].N != 1 {
		t.Fatalf("refs %+v", refs)
	}
	if len(m.got) != 1 || m.got[0].Status != runs.StatusComplete || m.got[0].Note != "Artifact data.csv was not written." {
		t.Fatalf("mark %+v", m.got)
	}
	if len(al.got) != 1 || al.got[0].Kind != alerts.KindArtifactMissing || al.got[0].RunID != "run1" {
		t.Fatalf("alerts %+v", al.got)
	}
	// The next run of the same job adds a version with no stale error.
	s.runs = fakeRuns{runs.Run{ID: "run2", Workspace: "ws1", JobID: "job1", Kind: "job", WorkingDir: dir}}
	g.RunEnded(context.Background(), "run2", runs.StatusComplete)
	if refs, _ := s.ByRun(context.Background(), "run2"); len(refs) != 1 || refs[0].N != 2 {
		t.Fatalf("second run %+v", refs)
	}
}

type mapRuns map[string]runs.Run

func (m mapRuns) Get(_ context.Context, id string) (*runs.Run, error) {
	r, ok := m[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

type fakeCont struct {
	live   map[string]bool
	made   []string // workspace|operator|title
	system []string // conv|text
	sent   []string // workspace|conv|text
}

func (f *fakeCont) ConversationExists(_ context.Context, id string) bool { return f.live[id] }

func (f *fakeCont) NewConversation(_ context.Context, ws, operator, title string) (string, error) {
	f.made = append(f.made, ws+"|"+operator+"|"+title)
	id := fmt.Sprintf("conv-new-%d", len(f.made))
	f.live[id] = true
	return id, nil
}

func (f *fakeCont) AppendSystem(_ context.Context, id, text string) error {
	f.system = append(f.system, id+"|"+text)
	return nil
}

func (f *fakeCont) SendToConversation(_ context.Context, ws, id, text string) error {
	f.sent = append(f.sent, ws+"|"+id+"|"+text)
	return nil
}

func TestRunOrigin(t *testing.T) {
	t.Parallel()
	rs := mapRuns{
		"ra": {ID: "ra", ConversationID: "c1"},
		"rb": {ID: "rb", ConversationID: "c2"},
		"rc": {ID: "rc"},
		"rd": {ID: "rd"},
	}
	cases := []struct {
		name                       string
		actor                      tools.Actor
		kind, conv, owner, ownerID string
	}{
		{"assistant in a conversation", tools.Actor{Kind: OwnerAssistant, RunID: "ra"}, OriginConversation, "c1", OwnerAssistant, ""},
		{"agent in a conversation", tools.Actor{Kind: OwnerAgent, RunID: "rb", JobID: "agt_e"}, OriginConversation, "c2", OwnerAgent, "agt_e"},
		{"agent with no conversation", tools.Actor{Kind: OwnerAgent, RunID: "rc", JobID: "agt_e"}, OriginRun, "", OwnerAgent, "agt_e"},
		{"plain job", tools.Actor{Kind: runs.KindJob, RunID: "rd", JobID: "job1"}, OriginRun, "", OwnerJob, "job1"},
	}
	s := newTestService(t, rs, nil)
	for _, c := range cases {
		o, err := s.OriginFor(context.Background(), &c.actor, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if o.Kind != c.kind || o.RunID != c.actor.RunID || o.ConversationID != c.conv || o.OwnerKind != c.owner || o.OwnerID != c.ownerID ||
			o.RunKind != c.actor.Kind {
			t.Errorf("%s: %+v", c.name, o)
		}
	}
}

// mapJobs is a Jobs fake with one row for each id.
type mapJobs map[string]workspaces.JobRow

func (m mapJobs) JobByID(_ context.Context, id string) (*workspaces.JobRow, error) {
	r, ok := m[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

// carJobs has agent ellis and its job ellis/car-hunt.
var carJobs = mapJobs{ //nolint:gochecknoglobals // test fixture, never mutated
	"agt_e": {ID: "agt_e", Name: "ellis", Kind: "agent"},
	"job1":  {ID: "job1", Name: "ellis/car-hunt", OwnerID: "agt_e", OwnerName: "ellis"},
}

func TestReportGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	user := Origin{Kind: OriginUser, Author: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agt_e"}
	jobRun := Origin{Kind: OriginRun, RunKind: runs.KindJob, RunID: "r1", OwnerKind: OwnerAgent, OwnerID: "agt_e"}
	agentRun := Origin{Kind: OriginRun, RunKind: runs.KindAgent, RunID: "r2", OwnerKind: OwnerAgent, OwnerID: "agt_e"}
	otherAgent := Origin{Kind: OriginRun, RunKind: runs.KindAgent, RunID: "r3", OwnerKind: OwnerAgent, OwnerID: "agt_x"}
	assistant := Origin{Kind: OriginConversation, ConversationID: "c1", Author: OwnerAssistant, OwnerKind: OwnerAssistant}
	assistantRun := Origin{Kind: OriginConversation, RunKind: OwnerAssistant, RunID: "r4", ConversationID: "c2", Author: OwnerAssistant, OwnerKind: OwnerAssistant}
	cases := []struct {
		name   string
		origin Origin
		files  []FileInput
		mode   SaveMode
		locked bool
	}{
		{"job run fills data", jobRun, fset(ReportData, carData), SavePatch, false},
		{"job run changes the template", jobRun, fset(DefaultReportTemplate, "# {{.city}}\n"), SavePatch, true},
		{"job run saves data and template", jobRun, fset(ReportData, carData, DefaultReportTemplate, "# {{.city}}\n"), SavePatch, true},
		{"job run replaces the files", jobRun, fset(ReportData, carData), SaveReplace, true},
		{"owner agent changes the schema", agentRun, fset(ReportSchema, `{"type":"object"}`), SavePatch, false},
		{"another agent changes the schema", otherAgent, fset(ReportSchema, `{"type":"object"}`), SavePatch, true},
		{"user changes the template", user, fset(DefaultReportTemplate, "# {{.city}}\n"), SavePatch, false},
		{"assistant changes the template", assistant, fset(DefaultReportTemplate, "# {{.city}}\n"), SavePatch, false},
		{"assistant run changes the template", assistantRun, fset(DefaultReportTemplate, "# {{.city}}\n"), SavePatch, false},
	}
	for _, c := range cases {
		s := newTestService(t, nil, carJobs)
		v, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(carData), Origin: user})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Put(ctx, PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Files: c.files, Mode: c.mode, Base: &v.N, Origin: c.origin})
		if errors.Is(err, ErrReportLocked) != c.locked || (!c.locked && err != nil) {
			t.Errorf("%s: %v, want locked=%v", c.name, err, c.locked)
		}
		if c.locked && c.origin.RunKind == runs.KindJob && !strings.Contains(err.Error(), "agent ellis") {
			t.Errorf("%s: %v names no owner agent", c.name, err)
		}
	}
	// A job run cannot make a report or add a report block.
	s := newTestService(t, nil, carJobs)
	if _, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(carData), Origin: jobRun}); !errors.Is(err, ErrReportLocked) {
		t.Fatalf("job run makes a report: %v", err)
	}
	v, err := putFiles(t, s, PutOpts{Name: "notes", Files: fset(ManifestPath, `{"type":"doc"}`, DocEntry, "# Notes\n"), Origin: user})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Files: reportFiles(carData), Base: &v.N, Origin: jobRun}); !errors.Is(err, ErrReportLocked) {
		t.Fatalf("job run adds a report block: %v", err)
	}
	// Edit and the run of the owner job go through the same guard.
	r, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(carData), Origin: user})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Edit(ctx, EditOpts{Workspace: "ws1", ArtifactID: r.ArtifactID, Base: r.N, Path: DefaultReportTemplate, Origin: jobRun,
		Edits: []TextEdit{{Old: "# Cars in", New: "# Autos in"}}})
	if !errors.Is(err, ErrReportLocked) {
		t.Fatalf("edit of the template: %v", err)
	}
}

func TestRunGateFillsReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	jobPath := filepath.Join(dir, "JOB.md")
	md := "---\nharness: claude\nartifacts:\n  - {path: out/cars.json, name: cars}\n---\nbody\n"
	if err := os.WriteFile(jobPath, []byte(md), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out", "cars.json"), []byte(`{"city":"Lapa","cars":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	jobs := mapJobs{"agt_e": carJobs["agt_e"], "job1": {ID: "job1", Name: "ellis/car-hunt", Path: jobPath, OwnerID: "agt_e", OwnerName: "ellis"}}
	run := runs.Run{ID: "run1", Workspace: "ws1", JobID: "job1", JobName: "ellis/car-hunt", Kind: runs.KindJob, WorkingDir: dir}
	s := newTestService(t, fakeRuns{run}, jobs)
	v, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(carData), Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agt_e"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeMark{}
	NewRunGate(s, m, &fakeAlerts{}).RunEnded(ctx, "run1", runs.StatusComplete)
	if len(m.got) != 0 {
		t.Fatalf("notes %+v", m.got)
	}
	a, err := s.Get(ctx, v.ArtifactID)
	if err != nil || a.LatestVersion != 2 {
		t.Fatalf("artifact %+v %v", a, err)
	}
	if got := readFile(t, s, a.ID, 2, DefaultReportTemplate); got != carTemplate {
		t.Fatalf("template %q", got)
	}
	if got := readFile(t, s, a.ID, 2, DocEntry); !strings.Contains(got, "# Cars in Lapa") {
		t.Fatalf("doc %q", got)
	}
	if got := readFile(t, s, a.ID, 2, ReportData); got != `{"city":"Lapa","cars":[]}` {
		t.Fatalf("data %q", got)
	}
}

func TestFillResolvesUserOwnedReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestService(t, nil, carJobs)
	v, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(""), Origin: Origin{Kind: OriginUser, OwnerKind: OwnerJob, OwnerID: "job1"}})
	if err != nil {
		t.Fatal(err)
	}
	// The run of ellis/car-hunt saves as agent ellis, so the owner lookup
	// misses and the workspace lookup finds the report of the job.
	origin, err := s.OriginFor(ctx, &tools.Actor{Kind: runs.KindJob, RunID: "r1", JobID: "job1", Job: "ellis/car-hunt"}, "", "")
	if err != nil || origin.OwnerKind != OwnerAgent || origin.RunKind != runs.KindJob {
		t.Fatalf("origin %+v %v", origin, err)
	}
	a, _, err := s.Resolve(ctx, "ws1", origin, "cars")
	if err != nil || a.ID != v.ArtifactID {
		t.Fatalf("resolve %+v %v", a, err)
	}
	fv, err := s.Fill(ctx, FillOpts{ID: a.ID, Data: []byte(carData), Origin: origin})
	if err != nil || fv.ArtifactID != v.ArtifactID || fv.N != 2 {
		t.Fatalf("fill %+v %v", fv, err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM artifacts`); n != 1 {
		t.Fatalf("artifacts %d", n)
	}
	if _, err := s.Fill(ctx, FillOpts{ID: a.ID, Data: []byte(`[1]`), Origin: origin}); err == nil {
		t.Fatal("a list is not data")
	}
}

func TestConversationRunsShareStale(t *testing.T) {
	t.Parallel()
	rs := mapRuns{
		"ra": {ID: "ra", ConversationID: "c1"},
		"rb": {ID: "rb", ConversationID: "c1"},
		"rx": {ID: "rx"},
	}
	s := newTestService(t, rs, nil)
	ctx := context.Background()
	origin := func(run string) Origin {
		o, err := s.OriginFor(ctx, &tools.Actor{Kind: OwnerAgent, RunID: run, JobID: "agt_e"}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if _, err := put(t, s, origin("ra"), nil, "one"); err != nil {
		t.Fatal(err)
	}
	v, err := put(t, s, origin("rb"), nil, "two")
	if err != nil || v.N != 1 || v.Rev != 2 || v.RunID != "rb" || v.ConversationID != "c1" {
		t.Fatalf("same conversation %+v %v", v, err)
	}
	var se *StaleError
	if _, err := put(t, s, origin("rx"), nil, "three"); !errors.As(err, &se) {
		t.Fatalf("run outside the conversation: %v", err)
	}
}

func TestChat(t *testing.T) {
	t.Parallel()
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	cases := []struct {
		name     string
		live     []string
		runs     mapRuns
		stored   string // artifacts.conversation_id
		origins  []Origin
		want     string
		created  bool
		operator string
	}{
		{name: "stored chat", live: []string{"c1"}, stored: "c1",
			origins: []Origin{{Kind: OriginConversation, ConversationID: "c0", OwnerKind: OwnerAssistant}}, want: "c1"},
		{name: "conversation version under a user version", live: []string{"c2"},
			origins: []Origin{{Kind: OriginConversation, ConversationID: "c2", OwnerKind: OwnerAssistant}, user}, want: "c2"},
		{name: "run of a conversation", live: []string{"c3"}, runs: mapRuns{"r3": {ID: "r3", ConversationID: "c3"}},
			origins: []Origin{{Kind: OriginRun, RunID: "r3", OwnerKind: OwnerAgent, OwnerID: "agt_e"}}, want: "c3"},
		{name: "agent owner", runs: mapRuns{"r4": {ID: "r4"}},
			origins: []Origin{{Kind: OriginRun, RunID: "r4", OwnerKind: OwnerAgent, OwnerID: "agt_e"}},
			want:    "conv-new-1", created: true, operator: "agt_e"},
		{name: "plain job", origins: []Origin{{Kind: OriginRun, RunID: "r5", OwnerKind: OwnerJob, OwnerID: "job1"}},
			want: "conv-new-1", created: true},
		{name: "deleted chat", stored: "gone", origins: []Origin{user}, want: "conv-new-1", created: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestService(t, c.runs, nil)
			if c.runs == nil {
				s.runs = mapRuns{}
			}
			f := newFakeCont(c.live...)
			s.WithContinuer(f)
			ctx := context.Background()
			for i, o := range c.origins {
				var base *int
				if i > 0 {
					base = &i
				}
				if _, err := put(t, s, o, base, fmt.Sprint("v", i)); err != nil {
					t.Fatal(err)
				}
			}
			id := mustID(t, s)
			if c.stored != "" {
				if _, err := s.st.DB().Exec(`UPDATE artifacts SET conversation_id=? WHERE id=?`, c.stored, id); err != nil {
					t.Fatal(err)
				}
			}
			res, err := s.Chat(ctx, id, 0)
			if err != nil || res.ConversationID != c.want || res.Created != c.created {
				t.Fatalf("chat %+v %v", res, err)
			}
			if c.created && f.made[0] != "ws1|"+c.operator+"|About weekly" {
				t.Fatalf("made %v", f.made)
			}
			again, err := s.Chat(ctx, id, 0)
			if err != nil || again.ConversationID != c.want || again.Created || len(f.made) > 1 {
				t.Fatalf("second chat %+v %v %v", again, err, f.made)
			}
			if a, _ := s.Get(ctx, id); a.ConversationID != c.want {
				t.Fatalf("stored %q", a.ConversationID)
			}
			if len(f.system) != 1 || !strings.HasPrefix(f.system[0], c.want+"|This chat is about artifact weekly (weekly), version ") {
				t.Fatalf("system %v", f.system)
			}
		})
	}
}

func TestChatContextPerVersion(t *testing.T) {
	t.Parallel()
	s := newTestService(t, mapRuns{}, nil)
	f := newFakeCont()
	s.WithContinuer(f)
	ctx := context.Background()
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	if _, err := put(t, s, user, nil, "one"); err != nil {
		t.Fatal(err)
	}
	id := mustID(t, s)
	for range 2 {
		if _, err := s.Chat(ctx, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	one := 1
	tick(s, time.Hour)
	if _, err := put(t, s, user, &one, "two"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Chat(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if len(f.system) != 1 {
		t.Fatalf("an older version adds no line: %v", f.system)
	}
	if _, err := s.Chat(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	if len(f.system) != 2 || !strings.Contains(f.system[1], "version 2. Read it with `trebi artifact get weekly@2`") {
		t.Fatalf("system %v", f.system)
	}
	if _, err := s.Chat(ctx, id, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
}

func TestAsk(t *testing.T) {
	t.Parallel()
	s := newTestService(t, mapRuns{}, nil)
	f := newFakeCont("c1")
	s.WithContinuer(f)
	ctx := context.Background()
	if _, err := put(t, s, Origin{Kind: OriginConversation, ConversationID: "c1", OwnerKind: OwnerAssistant}, nil, "mine"); err != nil {
		t.Fatal(err)
	}
	id := mustID(t, s)
	res, err := s.Ask(ctx, AskOpts{ID: id, Text: "Shorter", Selection: strings.Repeat("a", 3000)})
	if err != nil || res.Via != OriginConversation || res.ConversationID != "c1" || len(f.sent) != 1 {
		t.Fatalf("ask %+v %v", res, err)
	}
	if !strings.HasPrefix(f.sent[0], "ws1|c1|The user asks about artifact weekly, version 1.") || strings.Count(f.sent[0], "a") > 2100 {
		t.Fatalf("prompt %.200s", f.sent[0])
	}
	if _, err := s.Ask(ctx, AskOpts{ID: id}); err == nil {
		t.Fatal("empty text must fail")
	}
}

func TestListByConversation(t *testing.T) {
	t.Parallel()
	s := newTestService(t, mapRuns{}, nil)
	s.WithContinuer(newFakeCont())
	ctx := context.Background()
	if _, err := put(t, s, Origin{Kind: OriginConversation, ConversationID: "c1", OwnerKind: OwnerAssistant}, nil, "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, PutOpts{Workspace: "ws1", Name: "other", Files: []FileInput{{Path: "o.md", Data: []byte("x")}},
		Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}}); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.List(ctx, ListFilter{Workspace: "ws1", Conversation: "c1"})
	if err != nil || len(list) != 1 || list[0].Name != "weekly" {
		t.Fatalf("by version %v %v", list, err)
	}
	other, _, _ := s.List(ctx, ListFilter{Workspace: "ws1", Query: "other"})
	res, err := s.Chat(ctx, other[0].ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	list, _, err = s.List(ctx, ListFilter{Workspace: "ws1", Conversation: res.ConversationID})
	if err != nil || len(list) != 1 || list[0].Name != "other" {
		t.Fatalf("by chat %v %v", list, err)
	}
}

func newFakeCont(live ...string) *fakeCont {
	f := &fakeCont{live: map[string]bool{}}
	for _, id := range live {
		f.live[id] = true
	}
	return f
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newTestService(t *testing.T, rs Runs, jobs Jobs) *Service {
	t.Helper()
	s, err := NewService(openStore(t), NewBlobs(t.TempDir(), 1<<20), rs, jobs, Config{MaxBytes: 1 << 20, KeepVersions: 3}).
		WithHost(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func blobCount(t *testing.T, b *Blobs) int {
	t.Helper()
	n := 0
	if err := b.Walk(func(string, int64, time.Time) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func put(t *testing.T, s *Service, o Origin, base *int, body string) (Version, error) {
	t.Helper()
	return s.Put(context.Background(), PutOpts{
		Workspace: "ws1", Name: "weekly", Files: []FileInput{{Path: "weekly.md", Data: []byte(body)}}, Origin: o, Base: base,
	})
}

func mustID(t *testing.T, s *Service) string {
	t.Helper()
	list, _, err := s.List(context.Background(), ListFilter{Workspace: "ws1"})
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	return list[0].ID
}

func TestPutBundle(t *testing.T) {
	t.Parallel()
	const manifest = `{"type":"app","entry":"app/index.html"}`
	cases := []struct {
		name    string
		first   PutOpts
		second  PutOpts
		want    []string
		wantErr string // field of the InvalidError
	}{
		{name: "patch keeps the files it does not name",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>", "app.js", "x")},
			second: PutOpts{Files: fset("app.js", "y")}, want: []string{"app.js", "index.html"}},
		{name: "replace drops them",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>", "app.js", "x")},
			second: PutOpts{Mode: SaveReplace, Files: fset("index.html", "<p>2</p>")}, want: []string{"index.html"}},
		{name: "remove drops one",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>", "app.js", "x")},
			second: PutOpts{Remove: []string{"app.js"}}, want: []string{"index.html"}},
		{name: "remove of a missing file is invalid",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>")},
			second: PutOpts{Remove: []string{"nope.js"}}, wantErr: "remove"},
		{name: "removing the entry named by the manifest is invalid",
			first:  PutOpts{Files: fset("trebi.json", manifest, "app/index.html", "<p>1</p>", "app/a.js", "x")},
			second: PutOpts{Remove: []string{"app/index.html"}}, wantErr: "manifest.entry"},
		{name: "removing the entry with no manifest leaves no index",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>", "a.js", "x", "b.js", "y")},
			second: PutOpts{Remove: []string{"index.html"}}, wantErr: "files"},
		{name: "a new artifact with patch equals replace",
			first:  PutOpts{Mode: SavePatch, Files: fset("index.html", "<p>1</p>", "a.css", "x")},
			second: PutOpts{Mode: SaveReplace, Files: fset("index.html", "<p>1</p>", "a.css", "x")}, want: []string{"a.css", "index.html"}},
		{name: "a bad manifest is invalid",
			first:  PutOpts{Files: fset("index.html", "<p>1</p>")},
			second: PutOpts{Files: fset("trebi.json", `{"type":"slides","entry":"index.html"}`)}, wantErr: "manifest.type"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestService(t, nil, nil)
			if _, err := putFiles(t, s, c.first); err != nil {
				t.Fatalf("first save: %v", err)
			}
			v, err := putFiles(t, s, c.second)
			if c.wantErr != "" {
				var ie *InvalidError
				if !errors.As(err, &ie) || ie.Fields[0].Field != c.wantErr {
					t.Fatalf("want invalid %s, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := filePaths(t, s, v.ArtifactID, v.N); !slices.Equal(got, c.want) || v.FileCount != len(c.want) {
				t.Fatalf("files %v, want %v (count %d)", got, c.want, v.FileCount)
			}
		})
	}
}

func TestPutBundleFields(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	ctx := context.Background()
	v, err := putFiles(t, s, PutOpts{Files: fset("trebi.json", `{"entry":"web/index.html","capabilities":{"data":{}}}`,
		"web/index.html", "<p>x</p>", "web/app.js", "1;")})
	if err != nil {
		t.Fatal(err)
	}
	if v.Entry != "web/index.html" || v.FileName != "index.html" || v.MIME != "text/html; charset=utf-8" || v.FileCount != 3 ||
		v.SizeBytes != int64(len("<p>x</p>")+len("1;")+len(`{"entry":"web/index.html","capabilities":{"data":{}}}`)) ||
		v.Manifest == nil || v.Manifest.Type != KindApp || v.Rev != 1 || v.Frozen {
		t.Fatalf("version %+v", v)
	}
	a, _ := s.Get(ctx, v.ArtifactID)
	if a.Kind != KindApp {
		t.Fatalf("kind %s", a.Kind)
	}
	data, _, ev, err := s.Read(ctx, v.ArtifactID, 0)
	if err != nil || string(data) != "<p>x</p>" || ev.Entry != "web/index.html" {
		t.Fatalf("read the entry: %q %+v %v", data, ev, err)
	}
	rc, f, _, err := s.Open(ctx, v.ArtifactID, 0)
	if err != nil || f.Path != "web/index.html" || f.SizeBytes != int64(len("<p>x</p>")) {
		t.Fatalf("open %+v %v", f, err)
	}
	_ = rc.Close()
	rc, f, err = s.OpenFile(ctx, v.ArtifactID, 1, "web/app.js")
	if err != nil || f.MIME != "text/javascript" {
		t.Fatalf("open file %+v %v", f, err)
	}
	_ = rc.Close()
	if _, _, err := s.OpenFile(ctx, v.ArtifactID, 1, "nope.js"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := s.Files(ctx, v.ArtifactID, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	// A page with no manifest keeps its kind.
	h, err := putFiles(t, s, PutOpts{Name: "page", Files: fset("index.html", "<p>x</p>", "a.css", "p{}")})
	if err != nil {
		t.Fatal(err)
	}
	if pa, _ := s.Get(ctx, h.ArtifactID); pa.Kind != KindHTML || h.Entry != "index.html" || h.Manifest != nil {
		t.Fatalf("page %+v %+v", pa, h)
	}
}

func TestPutFromDir(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	dir := t.TempDir()
	for p, c := range map[string]string{"dist/index.html": "<p>x</p>", "dist/js/app.js": "1;", "dist/node_modules/x.js": "no", "dist/.git/c": "no", "other.txt": "no"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v, err := putFiles(t, s, PutOpts{FromDir: "dist", WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got := filePaths(t, s, v.ArtifactID, v.N); !slices.Equal(got, []string{"index.html", "js/app.js"}) {
		t.Fatalf("files %v", got)
	}
	var ie *InvalidError
	if _, err := putFiles(t, s, PutOpts{FromDir: "../x", WorkingDir: dir}); !errors.As(err, &ie) || ie.Fields[0].Field != "from_dir" {
		t.Fatalf("folder outside: %v", err)
	}
	if _, err := putFiles(t, s, PutOpts{FromDir: "missing", WorkingDir: dir}); !errors.As(err, &ie) || ie.Fields[0].Field != "from_dir" {
		t.Fatalf("missing folder: %v", err)
	}
}

func TestPutOneFileShorthand(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	one := func(path, body string) (Version, error) {
		return putFiles(t, s, PutOpts{Name: "doc", OneFile: true, Mode: SaveReplace, Files: []FileInput{{Path: path, Data: []byte(body)}}})
	}
	v, err := one("", "# hi")
	if err != nil || v.Entry != "doc.md" {
		t.Fatalf("default name: %+v %v", v, err)
	}
	if v, err = one("", "# again"); err != nil || v.Entry != "doc.md" || v.FileCount != 1 {
		t.Fatalf("the current path: %+v %v", v, err)
	}
	if v, err = one("index.html", "<p>x</p>"); err != nil || v.Entry != "index.html" || v.FileCount != 1 {
		t.Fatalf("a new path replaces: %+v %v", v, err)
	}
	if _, err := putFiles(t, s, PutOpts{Name: "doc", Files: fset("a.js", "1;")}); err != nil {
		t.Fatal(err)
	}
	var ie *InvalidError
	if _, err := one("", "x"); !errors.As(err, &ie) || ie.Fields[0].Field != "content" || !strings.Contains(ie.Fields[0].Message, "2 files") {
		t.Fatalf("a bundle must reject the shorthand: %v", err)
	}
	if _, err := putFiles(t, s, PutOpts{Name: "doc", Files: []FileInput{{Data: []byte("x")}}}); !errors.As(err, &ie) {
		t.Fatalf("a file with no path needs the shorthand: %v", err)
	}
}

func TestPutLimits(t *testing.T) {
	t.Parallel()
	mk := func(cfg Config) *Service {
		cfg.MaxBytes = cmpOr(cfg.MaxBytes, 1<<20)
		return NewService(openStore(t), NewBlobs(t.TempDir(), cfg.MaxBytes), nil, nil, cfg)
	}
	var le *LimitError
	s := mk(Config{MaxFiles: 3})
	if _, err := putFiles(t, s, PutOpts{Files: fset("index.html", "a", "b.js", "b", "c.js", "c", "d.js", "d")}); !errors.As(err, &le) || le.What != "files" || le.Limit != 3 {
		t.Fatalf("files: %v", err)
	}
	if _, err := putFiles(t, s, PutOpts{Files: fset("index.html", "a", "b.js", "b", "c.js", "c")}); err != nil {
		t.Fatalf("3 files fit: %v", err)
	}
	if _, err := putFiles(t, s, PutOpts{Files: fset("d.js", "d")}); !errors.As(err, &le) || le.What != "files" {
		t.Fatalf("a patch counts the files that stay: %v", err)
	}
	s = mk(Config{MaxBytes: 10})
	if _, err := putFiles(t, s, PutOpts{Files: fset("index.html", strings.Repeat("x", 11))}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("file: %v", err)
	}
	s = mk(Config{MaxBytes: 10, MaxVersionBytes: 15})
	if _, err := putFiles(t, s, PutOpts{Files: fset("index.html", strings.Repeat("x", 8), "a.js", strings.Repeat("y", 8))}); !errors.As(err, &le) || le.What != "version_bytes" || le.Limit != 15 {
		t.Fatalf("version: %v", err)
	}
}

func TestPutSession(t *testing.T) {
	t.Parallel()
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	run := Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerAssistant}
	other := Origin{Kind: OriginUser, Author: "x", OwnerKind: OwnerAssistant}
	otherRun := Origin{Kind: OriginRun, RunID: "r2", OwnerKind: OwnerAssistant}
	cases := []struct {
		name   string
		origin Origin
		prep   func(t *testing.T, s *Service, id string)
		gap    time.Duration
		second Origin
		wantN  int
		wantRv int
	}{
		{name: "one run, 2 h apart", origin: run, gap: 2 * time.Hour, second: run, wantN: 1, wantRv: 2},
		{name: "user, 10 min apart", origin: user, gap: 10 * time.Minute, second: user, wantN: 1, wantRv: 2},
		{name: "user, 31 min apart", origin: user, gap: 31 * time.Minute, second: user, wantN: 2, wantRv: 1},
		{name: "another run", origin: run, gap: time.Minute, second: otherRun, wantN: 2, wantRv: 1},
		{name: "another user writer kind is the same user", origin: user, gap: time.Minute, second: other, wantN: 1, wantRv: 2},
		{name: "pinned", origin: run, gap: time.Minute, second: run, wantN: 2, wantRv: 1,
			prep: func(t *testing.T, s *Service, id string) {
				if err := s.Pin(context.Background(), id, 1, true); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "delivered", origin: run, gap: time.Minute, second: run, wantN: 2, wantRv: 1,
			prep: func(t *testing.T, s *Service, id string) {
				if _, err := s.st.DB().Exec(`INSERT INTO email_messages (id, direction, disposition, created_at, artifact_id, artifact_version)
  VALUES ('m1','out','sent','2026-10-10T00:00:00Z',?,1)`, id); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestService(t, nil, nil)
			v, err := putFiles(t, s, PutOpts{Origin: c.origin, Files: fset("index.html", "<p>1</p>", "a.js", "1;")})
			if err != nil {
				t.Fatal(err)
			}
			if c.prep != nil {
				c.prep(t, s, v.ArtifactID)
			}
			tick(s, c.gap)
			one := 1
			v2, err := putFiles(t, s, PutOpts{Origin: c.second, Base: &one, Files: fset("a.js", "2;")})
			if err != nil || v2.N != c.wantN || v2.Rev != c.wantRv {
				t.Fatalf("second save: %+v %v", v2, err)
			}
			if got := filePaths(t, s, v.ArtifactID, v2.N); !slices.Equal(got, []string{"a.js", "index.html"}) {
				t.Fatalf("files %v", got)
			}
			if n := countRows(t, s, `SELECT COUNT(*) FROM artifact_files WHERE artifact_id=?`, v.ArtifactID); n != 2*c.wantN {
				t.Fatalf("file rows %d for %d versions", n, c.wantN)
			}
			if c.wantRv == 2 {
				if !v2.UpdatedAt.After(v.UpdatedAt) || !v2.CreatedAt.Equal(v.CreatedAt) {
					t.Fatalf("times: created %v %v updated %v %v", v.CreatedAt, v2.CreatedAt, v.UpdatedAt, v2.UpdatedAt)
				}
			}
		})
	}
}

func countRows(t *testing.T, s *Service, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tick moves the clock of s forward by d.
func tick(s *Service, d time.Duration) {
	prev := s.now
	s.now = func() time.Time { return prev().Add(d) }
}

func fset(kv ...string) []FileInput {
	var out []FileInput
	for i := 0; i < len(kv); i += 2 {
		out = append(out, FileInput{Path: kv[i], Data: []byte(kv[i+1])})
	}
	return out
}

func putFiles(t *testing.T, s *Service, o PutOpts) (Version, error) {
	t.Helper()
	o.Workspace = "ws1"
	if o.Name == "" {
		o.Name = "site"
	}
	if o.Origin.Kind == "" {
		o.Origin = Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	}
	return s.Put(context.Background(), o)
}

func filePaths(t *testing.T, s *Service, id string, n int) []string {
	t.Helper()
	fs, err := s.Files(context.Background(), id, n)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		out = append(out, f.Path)
	}
	return out
}

func cmpOr(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}

func TestBlobsAdopt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := NewBlobs(filepath.Join(dir, "blobs"), 10)
	tmp := func(content string) string {
		p := filepath.Join(dir, "tmp-"+content)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	want := sha256.Sum256([]byte("hello"))
	p := tmp("hello")
	sha, n, err := b.Adopt(p)
	if err != nil || n != 5 || sha != hex.EncodeToString(want[:]) {
		t.Fatalf("adopt: %s %d %v", sha, n, err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the temp file must move: %v", err)
	}
	rc, _, err := b.Open(sha)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "hello" {
		t.Fatalf("content %q", got)
	}

	// The same bytes again: the temp file goes and the blob stays.
	p = filepath.Join(dir, "tmp-again")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	sha2, _, err := b.Adopt(p)
	if err != nil || sha2 != sha || blobCount(t, b) != 1 {
		t.Fatalf("again: %s %v", sha2, err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a duplicate temp file must go: %v", err)
	}

	p = tmp("hello world!")
	if _, _, err := b.Adopt(p); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over the cap: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("a refused file stays for the caller: %v", err)
	}
	if _, _, err := b.Adopt(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing file must fail")
	}

	seek, size, err := b.OpenSeeker(sha)
	if err != nil || size != 5 {
		t.Fatalf("seeker: %d %v", size, err)
	}
	defer seek.Close()
	if _, err := seek.Seek(-3, io.SeekEnd); err != nil {
		t.Fatal(err)
	}
	tail, _ := io.ReadAll(seek)
	if string(tail) != "llo" {
		t.Fatalf("tail %q", tail)
	}
	if _, _, err := b.OpenSeeker("../x"); !errors.Is(err, ErrBadSHA) {
		t.Fatalf("bad sha: %v", err)
	}
}

// TestArtifactSaveJournal: a version is one household row. A save in the
// open session replaces the row, a prune keeps it, and Delete removes it.
func TestArtifactSaveJournal(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	s.WithJournal(journal.New(s.st))
	ctx := context.Background()
	user := Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
	save := func(title, body string, base *int) Version {
		t.Helper()
		v, err := s.Put(ctx, PutOpts{Workspace: "ws1", Name: "weekly", Title: title, Origin: user, Base: base,
			Files: []FileInput{{Path: "weekly.md", Data: []byte(body)}}})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	rows := func() []string {
		t.Helper()
		r, err := s.st.DB().Query(`SELECT audience_id || '|' || ref || '|' || text FROM journal WHERE kind = 'artifact' ORDER BY ref`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []string
		for r.Next() {
			var v string
			if err := r.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	v1 := save("Weekly", "# Trip\nTrain on Dec 29.", nil)
	id := v1.ArtifactID
	tick(s, 10*time.Minute)
	one := 1
	if v := save("Weekly plan", "# Trip\nTrain on Dec 30.", &one); v.N != 1 {
		t.Fatalf("in-session save gave v%d", v.N)
	}
	want := []string{"|" + id + "@1|Weekly plan (weekly v1, markdown)\n# Trip\nTrain on Dec 30."}
	if got := rows(); !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	tick(s, time.Hour)
	if v := save("Weekly plan", "# Trip\nBooked.", &one); v.N != 2 {
		t.Fatalf("new save gave v%d", v.N)
	}
	if _, err := s.Prune(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 2 {
		t.Fatalf("rows after prune = %q", got)
	}
	if err := s.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 0 {
		t.Fatalf("rows after delete = %q", got)
	}
}

// TestCheckMatchesPut checks that core.Check and Service.Put agree on a
// bundle: both accept it, or both refuse it with the same fields.
func TestCheckMatchesPut(t *testing.T) {
	t.Parallel()
	small := func() *Service {
		return NewService(openStore(t), NewBlobs(t.TempDir(), 1<<20), nil, nil,
			Config{MaxBytes: 1 << 20, MaxVersionBytes: 64, KeepVersions: 3})
	}
	cases := []struct {
		name  string
		files []FileInput
		svc   *Service // the service that takes the save; a new one by default
	}{
		{"single page", fset("index.html", "<p>hi</p>"), nil},
		{"folder with trebi.json", fset("trebi.json", `{"type":"app","entry":"index.html"}`, "index.html", "<p>1</p>", "app.js", "x"), nil},
		{"doc", fset("trebi.json", `{"type":"doc"}`, "doc.md", "# Hi\n\nA paragraph.\n"), nil},
		{"canvas", fset("trebi.json", `{"type":"canvas"}`, "canvas.json",
			`{"v":1,"title":"Plan","boards":{"a.html":{"x":0,"y":0,"w":400,"h":300,"title":"A"}},"order":["a.html"]}`,
			"a.html", "<!doctype html><p>a</p>"), nil},
		{"bad path", fset("../x", "y"), nil},
		{"bad manifest", fset("trebi.json", `{"type":"x"}`), nil},
		{"too-large file", fset("index.html", strings.Repeat("a", 100)), small()},
	}
	for _, c := range cases {
		svc := c.svc
		if svc == nil {
			svc = newTestService(t, nil, nil)
		}
		_, checkErr := core.Check(context.Background(), checkFS(t, c.files),
			core.CheckOptions{MaxBytes: svc.cfg.MaxVersionBytes, MaxFiles: svc.cfg.MaxFiles})
		_, putErr := putFiles(t, svc, PutOpts{Files: c.files})
		if !sameVerdict(checkErr, putErr) {
			t.Errorf("%s: core.Check %v, Service.Put %v", c.name, checkErr, putErr)
		}
	}
}

// checkFS is the file set of files as an fs.FS over a blob store, the form
// that core.Check reads.
func checkFS(t *testing.T, files []FileInput) fs.FS {
	t.Helper()
	b := NewBlobs(t.TempDir(), 1<<20)
	set := map[string]File{}
	for _, f := range files {
		sha, size, err := b.Put(bytes.NewReader(f.Data))
		if err != nil {
			t.Fatal(err)
		}
		set[f.Path] = File{Path: f.Path, SHA256: sha, SizeBytes: size, MIME: fileMIME(f.Path, f.Data)}
	}
	return fileSetFS{set: set, open: b.Open}
}

// sameVerdict reports whether a and b are both nil, or both refusal with the
// same fields.
func sameVerdict(a, b error) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	var ai, bi *InvalidError
	if errors.As(a, &ai) || errors.As(b, &bi) {
		return errors.As(a, &ai) && errors.As(b, &bi) && slices.Equal(ai.Fields, bi.Fields)
	}
	var al, bl *LimitError
	if errors.As(a, &al) || errors.As(b, &bl) {
		return errors.As(a, &al) && errors.As(b, &bl) && al.What == bl.What && al.Limit == bl.Limit
	}
	return a.Error() == b.Error()
}

// A job cannot fill the report of another owner, and gets no second artifact
// with that name.
func TestRunGateForeignReport(t *testing.T) {
	t.Parallel()
	for _, owner := range []Origin{{OwnerKind: OwnerAgent, OwnerID: "agt_f"}, {OwnerKind: OwnerAssistant}} {
		ctx := context.Background()
		dir := t.TempDir()
		jobPath := filepath.Join(dir, "JOB.md")
		md := "---\nharness: claude\nartifacts:\n  - {path: cars.json, name: cars}\n---\nbody\n"
		if err := os.WriteFile(jobPath, []byte(md), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cars.json"), []byte(`{"city":"Lapa","cars":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		jobs := mapJobs{"agt_e": carJobs["agt_e"], "job1": {ID: "job1", Name: "ellis/car-hunt", Path: jobPath, OwnerID: "agt_e", OwnerName: "ellis"}}
		run := runs.Run{ID: "run1", Workspace: "ws1", JobID: "job1", JobName: "ellis/car-hunt", Kind: runs.KindJob, WorkingDir: dir}
		s := newTestService(t, fakeRuns{run}, jobs)
		owner.Kind = OriginUser
		v, err := putFiles(t, s, PutOpts{Name: "cars", Files: reportFiles(carData), Origin: owner})
		if err != nil {
			t.Fatal(err)
		}
		al := &fakeAlerts{}
		NewRunGate(s, &fakeMark{}, al).RunEnded(ctx, "run1", runs.StatusComplete)
		if len(al.got) != 1 || al.got[0].Kind != alerts.KindArtifactMissing {
			t.Fatalf("%s: alerts %+v", owner.OwnerKind, al.got)
		}
		list, _, err := s.List(ctx, ListFilter{Workspace: "ws1"})
		if err != nil || len(list) != 1 || list[0].ID != v.ArtifactID || list[0].LatestVersion != 1 {
			t.Fatalf("%s: artifacts %+v %v", owner.OwnerKind, list, err)
		}
	}
}
