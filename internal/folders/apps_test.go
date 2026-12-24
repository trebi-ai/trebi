package folders_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/folders"
)

const claudeOtherFixture = `{
  "theme": "dark",
  "hooks": {
    "Notification": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "terminal-notifier"
          }
        ]
      }
    ],
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "oversire session-start"
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": "toolbed session-start"
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": ": agent-visor-hook=1:observed-sessions; '/opt/visor' 'hook' 'claude'"
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": "orca session-start"
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": "afplay /System/Library/Sounds/Glass.aiff"
          }
        ]
      }
    ]
  }
}
`

func TestAppsKeepOtherEntries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	writeFile(t, path, claudeOtherFixture)
	apps := newTestApps(t, folders.AppsOptions{Homes: map[folders.AppName]string{folders.AppClaude: dir}})

	cmd := apps.Command(folders.AppClaude)
	if !strings.Contains(cmd, "agent-visor-hook=1:trebi-folders;") || !strings.Contains(cmd, "'--app' 'claude'") {
		t.Fatalf("command = %s", cmd)
	}
	before := hookGroups(t, path, "SessionStart")
	notification := hookGroups(t, path, "Notification")

	app, err := apps.Set(ctx, folders.AppClaude, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if app.State != folders.AppOn {
		t.Fatalf("state = %s, want on", app.State)
	}
	after := hookGroups(t, path, "SessionStart")
	if len(after) != len(before)+1 {
		t.Fatalf("SessionStart groups = %d, want %d", len(after), len(before)+1)
	}
	for i := range before {
		if string(before[i]) != string(after[i]) {
			t.Fatalf("group %d changed:\nbefore %s\nafter  %s", i, before[i], after[i])
		}
	}
	last := after[len(after)-1]
	if !strings.Contains(string(last), cmd) {
		t.Fatalf("last group %s lacks command %s", last, cmd)
	}
	if got := hookGroups(t, path, "Notification"); !reflect.DeepEqual(got, notification) {
		t.Fatalf("Notification changed: %s", got)
	}

	if _, err := apps.Set(ctx, folders.AppClaude, false, false); err != nil {
		t.Fatal(err)
	}
	var want, got any
	back, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(claudeOtherFixture), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(back, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remove did not restore the fixture:\n%s", back)
	}
}

func TestAppsInstallTwice(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "settings.json"), "{}\n")
	apps := newTestApps(t, folders.AppsOptions{Homes: map[folders.AppName]string{folders.AppClaude: dir}})
	if _, err := apps.Set(ctx, folders.AppClaude, true, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Set(ctx, folders.AppClaude, true, false); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("second install changed the file")
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(old) {
		t.Fatalf("second install wrote the file: mtime %v, want %v", st.ModTime(), old)
	}
}

