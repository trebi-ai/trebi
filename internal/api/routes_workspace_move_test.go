package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestWorkspaceMoveToMachine(t *testing.T) {
	g := newMoveRig(t, false)

	// The confirm gate and the target checks come first.
	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move", map[string]any{"machine": "Studio"}); code != 400 || !strings.Contains(body["error"].(map[string]any)["message"].(string), "Studio") {
		t.Fatalf("confirm gate: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "self"}); code != 409 {
		t.Fatalf("self: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "Nope"}); code != 404 {
		t.Fatalf("unknown machine: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", g.tgtBase+"/v1/workspaces/import", nil); code != 403 {
		t.Fatalf("import from a person: %d %v", code, body)
	}

	if _, err := journal.New(g.srcSt).Append(context.Background(), journal.Entry{
		WorkspaceID: g.wsID, OwnerID: g.wsID, Kind: journal.KindNote, Text: "Ação no trem: the train is booked.",
	}); err != nil {
		t.Fatal(err)
	}
	qs := questions.New(g.srcSt, journal.New(g.srcSt), nil)
	q, err := qs.Ask(context.Background(), questions.AskInput{WorkspaceID: g.wsID, OwnerID: g.wsID, Place: audience.Place{Instance: "con_wa", Room: "lf"}, Text: "Which card?", MessageID: "wa1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := qs.Remind(context.Background(), q.ID, journal.ReadScope{}, "wa2"); err != nil {
		t.Fatal(err)
	}
	srcRows := g.count(t, g.srcSt, `SELECT COUNT(*) FROM journal WHERE workspace_id = ?`, g.wsID)

	mv := g.move(t)
	if mv["phase"] != moves.PhaseDone || mv["restored"] != true {
		t.Fatalf("move: %v", mv)
	}
	var done string
	if err := g.srcSt.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic = 'workspace.move' AND attrs_json LIKE '%"phase":"done"%'`).Scan(&done); err != nil ||
		!strings.Contains(done, "Share them again on Studio.") {
		t.Fatalf("done message: %v %s", err, done)
	}

	// Target: same id, new path under its root, rows and files there.
	code, ws, _ := doJSON(t, "GET", g.tgtBase+"/v1/workspaces/"+g.wsID, nil)
	newPath, _ := ws["path"].(string)
	if code != 200 || !strings.HasPrefix(newPath, g.tgtRoot) || ws["archived_at"] != nil || ws["move_id"] != nil {
		t.Fatalf("target workspace: %d %v", code, ws)
	}
	job, err := os.ReadFile(filepath.Join(newPath, "agents", "ops", "demo", "JOB.md"))
	if err != nil || !strings.Contains(string(job), newPath) || strings.Contains(string(job), g.wsDir) {
		t.Fatalf("job path not rewritten: %v %s", err, job)
	}
	if b, err := os.ReadFile(filepath.Join(newPath, "agents", "ops", "demo", "MEMORY.md")); err != nil || !strings.Contains(string(b), "moved memory") {
		t.Fatalf("memory: %v %s", err, b)
	}
	if _, err := os.Stat(filepath.Join(g.tgtHome, "logs", "runs", g.runID+".log")); err != nil {
		t.Fatalf("run log: %v", err)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM runs WHERE id = ? AND workspace_id = ?`, g.runID, g.wsID); n != 1 {
		t.Fatalf("run row: %d", n)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM inbox_items WHERE id = 'inb_move' AND workspace_id = ?`, g.wsID); n != 1 {
		t.Fatalf("inbox row: %d", n)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM journal WHERE workspace_id = ?`, g.wsID); n != srcRows || n < 2 {
		t.Fatalf("journal rows: %d, source %d", n, srcRows)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM journal_fts WHERE journal_fts MATCH 'acao'`); n != 1 {
		t.Fatalf("journal search on the target: %d", n)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM questions WHERE id = ? AND revision = 2`, q.ID); n != 1 {
		t.Fatalf("question row: %d", n)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM question_messages WHERE question_id = ?`, q.ID); n != 2 {
		t.Fatalf("question messages: %d", n)
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM artifact_files WHERE artifact_id = 'art_move'`); n != len(bundleBlobs) {
		t.Fatalf("artifact file rows: %d", n)
	}
	blobsRel, err := filepath.Rel(home.Base(), home.ArtifactBlobsDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range bundleBlobs {
		sha := bundleSHA(content)
		if b, err := os.ReadFile(filepath.Join(g.tgtHome, blobsRel, sha[:2], sha)); err != nil || string(b) != content {
			t.Fatalf("artifact blob %s: %v %q", sha, err, b)
		}
	}
	if v, err := g.tgtSecrets.Get("token@" + g.wsID); err != nil || v != "fake-connector-token" {
		t.Fatalf("connector secret not copied: %v", err)
	}
	if v, err := g.tgtSecrets.Get("api_key"); err != nil || v != "fake-target-key" {
		t.Fatalf("target secret overwritten: %v", err)
	}
	code, run, _ := doJSON(t, "POST", g.tgtBase+"/v1/jobs/ops%2Fdemo/run", map[string]any{"workspace": g.wsID, "harness": "fake", "prompt_override": "hi"})
	if code != 201 || run["status"] != "complete" {
		t.Fatalf("target run: %d %v", code, run)
	}

	// Target: the app is here with its activity and its data, and its install is made again.
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM app_activity WHERE artifact_id = 'art_app'`); n != 1 {
		t.Fatalf("activity rows of the app on the target: %d", n)
	}
	if b, err := os.ReadFile(filepath.Join(g.tgtHome, "apps", "art_app", "data", "app.db")); err != nil || string(b) != movedAppData {
		t.Fatalf("the data of the app on the target: %q %v", b, err)
	}
	app, err := g.tgtApps.Get(context.Background(), "art_app")
	if err != nil || app.Workspace != g.wsID || app.Name != "designs" || app.Version != 1 || app.InstalledVersion != 1 || app.InstalledRev != 1 || app.InstallError != "" || app.Stopped {
		t.Fatalf("the app on the target: %+v %v", app, err)
	}
	if b, err := os.ReadFile(filepath.Join(home.AppVersionDir("art_app", 1), "pyproject.toml")); err != nil || string(b) != appFiles(appToolManifest, true)["pyproject.toml"] {
		t.Fatalf("the install of the app on the target: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(g.tgtHome, "apps", "art_app", "v1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an install folder of the source moved: %v", err)
	}

	// Source: archived, read-only, cloud rows moved.
	_, ws, _ = doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID, nil)
	if ws["archived_at"] == nil || ws["moved_to"].(map[string]any)["name"] != "Studio" {
		t.Fatalf("source not archived: %v", ws)
	}
	code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/jobs/ops%2Fdemo/run", map[string]any{"workspace": g.wsID, "harness": "fake", "prompt_override": "hi"})
	if code != 409 || errCode(body) != "archived" || !strings.Contains(body["error"].(map[string]any)["message"].(string), "Studio") {
		t.Fatalf("archived launch: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", g.srcBase+"/v1/workspaces/"+g.wsID, map[string]any{"name": "x"})
	if code != 409 || errCode(body) != "archived" {
		t.Fatalf("archived patch: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "Studio"}); code != 409 || errCode(body) != "archived" {
		t.Fatalf("second move: %d %v", code, body)
	}
	if len(g.cloud.calls) != 1 || g.cloud.calls[0].DeviceID != "dev_tgt" {
		t.Fatalf("cloud calls: %v", g.cloud.calls)
	}
	if n := g.count(t, g.srcSt, `SELECT COUNT(*) FROM event_log WHERE topic = 'workspace.move'`); n < 4 {
		t.Fatalf("workspace.move events: %d", n)
	}
	// Source: the move held the apps before the pack, retired them after the archive, and ended the hold.
	if got, want := g.apps.notes(), []string{"hold", "retire", "release"}; !slices.Equal(got, want) {
		t.Fatalf("the steps of the move on the apps: %v, want %v", got, want)
	}
	if appStopped(t, g.srcSt) != 1 {
		t.Fatal("the app of the source is not stopped after the move")
	}
	if n := g.count(t, g.srcSt, `SELECT COUNT(*) FROM apps WHERE artifact_id = 'art_app'`); n != 1 {
		t.Fatalf("the app row left the source: %d rows", n)
	}
}

func TestWorkspaceMoveFailedRestore(t *testing.T) {
	g := newMoveRig(t, true)
	mv := g.move(t)
	if mv["phase"] != moves.PhaseFailed || mv["restored"] != false || mv["error"] == "" {
		t.Fatalf("move: %v", mv)
	}
	_, ws, _ := doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID, nil)
	if ws["archived_at"] != nil || ws["move_id"] != mv["id"] {
		t.Fatalf("source archived after a failed restore, or no move id: %v", ws)
	}
	if code, run, _ := doJSON(t, "POST", g.srcBase+"/v1/jobs/ops%2Fdemo/run", map[string]any{"workspace": g.wsID, "harness": "fake", "prompt_override": "hi"}); code != 201 {
		t.Fatalf("source launch: %d %v", code, run)
	}
	if code, _, _ := doJSON(t, "GET", g.tgtBase+"/v1/workspaces/"+g.wsID, nil); code != 404 {
		t.Fatalf("target kept the workspace: %d", code)
	}
	if ents, _ := os.ReadDir(g.tgtRoot); len(ents) != 0 {
		t.Fatalf("target kept files: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(g.tgtHome, "logs", "runs", g.runID+".log")); !os.IsNotExist(err) {
		t.Fatalf("target kept the run log: %v", err)
	}
	if g.tgtSecrets.Has("token@" + g.wsID) {
		t.Fatal("target kept the connector secret")
	}
	for _, tbl := range []string{"runs", "inbox_items", "job_index", "apps"} {
		if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM `+tbl+` WHERE workspace_id = ?`, g.wsID); n != 0 {
			t.Fatalf("target kept %s rows: %d", tbl, n)
		}
	}
	if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM app_activity`); n != 0 {
		t.Fatalf("target kept activity rows of the app: %d", n)
	}
	if _, err := os.Stat(filepath.Join(g.tgtHome, "apps", "art_app")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target kept the data of the app: %v", err)
	}
	if len(g.cloud.calls) != 0 {
		t.Fatalf("cloud called: %v", g.cloud.calls)
	}
	// The move held the apps, and ended the hold when the restore failed: the apps of the source are as they were.
	if got, want := g.apps.notes(), []string{"hold", "release"}; !slices.Equal(got, want) {
		t.Fatalf("the steps of the move on the apps: %v, want %v", got, want)
	}
	if appStopped(t, g.srcSt) != 0 {
		t.Fatal("the app of the source is stopped after a failed restore")
	}
}

// TestWorkspaceMoveAppNameClash: the name of an app is unique on a machine.
// An app of the workspace that has the name of an app of the target refuses
// the restore with 409, and the move fails on the source.
func TestWorkspaceMoveAppNameClash(t *testing.T) {
	g := newMoveRig(t, false)
	now := time.Now().UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_here', 'ws_here', 'assistant', 'designs', 'Designs', 'app', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES ('art_here', 'ws_here', 'designs', 1, 1, '{}', '` + now + `', '` + now + `')`,
	} {
		if _, err := g.tgtSt.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	mv := g.move(t)
	if mv["phase"] != moves.PhaseFailed || mv["restored"] != false {
		t.Fatalf("move: %v", mv)
	}
	if msg, _ := mv["error"].(string); !strings.Contains(msg, "an app with this name is on this machine: designs") {
		t.Fatalf("the error of the move does not name the app: %q", msg)
	}
	if g.peerStatus != http.StatusConflict {
		t.Fatalf("the target answered %d, want 409", g.peerStatus)
	}
	// The target keeps the app that was there, and nothing of the workspace that it refused.
	for tbl, want := range map[string]int{"apps": 1, "artifacts": 1, "app_activity": 0} {
		if n := g.count(t, g.tgtSt, `SELECT COUNT(*) FROM `+tbl); n != want {
			t.Fatalf("the target holds %d rows of %s, want %d", n, tbl, want)
		}
	}
	if ents, _ := os.ReadDir(g.tgtRoot); len(ents) != 0 {
		t.Fatalf("target kept files: %v", ents)
	}
	if _, err := os.Stat(filepath.Join(g.tgtHome, "apps", "art_app")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target kept the data of the app: %v", err)
	}
	_, ws, _ := doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID, nil)
	if ws["archived_at"] != nil || appStopped(t, g.srcSt) != 0 {
		t.Fatalf("the source changed: %v", ws)
	}
	if got, want := g.apps.notes(), []string{"hold", "release"}; !slices.Equal(got, want) {
		t.Fatalf("the steps of the move on the apps: %v, want %v", got, want)
	}
}

