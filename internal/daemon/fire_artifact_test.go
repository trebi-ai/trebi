package daemon

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// salesOps answers every call with one row.
type salesOps struct{}

func (salesOps) Call(context.Context, connectors.CallOpts) (connectors.CallResult, error) {
	return connectors.CallResult{Rows: &connectors.Rows{Columns: []string{"day"}, Values: [][]string{{"mon"}}}}, nil
}

func (salesOps) List(context.Context, string, string) ([]connectors.OperationView, error) {
	return []connectors.OperationView{{Operation: manifest.Operation{Name: "query", ReadOnly: true}, State: manifest.OpOn}}, nil
}

func (salesOps) Title(ref string) string { return ref }

// TestFireArtifactDataset: a dataset row refreshes its dataset with the
// reason schedule. The send row refreshes with the reason send.
func TestFireArtifactDataset(t *testing.T) {
	cp := artifactCP(t, Options{Shadow: true})
	ctx := context.Background()
	v := putManifest(t, cp, `{"entry":"index.html","datasets":{"sales":{"source":{"connection":"db","operation":"query"},"refresh":"@every 1h"}}}`)
	reasons := func() []string {
		t.Helper()
		dvs, err := cp.Artifacts.DatasetVersions(ctx, v.ArtifactID, "sales", 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, dv := range dvs {
			out = append(out, dv.Reason)
		}
		return out
	}

	cp.fireArtifact(ctx, schedule.Row{WorkspaceID: "ws1", JobID: v.ArtifactID, ArtifactID: v.ArtifactID, Idx: 1, Dataset: "sales"})
	if got := reasons(); len(got) != 1 || got[0] != artifacts.ReasonSchedule {
		t.Fatalf("after the dataset row: %v", got)
	}
	cp.fireArtifact(ctx, schedule.Row{WorkspaceID: "ws1", JobID: v.ArtifactID, ArtifactID: v.ArtifactID})
	if got := reasons(); len(got) != 2 || got[0] != artifacts.ReasonSend {
		t.Fatalf("after the send row: %v", got)
	}
}

// TestCompactWorker: the worker merges the small files of a dataset on its tick.
func TestCompactWorker(t *testing.T) {
	cp := artifactCP(t, Options{Shadow: true, CompactInterval: 50 * time.Millisecond})
	ctx := context.Background()
	v := putManifest(t, cp, `{"entry":"index.html","datasets":{"notes":{"write":true,"columns":{"at":"date"}}}}`)
	for _, day := range []string{"01", "02", "03", "04", "05"} {
		_, err := cp.Artifacts.Append(ctx, artifacts.AppendOpts{ID: v.ArtifactID, Dataset: "notes", Actor: "test",
			Columns: []string{"at", "text"}, Rows: [][]string{{"2026-12-" + day, "note"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	waittest.Until(t, "the compaction", func() bool {
		dvs, err := cp.Artifacts.DatasetVersions(ctx, v.ArtifactID, "notes", 1)
		return err == nil && len(dvs) == 1 && dvs[0].Reason == artifacts.ReasonCompact
	})
	idx, err := cp.Artifacts.DatasetIndex(ctx, v.ArtifactID, "notes", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Files) != 1 || idx.Rows != 5 || !strings.HasPrefix(idx.Files[0].Path, "month=2026-12/") {
		t.Fatalf("index after the compaction: %d files, %d rows, %+v", len(idx.Files), idx.Rows, idx.Files)
	}
}

// artifactCP makes a daemon with a fake operation source and an isolated home.
func artifactCP(t *testing.T, opts Options) *ControlPlane {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cp := New(st, opts)
	cp.Artifacts.WithOperations(salesOps{})
	return cp
}

func putManifest(t *testing.T, cp *ControlPlane, manifest string) artifacts.Version {
	t.Helper()
	v, err := cp.Artifacts.Put(context.Background(), artifacts.PutOpts{Workspace: "ws1", Name: "sales", Title: "Sales",
		Origin: artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant},
		Files:  []artifacts.FileInput{{Path: "index.html", Data: []byte("<p>hi</p>")}, {Path: "trebi.json", Data: []byte(manifest)}}})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestFireAppScheduleOrphan: a row of an app schedule whose app is gone loses its rows.
func TestFireAppScheduleOrphan(t *testing.T) {
	cp := artifactCP(t, Options{Shadow: true})
	ctx := context.Background()
	if err := cp.Schedule.SetAppSchedules(ctx, "ws1", "art_gone", []schedule.AppSchedule{{Name: "morning", Spec: "@every 1h"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := cp.Schedule.AppScheduleRows(ctx, "art_gone")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	cp.fireArtifact(ctx, rows[0])
	if rows, err = cp.Schedule.AppScheduleRows(ctx, "art_gone"); err != nil || len(rows) != 0 {
		t.Fatalf("rows after the fire = %+v, %v", rows, err)
	}
}
