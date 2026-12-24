package apps

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestSaveAppInstalls(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	if v.N != 1 || v.Rev != 1 {
		t.Fatalf("version %d rev %d, want 1 and 1", v.N, v.Rev)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || app.Name != "designs" || app.Workspace != "ws1" || app.Version != 1 || app.Rev != 1 || app.InstalledVersion != 1 ||
		app.InstalledRev != 1 || app.InstallError != "" || app.Revision != 2 || app.Manifest.Title != "Designs" || !app.Manifest.HasCode() {
		t.Fatalf("app %+v, err %v", app, err)
	}
	final := home.AppVersionDir(v.ArtifactID, 1)
	if got := filesUnder(t, final); !slices.Equal(got, wantDesigns()) {
		t.Fatalf("v1 holds %v, want %v", got, wantDesigns())
	}
	if fi, err := os.Stat(home.AppDataDir(v.ArtifactID)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data folder: %v %v", err, fi)
	}
	calls := s.bun.calls(t)
	staging := realPath(t, home.AppStagingRoot())
	if len(calls) != 2 || !strings.HasPrefix(calls[0].dir, staging+string(os.PathSeparator)) || calls[1].dir != realPath(t, final) {
		t.Fatalf("two installs, the first in a staging folder and the second in v1: %+v", calls)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("staging folders stay: %v", got)
	}
	if got := folderNames(t, home.AppDir(v.ArtifactID)); !slices.Equal(got, []string{"data", "v1"}) {
		t.Fatalf("the app folder holds %v, want [data v1]", got)
	}
	if got := fileOf(t, filepath.Join(final, "src", "cli.ts")); got != designsFiles()["src/cli.ts"] {
		t.Fatalf("a file in a sub-folder changed: %q", got)
	}
}

func TestStageRefusesBadViews(t *testing.T) {
	s := newAppServices(t, false, Options{})
	s.apps.WithCatalog(viewCatalog(t))
	for name, tc := range map[string]struct {
		files map[string]string
		field string
	}{
		"bad view":            {map[string]string{"trebi.json": strings.Replace(carManifest, `"date":"done_on"`, `"date":"cost"`, 1), "web/map.js": ""}, "manifest.views[2].date"},
		"unknown kit element": {withFile(pageFiles(), "index.html", "<t-foo></t-foo>"), "index.html"},
	} {
		_, err := saveApp(s, "ws1", "run-1", "cars", tc.files)
		var inv *artifacts.InvalidError
		if !errors.As(err, &inv) || !slices.Equal(fieldNames(inv.Fields), []string{tc.field}) {
			t.Errorf("%s: %v, want the field %s", name, err, tc.field)
		}
	}
	if _, err := saveApp(s, "ws1", "run-1", "cars", map[string]string{"trebi.json": carManifest, "web/map.js": ""}); err != nil {
		t.Fatalf("the car care app: %v", err)
	}
}

func TestSaveAppInstallFails(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.bun.fail()
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "install" ||
		!strings.HasPrefix(inv.Fields[0].Message, "bun install failed:\n") || !strings.Contains(inv.Fields[0].Message, "failed on purpose") {
		t.Fatalf("a failed install: %v %+v", err, v)
	}
	if list, _, err := s.art.List(ctx, artifacts.ListFilter{Workspace: "ws1"}); err != nil || len(list) != 0 {
		t.Fatalf("a version stayed: %v %v", list, err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 0 {
		t.Fatalf("an apps row stayed: %v %v", list, err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}

	// With Bun well again, the same save passes.
	s.bun.heal()
	if v, err = saveApp(s, "ws1", "run-1", "designs", designsFiles()); err != nil || v.N != 1 {
		t.Fatalf("the save after the failure: %v %+v", err, v)
	}
}

func TestSaveAppNameTaken(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	first, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = saveApp(s, "ws2", "run-2", "designs", designsFiles()); !errors.Is(err, artifacts.ErrAppNameTaken) {
		t.Fatalf("a second app named designs in another workspace: %v", err)
	}
	// The first app is unchanged, and the second artifact does not exist.
	app, err := s.apps.Get(ctx, first.ArtifactID)
	if err != nil || app.Version != 1 || app.Rev != 1 || app.InstalledRev != 1 || app.Workspace != "ws1" {
		t.Fatalf("the first app: %+v %v", app, err)
	}
	if list, _, err := s.art.List(ctx, artifacts.ListFilter{Workspace: "ws2"}); err != nil || len(list) != 0 {
		t.Fatalf("the second artifact stayed: %v %v", list, err)
	}
	// A new save of the same app passes the name check.
	v, err := s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: first.ArtifactID, Files: fileInputs(designsFiles()),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}})
	if err != nil || v.N != 1 || v.Rev != 2 {
		t.Fatalf("a second save of the app: %v %+v", err, v)
	}
	if app, err = s.apps.ByName(ctx, "designs"); err != nil || app.Rev != 2 || app.ArtifactID != first.ArtifactID {
		t.Fatalf("by name: %+v %v", app, err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
}

// TestSaveAppNameTakenInTransaction proves the second guard of the name: two
// new apps with one name pass the stage, and the transaction admits one.
func TestSaveAppNameTakenInTransaction(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	s.bun.hold()
	done := make(chan error, 1)
	go func() { // ends when the save returns; the test reads done
		_, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
		done <- err
	}()
	waittest.Until(t, "the staging install of the first save", func() bool { return len(s.bun.calls(t)) == 1 })
	second, err := saveApp(s, "ws2", "run-2", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	s.bun.release()
	if err := <-done; !errors.Is(err, artifacts.ErrAppNameTaken) {
		t.Fatalf("the save that lands second: %v", err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 1 || list[0].ArtifactID != second.ArtifactID {
		t.Fatalf("apps %v %v", list, err)
	}
	if list, _, err := s.art.List(ctx, artifacts.ListFilter{Workspace: "ws1"}); err != nil || len(list) != 0 {
		t.Fatalf("the artifact that lost the name stayed: %v %v", list, err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
}

func TestSaveAppStaleWhenHeadMoves(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	first, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	// The second save stops in its staging install. The third lands in that time.
	s.bun.hold()
	done := make(chan error, 1)
	go func() { // ends when the save returns; the test reads done
		_, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
		done <- err
	}()
	waittest.Until(t, "the staging install of the second save", func() bool { return len(s.bun.calls(t)) == 3 })
	staged := s.bun.calls(t)[2].dir
	if _, err = saveApp(s, "ws1", "run-1", "designs", withFile(designsFiles(), "web/index.html", "<p>third</p>")); err != nil {
		t.Fatal(err)
	}
	s.bun.release()
	var stale *artifacts.StaleError
	if err := <-done; !errors.As(err, &stale) || stale.Latest != 1 {
		t.Fatalf("the save whose head moved: %v", err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the staging folder of the stale save stays: %v", err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
	app, err := s.apps.Get(ctx, first.ArtifactID)
	if err != nil || app.Rev != 2 || app.InstalledRev != 2 {
		t.Fatalf("the app: %+v %v", app, err)
	}
	if got := fileOf(t, filepath.Join(home.AppVersionDir(first.ArtifactID, 1), "web", "index.html")); got != "<p>third</p>" {
		t.Fatalf("v1 holds %q, want the files of the third save", got)
	}
}

// TestStageCheckRefuses proves the gate of a save: a failed step of the check refuses the save, and nothing of the save stays.
func TestStageCheckRefuses(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	var logs bytes.Buffer
	s.apps.log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	events := func() int {
		var n int
		if err := s.st.DB().QueryRow(`SELECT count(*) FROM event_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := events()
	_, err := saveApp(s, "ws1", "run-1", "designs", withFile(checkFiles(), "tests/FAKE_FAIL", "lint\n"))
	var chk *CheckError
	if !errors.As(err, &chk) {
		t.Fatalf("a save whose lint step fails: %v", err)
	}
	if failed, ok := chk.Report.Failed(); !ok || failed.Step != StepLint || failed.Output != "fake bun: lint failed on purpose" {
		t.Fatalf("the failed step: %+v", failed)
	}
	if list, _, err := s.art.List(ctx, artifacts.ListFilter{Workspace: "ws1"}); err != nil || len(list) != 0 {
		t.Fatalf("a version stayed: %v %v", list, err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 0 {
		t.Fatalf("an apps row stayed: %v %v", list, err)
	}
	// The root of the staging folders stays; it holds no folder, and no app folder is there.
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
	if got := folderNames(t, home.AppsDir()); !slices.Equal(got, []string{filepath.Base(home.AppStagingRoot())}) {
		t.Fatalf("the refused save made a folder: %v", got)
	}
	if after := events(); after != before {
		t.Fatalf("%d new bus events; a refused save writes none", after-before)
	}
	// The check stops at lint. The save ends before its install.
	if got, want := verbs(s.bun.calls(t)), "install install fmt lint"; got != want {
		t.Fatalf("the calls of Bun are %s, want %s", got, want)
	}
	for _, want := range []string{"msg=app.checked", "artifact_id=", "workspace=ws1", "name=designs", "passed=false", "step=lint"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log has no %q: %s", want, logs.String())
		}
	}
	// With the step well again, the same save passes and logs its check.
	if _, err = saveApp(s, "ws1", "run-1", "designs", checkFiles()); err != nil {
		t.Fatalf("the save after the failure: %v", err)
	}
	if text := logs.String(); !strings.Contains(text, "passed=true") || !strings.Contains(text, `step=""`) {
		t.Errorf("the log of the check that passed: %s", text)
	}
	// The app exists now, so its log gets the result of each check.
	list, _, err := s.apps.List(ctx, ListOpts{})
	if err != nil || len(list) != 1 {
		t.Fatalf("the apps: %v %v", list, err)
	}
	if _, err = saveApp(s, "ws1", "run-1", "designs", withFile(checkFiles(), "tests/FAKE_FAIL", "lint\n")); err == nil {
		t.Fatal("a save whose lint step fails passed")
	}
	lines, _, err := s.apps.AppLog().Read(ctx, list[0].ArtifactID, LogQuery{Sources: []string{SourceTrebi}})
	if err != nil || len(lines) != 1 || lines[0].Event != "check.fail" || lines[0].Level != LogError || lines[0].Fields["step"] != string(StepLint) {
		t.Errorf("the check lines: %+v %v", lines, err)
	}
}

// TestStageCheckReuse proves that a save with no changed file reuses the
// passed check, and that a patch of a page file runs the full check again. It
// also proves that runStage gives the sums of the files.
func TestStageCheckReuse(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	var logs bytes.Buffer
	s.apps.log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", checkFiles())
	if err != nil {
		t.Fatal(err)
	}
	origin := artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}
	for _, tc := range []struct {
		page   string
		checks int
	}{{checkFiles()["web/index.html"], 1}, {"<p>About</p>", 2}} {
		if v, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID,
			Files: fileInputs(map[string]string{"web/index.html": tc.page}), Origin: origin}); err != nil {
			t.Fatalf("a patch with the page %q: %v", tc.page, err)
		}
		if got := len(s.bun.calls(t, "test")); got != tc.checks {
			t.Fatalf("%d full checks after a patch with the page %q, want %d", got, tc.page, tc.checks)
		}
	}
	if !strings.Contains(logs.String(), "reused=true") {
		t.Errorf("the log has no reused=true: %s", logs.String())
	}
}

// TestStageCheckEditPath proves that an edit of a file of an app goes through
// the stage and its check.
func TestStageCheckEditPath(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", withFile(checkFiles(), "tests/FAKE_FAIL", "none\n"))
	if err != nil {
		t.Fatal(err)
	}
	e := artifacts.EditOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: 1, Path: "src/cli.ts",
		Edits:  []artifacts.TextEdit{{Old: "export {};", New: "export default {};"}},
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}}
	if v, err = s.art.Edit(ctx, e); err != nil || v.N != 1 || v.Rev != 2 {
		t.Fatalf("an edit that passes the check: %v %+v", err, v)
	}
	// An edit that makes the lint step fail saves nothing.
	e.Path, e.Edits = "tests/FAKE_FAIL", []artifacts.TextEdit{{Old: "none", New: "lint"}}
	var chk *CheckError
	if _, err = s.art.Edit(ctx, e); !errors.As(err, &chk) {
		t.Fatalf("an edit whose check fails: %v", err)
	}
	if failed, ok := chk.Report.Failed(); !ok || failed.Step != StepLint {
		t.Fatalf("the failed step: %+v", failed)
	}
	if got := len(s.bun.calls(t, "fmt")); got != 3 {
		t.Fatalf("%d checks ran, want 3: the first save and each edit", got)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || app.Rev != 2 || app.InstalledRev != 2 {
		t.Fatalf("the app: %+v %v", app, err)
	}
	if got := fileOf(t, filepath.Join(home.AppVersionDir(v.ArtifactID, 1), "src", "cli.ts")); got != "export default {};\n" {
		t.Fatalf("v1 holds %q, want the file of the edit that passed", got)
	}
	if got := fileOf(t, filepath.Join(home.AppVersionDir(v.ArtifactID, 1), "tests", "FAKE_FAIL")); got != "none\n" {
		t.Fatalf("v1 holds %q, want the file before the edit that failed", got)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
}

func TestSaveAppInPlaceReplacesDir(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	if _, err := saveApp(s, "ws1", "run-1", "designs", designsFiles()); err != nil {
		t.Fatal(err)
	}
	v, err := saveApp(s, "ws1", "run-1", "designs", withFile(designsFiles(), "web/index.html", "<p>second</p>"))
	if err != nil || v.N != 1 || v.Rev != 2 {
		t.Fatalf("the second save of one run: %v %+v", err, v)
	}
	id := v.ArtifactID
	if got := fileOf(t, filepath.Join(home.AppVersionDir(id, 1), "web", "index.html")); got != "<p>second</p>" {
		t.Fatalf("v1 holds %q", got)
	}
	if got := filesUnder(t, home.AppVersionDir(id, 1)); len(got) != len(wantDesigns()) {
		t.Fatalf("v1 holds %v files, want %d: an old file stayed", got, len(wantDesigns()))
	}
	if got := folderNames(t, home.AppTrashDir(id)); len(got) != 0 {
		t.Fatalf("the trash holds %v", got)
	}
	if got := folderNames(t, home.AppDir(id)); !slices.Equal(got, []string{"data", "v1"}) {
		t.Fatalf("the app folder holds %v, want [data v1]", got)
	}
	app, err := s.apps.Get(ctx, id)
	if err != nil || app.Version != 1 || app.Rev != 2 || app.InstalledVersion != 1 || app.InstalledRev != 2 {
		t.Fatalf("the app: %+v %v", app, err)
	}
}

func TestSaveAppKeepsNewestTwo(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		v, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &n, Files: fileInputs(designsFiles()),
			Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-next-" + string(rune('0'+n)), OwnerKind: artifacts.OwnerAssistant}})
		if err != nil || v.N != n+1 {
			t.Fatalf("version %d: %v %+v", n+1, err, v)
		}
	}
	if v.N != 3 {
		t.Fatalf("three saves made version %d, want 3", v.N)
	}
	if got := folderNames(t, home.AppDir(v.ArtifactID)); !slices.Equal(got, []string{"data", "v2", "v3"}) {
		t.Fatalf("the app folder holds %v, want [data v2 v3]", got)
	}
	if got := filesUnder(t, home.AppVersionDir(v.ArtifactID, 3)); !slices.Equal(got, wantDesigns()) {
		t.Fatalf("v3 holds %v", got)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || app.Version != 3 || app.InstalledVersion != 3 {
		t.Fatalf("the app: %+v %v", app, err)
	}
}

func TestDeleteAppRemovesFolder(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home.AppVersionDir(v.ArtifactID, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.art.Delete(ctx, v.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home.AppDir(v.ArtifactID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the app folder stays: %v", err)
	}
	if _, err := s.apps.Get(ctx, v.ArtifactID); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("the apps row stays: %v", err)
	}
	var n int
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM apps`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("apps rows %d (err %v), want 0", n, err)
	}
}

func TestReconcileInstallsMissing(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	v1 := home.AppVersionDir(v.ArtifactID, 1)
	if err := os.RemoveAll(v1); err != nil {
		t.Fatal(err)
	}
	// A save that did not end left a staging folder, a crash left the trash, and a deleted artifact left its app folder.
	for _, dir := range []string{home.AppStagingDir("left"), filepath.Join(home.AppTrashDir(v.ArtifactID), "old"), home.AppDataDir("art_orphan")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := filesUnder(t, v1); !slices.Equal(got, wantDesigns()) {
		t.Fatalf("v1 holds %v after the reconcile, want %v", got, wantDesigns())
	}
	calls := s.bun.calls(t)
	if len(calls) != 3 || calls[2].dir != realPath(t, v1) {
		t.Fatalf("the reconcile runs one install in v1: %d calls %+v", len(calls), calls)
	}
	for _, gone := range []string{home.AppStagingDir("left"), filepath.Join(home.AppTrashDir(v.ArtifactID), "old"), home.AppDir("art_orphan")} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s stays: %v", gone, err)
		}
	}
	if got := folderNames(t, home.AppDir(v.ArtifactID)); !slices.Equal(got, []string{"data", "v1"}) {
		t.Fatalf("the app folder holds %v, want [data v1]", got)
	}
	// A second run finds nothing to do.
	if err := s.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if calls := s.bun.calls(t); len(calls) != 3 {
		t.Fatalf("a second reconcile runs Bun: %d calls", len(calls))
	}
	// An install that fails at boot goes on the row.
	s.bun.fail()
	if err := os.RemoveAll(v1); err != nil {
		t.Fatal(err)
	}
	if err := s.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || !strings.HasPrefix(app.InstallError, "bun install failed:") || app.InstalledVersion != 1 {
		t.Fatalf("a failed install at boot: %+v %v", app, err)
	}
	if _, err := os.Stat(v1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a failed install left its folder: %v", err)
	}
	// The next boot tries again.
	s.bun.heal()
	if err := s.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if app, err = s.apps.Get(ctx, v.ArtifactID); err != nil || app.InstallError != "" {
		t.Fatalf("the install after the failure: %+v %v", app, err)
	}
}

// TestServiceAdoptInstalls: a workspace that moved here holds its apps with
// no install. Adopt makes the data folder of each app and installs its saved
// version. The stop of a person stays.
func TestServiceAdoptInstalls(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	designs, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	notes, err := saveApp(s, "ws1", "run-2", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	other, err := saveApp(s, "ws2", "run-3", "pulse", withFile(designsFiles(), "trebi.json", strings.Replace(designsManifest, `"Designs"`, `"Pulse"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	// The rows as a move brings them: no install, and a stop of a person. The folders of the source machine are not here.
	for _, q := range []string{
		`UPDATE apps SET installed_version = 0, installed_rev = 0, install_error = 'bun install failed' WHERE workspace_id = 'ws1'`,
		`UPDATE apps SET stopped = 1 WHERE artifact_id = '` + designs.ArtifactID + `'`,
	} {
		if _, err := s.st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{designs.ArtifactID, notes.ArtifactID} {
		if err := os.RemoveAll(home.AppDir(id)); err != nil {
			t.Fatal(err)
		}
	}
	calls := len(s.bun.calls(t))
	if err := s.apps.Adopt(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	app, err := s.apps.Get(ctx, designs.ArtifactID)
	if err != nil || app.InstalledVersion != 1 || app.InstalledRev != 1 || app.InstallError != "" || !app.Stopped {
		t.Fatalf("the adopted app: %+v %v", app, err)
	}
	if got := filesUnder(t, home.AppVersionDir(designs.ArtifactID, 1)); !slices.Equal(got, wantDesigns()) {
		t.Fatalf("v1 holds %v, want %v", got, wantDesigns())
	}
	if fi, err := os.Stat(home.AppDataDir(designs.ArtifactID)); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the data folder of the adopted app: %v %v", fi, err)
	}
	// A page app has no code: its saved version is its install, and it gets no folder.
	page, err := s.apps.Get(ctx, notes.ArtifactID)
	if err != nil || page.InstalledVersion != 1 || page.InstalledRev != 1 || page.InstallError != "" {
		t.Fatalf("the adopted page: %+v %v", page, err)
	}
	if _, err := os.Stat(home.AppVersionDir(notes.ArtifactID, 1)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a page app got an install folder: %v", err)
	}
	if got := s.bun.calls(t); len(got) != calls+1 || got[calls].dir != realPath(t, home.AppVersionDir(designs.ArtifactID, 1)) {
		t.Fatalf("the adopt runs one install, in v1 of the app with code: %d calls %+v", len(got), got)
	}
	// A second adopt finds nothing to do, and an app of another workspace stays as it was.
	if err := s.apps.Adopt(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	if got := s.bun.calls(t); len(got) != calls+1 {
		t.Fatalf("a second adopt runs Bun: %d calls", len(got))
	}
	if app, err := s.apps.Get(ctx, other.ArtifactID); err != nil || app.InstalledVersion != 1 || app.InstalledRev != 1 {
		t.Fatalf("the app of another workspace: %+v %v", app, err)
	}
	if err := s.apps.Adopt(ctx, "ws_none"); err != nil {
		t.Fatalf("the adopt of a workspace with no app: %v", err)
	}
}

// TestSetStopped proves that a stop of a service stays on the row: a new save keeps it.
func TestSetStopped(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || before.Stopped {
		t.Fatalf("a new app: stopped %v (err %v)", before.Stopped, err)
	}
	if err := s.apps.SetStopped(ctx, v.ArtifactID, true); err != nil {
		t.Fatal(err)
	}
	after, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || !after.Stopped || after.Revision != before.Revision+1 {
		t.Fatalf("a stopped app: %+v %v", after, err)
	}
	if v, err = saveApp(s, "ws1", "run-1", "designs", designsFiles()); err != nil || v.N != 1 || v.Rev != 2 {
		t.Fatalf("a new revision: %v %+v", err, v)
	}
	if app, err := s.apps.Get(ctx, v.ArtifactID); err != nil || !app.Stopped {
		t.Fatalf("a new version clears the stop: stopped %v (err %v)", app.Stopped, err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 1 || !list[0].Stopped {
		t.Fatalf("the list: %+v %v", list, err)
	}
	if err := s.apps.SetStopped(ctx, v.ArtifactID, false); err != nil {
		t.Fatal(err)
	}
	if app, err := s.apps.Get(ctx, v.ArtifactID); err != nil || app.Stopped {
		t.Fatalf("a start: stopped %v (err %v)", app.Stopped, err)
	}
	if err := s.apps.SetStopped(ctx, "art_none", true); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an app that is not there: %v, want ErrNotFound", err)
	}
}

// designsFiles is the Designs bundle of the brief.
func designsFiles() map[string]string {
	return map[string]string{
		"trebi.json":     designsManifest,
		"web/index.html": "<!doctype html><title>Designs</title><h1>Designs</h1>",
		"package.json":   "{}\n",
		"bun.lock":       `{"packages":{}}`,
		"src/cli.ts":     "export {};\n",
		"skill/SKILL.md": "---\nname: designs\ndescription: Make, check and build a furniture design.\n---\n\nUse the designs tool.\n",
	}
}

// TestStageRefusesMissingDetails proves that an endpoint with gaps refuses the save before the install, and that the version before stays.
func TestStageRefusesMissingDetails(t *testing.T) {
	s := newAppServices(t, true, Options{})
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	installs := len(s.bun.calls(t))
	_, err = saveApp(s, "ws1", "run-1", "designs", gapFiles(t))
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || !slices.Equal(fieldNames(inv.Fields), []string{"tool.designs.input", "tool.designs.output"}) {
		t.Fatalf("a save with gaps: %v", err)
	}
	if n := len(s.bun.calls(t)); n != installs {
		t.Errorf("Bun ran %d times", n-installs)
	}
	if a, err := s.art.Get(context.Background(), v.ArtifactID); err != nil || a.LatestVersion != 1 {
		t.Errorf("the newest version: %+v %v", a, err)
	}
}

// pageFiles is the bundle of a page app: a page with an app description and no code.
func pageFiles() map[string]string {
	return map[string]string{"trebi.json": pageManifest, "index.html": "<!doctype html><title>Notes</title><h1>Notes</h1>"}
}

// appServices is an artifacts service with the app hooks, on one store.
type appServices struct {
	st   *store.Store
	bun  *fakeBun
	apps *Service
	art  *artifacts.Service
}

// withChecker gives the app service a checker on its fake Bun. The checker has no prober, so its health step is skip.
func (s *appServices) withChecker() {
	s.apps.WithChecker(NewChecker(s.bun.bun(), nil, CheckOptions{}))
}

// saveApp saves files as the app name of a workspace, as the run runID.
func saveApp(s *appServices, ws, runID, name string, files map[string]string) (artifacts.Version, error) {
	return s.art.Put(context.Background(), artifacts.PutOpts{Workspace: ws, Name: name,
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: runID, OwnerKind: artifacts.OwnerAssistant}, Files: fileInputs(files)})
}

// fileInputs turns a file map into the files of a save.
func fileInputs(files map[string]string) []artifacts.FileInput {
	out := make([]artifacts.FileInput, 0, len(files))
	for p, body := range files {
		out = append(out, artifacts.FileInput{Path: p, Data: []byte(body)})
	}
	return out
}

// withFile is a copy of files with one file replaced.
func withFile(files map[string]string, p, body string) map[string]string {
	out := maps.Clone(files)
	out[p] = body
	return out
}

// withoutFile is a copy of files without one file.
func withoutFile(files map[string]string, p string) map[string]string {
	out := maps.Clone(files)
	delete(out, p)
	return out
}

// folderNames lists the names of the entries of a folder, in order. A folder that is not there gives an empty list.
func folderNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	slices.Sort(out)
	return out
}

// filesUnder lists the paths of the files under dir, relative to it.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// fileOf reads one file of a bundle folder on disk.
func fileOf(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// wantDesigns is the list of the paths of the Designs bundle.
func wantDesigns() []string {
	out := slices.Sorted(maps.Keys(designsFiles()))
	return out
}

func TestServiceSetDesign(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }

	d, err := s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Color: str("teal")}, artifacts.OriginUser)
	if err != nil || d.Color != "teal" || d.Source.Color != "person" || d.Revision != 1 {
		t.Fatalf("set: %+v, err %v", d, err)
	}
	d, err = s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Icon: str("leaf"), Revision: 1}, artifacts.OriginUser)
	if err != nil || d.Color != "teal" || d.Icon != "leaf" || d.Revision != 2 {
		t.Fatalf("second set: %+v, err %v", d, err)
	}
	view, err := s.apps.View(ctx, v.ArtifactID)
	if err != nil || view.Design.Source.Color != "person" || view.Design.Revision != 2 {
		t.Fatalf("view: %+v, err %v", view.Design, err)
	}
	var events int
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM event_log WHERE topic='app.design_changed' AND entity_id=?`, v.ArtifactID).Scan(&events); err != nil || events != 2 {
		t.Fatalf("events %d, err %v", events, err)
	}
	if _, err := s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Color: str("red"), Revision: 1}, artifacts.OriginUser); !errors.Is(err, artifacts.ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	for _, c := range []struct {
		field string
		patch DesignPatch
	}{
		{"icon", DesignPatch{Icon: str("no-such-icon")}},
		{"icon", DesignPatch{Icon: str("file:web/icon.svg")}},
		{"color", DesignPatch{Color: str("#ffff00")}},
		{"short_name", DesignPatch{ShortName: str("a name that is too long")}},
	} {
		var inv *artifacts.InvalidError
		if _, err := s.apps.SetDesign(ctx, v.ArtifactID, c.patch, artifacts.OriginUser); !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != c.field {
			t.Errorf("%s: %v", c.field, err)
		}
	}
	d, err = s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Color: str("")}, artifacts.OriginUser)
	if err != nil || d.Source.Color != "default" || d.Icon != "leaf" {
		t.Fatalf("clear: %+v, err %v", d, err)
	}
	if _, err := s.apps.SetDesign(ctx, "art_none", DesignPatch{}, artifacts.OriginUser); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("no app: %v", err)
	}
}

func TestServiceDesignSurvivesSave(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	leaf := "leaf"
	if _, err := s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Icon: &leaf}, artifacts.OriginUser); err != nil {
		t.Fatal(err)
	}
	next := withFile(pageFiles(), "trebi.json", strings.Replace(pageManifest, "{", `{"design":{"icon":"sprout"},`, 1))
	if _, err := saveApp(s, "ws1", "run-1", "notes", next); err != nil {
		t.Fatal(err)
	}
	view, err := s.apps.View(ctx, v.ArtifactID)
	if err != nil || view.Design.Icon != "leaf" || view.Design.Source.Icon != "person" {
		t.Fatalf("after the save: %+v, err %v", view.Design, err)
	}
	d, err := s.apps.ResetDesign(ctx, v.ArtifactID, artifacts.OriginUser)
	if err != nil || d.Icon != "sprout" || d.Source.Icon != "app" || d.Revision != 0 {
		t.Fatalf("after the reset: %+v, err %v", d, err)
	}

	// A stored look that the kit does not know keeps the app readable.
	if _, err := s.st.DB().Exec(`UPDATE apps SET manifest_json=json_set(manifest_json, '$.design', json('{"icon":"gone","color":"gone"}'))`); err != nil {
		t.Fatal(err)
	}
	list, _, err := s.apps.Views(ctx, ListOpts{})
	if err != nil || len(list) != 1 || list[0].Design.Source.Icon != "default" || list[0].Design.Source.Color != "default" {
		t.Fatalf("a stored row with an unknown icon: %+v, err %v", list, err)
	}
}

// gapFiles is designsFiles with a tool that does not say what it takes and gives back.
func gapFiles(t *testing.T) map[string]string {
	t.Helper()
	return withFile(designsFiles(), "trebi.json", withManifest(t, designsManifest, func(m map[string]any) {
		tool := m["tools"].([]any)[0].(map[string]any)
		delete(tool, "input")
		delete(tool, "output")
	}))
}

// newAppServices makes the services in a Trebi home of this test. With bun,
// the fake Bun answers each install. Without it, no Bun is on the machine.
func newAppServices(t *testing.T, withBun bool, opts Options) *appServices {
	t.Helper()
	return newAppServicesJobs(t, withBun, opts, nil)
}

// newAppServicesJobs is newAppServices with the jobs of the artifact service: the owner of a run names its agent.
func newAppServicesJobs(t *testing.T, withBun bool, opts Options, jobs artifacts.Jobs) *appServices {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := newFakeBun(t)
	if !withBun {
		f.err = errors.New("no copy")
	}
	svc := New(st, f.bun(), nil, opts)
	art := artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), nil, jobs,
		artifacts.Config{MaxBytes: 1 << 20, KeepVersions: 3}).WithApps(svc)
	svc.files = art
	return &appServices{st: st, bun: f, apps: svc, art: art}
}
