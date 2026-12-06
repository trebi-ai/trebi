package daemon

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/storetest"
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
	cp := New(st, Options{Shadow: true})
	cp.Artifacts.WithOperations(salesOps{})
	ctx := context.Background()

	const manifest = `{"entry":"index.html","datasets":{"sales":{"source":{"connection":"db","operation":"query"},"refresh":"@every 1h"}}}`
	v, err := cp.Artifacts.Put(ctx, artifacts.PutOpts{Workspace: "ws1", Name: "sales", Title: "Sales",
		Origin: artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant},
		Files:  []artifacts.FileInput{{Path: "index.html", Data: []byte("<p>hi</p>")}, {Path: "trebi.json", Data: []byte(manifest)}}})
	if err != nil {
		t.Fatal(err)
	}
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
