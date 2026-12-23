// Package apps owns the apps of this machine. An app is an artifact whose
// trebi.json is an app description (schema trebi-app/1). The package checks
// the description, installs each version with uv or Bun, keeps the data folder of
// an app, and holds the rows of the apps table.
package apps

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	agentwire "github.com/trebi-ai/agent-wire"
	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// Manifest is the app description in trebi.json. ParseManifest checks it
// and sets its defaults.
type Manifest struct {
	Schema       string       `json:"schema"`
	Kind         string       `json:"kind"`
	Title        string       `json:"title"`
	Description  string       `json:"description,omitempty"`
	Design       DesignSpec   `json:"design,omitzero"`
	Entry        string       `json:"entry"`
	Icon         string       `json:"icon,omitempty"`
	Runtime      Runtime      `json:"runtime,omitempty"`
	Tools        []Tool       `json:"tools,omitempty"`
	Service      *ServiceSpec `json:"service,omitempty"`
	Data         DataSpec     `json:"data,omitempty"`
	Access       Access       `json:"access,omitempty"`
	Skill        string       `json:"skill,omitempty"`
	Capabilities Capabilities `json:"capabilities,omitempty"`
	Secrets      []string     `json:"secrets,omitempty"`
	Records      records.Spec `json:"records,omitzero"`
	Views        []ViewSpec   `json:"views,omitempty"`
	// Schedules says when Trebi runs a tool or calls the service.
	Schedules []ScheduleSpec `json:"schedules,omitempty"`
	// On says which events the app gets.
	On []OnSpec `json:"on,omitempty"`
	// Reminders says which dates of records send a notice.
	Reminders []ReminderSpec `json:"reminders,omitempty"`

	// skillNamed is true when the manifest sets skill. The default hides it else.
	skillNamed bool
}

// Runtime is the runtime of the code of an app: one of the two.
type Runtime struct {
	UV  *UVRuntime  `json:"uv,omitempty"`
	Bun *BunRuntime `json:"bun,omitempty"`
}

// BunRuntime names no version: Trebi runs its pinned Bun.
type BunRuntime struct {
	// Recent is package versions, <name>@<version>, that the app needs before they are minPackageAge old.
	Recent []string `json:"recent,omitempty"`
}

// RuntimeKind names a runtime.
type RuntimeKind string

// The runtimes of an app.
const (
	RuntimeUV   RuntimeKind = "uv"
	RuntimeBun  RuntimeKind = "bun"
)

// UVRuntime is the Python that uv installs for an app.
type UVRuntime struct {
	Python string `json:"python"` // a minor version of Python 3, such as 3.12
}

// Tool is one tool of an app that an agent runs. Script is a script of
// pyproject.toml for uv, and a module path for Bun.
type Tool struct {
	Name        string `json:"name"`
	Script      string `json:"script"`
	Description string `json:"description"`
	// Input is the JSON Schema of a call, and Effect is read, write (the default), or destructive.
	Input  json.RawMessage `json:"input,omitempty"`
	Effect string          `json:"effect,omitempty"`
}

// ServiceSpec is the service of an app. ParseManifest sets the defaults.
type ServiceSpec struct {
	Script string    `json:"script"`
	Start  StartMode `json:"start"`
	// IdleStop is set for start on_demand only. The JSON form leaves it out when it is zero, so the row of an app reads the same block again.
	IdleStop Duration      `json:"idle_stop,omitempty"`
	Restart  RestartPolicy `json:"restart"`
	Health   string        `json:"health"`
	Routes   []string      `json:"routes,omitempty"`

	// idleStopNamed is true when the manifest sets idle_stop. The default hides it else.
	idleStopNamed bool
}

// StartMode says when the service of an app runs.
type StartMode string

// RestartPolicy says when Trebi starts the service of an app again after it ends.
type RestartPolicy string

// Duration is a Go duration in JSON that also takes days, such as "30m" or "7d". It is at most 366 days.
type Duration time.Duration

// DataSpec is the data of an app: its database, and the folders of its data
// folder that the app address serves.
type DataSpec struct {
	Database string   `json:"database"`
	Serve    []string `json:"serve,omitempty"`
	// FilesMax is the most bytes of the uploaded files of the app. 0 is 2 GiB.
	FilesMax int64 `json:"files_max,omitempty"`
}

// Access says who can reach an app.
type Access string

