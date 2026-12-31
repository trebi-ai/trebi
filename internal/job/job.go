// Package job parses and discovers workspace job files with canonical
// trebi frontmatter only (B23 — no legacy aliases).
package job

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/adrg/frontmatter"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/folderenv"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/state"
	"gopkg.in/yaml.v3"
)

// HarnessSpec is the harness: frontmatter node. It accepts the plain name
// (harness: claude) and the nested override form:
//
//	harness:
//	  name: claude
//	  model: opus
//	  effort: xhigh
//	  backup: false
//
// Model and effort are job-level overrides of the harness default; empty
// values fall through to tools.<name>.model|effort in config.yaml. Backup
// false keeps the job on its harness near a usage limit; nil takes the
// owner agent value, then true.
type HarnessSpec struct {
	Name   string `yaml:"name,omitempty" json:"name"`
	Model  string `yaml:"model,omitempty" json:"model"`
	Effort string `yaml:"effort,omitempty" json:"effort"`
	Backup *bool  `yaml:"backup,omitempty" json:"backup"`
}

// UnmarshalYAML accepts a scalar name or a mapping.
func (h *HarnessSpec) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		h.Name = strings.TrimSpace(value.Value)
		h.Model, h.Effort, h.Backup = "", "", nil
		return nil
	case yaml.MappingNode:
		type raw HarnessSpec
		var r raw
		if err := value.Decode(&r); err != nil {
			return err
		}
		*h = HarnessSpec(r)
		return nil
	default:
		return fmt.Errorf("harness: want a name or a {name, model, effort, backup} map")
	}
}

// IsZero lets omitempty drop an empty node, so the owner agent value applies.
func (h HarnessSpec) IsZero() bool { return h == HarnessSpec{} }

// MarshalYAML writes the plain scalar while no override is set, so existing
// files keep their one-line form.
func (h HarnessSpec) MarshalYAML() (any, error) {
	if h.Model == "" && h.Effort == "" && h.Backup == nil {
		return h.Name, nil
	}
	type plain HarnessSpec
	return plain(h), nil
}

// Frontmatter is the canonical YAML block.
type Frontmatter struct {
	ID             string            `yaml:"id,omitempty"`
	WorkingDir     string            `yaml:"working_dir,omitempty"`
	EnvFile        *bool             `yaml:"env_file,omitempty"`
	Harness        HarnessSpec       `yaml:"harness,omitempty"`
	Runtime        string            `yaml:"runtime,omitempty"`
	Title          string            `yaml:"title,omitempty"`
	Memory         any               `yaml:"memory,omitempty"`
	State          any               `yaml:"state,omitempty"`
	Env            map[string]string `yaml:"env,omitempty"` // inline env map (new); never auto-written by migration
	Session        SessionYAML       `yaml:"session,omitempty"`
	Triggers       []TriggerYAML     `yaml:"triggers,omitempty"`
	Disabled       bool              `yaml:"disabled,omitempty"`
	ArchivedAt     string            `yaml:"archived_at,omitempty"`
	ContinuePrompt string            `yaml:"continue_prompt,omitempty"`
	// Thread is the conversation that gets the result of each run.
	Thread        string         `yaml:"thread,omitempty"`
	Name          string         `yaml:"name,omitempty"` // verified then ignored for JOB.md identity
	Description   string         `yaml:"description,omitempty"`
	Folder        string         `yaml:"folder,omitempty"`
	Inputs        Inputs         `yaml:"inputs,omitempty"`
	Outputs       Outputs        `yaml:"outputs,omitempty"`
	Steps         Steps          `yaml:"steps,omitempty"`
	OnFail        string         `yaml:"on_fail,omitempty"`
	Skills        any            `yaml:"skills,omitempty"`
	Connectors    any            `yaml:"connectors,omitempty"`
	Email         *EmailYAML     `yaml:"email,omitempty"`
	Contacts      []string       `yaml:"contacts,omitempty"`
	ContactsOther string         `yaml:"contacts_other,omitempty"`
	Kit           *KitYAML       `yaml:"kit,omitempty"`
	Budget        *BudgetYAML    `yaml:"budget,omitempty"`
	Report        *ReportYAML    `yaml:"report,omitempty"`
	Team          *TeamYAML      `yaml:"team,omitempty"`
	Artifacts     []ArtifactYAML `yaml:"artifacts,omitempty"`
	KeepRuns      *int           `yaml:"keep_runs,omitempty"`
	Related       *bool          `yaml:"related,omitempty"`
	ChatPower     *bool          `yaml:"chat_power,omitempty"`
	// Notify is the alert route; Alerts holds the recipients and the group
	// switches. See internal/notify. Contact is the removed key; Parse
	// refuses it.
	Notify  yaml.Node `yaml:"notify,omitempty"`
	Alerts  yaml.Node `yaml:"alerts,omitempty"`
	Contact yaml.Node `yaml:"contact,omitempty"`
	// Template links an agent (a {ref, inputs} map) or a job (a
	// <ref>/<job> string) to a template. UnlinkedFrom remembers the
	// template of a copy that was unlinked.
	Template     yaml.Node     `yaml:"template,omitempty"`
	UnlinkedFrom *UnlinkedFrom `yaml:"unlinked_from,omitempty"`
	// FollowupPrompt is the removed key; Parse refuses it.
	FollowupPrompt string `yaml:"followup_prompt,omitempty" json:"-"`
}

// SessionYAML — canonical keys; idle_timeout not timeout.
type SessionYAML struct {
	MaxDuration string `yaml:"max_duration,omitempty" json:"max_duration"`
	IdleTimeout string `yaml:"idle_timeout,omitempty" json:"idle_timeout"`
	KeepAlive   string `yaml:"keep_alive,omitempty" json:"keep_alive"`
	Nudge       string `yaml:"nudge,omitempty" json:"nudge"`
	Resumable   string `yaml:"resumable,omitempty" json:"resumable"`
	IfRunning   string `yaml:"if_running,omitempty" json:"if_running"`
	// Continue is how long after a run ends a new event of the same
	// conversation continues its session. Empty is off.
	Continue string `yaml:"continue,omitempty" json:"continue"`
}

// ContinueMS parses session.continue: a Go duration or whole days ("7d").
func (s SessionYAML) ContinueMS() (int64, error) {
	v := strings.TrimSpace(s.Continue)
	if v == "" {
		return 0, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("continue %q: must be a duration such as 12h or 7d", v)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, fmt.Errorf("continue %q: must be a duration such as 12h or 7d", v)
		}
	}
	if d < 0 {
		return 0, fmt.Errorf("continue %q: must not be negative", v)
	}
	return d.Milliseconds(), nil
}

// ValidateIfRunning rejects an if_running value that is not queue, skip,
// replace, or empty (queue).
func ValidateIfRunning(v string) error {
	switch v {
	case "", "queue", "skip", "replace":
		return nil
	}
	return fmt.Errorf("if_running %q: must be queue, skip, or replace", v)
}

// ErrNoOwner is the parse error of a job outside an agent folder.
var ErrNoOwner = errors.New("a job must be in an agent folder (agents/<name>/<job>/)")

// OnlyNoOwner reports a job whose one parse error is ErrNoOwner. The file
// is valid, so it keeps an ID that a move into an agent carries.
func (j *Job) OnlyNoOwner() bool {
	return j.ParseError == ErrNoOwner.Error()
}

// IsArchived reports an own archive, or an archive of the owner agent. A bad
// archived_at value still counts, so a typo never runs the job again.
func (j *Job) IsArchived() bool {
	return j.ArchivedAt != "" || j.OwnerArchivedAt != ""
}

