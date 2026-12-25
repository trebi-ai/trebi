package alerts

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// TestAgentKitFindingsOneConn proves the walk holds at most one pool
// connection at a time. Eight walks at once used to hold all eight
// connections and wait for a ninth.
func TestAgentKitFindingsOneConn(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agents", "research")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nkit:\n  skills: [missing-skill]\n---\n\nRun.\n"
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id,name,path,git_enabled,created_at,updated_at) VALUES ('ws','ws',?,0,datetime(),datetime())`, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,updated_at) VALUES ('agt_0000000001','ws','research',?,'agent',1,'claude','hash',datetime())`, filepath.Join(agentDir, "AGENT.md")); err != nil {
		t.Fatal(err)
	}
	view := launchView(t, st)
	st.DB().SetMaxOpenConns(1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		agentKitFindings(st, nil, view, nil)
	}()
	select {
	case <-done:
	case <-time.After(waittest.D(10 * time.Second)):
		t.Fatal("agentKitFindings waits for a second pool connection")
	}
}

// TestDoctorUsesLaunchView proves the doctor sees the connectors a launch
// uses (P1-24): an owned job gets the owner kit, a top-level connectors: on
// the agent adds to its kit, the built-in email name is no finding, and the
// support table is the launch one.
func TestDoctorUsesLaunchView(t *testing.T) {
	st := kitStore(t, []string{inlineYAML("gh", "actions:\n  mcp:\n    command: npx\n")}, "kit-only")
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	// The agent research (from kitStore) names kit-only in its kit. An owned
	// job with no list of its own inherits that kit.
	writeJob(t, st, dir, "research/daily", "job", "research", "---\n---\n\nRun.\n")
	// An agent with a top-level list: it adds to the kit list.
	writeJob(t, st, dir, "pi-agent", "agent", "", "---\nharness: pi\nruntime: tui\nconnectors: [gh]\nkit:\n  connectors: [kit-ghost, email]\n---\n\nRun.\n")
	writeJob(t, st, dir, "research/fixed", "job", "research", "---\nruntime: steps\nconnectors: [gh]\nsteps:\n  - id: a\n    run: echo hi\n---\n")
	byID := map[string]DoctorFinding{}
	for _, f := range agentKitFindings(st, nil, launchView(t, st), nil) {
		byID[f.ID+"|"+f.Code] = f
	}
	if _, ok := byID["connector-ws-research/fixed-kit-only|kit_connector_missing"]; !ok {
		t.Fatalf("step job does not see the owner kit: %+v", byID)
	}
	if _, ok := byID["connector-ws-research/fixed-gh|kit_actions_unsupported"]; ok {
		t.Fatal("a step job has no harness that the MCP action needs")
	}
	if _, ok := byID["connector-ws-research/daily-kit-only|kit_connector_missing"]; !ok {
		t.Fatalf("owned job does not see the owner kit: %+v", byID)
	}
	if _, ok := byID["connector-ws-pi-agent-gh|kit_actions_unsupported"]; !ok {
		t.Fatalf("MCP action of a pi pane not reported: %+v", byID)
	}
	if _, ok := byID["connector-ws-pi-agent-kit-ghost|kit_connector_missing"]; !ok {
		t.Fatalf("kit list not merged with the top-level list: %+v", byID)
	}
	for k := range byID {
		if strings.Contains(k, "-email|") {
			t.Fatalf("built-in email reported: %s", k)
		}
	}
}

// inlineYAML is the connection.yaml of one inline connection whose slug and
// type are name; body is manifest YAML.
func inlineYAML(name, body string) string {
	m := "schema: trebi-connector/1\nname: " + name + "\ntitle: T\ndescription: D\nversion: 1.0.0\n" + body
	return "id: " + connectors.NewConnectionID() + "\ntype: " + name + "\nslug: " + name +
		"\nfrom: inline\nmanifest:\n  " + strings.ReplaceAll(strings.TrimRight(m, "\n"), "\n", "\n  ") + "\n"
}

func kitStore(t *testing.T, conns []string, kitConnectors string) *store.Store {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	for _, c := range conns {
		id := strings.TrimPrefix(strings.SplitN(c, "\n", 2)[0], "id: ")
		if err := os.MkdirAll(home.ConnectionDir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home.ConnectionDir(id), "connection.yaml"), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agents", "research")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nkit:\n  connectors: [" + kitConnectors + "]\n---\n\nRun.\n"
	if err := os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id,name,path,git_enabled,created_at,updated_at) VALUES ('ws','ws',?,0,datetime(),datetime())`, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,updated_at) VALUES ('agt_0000000001','ws','research',?,'agent',1,'claude','hash',datetime())`, filepath.Join(agentDir, "AGENT.md")); err != nil {
		t.Fatal(err)
	}
	return st
}

// launchView is the runs service the daemon wires into the doctor.
func launchView(t *testing.T, st *store.Store) ActionsChecker {
	t.Helper()
	r := runs.New(st, nil, nil)
	r.SetKitSource(workspaces.New(st))
	return r
}

