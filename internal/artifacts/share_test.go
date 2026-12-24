package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

func TestShareUploadsOnlyNewFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	r.refresh(t, "")

	sh := r.share(t, ShareOpts{})
	expectEqual(t, "shr_1", sh.ID)
	expectEqual(t, ShareActive, sh.State)
	expectEqual(t, 1, sh.UploadedVersion)
	expectEqual(t, 1, len(r.cloud.Creates()))
	req := r.cloud.Creates()[0]
	expectEqual(t, "correct horse", req.Password)
	expectEqual(t, "index.html", req.Files[0].Path, "the entry comes first")
	first := r.cloud.TakePuts()
	expectTrue(t, len(first) >= 4, "page files, manifest, index, and parquet: %d", len(first))
	expectEqual(t, 1, len(req.Datasets))
	expectTrue(t, strings.HasPrefix(req.Datasets[0].IndexPath, "data/deals/"), req.Datasets[0].IndexPath)

	r.ops.res = dealsRows([]string{"d9", "won", "9.00", "2026-10-09T10:00:00Z"})
	r.refresh(t, "")
	mustNoErr(t, r.shares.OnData(ctx, r.id))
	second := r.cloud.TakePuts()
	expectTrue(t, len(second) > 0, "the new data goes up")
	for _, sha := range second {
		expectTrue(t, !slices.Contains(first, sha), "file %s went up twice", sha)
	}
	expectEqual(t, 1, len(r.cloud.Updates()))
	expectEqual(t, "", r.cloud.Updates()[0].Password, "a sync sends no password")
	got, err := r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, int64(3), got.Revision, "syncing and active are two revisions")
	expectEqual(t, ShareActive, got.State)
}

func TestShareRefusesWithoutGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	r.refresh(t, "")

	r.cloud.SetGrant(true, false)
	_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword, Password: "correct horse"})
	expectTrue(t, errors.Is(err, ErrNotGranted), "err %v", err)
	r.cloud.SetGrant(false, false)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword, Password: "correct horse"})
	expectTrue(t, errors.Is(err, cloudlink.ErrNotLinked), "err %v", err)
	expectEqual(t, 0, len(r.cloud.TakePuts()))
	expectEqual(t, 0, len(r.cloud.Creates()))
	_, err = r.shares.Get(ctx, r.id)
	expectTrue(t, errors.Is(err, ErrNotFound), "no row after a refusal: %v", err)

	r.cloud.SetGrant(true, true)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword, Password: "short"})
	var inv *InvalidError
	mustErrorAs(t, err, &inv)
	r.share(t, ShareOpts{})
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword, Password: "correct horse"})
	expectTrue(t, errors.Is(err, ErrShareExists), "err %v", err)
}

func TestShareAccessRequired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	var inv *InvalidError
	for _, access := range []ShareAccess{"", "open"} {
		_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: access, Password: "correct horse"})
		mustErrorAs(t, err, &inv, "access %q", access)
		expectEqual(t, "access", inv.Fields[0].Field, "access %q", access)
	}
	_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword})
	mustErrorAs(t, err, &inv)
	expectEqual(t, "password", inv.Fields[0].Field, "access password needs a password")
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessSaved})
	mustErrorAs(t, err, &inv)
	expectEqual(t, "saved_password", inv.Fields[0].Field, "access saved needs a saved password")
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessSaved, SavedPassword: "nope"})
	mustErrorAs(t, err, &inv)
	expectEqual(t, "saved_password", inv.Fields[0].Field, "an unknown saved password")
	expectEqual(t, 0, len(r.cloud.Creates()), "no refused share reaches the cloud")
}