// KnobsMS is the one resolver from session strings to launch knobs (B16).
// A bad duration parses to 0; validation reports it separately.
func (s SessionYAML) KnobsMS() (maxMS, idleMS, keepMS, nudgeMS int64) {
	if d, err := time.ParseDuration(s.MaxDuration); err == nil {
		maxMS = d.Milliseconds()
	}
	if d, err := time.ParseDuration(s.IdleTimeout); err == nil {
		idleMS = d.Milliseconds()
	}
	if d, err := time.ParseDuration(s.KeepAlive); err == nil {
		keepMS = d.Milliseconds()
	}
	if d, err := time.ParseDuration(s.Nudge); err == nil {
		nudgeMS = d.Milliseconds()
	}
	return
}

// TriggerYAML — unified triggers array (B21).
// Exactly one of Cron, Every, Event is set per entry.
type TriggerYAML struct {
	Cron      string    `yaml:"cron,omitempty" json:"cron"`
	Every     string    `yaml:"every,omitempty" json:"every"`
	Event     string    `yaml:"event,omitempty" json:"event"` // connector name
	Match     string    `yaml:"match,omitempty" json:"match"`
	Extract   string    `yaml:"extract,omitempty" json:"extract"`
	Limit     string    `yaml:"limit,omitempty" json:"limit"` // N/<duration> | off; event only
	When      *WhenYAML `yaml:"when,omitempty" json:"when"`
	Timezone  string    `yaml:"timezone,omitempty" json:"timezone"`
	Allowlist []string  `yaml:"allowlist,omitempty" json:"allowlist"`
	Rooms     []string  `yaml:"rooms,omitempty" json:"rooms"`
	Contains  textList  `yaml:"contains,omitempty" json:"contains"` // event only; any entry, case-insensitive
	From      string    `yaml:"from,omitempty" json:"from"`         // people | bots | anyone; event only
	Replies   string    `yaml:"replies,omitempty" json:"replies"`   // continue | off; job event only
	Chat      string    `yaml:"chat,omitempty" json:"chat"`         // listen | reply; job event only
	Batch     string    `yaml:"batch,omitempty" json:"batch"`       // <duration> | off; event only
	Disabled  bool      `yaml:"disabled,omitempty" json:"disabled"` // keeps family index (B21)
	Types     []string  `yaml:"types,omitempty" json:"types"`       // event types; event only
	Manual    bool      `yaml:"manual,omitempty" json:"manual"`     // a person starts the run; event only
	Inputs    InputMap  `yaml:"inputs,omitempty" json:"inputs"`     // input name to a literal or a {{ }} template

	// Removed keys. A set value is a parse error that names the fix.
	Debounce       string `yaml:"debounce,omitempty" json:"-"`
	RateLimit      string `yaml:"rate_limit,omitempty" json:"-"`
	Anchor         string `yaml:"anchor,omitempty" json:"-"`
	Enabled        *bool  `yaml:"enabled,omitempty" json:"-"`
	FollowupPrompt string `yaml:"followup_prompt,omitempty" json:"-"`
}

// textList is one string or a list of strings in YAML. One entry writes
// back as a scalar.
type textList []string

func (l *textList) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = textList{n.Value}
		return nil
	}
	var list []string
	if err := n.Decode(&list); err != nil {
		return err
	}
	*l = list
	return nil
}

func (l textList) MarshalYAML() (any, error) {
	if len(l) == 1 {
		return l[0], nil
	}
	return []string(l), nil
}

// removedKey returns the parse error of the first removed key that t sets.
func (t TriggerYAML) removedKey() error {
	switch {
	case t.Debounce != "":
		return fmt.Errorf(`trigger key "debounce" is removed; use "limit: N/<duration>" (default %s)`, DefaultLimit)
	case t.RateLimit != "":
		return fmt.Errorf(`trigger key "rate_limit" is removed; use "limit: N/<duration>" (default %s)`, DefaultLimit)
	case t.Anchor != "":
		return fmt.Errorf(`trigger key "anchor" is removed; use cron for a fixed start time`)
	case t.Enabled != nil:
		return fmt.Errorf(`trigger key "enabled" is removed; use "disabled: true"`)
	case t.FollowupPrompt != "":
		return fmt.Errorf(`followup_prompt is now continue_prompt.`) //nolint:staticcheck // user-facing sentence
	}
	return nil
}

// WhenYAML — gate on a cron/every entry (B25).
type WhenYAML struct {
	Run       any               `yaml:"run" json:"run"`
	Extract   string            `yaml:"extract,omitempty" json:"extract"`
	Match     string            `yaml:"match" json:"match"`
	Timeout   string            `yaml:"timeout,omitempty" json:"timeout"`
	AllowExit []int             `yaml:"allow_exit,omitempty" json:"allow_exit"`
	Cwd       string            `yaml:"cwd,omitempty" json:"cwd"`
	Env       map[string]string `yaml:"env,omitempty" json:"env"`
}

// Job is the resolved in-memory definition.
type Job struct {
	// ID is the static identity from the id key. Empty when IDState is not IDOK.
	ID            string
	IDState       IDState
	Name          string
	FilePath      string
	Dir           string
	WorkspaceID   string
	WorkspacePath string
	WorkingDir    string
	// EnvFile is the env_file key; nil is not set.
	EnvFile *bool
	Harness string
	// Model and Effort are job-level overrides of the harness default. Empty
	// falls through to tools.<harness>.model|effort in config.yaml.
	Model  string
	Effort string
	// Backup false keeps the job on its harness near a limit; nil is not set.
	Backup     *bool
	Runtime    string
	Title      string
	Memory     bool
	MemoryOpts MemoryConfig
	State      map[string]state.Collection // declared state collections; nil when none
	Env        map[string]string
	Session    SessionYAML
	Triggers   []Trigger
	// Inputs is the declared inputs block in file order. Outputs is the
	// declared outputs block in file order. Steps is the steps block in file
	// order. OnFail is the job level on_fail key.
	Inputs   Inputs
	Outputs  Outputs
	Steps    Steps
	OnFail   OnFail
	Disabled bool
	// ArchivedAt is the archived_at key. OwnerArchivedAt is the archive time
	// of the owner agent; the index sets it, the file does not hold it.
	ArchivedAt      string
	OwnerArchivedAt string
	ContinuePrompt  string
	Thread          string
	Skills          []string
	Connectors      []string
	// ConnectorSend holds the send mode of each connection that the
	// connectors key sets with {name, send}.
	ConnectorSend map[string]SendMode
	Prompt        string
	// Notes is the body of a linked file. The prompt of a linked file is the
	// template text and the notes; ApplyLink makes it.
	Notes string
	// Link is set for a linked agent or job. UnlinkedFrom is set for a copy
	// that was unlinked.
	Link         *Link
	UnlinkedFrom *UnlinkedFrom
	Kind         string // job | assistant | agent
	Owner        string // owning agent name for jobs under an agent folder
	Folder       string // group label under the owner agent; one level, no slash
	// Contacts are the lines of the contacts key, as written. ContactList
	// is the parsed list. A job holds its own list; the owner agent list
	// is separate.
	Contacts    []string
	ContactList contacts.List
	// ContactsOther is what happens to a send outside the contact list. An
	// agent sets it; it is always set after a parse.
	ContactsOther contacts.Other
	EmailStyle    *StyleYAML
	Kit           *KitYAML
	Budget        *BudgetYAML
	Report        *ReportYAML
	Team          *TeamYAML
	Artifacts     []ArtifactYAML
	// KeepRuns overrides defaults.keep_runs; nil is not set, 0 keeps all.
	KeepRuns *int
	// Related turns the related-now lines of the launches of this owner on
	// or off; nil takes the key of the owner agent, then defaults.related.
	Related *bool
	// ChatPower true starts a new chat of the app with Power on; nil is off.
	ChatPower   *bool
	ParseError  string
	Hash        string
	Description string
	// Notify is the alert route. NotifySet is true when the file holds the
	// key, also as an empty list (no notification).
	Notify    []notify.Step
	NotifySet bool
	// Alerts is the alerts key: the recipients and the group switches.
	// AlertsSet is true when the file holds the key.
	Alerts    notify.Alerts
	AlertsSet bool
}