// writeJob writes one job file and indexes it.
func writeJob(t *testing.T, st *store.Store, dir, name, kind, owner, md string) {
	t.Helper()
	file := "JOB.md"
	if kind == "agent" {
		file = "AGENT.md"
	}
	path := filepath.Join(dir, filepath.FromSlash(job.Dir(name)), file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	prefix := "jb_"
	if kind == "agent" {
		prefix = "agt_"
	}
	id := fmt.Sprintf("%s%010x", prefix, crc32.ChecksumIEEE([]byte(name)))
	if _, err := st.DB().Exec(`INSERT INTO job_index (id,workspace_id,name,path,kind,active,harness,hash,updated_at,owner_id)
		VALUES (?,'ws',?,?,?,1,'claude','hash',datetime(),COALESCE((SELECT o.id FROM job_index o WHERE o.name = ?),''))`, id, name, path, kind, owner); err != nil {
		t.Fatal(err)
	}
}

// TestConnectorScopeFindings proves the doctor reports a kit connector and
// an event trigger outside the scope, and an event trigger on an unknown
// connector.
func TestConnectorScopeFindings(t *testing.T) {
	st := kitStore(t, []string{inlineYAML("chat", "actions:\n  cli:\n    commands: [sh]\n") + "scope: [ws_other]\n"}, "chat")
	dir := workspaceDir(t, st)
	writeJob(t, st, dir, "research/watch", "job", "research", "---\n---\n\nRun.\n")
	for conn, id := range map[string]string{"chat": "rt_00000000c1", "nosuch": "rt_00000000d2"} {
		routingtest.Write(t, dir, conn, routing.File{Routes: []routing.Route{{ID: id, Job: "research/watch", Gets: routing.GetsEveryMessage}}})
	}
	byID := map[string]DoctorFinding{}
	for _, f := range agentKitFindings(st, nil, launchView(t, st), nil) {
		byID[f.ID+"|"+f.Code] = f
	}
	for _, want := range []string{
		"connector-ws-research-chat|connector_out_of_scope",
		"trigger-connector-ws-research/watch-chat-rt_00000000c1|connector_out_of_scope",
		"trigger-connector-ws-research/watch-nosuch-rt_00000000d2|trigger_connector_unknown",
		"route-connection-ws-nosuch|route_connection_unknown",
	} {
		if _, ok := byID[want]; !ok {
			t.Fatalf("missing %s in %+v", want, byID)
		}
	}
}

// kitStore writes one folder per connection and one agent whose kit names
// connectors.
// workspaceDir is the folder of workspace ws.
func workspaceDir(t *testing.T, st *store.Store) string {
	t.Helper()
	var dir string
	if err := st.DB().QueryRow(`SELECT path FROM workspaces WHERE id='ws'`).Scan(&dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDoctorWalkShared(t *testing.T) {
	var w doctorWalk
	var walks, inWalk, most atomic.Int32
	release := make(chan struct{})
	collect := func() []DoctorFinding {
		walks.Add(1)
		n := inWalk.Add(1)
		if n > most.Load() {
			most.Store(n)
		}
		<-release
		inWalk.Add(-1)
		return []DoctorFinding{{ID: "x"}}
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if got := w.run(collect); len(got) != 1 {
				t.Errorf("findings = %v", got)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	// The first walk, then one walk for all callers that waited.
	if n := walks.Load(); n > 2 {
		t.Fatalf("walks = %d, want at most 2", n)
	}
	if most.Load() != 1 {
		t.Fatalf("parallel walks = %d, want 1", most.Load())
	}
	// A later call walks again.
	w.run(collect)
	if n := walks.Load(); n > 3 {
		t.Fatalf("walks after a new call = %d", n)
	}
}

func TestDoctorTemplatePackages(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ws := workspaces.New(st)
	tree := fstest.MapFS{"TEMPLATE.md": {Data: []byte("---\ntitle: W\n---\n\nbody\n")}}
	tpl, err := templates.LoadFS(tree, "weekly")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := templates.Pack(&buf, tree, tpl.Manifest("1.0.0", nil)); err != nil {
		t.Fatal(err)
	}
	chk, err := ws.Templates().CheckSource(t.Context(), templates.CheckRequest{Data: buf.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Templates().Import(t.Context(), templates.ImportOpts{CheckID: chk.ID, Scope: templates.SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	codes := func() map[string]string {
		got := map[string]string{}
		for _, f := range templatePackageFindings(t.Context(), st) {
			got[f.ID] = f.Code + "/" + f.Severity
		}
		return got
	}
	if got := codes(); len(got) != 0 {
		t.Fatalf("clean install: %v", got)
	}
	row, err := st.TemplateInstall(t.Context(), "", "weekly")
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(home.TemplatePackagesDir(), filepath.FromSlash(row.Package))
	if err := os.WriteFile(filepath.Join(pkg, "template", "TEMPLATE.md"), []byte("---\ntitle: Changed\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := codes()["template-package-changed-global-weekly"]; got != "template_package_changed/error" {
		t.Fatalf("changed: %v", codes())
	}
	if err := os.MkdirAll(filepath.Join(home.TemplatesDir(), "weekly"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home.TemplatesDir(), "weekly", "TEMPLATE.md"), []byte("---\ntitle: Own\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := codes()["template-name-clash-global-weekly"]; got != "template_name_clash/warn" {
		t.Fatalf("clash: %v", codes())
	}
	if err := os.RemoveAll(pkg); err != nil {
		t.Fatal(err)
	}
	if got := codes()["template-package-missing-global-weekly"]; got != "template_package_missing/error" {
		t.Fatalf("missing: %v", codes())
	}
}