func TestSharePublicRefusesActions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	r.refresh(t, "")
	var inv *InvalidError
	_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPublic, Actions: []string{"data:deals"}})
	mustErrorAs(t, err, &inv)
	expectEqual(t, "actions", inv.Fields[0].Field)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPublic, Password: "correct horse"})
	mustErrorAs(t, err, &inv)
	expectEqual(t, "password", inv.Fields[0].Field, "a public link takes no password")

	sh := r.share(t, ShareOpts{Access: AccessPublic})
	expectEqual(t, AccessPublic, sh.Access)
	req := r.cloud.Creates()[0]
	expectEqual(t, cloudlink.ShareAuth{Kind: cloudlink.ShareAuthNone}, req.Auth)
	expectEqual(t, "", req.Password)
	got, err := r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, AccessPublic, got.Access, "the row keeps the access")

	pw, actions := AccessPassword, []string{"data:deals"}
	_, err = r.shares.Update(ctx, r.id, SharePatch{Access: &pw}, 0)
	mustErrorAs(t, err, &inv)
	expectEqual(t, "password", inv.Fields[0].Field, "a change to password needs a password")
	horse := "correct horse"
	got, err = r.shares.Update(ctx, r.id, SharePatch{Access: &pw, Password: &horse, Actions: &actions}, 0)
	mustNoErr(t, err)
	expectEqual(t, AccessPassword, got.Access)
	upd := r.cloud.Updates()[len(r.cloud.Updates())-1]
	expectEqual(t, cloudlink.ShareAuthPassword, upd.Auth.Kind)
	expectEqual(t, "correct horse", upd.Password)

	public := AccessPublic
	_, err = r.shares.Update(ctx, r.id, SharePatch{Access: &public}, 0)
	mustErrorAs(t, err, &inv)
	expectEqual(t, "actions", inv.Fields[0].Field, "the service never clears the actions by itself")
	got, err = r.shares.Update(ctx, r.id, SharePatch{Access: &public, Actions: &[]string{}}, 0)
	mustNoErr(t, err)
	expectEqual(t, AccessPublic, got.Access)
	upd = r.cloud.Updates()[len(r.cloud.Updates())-1]
	expectEqual(t, cloudlink.ShareAuth{Kind: cloudlink.ShareAuthNone}, upd.Auth)
	expectEqual(t, "", upd.Password)
	_, err = r.shares.Update(ctx, r.id, SharePatch{Password: &horse}, 0)
	mustErrorAs(t, err, &inv)
	expectEqual(t, "password", inv.Fields[0].Field, "a password needs access password")
}

// TestShareDetachedContext checks that a client that drops the request does
// not stop a create halfway: the row is written and the cloud share stays.
func TestShareDetachedContext(t *testing.T) {
	t.Parallel()
	r := newShareRig(t, dealsManifest)
	gate, entered := r.cloud.GateCreate()
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		sh  Share
		err error
	}
	done := make(chan result, 1)
	go func() {
		sh, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPassword, Password: "correct horse"})
		done <- result{sh, err}
	}()
	<-entered
	cancel()
	close(gate)
	res := <-done
	mustNoErr(t, res.err, "a dropped client does not stop the create")
	got, err := r.shares.Get(context.Background(), r.id)
	mustNoErr(t, err)
	expectEqual(t, res.sh.ID, got.ID)
	expectEqual(t, 0, len(r.cloud.Deleted()), "no rollback delete")
}

func TestShareFollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	sh := r.share(t, ShareOpts{})
	expectEqual(t, FollowNewest, sh.Follow)
	expectEqual(t, 1, sh.UploadedVersion)

	v2 := r.newVersion(t, "two")
	expectEqual(t, 2, v2.N)
	mustNoErr(t, r.shares.OnVersion(ctx, r.id, 2))
	got, err := r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, 2, got.UploadedVersion, "follow newest syncs a new version")
	mustNoErr(t, r.shares.OnVersion(ctx, r.id, 2))
	expectEqual(t, 1, len(r.cloud.Updates()), "the same version does not sync twice")

	ver := FollowVersion
	got, err = r.shares.Update(ctx, r.id, SharePatch{Follow: &ver, Version: new(int)}, got.Revision)
	mustNoErr(t, err)
	expectEqual(t, 2, got.Version, "version 0 pins the newest")
	_, err = r.shares.Update(ctx, r.id, SharePatch{}, 1)
	expectTrue(t, errors.Is(err, ErrConflict), "stale revision: %v", err)

	for _, body := range []string{"three", "four", "five", "six"} {
		r.newVersion(t, body)
	}
	updates := len(r.cloud.Updates())
	mustNoErr(t, r.shares.OnVersion(ctx, r.id, 6))
	expectEqual(t, updates, len(r.cloud.Updates()), "follow version ignores a new version")
	r.now = r.now.Add(1000 * 24 * time.Hour)
	_, err = r.s.Prune(ctx, r.now)
	mustNoErr(t, err)
	_, err = r.s.Version(ctx, r.id, 2)
	mustNoErr(t, err, "the shared version survives the prune")
	_, err = r.s.Version(ctx, r.id, 3)
	expectTrue(t, err != nil, "an old version that no share holds is pruned")
}

