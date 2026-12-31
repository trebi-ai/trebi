package daemon

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// salesOps answers every call with one row.
type salesOps struct{}

func (salesOps) Call(context.Context, connectors.CallOpts) (connectors.CallResult, error) {
	return connectors.CallResult{Rows: &connectors.Rows{Columns: []string{"day"}, Values: [][]string{{"mon"}}}}, nil
}

func (salesOps) List(context.Context, string, string, bool) ([]connectors.OperationView, error) {
	return []connectors.OperationView{{Operation: manifest.Operation{Name: "query", ReadOnly: true}, State: manifest.OpOn}}, nil
}

func (salesOps) Title(ref string) string { return ref }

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