// ProtectedChange reports identity, trust, and spend keys changed from this
// parsed document to next. AGENT.md proposals mark these keys for the human
// reviewer; API scope checks use the same source of truth.
func (j *Job) ProtectedChange(next *Job) []string {
	if j == nil || next == nil {
		return nil
	}
	var out []string
	if !slices.Equal(j.Contacts, next.Contacts) {
		out = append(out, "contacts")
	}
	if j.ContactsOther != next.ContactsOther {
		out = append(out, "contacts_other")
	}
	if !reflect.DeepEqual(j.Kit, next.Kit) {
		out = append(out, "kit")
	}
	if !maps.Equal(j.ConnectorSend, next.ConnectorSend) {
		out = append(out, "connectors")
	}
	if !equalBudget(j.Budget, next.Budget) {
		out = append(out, "budget")
	}
	if !reflect.DeepEqual(j.Report, next.Report) {
		out = append(out, "report")
	}
	if !reflect.DeepEqual(j.Team, next.Team) {
		out = append(out, "team")
	}
	if j.AlertsSet != next.AlertsSet || !reflect.DeepEqual(j.Alerts, next.Alerts) {
		out = append(out, "alerts")
	}
	if j.NotifySet != next.NotifySet || !reflect.DeepEqual(j.Notify, next.Notify) {
		out = append(out, "notify")
	}
	return out
}

func equalBudget(a, b *BudgetYAML) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// MemoryConfig is the parsed memory frontmatter. Nil pointers mean unset;
// Resolve fills them from config. Explicit zeros stay (max_bytes 0 = no cap).
type MemoryConfig struct {
	Enabled     bool
	RequireNote *bool
	MaxBytes    *int
}

// Resolve returns the effective options after config defaults.
func (m MemoryConfig) Resolve(cfg config.MemoryDefaults) memory.Options {
	opt := memory.Options{RequireNote: cfg.RequireNote, MaxBytes: cfg.MaxBytes}
	if m.RequireNote != nil {
		opt.RequireNote = *m.RequireNote
	}
	if m.MaxBytes != nil {
		opt.MaxBytes = *m.MaxBytes
	}
	return opt
}

// LaunchDefaults is cwd, overlap policy, env, and session knobs for a run.
type LaunchDefaults struct {
	WorkingDir    string
	IfRunning     string
	Env           map[string]string
	Harness       string
	Model         string
	Effort        string
	MaxDurationMS int64
	IdleTimeoutMS int64
	KeepAliveMS   int64
	NudgeMS       int64
	ContinueMS    int64
	// FolderEnv is the .env of WorkingDir that Env holds. It is nil when the
	// folder has no .env or the load is off.
	FolderEnv *folderenv.Summary
}

// Sources of a resolved working folder.
const (
	WorkingDirFromJob     = "job"
	WorkingDirFromAgent   = "agent"
	WorkingDirFromDefault = "default"
)

// ResolvedWorkingDir is the run folder and its source: working_dir, else the
// owner agent working_dir in kit, else the JOB.md directory. Agents default
// to the workspace root (C.3): <ws>/agents/<name> → <ws>.
func (j *Job) ResolvedWorkingDir(kit *KitYAML) (dir, source string) {
	if j == nil {
		return "", ""
	}
	if j.WorkingDir != "" {
		return j.ExpandPath(j.WorkingDir), WorkingDirFromJob
	}
	if kit != nil && kit.WorkingDir != "" {
		return kit.WorkingDir, WorkingDirFromAgent
	}
	if j.Kind == "agent" {
		return filepath.Dir(filepath.Dir(j.Dir)), WorkingDirFromDefault
	}
	return j.Dir, WorkingDirFromDefault
}

// ExpandPath expands a leading ~ and resolves a relative path from the
// folder of the definition file.
func (j *Job) ExpandPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	if filepath.IsAbs(p) || j.Dir == "" {
		return p
	}
	return filepath.Join(j.Dir, p)
}

// OwnerKit is the kit that owned jobs inherit: the kit block plus the
// expanded working_dir, the env_file, and the harness node of this agent. The
// agent env_file wins over kit.env_file. It is nil when the agent sets none
// of them.
func (j *Job) OwnerKit() *KitYAML {
	linked := j != nil && j.Link != nil && j.Link.Resolved
	if j == nil || (j.Kit == nil && j.WorkingDir == "" && j.EnvFile == nil && j.Harness == "" && j.Model == "" && j.Effort == "" && j.Backup == nil && !linked) {
		return nil
	}
	var kit KitYAML
	if j.Kit != nil {
		kit = *j.Kit
	}
	if j.WorkingDir != "" {
		kit.WorkingDir = j.ExpandPath(j.WorkingDir)
	}
	if j.EnvFile != nil {
		kit.EnvFile = j.EnvFile
	}
	kit.Harness, kit.Model, kit.Effort, kit.Backup = j.Harness, j.Model, j.Effort, j.Backup
	kit.Source = kitSources(&kit, j.Link)
	if linked {
		kit.TemplateHarness = j.Link.Defaults.Harness
	}
	return &kit
}

// Sources of a resolved harness, model, or effort value. A model or effort
// of a backup harness has the source ChoiceBackup.
const (
	ChoiceJob      = "job"
	ChoiceAgent    = "agent"
	ChoiceTemplate = "template"
	ChoiceDefault  = "default"
	ChoiceBackup   = "backup"
)

// HarnessChoice is the harness, model, and effort of a launch, each with its
// source.
type HarnessChoice struct {
	Harness, HarnessSource string
	Model, ModelSource     string
	Effort, EffortSource   string
	// Backup tells if the job may move to a backup harness near a limit.
	Backup       bool
	BackupSource string
}

// Choice resolves the harness, model, and effort with the owner agent kit.
// Harness: job, then agent, then the template job, then the template, then
// defaults.command, then "claude". Model and effort: job, then agent when the
// agent has the same resolved harness, then the template job and the template
// on the same terms, then tools.<harness>, then "". A step job has no
// harness: the result is empty.
func (j *Job) Choice(kit *KitYAML) HarnessChoice {
	if j.IsSteps() {
		return HarnessChoice{}
	}
	cfg, _ := config.Load()
	fallback := "claude"
	if cfg != nil && cfg.Defaults.Command != "" {
		fallback = cfg.Defaults.Command
	}
	var own HarnessChoice
	var tplJob, tpl HarnessSpec
	if j != nil {
		own = HarnessChoice{Harness: j.Harness, Model: j.Model, Effort: j.Effort}
		if j.Link != nil && j.Link.Resolved {
			tplJob = j.Link.Defaults.Harness
		}
	}
	if kit != nil {
		tpl = kit.TemplateHarness
	}
	var c HarnessChoice
	c.Harness, c.HarnessSource = HarnessFrom(own.Harness, kit, fallback)
	if c.HarnessSource == ChoiceDefault {
		if name := cmp.Or(tplJob.Name, tpl.Name); name != "" {
			c.Harness, c.HarnessSource = name, ChoiceTemplate
		}
	}
	var agentHarness string
	if kit != nil {
		agentHarness = cmp.Or(kit.Harness, fallback)
	}
	tplJobHarness := cmp.Or(tplJob.Name, tpl.Name, fallback)
	tplHarness := cmp.Or(tpl.Name, fallback)
	var pin *config.ToolPin
	if cfg != nil {
		pin = cfg.Tools.Pin(c.Harness)
	}
	pick := func(jobVal, agentVal, tplJobVal, tplVal string, fromPin func(*config.ToolPin) string) (string, string) {
		switch {
		case jobVal != "":
			return jobVal, ChoiceJob
		case agentVal != "" && agentHarness == c.Harness:
			return agentVal, ChoiceAgent
		case tplJobVal != "" && tplJobHarness == c.Harness:
			return tplJobVal, ChoiceTemplate
		case tplVal != "" && tplHarness == c.Harness:
			return tplVal, ChoiceTemplate
		case pin != nil:
			return fromPin(pin), ChoiceDefault
		}
		return "", ChoiceDefault
	}
	var agentModel, agentEffort string
	if kit != nil {
		agentModel, agentEffort = kit.Model, kit.Effort
	}
	c.Model, c.ModelSource = pick(own.Model, agentModel, tplJob.Model, tpl.Model, func(p *config.ToolPin) string { return p.Model })
	c.Effort, c.EffortSource = pick(own.Effort, agentEffort, tplJob.Effort, tpl.Effort, func(p *config.ToolPin) string { return p.Effort })
	c.Backup, c.BackupSource = j.BackupChoice(kit)
	return c
}

