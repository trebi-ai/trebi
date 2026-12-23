package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// The jobs of the tests of the apps in the runs: ellis owns the designs app, cmo and ops are other agents, and loose is a job with no agent.
var runJobs = []struct {
	id, name, kind, owner string
}{
	{"agt_ellis", "ellis", runs.KindAgent, ""}, {"agt_cmo", "cmo", runs.KindAgent, ""}, {"agt_ops", "ops", runs.KindAgent, ""},
	{"jb_ellis_report", "ellis/report", runs.KindJob, "agt_ellis"}, {"jb_ops_report", "ops/report", runs.KindJob, "agt_ops"},
	{"jb_loose", "loose", runs.KindJob, ""},
}

// runsRig is the rig of the tests of the apps in the runs: the supervisor with its secrets and its tokens, the address of Trebi, and the jobs in the store and in the directory.
type runsRig struct {
	*supRig
	jobs fakeJobs
}

// activityRows are the rows of the activity of an app, newest first.
func (r *runsRig) activityRows(t *testing.T, id string) []Activity {
	t.Helper()
	rows, err := r.apps.Activity(context.Background(), id, ActivityOpts{Limit: maxListLimit})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// attrsOf reads the attrs of the newest row of a kind of the activity of an app.
func (r *runsRig) attrsOf(t *testing.T, id string, kind ActivityKind) map[string]any {
	t.Helper()
	var raw string
	if err := r.st.DB().QueryRow(`SELECT attrs_json FROM app_activity WHERE artifact_id=? AND kind=? ORDER BY at DESC, id DESC LIMIT 1`, id, kind).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var attrs map[string]any
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		t.Fatal(err)
	}
	return attrs
}

