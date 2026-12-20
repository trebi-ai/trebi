package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/streamlog"
)

// TestManifestLevel proves the three levels of an app: a page, a page with a tool, and a page with a service.
func TestManifestLevel(t *testing.T) {
	t.Parallel()
	for manifest, want := range map[string]Level{
		pageManifest:     LevelPage,
		designsManifest:  LevelTool,
		listenerManifest: LevelService,
		shopManifest:     LevelService,
	} {
		m, errs := ParseManifest([]byte(manifest))
		if len(errs) > 0 {
			t.Fatalf("the description %s: %v", manifest, errs)
		}
		if got := m.Level(); got != want {
			t.Errorf("Level() = %q, want %q", got, want)
		}
	}
}

// TestServiceViewsCursor proves that Views pages by name, and that a cursor that List did not make is an error.
func TestServiceViewsCursor(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	for _, a := range []struct{ ws, name string }{{"ws1", "alpha"}, {"ws1", "beta"}, {"ws2", "gamma"}} {
		if _, err := saveApp(s, a.ws, "run-"+a.name, a.name, withFile(pageFiles(), "trebi.json", strings.Replace(pageManifest, `"Notes"`, `"`+a.name+`"`, 1))); err != nil {
			t.Fatal(err)
		}
	}
	names := func(views []View) []string {
		out := make([]string, len(views))
		for i, v := range views {
			out[i] = v.Name
		}
		return out
	}
	views, next, err := s.apps.Views(ctx, ListOpts{Limit: 2})
	if err != nil || !slices.Equal(names(views), []string{"alpha", "beta"}) || next == "" {
		t.Fatalf("the first page %v %q %v", names(views), next, err)
	}
	views, last, err := s.apps.Views(ctx, ListOpts{Limit: 2, Cursor: next})
	if err != nil || !slices.Equal(names(views), []string{"gamma"}) || last != "" {
		t.Fatalf("the second page %v %q %v", names(views), last, err)
	}
	if views, _, err = s.apps.Views(ctx, ListOpts{Workspace: "ws2"}); err != nil || !slices.Equal(names(views), []string{"gamma"}) {
		t.Fatalf("by workspace %v %v", names(views), err)
	}
	for _, v := range views {
		// A page with no supervisor is ready, and has an empty list of tools and of agents.
		if v.Level != LevelPage || v.State != StateReady || v.Tools == nil || v.Agents == nil || v.Service != nil || v.Runtime != "" {
			t.Errorf("the view of a page: %+v", v)
		}
	}
	if _, _, err = s.apps.Views(ctx, ListOpts{Cursor: "not-a-cursor"}); !errors.Is(err, artifacts.ErrBadCursor) {
		t.Fatalf("a cursor that List did not make: %v, want ErrBadCursor", err)
	}
	if _, err = s.apps.View(ctx, "art_none"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a view of an app that is not there: %v, want ErrNotFound", err)
	}
}