// Capabilities is what the page of an app may use. Core checks each
// operation of the connector lists and each collection of the db block.
type Capabilities struct {
	Connectors struct {
		Read  []json.RawMessage `json:"read,omitempty"`
		Write []json.RawMessage `json:"write,omitempty"`
	} `json:"connectors,omitempty"`
	Ask  bool            `json:"ask,omitempty"`
	DB   json.RawMessage `json:"db,omitempty"`
	Chat *ChatSpec       `json:"chat,omitempty"`
	// Notify lets the app send notices to people.
	Notify *NotifySpec `json:"notify,omitempty"`
}

// ChatSpec is the chat of an app: the AI programs that a page can pick, or the agent whose choice it takes.
type ChatSpec struct {
	Options      []ChatOptionSpec `json:"options,omitempty"`
	Agent        string           `json:"agent,omitempty"`
	Default      *core.ChatChoice `json:"default,omitempty"`
	Instructions string           `json:"instructions,omitempty"`
	Tools        ChatTools        `json:"tools,omitempty"`
	Network      bool             `json:"network,omitempty"`
	DailyTokens  *int             `json:"daily_tokens,omitempty"`
	DailyTurns   int              `json:"daily_turns,omitempty"`
}

// ChatOptionSpec is one AI program of a chat.
type ChatOptionSpec struct {
	Harness string   `json:"harness"`
	Models  []string `json:"models,omitempty"`
	Efforts []string `json:"efforts,omitempty"`
}

// ChatTools says what the AI of a chat may do with the data of the app.
type ChatTools string

// The tool levels of a chat. An empty level is none.
const (
	ChatToolsNone   ChatTools = "none"
	ChatToolsRead   ChatTools = "read"
	ChatToolsChange ChatTools = "change"
)

// pyVersion is the major and minor number of a Python version.
type pyVersion struct{ major, minor int }

// The start modes of a service.
const (
	StartAlways   StartMode = "always"
	StartOnDemand StartMode = "on_demand"
)

// The restart policies of a service.
const (
	RestartOnFailure RestartPolicy = "on-failure"
	RestartAlways    RestartPolicy = "always"
	RestartNever     RestartPolicy = "never"
)

// The levels of access of an app. Public access comes with Trebi Cloud later.
const (
	AccessLocal          Access = "local"
	AccessPrivateNetwork Access = "private_network"
)

// Defaults and limits of a manifest.
const (
	defaultSkill     = "skill/"
	defaultDatabase  = "app.db"
	defaultHealth    = "/healthz"
	defaultIdleStop  = 30 * time.Minute
	minIdleStop      = time.Minute
	maxIdleStop      = 24 * time.Hour
	maxTitleRunes    = 80
	maxToolDescRunes = 200
	maxIconBytes     = 64 << 10
	maxToolInput     = 8 << 10
	maxRecent        = 10
	maxDurationDays  = 366
	skillFile        = "SKILL.md"
	// kindApp is the only kind of an app description.
	kindApp = "app"
	// trebiFolder is the path under an app that is for Trebi. The page bridge
	// of an app lives there, so a service route and a folder of data.serve
	// cannot use it or a path under it.
	trebiFolder = "_trebi/"
)