// TestRunActionsOwnerAndListed proves the actions of a run: the owner agent, a job of the owner agent, and an agent that a person added get the skill and the prompt line of the app. Another agent gets none.
func TestRunActionsOwnerAndListed(t *testing.T) {
	r, designs := newRunsRig(t)
	ctx := context.Background()
	if _, err := r.apps.SetAgents(ctx, designs, []string{"cmo"}, artifacts.OriginUser); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(home.AppVersionDir(designs, 1), "skill")
	hint := "Designs app: read the skill designs first. Run a tool with `trebi app tool designs <tool> [args]`. Tools: designs: Make, check and build a design. List what the app can do with `trebi app ops designs`, and run one with `trebi app call designs <op>`."
	for _, c := range []struct{ name, job string }{{"the owner agent", "agt_ellis"}, {"a job of the owner agent", "jb_ellis_report"}, {"an agent that a person added", "agt_cmo"}} {
		actions, err := r.apps.RunActions(ctx, "ws1", c.job)
		if err != nil || len(actions) != 1 {
			t.Fatalf("%s: %d actions %v, want one", c.name, len(actions), err)
		}
		a := actions[0]
		if a.ID != "app:designs" || a.Slug != "designs" || a.Title != "Designs" || !a.App || a.Skill != "designs" || a.SkillDir != skill || a.Hint != hint ||
			a.Env != nil || a.BinDir != "" || a.MCP != nil || a.Note != "" {
			t.Fatalf("%s: the action = %+v", c.name, a)
		}
	}
	for _, job := range []string{"agt_ops", "jb_ops_report", "jb_loose", "jb_none"} {
		if actions, err := r.apps.RunActions(ctx, "ws1", job); err != nil || len(actions) != 0 {
			t.Errorf("the job %s gets %d actions %v, want none", job, len(actions), err)
		}
	}
	// The apps of another workspace stay out.
	if actions, err := r.apps.RunActions(ctx, "ws2", "agt_ellis"); err != nil || len(actions) != 0 {
		t.Fatalf("another workspace: %d actions %v", len(actions), err)
	}

	// A page app with no skill folder gives no action. With a skill folder, it gives its skill: its files come from the store, because a page app has no install.
	if _, err := saveAs(r.appServices, "ws1", "notes", pageFiles(), ellisOrigin); err != nil {
		t.Fatal(err)
	}
	actions, err := r.apps.RunActions(ctx, "ws1", "agt_ellis")
	if err != nil || len(actions) != 1 {
		t.Fatalf("a page app with no skill folder: %d actions %v", len(actions), err)
	}
	page, err := saveAs(r.appServices, "ws1", "page", withFile(pageFiles(), "skill/SKILL.md", "---\nname: page\ndescription: A page.\n---\n\nRead me.\n"), ellisOrigin)
	if err != nil {
		t.Fatal(err)
	}
	actions, err = r.apps.RunActions(ctx, "ws1", "agt_ellis")
	if err != nil || len(actions) != 2 || actions[1].ID != "app:page" || actions[1].Skill != "page" ||
		actions[1].SkillDir != filepath.Join(home.AppVersionDir(page.ArtifactID, 1), "skill") || actions[1].Hint != "Notes app: read the skill page first." {
		t.Fatalf("a page app with a skill folder: %+v %v", actions, err)
	}
	if got := filesUnder(t, home.AppVersionDir(page.ArtifactID, 1)); !slices.Equal(got, []string{"index.html", "skill/SKILL.md", "trebi.json"}) {
		t.Fatalf("the version folder of the page app holds %v", got)
	}
	if actions, err = r.apps.RunActions(ctx, "ws1", "agt_ellis"); err != nil || len(actions) != 2 {
		t.Fatalf("a second launch: %d actions %v", len(actions), err)
	}

	// An app whose install failed gives no action, and it comes back when the install is repaired at the start of the daemon.
	r.uv.exit("1")
	if err := os.RemoveAll(home.AppVersionDir(designs, 1)); err != nil {
		t.Fatal(err)
	}
	if err := r.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if app, err := r.apps.Get(ctx, designs); err != nil || app.InstallError == "" {
		t.Fatalf("the install of the app: %+v %v", app, err)
	}
	if actions, err = r.apps.RunActions(ctx, "ws1", "agt_ellis"); err != nil || len(actions) != 1 || actions[0].ID != "app:page" {
		t.Fatalf("an app with a failed install: %+v %v", actions, err)
	}
	r.uv.exit("0")
	if err := r.apps.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if actions, err = r.apps.RunActions(ctx, "ws1", "agt_ellis"); err != nil || len(actions) != 2 {
		t.Fatalf("the app after the repair: %+v %v", actions, err)
	}
}