// BackupChoice is the backup setting of the job and where it comes from.
func (j *Job) BackupChoice(kit *KitYAML) (bool, string) {
	switch {
	case j != nil && j.Backup != nil:
		return *j.Backup, ChoiceJob
	case kit != nil && kit.Backup != nil:
		return *kit.Backup, ChoiceAgent
	}
	return true, ChoiceDefault
}

// BackupAllowed reports whether the job may run on a backup harness.
func (j *Job) BackupAllowed(kit *KitYAML) bool {
	ok, _ := j.BackupChoice(kit)
	return ok
}

// ChoiceOn is Choice for a launch that runs on harness h. A job or agent
// model and effort stay when h has the same base as the chosen harness. The
// default of h replaces a default, and any value on another base: that
// harness has its own models.
func (j *Job) ChoiceOn(kit *KitYAML, h string) HarnessChoice {
	c := j.Choice(kit)
	if j.IsSteps() || h == "" || h == c.Harness {
		return c
	}
	cfg, _ := config.Load()
	sameBase := cfg.HarnessBase(h) == cfg.HarnessBase(c.Harness)
	c.Harness = h
	pin := &config.ToolPin{}
	if cfg != nil {
		if p := cfg.Tools.Pin(h); p != nil {
			pin = p
		}
	}
	other := func(val, src, def string) (string, string) {
		switch {
		case sameBase && (src == ChoiceJob || src == ChoiceAgent || src == ChoiceTemplate):
			return val, src
		case sameBase:
			return def, ChoiceDefault
		}
		return def, ChoiceBackup
	}
	c.Model, c.ModelSource = other(c.Model, c.ModelSource, pin.Model)
	c.Effort, c.EffortSource = other(c.Effort, c.EffortSource, pin.Effort)
	return c
}

// HarnessFrom resolves a harness and its source: the job value, then the
// agent value, then fallback (defaults.command).
func HarnessFrom(own string, kit *KitYAML, fallback string) (string, string) {
	switch {
	case own != "":
		return own, ChoiceJob
	case kit != nil && kit.Harness != "":
		return kit.Harness, ChoiceAgent
	}
	return fallback, ChoiceDefault
}

// DefaultHarness is defaults.command, else "claude".
func DefaultHarness() string {
	if cfg, err := config.Load(); err == nil && cfg != nil && cfg.Defaults.Command != "" {
		return cfg.Defaults.Command
	}
	return "claude"
}

// ResolvedHarness is the harness of a launch with the owner agent kit. See
// Choice.
func (j *Job) ResolvedHarness(kit *KitYAML) string { return j.Choice(kit).Harness }

// HarnessPin returns the tools.<harness> pin from config.yaml, or nil.
func (j *Job) HarnessPin(kit *KitYAML) *config.ToolPin {
	c, err := config.Load()
	if err != nil || c == nil {
		return nil
	}
	return c.Tools.Pin(j.ResolvedHarness(kit))
}

// ResolvedHarnessEnv is the env of the harness: the base env, then the
// variant env (empty when unset).
func (j *Job) ResolvedHarnessEnv(kit *KitYAML) map[string]string {
	c, err := config.Load()
	if err != nil {
		return nil
	}
	return c.HarnessEnv(j.ResolvedHarness(kit))
}

// ResolvedEnv is the inline env: of the job, or nil.
func (j *Job) ResolvedEnv() map[string]string {
	if j == nil || len(j.Env) == 0 {
		return nil
	}
	return maps.Clone(j.Env)
}

