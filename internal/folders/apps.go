package folders

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	agentvisorhooks "github.com/trebi-ai/agent-visor/hooks"
	agentwire "github.com/trebi-ai/agent-wire"
)

// AppName is one AI app that can get the linked-folder text.
type AppName string

// The AI apps. Gemini CLI has no session start step.
const (
	AppClaude AppName = "claude"
	AppCodex  AppName = "codex"
	AppGemini AppName = "gemini"
)

// AppState is the state of the session start step of one app.
type AppState string

// App states.
const (
	AppOn          AppState = "on"
	AppOff         AppState = "off"
	AppOutdated    AppState = "outdated"
	AppUntrusted   AppState = "untrusted"
	AppUnsupported AppState = "unsupported"
)

// App is one AI app and the state of its session start step.
type App struct {
	Name   AppName  `json:"name"`
	Label  string   `json:"label"`
	State  AppState `json:"state"`
	File   string   `json:"file"`
	Found  bool     `json:"found"`
	Events []string `json:"events"`
}

// AppsOptions configures the session start steps of the AI apps.
type AppsOptions struct {
	Homes     map[AppName]string // vendor homes; empty = CLAUDE_CONFIG_DIR / CODEX_HOME, else ~/.claude, ~/.codex
	Exe       string             // absolute trebi path; "" = os.Executable
	TrebiHome string             // home.Base(); adds --home to the command when not the default
}

// Apps owns the session start step of Claude Code and Codex.
type Apps struct {
	homes     map[AppName]string
	exe       string
	trebiHome string
	tag       string
	log       *slog.Logger
}

const (
	appMarkerPrefix = ": agent-visor-hook="
	appTagDefault   = "trebi-folders"
	appTagPrefix    = "trebi-folders-"
)

var appNames = []AppName{AppClaude, AppCodex, AppGemini} //nolint:gochecknoglobals // static table, never mutated

// NewApps builds the session start steps of the AI apps.
func NewApps(o AppsOptions) (*Apps, error) {
	exe := o.Exe
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return nil, fmt.Errorf("folder apps: executable: %w", err)
		}
	}
	if !filepath.IsAbs(exe) {
		return nil, fmt.Errorf("%w: trebi path %q is not absolute", agentvisorhooks.ErrCommand, exe)
	}
	tag := appTag(o.TrebiHome)
	return &Apps{
		homes: resolveAppHomes(o.Homes), exe: exe, trebiHome: o.TrebiHome, tag: tag,
		log: slog.Default().With("source", "folders"),
	}, nil
}

// appNameOf gives the name, label, and harness of one app.
func appNameOf(name AppName) (label, harness string, ok bool) {
	switch name {
	case AppClaude:
		return "Claude Code", string(AppClaude), true
	case AppCodex:
		return "Codex", string(AppCodex), true
	case AppGemini:
		return "Gemini CLI", string(AppGemini), true
	}
	return "", "", false
}

// resolveAppHomes fills the vendor homes of Claude Code and Codex.
func resolveAppHomes(overrides map[AppName]string) map[AppName]string {
	userHome, _ := os.UserHomeDir()
	pick := func(name AppName, env, dir string) string {
		if v := strings.TrimSpace(overrides[name]); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
		if userHome == "" {
			return ""
		}
		return filepath.Join(userHome, dir)
	}
	return map[AppName]string{
		AppClaude: pick(AppClaude, "CLAUDE_CONFIG_DIR", ".claude"),
		AppCodex:  pick(AppCodex, "CODEX_HOME", ".codex"),
	}
}

// appTag gives the installer tag of a Trebi home.
func appTag(trebiHome string) string {
	def := ""
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		def = filepath.Join(h, ".trebi")
	}
	if trebiHome == "" || (def != "" && filepath.Clean(trebiHome) == filepath.Clean(def)) {
		return appTagDefault
	}
	sum := sha256.Sum256([]byte(filepath.Clean(trebiHome)))
	return appTagPrefix + hex.EncodeToString(sum[:])[:8]
}