// TestSetAgentsKeepsOwner proves that the owner agent stays in the list of the agents of an app, that the list replaces the last one, and that the change reaches the view and the bus.
func TestSetAgentsKeepsOwner(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	if agents, err := r.apps.Agents(ctx, id); err != nil || !slices.Equal(agents, []AgentRef{{ID: "agt_ellis", Name: "ellis", Owner: true}}) {
		t.Fatalf("the agents of a new app: %+v %v", agents, err)
	}
	before, err := r.apps.View(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The owner in the list adds nothing, and a name that repeats adds nothing.
	agents, err := r.apps.SetAgents(ctx, id, []string{"ops", "cmo", "ellis", "cmo"}, artifacts.OriginUser)
	if err != nil || !slices.Equal(agents, []AgentRef{{ID: "agt_ellis", Name: "ellis", Owner: true}, {ID: "agt_cmo", Name: "cmo"}, {ID: "agt_ops", Name: "ops"}}) {
		t.Fatalf("the agents after the change: %+v %v", agents, err)
	}
	after, err := r.apps.View(ctx, id)
	if err != nil || !slices.Equal(after.Agents, agents) || after.Revision != before.Revision+1 || !after.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("the view after the change: %+v %v", after, err)
	}
	var addedBy string
	if err := r.st.DB().QueryRow(`SELECT added_by FROM app_agents WHERE artifact_id=? AND agent_id='agt_cmo'`, id).Scan(&addedBy); err != nil || addedBy != artifacts.OriginUser {
		t.Fatalf("added_by = %q %v, want %s", addedBy, err, artifacts.OriginUser)
	}
	art, err := r.art.Get(ctx, id)
	if err != nil || art.Revision != 2 {
		t.Fatalf("the revision of the artifact after the change: %d %v, want 2", art.Revision, err)
	}
	evs, err := r.st.ListBus(ctx, 0, []string{"artifact.updated"}, 10)
	if err != nil || len(evs) != 1 || evs[0].Entity != "artifact" || evs[0].ID != id || evs[0].Revision != 2 {
		t.Fatalf("the frames of the artifact: %+v %v", evs, err)
	}
	var frame map[string]any
	if json.Unmarshal(evs[0].Attrs, &frame) != nil || frame["name"] != "designs" || frame["workspace"] != "ws1" {
		t.Fatalf("the attrs of the frame: %s", evs[0].Attrs)
	}
	// The list replaces the last one. The assistant can set it. An empty list leaves the owner.
	if agents, err = r.apps.SetAgents(ctx, id, []string{"ops"}, artifacts.OwnerAssistant); err != nil || len(agents) != 2 || agents[1].ID != "agt_ops" {
		t.Fatalf("the agents after the second change: %+v %v", agents, err)
	}
	if agents, err = r.apps.SetAgents(ctx, id, nil, artifacts.OriginUser); err != nil || len(agents) != 1 || !agents[0].Owner {
		t.Fatalf("the agents after an empty list: %+v %v", agents, err)
	}
	// An agent that is gone leaves the list of the view, and its row goes at the next change.
	if _, err = r.apps.SetAgents(ctx, id, []string{"cmo"}, artifacts.OriginUser); err != nil {
		t.Fatal(err)
	}
	if _, err = r.st.DB().Exec(`DELETE FROM job_index WHERE id='agt_cmo'`); err != nil {
		t.Fatal(err)
	}
	if agents, err = r.apps.Agents(ctx, id); err != nil || len(agents) != 1 {
		t.Fatalf("the agents after an agent is gone: %+v %v", agents, err)
	}
}

// TestSetAgentsUnknownAgent proves that a name that is not an agent of the workspace changes nothing, and that the error names its place in the list.
func TestSetAgentsUnknownAgent(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	for _, c := range []struct {
		names []string
		field string
	}{
		{[]string{"cmo", "nobody"}, "agents[1]"},
		{[]string{"ellis/report"}, "agents[0]"},
		{[]string{"cmo", " "}, "agents[1]"},
	} {
		_, err := r.apps.SetAgents(ctx, id, c.names, artifacts.OriginUser)
		var inv *artifacts.InvalidError
		if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != c.field {
			t.Errorf("%v: %v, want an invalid %s", c.names, err, c.field)
		}
	}
	if _, err := r.apps.SetAgents(ctx, "art_none", []string{"cmo"}, artifacts.OriginUser); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an app that is not there: %v, want ErrNotFound", err)
	}
	var n int
	if err := r.st.DB().QueryRow(`SELECT count(*) FROM app_agents`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused change wrote %d rows (err %v)", n, err)
	}
	if agents, err := r.apps.Agents(ctx, id); err != nil || len(agents) != 1 {
		t.Fatalf("the agents after the refused changes: %+v %v", agents, err)
	}
}