// LaunchEnv is the harness-process environment: the harness env first, then
// the job env (the job wins). A "secret:NAME" value stays as written; the run
// start expands it.
func (j *Job) LaunchEnv() map[string]string {
	env := map[string]string{}
	for k, v := range j.ResolvedHarnessEnv(nil) {
		env[k] = v
	}
	for k, v := range j.ResolvedEnv() {
		env[k] = v
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// LoadsFolderEnv reports whether a launch loads the working dir .env: the
// job env_file, else the kit env_file, else true. The assistant never does.
func (j *Job) LoadsFolderEnv(kit *KitYAML) bool {
	switch {
	case j == nil || j.Kind == "assistant":
		return false
	case j.EnvFile != nil:
		return *j.EnvFile
	case kit != nil && kit.EnvFile != nil:
		return *kit.EnvFile
	}
	return true
}

// FolderEnvSummary is the working dir .env view for the job and agent
// pages: found, on or off, and the keys that job values replace.
func (j *Job) FolderEnvSummary(kit *KitYAML) folderenv.Summary {
	if j == nil || j.Kind == "assistant" {
		return (*folderenv.File)(nil).Summary(false)
	}
	if !j.LoadsFolderEnv(kit) {
		wd, _ := j.ResolvedWorkingDir(kit)
		return folderenv.Load(wd).Summary(false)
	}
	if d := j.LaunchDefaultsWithKit(kit); d.FolderEnv != nil {
		return *d.FolderEnv
	}
	return (*folderenv.File)(nil).Summary(true)
}

// LaunchDefaults returns the four-line launch seam (cwd / if_running / env / knobs).
func (j *Job) LaunchDefaults() LaunchDefaults {
	return j.launchDefaults(nil)
}

// LaunchDefaultsOn is LaunchDefaultsWithKit for a launch that runs on harness
// h: the harness, its env, and the model and effort follow ChoiceOn. An empty
// h is the harness of the job.
func (j *Job) LaunchDefaultsOn(kit *KitYAML, h string) LaunchDefaults {
	if j == nil || h == "" {
		return j.LaunchDefaultsWithKit(kit)
	}
	merged := *j
	if kit != nil {
		merged = *j.withKit(kit)
	}
	c := j.ChoiceOn(kit, h)
	merged.Harness, merged.Model, merged.Effort = c.Harness, c.Model, c.Effort
	return merged.launchDefaults(kit)
}

// LaunchDefaultsWithKit returns launch defaults with the owning agent's kit
// merged under this job's own keys. A job env value wins over an agent env
// value. The agent working_dir applies when the job sets none.
func (j *Job) LaunchDefaultsWithKit(kit *KitYAML) LaunchDefaults {
	if j == nil || kit == nil {
		return j.LaunchDefaults()
	}
	return j.withKit(kit).launchDefaults(kit)
}

// SecretRefs lists the secret names that the launch env names with the
// secret: prefix, with the kit merged as in LaunchDefaultsWithKit. The list
// is sorted and has no duplicates.
func (j *Job) SecretRefs(kit *KitYAML) []string {
	if j == nil {
		return nil
	}
	merged := j
	if kit != nil {
		merged = j.withKit(kit)
	}
	env := maps.Clone(merged.ResolvedHarnessEnv(nil))
	if env == nil {
		env = map[string]string{}
	}
	maps.Copy(env, merged.ResolvedEnv())
	var out []string
	for _, v := range env {
		if name, ok := strings.CutPrefix(v, "secret:"); ok && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// withKit is a copy of j with the kit env merged under the job keys, and the
// resolved harness, model, and effort.
func (j *Job) withKit(kit *KitYAML) *Job {
	merged := *j
	c := j.Choice(kit)
	merged.Harness, merged.Model, merged.Effort = c.Harness, c.Model, c.Effort
	merged.Env = maps.Clone(kit.Env)
	if len(j.Env) > 0 {
		merged.Env = maps.Clone(j.Env)
		for k, v := range kit.Env {
			if _, exists := merged.Env[k]; !exists {
				if merged.Env == nil {
					merged.Env = map[string]string{}
				}
				merged.Env[k] = v
			}
		}
	}
	return &merged
}

// Trigger is a normalized trigger entry with family index.
type Trigger struct {
	Family  string `json:"family"` // cron | every | event
	Cron    string `json:"cron"`
	Every   string `json:"every"`
	Event   string `json:"event"` // connector
	Match   string `json:"match"`
	Extract string `json:"extract"`
	// Allowlist is the sender gate (security layer 1), checked before match.
	// Each entry is compared with the event identity (the sender id).
	Allowlist []string `json:"allowlist"`
	// Rooms is the room scope of an event trigger. Empty takes every room.
	// Each entry is a room ID of the connector.
	Rooms []string `json:"rooms"`
	// Contains takes an event whose text contains any entry, case-insensitive.
	Contains []string `json:"contains"`
	// From is FromPeople, FromBots, or FromAnyone. Empty is FromAnyone.
	From string `json:"from"`
	// Replies is RepliesContinue or RepliesOff. Empty is RepliesOff.
	Replies string `json:"replies"`
	// Chat is ChatListen or ChatReply. Empty is ChatListen. A reply job
	// answers in the chat of its rooms as its owner agent.
	Chat string `json:"chat"`
	// Limit is the file value of an event trigger: N/<duration>, off, or
	// empty for DefaultLimit. EffectiveLimit is the resolved value.
	Limit          string `json:"limit"`
	EffectiveLimit string `json:"effective_limit"`
	// Batch is the file value of an event trigger: a duration, off, or
	// empty. BatchMS is the resolved window; 0 is no batch.
	Batch    string    `json:"batch"`
	BatchMS  int64     `json:"batch_ms"`
	When     *WhenYAML `json:"when"`
	Timezone string    `json:"timezone"`
	Index    int       `json:"index"` // index among the schedules (cron and every)
	Route    string    `json:"route"` // route id of an event trigger; "" for a schedule
	Disabled bool      `json:"disabled"`
	// Types limits an event trigger to these event types. Empty takes all.
	Types []string `json:"types"`
	// Manual marks an event trigger that runs only when a person starts it.
	Manual bool `json:"manual"`
	// Inputs maps an input name to a literal or a {{ }} template.
	Inputs InputMap    `json:"inputs"`
	Raw    TriggerYAML `json:"-"`
}

// Continues reports whether a reply to a run continues the run (replies: continue).
func (t Trigger) Continues() bool { return t.Family == "event" && t.Replies == RepliesContinue }

// RepliesInChat reports whether the trigger answers in the chat of its rooms.
func (t Trigger) RepliesInChat() bool { return t.Chat == ChatReply && !t.Disabled }

// DefaultLimit is the limit of an event trigger that sets none.
const DefaultLimit = "15/10m"

// LimitOff is the limit value that removes the limit.
const LimitOff = "off"

// Values of the event trigger keys from and replies.
const (
	FromPeople      = "people"
	FromBots        = "bots"
	FromAnyone      = "anyone"
	RepliesContinue = "continue"
	RepliesOff      = "off"
	ChatListen      = "listen"
	ChatReply       = "reply"
)

// Limits of the batch key of an event trigger.
const (
	BatchMin = time.Minute
	BatchMax = 24 * time.Hour
	BatchOff = "off"
)

// Batched reports whether the trigger collects its events into one run per
// window (batch: <duration>).
func (t Trigger) Batched() bool { return t.Family == "event" && t.BatchMS > 0 }

// BatchWindow is the batch window of the trigger; 0 is no batch.
func (t Trigger) BatchWindow() time.Duration { return time.Duration(t.BatchMS) * time.Millisecond }

// batchVars are the prompt vars of a batch run.
var batchVars = map[string]bool{"events": true, "event_count": true, "events_file": true, "connection": true} //nolint:gochecknoglobals // static set

// singleEventVars are the vars of one event; a batch run leaves them empty.
var singleEventVars = map[string]bool{ //nolint:gochecknoglobals // static set
	"text": true, "sender": true, "sender_id": true, "room": true, "room_name": true,
	"thread": true, "message_id": true, "reply_to": true,
}

// launchDefaults resolves the launch for one owner kit. The folder .env sits
// above tools.<harness>.env and below the job env values. Folder
// values are literal: they are not secret references.
func (j *Job) launchDefaults(kit *KitYAML) LaunchDefaults {
	wd, _ := j.ResolvedWorkingDir(kit)
	maxMS, idleMS, keepMS, nudgeMS := j.Session.KnobsMS()
	continueMS, _ := j.Session.ContinueMS() // Parse rejects a bad value
	choice := j.Choice(nil)
	d := LaunchDefaults{
		WorkingDir:    wd,
		IfRunning:     j.Session.IfRunning,
		Env:           j.LaunchEnv(),
		Harness:       choice.Harness,
		Model:         choice.Model,
		Effort:        choice.Effort,
		MaxDurationMS: maxMS,
		IdleTimeoutMS: idleMS,
		KeepAliveMS:   keepMS,
		NudgeMS:       nudgeMS,
		ContinueMS:    continueMS,
	}
	if !j.LoadsFolderEnv(kit) {
		return d
	}
	f := folderenv.Load(wd)
	if f == nil {
		return d
	}
	sum := f.Summary(true)
	d.FolderEnv = &sum
	if len(f.Values) == 0 {
		return d
	}
	jobEnv := j.ResolvedEnv()
	if d.Env == nil {
		d.Env = map[string]string{}
	}
	for _, k := range f.Keys {
		if _, job := jobEnv[k]; job {
			sum.Overridden = append(sum.Overridden, k)
			continue
		}
		d.Env[k] = f.Values[k]
	}
	return d
}

// ParseBatch resolves a batch value to milliseconds: empty or off is 0.
func ParseBatch(v string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == BatchOff {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	switch {
	case err != nil:
		return 0, fmt.Errorf(`batch %q: not a duration; use a value such as 10m, or "off"`, v)
	case d < BatchMin:
		return 0, fmt.Errorf(`batch %q: must be at least 1m`, v)
	case d > BatchMax:
		return 0, fmt.Errorf(`batch %q: must be at most 24h`, v)
	}
	return d.Milliseconds(), nil
}

// RateLimit returns the rate of an event trigger, or nil when the limit is
// off or the trigger is not an event trigger.
func (t Trigger) RateLimit() *dispatch.RateLimit {
	if t.Family != "event" {
		return nil
	}
	rate, _ := parseLimit(t.Limit)
	return rate
}

// ParseFile reads and parses a JOB.md or TREBI.md with canonical keys only.
func ParseFile(filePath string) (*Job, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filePath, err)
	}
	return ParseBytes(filePath, data)
}

// ParseBytes parses content; filePath is used for errors and name derivation.
func ParseBytes(filePath string, data []byte) (*Job, error) {
	hash := fileHash(data)

	var fm Frontmatter
	body, err := frontmatter.Parse(bytes.NewReader(data), &fm, frontmatter.NewFormat("---", "---", yaml.Unmarshal))
	if err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("parsing frontmatter in %s: %w", filePath, err))
	}
	if fm.FollowupPrompt != "" {
		return parseFail(filePath, data, hash, errors.New("followup_prompt is now continue_prompt.")) //nolint:staticcheck // user-facing sentence
	}

	// An agent name: that differs from the folder basename is a validation
	// error (C.2). The row stays indexed with parse_error.
	if isAgentFile(filePath) && fm.Name != "" && fm.Name != filepath.Base(filepath.Dir(filePath)) {
		return parseFail(filePath, data, hash, fmt.Errorf("agent name %q must equal folder name %q", fm.Name, filepath.Base(filepath.Dir(filePath))))
	}

	if isAgentFile(filePath) && filepath.Base(filepath.Dir(filePath)) == ReservedAgentNobody {
		return parseFail(filePath, data, hash, fmt.Errorf("agent name %q is reserved for routing rules", ReservedAgentNobody))
	}

	if err := normalizeOperatorKeys(filePath, &fm); err != nil {
		return parseFail(filePath, data, hash, err)
	}
	link, err := parseLink(filePath, &fm)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	contactList, err := contacts.Parse(fm.Contacts)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	if fm.ContactsOther != "" && !isAgentFile(filePath) {
		return parseFail(filePath, data, hash, errors.New("contacts_other: belongs in AGENT.md"))
	}
	if len(fm.Outputs) > 0 && isAgentFile(filePath) {
		return parseFail(filePath, data, hash, errors.New("outputs: belongs in a JOB.md"))
	}
	contactsOther, err := contacts.ParseOther(fm.ContactsOther)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	var style *StyleYAML
	if fm.Email != nil {
		style = fm.Email.Style
	}

	memCfg, err := resolveMemory(fm.Memory)
	if err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("memory: %w", err))
	}
	// Agents default to memory on (C.3); jobs stay opt-in.
	if fm.Memory == nil && isAgentFile(filePath) {
		memCfg.Enabled = true
	}

	collections, err := state.ParseCollections(fm.State)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}

	triggers, err := normalizeTriggers(fm.Triggers)
	var evErr *EventTriggerError
	switch {
	case errors.As(err, &evErr):
		return parseFail(filePath, data, hash, err)
	case err != nil:
		return parseFail(filePath, data, hash, fmt.Errorf("triggers: %w", err))
	}
	if err := ValidateIfRunning(fm.Session.IfRunning); err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("session: %w", err))
	}
	if _, err := fm.Session.ContinueMS(); err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("session: %w", err))
	}
	folder, err := NormalizeFolder(fm.Folder)
	if err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("folder: %w", err))
	}
	if folder != "" && isAgentFile(filePath) {
		return parseFail(filePath, data, hash, errors.New("folder: applies only to a job"))
	}
	if fm.KeepRuns != nil && *fm.KeepRuns < 0 {
		return parseFail(filePath, data, hash, errors.New("keep_runs: must be >= 0"))
	}
	if err := fm.Team.kindError(isAgentFile(filePath)); err != nil {
		return parseFail(filePath, data, hash, err)
	}

	// A name: mismatch with the path-derived name is soft (migration reports
	// it); parse keeps the path-derived name for jobs.
	name := deriveName(filePath)

	route, err := notify.ParseSteps(&fm.Notify)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	if !fm.Contact.IsZero() {
		return parseFail(filePath, data, hash, errors.New("contact is removed: each person has an order (trebi notify person)"))
	}
	alerts, alertsSet, err := notify.ParseAlerts(&fm.Alerts)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	artifacts, err := parseArtifacts(fm.Artifacts)
	if err != nil {
		return parseFail(filePath, data, hash, fmt.Errorf("artifacts: %w", err))
	}
	connNames, connSend, err := connectorEntries("connectors", fm.Connectors)
	if err != nil {
		return parseFail(filePath, data, hash, err)
	}
	// Steps make a job a step job when it names no runtime. A file that is
	// not a job keeps its runtime: steps there are an issue, not a type.
	runtime := fm.Runtime
	if len(fm.Steps) > 0 && runtime == "" && kindFromPath(filePath) == "job" {
		runtime = RuntimeSteps
	}
	j := &Job{
		Name:           name,
		FilePath:       filePath,
		Dir:            filepath.Dir(filePath),
		WorkingDir:     fm.WorkingDir,
		EnvFile:        fm.EnvFile,
		Harness:        fm.Harness.Name,
		Model:          fm.Harness.Model,
		Effort:         fm.Harness.Effort,
		Backup:         fm.Harness.Backup,
		Runtime:        runtime,
		Title:          fm.Title,
		Memory:         memCfg.Enabled,
		MemoryOpts:     memCfg,
		State:          collections,
		Env:            fm.Env,
		Session:        fm.Session,
		Triggers:       triggers,
		Inputs:         fm.Inputs,
		Outputs:        fm.Outputs,
		Steps:          fm.Steps,
		OnFail:         OnFail(fm.OnFail),
		Disabled:       fm.Disabled,
		ArchivedAt:     fm.ArchivedAt,
		ContinuePrompt: fm.ContinuePrompt,
		Thread:         strings.TrimSpace(fm.Thread),
		Skills:         stringList(fm.Skills),
		Connectors:     connNames,
		ConnectorSend:  connSend,
		Prompt:         string(bytes.TrimSpace(body)),
		UnlinkedFrom:   fm.UnlinkedFrom,
		Kind:           kindFromPath(filePath),
		Contacts:       fm.Contacts,
		ContactList:    contactList,
		ContactsOther:  contactsOther,
		EmailStyle:     style,
		Kit:            fm.Kit,
		Budget:         fm.Budget,
		Report:         fm.Report,
		Team:           fm.Team,
		Artifacts:      artifacts,
		KeepRuns:       fm.KeepRuns,
		Related:        fm.Related,
		ChatPower:      fm.ChatPower,
		Hash:           hash,
		Description:    fm.Description,
		Folder:         folder,
		Notify:         route,
		NotifySet:      route != nil,
		Alerts:         alerts,
		AlertsSet:      alertsSet,
	}
	if link != nil {
		link.ownSteps = len(j.Steps) > 0 || len(j.Outputs) > 0 || j.OnFail != ""
		j.Link, j.Notes, j.Prompt = link, j.Prompt, ""
	} else if j.IsSteps() {
		j.Notes, j.Prompt = j.Prompt, ""
	}
	j.setID(fm.ID)
	return j, nil
}