func TestStopShare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	sh := r.share(t, ShareOpts{})
	expectEqual(t, "https://share.example/s/shr_1", sh.URL)

	r.cloud.SetDeleteErr(errors.New("offline"))
	mustNoErr(t, r.shares.Stop(ctx, r.id))
	got, err := r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, ShareStopping, got.State)
	expectEqual(t, "", got.URL, "a stopping share has no link")
	_, err = r.shares.Authorize(ctx, sh.ID, r.id, 0)
	var refused *ShareRefusedError
	mustErrorAs(t, err, &refused)
	expectEqual(t, "gone", refused.Code)

	r.shares.Retry(ctx)
	got, err = r.shares.Get(ctx, r.id)
	mustNoErr(t, err)
	expectEqual(t, ShareStopping, got.State, "the cloud is still down")

	r.cloud.SetDeleteErr(nil)
	r.shares.Retry(ctx)
	_, err = r.shares.Get(ctx, r.id)
	expectTrue(t, errors.Is(err, ErrNotFound), "the retry removes the row: %v", err)
	expectEqual(t, []string{"shr_1"}, r.cloud.Deleted())
	expectEqual(t, 1, eventCount(t, r.s, "artifact_share.deleted"))
}

func TestShareAuthorize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, dealsManifest)
	exp := time.Now().Add(time.Hour)
	sh := r.share(t, ShareOpts{ExpiresAt: &exp})

	_, err := r.shares.Authorize(ctx, sh.ID, r.id, 1)
	mustNoErr(t, err)
	_, err = r.shares.Authorize(ctx, sh.ID, r.id, 0)
	mustNoErr(t, err, "version 0 skips the version check")
	for _, tc := range []struct {
		name, id string
		version  int
		now      time.Time
		code     string
	}{
		{"other share", "shr_x", 1, time.Time{}, "gone"},
		{"stale", sh.ID, 7, time.Time{}, "stale_version"},
		{"expired", sh.ID, 1, exp.Add(time.Minute), "expired"},
	} {
		r.shares.now = time.Now
		if !tc.now.IsZero() {
			r.shares.now = func() time.Time { return tc.now }
		}
		_, err := r.shares.Authorize(ctx, tc.id, r.id, tc.version)
		var refused *ShareRefusedError
		mustErrorAs(t, err, &refused, tc.name)
		expectEqual(t, tc.code, refused.Code, tc.name)
	}
}

func TestShareCallRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newShareRig(t, strings.Replace(dealsManifest, `"data":{}`, `"data":{},"ask":{}`, 1))
	r.refresh(t, "")
	bridge := r.s.Bridge(bridgeOps{r.ops.fakeSources}, nil)
	call := func(sh Share, c Capability, method string, args any) error {
		raw, err := json.Marshal(args)
		mustNoErr(t, err)
		_, err = bridge.ShareCall(ctx, sh, &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: c, Method: string(c) + "." + method, Args: raw})
		return err
	}
	appendRow := map[string]any{"dataset": "deals", "columns": []string{"id", "stage", "amount", "created_at"},
		"rows": [][]string{{"d9", "won", "9.00", "2026-10-09T10:00:00Z"}}}

	sh := r.share(t, ShareOpts{Actions: []string{"data:deals"}})
	var refused *ShareRefusedError
	mustErrorAs(t, call(sh, CapData, "list", map[string]any{}), &refused)
	expectEqual(t, "copy_mode", refused.Code, "a copy share does not read this machine")
	mustNoErr(t, call(sh, CapData, "append", appendRow), "a picked write runs")
	expectTrue(t, errors.Is(call(sh, CapAsk, "ask", map[string]any{}), ErrNotAllowed), "ask is off")

	none := sh
	none.Actions = nil
	mustErrorAs(t, call(none, CapData, "append", appendRow), &refused)
	expectEqual(t, "not_picked", refused.Code)
	public := sh
	public.Access = AccessPublic
	mustErrorAs(t, call(public, CapData, "append", appendRow), &refused)
	expectEqual(t, "not_picked", refused.Code, "a public share refuses each write")

	live := sh
	live.Data = DataLive
	mustNoErr(t, call(live, CapData, "list", map[string]any{}), "a live share reads this machine")

	doc := page{share: &live}
	who, err := bridge.user(doc, &Request{Method: "get"})
	mustNoErr(t, err)
	expectEqual(t, UserGetResult{Name: "viewer", Role: "viewer"}, who.(UserGetResult), "a share viewer is a viewer")
	for _, c := range []Capability{CapComments, CapAssets} {
		mustNoErr(t, doc.checkShare(&Request{Capability: c, Method: "list"}), "a viewer reads the %s of a doc", c)
		write := "add"
		if c == CapAssets {
			write = "put"
		}
		mustErrorAs(t, doc.checkShare(&Request{Capability: c, Method: write}), &refused, "a viewer does not write %s", c)
		expectEqual(t, "not_picked", refused.Code)
	}
}