// TestToolLaunch proves what starts a tool: the argv of uv in the install folder, an env with the values of the app and no port and no PATH, and the used secrets apart. It proves who may ask: the owner agent, an agent that a person added, the assistant, and a person.
func TestToolLaunch(t *testing.T) {
	r, id := newRunsRig(t, shopKey)
	ctx := context.Background()
	l, used, err := r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := home.AppVersionDir(id, 1)
	uv, err := r.apps.tc.UV.Bin()
	if err != nil {
		t.Fatal(err)
	}
	if l.LaunchID == "" || l.Dir != dir || !slices.Equal(l.Argv, []string{uv, "run", "--frozen", "--project", dir, "designs"}) {
		t.Fatalf("the launch: %+v", l)
	}
	if env := l.Env; env["TREBI_APP_DATA"] != home.AppDataDir(id) || env["TREBI_APP_ID"] != id || env["TREBI_URL"] != rigURL ||
		!strings.HasPrefix(env["TREBI_APP_TOKEN"], artifacts.AppTokenPrefix) || env[shopKey] != "shop-secret-value" {
		t.Fatalf("the env of the tool: %v", env)
	}
	for _, k := range []string{"PORT", "PATH", "HOME"} {
		if _, ok := l.Env[k]; ok {
			t.Errorf("the env of the tool holds %s", k)
		}
	}
	if len(used) != 1 || used[shopKey] != "shop-secret-value" {
		t.Fatalf("the used secrets: %v", used)
	}
	if g, ok := r.tokens.Resolve(l.Env["TREBI_APP_TOKEN"]); !ok || g.ArtifactID != id || g.N != 1 {
		t.Fatalf("the token opens %+v %v", g, ok)
	}
	if l.Env["TREBI_APP_URL"] != "" {
		t.Fatalf("TREBI_APP_URL = %q with the network off", l.Env["TREBI_APP_URL"])
	}

	// A tool that the app does not have is not found, and the error names its tools.
	_, _, err = r.apps.ToolLaunch(ctx, id, "nope", ownerRun(), "")
	var no *NoToolError
	if !errors.As(err, &no) || !errors.Is(err, artifacts.ErrNotFound) || !strings.Contains(err.Error(), "its tools are designs") {
		t.Fatalf("an unknown tool: %v", err)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, "art_none", "designs", Caller{Person: true}, ""); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an app that is not there: %v", err)
	}
	// Another agent, and a job with no agent, may not run the tool. The added agent, the assistant, and a person may.
	other := Caller{RunID: "run-2", JobID: "agt_ops", WorkspaceID: "ws1"}
	if _, _, err = r.apps.ToolLaunch(ctx, id, "designs", other, ""); !errors.Is(err, ErrNotAllowed) || err.Error() != "agent ops does not use the app designs; ask a person to add it" {
		t.Fatalf("another agent: %v", err)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, id, "designs", Caller{RunID: "run-3", JobID: "jb_loose"}, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a job with no agent: %v", err)
	}
	if _, err = r.apps.SetAgents(ctx, id, []string{"ops"}, artifacts.OriginUser); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, id, "designs", other, ""); err != nil {
		t.Fatalf("the added agent: %v", err)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, id, "designs", Caller{Assistant: true}, ""); err != nil {
		t.Fatalf("the assistant: %v", err)
	}
	person, used, err := r.apps.ToolLaunch(ctx, id, "designs", Caller{Person: true}, "")
	if err != nil || len(used) != 1 || person.LaunchID == l.LaunchID {
		t.Fatalf("a person: %+v %v %v", person, used, err)
	}

	// A secret with no value names the secret and never a value.
	delete(r.sec.values, shopKey)
	_, _, err = r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "")
	var missing *MissingSecretsError
	if !errors.As(err, &missing) || !slices.Equal(missing.Names, []string{shopKey}) {
		t.Fatalf("a missing secret: %v", err)
	}
	r.sec.values[shopKey] = "shop-secret-value"
	// A machine with no uv gives the error of the install.
	r.apps.WithSupervisor(NewSupervisor(r.st, r.apps, Toolchains{UV: NewUV("", home.UVCacheDir(), home.UVPythonDir())}, r.sec, NewTokens(), SupervisorOptions{}))
	if _, _, err = r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), ""); !errors.Is(err, artifacts.ErrNoUV) {
		t.Fatalf("no uv: %v", err)
	}
	r.apps.WithSupervisor(r.sup)
	// An app whose saved version is not installed refuses the tool on the field install.
	if _, err := r.st.DB().Exec(`UPDATE apps SET installed_rev=0 WHERE artifact_id=?`, id); err != nil {
		t.Fatal(err)
	}
	_, _, err = r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "")
	var inv *artifacts.InvalidError
	if !errors.As(err, &inv) || inv.Fields[0].Field != installField {
		t.Fatalf("a version that is not installed: %v", err)
	}

	// With the approvals, a tool asks for what the app needs: its secrets. A person allows it in the Inbox.
	appr, inbox := r.withApprovals(t)
	ledger, err := saveAs(r.appServices, "ws1", "ledger", withFile(designsFiles(), "trebi.json", withManifest(t, designsManifest, withSecrets(shopKey))), ellisOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if items := inbox.items(); len(items) != 1 || !strings.Contains(items[0].Body, "Uses the secret "+shopKey) {
		t.Fatalf("the save asked: %+v", items)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, ledger.ArtifactID, "designs", ownerRun(), ""); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("a tool of an app that waits for its approval: %v", err)
	}
	if _, err = appr.Decide(ctx, ledger.ArtifactID, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = r.apps.ToolLaunch(ctx, ledger.ArtifactID, "designs", ownerRun(), ""); !errors.Is(err, ErrApprovalDenied) {
		t.Fatalf("a tool of a denied app: %v", err)
	}
}