func (j *Job) setID(id string) {
	switch {
	case id == "":
		j.IDState = IDMissing
	case ValidID(j.Kind, id):
		j.ID, j.IDState = id, IDOK
	default:
		j.IDState = IDInvalid
	}
}

// ContentHash returns a short content hash for If-Match.
func ContentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func extractFM(data []byte) ([]byte, bool) {
	if !bytes.HasPrefix(data, []byte("---")) {
		return nil, false
	}
	rest := data[3:]
	if i := bytes.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[i+1:]
	}
	end := bytes.Index(rest, []byte("\n---"))
	if end < 0 {
		return nil, false
	}
	return rest[:end], true
}

func normalizeTriggers(raw []TriggerYAML) ([]Trigger, error) {
	var out []Trigger
	idx := 0
	for i, t := range raw {
		if t.Event != "" {
			return nil, &EventTriggerError{Index: i, Connection: t.Event}
		}
		n := 0
		if t.Cron != "" {
			n++
		}
		if t.Every != "" {
			n++
		}
		if n == 0 {
			return nil, fmt.Errorf("trigger entry needs cron or every")
		}
		if n > 1 {
			return nil, fmt.Errorf("trigger entry must set exactly one of cron, every")
		}
		if err := t.removedKey(); err != nil {
			return nil, err
		}
		if err := t.eventOnlyKey(); err != nil {
			return nil, err
		}
		tr := Trigger{
			Raw: t, When: t.When, Timezone: t.Timezone, Disabled: t.Disabled, Index: idx,
			Types: uniqueEntries(t.Types), Manual: t.Manual, Inputs: t.Inputs,
		}
		if t.Cron != "" {
			tr.Family, tr.Cron = "cron", t.Cron
		} else {
			tr.Family, tr.Every = "every", t.Every
		}
		idx++
		out = append(out, tr)
	}
	return out, nil
}

// eventOnlyKey returns the error of the first event-only key that a schedule sets.
func (t TriggerYAML) eventOnlyKey() error {
	switch {
	case t.Limit != "":
		return fmt.Errorf(`"limit" applies only to an event trigger`)
	case len(t.Rooms) > 0:
		return fmt.Errorf(`"rooms" applies only to an event trigger`)
	case len(t.Allowlist) > 0:
		return fmt.Errorf(`"allowlist" applies only to an event trigger`)
	case len(t.Contains) > 0:
		return fmt.Errorf(`"contains" applies only to an event trigger`)
	case t.From != "":
		return fmt.Errorf(`"from" applies only to an event trigger`)
	case t.Replies != "":
		return fmt.Errorf(`"replies" applies only to an event trigger`)
	case t.Batch != "":
		return fmt.Errorf(`"batch" applies only to an event trigger`)
	case t.Chat != "":
		return fmt.Errorf(`"chat" applies only to an event trigger`)
	}
	return nil
}