func TestAppsPromptEvent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	writeFile(t, path, `{
  "hooks": {
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "echo hi"
          }
        ]
      }
    ]
  }
}
`)
	apps := newTestApps(t, folders.AppsOptions{Homes: map[folders.AppName]string{folders.AppClaude: dir}})
	if _, err := apps.Set(ctx, folders.AppClaude, true, true); err != nil {
		t.Fatal(err)
	}
	list, err := apps.List(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	app := findApp(t, list, folders.AppClaude)
	if app.State != folders.AppOn || !reflect.DeepEqual(app.Events, []string{"SessionStart", "UserPromptSubmit"}) {
		t.Fatalf("with prompt = %+v", app)
	}
	if cmds := hookCommands(t, path, "UserPromptSubmit"); len(cmds) != 2 || cmds[0] != "echo hi" || cmds[1] != apps.Command(folders.AppClaude) {
		t.Fatalf("prompt commands = %v", cmds)
	}

	changed, err := apps.Sync(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(changed, []folders.AppName{folders.AppClaude}) {
		t.Fatalf("changed = %v", changed)
	}
	list, err = apps.List(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	app = findApp(t, list, folders.AppClaude)
	if app.State != folders.AppOn || !reflect.DeepEqual(app.Events, []string{"SessionStart"}) {
		t.Fatalf("without prompt = %+v", app)
	}
	if cmds := hookCommands(t, path, "UserPromptSubmit"); len(cmds) != 1 || cmds[0] != "echo hi" {
		t.Fatalf("prompt commands after sync = %v", cmds)
	}
}

func TestAppsOtherTag(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	otherHome := ": agent-visor-hook=1:trebi-folders-otherhome; '/old/trebi' 'workspace' 'folders' 'hook' '--app' 'claude'"
	observed := ": agent-visor-hook=1:observed-sessions; '/opt/visor' 'hook' 'claude'"
	writeFile(t, path, `{
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "`+strings.ReplaceAll(otherHome, `"`, `\"`)+`"
          },
          {
            "type": "command",
            "command": "`+strings.ReplaceAll(observed, `"`, `\"`)+`"
          }
        ]
      }
    ]
  }
}
`)
	home := t.TempDir()
	apps := newTestApps(t, folders.AppsOptions{
		Homes: map[folders.AppName]string{folders.AppClaude: dir}, TrebiHome: home,
	})
	if _, err := apps.Set(ctx, folders.AppClaude, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Sync(ctx, false); err != nil {
		t.Fatal(err)
	}
	cmds := hookCommands(t, path, "SessionStart")
	joined := strings.Join(cmds, "\n")
	if !strings.Contains(joined, otherHome) || !strings.Contains(joined, observed) || !strings.Contains(joined, apps.Command(folders.AppClaude)) {
		t.Fatalf("commands after sync = %v", cmds)
	}
	if _, err := apps.Set(ctx, folders.AppClaude, false, false); err != nil {
		t.Fatal(err)
	}
	cmds = hookCommands(t, path, "SessionStart")
	joined = strings.Join(cmds, "\n")
	if !strings.Contains(joined, otherHome) || !strings.Contains(joined, observed) {
		t.Fatalf("other tags removed: %v", cmds)
	}
	if len(cmds) != 2 {
		t.Fatalf("commands after remove = %v", cmds)
	}
}

func TestAppsSymlinkConfig(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	realDir := t.TempDir()
	target := filepath.Join(realDir, "settings.json")
	writeFile(t, target, "{}\n")
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	apps := newTestApps(t, folders.AppsOptions{Homes: map[folders.AppName]string{folders.AppClaude: dir}})
	if _, err := apps.Set(ctx, folders.AppClaude, true, false); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("settings.json is no longer a symlink")
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Fatalf("readlink = %q, %v", got, err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), apps.Command(folders.AppClaude)) {
		t.Fatalf("target lacks the command:\n%s", data)
	}
}

func TestAppsBadJSON(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	bad := "{not json\n"
	writeFile(t, path, bad)
	apps := newTestApps(t, folders.AppsOptions{Homes: map[folders.AppName]string{folders.AppClaude: dir}})
	if _, err := apps.Set(ctx, folders.AppClaude, true, false); err == nil {
		t.Fatal("set on bad JSON must fail")
	}
	if _, err := apps.List(ctx, false); err == nil {
		t.Fatal("list on bad JSON must fail")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != bad {
		t.Fatalf("bad file changed: %q", data)
	}
}

func TestFirstLinkTurnsAppsOn(t *testing.T) {
	ctx := context.Background()
	claudeDir := t.TempDir()
	codexDir := t.TempDir()
	apps := newTestApps(t, folders.AppsOptions{
		Homes: map[folders.AppName]string{folders.AppClaude: claudeDir, folders.AppCodex: codexDir},
	})
	f := newFixture(t)
	f.svc = folders.New(f.st, f.ws, f.jr, apps)
	if _, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"}); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Apps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := findApp(t, list, folders.AppClaude); got.State != folders.AppOn {
		t.Fatalf("claude after first link = %+v", got)
	}
	if got := findApp(t, list, folders.AppCodex); got.State != folders.AppUntrusted {
		t.Fatalf("codex after first link = %+v", got)
	}

	// With the flag present, a new link leaves the apps off.
	claudeDir2 := t.TempDir()
	codexDir2 := t.TempDir()
	apps2 := newTestApps(t, folders.AppsOptions{
		Homes: map[folders.AppName]string{folders.AppClaude: claudeDir2, folders.AppCodex: codexDir2},
	})
	f2 := newFixture(t)
	if err := f2.st.SetFlag("folders.apps_set", "1"); err != nil {
		t.Fatal(err)
	}
	f2.svc = folders.New(f2.st, f2.ws, f2.jr, apps2)
	if _, err := f2.svc.Add(ctx, f2.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"}); err != nil {
		t.Fatal(err)
	}
	list, err = f2.svc.Apps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := findApp(t, list, folders.AppClaude); got.State != folders.AppOff || got.Found != true {
		t.Fatalf("claude with flag = %+v", got)
	}
	if got := findApp(t, list, folders.AppCodex); got.State != folders.AppOff {
		t.Fatalf("codex with flag = %+v", got)
	}
}

func newTestApps(t *testing.T, o folders.AppsOptions) *folders.Apps {
	t.Helper()
	if o.Exe == "" {
		o.Exe = "/usr/local/bin/trebi"
	}
	apps, err := folders.NewApps(o)
	if err != nil {
		t.Fatal(err)
	}
	return apps
}

func findApp(t *testing.T, list []folders.App, name folders.AppName) folders.App {
	t.Helper()
	for _, app := range list {
		if app.Name == name {
			return app
		}
	}
	t.Fatalf("app %s not in list %+v", name, list)
	return folders.App{}
}

func hookGroups(t *testing.T, path, event string) []json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	return root.Hooks[event]
}

func hookCommands(t *testing.T, path, event string) []string {
	t.Helper()
	groups := hookGroups(t, path, event)
	var out []string
	for _, raw := range groups {
		var g struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(raw, &g); err != nil {
			t.Fatal(err)
		}
		for _, h := range g.Hooks {
			out = append(out, h.Command)
		}
	}
	return out
}