func TestWorkspaceMoveCloudRetry(t *testing.T) {
	g := newMoveRig(t, false)
	g.cloud.fail = true
	mv := g.move(t)
	if mv["phase"] != moves.PhaseFailed || mv["restored"] != true {
		t.Fatalf("move: %v", mv)
	}
	_, ws, _ := doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID, nil)
	if ws["archived_at"] == nil || ws["move_id"] != mv["id"] {
		t.Fatalf("source not archived after a restore, or no move id: %v", ws)
	}
	g.cloud.mu.Lock()
	g.cloud.fail = false
	g.cloud.mu.Unlock()
	again := g.move(t)
	if again["phase"] != moves.PhaseDone || again["id"] != mv["id"] {
		t.Fatalf("retry: %v (first %v)", again, mv)
	}
	if len(g.cloud.calls) != 2 {
		t.Fatalf("cloud calls: %d", len(g.cloud.calls))
	}
	// The retry skips the send: the apps of the source were retired by the first run.
	if got, want := g.apps.notes(), []string{"hold", "retire", "release"}; !slices.Equal(got, want) {
		t.Fatalf("the steps of the moves on the apps: %v, want %v", got, want)
	}
	if appStopped(t, g.srcSt) != 1 {
		t.Fatal("the app of the source is not stopped after the move")
	}
}

