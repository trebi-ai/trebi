package apps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts/chrome"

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
	calls := s.uv.calls(t)
	staging := realPath(t, home.AppStagingRoot())
	if len(calls) != 2 || !strings.HasPrefix(calls[0].dir, staging+string(os.PathSeparator)) || calls[1].dir != realPath(t, final) {
		t.Fatalf("two sync calls, the first in a staging folder and the second in v1: %+v", calls)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("staging folders stay: %v", got)
	}
	if got := folderNames(t, home.AppDir(v.ArtifactID)); !slices.Equal(got, []string{"data", "v1"}) {
		t.Fatalf("the app folder holds %v, want [data v1]", got)
	}
	if got := fileOf(t, filepath.Join(final, "src", "designs", "__init__.py")); got != designsFiles()["src/designs/__init__.py"] {
		t.Fatalf("a file in a sub-folder changed: %q", got)
	}
}

func TestSaveAppBadBundle(t *testing.T) {
	s := newAppServices(t, true, Options{})
	_, err := saveApp(s, "ws1", "run-1", "designs", withoutFile(designsFiles(), "uv.lock"))
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "uv.lock" {
		t.Fatalf("a bundle with no lock file: %v", err)
	}
	if calls := s.uv.calls(t); len(calls) != 0 {
		t.Fatalf("uv ran for a bad bundle: %+v", calls)
	}
	if got := folderNames(t, home.AppsDir()); len(got) != 0 {
		t.Fatalf("a bad bundle made a folder: %v", got)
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

func TestSaveAppSyncFails(t *testing.T) {
	t.Setenv("FAKE_UV_EXIT", "1")
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "install" ||
		!strings.HasPrefix(inv.Fields[0].Message, "uv install failed:\n") || !strings.Contains(inv.Fields[0].Message, "failed on purpose") {
		t.Fatalf("a failed sync: %v %+v", err, v)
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

	// With uv well again, the same save passes.
	s.uv.exit("0")
	if v, err = saveApp(s, "ws1", "run-1", "designs", designsFiles()); err != nil || v.N != 1 {
		t.Fatalf("the save after the failure: %v %+v", err, v)
	}
}

func TestSaveAppSyncTimesOut(t *testing.T) {
	s := newAppServices(t, true, Options{SyncTimeout: waittest.D(300 * time.Millisecond)})
	s.uv.hold()
	defer s.uv.release() // lets the held call end, when the kill did not reach it
	_, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "install" ||
		!strings.Contains(inv.Fields[0].Message, "did not end in") {
		t.Fatalf("a sync over the limit: %v", err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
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
	s.uv.hold()
	done := make(chan error, 1)
	go func() { // ends when the save returns; the test reads done
		_, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
		done <- err
	}()
	waittest.Until(t, "the staging sync of the first save", func() bool { return len(s.uv.calls(t)) == 1 })
	second, err := saveApp(s, "ws2", "run-2", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	s.uv.release()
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

func TestSaveAppKeepsManifest(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	base := 1
	_, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &base, Remove: []string{"trebi.json"},
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}})
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "manifest" ||
		inv.Fields[0].Message != "an app needs trebi.json with schema trebi-app/1" {
		t.Fatalf("a patch that removes the description: %v", err)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	calls := len(s.uv.calls(t))
	if err != nil || app.Rev != 1 || app.InstalledRev != 1 || calls != 2 {
		t.Fatalf("the app changed: %+v %v, uv calls %d", app, err, calls)
	}
}

func TestSaveAppStaleWhenHeadMoves(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	first, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	// The second save stops in its staging sync. The third lands in that time.
	s.uv.hold()
	done := make(chan error, 1)
	go func() { // ends when the save returns; the test reads done
		_, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
		done <- err
	}()
	waittest.Until(t, "the staging sync of the second save", func() bool { return len(s.uv.calls(t)) == 3 })
	staged := s.uv.calls(t)[2].dir
	if _, err = saveApp(s, "ws1", "run-1", "designs", withFile(designsFiles(), "web/index.html", "<p>third</p>")); err != nil {
		t.Fatal(err)
	}
	s.uv.release()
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
	if failed, ok := chk.Report.Failed(); !ok || failed.Step != StepLint || failed.Output != "fake uv: lint failed on purpose" {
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
	want := [][]string{{"sync", "--frozen", "--python", "3.12"}, {"lock", "--check"}, {"sync", "--frozen"},
		{"run", "--frozen", "ruff", "format", "--check"}, {"run", "--frozen", "ruff", "check", "--extend-select", "T20"}}
	if got := argv(s.uv.calls(t)); !sameArgv(got, want) {
		t.Fatalf("the calls of uv are %v, want %v", got, want)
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

// TestStageCheckOnlyAppsWithCode proves that a save that is not an app with code runs no check.
func TestStageCheckOnlyAppsWithCode(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	ctx := context.Background()
	origin := artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}
	if _, err := s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "notes", Files: fileInputs(map[string]string{"notes.md": "# Notes\n"}), Origin: origin}); err != nil {
		t.Fatalf("a markdown save: %v", err)
	}
	if _, err := s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "pages", Files: fileInputs(pageFiles()), Origin: origin}); err != nil {
		t.Fatalf("a page-only app: %v", err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 1 || list[0].Name != "pages" {
		t.Fatalf("only the page app gets a row: %v %v", list, err)
	}
	if calls := s.uv.calls(t); len(calls) != 0 {
		t.Fatalf("uv ran for a markdown file and a page-only app: %v", argv(calls))
	}
}

// TestStageCheckSeesMergedSet proves that the check of a patch save runs on
// the merged file set: the files of the newest version and the files of the
// patch.
func TestStageCheckSeesMergedSet(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", checkFiles())
	if err != nil {
		t.Fatal(err)
	}
	if v, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID,
		Files: fileInputs(map[string]string{
			"web/about.html":       "<p>About</p>",
			"src/designs/about.py": "ABOUT = \"About\"\n",
		}),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}}); err != nil || v.Rev != 2 {
		t.Fatalf("a patch of one file: %v %+v", err, v)
	}
	if got := s.uvCalls(t, "lock", "--check"); got != 2 {
		t.Fatalf("%d checks ran, want one per save", got)
	}
	// The last check is the one of the patch. It ran in a staging folder, on the merged file set.
	var last uvCall
	for _, c := range s.uv.calls(t) {
		if slices.Equal(c.args, []string{"lock", "--check"}) {
			last = c
		}
	}
	want := slices.Sorted(maps.Keys(withFile(withFile(checkFiles(), "web/about.html", "<p>About</p>"),
		"src/designs/about.py", "ABOUT = \"About\"\n")))
	if !slices.Equal(last.files, want) || !strings.HasPrefix(last.dir, realPath(t, home.AppStagingRoot())+string(os.PathSeparator)) {
		t.Fatalf("the check of the patch saw %v in %s, want %v in a staging folder", last.files, last.dir, want)
	}
}

// TestStageCheckReusesForPageEdit proves that a patch save of only page
// files reuses the passed check, and that a patch of a Python file runs the
// full check again. It also proves that runStage gives the sums of the files.
func TestStageCheckReusesForPageEdit(t *testing.T) {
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
	if v, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID,
		Files: fileInputs(map[string]string{"web/index.html": "<p>About</p>"}), Origin: origin}); err != nil || v.Rev != 2 {
		t.Fatalf("a page patch: %v %+v", err, v)
	}
	if got := s.uvCalls(t, "run", "--frozen", "pytest", "-q"); got != 1 {
		t.Fatalf("%d pytest calls after a page patch, want 1: the passed check was not reused", got)
	}
	if !strings.Contains(logs.String(), "reused=true") {
		t.Errorf("the log has no reused=true: %s", logs.String())
	}
	if v, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID,
		Files: fileInputs(map[string]string{"src/designs/cli.py": "def main():\n    pass\n"}), Origin: origin}); err != nil || v.Rev != 3 {
		t.Fatalf("a code patch: %v %+v", err, v)
	}
	if got := s.uvCalls(t, "run", "--frozen", "pytest", "-q"); got != 2 {
		t.Fatalf("%d pytest calls after a code patch, want 2: a code change runs the full check", got)
	}
}

