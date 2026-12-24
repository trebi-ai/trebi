package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestShareWorker: the worker sends a new version and a data change of a
// shared artifact, and it tries a failed share again.
func TestShareWorker(t *testing.T) {
	cp := artifactCP(t, Options{ShareInterval: 20 * time.Millisecond, ShareRetryInterval: 100 * time.Millisecond})
	ctx := t.Context()
	cloud := sharetest.New()
	cp.Shares = artifacts.NewShares(cp.Store, cp.Artifacts, cloud)
	addWorkspaceRow(t, cp, "ws1")
	v := putManifest(t, cp, `{"entry":"index.html","datasets":{"notes":{"write":true}}}`)
	if _, err := cp.Shares.Share(ctx, artifacts.ShareOpts{ArtifactID: v.ArtifactID, Access: artifacts.AccessPassword, Password: "correct horse"}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { cp.shareSync(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	if _, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &v.N,
		Files: []artifacts.FileInput{{Path: "index.html", Data: []byte("<p>two</p>")}}}); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the new version", func() bool {
		sh, err := cp.Shares.Get(ctx, v.ArtifactID)
		return err == nil && sh.UploadedVersion == 2 && sh.State == artifacts.ShareActive
	})
	updates := len(cloud.Updates())

	if _, err := cp.Artifacts.Append(ctx, artifacts.AppendOpts{ID: v.ArtifactID, Dataset: "notes", Actor: "test",
		Columns: []string{"text"}, Rows: [][]string{{"a note"}}}); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the data change", func() bool {
		sh, err := cp.Shares.Get(ctx, v.ArtifactID)
		return err == nil && sh.DataAt != nil && len(cloud.Updates()) > updates
	})

	cloud.SetGrant(true, false)
	if err := cp.Shares.Sync(ctx, v.ArtifactID); err == nil {
		t.Fatal("a sync with no grant must fail")
	}
	cloud.SetGrant(true, true)
	waittest.Until(t, "the retry", func() bool {
		sh, err := cp.Shares.Get(ctx, v.ArtifactID)
		return err == nil && sh.State == artifacts.ShareActive
	})
}

// TestShareWorkerReview: only a full review that passed sends the version that waits.
func TestShareWorkerReview(t *testing.T) {
	cp := artifactCP(t, Options{ShareInterval: 20 * time.Millisecond, ShareRetryInterval: time.Hour})
	ctx := t.Context()
	cloud := sharetest.New()
	cp.Shares = artifacts.NewShares(cp.Store, cp.Artifacts, cloud)
	addWorkspaceRow(t, cp, "ws1")
	v := putManifest(t, cp, `{"entry":"index.html"}`)
	if _, err := cp.Shares.Share(ctx, artifacts.ShareOpts{ArtifactID: v.ArtifactID, Access: artifacts.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: v.ArtifactID, Base: &v.N,
		Files: []artifacts.FileInput{{Path: "index.html", Data: []byte("<p>two</p>")}}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		attrs string
		want  int
	}{{`{"level":"short","passed":true}`, 0}, {`{"level":"full","passed":false}`, 0}, {`{"level":"full","passed":true}`, 1}} {
		cp.syncShares(ctx, []store.StreamEvent{{Topic: "app.review_changed", ID: v.ArtifactID, Attrs: json.RawMessage(c.attrs)}})
		if got := len(cloud.Updates()); got != c.want {
			t.Errorf("%s: %d updates, want %d", c.attrs, got, c.want)
		}
	}
}

// TestShareWorkerStopsWorkspaceShares: a move that archives a workspace, and
// a workspace delete, end the shares of that workspace. The retry tick is
// too slow to help.
func TestShareWorkerStopsWorkspaceShares(t *testing.T) {
	cp := artifactCP(t, Options{ShareInterval: 20 * time.Millisecond, ShareRetryInterval: time.Hour})
	ctx := t.Context()
	cloud := sharetest.New()
	cp.Shares = artifacts.NewShares(cp.Store, cp.Artifacts, cloud)
	share := func(ws string) string {
		t.Helper()
		addWorkspaceRow(t, cp, ws)
		v, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: ws, Name: "sales", Origin: artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant},
			Files: []artifacts.FileInput{{Path: "index.html", Data: []byte("<p>hi</p>")}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.Shares.Share(ctx, artifacts.ShareOpts{ArtifactID: v.ArtifactID, Access: artifacts.AccessPassword, Password: "correct horse"}); err != nil {
			t.Fatal(err)
		}
		return v.ArtifactID
	}
	moved, removed := share("ws1"), share("ws2")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { cp.shareSync(runCtx); close(done) }()
	defer func() { cancel(); <-done }()
	ended := func(id string) func() bool {
		return func() bool {
			_, err := cp.Shares.Get(ctx, id)
			return errors.Is(err, artifacts.ErrNotFound)
		}
	}

	// The worker reads the bus from its start, so the archive event goes
	// again until the worker sees it.
	waittest.Until(t, "the move ends the share", func() bool {
		if _, err := cp.Store.Append(ctx, store.BusEvent{Topic: "workspace.updated", Entity: "workspace", EntityID: "ws1", Action: "updated",
			Revision: 2, Attrs: map[string]string{"workspace": "ws1", "archived": "true"}}); err != nil {
			t.Fatal(err)
		}
		return ended(moved)()
	})
	if sh, err := cp.Shares.Get(ctx, removed); err != nil || sh.State != artifacts.ShareActive {
		t.Fatalf("the share of another workspace: %+v %v", sh, err)
	}

	if err := cp.Workspaces.Remove(ctx, "ws2", false); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the delete ends the share", ended(removed))
	if got := len(cloud.Deleted()); got != 2 {
		t.Fatalf("deletes = %d", got)
	}
}

// addWorkspaceRow adds a live workspace row, so that Retry keeps its shares.
func addWorkspaceRow(t *testing.T, cp *ControlPlane, id string) {
	t.Helper()
	if _, err := cp.Store.DB().Exec(`INSERT INTO workspaces (id, name, path, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		id, id, t.TempDir(), "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
}