// TestShareGate runs the rules of a share through the handlers of a share
// bridge: the gate stops a write before the capability runs, and a read passes.
func TestShareGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestService(t, mapRuns{}, nil).
		WithElements(testLibrary(t, map[string][]byte{"elements@1/doc.html": []byte("<!doctype html><title>viewer</title>")}))
	v, err := putFiles(t, s, PutOpts{Name: "plan", Files: fset("trebi.json",
		`{"type":"doc","capabilities":{"ask":{},"db":{"collections":{"notes":{"scope":"viewer"}}}}}`, DocEntry, "# Plan\n")})
	mustNoErr(t, err)
	sh, err := NewShares(s.st, s, sharetest.New()).Share(ctx, ShareOpts{ArtifactID: v.ArtifactID, Access: AccessPassword, Password: "correct horse", Data: DataLive})
	mustNoErr(t, err)
	b := s.Bridge(nil, nil)
	call := func(id string, c Capability, method string, args any) (Response, error) {
		raw, err := json.Marshal(args)
		mustNoErr(t, err)
		return b.ShareCall(ctx, sh, &Request{V: Protocol, Type: FrameRequest, ID: id, Capability: c, Method: string(c) + "." + method, Args: raw})
	}
	var refused *ShareRefusedError
	_, err = call("g1", CapDB, "put", DBPutArgs{Collection: "notes", Key: "k1", Doc: json.RawMessage(`{}`)})
	mustErrorAs(t, err, &refused)
	expectEqual(t, "not_picked", refused.Code, "a write that the owner did not pick stops at the gate")
	_, err = call("g2", CapAsk, "ask", map[string]any{"prompt": "hi"})
	expectTrue(t, errors.Is(err, ErrNotAllowed), "ask is off on a share: %v", err)
	res, err := call("g3", CapComments, "list", CommentsListArgs{})
	mustNoErr(t, err, "a viewer reads the comments")
	var list CommentsListResult
	mustNoErr(t, json.Unmarshal(res.Result, &list))
}

func TestShareSendsOnlyAppPage(t *testing.T) {
	t.Parallel()
	app := func(entry string) string {
		return `{"schema":"trebi-app/1","kind":"app","title":"Deals","description":"The pipeline.","entry":"` + entry +
			`","capabilities":{"ask":true,"db":{"collections":{"notes":{"scope":"viewer"}}}}}`
	}
	short := func(entry string) string {
		return `{"schema":"trebi-app/1","kind":"app","entry":"` + entry + `","capabilities":{"ask":{},"db":{}}}`
	}
	const page = `{"type":"app","entry":"web/index.html"}`
	cases := []struct {
		name     string
		files    []string // path and content pairs
		want     []string // paths of the create request, the entry first
		manifest string   // the uploaded trebi.json
	}{
		{
			name: "app with code",
			files: []string{"trebi.json", app("web/index.html"), "web/index.html", "<p>1</p>", "web/img/logo.svg", "<svg/>",
				"src/main.ts", "export {}", "tests/main.test.ts", "export {}", "migrations/001.sql", "SELECT 1;",
				"bun.lock", "{}", "skill/SKILL.md", "# Deals\n"},
			want:     []string{"web/index.html", "trebi.json", "web/img/logo.svg"},
			manifest: short("web/index.html"),
		},
		{
			name:     "app page at the root",
			files:    []string{"trebi.json", app("index.html"), "index.html", "<p>1</p>", "data/notes.txt", "a"},
			want:     []string{"index.html", "data/notes.txt", "trebi.json"},
			manifest: short("index.html"),
		},
		{
			name:     "ordinary page",
			files:    []string{"trebi.json", page, "web/index.html", "<p>1</p>", "notes.txt", "a"},
			want:     []string{"web/index.html", "notes.txt", "trebi.json"},
			manifest: page,
		},
		{
			name: "react app",
			files: []string{"trebi.json", app("web/index.tsx"), "web/index.tsx", "export default function App() { return <p>1</p>; }\n",
				"src/main.ts", "export {}"},
			want:     []string{"web/index.tsx", "trebi.json", "web/__build/app.js"},
			manifest: short("web/index.tsx"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestService(t, nil, nil).WithJSX(NewJSXBuilder(testImportMap()))
			v, err := putFiles(t, s, PutOpts{Files: fset(c.files...)})
			mustNoErr(t, err)
			cloud := sharetest.New()
			_, err = NewShares(s.st, s, cloud).Share(context.Background(), ShareOpts{ArtifactID: v.ArtifactID, Access: AccessPublic})
			mustNoErr(t, err)
			var paths []string
			for _, f := range cloud.Creates()[0].Files {
				paths = append(paths, f.Path)
				if f.Path == ManifestPath {
					raw, _ := cloud.Blob(f.SHA256)
					expectEqual(t, c.manifest, string(raw))
				}
			}
			expectEqual(t, strings.Join(c.want, " "), strings.Join(paths, " "))
		})
	}
}