// TestStageCheckStaleAfterCheck proves that the head check of the transaction
// covers the time of the check: a save that lands during the check of another
// one makes that save stale.
func TestStageCheckStaleAfterCheck(t *testing.T) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	ctx := context.Background()
	first, err := saveApp(s, "ws1", "run-1", "designs", checkFiles())
	if err != nil {
		t.Fatal(err)
	}
	// The second save stops in the lint step of its check. The third lands in that time.
	done := make(chan error, 1)
	go func() { // ends when the save returns; the test reads done
		_, err := saveApp(s, "ws1", "run-1", "designs", withFile(withFile(checkFiles(), "tests/FAKE_HOLD", "lint\n"), "web/index.html", "<p>second</p>"))
		done <- err
	}()
	defer s.uv.release() // lets the held call end, when the test fails before it
	waittest.Until(t, "the lint step of the second save", func() bool { return s.uvCalls(t, "run", "--frozen", "ruff", "check", "--extend-select", "T20") == 2 })
	calls := s.uv.calls(t)
	held := calls[len(calls)-1]
	if !slices.Equal(held.args, []string{"run", "--frozen", "ruff", "check", "--extend-select", "T20"}) {
		t.Fatalf("the last call of uv is %v, want the held lint step", held.args)
	}
	if _, err = saveApp(s, "ws1", "run-1", "designs", withFile(checkFiles(), "web/index.html", "<p>third</p>")); err != nil {
		t.Fatal(err)
	}
	s.uv.release()
	var stale *artifacts.StaleError
	if err := <-done; !errors.As(err, &stale) || stale.Latest != 1 {
		t.Fatalf("the save whose head moved during its check: %v", err)
	}
	if _, err := os.Stat(held.dir); !errors.Is(err, fs.ErrNotExist) {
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
	e := artifacts.EditOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: 1, Path: "src/designs/__init__.py",
		Edits:  []artifacts.TextEdit{{Old: `"""Designs."""`, New: `"""The designs tool."""`}},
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
	if got := s.uvCalls(t, "lock", "--check"); got != 3 {
		t.Fatalf("%d checks ran, want 3: the first save and each edit", got)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || app.Rev != 2 || app.InstalledRev != 2 {
		t.Fatalf("the app: %+v %v", app, err)
	}
	if got := fileOf(t, filepath.Join(home.AppVersionDir(v.ArtifactID, 1), "src", "designs", "__init__.py")); got != `"""The designs tool."""`+"\n" {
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

func TestSavePageOnlyApp(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || app.Name != "notes" || app.Version != 1 || app.InstalledVersion != 1 || app.InstallError != "" ||
		app.Manifest.HasCode() || app.Manifest.Access != AccessLocal || app.Manifest.Skill != "skill/" {
		t.Fatalf("the page app: %+v %v", app, err)
	}
	if fi, err := os.Stat(home.AppDataDir(v.ArtifactID)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data folder: %v %v", err, fi)
	}
	if got := folderNames(t, home.AppDir(v.ArtifactID)); !slices.Equal(got, []string{"data"}) {
		t.Fatalf("the app folder holds %v, want [data]: a page app gets no v<n>", got)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
}

// A save keeps its screenshots with its version, and a refused save keeps none.
func TestSaveAppKeepsRender(t *testing.T) {
	s := newAppServices(t, false, Options{})
	f := &fakeInspector{}
	s.withRender(t, f)
	ctx := context.Background()
	var id string
	save := func(base int, page string) (artifacts.Version, error) {
		o := artifacts.PutOpts{Workspace: "ws1", Name: "notes", Files: fileInputs(withFile(pageFiles(), "index.html", page)),
			Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-" + strconv.Itoa(base), OwnerKind: artifacts.OwnerAssistant}}
		if base > 0 {
			o.Base = &base
		}
		return s.art.Put(ctx, o)
	}
	for i := range keepRenders + 1 {
		v, err := save(i, "<!doctype html><title>Notes</title>"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		id = v.ArtifactID
	}
	rep, err := s.apps.RenderReport(ctx, id, 0)
	if err != nil || rep.Status != CheckPass || len(rep.Shots) != 3 {
		t.Fatalf("the report: %+v %v", rep, err)
	}
	shot, err := s.apps.RenderShot(ctx, id, 2, "phone")
	if err != nil {
		t.Fatal(err)
	}
	_ = shot.Close()
	for _, missing := range []struct {
		n    int
		size string
	}{{1, "phone"}, {2, "watch"}, {99, "phone"}} {
		if _, err := s.apps.RenderShot(ctx, id, missing.n, missing.size); !errors.Is(err, artifacts.ErrNotFound) {
			t.Errorf("%+v: %v, want not found", missing, err)
		}
	}
	view, err := s.apps.View(ctx, id)
	if err != nil || view.Render == nil || view.Render.Version != keepRenders+1 || view.Render.Shots[0].URL != fmt.Sprintf("/v1/apps/%s/renders/%d/phone.png", id, keepRenders+1) {
		t.Fatalf("the view: %+v %v", view.Render, err)
	}

	f.findings = []chrome.Finding{{Viewport: "phone", Kind: "overflow", Message: "too wide"}}
	_, err = save(keepRenders+1, "<p>wide</p>")
	var chk *CheckError
	if !errors.As(err, &chk) || !strings.Contains(chk.Error(), "too wide") {
		t.Fatalf("a save with a wide page: %v", err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder stays: %v", got)
	}
}

func TestSaveReactPageUnchanged(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	s.art.WithJSX(artifacts.NewJSXBuilder(artifacts.ImportMap{Imports: map[string]string{
		"react": "/_t/react@1/react.js", "react/jsx-runtime": "/_t/react@1/jsx-runtime.js",
	}}))
	v, err := s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "counter", Files: fileInputs(map[string]string{
		"App.tsx": "import { useState } from \"react\";\nexport default function App() { const [n] = useState(1); return <p>{n}</p>; }\n",
	}), Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.art.Get(ctx, v.ArtifactID)
	if err != nil || a.Kind != artifacts.KindApp {
		t.Fatalf("a React page is kind app: %+v %v", a.Kind, err)
	}
	var build string
	if err := s.st.DB().QueryRow(`SELECT build_sha256 FROM artifact_versions WHERE artifact_id=? AND n=?`, v.ArtifactID, v.N).Scan(&build); err != nil || build == "" {
		t.Fatalf("the React page got no build: %q %v", build, err)
	}
	if list, _, err := s.apps.List(ctx, ListOpts{}); err != nil || len(list) != 0 {
		t.Fatalf("the React page got an apps row: %v %v", list, err)
	}
	if got := folderNames(t, home.AppsDir()); len(got) != 0 {
		t.Fatalf("the React page made an app folder: %v", got)
	}
	if calls := s.uv.calls(t); len(calls) != 0 {
		t.Fatalf("uv ran for a React page: %+v", calls)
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
	calls := s.uv.calls(t)
	if len(calls) != 3 || calls[2].dir != realPath(t, v1) {
		t.Fatalf("the reconcile runs one sync in v1: %d calls %+v", len(calls), calls)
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
	if calls := s.uv.calls(t); len(calls) != 3 {
		t.Fatalf("a second reconcile runs uv: %d calls", len(calls))
	}
	// An install that fails at boot goes on the row.
	s.uv.exit("1")
	if err := os.RemoveAll(v1); err != nil {
		t.Fatal(err)
	}
	if err := s.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || !strings.HasPrefix(app.InstallError, "uv install failed:") || app.InstalledVersion != 1 {
		t.Fatalf("a failed install at boot: %+v %v", app, err)
	}
	if _, err := os.Stat(v1); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a failed install left its folder: %v", err)
	}
	// The next boot tries again.
	s.uv.exit("0")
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
		`UPDATE apps SET installed_version = 0, installed_rev = 0, install_error = 'uv sync failed' WHERE workspace_id = 'ws1'`,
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
	calls := len(s.uv.calls(t))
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
	if got := s.uv.calls(t); len(got) != calls+1 || got[calls].dir != realPath(t, home.AppVersionDir(designs.ArtifactID, 1)) {
		t.Fatalf("the adopt runs one sync, in v1 of the app with code: %d calls %+v", len(got), got)
	}
	// A second adopt finds nothing to do, and an app of another workspace stays as it was.
	if err := s.apps.Adopt(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	if got := s.uv.calls(t); len(got) != calls+1 {
		t.Fatalf("a second adopt runs uv: %d calls", len(got))
	}
	if app, err := s.apps.Get(ctx, other.ArtifactID); err != nil || app.InstalledVersion != 1 || app.InstalledRev != 1 {
		t.Fatalf("the app of another workspace: %+v %v", app, err)
	}
	if err := s.apps.Adopt(ctx, "ws_none"); err != nil {
		t.Fatalf("the adopt of a workspace with no app: %v", err)
	}
}

func TestAppsList(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	for _, a := range []struct{ ws, name string }{{"ws1", "gamma"}, {"ws1", "alpha"}, {"ws2", "beta"}} {
		if _, err := saveApp(s, a.ws, "run-"+a.name, a.name, withFile(pageFiles(), "trebi.json", strings.Replace(pageManifest, `"Notes"`, `"`+a.name+`"`, 1))); err != nil {
			t.Fatal(err)
		}
	}
	names := func(list []App) []string {
		out := make([]string, len(list))
		for i, a := range list {
			out[i] = a.Name
		}
		return out
	}
	list, next, err := s.apps.List(ctx, ListOpts{Limit: 2})
	if err != nil || !slices.Equal(names(list), []string{"alpha", "beta"}) || next == "" {
		t.Fatalf("first page %v %q %v", names(list), next, err)
	}
	list, last, err := s.apps.List(ctx, ListOpts{Limit: 2, Cursor: next})
	if err != nil || !slices.Equal(names(list), []string{"gamma"}) || last != "" {
		t.Fatalf("second page %v %q %v", names(list), last, err)
	}
	if list, _, err = s.apps.List(ctx, ListOpts{Limit: 500}); err != nil || len(list) != 3 {
		t.Fatalf("a limit over 200: %d %v", len(list), err)
	}
	if list, _, err = s.apps.List(ctx, ListOpts{Workspace: "ws2"}); err != nil || !slices.Equal(names(list), []string{"beta"}) {
		t.Fatalf("by workspace %v %v", names(list), err)
	}
	for _, cursor := range []string{"not-a-cursor", appCursor(App{Name: "alpha", ArtifactID: "nope"})} {
		if _, _, err = s.apps.List(ctx, ListOpts{Cursor: cursor}); !errors.Is(err, artifacts.ErrBadCursor) {
			t.Errorf("cursor %q: %v, want ErrBadCursor", cursor, err)
		}
	}
	if _, err := s.apps.ByName(ctx, "nope"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Errorf("by name of an app that is not there: %v", err)
	}
	if _, err := s.apps.Get(ctx, "art_none"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Errorf("get of an app that is not there: %v", err)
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

// TestSaveAppNoHeadRow proves that a save passes when the newest version of
// the artifact has no row, at the stage and in the transaction.
func TestSaveAppNoHeadRow(t *testing.T) {
	s := newAppServices(t, true, Options{})
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.DB().Exec(`DELETE FROM artifact_versions WHERE artifact_id=?`, v.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if v, err = saveApp(s, "ws1", "run-2", "designs", designsFiles()); err != nil || v.N != 2 {
		t.Fatalf("the save with no head row: %v %+v", err, v)
	}
}

// designsFiles is the Designs bundle of the brief.
func designsFiles() map[string]string {
	return map[string]string{
		"trebi.json":              designsManifest,
		"web/index.html":          "<!doctype html><title>Designs</title><h1>Designs</h1>",
		"pyproject.toml":          "[project]\nname = \"designs\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12,<3.13\"\ndependencies = []\n\n[project.scripts]\ndesigns = \"designs.cli:main\"\n",
		"uv.lock":                 "version = 1\nrequire-python = \">=3.12\"\n",
		"src/designs/__init__.py": `"""Designs."""` + "\n",
		"skill/SKILL.md":          "---\nname: designs\ndescription: Make, check and build a furniture design.\n---\n\nUse the designs tool.\n",
	}
}

// pageFiles is the bundle of a page app: a page with an app description and no code.
func pageFiles() map[string]string {
	return map[string]string{"trebi.json": pageManifest, "index.html": "<!doctype html><title>Notes</title><h1>Notes</h1>"}
}

// appServices is an artifacts service with the app hooks, on one store.
type appServices struct {
	st   *store.Store
	uv   *fakeUV // nil when no uv is on the machine
	apps *Service
	art  *artifacts.Service
}

// newAppServices makes the services in a Trebi home of this test. With uv,
// the fake uv answers each install. Without it, no uv is on the machine.
func newAppServices(t *testing.T, withUV bool, opts Options) *appServices {
	t.Helper()
	return newAppServicesJobs(t, withUV, opts, nil)
}

// newAppServicesJobs is newAppServices with the jobs of the artifact service: the owner of a run names its agent.
func newAppServicesJobs(t *testing.T, withUV bool, opts Options, jobs artifacts.Jobs) *appServices {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f, search := (*fakeUV)(nil), ""
	if withUV {
		f = newFakeUV(t)
		search = f.dir
	}
	svc := New(st, Toolchains{UV: NewUV(search, home.UVCacheDir(), home.UVPythonDir())}, nil, opts)
	art := artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), nil, jobs,
		artifacts.Config{MaxBytes: 1 << 20, KeepVersions: 3}).WithApps(svc)
	svc.files = art
	return &appServices{st: st, uv: f, apps: svc, art: art}
}

// withChecker gives the app service a checker on its fake uv. The checker has no prober, so its health step is skip.
func (s *appServices) withChecker() {
	s.apps.WithChecker(NewChecker(Toolchains{UV: NewUV(s.uv.dir, home.UVCacheDir(), home.UVPythonDir())}, nil, CheckOptions{}))
}

// withRender gives the app service a checker with a render step on a fake browser.
func (s *appServices) withRender(t *testing.T, f *fakeInspector) {
	t.Helper()
	s.apps.WithChecker(NewChecker(Toolchains{}, nil, CheckOptions{Render: testRenderer(t, f)}))
}

// uvCalls counts the calls of the fake uv whose arguments are args.
func (s *appServices) uvCalls(t *testing.T, args ...string) int {
	t.Helper()
	n := 0
	for _, c := range s.uv.calls(t) {
		if slices.Equal(c.args, args) {
			n++
		}
	}
	return n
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

// TestStageDenoInstall proves that a save of a Deno app installs in the staging folder and again in v<n>, and that a failed install refuses the save.
func TestStageDenoInstall(t *testing.T) {
	s := newAppServices(t, false, Options{})
	f := newFakeDeno(t)
	s.apps.tc.Deno = NewDeno(f, home.DenoDir())
	v, err := saveApp(s, "ws1", "run-1", shopName, shopDenoFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	calls := f.calls(t, "install")
	if len(calls) != 2 || !strings.Contains(calls[0].dir, filepath.Base(home.AppStagingDir(""))) || !strings.HasSuffix(calls[1].dir, home.AppVersionDir(v.ArtifactID, 1)) {
		t.Fatalf("the installs: %+v", calls)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c.args, "install --frozen --config=") || !strings.HasSuffix(c.args, "/deno.lock --entrypoint src/server.ts") {
			t.Fatalf("the install: %q", c.args)
		}
	}

	f.fail(t)
	_, err = saveApp(s, "ws1", "run-2", "other", shopDenoFiles(t))
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || inv.Fields[0].Field != installField || !strings.HasPrefix(inv.Fields[0].Message, "deno install failed:\n") {
		t.Fatalf("a failed install: %v", err)
	}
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

// TestServiceDesignNoRestart proves that a change of the look makes no version, runs no install and no check, and draws the icons.
func TestServiceDesignNoRestart(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	if err != nil {
		t.Fatal(err)
	}
	s.withChecker()
	s.apps.WithIcons(NewIcons(DefaultDesignKit(), nil))
	before, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	calls := len(s.uv.calls(t))
	blue := "blue"
	d, err := s.apps.SetDesign(ctx, v.ArtifactID, DesignPatch{Color: &blue}, artifacts.OriginUser)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.apps.Get(ctx, v.ArtifactID)
	if err != nil || after.Revision != before.Revision || after.Version != before.Version || len(s.uv.calls(t)) != calls {
		t.Fatalf("the app changed: %+v, %d calls of uv, err %v", after, len(s.uv.calls(t))-calls, err)
	}
	if got := filesUnder(t, home.AppDesignDir(v.ArtifactID, d.Hash)); !slices.Equal(got, []string{string(IconSVG)}) {
		t.Fatalf("icons %v", got)
	}
}
