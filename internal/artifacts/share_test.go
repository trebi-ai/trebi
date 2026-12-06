package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/elements"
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
	_, err := r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Password: "correct horse"})
	expectTrue(t, errors.Is(err, ErrNotGranted), "err %v", err)
	r.cloud.SetGrant(false, false)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Password: "correct horse"})
	expectTrue(t, errors.Is(err, cloudlink.ErrNotLinked), "err %v", err)
	expectEqual(t, 0, len(r.cloud.TakePuts()))
	expectEqual(t, 0, len(r.cloud.Creates()))
	_, err = r.shares.Get(ctx, r.id)
	expectTrue(t, errors.Is(err, ErrNotFound), "no row after a refusal: %v", err)

	r.cloud.SetGrant(true, true)
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Password: "short"})
	var inv *InvalidError
	mustErrorAs(t, err, &inv)
	r.share(t, ShareOpts{})
	_, err = r.shares.Share(ctx, ShareOpts{ArtifactID: r.id, Password: "correct horse"})
	expectTrue(t, errors.Is(err, ErrShareExists), "err %v", err)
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

func TestShareDocSendsViewer(t *testing.T) {
	t.Parallel()
	s, _, id, _ := docBridge(t)
	cloud := sharetest.New()
	_, err := NewShares(s.st, s, cloud).Share(context.Background(), ShareOpts{ArtifactID: id, Password: "correct horse"})
	mustNoErr(t, err)
	req := cloud.Creates()[0]
	expectEqual(t, "doc", req.Type)
	paths := []string{}
	for _, f := range req.Files {
		paths = append(paths, f.Path)
	}
	expectTrue(t, slices.Contains(paths, "doc.html"), "the viewer page goes up: %v", paths)
	expectTrue(t, slices.Contains(paths, DocEntry), "the doc goes up: %v", paths)

	shares := NewShares(s.st, s, cloud)
	both := []string{"comments", "assets"}
	_, err = shares.Update(context.Background(), id, SharePatch{Actions: &both}, 0)
	mustNoErr(t, err, "a doc with assets offers both writes")
	other := []string{"downloads"}
	_, err = shares.Update(context.Background(), id, SharePatch{Actions: &other}, 0)
	var invalidErr *InvalidError
	mustErrorAs(t, err, &invalidErr, "an unknown action is refused")
}

func TestShareCanvasSendsViewer(t *testing.T) {
	t.Parallel()
	const viewer = "<!doctype html><title>canvas</title>"
	lib, err := elements.New(fstest.MapFS{
		"elements@1/manifest.json": {Data: []byte(`{"lib":"elements","major":"1","version":"1.2.0","files":{"canvas.html":{"sha256":"x","size":1,"immutable":false}}}`)},
		"elements@1/canvas.html":   {Data: []byte(viewer)},
	})
	mustNoErr(t, err)
	s := newTestService(t, mapRuns{}, nil).WithElements(fakeViewer{"elements@1/canvas.html": []byte(viewer)})
	v, err := putFiles(t, s, PutOpts{Name: "plan", Files: fset("trebi.json", `{"type":"canvas","entry":"plan/layout.json"}`,
		"plan/layout.json", `{"boards":{"a.html":{"w":1440,"h":900}}}`, "a.html", "<p>A</p>")})
	mustNoErr(t, err)
	cloud := sharetest.New()
	_, err = NewShares(s.st, s, cloud).WithRuntime(lib).Share(context.Background(), ShareOpts{ArtifactID: v.ArtifactID, Password: "correct horse"})
	mustNoErr(t, err)
	req := cloud.Creates()[0]
	expectEqual(t, "canvas", req.Type)
	paths := []string{}
	for _, f := range req.Files {
		paths = append(paths, f.Path)
	}
	for _, p := range []string{"canvas.html", CanvasEntry, "plan/layout.json", "a.html"} {
		expectTrue(t, slices.Contains(paths, p), "%s goes up: %v", p, paths)
	}
	_, ok := cloud.Runtime("elements@1")
	expectTrue(t, ok, "the build of the viewer page goes up")
}

type shareRig struct {
	*dataRig
	cloud  *sharetest.Cloud
	shares *Shares
}

func newShareRig(t *testing.T, manifest string) *shareRig {
	t.Helper()
	r := &shareRig{dataRig: newDataRig(t, manifest), cloud: sharetest.New()}
	r.shares = NewShares(r.s.st, r.s, r.cloud)
	return r
}

func (r *shareRig) share(t *testing.T, o ShareOpts) Share {
	t.Helper()
	o.ArtifactID, o.Password = r.id, "correct horse"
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