type fakeMoveCloud struct {
	mu    sync.Mutex
	calls []cloudlink.WorkspaceMoveRequest
	fail  bool
}

func (c *fakeMoveCloud) MoveWorkspace(_ context.Context, wsID string, req cloudlink.WorkspaceMoveRequest) (*cloudlink.WorkspaceMoveResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, req)
	if c.fail {
		return nil, errors.New("cloud down")
	}
	return &cloudlink.WorkspaceMoveResult{WorkspaceID: wsID, DeviceID: req.DeviceID, Index: 1}, nil
}

// peerTransport serves a request with the handler of another server, as
// the relay does: the actor is the sending machine. status, when set, gets
// the status code of the last answer.
type peerTransport struct {
	h      http.Handler
	status *int
}

func (p peerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	actor := tools.Actor{Kind: tools.ActorMobile, Name: "machine:src", Scopes: []string{"full"}}
	p.h.ServeHTTP(rec, r.WithContext(tools.WithActor(r.Context(), actor)))
	if p.status != nil {
		*p.status = rec.Code
	}
	return rec.Result(), nil
}

// moveApps is the app service of the source of a move. It holds the app
// service of the source and writes down each step of a move, in order.
type moveApps struct {
	svc   *apps.Service
	mu    sync.Mutex
	calls []string
}