func TestDeleteRefusesSharedArtifact(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestService(t, mapRuns{}, nil)
	shares := NewShares(s.st, s, sharetest.New())
	id := putShared(t, s, shares, "ws1", "plan")
	expectTrue(t, errors.Is(s.Delete(ctx, id), ErrShared), "a shared artifact stays")
	_, err := s.Get(ctx, id)
	mustNoErr(t, err)
	mustNoErr(t, shares.Stop(ctx, id))
	mustNoErr(t, s.Delete(ctx, id), "a delete after the stop")
	_, err = s.Get(ctx, id)
	expectTrue(t, errors.Is(err, ErrNotFound), "err %v", err)
}

func TestStopWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestService(t, mapRuns{}, nil)
	cloud := sharetest.New()
	shares := NewShares(s.st, s, cloud)
	a, b := putShared(t, s, shares, "ws1", "a"), putShared(t, s, shares, "ws1", "b")
	other := putShared(t, s, shares, "ws2", "c")

	cloud.SetDeleteErr(errors.New("offline"))
	mustNoErr(t, shares.StopWorkspace(ctx, "ws1"))
	for _, id := range []string{a, b} {
		sh, err := shares.Get(ctx, id)
		mustNoErr(t, err)
		expectEqual(t, ShareStopping, sh.State, "the cloud is down")
	}
	expectEqual(t, 0, len(cloud.Deleted()))

	cloud.SetDeleteErr(nil)
	mustNoErr(t, shares.StopWorkspace(ctx, "ws1"))
	expectEqual(t, 2, len(cloud.Deleted()))
	for _, id := range []string{a, b} {
		_, err := shares.Get(ctx, id)
		expectTrue(t, errors.Is(err, ErrNotFound), "the share of %s ends: %v", id, err)
	}
	sh, err := shares.Get(ctx, other)
	mustNoErr(t, err)
	expectEqual(t, ShareActive, sh.State, "a share of another workspace stays")
	mustNoErr(t, shares.StopWorkspace(ctx, "ws9"), "a workspace with no share")
}

func TestRetryStopsSharesOfGoneWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestService(t, mapRuns{}, nil)
	cloud := sharetest.New()
	shares := NewShares(s.st, s, cloud)
	addWorkspaceRow(t, s, "live", "")
	addWorkspaceRow(t, s, "old", "2026-12-01T00:00:00Z")
	live := putShared(t, s, shares, "live", "a")
	archived := putShared(t, s, shares, "old", "b")
	deleted := putShared(t, s, shares, "gone", "c")

	shares.Retry(ctx)
	expectEqual(t, 2, len(cloud.Deleted()))
	for _, id := range []string{archived, deleted} {
		_, err := shares.Get(ctx, id)
		expectTrue(t, errors.Is(err, ErrNotFound), "the share of %s ends: %v", id, err)
	}
	sh, err := shares.Get(ctx, live)
	mustNoErr(t, err)
	expectEqual(t, ShareActive, sh.State, "a share of a live workspace stays")
}

func TestShareGateReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newGateRig(t, "web/index.html")
	r.save(t, "r1", "one")
	var held *NotReviewedError
	_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPublic})
	mustErrorAs(t, err, &held)
	expectEqual(t, NotReviewedError{Version: 1, State: ReviewNone}, *held)
	expectEqual(t, 0, len(r.cloud.Creates())+len(r.cloud.TakePuts()), "a refused share sends nothing")

	shows := func(uploaded, waits, updates int, what string) {
		t.Helper()
		sh, err := r.shares.Get(ctx, r.id)
		mustNoErr(t, err, what)
		expectEqual(t, ShareActive, sh.State, what)
		expectEqual(t, uploaded, sh.UploadedVersion, what)
		expectEqual(t, waits, sh.HeldVersion, what)
		expectEqual(t, updates, len(r.cloud.Updates()), what)
	}
	r.gate.clear("one")
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPublic})
	mustNoErr(t, err)
	var paths []string
	for _, f := range r.cloud.Creates()[0].Files {
		paths = append(paths, f.Path)
	}
	expectEqual(t, "web/index.html trebi.json", strings.Join(paths, " "), "the gate sees all files, and the cloud gets the page")
	shows(1, 0, 0, "a new share")

	r.save(t, "r2", "two")
	mustNoErr(t, r.shares.Sync(ctx, r.id))
	shows(1, 2, 1, "version 2 waits, and the data of version 1 goes")
	r.save(t, "r3", "three")
	r.gate.clear("two")
	mustNoErr(t, r.shares.Sync(ctx, r.id))
	shows(2, 3, 2, "version 2 goes while version 3 waits")
	r.gate.clear("three")
	mustNoErr(t, r.shares.OnVersion(ctx, r.id, 3))
	shows(3, 0, 3, "version 3 goes")
	r.save(t, "r3", "four")
	mustNoErr(t, r.shares.OnData(ctx, r.id))
	shows(3, 3, 3, "version 3 has new files, so the cloud keeps the old ones")

	follow, n := FollowVersion, 3
	_, err = r.shares.Update(ctx, r.id, SharePatch{Follow: &follow, Version: &n}, 0)
	mustErrorAs(t, err, &held)
	expectEqual(t, 3, held.Version, "one version that no review cleared")
	n = 2
	sh, err := r.shares.Update(ctx, r.id, SharePatch{Follow: &follow, Version: &n}, 0)
	mustNoErr(t, err)
	expectEqual(t, 0, sh.HeldVersion, "a share of one version waits for nothing")

	r.gate.cleared = nil
	mustNoErr(t, r.shares.Stop(ctx, r.id), "a person can always end a link")
}

func TestShareReactSaveDuringBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		cleared []string
		always  bool // each question of the gate saves again
		want    error
	}{
		{"files that nobody reviewed", []string{"one"}, false, &NotReviewedError{Version: 1, State: ReviewNone}},
		{"files that passed", []string{"one", "new"}, false, nil},
		{"files that change each time", []string{"one", "new", "newer"}, true, ErrConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, "web/index.tsx")
			r.save(t, "r1", "one")
			r.gate.clear(c.cleared...)
			asked := 0
			// The first question is the choice of the version. The next ones come before a build.
			r.gate.asked = func() {
				switch asked++; {
				case asked == 2:
					r.save(t, "r1", "new")
				case asked > 2 && c.always:
					r.save(t, "r1", "newer")
				}
			}
			_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Access: AccessPublic})
			var held *NotReviewedError
			if errors.As(c.want, &held) {
				mustErrorAs(t, err, &held)
				expectEqual(t, *c.want.(*NotReviewedError), *held) //nolint:errorlint // the row holds this type
			} else {
				expectTrue(t, errors.Is(err, c.want), "err %v", err)
			}
			if c.want != nil {
				expectEqual(t, 0, len(r.cloud.Creates())+len(r.cloud.TakePuts()), "nothing of the build goes out")
				return
			}
			i := slices.IndexFunc(r.cloud.Creates()[0].Files, func(f cloudlink.ShareFile) bool { return f.Path == "web/__build/app.js" })
			js, _ := r.cloud.Blob(r.cloud.Creates()[0].Files[i].SHA256)
			expectTrue(t, strings.Contains(string(js), `"new"`), "the cloud gets the build of the new files")
		})
	}
}

type shareRig struct {
	*dataRig
	cloud  *sharetest.Cloud
	shares *Shares
	pw     *SharePasswords
	dir    secrets.Dir
}