// ReservedAgentNobody is the rule target that means no agent; no agent has this name.
const ReservedAgentNobody = "nobody"

// EventTriggerError is an event entry in the triggers of a job file.
type EventTriggerError struct {
	Index      int    // position in triggers
	Connection string // the event value
}

func (e *EventTriggerError) Error() string {
	return fmt.Sprintf("triggers[%d]: event triggers are routes now. Move this trigger to routes/%s.yaml in the workspace folder.", e.Index, e.Connection)
}

// NormalizeEventTrigger checks the event filter keys of one route and
// returns the trigger. It does not read event, manual, or disabled: the
// route gives them.
func NormalizeEventTrigger(raw TriggerYAML) (Trigger, error) {
	if err := raw.removedKey(); err != nil {
		return Trigger{}, err
	}
	switch raw.From {
	case "", FromPeople, FromBots, FromAnyone:
	default:
		return Trigger{}, fmt.Errorf(`from %q: use %s, %s, or %s`, raw.From, FromPeople, FromBots, FromAnyone)
	}
	switch raw.Replies {
	case "", RepliesContinue, RepliesOff:
	default:
		return Trigger{}, fmt.Errorf(`replies %q: use %s or %s`, raw.Replies, RepliesContinue, RepliesOff)
	}
	switch raw.Chat {
	case "", ChatListen, ChatReply:
	default:
		return Trigger{}, fmt.Errorf(`chat %q: use %s or %s`, raw.Chat, ChatListen, ChatReply)
	}
	if raw.Chat == ChatReply {
		switch {
		case len(raw.Rooms) == 0:
			return Trigger{}, errors.New(`"chat: reply" needs "rooms"; pick the chats that the job answers`)
		case raw.Replies == RepliesContinue:
			return Trigger{}, errors.New(`"chat: reply" cannot be used with "replies: continue"; the chat keeps the conversation`)
		}
	}
	tr := Trigger{
		Family: "event", Raw: raw, Match: raw.Match, Extract: raw.Extract,
		Allowlist: uniqueEntries(raw.Allowlist), Rooms: uniqueEntries(raw.Rooms),
		Contains: uniqueEntries(raw.Contains), From: raw.From, Replies: raw.Replies, Chat: raw.Chat,
		Limit: raw.Limit, Batch: raw.Batch, Types: uniqueEntries(raw.Types), Inputs: raw.Inputs,
	}
	rate, err := parseLimit(raw.Limit)
	if err != nil {
		return Trigger{}, err
	}
	tr.EffectiveLimit = rate.String()
	if tr.BatchMS, err = ParseBatch(raw.Batch); err != nil {
		return Trigger{}, err
	}
	if tr.BatchMS > 0 && raw.Replies == RepliesContinue {
		return Trigger{}, errors.New(`"batch" cannot be used with "replies: continue"; a batch has no single conversation`)
	}
	if tr.BatchMS > 0 && raw.Chat == ChatReply {
		return Trigger{}, errors.New(`"batch" cannot be used with "chat: reply"; a batch has no single message to answer`)
	}
	return tr, nil
}

func deriveName(filePath string) string {
	base := filepath.Base(filePath)
	dir := filepath.Base(filepath.Dir(filePath))
	switch strings.ToLower(base) {
	case "job.md":
		return dir
	case "agent.md":
		return dir // discover rewrites to agents/<name>
	default:
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
}

func kindFromPath(path string) string {
	switch strings.ToLower(filepath.Base(path)) {
	case "agent.md":
		return "agent"
	default:
		return "job"
	}
}

// WhenEnd is how a when: gate ended when it did not fire. The values are
// the end reasons of the step row of the gate (runs.StepEnd).
type WhenEnd string

// The ends of a when: gate.
const (
	WhenFire     WhenEnd = ""         // the match was true, or the gate has no match
	WhenNoMatch  WhenEnd = "no_match" // the match was false
	WhenMatchErr WhenEnd = "match"    // the match or the extract has an error
	WhenExit     WhenEnd = "exit"     // the command ended with a code outside 0 and allow_exit
	WhenTimeout  WhenEnd = "timeout"  // the command did not end in its time limit
	WhenSpawn    WhenEnd = "spawn"    // the command did not start
)

// WhenResult is the outcome of a schedule when: gate. Fire or Skip says
// whether it fires. A result that fires has WhenFire; a result that skips
// says why in End and keeps what the command wrote.
type WhenResult struct {
	Fire   bool
	Skip   bool
	Vars   map[string]string
	Error  string
	Stdout string
	// Stderr is what the command wrote to its error output.
	Stderr string
	// Exit is how the command ended: its code, or -1 when a signal ended it.
	Exit int
	// Matched is the result of the match. It is false when the match did not run.
	Matched bool
	// Command is the run: text of the gate. The times bound the command and
	// the match.
	Command   string
	StartedAt time.Time
	EndedAt   time.Time
	End       WhenEnd
}

// EvalWhen runs the shell gate and JS match/extract (B25).
func EvalWhen(ctx context.Context, w *WhenYAML, cwd string, env map[string]string) (res WhenResult) {
	if w == nil || strings.TrimSpace(w.Match) == "" {
		return WhenResult{Fire: true}
	}
	cctx, cancel := context.WithTimeout(ctx, w.gateTimeout())
	defer cancel()

	res = WhenResult{Command: w.command(), StartedAt: time.Now()}
	defer func() { res.EndedAt = time.Now() }()
	var stdout, stderr bytes.Buffer
	exitCode := 0
	if runCmd := res.Command; runCmd != "" {
		var skip *WhenResult
		exitCode, skip = w.runGate(cctx, runCmd, cwd, env, &stdout, &stderr)
		if skip != nil {
			skip.Command, skip.StartedAt = runCmd, res.StartedAt
			return *skip
		}
	}
	res.Exit, res.Stdout, res.Stderr = exitCode, stdout.String(), stderr.String()
	event := map[string]any{
		"stdout": res.Stdout,
		"stderr": res.Stderr,
		"exit":   exitCode,
		"lines":  strings.Split(res.Stdout, "\n"),
	}
	m := dispatch.EvalMatch(cctx, w.Match, w.Extract, event)
	if m.Error != "" {
		res.Error, res.Skip, res.End = m.Error, true, WhenMatchErr
		return res
	}
	res.Matched, res.Vars = m.Matched, m.Vars
	if !m.Matched {
		res.Skip, res.End = true, WhenNoMatch
		return res
	}
	res.Fire = true
	return res
}

// gateTimeout returns the configured timeout or the 30s default.
func (w *WhenYAML) gateTimeout() time.Duration {
	timeout := 30 * time.Second
	if w.Timeout != "" {
		if d, err := time.ParseDuration(w.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	return timeout
}

// command renders run: (string or list) as one shell command.
func (w *WhenYAML) command() string {
	switch v := w.Run.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, p := range v {
			parts = append(parts, fmt.Sprint(p))
		}
		return strings.Join(parts, " ")
	default:
		if w.Run != nil {
			return fmt.Sprint(w.Run)
		}
		return ""
	}
}

// runGate runs the shell command into stdout/stderr. A non-nil result means
// the gate decided to skip; otherwise the exit code is allowed.
func (w *WhenYAML) runGate(ctx context.Context, runCmd, cwd string, env map[string]string, stdout, stderr *bytes.Buffer) (int, *WhenResult) {
	cmd := exec.CommandContext(ctx, "sh", "-c", runCmd)
	if w.Cwd != "" {
		cmd.Dir = w.Cwd
	} else if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	for k, v := range w.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	exitCode := 0
	skip := func(end WhenEnd, text string) *WhenResult {
		return &WhenResult{Skip: true, End: end, Error: text, Exit: exitCode, Stdout: stdout.String(), Stderr: stderr.String()}
	}
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		switch {
		case ctx.Err() != nil:
			// The time limit of the gate ended the command.
			return exitCode, skip(WhenTimeout, "when: timeout")
		case exitErr == nil:
			return exitCode, skip(WhenSpawn, err.Error())
		}
	}
	allowed := map[int]bool{0: true}
	for _, c := range w.AllowExit {
		allowed[c] = true
	}
	if !allowed[exitCode] {
		return exitCode, skip(WhenExit, fmt.Sprintf("exit %d", exitCode))
	}
	return exitCode, nil
}

func isAgentFile(path string) bool {
	return strings.EqualFold(filepath.Base(path), "AGENT.md")
}

// resolveMemory accepts bool, a non-empty string (legacy, true), nil, or a
// map of the three option keys. Object form implies enabled.
func resolveMemory(raw any) (MemoryConfig, error) {
	switch v := raw.(type) {
	case nil:
		return MemoryConfig{}, nil
	case bool:
		return MemoryConfig{Enabled: v}, nil
	case string:
		return MemoryConfig{Enabled: strings.TrimSpace(v) != ""}, nil
	case map[string]any:
		return memoryFromMap(v)
	case map[any]any:
		conv := make(map[string]any, len(v))
		for k, val := range v {
			conv[fmt.Sprint(k)] = val
		}
		return memoryFromMap(conv)
	default:
		return MemoryConfig{}, fmt.Errorf("expected bool or map, got %T", raw)
	}
}

func memoryFromMap(m map[string]any) (MemoryConfig, error) {
	cfg := MemoryConfig{Enabled: true}
	for k, v := range m {
		switch k {
		case "max_bytes":
			n, err := memoryInt(k, v)
			if err != nil {
				return MemoryConfig{}, err
			}
			if n < 0 {
				return MemoryConfig{}, fmt.Errorf("max_bytes: must be >= 0, got %d", n)
			}
			cfg.MaxBytes = &n
		case "require_note":
			b, ok := v.(bool)
			if !ok {
				return MemoryConfig{}, fmt.Errorf("require_note: expected bool, got %T", v)
			}
			cfg.RequireNote = &b
		default:
			return MemoryConfig{}, fmt.Errorf("unknown key %q (known: require_note, max_bytes)", k)
		}
	}
	return cfg, nil
}

func memoryInt(key string, v any) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case uint64:
		return int(n), nil
	default:
		return 0, fmt.Errorf("%s: expected int, got %T", key, v)
	}
}