func (a *moveApps) Hold(ctx context.Context, wsID string) (func(), error) {
	a.note("hold")
	end, err := a.svc.Hold(ctx, wsID)
	return func() {
		a.note("release")
		if end != nil {
			end()
		}
	}, err
}

func (a *moveApps) Retire(ctx context.Context, wsID string) error {
	a.note("retire")
	return a.svc.Retire(ctx, wsID)
}

func (a *moveApps) note(step string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, step)
}

// notes gives the steps of the moves so far, in order.
func (a *moveApps) notes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

type moveRig struct {
	srcBase, tgtBase string
	srcSt, tgtSt     *store.Store
	tgtHome, tgtRoot string
	tgtSecrets       secrets.Dir
	cloud            *fakeMoveCloud
	apps             *moveApps     // the apps of the source, as a move sees them
	tgtApps          *apps.Service // the apps of the target
	peerStatus       int           // the status of the last answer of the target to the source
	wsID, wsDir      string
	runID            string
}

// newMoveRig starts a source and a target server. The source has a
// workspace with a job, a memory file, a finished run, an inbox item, a
// referenced secret, a workspace connector secret, and an app with its data.
func newMoveRig(t *testing.T, failRestore bool) *moveRig {
	t.Helper()
	g := &moveRig{cloud: &fakeMoveCloud{}}
	src, srcBase := startTestServerSeeded(t, api.Options{}, func(st *store.Store) {
		g.srcSt = st
		now := time.Now().UTC().Format(time.RFC3339)
		if _, err := st.DB().Exec(`INSERT INTO machines (id, name, device_id, is_self, created_at, updated_at) VALUES ('mch_tgt', 'Studio', 'dev_tgt', 0, ?, ?)`, now, now); err != nil {
			t.Fatal(err)
		}
	})
	g.srcBase = srcBase

	g.tgtHome = t.TempDir()
	g.tgtRoot = filepath.Join(g.tgtHome, "workspaces")
	g.tgtSecrets = secrets.Dir(filepath.Join(g.tgtHome, "secrets"))
	tst, err := storetest.OpenPath(filepath.Join(g.tgtHome, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tst.Close() })
	g.tgtSt = tst
	// A stand-in for uv answers the install of the app on the target.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "uv"), []byte(appUV), 0o755); err != nil { //nolint:gosec // the stand-in must run
		t.Fatal(err)
	}
	uv := apps.NewUV(bin, home.UVCacheDir(), home.UVPythonDir())
	tgt := api.New(tst, api.Options{WorkspacesRoot: g.tgtRoot, LookupLatest: func() (string, string, string, error) { return api.Version, "", "", nil }})
	// As in the daemon, the target has the apps of a workspace that arrives. Its artifact bytes are in its home, where the move writes them.
	tgtArt := artifacts.NewService(tst, artifacts.NewBlobs(filepath.Join(g.tgtHome, "artifacts", "blobs", "sha256"), 1<<20), nil, nil, artifacts.Config{})
	g.tgtApps = apps.New(tst, apps.Toolchains{UV: uv}, tgtArt, apps.Options{})
	tgtArt.WithApps(g.tgtApps)
	tgt.BindArtifacts(tgtArt)
	tgt.BindApps(g.tgtApps)
	tgt.SetMoves(moves.Options{Home: g.tgtHome, Secrets: g.tgtSecrets, FailRestore: failRestore})
	addr, err := tgt.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, tgt)
	g.tgtBase = "http://" + addr

	// As in the daemon, the source has the apps of its workspace. The service has no supervisor here.
	srcApps := apps.New(g.srcSt, apps.Toolchains{UV: uv}, src.ArtifactService(), apps.Options{})
	src.ArtifactService().WithApps(srcApps)
	src.BindApps(srcApps)
	g.apps = &moveApps{svc: srcApps}
	src.SetMoves(moves.Options{
		Dial: func(context.Context, string) (http.RoundTripper, error) {
			return peerTransport{h: tgt.Root(), status: &g.peerStatus}, nil
		},
		Cloud: g.cloud,
		Apps:  g.apps,
	})

	g.wsDir, err = filepath.EvalSymlinks(t.TempDir()) // the registry keeps the real path
	if err != nil {
		t.Fatal(err)
	}
	writeJobFile(t, g.wsDir, "ops/demo")
	job := "---\nharness: fake\nenv:\n  API_KEY: secret:api_key\n---\n\nRead " + g.wsDir + "/notes.txt\n"
	if err := os.WriteFile(filepath.Join(g.wsDir, "agents", "ops", "demo", "JOB.md"), []byte(job), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.wsDir, "agents", "ops", "demo", "MEMORY.md"), []byte("## Context\n\nmoved memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.wsID = addWorkspace(t, srcBase, g.wsDir, "move-ws")
	if err := secrets.Set("api_key", "fake-source-key"); err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set("token@"+g.wsID, "fake-connector-token"); err != nil {
		t.Fatal(err)
	}
	if err := g.tgtSecrets.Set("api_key", "fake-target-key"); err != nil {
		t.Fatal(err)
	}

	code, run, _ := doJSON(t, "POST", srcBase+"/v1/jobs/ops%2Fdemo/run", map[string]any{"workspace": g.wsID, "harness": "fake", "prompt_override": "hi"})
	if code != 201 || run["status"] != "complete" {
		t.Fatalf("source run: %d %v", code, run)
	}
	g.runID, _ = run["id"].(string)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := g.srcSt.DB().Exec(`INSERT INTO inbox_items (id, kind, title, workspace_id, run_id, created_at, updated_at) VALUES ('inb_move', 'alert', 'Moved item', ?, ?, ?, ?)`, g.wsID, g.runID, now, now); err != nil {
		t.Fatal(err)
	}
	g.seedBundle(t, now)
	g.seedApp(t, now)
	return g
}

