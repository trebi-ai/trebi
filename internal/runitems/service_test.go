package runitems_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runitems"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// bed counts the scans of the real toolbed service.
type bed struct {
	*toolbed.Service
	scans int
}

func (b *bed) ScanSkills(ctx context.Context) (atb.SkillScan, error) {
	b.scans++
	return b.Service.ScanSkills(ctx)
}

type fixture struct {
	t      *testing.T
	home   string
	cfg    *config.Config
	st     *store.Store
	bed    *bed
	logins *connectors.Service
	skills *skills.Service
	svc    *runitems.Service
}

func (f *fixture) write(rel, text string) {
	f.t.Helper()
	p := filepath.Join(f.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) list() runitems.List {
	f.t.Helper()
	l, err := f.svc.List(f.t.Context(), false)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f *fixture) item(name string) runitems.Item {
	f.t.Helper()
	l := f.list()
	for _, it := range l.Items {
		if it.Name == name {
			return it
		}
	}
	f.t.Fatalf("no item %q in %+v", name, l.Items)
	return runitems.Item{}
}

func (f *fixture) set(changes ...runitems.Change) runitems.SetResult {
	f.t.Helper()
	res, err := f.svc.Set(f.t.Context(), changes)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func TestScan(t *testing.T) {
	f := newFixture(t)
	f.write(".claude/skills/review/SKILL.md", skillMD("review", "Read a change."))
	f.write(".codex/skills/review/SKILL.md", skillMD("review", "Read a change."))
	f.write(".toolbed/skills/spare/SKILL.md", skillMD("spare", "Kept."))
	f.write(".trebi/skills/vnc/SKILL.md", skillMD("vnc", "See a screen."))
	if err := os.Symlink(filepath.Join(f.home, ".trebi/skills/vnc"), filepath.Join(f.home, ".claude/skills/vnc")); err != nil {
		t.Fatal(err)
	}
	f.write(".claude/CLAUDE.md", "## Commits\nShort.\n")
	f.write(".codex/AGENTS.md", "## Commits\nLong.\n")
	f.write(".claude.json", `{"mcpServers":{"trebi":{"command":"trebi"},"docs":{"type":"http","url":"https://docs.dev/mcp"},"files":{"command":"npx","args":["files","--mode","fast","-phunter2"]}}}`)
	f.write(".codex/config.toml", "[mcp_servers.off]\ncommand = \"srv\"\nenabled = false\n")
	f.write(".config/opencode/opencode.json", `{"mcp":{"both":{"type":"local","command":["old"]},"json":{"type":"local","command":["srv","--token","x"]},
		"stopped":{"type":"local","command":["srv"]},"bad":7}}`)
	f.write(".config/opencode/opencode.jsonc", `{"mcp":{ // two servers
		"both":{"type":"local","command":["new"]},"stopped":{"enabled":false},}}`)
	f.write(".cursor/mcp.json", `{"mcpServers": broken marker-text`)

	for name, want := range map[string]runitems.Item{
		"review":  {Kind: runitems.KindSkill, Origin: "machine", Description: "Read a change.", FoundIn: []string{"claude", "opencode", "codex"}, On: true, RunsOn: "All harnesses"},
		"spare":   {Kind: runitems.KindSkill, Origin: "machine", Description: "Kept.", Source: "Toolbed, not in a harness", FoundIn: []string{}, Kept: true, RunsOn: "Off"},
		"vnc":     {Kind: runitems.KindSkill, Origin: "trebi", Description: "See a screen.", Source: "Added for runs", FoundIn: []string{}, On: true, RunsOn: "All harnesses", Removable: true},
		"Commits": {Kind: runitems.KindInstruction, Origin: "machine", Description: "Short.", FoundIn: []string{"claude", "codex"}, On: true, RunsOn: "All harnesses", Instruction: &runitems.ItemInstruction{Lines: 1}},
		"docs":    {Kind: runitems.KindMCP, Origin: "machine", FoundIn: []string{"claude"}, On: true, RunsOn: "All harnesses", MCP: &runitems.ItemMCP{Transport: "http", Address: "https://docs.dev/mcp", Login: runitems.LoginNone}},
		"files":   {Kind: runitems.KindMCP, Origin: "machine", FoundIn: []string{"claude"}, On: true, RunsOn: "All harnesses", MCP: &runitems.ItemMCP{Transport: "stdio", Address: "npx files --mode … -p…", Login: runitems.LoginNone}},
		"both":    {Kind: runitems.KindMCP, Origin: "machine", FoundIn: []string{"opencode"}, On: true, RunsOn: "All harnesses", MCP: &runitems.ItemMCP{Transport: "stdio", Address: "new", Login: runitems.LoginNone}},
		"json":    {Kind: runitems.KindMCP, Origin: "machine", FoundIn: []string{"opencode"}, On: true, RunsOn: "All harnesses", MCP: &runitems.ItemMCP{Transport: "stdio", Address: "srv --token …", HasKey: true, Login: runitems.LoginNone}},
	} {
		got := f.item(name)
		want.ID, want.Name, want.Exceptions, want.OnHarnesses = got.ID, name, map[string]bool{}, []string{}
		if want.On {
			want.OnHarnesses = []string{"claude", "codex", "cursor"}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
		}
	}
	l := f.list()
	if len(l.Items) != 8 {
		t.Errorf("got %d items, want 8: %+v", len(l.Items), l.Items)
	}
	if len(l.Errors) != 1 || l.Errors[0].Harness != "cursor" || strings.Contains(l.Errors[0].Message, "marker") {
		t.Errorf("errors = %+v", l.Errors)
	}
	if len(l.Harnesses) != 3 || !l.Harnesses[0].Default || l.Harnesses[0].Instructions != "found" || l.Harnesses[2].Instructions != "unsupported" ||
		len(l.Harnesses[0].LoadsItself) != 0 || len(l.Harnesses[2].LoadsItself) != 3 {
		t.Errorf("harnesses = %+v", l.Harnesses)
	}
	d, err := f.svc.Get(t.Context(), f.item("Commits").ID)
	if err != nil || d.Text != "Short." || len(d.Variants) != 2 || d.Variants[1].Text != "Long." {
		t.Errorf("detail = %+v, %v", d, err)
	}

	if f.bed.scans != 1 {
		t.Errorf("no change gave %d scans", f.bed.scans)
	}
	f.write(".codex/skills/new/SKILL.md", skillMD("new", "New."))
	if it := f.item("new"); !it.New || f.item("review").New || f.bed.scans != 2 {
		t.Errorf("new = %+v, scans = %d", it, f.bed.scans)
	}
	if err := f.svc.Seen(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if l := f.list(); f.item("new").New || !l.Reviewed || l.Attention != (runitems.Attention{}) {
		t.Errorf("after the visit: %+v", l.Attention)
	}
}

func TestChoices(t *testing.T) {
	f := newFixture(t)
	f.write(".claude/skills/review/SKILL.md", skillMD("review", "Read a change."))
	f.write(".claude/skills/plan/SKILL.md", skillMD("plan", "Plan."))
	yes, no := true, false
	id := f.item("review").ID
	check := func(step string, on bool, except map[string]bool, runsOn string) {
		t.Helper()
		it := f.item("review")
		if it.On != on || !reflect.DeepEqual(it.Exceptions, except) || it.RunsOn != runsOn {
			t.Fatalf("%s: on %v, exceptions %v, %q", step, it.On, it.Exceptions, it.RunsOn)
		}
	}
	check("default", true, map[string]bool{}, "All harnesses")
	first := f.set(runitems.Change{ID: id, Harness: "codex", On: &no}, runitems.Change{ID: f.item("plan").ID, On: &no})
	check("exception", true, map[string]bool{"codex": false}, "All but Codex")
	f.set(runitems.Change{ID: id, On: &no, Exceptions: &map[string]bool{"codex": true, "cursor": false}})
	check("replaced", false, map[string]bool{"codex": true}, "Only Codex")
	f.set(runitems.Change{ID: id, Harness: "codex"})
	check("no exception", false, map[string]bool{}, "Off")
	f.set(runitems.Change{ID: id, Harness: "claude", On: &yes}, runitems.Change{ID: id, On: &yes})
	check("equal to the choice", true, map[string]bool{}, "All harnesses")
	f.set(first.Undo...)
	check("undo", true, map[string]bool{}, "All harnesses")
	if it := f.item("plan"); !it.On {
		t.Fatalf("undo of plan: %+v", it)
	}

	for name, tc := range map[string]struct {
		change runitems.Change
		want   error
	}{
		"unknown item":           {runitems.Change{ID: "skill_x", On: &no}, runitems.ErrNotFound},
		"unknown harness":        {runitems.Change{ID: id, Harness: "nope", On: &no}, runitems.ErrInvalid},
		"unknown exception":      {runitems.Change{ID: id, Exceptions: &map[string]bool{"nope": true}}, runitems.ErrInvalid},
		"nothing":                {runitems.Change{ID: id}, runitems.ErrInvalid},
		"harness and exceptions": {runitems.Change{ID: id, Harness: "codex", Exceptions: &map[string]bool{}}, runitems.ErrInvalid},
	} {
		if _, err := f.svc.Set(t.Context(), []runitems.Change{{ID: id, On: &no}, tc.change}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		check(name, true, map[string]bool{}, "All harnesses")
	}
}

func TestRenamedSection(t *testing.T) {
	f := newFixture(t)
	no := false
	f.write(".claude/CLAUDE.md", "## Commits\nShort.\n## Tests\nRun them.\n")
	f.set(runitems.Change{ID: f.item("Commits").ID, On: &no}, runitems.Change{ID: f.item("Tests").ID, On: &no})
	f.write(".claude/CLAUDE.md", "## Commit messages\nShort.\n## One\nRun them.\n## Two\nRun them.\n")
	if it := f.item("Commit messages"); it.On || it.New {
		t.Errorf("the choice did not move: %+v", it)
	}
	if !f.item("One").On || !f.item("Two").On {
		t.Error("two equal texts got a choice")
	}
}

func TestOwnItems(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.write(".claude/CLAUDE.md", "## Commits\nShort.\n")
	f.write("src/plan/SKILL.md", skillMD("plan", "Plan."))
	add := func(kind runitems.Kind, name, source string) (runitems.Detail, error) {
		return f.svc.Add(ctx, runitems.AddRequest{Kind: kind, Name: name, Source: source})
	}
	for name, tc := range map[string]struct {
		kind         runitems.Kind
		name, source string
		field        string
	}{
		"kind":         {"tool", "a", "b", "kind"},
		"name":         {runitems.KindMCP, " ", "npx a", "name"},
		"server name":  {runitems.KindMCP, "my.docs", "npx a", "name"},
		"skill name":   {runitems.KindSkill, "My skill", filepath.Join(f.home, "src/plan"), "name"},
		"source":       {runitems.KindInstruction, "a", "", "source"},
		"no skill":     {runitems.KindSkill, "a", filepath.Join(f.home, "src"), "source"},
		"option":       {runitems.KindSkill, "a", "--upload-pack=x", "source"},
		"program":      {runitems.KindSkill, "a", "ext::sh -c x", "source"},
		"git option":   {runitems.KindSkill, "a", "ssh://-oProxyCommand=x/repo", "source"},
		"file link":    {runitems.KindSkill, "a", "file:///tmp/repo", "source"},
		"http link":    {runitems.KindSkill, "a", "http://a.dev/repo", "source"},
		"ssh password": {runitems.KindSkill, "a", "ssh://git:hunter2@a.dev/repo", "source"},
		"link key":     {runitems.KindSkill, "a", "https://hunter2@a.dev/repo", "source"},
		"key address":  {runitems.KindMCP, "a", "https://a.dev/mcp?token=x", "source"},
		"key command":  {runitems.KindMCP, "a", "srv --api-key short", "source"},
		"dsn":          {runitems.KindMCP, "a", "srv --dsn root:hunter2@tcp(db)/app", "source"},
		"dsn word":     {runitems.KindMCP, "a", "srv postgres://root:hunter2@db/app", "source"},
		"query word":   {runitems.KindMCP, "a", "srv https://a.dev/mcp?token=hunter2", "source"},
		"dsn driver":   {runitems.KindMCP, "a", "srv jdbc:postgres://root:hunter2@db/app", "source"},
		"header word":  {runitems.KindMCP, "a", `sh -c "srv 'Authorization: hunter2'"`, "source"},
		"quote":        {runitems.KindMCP, "a", "srv 'x", "source"},
		"key env word": {runitems.KindMCP, "a", "env A_TOKEN=short srv", "source"},
	} {
		_, err := add(tc.kind, tc.name, tc.source)
		var fe *runitems.FieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: %v, want field %s", name, err, tc.field)
		}
	}
	for _, r := range [][3]string{
		{"skill", "plan", filepath.Join(f.home, "src/plan")}, {"mcp", "docs", "https://docs.dev/mcp"},
		{"mcp", "files", `npx files "/my docs" --mode fast --transport stdio -phunter2 https://a.dev/@a/b`}, {"instruction", "Style", "No emoji."},
	} {
		d, err := add(runitems.Kind(r[0]), r[1], r[2])
		if err != nil || d.Origin != "trebi" || d.Source != "Added for runs" || !d.On || !d.Removable {
			t.Fatalf("add %v: %+v, %v", r, d, err)
		}
		if d.MCP != nil && d.MCP.HasKey {
			t.Errorf("add %v: has a key", r)
		}
		if _, err := add(runitems.Kind(r[0]), r[1], r[2]); !errors.Is(err, runitems.ErrNameTaken) {
			t.Errorf("second %v: %v", r, err)
		}
	}

	c, err := f.svc.Copy(ctx, f.item("Commits").ID, "")
	if err != nil || c.Copy.Name != "Commits (copy)" || c.Copy.Source != "Your copy for runs" || c.Copy.Text != "Short." || !c.Copy.On || c.Original.On {
		t.Fatalf("copy = %+v, %v", c, err)
	}
	if _, err := f.svc.Edit(ctx, c.Copy.ID, "Long.", "old"); !errors.Is(err, runitems.ErrChanged) {
		t.Errorf("edit with an old hash: %v", err)
	}
	d, err := f.svc.Edit(ctx, c.Copy.ID, "Long.\nAnd clear.", c.Copy.Hash)
	if err != nil || d.Text != "Long.\nAnd clear." || d.Instruction.Lines != 2 {
		t.Errorf("edit = %+v, %v", d, err)
	}
	machine := f.item("Commits").ID
	if _, err := f.svc.Edit(ctx, machine, "x", ""); !errors.Is(err, runitems.ErrLocked) {
		t.Errorf("edit of a machine item: %v", err)
	}
	if err := f.svc.Remove(ctx, machine); !errors.Is(err, runitems.ErrLocked) {
		t.Errorf("removal of a machine item: %v", err)
	}
	for _, name := range []string{"plan", "docs", "files", "Style", "Commits (copy)"} {
		if err := f.svc.Remove(ctx, f.item(name).ID); err != nil {
			t.Errorf("remove %s: %v", name, err)
		}
	}
	if l := f.list(); len(l.Items) != 1 {
		t.Errorf("items after the removal: %+v", l.Items)
	}
	if b, err := os.ReadFile(filepath.Join(f.home, ".claude/CLAUDE.md")); err != nil || string(b) != "## Commits\nShort.\n" {
		t.Errorf("the harness file changed: %q, %v", b, err)
	}
}

// TestAddSkillLink proves that a run starts while git gets a skill, and that
// a git that hangs ends with the call.
func TestAddSkillLink(t *testing.T) {
	f := newFixture(t)
	f.write("bin/git", `#!/bin/sh
echo "$@" >> "$HOME/calls"
while [ ! -e "$HOME/go" ]; do sleep 0.02; done
for dir; do :; done
mkdir -p "$dir" && printf -- '---\nname: x\ndescription: From git.\n---\n' > "$dir/SKILL.md"
`)
	if err := os.Chmod(filepath.Join(f.home, "bin/git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(f.home, "bin")+":"+os.Getenv("PATH"))
	add := func(ctx context.Context, name, link string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := f.svc.Add(ctx, runitems.AddRequest{Kind: runitems.KindSkill, Name: name, Source: link})
			done <- err
		}()
		for {
			if b, _ := os.ReadFile(filepath.Join(f.home, "calls")); strings.Contains(string(b), link) {
				return done
			}
			select {
			case err := <-done:
				t.Fatalf("git did not start: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	stopped := add(ctx, "slow", "https://a.dev/slow")
	if _, err := f.svc.ForRun(t.Context(), "claude"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-stopped:
		if !errors.Is(err, runitems.ErrDownload) {
			t.Errorf("a stopped download: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the download did not stop")
	}

	done := add(t.Context(), "linked", "ssh://git@a.dev/repo")
	f.write("go", "")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if it := f.item("linked"); it.Description != "From git." || it.Source != "Added for runs" {
		t.Errorf("item = %+v", it)
	}
}

// One row that does not parse does not take the other items from a run.
func TestBadOwnRow(t *testing.T) {
	f := newFixture(t)
	f.write(".trebi/skills/vnc/SKILL.md", skillMD("vnc", "See a screen."))
	if _, err := f.st.DB().Exec(`INSERT INTO run_item_own (kind, name, body, created_at, updated_at) VALUES ('mcp', 'bad', '{', '', '')`); err != nil {
		t.Fatal(err)
	}
	if r := f.forRun("claude"); len(r.Skills) != 1 || len(r.MCP) != 0 {
		t.Errorf("run = %+v", r)
	}
}

// newFixture has Claude Code, Codex, and Cursor in a new user home.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	old := home.Base()
	home.SetBase(filepath.Join(dir, ".trebi"))
	t.Cleanup(func() { home.SetBase(old) })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	on := true
	f := &fixture{t: t, home: dir, st: st, cfg: &config.Config{}}
	f.cfg.Defaults.Command = "claude"
	f.cfg.Tools.Claude = &config.ToolPin{Enabled: &on}
	f.cfg.Tools.Codex = &config.ToolPin{Enabled: &on}
	f.cfg.Tools.Cursor = &config.ToolPin{Enabled: &on}
	for _, d := range []string{".claude", ".codex", ".cursor"} {
		f.write(d+"/.keep", "")
	}
	ws, sk := workspaces.New(st), skills.New(st)
	f.bed = &bed{Service: toolbed.New(st, toolbed.Options{Home: filepath.Join(dir, ".toolbed")})}
	f.logins = connectors.New(st, ws, sk)
	f.skills = sk
	f.svc = f.newService(nil)
	return f
}

func (f *fixture) newService(box runitems.AlertSink) *runitems.Service {
	return runitems.New(runitems.Options{
		Store: f.st, Config: func() *config.Config { return f.cfg },
		Skills: f.skills, Bed: f.bed, Logins: f.logins, Alerts: box,
	})
}

func skillMD(name, description string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name + "\n"
}