func newShareRig(t *testing.T, manifest string) *shareRig {
	t.Helper()
	r := &shareRig{dataRig: newDataRig(t, manifest), cloud: sharetest.New(), dir: secrets.Dir(t.TempDir())}
	r.shares = NewShares(r.s.st, r.s, r.cloud)
	r.pw = NewSharePasswords(r.shares, r.dir)
	r.shares.WithPasswords(r.pw)
	return r
}

// share shares the artifact of the rig. The access defaults to password, with the password correct horse.
func (r *shareRig) share(t *testing.T, o ShareOpts) Share {
	t.Helper()
	o.ArtifactID, o.Access = r.id, cmpShare(o.Access, AccessPassword)
	if o.Access == AccessPassword && o.Password == "" {
		o.Password = "correct horse"
	}
	sh, err := r.shares.Share(context.Background(), o)
	mustNoErr(t, err)
	return sh
}

func (r *shareRig) newVersion(t *testing.T, body string) Version {
	t.Helper()
	a, err := r.s.Get(context.Background(), r.id)
	mustNoErr(t, err)
	v, err := r.s.Put(context.Background(), PutOpts{Workspace: "ws1", ArtifactID: r.id, Base: &a.LatestVersion,
		Files: []FileInput{{Path: "index.html", Data: []byte(body)}}})
	mustNoErr(t, err)
	return v
}

var updateShareSession = flag.Bool("update", false, "rewrite the share session fixture") //nolint:gochecknoglobals // test flag

// shareSession is share-session.v1.json: one share of a doc from the create
// request to one live call. Blobs maps a sha256 to the base64 bytes.
type shareSession struct {
	Password string                 `json:"password"`
	Request  cloudlink.ShareRequest `json:"request"`
	Blobs    map[string]string      `json:"blobs"`
	Call     cloudlink.ShareCall    `json:"call"`
	Result   cloudlink.ShareResult  `json:"result"`
}

// TestShareSessionFixture writes the share of a doc with one picture and one
// live comments.list call, and compares it with the cloudlink fixture that
// trebi-cloud replays. Run it with -update to write the fixture.
func TestShareSessionFixture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, mapRuns{}, nil).
		WithElements(testLibrary(t, map[string][]byte{"elements@1/doc.html": []byte("<!doctype html><title>viewer</title>")}))
	s.now = func() time.Time { return now }
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
	mustNoErr(t, err)
	v, err := putFiles(t, s, PutOpts{Name: "plan", Title: "Launch plan", Files: []FileInput{
		{Path: "trebi.json", Data: []byte(`{"type":"doc"}`)},
		{Path: DocEntry, Data: []byte("# Launch plan\n\nRevenue grows.\n\n![Chart](assets/chart.png)\n")},
		{Path: "assets/chart.png", Data: png},
	}})
	mustNoErr(t, err)
	c, err := s.AddComment(ctx, nil, CommentOpts{ID: v.ArtifactID, Anchor: Anchor{Quote: "Revenue grows"}, Text: "Add the source."})
	mustNoErr(t, err)

	cloud := sharetest.New()
	shares := NewShares(s.st, s, cloud)
	shares.now = s.now
	const password = "correct horse battery"
	sh, err := shares.Share(ctx, ShareOpts{ArtifactID: v.ArtifactID, Access: AccessPassword, Password: password, Data: DataLive})
	mustNoErr(t, err)
	got := shareSession{Password: password, Request: cloud.Creates()[0], Blobs: map[string]string{}}
	for _, sha := range cloud.TakePuts() {
		b, _ := cloud.Blob(sha)
		got.Blobs[sha] = base64.StdEncoding.EncodeToString(b)
	}

	req := &Request{V: Protocol, Type: FrameRequest, ID: "r1", Capability: CapComments, Method: "comments.list", Args: json.RawMessage(`{}`)}
	call, err := json.Marshal(req)
	mustNoErr(t, err)
	got.Call = cloudlink.ShareCall{V: cloudlink.ContractV, Type: "share_call", ID: "01JA5000000000000000000001", ShareID: sh.ID,
		ArtifactID: v.ArtifactID, Version: sh.UploadedVersion, Call: call}
	resp, err := s.Bridge(nil, nil).ShareCall(ctx, sh, req)
	mustNoErr(t, err)
	result, err := json.Marshal(resp)
	mustNoErr(t, err)
	got.Result = cloudlink.ShareResult{V: cloudlink.ContractV, Type: "share_result", ID: got.Call.ID, Status: cloudlink.ShareOK, Result: result}

	raw, err := json.MarshalIndent(got, "", "  ")
	mustNoErr(t, err)
	// The ids are random. Fixed values keep the fixture stable.
	text := strings.NewReplacer(v.ArtifactID, "art_01ja4000000000000000000001", c.ID, "cmt_01ja6000000000000000000001").Replace(string(raw)) + "\n"
	path := filepath.Join("..", "cloudlink", "testdata", "contract", "share-session.v1.json")
	if *updateShareSession {
		mustNoErr(t, os.WriteFile(path, []byte(text), 0o600))
	}
	want, err := os.ReadFile(path)
	mustNoErr(t, err)
	if string(want) != text {
		t.Fatalf("share-session.v1.json is out of date; run go test ./internal/artifacts -run TestShareSessionFixture -update\n%s", text)
	}
	expectTrue(t, strings.Contains(text, `"path": "assets/chart.png"`), "the picture goes up")
	expectTrue(t, strings.Contains(text, "Add the source."), "the live call answers the comment")
}