// Command returns the hook command line of one app.
func (a *Apps) Command(name AppName) string {
	inst, err := a.installer(false)
	if err != nil {
		return ""
	}
	return inst.Command(string(name))
}

// List gives the apps in order: Claude Code, Codex, Gemini CLI.
func (a *Apps) List(ctx context.Context, wantPrompt bool) ([]App, error) {
	out := make([]App, 0, len(appNames))
	for _, name := range appNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		app, err := a.appFor(name, wantPrompt)
		if err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, nil
}

// Set installs, updates, or removes the step of one app.
func (a *Apps) Set(ctx context.Context, name AppName, on, wantPrompt bool) (App, error) {
	if err := ctx.Err(); err != nil {
		return App{}, err
	}
	if _, _, ok := appNameOf(name); !ok {
		return App{}, fieldErr("app", "unknown app: "+string(name))
	}
	if name == AppGemini {
		return App{}, ErrUnsupported
	}
	label, harness, _ := appNameOf(name)
	dir := a.homes[name]
	if dir == "" || !dirExists(dir) {
		return App{}, &conflictError{msg: label + " is not on this machine."}
	}
	inst, err := a.installer(wantPrompt)
	if err != nil {
		return App{}, err
	}
	write := func() error {
		if on {
			return inst.Install(harness, dir)
		}
		return inst.Remove(harness, dir)
	}
	if err := write(); err != nil {
		return App{}, err
	}
	app, err := a.appFor(name, wantPrompt)
	if err != nil {
		return App{}, err
	}
	if !appMatches(app.State, on) {
		// A concurrent writer may have removed our entry; try once more.
		if err := write(); err != nil {
			return App{}, err
		}
		app, err = a.appFor(name, wantPrompt)
		if err != nil {
			return App{}, err
		}
	}
	return app, nil
}

// Sync rewrites our entries of the apps that are on or outdated. It never
// turns on an app that is off.
func (a *Apps) Sync(ctx context.Context, wantPrompt bool) (changed []AppName, err error) {
	inst, err := a.installer(wantPrompt)
	if err != nil {
		return nil, err
	}
	for _, name := range []AppName{AppClaude, AppCodex} {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		dir := a.homes[name]
		if dir == "" || !dirExists(dir) {
			continue
		}
		app, err := a.appFor(name, wantPrompt)
		if err != nil {
			return changed, err
		}
		if app.State != AppOn && app.State != AppOutdated {
			continue
		}
		before, _ := os.ReadFile(app.File) // a missing file reads as nil
		if err := inst.Install(string(name), dir); err != nil {
			return changed, err
		}
		after, _ := os.ReadFile(app.File) // the file exists after a good install
		if !bytes.Equal(before, after) {
			changed = append(changed, name)
		}
	}
	return changed, nil
}

// argv gives the hook command before the harness name.
func (a *Apps) argv() []string {
	argv := []string{a.exe, "workspace", "folders", "hook"}
	if a.tag != appTagDefault && a.trebiHome != "" {
		argv = append(argv, "--home", a.trebiHome)
	}
	return append(argv, "--app")
}

// installer builds the visor installer with the desired event set.
func (a *Apps) installer(wantPrompt bool) (*agentvisorhooks.Installer, error) {
	events := []string{agentwire.HookSessionStart}
	if wantPrompt {
		events = append(events, agentwire.HookUserPromptSubmit)
	}
	return agentvisorhooks.NewInstaller(a.tag, a.argv(), agentvisorhooks.WithEvents(events...))
}

