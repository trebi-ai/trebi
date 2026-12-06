package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestShareWorker: the worker sends a new version and a data change of a
// shared artifact, and it tries a failed share again.
func TestShareWorker(t *testing.T) {
	cp := artifactCP(t, Options{ShareInterval: 20 * time.Millisecond, ShareRetryInterval: 100 * time.Millisecond})
	ctx := t.Context()
	cloud := sharetest.New()
	cp.Shares = artifacts.NewShares(cp.Store, cp.Artifacts, cloud)
	v := putManifest(t, cp, `{"entry":"index.html","datasets":{"notes":{"write":true}}}`)
	if _, err := cp.Shares.Share(ctx, artifacts.ShareOpts{ArtifactID: v.ArtifactID, Password: "correct horse"}); err != nil {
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