// putShared saves a small page in workspace ws and shares it.
func putShared(t *testing.T, s *Service, shares *Shares, ws, name string) string {
	t.Helper()
	v, err := s.Put(context.Background(), PutOpts{Workspace: ws, Name: name, Origin: Origin{Kind: OriginUser, OwnerKind: OwnerAssistant},
		Files: fset("index.html", "<p>"+name+"</p>")})
	mustNoErr(t, err)
	_, err = shares.Share(context.Background(), ShareOpts{ArtifactID: v.ArtifactID, Access: AccessPassword, Password: "correct horse"})
	mustNoErr(t, err)
	return v.ArtifactID
}

// addWorkspaceRow adds a workspace row. A non-empty archivedAt archives it.
func addWorkspaceRow(t *testing.T, s *Service, id, archivedAt string) {
	t.Helper()
	_, err := s.st.DB().Exec(`INSERT INTO workspaces (id, name, path, created_at, updated_at, archived_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, id, "/ws/"+id, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z", store.NullStr(archivedAt))
	mustNoErr(t, err)
}

// fakeGate clears the versions whose source, a file outside the page folder, has one of the texts.
type fakeGate struct {
	cleared []string
	asked   func() // runs after each answer
}

func (g *fakeGate) Cleared(_ context.Context, _ string, files []File) error {
	if g.asked != nil {
		defer g.asked()
	}
	i := slices.IndexFunc(files, func(f File) bool { return f.Path == "src/main.ts" })
	if i >= 0 && slices.Contains(g.cleared, files[i].SHA256) {
		return nil
	}
	return &NotReviewedError{State: ReviewNone}
}

func (g *fakeGate) clear(texts ...string) {
	for _, text := range texts {
		sum := sha256.Sum256([]byte(text))
		g.cleared = append(g.cleared, hex.EncodeToString(sum[:]))
	}
}

// gateRig is an app with the page entry behind a gate.
type gateRig struct {
	s      *Service
	cloud  *sharetest.Cloud
	gate   *fakeGate
	shares *Shares
	entry  string
	id     string
}

func newGateRig(t *testing.T, entry string) *gateRig {
	t.Helper()
	r := &gateRig{s: newTestService(t, nil, nil).WithJSX(NewJSXBuilder(testImportMap())), cloud: sharetest.New(), gate: &fakeGate{}, entry: entry}
	r.shares = NewShares(r.s.st, r.s, r.cloud).WithGate(r.gate)
	return r
}

// save saves the app with text in its page and in its source. The saves of one run go into one version.
func (r *gateRig) save(t *testing.T, run, text string) {
	t.Helper()
	o := PutOpts{ArtifactID: r.id, Origin: Origin{Kind: OriginRun, RunID: run, OwnerKind: OwnerJob, OwnerID: "j"}, Files: fset(
		"trebi.json", `{"schema":"trebi-app/1","kind":"app","title":"Deals","entry":"`+r.entry+`"}`,
		r.entry, `export default function App() { return <p>{"`+text+`"}</p>; }`, "src/main.ts", text)}
	if r.id != "" {
		a, err := r.s.Get(context.Background(), r.id)
		mustNoErr(t, err)
		o.Base = &a.LatestVersion
	}
	v, err := putFiles(t, r.s, o)
	mustNoErr(t, err)
	r.id = v.ArtifactID
}