// appFor reads the state of one app.
func (a *Apps) appFor(name AppName, wantPrompt bool) (App, error) {
	label, harness, ok := appNameOf(name)
	if !ok {
		return App{}, fieldErr("app", "unknown app: "+string(name))
	}
	app := App{Name: name, Label: label, Events: []string{}}
	if name == AppGemini {
		app.State = AppUnsupported
		return app, nil
	}
	recipe, ok := agentwire.Hooks(agentwire.Harness(harness))
	if !ok {
		app.State = AppUnsupported
		return app, nil
	}
	dir := a.homes[name]
	if dir != "" {
		app.Found = dirExists(dir)
		app.File = filepath.Join(dir, recipe.Config)
	}
	var cfg []byte
	if app.File != "" {
		data, err := os.ReadFile(app.File)
		if err == nil {
			cfg = data
		} else if !errors.Is(err, os.ErrNotExist) {
			return App{}, fmt.Errorf("read %s: %w", app.File, err)
		}
	}
	ours, err := a.scanOurs(cfg)
	if err != nil {
		if app.File != "" {
			return App{}, fmt.Errorf("read %s: %w", app.File, err)
		}
		return App{}, err
	}
	app.Events = appEvents(recipe, ours)
	state, err := a.stateOf(name, app, ours, wantPrompt)
	if err != nil {
		return App{}, err
	}
	app.State = state
	return app, nil
}

// appEvents lists the events that hold an entry of this visor, in recipe order.
func appEvents(recipe agentwire.HookRecipe, ours map[string][]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, e := range recipe.Events {
		if len(ours[e.Name]) > 0 {
			out = append(out, e.Name)
			seen[e.Name] = true
		}
	}
	extras := make([]string, 0, len(ours))
	for name := range ours {
		if !seen[name] && len(ours[name]) > 0 {
			extras = append(extras, name)
		}
	}
	slices.Sort(extras)
	return append(out, extras...)
}

// stateOf compares our entries with the current command and event set.
func (a *Apps) stateOf(name AppName, app App, ours map[string][]string, wantPrompt bool) (AppState, error) { //nolint:gocyclo // one branch per hook state
	total := 0
	for _, cmds := range ours {
		total += len(cmds)
	}
	if total == 0 {
		return AppOff, nil
	}
	desired := map[string]bool{agentwire.HookSessionStart: true}
	if wantPrompt {
		desired[agentwire.HookUserPromptSubmit] = true
	}
	cmd := a.Command(name)
	outdated := false
	for event, cmds := range ours {
		if !desired[event] {
			outdated = true
			continue
		}
		matching := 0
		for _, c := range cmds {
			if c == cmd {
				matching++
			}
		}
		if len(cmds) != 1 || matching != 1 {
			outdated = true
		}
	}
	for event := range desired {
		if len(ours[event]) == 0 {
			outdated = true
		}
	}
	if outdated {
		return AppOutdated, nil
	}
	if name == AppCodex && app.File != "" {
		inst, err := a.installer(wantPrompt)
		if err != nil {
			return "", err
		}
		st, err := inst.Status(string(name), a.homes[name])
		if err != nil {
			return "", err
		}
		switch st {
		case agentvisorhooks.StateUntrusted:
			return AppUntrusted, nil
		case agentvisorhooks.StateInstalled:
			return AppOn, nil
		default:
			return AppOutdated, nil
		}
	}
	return AppOn, nil
}

// scanOurs gives, per hook event, the commands of this visor's tag.
func (a *Apps) scanOurs(cfg []byte) (map[string][]string, error) {
	out := map[string][]string{}
	if len(bytes.TrimSpace(cfg)) == 0 {
		return out, nil
	}
	var root struct {
		Hooks map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(cfg, &root); err != nil {
		return nil, err
	}
	for event, raw := range root.Hooks {
		if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
			continue
		}
		var groups []struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, fmt.Errorf("hooks.%s: %w", event, err)
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if a.ownsCommand(h.Command) {
					out[event] = append(out[event], h.Command)
				}
			}
		}
	}
	return out, nil
}

// ownsCommand reports whether cmd carries the marker of this visor's tag.
func (a *Apps) ownsCommand(cmd string) bool {
	rest, found := strings.CutPrefix(strings.TrimSpace(cmd), appMarkerPrefix)
	if !found {
		return false
	}
	head, _, found := strings.Cut(rest, ";")
	if !found {
		return false
	}
	_, tag, found := strings.Cut(head, ":")
	return found && tag == a.tag
}

// appMatches reports whether state is the expected result of a Set.
func appMatches(state AppState, on bool) bool {
	if !on {
		return state == AppOff
	}
	return state == AppOn || state == AppUntrusted
}

func dirExists(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