// bundleBlobs are the two files of the bundle that the source holds.
var bundleBlobs = map[string]string{"index.html": "<script src=app.js></script>", "app.js": "console.log(1)"} //nolint:gochecknoglobals // test data

// movedAppData is the content of the database of the app in the data folder of the source.
const movedAppData = "the data of the app on the source"

func bundleSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// putBlob writes content to the artifact store of the source and gives its sha256.
func putBlob(t *testing.T, content string) string {
	t.Helper()
	sha := bundleSHA(content)
	blob := filepath.Join(home.ArtifactBlobsDir(), sha[:2], sha)
	if err := os.MkdirAll(filepath.Dir(blob), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return sha
}

// seedBundle gives the source an artifact with two files in one version.
func (g *moveRig) seedBundle(t *testing.T, now string) {
	t.Helper()
	db := g.srcSt.DB()
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_move', '` + g.wsID + `', 'assistant', 'page', 'Page', 'html', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, created_at, entry, updated_at) VALUES ('art_move', 1, 40, 'user', '` + now + `', 'index.html', '` + now + `')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range bundleBlobs {
		if _, err := db.Exec(`INSERT INTO artifact_files (artifact_id, n, path, sha256, size_bytes, mime) VALUES ('art_move', 1, ?, ?, ?, 'text/plain')`, p, putBlob(t, content), len(content)); err != nil {
			t.Fatal(err)
		}
	}
}