// TestTREBIAppURLInToolEnv proves that the env of a tool names the address of the app on the private network, and that the value is empty when no listener gives an address.
func TestTREBIAppURLInToolEnv(t *testing.T) {
	r, id := newRunsRig(t)
	l, _, err := r.apps.ToolLaunch(context.Background(), id, "designs", ownerRun(), "")
	if err != nil || l.Env["TREBI_APP_URL"] != "" {
		t.Fatalf("with the network off: TREBI_APP_URL = %q %v", l.Env["TREBI_APP_URL"], err)
	}
	r.sup.SetAddresses(fakeAddresses{base: "https://mini.tail1234.ts.net/apps/"})
	if l, _, err = r.apps.ToolLaunch(context.Background(), id, "designs", ownerRun(), ""); err != nil || l.Env["TREBI_APP_URL"] != "https://mini.tail1234.ts.net/apps/designs/" {
		t.Fatalf("with the network on: TREBI_APP_URL = %q %v", l.Env["TREBI_APP_URL"], err)
	}
}

// TestToolEndRecords proves the rows of the activity at the end of a tool: one row for the run, one row for each note, and one end for each launch.
func TestToolEndRecords(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	launch := func() ToolLaunch {
		t.Helper()
		l, _, err := r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	end := func(l ToolLaunch, code int, notes ...string) error {
		t.Helper()
		return r.apps.ToolEnd(ctx, id, "designs", ToolEnd{LaunchID: l.LaunchID, ExitCode: code, DurationMS: 2000, Activities: notes})
	}
	notes := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "Added a design"
		}
		return out
	}

	// A run that ends well, then one that fails.
	if err := end(launch(), 0); err != nil {
		t.Fatal(err)
	}
	if err := end(launch(), 1); err != nil {
		t.Fatal(err)
	}
	got := r.activityRows(t, id)
	if len(got) != 2 || got[1].Kind != ActivityToolRun || got[1].Actor != "ellis" || got[1].Text != "Ran designs (2 s)" ||
		got[0].Kind != ActivityToolRun || got[0].Text != "designs failed after 2 s" {
		t.Fatalf("the rows of the two runs: %+v", got)
	}
	if attrs := r.attrsOf(t, id, ActivityToolRun); fmt.Sprint(attrs) != fmt.Sprint(map[string]any{"agent": "ellis", "tool": "designs", "exit_code": float64(1), "duration_ms": float64(2000)}) {
		t.Fatalf("the attrs of the failed run: %v", attrs)
	}
	// Each note of a tool run is a row of the app, in the order of the notes.
	if err := end(launch(), 0, "Added a chair", "Added a table"); err != nil {
		t.Fatal(err)
	}
	if got = r.activityRows(t, id); len(got) != 5 || got[1].Kind != ActivityNote || got[1].Actor != "designs" || got[1].Text != "Added a chair" ||
		got[0].Kind != ActivityNote || got[0].Text != "Added a table" {
		t.Fatalf("the rows with the notes: %+v", got)
	}

	// A launch answers one end. An end for another app or tool leaves the launch for its own end.
	l := launch()
	if err := r.apps.ToolEnd(ctx, "art_none", "designs", ToolEnd{LaunchID: l.LaunchID}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an end for another app: %v", err)
	}
	if err := r.apps.ToolEnd(ctx, id, "nope", ToolEnd{LaunchID: l.LaunchID}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an end for another tool: %v", err)
	}
	if err := end(l, 0); err != nil {
		t.Fatal(err)
	}
	if err := end(l, 0); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a second end of one launch: %v", err)
	}
	if err := end(ToolLaunch{LaunchID: "01NONE"}, 0); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an end of a launch that nobody made: %v", err)
	}
	// A launch that ended with its token waits for no end.
	old := launch()
	r.apps.launches.mu.Lock()
	rec := r.apps.launches.byID[old.LaunchID]
	rec.Until = time.Now().Add(-time.Second)
	r.apps.launches.byID[old.LaunchID] = rec
	r.apps.launches.mu.Unlock()
	if err := end(old, 0); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("an end of an expired launch: %v", err)
	}

	// At most 20 notes of one run become rows.
	if err := end(launch(), 0, notes(maxToolNotes+5)...); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := r.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE artifact_id=? AND kind=?`, id, ActivityNote).Scan(&n); err != nil || n != maxToolNotes+2 {
		t.Fatalf("the rows of the notes: %d (err %v), want %d", n, err, maxToolNotes+2)
	}
}

// TestDurationText proves the text of a time in a row of the activity.
func TestDurationText(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]string{
		-1: "0 s", 0: "0 s", 400 * time.Millisecond: "0.4 s", 2000 * time.Millisecond: "2 s", 9 * time.Second: "9 s",
		45 * time.Second: "45 s", 80 * time.Second: "1m 20s", 3900 * time.Second: "1h 05m",
	} {
		if got := durationText(d); got != want {
			t.Errorf("durationText(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestToolLaunchNotesLimit proves that the notes of the tool runs of an app share the limit of the notes of its service.
func TestToolLaunchNotesLimit(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	for range maxNotesPerHour/maxToolNotes + 1 {
		l, _, err := r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "")
		if err != nil {
			t.Fatal(err)
		}
		notes := make([]string, maxToolNotes)
		for i := range notes {
			notes[i] = "Added a design"
		}
		if err := r.apps.ToolEnd(ctx, id, "designs", ToolEnd{LaunchID: l.LaunchID, Activities: notes}); err != nil {
			t.Fatal(err)
		}
	}
	// The rows of the notes stay at the limit of an hour. The runs of the tool are all there.
	var n int
	if err := r.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE artifact_id=? AND kind=?`, id, ActivityNote).Scan(&n); err != nil || n != maxNotesPerHour {
		t.Fatalf("the rows of the notes: %d (err %v), want %d", n, err, maxNotesPerHour)
	}
	if err := r.st.DB().QueryRow(`SELECT count(*) FROM app_activity WHERE artifact_id=? AND kind=?`, id, ActivityToolRun).Scan(&n); err != nil || n != maxNotesPerHour/maxToolNotes+1 {
		t.Fatalf("the rows of the runs: %d (err %v)", n, err)
	}
}

