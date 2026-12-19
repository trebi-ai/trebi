package apps

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func TestSaveAppSyncFails(t *testing.T) {
	t.Setenv("FAKE_UV_EXIT", "1")
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "designs", designsFiles())
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "install" ||
		!strings.HasPrefix(inv.Fields[0].Message, "uv sync failed:\n") || !strings.Contains(inv.Fields[0].Message, "failed on purpose") {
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
	if err != nil || !strings.HasPrefix(app.InstallError, "uv sync failed:") || app.InstalledVersion != 1 {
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
	svc := New(st, NewUV(search, home.UVCacheDir(), home.UVPythonDir()), nil, opts)
	art := artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), nil, nil,
		artifacts.Config{MaxBytes: 1 << 20, KeepVersions: 3}).WithApps(svc)
	svc.files = art
	return &appServices{st: st, uv: f, apps: svc, art: art}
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
