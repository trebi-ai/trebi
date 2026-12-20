package workspaces_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const (
	layoutManifest = `{"type":"doc","report":{"example":"example.json"}}`
	layoutTemplate = "# Plan for {{.city}}\n"
	layoutSchema   = `{"type":"object","properties":{"city":{"type":"string"}}}`
	layoutExample  = `{"city":"Curitiba"}`
	layoutJob      = "---\ntitle: Weekly\nreport: report\n---\n\nFill {{report_artifact}}.\n"
)

func TestLinkedJobReportLayoutSaved(t *testing.T) {
	t.Parallel()
	svc, art, wsID, _ := layoutFixture(t)
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	a := layoutArtifact(t, art, wsID, res.Agent.ID)
	if a.OwnerKind != artifacts.OwnerAgent || a.OwnerID != res.Agent.ID || a.Latest == nil || a.Latest.OriginKind != artifacts.OriginTemplate {
		t.Fatalf("artifact = %+v", a)
	}
	files, err := art.Files(ctx, a.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Path)
	}
	slices.Sort(names)
	if got := strings.Join(names, ","); !strings.Contains(got, "example.json,") || !strings.Contains(got, "report.md.tmpl") || !strings.Contains(got, "schema.json") || !strings.Contains(got, "trebi.json") {
		t.Fatalf("files = %s", got)
	}
	// The prompt names the report.
	j, err := svc.Load(ctx, rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil || !strings.Contains(j.Prompt, "Fill cmo-weekly.") {
		t.Fatalf("prompt = %q, err %v", j.Prompt, err)
	}
}

func TestReportLayoutFollowsRevision(t *testing.T) {
	t.Parallel()
	svc, art, wsID, wsPath := layoutFixture(t)
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	a := layoutArtifact(t, art, wsID, res.Agent.ID)
	user := artifacts.Origin{Kind: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant}
	if _, err := art.Fill(ctx, artifacts.FillOpts{ID: a.ID, Data: []byte(`{"city":"Rio"}`), Origin: user}); err != nil {
		t.Fatal(err)
	}
	before := layoutArtifact(t, art, wsID, res.Agent.ID).LatestVersion
	writeLayout(t, wsPath, "report.md.tmpl", "# New plan for {{.city}}\n")
	if err := svc.TemplateChanged(ctx, res.Agent.TemplateID); err != nil {
		t.Fatal(err)
	}
	if after := layoutArtifact(t, art, wsID, res.Agent.ID); after.LatestVersion != before+1 {
		t.Fatalf("version %d, want %d", after.LatestVersion, before+1)
	}
	if got := artifactFile(t, art, a.ID, "report.md.tmpl"); got != "# New plan for {{.city}}\n" {
		t.Fatalf("template = %q", got)
	}
	if got := artifactFile(t, art, a.ID, "data.json"); !strings.Contains(got, "Rio") {
		t.Fatalf("data.json = %q", got)
	}
}

func TestReportLayoutNoChangeNoVersion(t *testing.T) {
	t.Parallel()
	svc, art, wsID, _ := layoutFixture(t)
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	before := layoutArtifact(t, art, wsID, res.Agent.ID)
	if err := svc.TemplateChanged(ctx, res.Agent.TemplateID); err != nil {
		t.Fatal(err)
	}
	if after := layoutArtifact(t, art, wsID, res.Agent.ID); after.LatestVersion != before.LatestVersion || after.Revision != before.Revision {
		t.Fatalf("version %d rev %d, want %d rev %d", after.LatestVersion, after.Revision, before.LatestVersion, before.Revision)
	}
}

func TestUnlinkedJobKeepsReport(t *testing.T) {
	t.Parallel()
	svc, art, wsID, wsPath := layoutFixture(t)
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UnlinkJob(ctx, wsID, "cmo/weekly"); err != nil {
		t.Fatal(err)
	}
	writeLayout(t, wsPath, "report.md.tmpl", "# Other {{.city}}\n")
	if err := svc.TemplateChanged(ctx, res.Agent.TemplateID); err != nil {
		t.Fatal(err)
	}
	a := layoutArtifact(t, art, wsID, res.Agent.ID)
	if got := artifactFile(t, art, a.ID, "report.md.tmpl"); got != layoutTemplate {
		t.Fatalf("template = %q", got)
	}
	// A relink saves the layout again.
	if err := svc.RelinkJob(ctx, wsID, "cmo/weekly", workspaces.RelinkOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := artifactFile(t, art, a.ID, "report.md.tmpl"); got != "# Other {{.city}}\n" {
		t.Fatalf("template after relink = %q", got)
	}
}

func writeLayout(t *testing.T, wsPath, file, text string) {
	t.Helper()
	p := filepath.Join(wsPath, "templates", "planner", "jobs", "weekly", "report", file)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func artifactFile(t *testing.T, art *artifacts.Service, id, name string) string {
	t.Helper()
	rc, _, err := art.OpenFile(context.Background(), id, 0, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func layoutArtifact(t *testing.T, art *artifacts.Service, wsID, agentID string) artifacts.Artifact {
	t.Helper()
	a, _, err := art.Resolve(context.Background(), wsID, artifacts.Origin{OwnerKind: artifacts.OwnerAgent, OwnerID: agentID}, "cmo-weekly")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// layoutFixture links a workspace service to a real artifacts service.
func layoutFixture(t *testing.T) (*workspaces.Service, *artifacts.Service, string, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := workspaces.New(st)
	art := artifacts.NewService(st, artifacts.NewBlobs(filepath.Join(dir, "blobs"), 1<<20), nil, svc, artifacts.Config{MaxBytes: 1 << 20})
	svc.WithReportLayouts(art)
	wsPath := filepath.Join(dir, "ws")
	report := "templates/planner/jobs/weekly/report/"
	files := map[string]string{
		"templates/planner/TEMPLATE.md":        tplFile,
		"templates/planner/jobs/weekly/JOB.md": layoutJob,
		report + "trebi.json":                  layoutManifest,
		report + "report.md.tmpl":              layoutTemplate,
		report + "schema.json":                 layoutSchema,
		report + "example.json":                layoutExample,
	}
	for rel, content := range files {
		p := filepath.Join(wsPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := svc.Add(context.Background(), wsPath, "layout-ws")
	if err != nil {
		t.Fatal(err)
	}
	return svc, art, ws.ID, wsPath
}