// seedApp gives the source an app of the workspace: an artifact of kind app
// with a tool and one version, its apps row with its install made, one
// activity row, and a file in its data folder. The install folder of the
// source stays there: the target makes the install again.
func (g *moveRig) seedApp(t *testing.T, now string) {
	t.Helper()
	db := g.srcSt.DB()
	for _, q := range []string{
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_app', '` + g.wsID + `', 'assistant', 'designs', 'Designs', 'app', 1, '` + now + `', '` + now + `')`,
		`INSERT INTO artifact_versions (artifact_id, n, size_bytes, origin_kind, created_at, entry, updated_at) VALUES ('art_app', 1, 100, 'user', '` + now + `', 'web/index.html', '` + now + `')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, installed_version, installed_rev, install_error, stopped, manifest_json, created_at, updated_at)
		 VALUES ('art_app', '` + g.wsID + `', 'designs', 1, 1, 1, 1, '', 0, '` + appToolManifest + `', '` + now + `', '` + now + `')`,
		`INSERT INTO app_activity (id, artifact_id, kind, actor, text, at) VALUES ('act_move', 'art_app', 'opened', 'owner', 'Opened the app', '` + now + `')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range appFiles(appToolManifest, true) {
		if _, err := db.Exec(`INSERT INTO artifact_files (artifact_id, n, path, sha256, size_bytes, mime) VALUES ('art_app', 1, ?, ?, ?, 'text/plain')`, p, putBlob(t, content), len(content)); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(home.AppDataDir("art_app"), "app.db")
	if err := os.MkdirAll(filepath.Dir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(data, []byte(movedAppData), 0o600); err != nil {
		t.Fatal(err)
	}
}

// appStopped reads the stop column of the app of the workspace in a store.
func appStopped(t *testing.T, st *store.Store) int {
	t.Helper()
	var stopped int
	if err := st.DB().QueryRow(`SELECT stopped FROM apps WHERE artifact_id = 'art_app'`).Scan(&stopped); err != nil {
		t.Fatal(err)
	}
	return stopped
}

// move starts a move and waits for its last phase.
func (g *moveRig) move(t *testing.T) map[string]any {
	t.Helper()
	code, mv, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "Studio"})
	if code != 202 {
		t.Fatalf("move: %d %v", code, mv)
	}
	id, _ := mv["id"].(string)
	var got map[string]any
	waittest.Until(t, "move "+id+" to finish", func() bool {
		_, got, _ = doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID+"/moves/"+id, nil)
		p := got["phase"]
		return p == moves.PhaseDone || p == moves.PhaseFailed
	})
	return got
}

func (g *moveRig) count(t *testing.T, st *store.Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestMoveCopiesSkills: a move with copy_skills writes each named global
// skill of the source below the skills folder of the target home. A skill
// that the target has stays as it is. A name that is not a global skill of
// the source is a validation error.
func TestMoveCopiesSkills(t *testing.T) {
	g := newMoveRig(t, false)
	srcSkills := filepath.Join(home.Base(), "skills")
	for name, text := range map[string]string{"acme-copy": "the copy\n", "acme-kept": "the source text\n"} {
		if err := os.MkdirAll(filepath.Join(srcSkills, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcSkills, name, "SKILL.md"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The target has its own copy of the second skill, with other text.
	kept := filepath.Join(g.tgtHome, "skills", "acme-kept")
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "SKILL.md"), []byte("the target text\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "Studio", "copy_skills": []string{"nope"}}); code != 400 ||
		!strings.Contains(body["error"].(map[string]any)["message"].(string), "nope") {
		t.Fatalf("unknown skill: %d %v", code, body)
	}
	code, mv, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move?confirm=true", map[string]any{"machine": "Studio", "copy_skills": []string{"acme-copy", "acme-kept"}})
	if code != http.StatusAccepted {
		t.Fatalf("move: %d %v", code, mv)
	}
	id, _ := mv["id"].(string)
	waittest.Until(t, "move "+id+" to finish", func() bool {
		_, mv, _ = doJSON(t, "GET", g.srcBase+"/v1/workspaces/"+g.wsID+"/moves/"+id, nil)
		p := mv["phase"]
		return p == moves.PhaseDone || p == moves.PhaseFailed
	})
	if mv["phase"] != moves.PhaseDone {
		t.Fatalf("move: %v", mv)
	}
	if b, err := os.ReadFile(filepath.Join(g.tgtHome, "skills", "acme-copy", "SKILL.md")); err != nil || string(b) != "the copy\n" {
		t.Fatalf("the copied skill on the target: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(kept, "SKILL.md")); err != nil || string(b) != "the target text\n" {
		t.Fatalf("the kept skill on the target: %q %v", b, err)
	}
	var text string
	if err := g.srcSt.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic = 'workspace.move' AND attrs_json LIKE '%"phase":"restore"%'`).Scan(&text); err != nil ||
		!strings.Contains(text, "1 skills added, 1 skills kept.") {
		t.Fatalf("restore message: %v %s", err, text)
	}
}

