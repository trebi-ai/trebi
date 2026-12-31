package job

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/contacts"
	"gopkg.in/yaml.v3"
)

// EmailYAML is the email block of AGENT.md. Accept is a probe for the old
// key: the parse refuses it and names the fix.
type EmailYAML struct {
	Accept yaml.Node  `yaml:"accept,omitempty"`
	Style  *StyleYAML `yaml:"style,omitempty"`
}

// StyleYAML changes the house style of the HTML mail. An empty field keeps
// the house value.
type StyleYAML struct {
	Accent string `yaml:"accent,omitempty" json:"accent,omitempty"` // #rgb or #rrggbb
	Logo   string `yaml:"logo,omitempty" json:"logo,omitempty"`     // https URL of an image
	Footer string `yaml:"footer,omitempty" json:"footer,omitempty"` // one line of plain text
	// Palette, Font, and Radius set the series colors, the font family, and
	// the corner radius of a report page and mail.
	Palette []string `yaml:"palette,omitempty" json:"palette,omitempty"`
	Font    string   `yaml:"font,omitempty" json:"font,omitempty"`
	Radius  *int     `yaml:"radius,omitempty" json:"radius,omitempty"`
}

var (
	hexColor   = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,2}$`)
	fontFamily = regexp.MustCompile(`^[A-Za-z0-9 -]{1,64}$`) // no quotes: the value goes into CSS as is
)

func (s StyleYAML) Validate() error {
	if s.Accent != "" && !hexColor.MatchString(s.Accent) {
		return fmt.Errorf("email.style.accent %q must be a color such as #2563eb", s.Accent)
	}
	if s.Logo != "" {
		u, err := url.Parse(s.Logo)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("email.style.logo must be an https URL")
		}
	}
	if len(s.Footer) > 200 || strings.ContainsAny(s.Footer, "\r\n") {
		return fmt.Errorf("email.style.footer must be one line of at most 200 characters")
	}
	if len(s.Palette) > 8 {
		return fmt.Errorf("email.style.palette has %d colors; the maximum is 8", len(s.Palette))
	}
	for _, c := range s.Palette {
		if !hexColor.MatchString(c) {
			return fmt.Errorf("email.style.palette color %q must be a color such as #2563eb", c)
		}
	}
	if s.Font != "" && !fontFamily.MatchString(s.Font) {
		return fmt.Errorf("email.style.font %q must be one font family name of letters, digits, spaces, and hyphens", s.Font)
	}
	if s.Radius != nil && (*s.Radius < 0 || *s.Radius > 24) {
		return fmt.Errorf("email.style.radius %d must be from 0 to 24", *s.Radius)
	}
	return nil
}

// Merge returns s with each empty field taken from base.
func (s *StyleYAML) Merge(base StyleYAML) StyleYAML {
	if s == nil {
		return base
	}
	palette := s.Palette
	if len(palette) == 0 {
		palette = base.Palette
	}
	return StyleYAML{
		Accent:  cmp.Or(s.Accent, base.Accent),
		Logo:    cmp.Or(s.Logo, base.Logo),
		Footer:  cmp.Or(s.Footer, base.Footer),
		Palette: palette,
		Font:    cmp.Or(s.Font, base.Font),
		Radius:  cmp.Or(s.Radius, base.Radius),
	}
}

// EmailConnector is the built-in connector name for native email. A kit or
// job lists it next to managed connectors; no connection row backs it.
const EmailConnector = "email"

// RecordsConnector is the built-in connector name for the records of a job.
// A step uses it with no entry in connectors.
const RecordsConnector = "records"

// NotifyConnector is the built-in connector name for the notifications of
// Trebi. A step uses it with no entry in connectors.
const NotifyConnector = "notify"

// The actions of a records step.
const (
	RecordsKeepNew = "keep_new"
	RecordsFind    = "find"
	RecordsSave    = "save"
)

// KitYAML is an agent's reusable run configuration. Owned jobs may inherit
// it; job-level values take precedence (plan A.10 and Part J). Connectors
// merge: a job adds to the kit list.
type KitYAML struct {
	Env        map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Skills     []string          `yaml:"skills,omitempty" json:"skills,omitempty"`
	Connectors []string          `yaml:"connectors,omitempty" json:"connectors,omitempty"`
	// Send holds the send mode of each connection that the kit sets. A
	// connection with no entry takes its default.
	Send map[string]SendMode `yaml:"-" json:"send,omitempty"`
	// EnvFile false stops the working dir .env load for owned jobs.
	EnvFile *bool `yaml:"env_file,omitempty" json:"env_file,omitempty"`
	// SkillPolicy controls the skills that the agent and its jobs make.
	SkillPolicy *SkillPolicyYAML `yaml:"skill_policy,omitempty" json:"skill_policy,omitempty"`
	// WorkingDir is the expanded working_dir of the owner agent. Job.OwnerKit
	// sets it; it is not a kit key.
	WorkingDir string `yaml:"-" json:"-"`
	// Harness, Model, Effort, and Backup come from the harness node of the
	// owner agent. Job.OwnerKit sets them; they are not kit keys.
	Harness string `yaml:"-" json:"-"`
	Model   string `yaml:"-" json:"-"`
	Effort  string `yaml:"-" json:"-"`
	Backup  *bool  `yaml:"-" json:"-"`
	// TemplateHarness is the harness default of the template of a linked
	// agent. Job.OwnerKit sets it. Source maps connectors, skills and
	// skill_policy to the place of the value: agent or template.
	TemplateHarness HarnessSpec       `yaml:"-" json:"-"`
	Source          map[string]string `yaml:"-" json:"-"`
}

// SendMode says how a run messages people through a connection. In trebi
// mode the run sends through Trebi, which checks the contacts. In direct mode
// the run uses the tools of the connection, and Trebi cannot check them.
type SendMode string

// Send modes.
const (
	SendTrebi  SendMode = "trebi"
	SendDirect SendMode = "direct"
)

// Valid reports whether m is a known send mode.
func (m SendMode) Valid() bool { return m == SendTrebi || m == SendDirect }

// UnmarshalYAML reads the connectors list: each item is a connection slug or
// a {name, send} map.
func (k *KitYAML) UnmarshalYAML(n *yaml.Node) error {
	type plain KitYAML
	var out plain
	var list any
	rest := *n
	rest.Content = nil
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "connectors" {
			rest.Content = append(rest.Content, n.Content[i], n.Content[i+1])
			continue
		}
		if err := n.Content[i+1].Decode(&list); err != nil {
			return err
		}
	}
	if err := rest.Decode(&out); err != nil {
		return err
	}
	var err error
	if out.Connectors, out.Send, err = connectorEntries("kit.connectors", list); err != nil {
		return err
	}
	*k = KitYAML(out)
	return nil
}

// MarshalYAML writes a connection with a send mode as {name, send} and the
// others as scalars.
func (k KitYAML) MarshalYAML() (any, error) {
	type plain KitYAML
	var n yaml.Node
	if err := n.Encode(plain(k)); err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "connectors" {
			continue
		}
		seq := n.Content[i+1]
		for j, item := range seq.Content {
			mode, ok := k.Send[item.Value]
			if !ok {
				continue
			}
			var entry yaml.Node
			if err := entry.Encode(map[string]string{"name": item.Value, "send": string(mode)}); err != nil {
				return nil, err
			}
			seq.Content[j] = &entry
		}
	}
	return &n, nil
}

// SendLoosened reports the first connection (in name order) that next sets
// to direct and old did not. Only a person may make that change.
func SendLoosened(old, next map[string]SendMode) (string, bool) {
	for _, slug := range slices.Sorted(maps.Keys(next)) {
		if next[slug] == SendDirect && old[slug] != SendDirect {
			return slug, true
		}
	}
	return "", false
}

// SkillPolicyYAML is kit.skill_policy. kit is a protected key, so an agent
// cannot change its own policy.
type SkillPolicyYAML struct {
	// Create false refuses all skill writes of the agent and its jobs.
	Create *bool `yaml:"create,omitempty" json:"create,omitempty"`
	// Review keeps a new skill out of runs until the user approves it.
	Review bool `yaml:"review,omitempty" json:"review,omitempty"`
}

// CanCreate reports whether the agent and its jobs may write skills. The
// default is true.
func (p *SkillPolicyYAML) CanCreate() bool { return p == nil || p.Create == nil || *p.Create }

// Reviewed reports whether a new skill waits for approval.
func (p *SkillPolicyYAML) Reviewed() bool { return p != nil && p.Review }

// BudgetYAML is the optional monthly spend guardrail.
type BudgetYAML struct {
	MonthlyUSD float64 `yaml:"monthly_usd,omitempty"`
	OnExceed   string  `yaml:"on_exceed,omitempty"` // pause | alert; empty is pause
}

// TeamYAML limits which agents an agent may ask. A nil CanAsk is every
// agent of the workspace; Chains false keeps the agent out of all chains.
// Handoff is for a job: it sets whether a run of the job may hand work to
// agents, and it overrides the default that the trigger decides.
type TeamYAML struct {
	CanAsk  []string `yaml:"can_ask,omitempty" json:"can_ask,omitempty"`
	Chains  *bool    `yaml:"chains,omitempty" json:"chains,omitempty"`
	Handoff *bool    `yaml:"handoff,omitempty" json:"handoff,omitempty"`
}

// InChains reports whether the agent asks and takes asks. The default is true.
func (t *TeamYAML) InChains() bool {
	return t == nil || t.Chains == nil || *t.Chains
}

// Allows reports whether the agent may ask the agent with this short name.
func (t *TeamYAML) Allows(name string) bool {
	return t == nil || t.CanAsk == nil || slices.Contains(t.CanAsk, name)
}

// kindError rejects a key that belongs to the other file kind. A job uses
// the team of its owner agent.
func (t *TeamYAML) kindError(agent bool) error {
	switch {
	case t == nil:
		return nil
	case agent && t.Handoff != nil:
		return errors.New("team.handoff belongs in the JOB.md of a job")
	case !agent && (t.CanAsk != nil || t.Chains != nil):
		return errors.New("team.can_ask and team.chains belong in AGENT.md. A job uses the team of its owner agent")
	}
	return nil
}

// ArtifactYAML is one file that the run saves as an artifact version when
// it completes.
type ArtifactYAML struct {
	Path  string `yaml:"path" json:"path"`
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Title string `yaml:"title,omitempty" json:"title,omitempty"`
}

// ReportYAML configures the optional recurring portfolio report.
type ReportYAML struct {
	Cron  string   `yaml:"cron,omitempty"`
	Every string   `yaml:"every,omitempty"`
	To    []string `yaml:"to,omitempty"`
}

// Recipients parses report.to. A report goes by email, so a channel entry is
// an error.
func (r *ReportYAML) Recipients() (contacts.List, error) {
	list, err := contacts.Parse(r.To)
	if err == nil {
		err = list.EmailOnly()
	}
	var le *contacts.ListError
	if errors.As(err, &le) {
		return nil, le.In("report.to")
	}
	return list, err
}

var artifactNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidArtifactName reports whether name is an artifact slug.
func ValidArtifactName(name string) bool { return artifactNameRE.MatchString(name) }

// ArtifactSlug turns a file stem or a title into an artifact name.
func ArtifactSlug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	return out
}

// parseArtifacts checks the artifacts entries and fills the default name and
// title.
func parseArtifacts(in []ArtifactYAML) ([]ArtifactYAML, error) {
	out := make([]ArtifactYAML, 0, len(in))
	seen := map[string]bool{}
	for i, a := range in {
		p := strings.TrimSpace(a.Path)
		clean := path.Clean(strings.ReplaceAll(p, "\\", "/"))
		switch {
		case p == "":
			return nil, fmt.Errorf("entry %d: path is required", i+1)
		case path.IsAbs(clean) || strings.HasPrefix(p, "~") || clean == ".." || strings.HasPrefix(clean, "../"):
			return nil, fmt.Errorf("entry %d: path %q must be inside the working dir", i+1, p)
		}
		if a.Name == "" {
			a.Name = ArtifactSlug(strings.TrimSuffix(path.Base(clean), path.Ext(clean)))
		}
		if !ValidArtifactName(a.Name) {
			return nil, fmt.Errorf("entry %d: name %q must match %s", i+1, a.Name, artifactNameRE)
		}
		if seen[a.Name] {
			return nil, fmt.Errorf("entry %d: duplicate name %q", i+1, a.Name)
		}
		seen[a.Name] = true
		if a.Title == "" {
			a.Title = a.Name
		}
		out = append(out, ArtifactYAML{Path: clean, Name: a.Name, Title: a.Title})
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// normalizeOperatorKeys checks the operator-only keys and rejects them where
// they do not belong. Job files cannot carry any operator key.
func normalizeOperatorKeys(path string, fm *Frontmatter) error {
	kind := kindFromPath(path)
	if kind == "job" && (fm.Email != nil || fm.Kit != nil || fm.Budget != nil || fm.Report != nil) {
		return fmt.Errorf("operator keys email, kit, budget, and report are not allowed in JOB.md")
	}
	if kind == "job" && fm.ChatPower != nil {
		return errors.New("chat_power: belongs in AGENT.md")
	}
	if err := fm.Budget.normalize(); err != nil {
		return err
	}
	if fm.Report != nil {
		if (fm.Report.Cron == "") == (fm.Report.Every == "") {
			return fmt.Errorf("report: set exactly one of cron or every")
		}
		if _, err := fm.Report.Recipients(); err != nil {
			return err
		}
	}
	return fm.Email.validate()
}

// normalize checks the budget and fills the default on_exceed. A nil budget
// is valid.
func (b *BudgetYAML) normalize() error {
	if b == nil {
		return nil
	}
	if b.MonthlyUSD <= 0 {
		return fmt.Errorf("budget.monthly_usd must be greater than zero")
	}
	if b.OnExceed == "" {
		b.OnExceed = "pause"
	}
	if b.OnExceed != "pause" && b.OnExceed != "alert" {
		return fmt.Errorf("budget.on_exceed must be pause or alert")
	}
	return nil
}

// validate refuses the removed accept key and checks the style. A nil block
// is valid.
func (e *EmailYAML) validate() error {
	if e == nil {
		return nil
	}
	if !e.Accept.IsZero() {
		return errors.New("email.accept: renamed to contacts")
	}
	if e.Style != nil {
		return e.Style.Validate()
	}
	return nil
}