var (
	toolNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	scriptRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	pythonRE   = regexp.MustCompile(`^3\.[0-9]{1,2}$`)
	recentRE   = regexp.MustCompile(`^(@[a-z0-9._~-]+/)?[a-z0-9._~-]+@[0-9][0-9A-Za-z.+-]*$`)
	databaseRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}\.db$`)
	daysRE     = regexp.MustCompile(`^([0-9]{1,4})d(.*)$`)
	// specRE is one clause of requires-python: an operator and a version of two or three numbers.
	specRE = regexp.MustCompile(`^(>=|<=|==|!=|~=|>|<)?\s*([0-9]+)(?:\.([0-9]+))?(?:\.([0-9]+))?`)
)

// ParseManifest reads an app description, checks it, and sets its defaults.
// Each failure is one FieldError on a field under manifest.
func ParseManifest(data []byte) (Manifest, []core.FieldError) {
	return parseManifest(data, DefaultDesignKit())
}

// parseManifest is ParseManifest with the kit of the design check. A nil kit
// skips that check: a later kit can lose an icon or a color of a stored row,
// and Resolve then takes the default.
func parseManifest(data []byte, kit *DesignKit) (Manifest, []core.FieldError) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		var spec *records.SpecError
		if errors.As(err, &spec) {
			return Manifest{}, spec.Fields
		}
		if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && te.Field == "design" {
			return Manifest{}, []core.FieldError{{Field: "manifest.design", Message: "must be an object"}}
		}
		return Manifest{}, []core.FieldError{{Field: "manifest", Message: "is not valid: " + err.Error()}}
	}
	m.noteNamed(data)
	if errs := m.check(kit); len(errs) > 0 {
		return Manifest{}, errs
	}
	m.Access = cmp.Or(m.Access, AccessLocal)
	m.Skill = cmp.Or(m.Skill, defaultSkill)
	m.Data.Database = cmp.Or(m.Data.Database, defaultDatabase)
	for i := range m.Reminders {
		m.Reminders[i].Name = m.Reminders[i].name()
	}
	if svc := m.Service; svc != nil {
		svc.Start = cmp.Or(svc.Start, StartOnDemand)
		if svc.Start == StartOnDemand {
			svc.IdleStop = cmp.Or(svc.IdleStop, Duration(defaultIdleStop))
		}
		svc.Restart = cmp.Or(svc.Restart, RestartOnFailure)
		svc.Health = cmp.Or(svc.Health, defaultHealth)
	}
	return m, nil
}

// RuntimeKind is the runtime that m names, or "".
func (m Manifest) RuntimeKind() RuntimeKind {
	switch {
	case m.Runtime.Bun != nil:
		return RuntimeBun
	case m.Runtime.UV != nil:
		return RuntimeUV
	}
	return ""
}

// HasCode reports whether the app has a tool or a service. Then it has code
// to install.
func (m Manifest) HasCode() bool { return len(m.Tools) > 0 || m.Service != nil }

// WebRoot is the folder of the bundle that holds the entry, with a trailing
// slash. It is "" when the entry is at the root of the bundle.
func (m Manifest) WebRoot() string {
	dir := path.Dir(m.Entry)
	if dir == "." {
		return ""
	}
	return dir + "/"
}

// CheckBundle checks the files of the bundle against the manifest. The field
// of an error is the file, except the errors of the icon, which use
// manifest.icon as core.Check does.
func (m Manifest) CheckBundle(fsys fs.FS) []core.FieldError {
	if !m.HasCode() {
		return m.checkFiles(fsys)
	}
	switch m.RuntimeKind() {
	case RuntimeBun:
		return append(m.checkBunBundle(fsys), m.checkFiles(fsys)...)
	}
	var errs []core.FieldError
	for _, p := range []string{"pyproject.toml", "uv.lock"} {
		if _, err := fs.Stat(fsys, p); err != nil {
			errs = append(errs, core.FieldError{Field: p, Message: "is not in the bundle; an app with a tool or a service needs it"})
		}
	}
	if len(errs) > 0 {
		return append(errs, m.checkFiles(fsys)...)
	}
	var project struct {
		Project struct {
			RequiresPython string            `toml:"requires-python"`
			Scripts        map[string]string `toml:"scripts"`
		} `toml:"project"`
	}
	raw, err := fs.ReadFile(fsys, "pyproject.toml")
	if err == nil {
		err = toml.Unmarshal(raw, &project)
	}
	if err != nil {
		errs = append(errs, core.FieldError{Field: "pyproject.toml", Message: "is not valid: " + err.Error()})
		return append(errs, m.checkFiles(fsys)...)
	}
	for _, script := range m.scripts() {
		if _, ok := project.Project.Scripts[script]; !ok {
			errs = append(errs, core.FieldError{Field: "pyproject.toml",
				Message: fmt.Sprintf("[project.scripts] has no entry %q", script)})
		}
	}
	if python := m.python(); !admitsPython(project.Project.RequiresPython, python) {
		errs = append(errs, core.FieldError{Field: "pyproject.toml",
			Message: fmt.Sprintf("requires-python %q does not admit Python %s", project.Project.RequiresPython, python)})
	}
	return append(errs, m.checkFiles(fsys)...)
}

// codeBundleErrors is one error for each file of files and each script of m that is not in the bundle, and one for each line, which is "<file>: <fault>".
func (m Manifest) codeBundleErrors(fsys fs.FS, lines []string, files ...string) []core.FieldError {
	var errs []core.FieldError
	scripts := m.scripts()
	slices.Sort(scripts)
	for _, p := range append(files, slices.Compact(scripts)...) {
		if _, err := fs.Stat(fsys, p); err != nil {
			errs = append(errs, core.FieldError{Field: p, Message: "is not in the bundle; an app with a tool or a service needs it"})
		}
	}
	for _, line := range lines {
		file, msg, _ := strings.Cut(line, ": ")
		errs = append(errs, core.FieldError{Field: file, Message: msg})
	}
	return errs
}

// checkFiles checks the files that each app can have: the skill, the icon, the chat instructions, and api.json. No file holds a key or native code.
func (m Manifest) checkFiles(fsys fs.FS) []core.FieldError {
	return slices.Concat(m.checkSkill(fsys), m.checkIcon(fsys), m.checkChatBundle(fsys), m.checkAPI(fsys),
		m.checkSecretText(fsys), m.checkNative(fsys))
}

// checkChatBundle checks the instructions file of the chat, and its token cap against the cap of this machine.
func (m Manifest) checkChatBundle(fsys fs.FS) []core.FieldError {
	c := m.Capabilities.Chat
	if c == nil {
		return nil
	}
	var errs []core.FieldError
	if c.Instructions != "" {
		switch info, err := fs.Stat(fsys, c.Instructions); {
		case err != nil:
			errs = append(errs, core.FieldError{Field: c.Instructions, Message: "is not in the bundle"})
		case info.Size() > maxChatInstructions:
			errs = append(errs, core.FieldError{Field: c.Instructions, Message: "must be at most 16 KiB"})
		}
	}
	limit := defaultDailyTokens
	if cfg, err := config.Load(); err == nil {
		limit = cfg.Apps.Chat.DailyTokensLimit()
	}
	if c.DailyTokens != nil && *c.DailyTokens > limit {
		errs = append(errs, core.FieldError{Field: "manifest.capabilities.chat.daily_tokens", Message: fmt.Sprintf("must be at most %d", limit)})
	}
	return errs
}

// check checks the chat block. writable says that the app has an operation that changes its data.
func (c ChatSpec) check(writable bool) []core.FieldError {
	var errs []core.FieldError
	add := func(key, format string, args ...any) {
		errs = append(errs, core.FieldError{Field: "manifest.capabilities.chat." + key, Message: fmt.Sprintf(format, args...)})
	}
	if (len(c.Options) == 0) == (c.Agent == "") {
		add("options", "set options or agent, one of them")
	}
	c.checkOptions(add)
	if c.Instructions != "" && (!cleanPath(c.Instructions) || path.Ext(c.Instructions) != ".md") {
		add("instructions", "%q must be a .md file of the bundle", c.Instructions)
	}
	switch {
	case c.Tools != "" && c.Tools != ChatToolsNone && c.Tools != ChatToolsRead && c.Tools != ChatToolsChange:
		add("tools", "%q must be %s, %s, or %s", c.Tools, ChatToolsNone, ChatToolsRead, ChatToolsChange)
	case c.Tools == ChatToolsChange && !writable:
		add("tools", "the app has nothing to change")
	}
	if c.DailyTokens != nil && *c.DailyTokens < 1 {
		add("daily_tokens", "must be 1 or more")
	}
	if c.DailyTurns < 0 {
		add("daily_turns", "must be 1 or more")
	}
	return errs
}

// checkOptions checks each AI program of the options, and the default.
func (c ChatSpec) checkOptions(add func(key, format string, args ...any)) {
	seen := map[string]bool{}
	for i, o := range c.Options {
		field := fmt.Sprintf("options[%d]", i)
		base := wire.BaseHarness(o.Harness)
		switch {
		case !wire.KnownHarness(o.Harness):
			add(field+".harness", "%q is not an AI program", o.Harness)
			continue
		case base == string(agentwire.Codex):
			add(field+".harness", "Codex cannot chat in an app")
		case seen[o.Harness]:
			add(field+".harness", "%q is there twice", o.Harness)
		}
		seen[o.Harness] = true
		if levels := config.HarnessEffortLevels(base); levels != nil {
			for _, e := range o.Efforts {
				if !slices.Contains(levels, e) {
					add(field+".efforts", "%q is not an effort of %s", e, o.Harness)
				}
			}
		}
	}
	if d := c.Default; d != nil && !slices.ContainsFunc(c.Options, func(o ChatOptionSpec) bool {
		return o.Harness == d.Harness && (d.Model == "" || slices.Contains(o.Models, d.Model)) && (d.Effort == "" || slices.Contains(o.Efforts, d.Effort))
	}) {
		add("default", "is not one of the options")
	}
}

// scripts lists the script of each tool, then that of the service.
func (m Manifest) scripts() []string {
	out := make([]string, 0, len(m.Tools)+1)
	for _, t := range m.Tools {
		out = append(out, t.Script)
	}
	if m.Service != nil {
		out = append(out, m.Service.Script)
	}
	return out
}

// Wider reports whether a lets more people reach the app than b.
func (a Access) Wider(b Access) bool { return a.rank() > b.rank() }

// MarshalJSON writes the duration as a Go duration string.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// UnmarshalJSON reads a duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("must be a duration string such as 30m, not %s", b)
	}
	days, rest := 0, s
	if m := daysRE.FindStringSubmatch(s); m != nil {
		days, _ = strconv.Atoi(m[1]) // the expression takes digits only
		rest = cmp.Or(m[2], "0s")
	}
	v, err := time.ParseDuration(rest)
	if err != nil {
		return fmt.Errorf("must be a duration such as 30m, 1h or 7d, not %q", s)
	}
	if v += time.Duration(days) * 24 * time.Hour; v > maxDurationDays*24*time.Hour {
		return fmt.Errorf("must be at most %d days, not %q", maxDurationDays, s)
	}
	*d = Duration(v)
	return nil
}

// skillPath is the path of the skill file in a bundle: <skill folder>/SKILL.md.
func (m Manifest) skillPath() string {
	return strings.TrimSuffix(cmp.Or(m.Skill, defaultSkill), "/") + "/" + skillFile
}

// noteNamed records the keys that a default would hide: skill, and
// idle_stop of the service.
func (m *Manifest) noteNamed(data []byte) {
	var named struct {
		Skill   json.RawMessage            `json:"skill"`
		Service map[string]json.RawMessage `json:"service"`
	}
	_ = json.Unmarshal(data, &named) // the strict decode read the same bytes
	m.skillNamed = isSet(named.Skill)
	if m.Service != nil {
		m.Service.idleStopNamed = isSet(named.Service["idle_stop"])
	}
}

// python is the Python of the runtime, or "" when the manifest names none.
func (m Manifest) python() string {
	if m.Runtime.UV == nil {
		return ""
	}
	return m.Runtime.UV.Python
}

func (m Manifest) check(kit *DesignKit) []core.FieldError {
	errs := m.checkHead()
	if kit != nil {
		for _, e := range m.Design.check(kit) {
			errs = append(errs, core.FieldError{Field: "manifest.design." + e.Field, Message: e.Message})
		}
	}
	errs = append(errs, m.checkRuntime()...)
	errs = append(errs, m.checkTools()...)
	errs = append(errs, m.checkService()...)
	errs = append(errs, m.checkData()...)
	errs = append(errs, m.checkRoutes()...)
	errs = append(errs, m.checkSchedules()...)
	errs = append(errs, m.checkOn()...)
	errs = append(errs, m.checkReminders()...)
	if n := m.Capabilities.Notify; n != nil {
		errs = append(errs, n.check()...)
	}
	if chat := m.Capabilities.Chat; chat != nil {
		errs = append(errs, chat.check(m.HasRecords())...)
	}
	if m.HasRecords() && m.Capabilities.DB != nil {
		errs = append(errs, core.FieldError{Field: "manifest.capabilities.db",
			Message: "an app with records keeps the data of its page in records; remove capabilities.db"})
	}
	switch m.Access {
	case "", AccessLocal, AccessPrivateNetwork:
	case "public":
		errs = append(errs, core.FieldError{Field: "manifest.access", Message: "public access comes with Trebi Cloud later"})
	default:
		errs = append(errs, core.FieldError{Field: "manifest.access", Message: fmt.Sprintf("%q must be %s or %s", m.Access, AccessLocal, AccessPrivateNetwork)})
	}
	if m.Skill != "" && !cleanFolder(m.Skill) {
		errs = append(errs, core.FieldError{Field: "manifest.skill",
			Message: fmt.Sprintf("%q must be a clean relative folder that ends with /, such as %s", m.Skill, defaultSkill)})
	}
	return append(errs, m.checkSecrets()...)
}

// checkHead checks the envelope of the description and the entry.
func (m Manifest) checkHead() []core.FieldError {
	var errs []core.FieldError
	add := func(field, msg string) { errs = append(errs, core.FieldError{Field: field, Message: msg}) }
	if m.Schema != core.AppSchema {
		add("manifest.schema", "must be "+core.AppSchema)
	}
	if m.Kind != kindApp {
		add("manifest.kind", "must be "+kindApp)
	}
	switch title := utf8.RuneCountInString(strings.TrimSpace(m.Title)); {
	case title == 0:
		add("manifest.title", "is required")
	case title > maxTitleRunes:
		add("manifest.title", fmt.Sprintf("must be 1 to %d characters", maxTitleRunes))
	}
	switch {
	case m.HasViewsPage():
	case !cleanPath(m.Entry):
		add("manifest.entry", fmt.Sprintf("%q must be a clean relative path", m.Entry))
	case m.HasCode() && path.Dir(m.Entry) == ".":
		add("manifest.entry", "an app with a tool or a service has its entry in a sub-folder, such as web/index.html")
	}
	return errs
}

func (m Manifest) checkRuntime() []core.FieldError {
	const field = "manifest.runtime.uv.python"
	fault := func(msg string) []core.FieldError {
		return []core.FieldError{{Field: "manifest.runtime", Message: msg}}
	}
	named := 0
	for _, ok := range []bool{m.Runtime.UV != nil, m.Runtime.Bun != nil} {
		if ok {
			named++
		}
	}
	switch python := m.python(); {
	case named > 1:
		return fault("name one runtime: bun or uv")
	case m.RuntimeKind() == "" && m.HasCode():
		return fault("is required for an app with a tool or a service: bun or uv")
	case m.RuntimeKind() == RuntimeBun:
		return m.checkRecent()
	case m.RuntimeKind() != RuntimeUV:
		return nil
	case python == "" && m.HasCode():
		return []core.FieldError{{Field: field, Message: "is required for an app with a tool or a service"}}
	case python != "" && !pythonRE.MatchString(python):
		return []core.FieldError{{Field: field, Message: fmt.Sprintf("%q must be a minor version of Python 3, such as 3.12", python)}}
	}
	return nil
}

// recent is runtime.bun.recent.
func (m Manifest) recent() []string {
	if m.Runtime.Bun == nil {
		return nil
	}
	return m.Runtime.Bun.Recent
}

func (m Manifest) checkRecent() []core.FieldError {
	const field = "manifest.runtime.bun.recent"
	var errs []core.FieldError
	recent := m.recent()
	if len(recent) > maxRecent {
		errs = append(errs, core.FieldError{Field: field, Message: fmt.Sprintf("must hold at most %d versions", maxRecent)})
	}
	for i, entry := range recent {
		if !recentRE.MatchString(entry) || slices.Contains(recent[:i], entry) {
			errs = append(errs, core.FieldError{Field: fmt.Sprintf("%s[%d]", field, i),
				Message: fmt.Sprintf("%q must be one exact <package>@<version> and be unique", entry)})
		}
	}
	return errs
}

func (m Manifest) checkTools() []core.FieldError {
	var errs []core.FieldError
	seen := map[string]bool{}
	for i, t := range m.Tools {
		field := fmt.Sprintf("manifest.tools[%d]", i)
		if seen[t.Name] || !toolNameRE.MatchString(t.Name) {
			errs = append(errs, core.FieldError{Field: field + ".name", Message: fmt.Sprintf("%q must match %s and be unique", t.Name, toolNameRE)})
		}
		seen[t.Name] = true
		if msg := m.scriptFault(t.Script); msg != "" {
			errs = append(errs, core.FieldError{Field: field + ".script", Message: msg})
		}
		switch n := utf8.RuneCountInString(strings.TrimSpace(t.Description)); {
		case n == 0:
			errs = append(errs, core.FieldError{Field: field + ".description", Message: "is required"})
		case n > maxToolDescRunes:
			errs = append(errs, core.FieldError{Field: field + ".description", Message: fmt.Sprintf("must be 1 to %d characters", maxToolDescRunes)})
		}
		var schema map[string]any
		if isSet(t.Input) && (len(t.Input) > maxToolInput || json.Unmarshal(t.Input, &schema) != nil) {
			errs = append(errs, core.FieldError{Field: field + ".input", Message: "must be a JSON Schema object of at most 8 KiB"})
		}
		if e := t.Effect; e != "" && e != EffectRead && e != EffectWrite && e != EffectDestructive {
			errs = append(errs, core.FieldError{Field: field + ".effect", Message: fmt.Sprintf("%q must be %s, %s, or %s", e, EffectRead, EffectWrite, EffectDestructive)})
		}
	}
	return errs
}

func (m Manifest) checkService() []core.FieldError {
	s := m.Service
	if s == nil {
		return nil
	}
	var errs []core.FieldError
	add := func(key, msg string) {
		errs = append(errs, core.FieldError{Field: "manifest.service." + key, Message: msg})
	}
	if msg := m.scriptFault(s.Script); msg != "" {
		add("script", msg)
	}
	switch s.Start {
	case "", StartAlways, StartOnDemand:
	default:
		add("start", fmt.Sprintf("%q must be %s or %s", s.Start, StartAlways, StartOnDemand))
	}
	// An absent start is on_demand, the default.
	if s.idleStopNamed && s.Start != "" && s.Start != StartOnDemand {
		add("idle_stop", "is set only with start on_demand")
	}
	if s.IdleStop != 0 && (s.IdleStop < Duration(minIdleStop) || s.IdleStop > Duration(maxIdleStop)) {
		add("idle_stop", "must be from 1m to 24h")
	}
	switch s.Restart {
	case "", RestartOnFailure, RestartAlways, RestartNever:
	default:
		add("restart", fmt.Sprintf("%q must be %s, %s, or %s", s.Restart, RestartOnFailure, RestartAlways, RestartNever))
	}
	if s.Health != "" && (!strings.HasPrefix(s.Health, "/") || strings.Contains(s.Health, "..")) {
		add("health", fmt.Sprintf("%q must start with / and have no ..", s.Health))
	}
	return errs
}

// scriptFault says why script is not one of the runtime of m, or "".
func (m Manifest) scriptFault(script string) string {
	if m.RuntimeKind() != RuntimeBun {
		if scriptRE.MatchString(script) {
			return ""
		}
		return fmt.Sprintf("%q must match %s", script, scriptRE)
	}
	if cleanPath(script) && strings.HasPrefix(script, srcFolder+"/") && strings.HasSuffix(script, ".ts") {
		return ""
	}
	return fmt.Sprintf("%q must be a TypeScript file under %s/, such as %s/server.ts", script, srcFolder, srcFolder)
}

func (m Manifest) checkData() []core.FieldError {
	var errs []core.FieldError
	if m.Data.Database != "" && !databaseRE.MatchString(m.Data.Database) {
		errs = append(errs, core.FieldError{Field: "manifest.data.database", Message: fmt.Sprintf("%q must match %s", m.Data.Database, databaseRE)})
	}
	if m.Data.FilesMax < 0 {
		errs = append(errs, core.FieldError{Field: "manifest.data.files_max", Message: "must be a number of bytes above 0"})
	}
	for i, dir := range m.Data.Serve {
		field := fmt.Sprintf("manifest.data.serve[%d]", i)
		switch {
		case !cleanFolder(dir):
			errs = append(errs, core.FieldError{Field: field, Message: fmt.Sprintf("%q must be a clean relative folder that ends with /, such as designs/", dir)})
		case strings.HasPrefix(dir, "."):
			errs = append(errs, core.FieldError{Field: field, Message: "must not start with a dot"})
		case strings.HasPrefix(dir, trebiFolder):
			errs = append(errs, core.FieldError{Field: field, Message: trebiFolder + " is for Trebi"})
		}
	}
	return errs
}

// checkRoutes checks each route of the service, and refuses a route that is
// a prefix of another route or of a folder of the data that the app address
// serves, and a route under the path that is for Trebi.
func (m Manifest) checkRoutes() []core.FieldError {
	s := m.Service
	if s == nil {
		return nil
	}
	type covered struct{ prefix, what string }
	var errs []core.FieldError
	for j, r := range s.Routes {
		field := fmt.Sprintf("manifest.service.routes[%d]", j)
		if !strings.HasPrefix(r, "/") || !cleanFolder(strings.TrimPrefix(r, "/")) {
			errs = append(errs, core.FieldError{Field: field,
				Message: fmt.Sprintf("%q must start and end with /, such as /api/, and must not be /", r)})
			continue
		}
		if strings.HasPrefix(r, "/"+trebiFolder) {
			errs = append(errs, core.FieldError{Field: field, Message: trebiFolder + " is for Trebi"})
			continue
		}
		under := make([]covered, 0, j+len(m.Data.Serve))
		for _, other := range s.Routes[:j] {
			under = append(under, covered{other, "another route"})
		}
		for _, dir := range m.Data.Serve {
			under = append(under, covered{"/" + dir, "the data folder " + dir})
		}
		for _, u := range under {
			if strings.HasPrefix(r, u.prefix) {
				errs = append(errs, core.FieldError{Field: field,
					Message: fmt.Sprintf("%q is a prefix of this route and of %s", u.prefix, u.what)})
				break
			}
		}
	}
	return errs
}

func (m Manifest) checkSecrets() []core.FieldError {
	var errs []core.FieldError
	for i, name := range m.Secrets {
		field := fmt.Sprintf("manifest.secrets[%d]", i)
		if err := secrets.CheckName(name); err != nil {
			errs = append(errs, core.FieldError{Field: field, Message: err.Error()})
		} else if setEnv(name) {
			errs = append(errs, core.FieldError{Field: field, Message: "Trebi sets this name in the environment of a service; use another name"})
		}
	}
	return errs
}

// iconIn is the icon path when files holds that file at most maxIconBytes, else "".
func (m Manifest) iconIn(files []core.File) string {
	if m.Icon == "" {
		return ""
	}
	for _, f := range files {
		if f.Path == m.Icon && f.SizeBytes <= maxIconBytes {
			return m.Icon
		}
	}
	return ""
}

// skillIn is the skill folder when files holds its SKILL.md, else "".
func (m Manifest) skillIn(files []core.File) string {
	if m.Skill == "" {
		return ""
	}
	p := m.skillPath()
	for _, f := range files {
		if f.Path == p {
			return m.Skill
		}
	}
	return ""
}

// checkSkill requires SKILL.md in the skill folder when the bundle has that
// folder, or when the manifest names the folder.
func (m Manifest) checkSkill(fsys fs.FS) []core.FieldError {
	p := strings.TrimSuffix(m.Skill, "/")
	if p == "" {
		return nil
	}
	if _, err := fs.Stat(fsys, p); err != nil && !m.skillNamed {
		return nil
	}
	p = m.skillPath()
	if _, err := fs.Stat(fsys, p); err != nil {
		return []core.FieldError{{Field: p, Message: "is not in the bundle; the skill folder of an app holds " + skillFile}}
	}
	return nil
}

// checkIcon checks the icon files of the bundle: the icon of the design
// block, and the icon of the host page, at most 64 KiB.
func (m Manifest) checkIcon(fsys fs.FS) []core.FieldError {
	if m.Icon == "" {
		return m.checkGlyphFile(fsys)
	}
	info, err := fs.Stat(fsys, m.Icon)
	if err != nil {
		return append(m.checkGlyphFile(fsys), core.FieldError{Field: "manifest.icon", Message: fmt.Sprintf("file %s is not in the bundle", m.Icon)})
	}
	if info.Size() > maxIconBytes {
		return append(m.checkGlyphFile(fsys), core.FieldError{Field: "manifest.icon",
			Message: fmt.Sprintf("is %d KiB; the icon of an app is at most 64 KiB", (info.Size()+1023)/1024)})
	}
	return m.checkGlyphFile(fsys)
}

func (a Access) rank() int {
	switch a {
	case AccessPrivateNetwork:
		return 2
	case AccessLocal:
		return 1
	}
	return 0
}

// admitsPython reports whether requires-python lets the app run on python.
// It reads the plain clauses, such as >=3.12 and <3.13. A clause of another
// form passes, and uv decides.
func admitsPython(requires, python string) bool {
	major, minor, ok := strings.Cut(python, ".")
	if !ok {
		return true
	}
	have := pyVersion{major: atoi(major), minor: atoi(minor)}
	for _, clause := range strings.Split(requires, ",") {
		spec := specRE.FindStringSubmatch(strings.TrimSpace(clause))
		if spec == nil {
			return true
		}
		want := pyVersion{major: atoi(spec[2]), minor: atoi(spec[3])}
		// A ~= clause keeps each number that it names but its last one.
		lockMinor := spec[4] != ""
		if !admits(spec[1], have, want, lockMinor) {
			return false
		}
	}
	return true
}

// admits reports whether the clause op lets have run. A ~= clause keeps the
// minor number when it names three numbers, as ~=3.11.1.
func admits(op string, have, want pyVersion, lockMinor bool) bool {
	switch op {
	case ">=":
		return !have.less(want)
	case ">":
		return want.less(have)
	case "<":
		return have.less(want)
	case "<=":
		return !want.less(have)
	case "!=":
		return have != want
	case "~=":
		return !have.less(want) && have.major == want.major && (!lockMinor || have.minor == want.minor)
	}
	return have == want // no operator, or ==
}

func (v pyVersion) less(w pyVersion) bool {
	return v.major < w.major || (v.major == w.major && v.minor < w.minor)
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s) // the regular expression admits digits only
	return n
}

// setEnv reports a name that Trebi sets in the environment of a service. A
// secret cannot use it.
func setEnv(name string) bool {
	switch name {
	case "PORT", "PATH", "HOME", "TMPDIR", "NO_COLOR", "NODE_OPTIONS":
		return true
	}
	return strings.HasPrefix(name, "TREBI_") || strings.HasPrefix(name, "UV_") || strings.HasPrefix(name, "BUN_")
}

// cleanPath reports whether p is a clean relative path: no slash at the
// start, no dot segment, and no backslash.
func cleanPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// cleanFolder is cleanPath for a folder that ends with a slash.
func cleanFolder(p string) bool {
	return strings.HasSuffix(p, "/") && cleanPath(strings.TrimSuffix(p, "/"))
}

// isSet reports whether a raw JSON value is present and is not null.
func isSet(raw json.RawMessage) bool {
	return len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}