// TestWorkspaceMoveCheckAndFix: the check reads what the runs of the source
// workspace used and asks the target. The fix writes each tool that the
// target can get with its source into the tool file of the workspace. Then
// the check lists that tool, and only the other gaps stay.
func TestWorkspaceMoveCheckAndFix(t *testing.T) {
	g := newMoveRig(t, false)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := g.srcSt.DB().Exec(`INSERT INTO run_resources (run_id, part, kind, name, given, calls, how, exact, coverage, first_at, detail_json) VALUES
		(?, 'transcript', 'tool', 'nodex', 0, 2, 'command', 0, 'local', ?, '{"commands":[{"name":"nodex","count":2}],"manager":"npm","package":"nodex","version":"1.2.3"}'),
		(?, 'transcript', 'skill', 'axiom', 0, 1, 'skill_read', 0, '', ?, '{"ref":"global/axiom","scope":"global","path":"/h/skills/axiom","hash":"h-axiom"}')`,
		g.runID, now, g.runID, now); err != nil {
		t.Fatal(err)
	}
	// The rows are what a pump stored. The used set of the run is final, so
	// the usage read does not fold the run again from its transcript.
	if _, err := g.srcSt.DB().Exec(`UPDATE runs SET resources_at = ? WHERE id = ?`, now, g.runID); err != nil {
		t.Fatal(err)
	}
	check := func(query string, body map[string]any) (int, map[string]any, http.Header) {
		return doJSON(t, "POST", g.srcBase+"/v1/workspaces/"+g.wsID+"/move-check"+query, body)
	}
	if code, body, _ := check("", map[string]any{}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("no machine: %d %v, want 400 validation", code, body)
	}
	if code, body, _ := check("", map[string]any{"machine": "Studio", "since": "abc"}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad since: %d %v, want 400 validation", code, body)
	}
	if code, body, _ := check("", map[string]any{"machine": "Nope"}); code != 404 {
		t.Fatalf("unknown machine: %d %v, want 404", code, body)
	}
	if code, body, _ := doJSON(t, "POST", g.srcBase+"/v1/workspaces/ws_missing/move-check", map[string]any{"machine": "Studio"}); code != 404 {
		t.Fatalf("unknown workspace: %d %v, want 404", code, body)
	}

	// The target can get nodex from its source and does not have the skill.
	code, first, _ := check("?since=7d", map[string]any{"machine": "Studio"})
	if code != http.StatusOK || first["state"] != "fix" || first["machine"] != "Studio" || first["fix"] != float64(2) || first["notes"] != float64(0) {
		t.Fatalf("check: %d %v", code, first)
	}
	items, _ := first["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items: %v", first)
	}
	tool, _ := items[0].(map[string]any)
	skill, _ := items[1].(map[string]any)
	if tool["kind"] != "tool" || tool["name"] != "nodex" || tool["state"] != "has_source" || tool["action"] != "get" || tool["source"] != "npm:nodex" {
		t.Fatalf("the tool item: %v", tool)
	}
	if skill["kind"] != "skill" || skill["name"] != "axiom" || skill["state"] != "missing" || skill["action"] != "copy" {
		t.Fatalf("the skill item: %v", skill)
	}

	fix := g.srcBase + "/v1/workspaces/" + g.wsID + "/move-fix"
	if code, body, _ := doJSON(t, "POST", fix, map[string]any{"machine": "Studio", "tools": []string{"nodex"}}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("confirm gate: %d %v, want 400 validation", code, body)
	}
	if code, body, _ := doJSON(t, "POST", fix+"?confirm=true", map[string]any{"tools": []string{"nodex"}}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("no machine: %d %v, want 400 validation", code, body)
	}
	code, fixed, _ := doJSON(t, "POST", fix+"?confirm=true", map[string]any{"machine": "Studio", "tools": []string{"nodex"}})
	if code != http.StatusOK {
		t.Fatalf("fix: %d %v", code, fixed)
	}
	if tools, _ := fixed["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "nodex" ||
		tools[0].(map[string]any)["source"] != "npm:nodex" {
		t.Fatalf("fixed: %v", fixed)
	}
	raw, err := os.ReadFile(filepath.Join(g.wsDir, ".toolbed.yaml"))
	if err != nil || !strings.Contains(string(raw), "from: npm:nodex") {
		t.Fatalf("the tool file of the workspace: %s %v", raw, err)
	}

	// The tool file of the workspace has the tool: the target gets it with
	// the move. Only the skill is a gap now.
	code, second, _ := check("", map[string]any{"machine": "Studio"})
	if code != http.StatusOK || second["state"] != "fix" || second["fix"] != float64(1) {
		t.Fatalf("check after the fix: %d %v", code, second)
	}
	if items, _ = second["items"].([]any); len(items) != 2 {
		t.Fatalf("items after the fix: %v", second)
	}
	if tool, _ = items[0].(map[string]any); tool["action"] != "none" || tool["detail"] != "listed" {
		t.Fatalf("the listed tool: %v", tool)
	}
	// A fix that names no tool that the target can get is a conflict.
	if code, body, _ := doJSON(t, "POST", fix+"?confirm=true", map[string]any{"machine": "Studio", "tools": []string{"nodex", "axiom"}}); code != 409 || errCode(body) != "conflict" {
		t.Fatalf("nothing to fix: %d %v, want 409 conflict", code, body)
	}
}