// newRunsRig makes the rig. It gives the id of the designs app, which the agent ellis owns.
func newRunsRig(t *testing.T, secrets ...string) (*runsRig, string) {
	t.Helper()
	r := &runsRig{supRig: newSupRig(t, testSupOptions(), false), jobs: fakeJobs{}}
	r.sup.SetLocalURL(rigURL)
	owners := map[string]string{"agt_ellis": "ellis", "agt_ops": "ops"}
	for _, j := range runJobs {
		if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at) VALUES (?,?,?,?,?,?,?)`,
			j.id, "ws1", j.name, "agents/"+strings.Split(j.name, "/")[0], j.kind, j.owner, "2026-12-19T10:00:00Z"); err != nil {
			t.Fatal(err)
		}
		r.jobs[j.id] = &workspaces.JobRow{ID: j.id, WorkspaceID: "ws1", Name: j.name, Kind: j.kind, OwnerID: j.owner, OwnerName: owners[j.owner]}
	}
	r.apps.WithAgents(r.jobs)
	change := func(m map[string]any) {}
	if len(secrets) > 0 {
		change = withSecrets(secrets...)
	}
	v, err := saveAs(r.appServices, "ws1", "designs", withFile(designsFiles(), "trebi.json", withManifest(t, designsManifest, change)), ellisOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return r, v.ArtifactID
}

// ownerRun is the caller of a run of the agent ellis.
func ownerRun() Caller {
	return Caller{RunID: "run-1", JobID: "agt_ellis", WorkspaceID: "ws1"}
}

// TestToolLaunchDeno proves that a Deno tool can read and write the folder of its caller, and that a tool of uv does not change.
func TestToolLaunchDeno(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	uv, _, err := r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "/work")
	if dir := home.AppVersionDir(id, 1); err != nil || !slices.Equal(uv.Argv[1:], []string{"run", "--frozen", "--project", dir, "designs"}) {
		t.Fatalf("the uv launch with a work folder: %+v %v", uv, err)
	}
	d := NewDeno(newFakeDeno(t), home.DenoDir())
	r.apps.tc.Deno, r.sup.tc.Deno = d, d
	manifest := withManifest(t, designsManifest, func(m map[string]any) {
		m["runtime"] = map[string]any{"deno": map[string]any{}}
		m["tools"].([]any)[0].(map[string]any)["script"] = "src/cli.ts"
	})
	files := map[string]string{
		"trebi.json": manifest, "web/index.html": designsFiles()["web/index.html"], "skill/SKILL.md": designsFiles()["skill/SKILL.md"],
		"deno.json": "{}\n", "deno.lock": `{"version":"5"}`, "src/cli.ts": "export {};\n",
	}
	v, err := saveAs(r.appServices, "ws1", "designs", files, ellisOrigin)
	if err != nil {
		t.Fatal(err)
	}
	l, _, err := r.apps.ToolLaunch(ctx, id, "designs", ownerRun(), "/work")
	if err != nil {
		t.Fatal(err)
	}
	dir, data, tmp := home.AppVersionDir(id, v.N), home.AppDataDir(id), home.AppTmpDir(id)
	for _, want := range []string{"--allow-read=" + dir + "," + data + "," + tmp + ",/work", "--allow-write=" + data + "," + tmp + ",/work"} {
		if !slices.Contains(l.Argv, want) {
			t.Errorf("the argv has no %s: %v", want, l.Argv)
		}
	}
}

func TestAppActionRecordsHint(t *testing.T) {
	r, _ := newRunsRig(t)
	r.withRecords(t)
	files := map[string]string{"trebi.json": recordsManifest, "index.html": "<!doctype html><title>Notes</title>"}
	if _, err := saveAs(r.appServices, "ws1", "notes", files, ellisOrigin); err != nil {
		t.Fatal(err)
	}
	actions, err := r.apps.RunActions(context.Background(), "ws1", "agt_ellis")
	want := "Notes app: Read and write its records with `trebi app records list|get|add|change|remove notes <type>`. Types: note. List what the app can do with `trebi app ops notes`, and run one with `trebi app call notes <op>`."
	if err != nil || len(actions) != 2 || actions[1].Hint != want {
		t.Fatalf("the actions of a records app: %+v %v", actions, err)
	}
}