// stringList normalizes YAML scalar-or-list fields used by legacy frontmatter.
func stringList(raw any) []string {
	switch value := raw.(type) {
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			switch v := item.(type) {
			case string:
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					out = append(out, trimmed)
				}
			case fmt.Stringer:
				if trimmed := strings.TrimSpace(v.String()); trimmed != "" {
					out = append(out, trimmed)
				}
			default:
				if text := strings.TrimSpace(fmt.Sprint(v)); text != "" && text != "<nil>" {
					out = append(out, text)
				}
			}
		}
		return out
	case string:
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return []string{trimmed}
		}
	}
	return nil
}

// parseLimit resolves a limit value: empty is DefaultLimit, off is nil.
func parseLimit(v string) (*dispatch.RateLimit, error) {
	v = strings.TrimSpace(v)
	switch v {
	case "":
		v = DefaultLimit
	case LimitOff:
		return nil, nil
	}
	rate := dispatch.ParseRateLimit(v)
	if rate == nil {
		return nil, fmt.Errorf(`limit %q: use N/<duration> such as 15/10m, or "off"`, v)
	}
	return rate, nil
}

// uniqueEntries drops empty and duplicate entries and keeps the order.
func uniqueEntries(in []string) []string {
	var out []string
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func fileHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// NormalizeFolder trims a folder label and checks the one-level rule.
func NormalizeFolder(v string) (string, error) {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "", nil
	case strings.ContainsAny(v, `/\`):
		return "", fmt.Errorf("folder %q: use one folder name; nested folders are not supported", v)
	case utf8.RuneCountInString(v) > 64:
		return "", fmt.Errorf("folder %q: use at most 64 characters", v)
	case strings.IndexFunc(v, unicode.IsControl) >= 0:
		return "", fmt.Errorf("folder %q: remove control characters", v)
	}
	return v, nil
}

// SendModesOf reads the send modes of a raw connectors value, for example
// the connectors key of a patch. A bad value has no modes.
func SendModesOf(raw any) map[string]SendMode {
	_, send, _ := connectorEntries("connectors", raw)
	return send
}

// kitSources says where each default-tier kit field came from: the template
// or the agent. A field with no value has no entry.
func kitSources(kit *KitYAML, l *Link) map[string]string {
	out := map[string]string{}
	set := func(field string, has bool) {
		switch {
		case !has:
		case l != nil && l.Sources[field] == ChoiceTemplate:
			out[field] = ChoiceTemplate
		default:
			out[field] = ChoiceAgent
		}
	}
	set("connectors", len(kit.Connectors) > 0)
	set("skills", len(kit.Skills) > 0)
	set("skill_policy", kit.SkillPolicy != nil)
	return out
}

// connectorEntries reads a connectors list: each item is a connection slug or
// a {name, send} map. prefix names the key in an error. A single scalar is a
// list of one.
func connectorEntries(prefix string, raw any) (names []string, send map[string]SendMode, err error) {
	var items []any
	switch v := raw.(type) {
	case nil:
		return nil, nil, nil
	case []any:
		items = v
	case []string:
		return v, nil, nil
	default:
		items = []any{v}
	}
	seen := map[string]bool{}
	for i, item := range items {
		name, mode, err := connectorEntry(prefix, i, item)
		if err != nil {
			return nil, nil, err
		}
		if name == "" {
			continue
		}
		if seen[name] {
			return nil, nil, fmt.Errorf("%s: %s is listed twice", prefix, name)
		}
		seen[name] = true
		names = append(names, name)
		if mode != "" {
			if name == EmailConnector {
				return nil, nil, fmt.Errorf("%s[%s].send: email always sends through Trebi; remove send", prefix, name)
			}
			if send == nil {
				send = map[string]SendMode{}
			}
			send[name] = mode
		}
	}
	return names, send, nil
}

// connectorEntry reads one item of a connectors list.
func connectorEntry(prefix string, i int, item any) (string, SendMode, error) {
	var m map[string]any
	switch t := item.(type) {
	case nil:
		return "", "", nil
	case []any:
		return "", "", fmt.Errorf("%s[%d]: use a connection slug or {name, send}", prefix, i)
	case map[string]any:
		m = t
	default:
		return strings.TrimSpace(fmt.Sprint(t)), "", nil
	}
	var name string
	var mode SendMode
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
		switch k {
		case "name":
			name = strings.TrimSpace(fmt.Sprint(v))
		case "send":
			mode = SendMode(strings.TrimSpace(fmt.Sprint(v)))
		default:
			return "", "", fmt.Errorf("%s[%d]: unknown key %q", prefix, i, k)
		}
	}
	if name == "" {
		return "", "", fmt.Errorf("%s[%d]: use a connection slug or {name, send}", prefix, i)
	}
	if _, set := m["send"]; set && !mode.Valid() {
		return "", "", fmt.Errorf("%s[%s].send: use trebi or direct", prefix, name)
	}
	return name, mode, nil
}

func parseFail(path string, data []byte, hash string, err error) (*Job, error) {
	j := &Job{
		Name:       deriveName(path),
		FilePath:   path,
		Dir:        filepath.Dir(path),
		ParseError: err.Error(),
		Hash:       hash,
		Kind:       kindFromPath(path),
	}
	j.setID(scanID(data))
	j.ArchivedAt = scanKey(data, "archived_at")
	return j, err
}