// TestServiceView proves the view of an app with a service: the fields of its description, the live state from the supervisor, and its owner. With no supervisor, a service is stopped.
func TestServiceView(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	ctx := context.Background()
	id := r.saveShop(t, always).ArtifactID
	st := r.waitReady(t, id, 1)
	row, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.apps.View(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != id || v.Workspace != "ws1" || v.Name != shopName || v.Title != "Shop" || v.Description != "A shopping list with its own API" ||
		v.Version != 1 || v.Level != LevelService || v.State != StateReady || v.Reason != "" || v.Access != AccessLocal || v.URL != "" || v.NetworkURL != "" ||
		v.Runtime != "uv 3.12" || v.Tools == nil || v.Agents == nil || v.Skill != "skill/" || v.InstallError != "" || v.Revision != row.Revision || v.UpdatedAt.IsZero() {
		t.Fatalf("the view of the shop: %+v", v)
	}
	if svc := v.Service; svc == nil || svc.Start != "always" || svc.IdleStop != "" || svc.Restart != "on-failure" || svc.Health != "/healthz" ||
		svc.Port != st.Port || svc.StartedAt == nil || svc.Restarts != 0 {
		t.Fatalf("the service of the view: %+v", v.Service)
	}
	if v.OwnerKind != artifacts.OwnerAssistant || v.OwnerID != "" || v.OwnerName != "" || len(v.Agents) != 0 {
		t.Fatalf("the owner of an app of the assistant: %+v", v)
	}

	// A person stops the service: the view says so, with the reason.
	if _, err := r.apps.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if v, err = r.apps.View(ctx, id); err != nil || v.State != StateStopped || v.Reason != ReasonUser || v.Service.Port != 0 || v.Service.StartedAt != nil {
		t.Fatalf("the view of a stopped service: %+v %v", v, err)
	}

	// The owner agent of an app is the first agent of the view, with its name.
	if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('agt_ellis', 'ws1', 'ellis', 'agents/ellis', 'agent', '', 't')`); err != nil {
		t.Fatal(err)
	}
	notes, err := r.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "notes", Files: fileInputs(pageFiles()),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-9", OwnerKind: artifacts.OwnerAgent, OwnerID: "agt_ellis"}})
	if err != nil {
		t.Fatal(err)
	}
	v, err = r.apps.View(ctx, notes.ArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	if v.OwnerKind != artifacts.OwnerAgent || v.OwnerID != "agt_ellis" || v.OwnerName != "ellis" ||
		!slices.Equal(v.Agents, []AgentRef{{ID: "agt_ellis", Name: "ellis", Owner: true}}) {
		t.Fatalf("the owner agent of the view: %+v", v)
	}
	// A page has no service, no runtime, and no skill folder in its bundle.
	if v.Level != LevelPage || v.Service != nil || v.Runtime != "" || v.Skill != "" || v.State != StateReady {
		t.Fatalf("the view of a page: %+v", v)
	}

	// With no supervisor, a service is stopped, and its controls answer ErrNoService.
	s := newAppServices(t, true, Options{})
	shop, err := saveApp(s, "ws1", "run-1", "other", shopFiles())
	if err != nil {
		t.Fatal(err)
	}
	if v, err = s.apps.View(ctx, shop.ArtifactID); err != nil || v.State != StateStopped || v.Level != LevelService || v.Service.Start != "on_demand" ||
		v.Service.IdleStop != defaultIdleStop.String() || v.Service.Restart != "on-failure" {
		t.Fatalf("the view of a service with no supervisor: %+v %v", v, err)
	}
	for name, call := range map[string]func() error{
		"start":   func() error { _, err := s.apps.Start(ctx, shop.ArtifactID); return err },
		"stop":    func() error { _, err := s.apps.Stop(ctx, shop.ArtifactID); return err },
		"restart": func() error { _, err := s.apps.Restart(ctx, shop.ArtifactID); return err },
		"logs":    func() error { _, err := s.apps.Logs(ctx, shop.ArtifactID, 0); return err },
	} {
		if err := call(); !errors.Is(err, ErrNoService) {
			t.Errorf("%s with no supervisor: %v, want ErrNoService", name, err)
		}
	}
	if _, err := s.apps.Start(ctx, "art_none"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a start of an app that is not there: %v, want ErrNotFound", err)
	}
}

// TestServiceLogs proves the tail of the stream log of a service, and that an app with no service has no log.
func TestServiceLogs(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	ctx := context.Background()
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	log := streamlog.New(home.AppLogPath(id))
	for i := range 5 {
		if err := log.Append(time.Now(), "stdout", fmt.Sprintf("line %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	// The lines are the raw rows of the log, newest last.
	lines, err := r.apps.Logs(ctx, id, 2)
	if err != nil || len(lines) != 2 {
		t.Fatalf("two lines: %d %v", len(lines), err)
	}
	for i, want := range []string{`"line":"line 3"`, `"line":"line 4"`} {
		var row streamlog.Row
		if json.Unmarshal([]byte(lines[i]), &row) != nil || !strings.Contains(lines[i], want) || row.T == "" || row.Stream != "stdout" {
			t.Errorf("line %d: %s", i, lines[i])
		}
	}
	if lines, err = r.apps.Logs(ctx, id, 0); err != nil || len(lines) < 7 {
		t.Fatalf("the default tail: %d lines %v", len(lines), err)
	}
	if lines, err = r.apps.Logs(ctx, id, maxLogLines*2); err != nil || len(lines) != 7 {
		t.Fatalf("a limit over the most: %d lines %v", len(lines), err)
	}

	// An app with no service, an app that is not there, and an app with no log yet.
	notes, err := saveApp(r.appServices, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.apps.Logs(ctx, notes.ArtifactID, 0); !errors.Is(err, ErrNoService) {
		t.Fatalf("the log of a page: %v, want ErrNoService", err)
	}
	if _, err = r.apps.Logs(ctx, "art_none", 0); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("the log of an app that is not there: %v, want ErrNotFound", err)
	}
	idle, err := saveApp(r.appServices, "ws1", "run-2", "idle", withFile(shopFiles(), "trebi.json",
		withManifest(t, shopManifest, func(m map[string]any) { m["service"].(map[string]any)["start"] = "on_demand" })))
	if err != nil {
		t.Fatal(err)
	}
	if lines, err = r.apps.Logs(ctx, idle.ArtifactID, 0); err != nil || lines == nil || len(lines) != 0 {
		t.Fatalf("the log of a service that did not run: %v %v, want an empty list", lines, err)
	}
}

// TestServiceRestore proves that a restore saves the files of an old version as a new version, with its note. The newest version stays. The data folder does not change.
func TestServiceRestore(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	user := artifacts.Origin{Kind: artifacts.OriginUser, Author: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant}
	page := func(n int) string { return fmt.Sprintf("<!doctype html><title>Designs %d</title>", n) }
	first, err := s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "designs", Origin: user, Files: fileInputs(designsFiles())})
	if err != nil {
		t.Fatal(err)
	}
	id := first.ArtifactID
	// A pin closes a version, so the next save makes a new one.
	for n := 2; n <= 3; n++ {
		if err := s.art.Pin(ctx, id, n-1, true); err != nil {
			t.Fatal(err)
		}
		base := n - 1
		if _, err = s.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &base, Origin: user,
			Files: fileInputs(withFile(designsFiles(), "web/index.html", page(n)))}); err != nil {
			t.Fatal(err)
		}
	}
	data := filepath.Join(home.AppDataDir(id), "kept.txt")
	if err := os.WriteFile(data, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	var inv *artifacts.InvalidError
	if _, err = s.apps.Restore(ctx, id, 3, user); !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "version" {
		t.Fatalf("a restore of the newest version: %v, want an invalid version", err)
	}
	if _, err = s.apps.Restore(ctx, id, 0, user); !errors.As(err, &inv) || inv.Fields[0].Field != "version" {
		t.Fatalf("a restore of version 0: %v, want an invalid version", err)
	}
	if _, err = s.apps.Restore(ctx, id, 9, user); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a restore of a version that is not there: %v, want ErrNotFound", err)
	}
	if _, err = s.apps.Restore(ctx, "art_none", 1, user); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a restore of an app that is not there: %v, want ErrNotFound", err)
	}

	// Version 3 is the open session of the same person. The restore still makes version 4.
	v, err := s.apps.Restore(ctx, id, 1, user)
	if err != nil {
		t.Fatal(err)
	}
	// The app has a tool and no service: with no supervisor it is ready.
	if v.Version != 4 || v.State != StateReady || v.Service != nil || v.InstallError != "" || v.Level != LevelTool || len(v.Tools) != 1 {
		t.Fatalf("the view after the restore: %+v", v)
	}
	if got, err := s.art.Version(ctx, id, 4); err != nil || got.Note != "Back to version 1" || got.OriginKind != artifacts.OriginUser || got.BaseN == nil || *got.BaseN != 3 {
		t.Fatalf("version 4: %+v %v", got, err)
	}
	files, err := s.art.Files(ctx, id, 4)
	if err != nil || len(files) != len(designsFiles()) {
		t.Fatalf("the files of version 4: %d %v", len(files), err)
	}
	rc, _, err := s.art.OpenFile(ctx, id, 4, "web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != designsFiles()["web/index.html"] {
		t.Fatalf("the entry of version 4 is %q", got)
	}
	// Version 3 keeps its own files.
	rc, _, err = s.art.OpenFile(ctx, id, 3, "web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != page(3) {
		t.Fatalf("the restore changed version 3: %q", got)
	}
	if kept, err := os.ReadFile(data); err != nil || string(kept) != "data" {
		t.Fatalf("the restore changed the data folder: %q %v", kept, err)
	}
	if app, err := s.apps.Get(ctx, id); err != nil || app.Version != 4 || app.InstalledVersion != 4 || !isDir(home.AppVersionDir(id, 4)) {
		t.Fatalf("the apps row after the restore: %+v %v", app, err)
	}
}

// TestServiceRestoreCheck proves that the save of a restore goes through the check of a save: an old version that fails the check of today does not come back, and a version that passes makes a new version after its check.
func TestServiceRestoreCheck(t *testing.T) {
	s := newAppServices(t, true, Options{})
	ctx := context.Background()
	user := artifacts.Origin{Kind: artifacts.OriginUser, Author: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant}
	// The first version fails the lint step. It was saved before the gate, so no checker is set for these saves. The next two pass.
	id := ""
	for n, files := range []map[string]string{
		withFile(checkFiles(), "tests/FAKE_FAIL", "lint\n"),
		checkFiles(),
		checkFiles(),
	} {
		o := artifacts.PutOpts{Workspace: "ws1", Origin: user, Files: fileInputs(files)}
		if n == 0 {
			o.Name = "designs"
		} else {
			base := n
			if err := s.art.Pin(ctx, id, n, true); err != nil {
				t.Fatal(err)
			}
			// A save that replaces drops the file that orders the lint step to fail.
			o.ArtifactID, o.Base, o.Mode = id, &base, artifacts.SaveReplace
		}
		v, err := s.art.Put(ctx, o)
		if err != nil || v.N != n+1 {
			t.Fatalf("the save of version %d: %+v %v", n+1, v, err)
		}
		id = v.ArtifactID
	}
	s.withChecker()

	// The old version does not come back: the save stops at its check, and nothing of the save stays.
	_, err := s.apps.Restore(ctx, id, 1, user)
	var chk *CheckError
	if !errors.As(err, &chk) {
		t.Fatalf("a restore of a version that fails the check: %v, want *CheckError", err)
	}
	if failed, ok := chk.Report.Failed(); !ok || failed.Step != StepLint || failed.Output != "fake uv: lint failed on purpose" {
		t.Fatalf("the failed step: %+v", failed)
	}
	if app, err := s.apps.Get(ctx, id); err != nil || app.Version != 3 || app.InstalledVersion != 3 {
		t.Fatalf("the app after the refused restore: %+v %v", app, err)
	}
	if got := folderNames(t, home.AppStagingRoot()); len(got) != 0 {
		t.Fatalf("a staging folder of the refused restore stays: %v", got)
	}

	// The version that passes comes back, and its check runs first.
	before := s.uvCalls(t, "lock", "--check")
	view, err := s.apps.Restore(ctx, id, 2, user)
	if err != nil || view.Version != 4 || view.InstallError != "" {
		t.Fatalf("the restore of a version that passes the check: %+v %v", view, err)
	}
	if got := s.uvCalls(t, "lock", "--check"); got != before+1 {
		t.Fatalf("%d checks ran since the first count, want one: %d before, %d after", got-before, before, got)
	}
}

// TestServiceDataJail proves the reads of the data folder: a folder lists its entries, a file opens, and a link that leaves the folder is refused.
func TestServiceDataJail(t *testing.T) {
	s := newAppServices(t, false, Options{})
	ctx := context.Background()
	v, err := saveApp(s, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	data := home.AppDataDir(id)
	for p, body := range map[string]string{"designs/a.png": "png", "designs/.secret": "hidden", "app.db": "sqlite"} {
		if err := os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, filepath.FromSlash(p)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("not for the route"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(data, "designs", "outside.txt")); err != nil {
		t.Fatal(err)
	}

	// A folder gives its entries of one level, by name.
	entries, f, err := s.apps.Data(ctx, id, "")
	if err != nil || f != nil {
		t.Fatalf("the data folder: %v %v", entries, err)
	}
	if len(entries) != 2 || entries[0].Path != "app.db" || entries[0].Dir || entries[0].SizeBytes != 6 || entries[0].ModifiedAt.IsZero() ||
		entries[1].Path != "designs" || !entries[1].Dir {
		t.Fatalf("the entries of the data folder: %+v", entries)
	}
	if entries, f, err = s.apps.Data(ctx, id, "designs"); err != nil || f != nil {
		t.Fatalf("a folder of the data folder: %v %v", entries, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Path)
	}
	if !slices.Equal(names, []string{"designs/.secret", "designs/a.png", "designs/outside.txt"}) {
		t.Fatalf("the entries of the folder: %v", names)
	}
	// A file opens.
	_, f, err = s.apps.Data(ctx, id, "designs/a.png")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	_ = f.Close()
	if string(got) != "png" {
		t.Fatalf("the file gives %q", got)
	}
	// A link that leaves the data folder is refused by os.OpenRoot.
	var inv *artifacts.InvalidError
	_, f, err = s.apps.Data(ctx, id, "designs/outside.txt")
	if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "path" || f != nil {
		t.Fatalf("a link that leaves the folder: %v, want an invalid path", err)
	}
	// A path with .. or an absolute path is refused before it opens.
	for _, rel := range []string{"../x", "designs/../../x", "/etc/passwd", "a//b", "./a"} {
		if _, f, err = s.apps.Data(ctx, id, rel); !errors.As(err, &inv) || inv.Fields[0].Field != "path" || f != nil {
			t.Errorf("path %q: %v, want an invalid path", rel, err)
		}
	}
	// A path that is not there and an app that is not there.
	for _, c := range []struct{ id, rel string }{{id, "nope.txt"}, {id, "designs/a.png/more"}, {"art_none", ""}} {
		if _, f, err = s.apps.Data(ctx, c.id, c.rel); !errors.Is(err, artifacts.ErrNotFound) || f != nil {
			t.Errorf("data %s %q: %v %v, want ErrNotFound and no file", c.id, c.rel, err, f)
		}
	}
}

// TestServiceRestoreApproval proves the approval of a restore. A person who goes back to a version needs no question: the version is allowed. A run that goes back asks when the version needs something that nobody allowed and nobody was asked about.
func TestServiceRestoreApproval(t *testing.T) {
	r := newApprovalRig(t, false, nil)
	ctx := context.Background()
	network := withFile(pageFiles(), "trebi.json", withManifest(t, pageManifest, func(m map[string]any) { m["access"] = "private_network" }))
	both := withFile(pageFiles(), "trebi.json", withManifest(t, pageManifest, func(m map[string]any) {
		m["access"] = "private_network"
		m["capabilities"] = map[string]any{"ask": true}
	}))
	// Two versions saved before the approvals were wired: nobody was asked about them.
	r.apps.WithApprovals(nil)
	first, err := saveAs(r.appServices, "ws1", "notes", network, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := first.ArtifactID
	one := 1
	if err := r.art.Pin(ctx, id, one, true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &one, Files: fileInputs(both), Origin: agentOrigin}); err != nil {
		t.Fatal(err)
	}
	r.apps.WithApprovals(r.approvals)

	// A run goes back to the first version: the private network was never allowed, so the restore asks.
	view, err := r.apps.Restore(ctx, id, one, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if view.Version != 3 || view.Approval == nil || view.Approval.State != ApprovalPending || !view.Approval.Missing.Network || view.Approval.Missing.Ask ||
		!slices.Equal(view.Approval.Lines, []string{"Opens on your private network"}) {
		t.Fatalf("the view after the restore of a run: %+v", view)
	}
	if items := r.inbox.items(); len(items) != 1 || items[0].Title != "The assistant wants to share Notes on your private network" || items[0].Actions[0].Label != "Allow" {
		t.Fatalf("the items after the restore of a run: %+v", items)
	}
	// A person goes back to the second version: no question, and the version is allowed.
	view, err = r.apps.Restore(ctx, id, 2, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if view.Version != 4 || view.Approval == nil || view.Approval.State != ApprovalAllowed || !sameNeeds(view.Approval.Granted, Needs{Network: true, Ask: true}) ||
		!sameNeeds(view.Approval.Missing, Needs{}) || view.Approval.DecidedBy != artifacts.OriginUser {
		t.Fatalf("the view after the restore of a person: %+v", view)
	}
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("the restore of a person raised %d items", len(items))
	}
	if got := r.inbox.closes(); !slices.Equal(got, []string{ApprovalSubject(id)}) {
		t.Fatalf("the closed items: %v", got)
	}
}
