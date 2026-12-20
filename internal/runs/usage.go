// The usage of the resources over many runs: what the last runs of a job
// used. A view joins the parts of one run as Resources does, and then
// counts the runs that give and that use each item.
package runs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// JobUsageOpts selects the runs of the job usage view.
type JobUsageOpts struct {
	WorkspaceID, JobID string
	// Runs is the count of runs to read, newest first. 0 reads the default
	// count. A count above the maximum reads the maximum.
	Runs int
}

// UsageItem is one skill, connector, or tool over the runs of a read.
// GivenRuns is the count of runs that give the item. UsedRuns is the
// count of runs that use it. Calls is the sum of the calls. Each other
// field comes from the newest run that has it.
type UsageItem struct {
	Kind  ResourceKind `json:"kind"`
	Name  string       `json:"name"`
	Ref   string       `json:"ref,omitempty"`
	Scope skills.Scope `json:"scope,omitempty"`
	Path  string       `json:"path,omitempty"`
	ID    string       `json:"id,omitempty"`
	Slug  string       `json:"slug,omitempty"`
	Title string       `json:"title,omitempty"`
	// Tool is the command that a skill is for.
	Tool         string   `json:"tool,omitempty"`
	Coverage     Coverage `json:"coverage,omitempty"`
	GivenRuns    int      `json:"given_runs"`
	UsedRuns     int      `json:"used_runs"`
	Calls        int      `json:"calls"`
	ScriptRunner bool     `json:"script_runner,omitempty"`
}

// UsageHintKind is the kind of a hint of the job usage view.
type UsageHintKind string

// UsageHint names one item of the job usage view that needs a look. The
// UI writes the text. ToolRuns is the count of runs that use Tool.
type UsageHint struct {
	Kind      UsageHintKind `json:"kind"`
	ItemKind  ResourceKind  `json:"item_kind"`
	Name      string        `json:"name"`
	Tool      string        `json:"tool,omitempty"`
	GivenRuns int           `json:"given_runs"`
	UsedRuns  int           `json:"used_runs"`
	ToolRuns  int           `json:"tool_runs"`
}

// JobUsage is what the last runs of a job used. Runs is the count of
// runs that the view read. Since is the start of the oldest of them.
type JobUsage struct {
	JobID      string      `json:"job_id"`
	Runs       int         `json:"runs"`
	Since      *time.Time  `json:"since,omitempty"`
	Skills     []UsageItem `json:"skills"`
	Connectors []UsageItem `json:"connectors"`
	Tools      []UsageItem `json:"tools"`
	// BasicTools is the count of basic tools that the runs used. They are
	// not in Tools.
	BasicTools int         `json:"basic_tools"`
	Hints      []UsageHint `json:"hints"`
}

// usageRun is one run of a usage read.
type usageRun struct {
	id, workspace string
	// startedAt is the RFC3339Nano text of the start of the run.
	startedAt string
}

// usageEntry is one item of a usageTally. source is the source of a
// skill, for the hints.
type usageEntry struct {
	UsageItem
	source string
}

// usageTally counts the items over the runs of a read.
type usageTally struct {
	list  []*usageEntry
	byKey map[string]*usageEntry
}

const (
	// The hints of the job usage view.
	HintUnusedConnector UsageHintKind = "unused_connector"
	HintUnusedSkill     UsageHintKind = "unused_skill"
	HintSkillRarelyRead UsageHintKind = "skill_rarely_read"

	// defaultUsageRuns and maxUsageRuns bound the Runs of a job usage.
	defaultUsageRuns = 30
	maxUsageRuns     = 200
	// hintMinRuns is the count of runs that a hint needs. A skill of the
	// hint HintSkillRarelyRead is read in less than 1 of hintMinRuns of
	// the runs that use its tool.
	hintMinRuns = 5
)

// ErrUsage marks a rejected usage request.
var ErrUsage = errors.New("invalid usage request")

// fill takes the value of each empty field from the item of one run.
func (u *UsageItem) fill(r *Resource) {
	u.Ref = cmp.Or(u.Ref, r.Ref)
	u.Scope = cmp.Or(u.Scope, r.Scope)
	u.Path = cmp.Or(u.Path, r.Path)
	u.ID = cmp.Or(u.ID, r.ID)
	u.Slug = cmp.Or(u.Slug, r.Slug)
	u.Title = cmp.Or(u.Title, r.Title)
	u.Tool = cmp.Or(u.Tool, r.Tool)
	u.Coverage = cmp.Or(u.Coverage, r.Coverage)
	u.ScriptRunner = u.ScriptRunner || r.ScriptRunner
}

// add counts the item of one run: the runs that give it, the runs that
// use it, and its calls.
func (t *usageTally) add(r *Resource) {
	key := string(r.Kind) + "/" + r.Name
	e := t.byKey[key]
	if e == nil {
		if t.byKey == nil {
			t.byKey = map[string]*usageEntry{}
		}
		e = &usageEntry{UsageItem: UsageItem{Kind: r.Kind, Name: r.Name}}
		t.list, t.byKey[key] = append(t.list, e), e
	}
	if r.Given {
		e.GivenRuns++
	}
	if r.Used {
		e.UsedRuns++
	}
	e.Calls += r.Count
	e.source = cmp.Or(e.source, r.Source)
	e.fill(r)
}

// items gives the items of a kind: used_runs down, then by name. A
// basic tool is not in the list.
func (t *usageTally) items(kind ResourceKind) []UsageItem {
	out := []UsageItem{}
	for _, e := range t.list {
		if e.Kind == kind && e.Coverage != CoverageBasic {
			out = append(out, e.UsageItem)
		}
	}
	slices.SortFunc(out, func(a, b UsageItem) int {
		return cmp.Or(cmp.Compare(b.UsedRuns, a.UsedRuns), strings.Compare(a.Name, b.Name))
	})
	return out
}

// basicTools counts the basic tools.
func (t *usageTally) basicTools() int {
	n := 0
	for _, e := range t.list {
		if e.Kind == ResourceTool && e.Coverage == CoverageBasic {
			n++
		}
	}
	return n
}

// hints gives the hints of a job usage: by kind, then given_runs down,
// then by name.
func (t *usageTally) hints() []UsageHint {
	toolRuns := map[string]int{}
	for _, e := range t.list {
		if e.Kind == ResourceTool {
			toolRuns[e.Name] = e.UsedRuns
		}
	}
	out := []UsageHint{}
	for _, e := range t.list {
		if h, ok := e.hint(toolRuns); ok {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b UsageHint) int {
		return cmp.Or(strings.Compare(string(a.Kind), string(b.Kind)), cmp.Compare(b.GivenRuns, a.GivenRuns), strings.Compare(a.Name, b.Name))
	})
	return out
}

// hint gives the hint of an entry. toolRuns is the count of runs that
// used each tool. A skill that no run reads gets HintUnusedSkill when
// its source is Trebi, and no other hint.
func (e *usageEntry) hint(toolRuns map[string]int) (UsageHint, bool) {
	h := UsageHint{ItemKind: e.Kind, Name: e.Name, GivenRuns: e.GivenRuns, UsedRuns: e.UsedRuns}
	switch {
	case e.GivenRuns < hintMinRuns:
		return h, false
	case e.Kind == ResourceConnector && e.UsedRuns == 0:
		h.Kind = HintUnusedConnector
	case e.Kind == ResourceSkill && e.source == SkillSourceTrebi && e.UsedRuns == 0:
		h.Kind = HintUnusedSkill
	case e.Kind == ResourceSkill && e.UsedRuns > 0 && toolRuns[e.Tool] >= hintMinRuns && e.UsedRuns*hintMinRuns < toolRuns[e.Tool]:
		h.Kind, h.Tool, h.ToolRuns = HintSkillRarelyRead, e.Tool, toolRuns[e.Tool]
	default:
		return h, false
	}
	return h, true
}

// usageLimit gives the count of runs that a job usage reads: the default
// for a count that is not above 0, and never more than the maximum.
func usageLimit(n int) int {
	if n <= 0 {
		return defaultUsageRuns
	}
	return min(n, maxUsageRuns)
}

// JobUsage gives what the last runs of a job used: the skills, the
// connectors, and the tools, each with the count of runs that give it
// and the count of runs that use it. It also gives one hint for each
// given item that the runs do not use.
func (s *Service) JobUsage(ctx context.Context, o JobUsageOpts) (*JobUsage, error) {
	if o.JobID == "" {
		return nil, fmt.Errorf("%w: job_id is empty", ErrUsage)
	}
	q, args := `SELECT id, workspace_id, started_at FROM runs WHERE job_id = ?`, []any{o.JobID}
	if o.WorkspaceID != "" {
		q, args = q+` AND workspace_id = ?`, append(args, o.WorkspaceID)
	}
	runs, err := s.usageRunList(ctx, q+` ORDER BY started_at DESC, id DESC LIMIT ?`, append(args, usageLimit(o.Runs))...)
	if err != nil {
		return nil, fmt.Errorf("job usage %s: %w", o.JobID, err)
	}
	tally := &usageTally{}
	err = s.foldUsage(ctx, runs, func(_ usageRun, set *resourceSet) {
		for _, item := range set.list {
			tally.add(item)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("job usage %s: %w", o.JobID, err)
	}
	out := &JobUsage{
		JobID: o.JobID, Runs: len(runs), BasicTools: tally.basicTools(),
		Skills: tally.items(ResourceSkill), Connectors: tally.items(ResourceConnector), Tools: tally.items(ResourceTool), Hints: tally.hints(),
	}
	if len(runs) > 0 {
		since := store.ParseTS(runs[len(runs)-1].startedAt)
		out.Since = &since
	}
	return out, nil
}

// usageRunList reads the runs of a read, newest first. q selects id,
// workspace_id, and started_at.
func (s *Service) usageRunList(ctx context.Context, q string, args ...any) ([]usageRun, error) {
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only rows
	var out []usageRun
	for rows.Next() {
		var r usageRun
		if err := rows.Scan(&r.id, &r.workspace, &r.startedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// foldUsage reads the rows of each run and joins the parts of the run
// as Resources does. It gives the items of each run to add.
func (s *Service) foldUsage(ctx context.Context, runs []usageRun, add func(usageRun, *resourceSet)) error {
	for _, run := range runs {
		rows, err := s.resourceRows(ctx, run.id)
		if err != nil {
			return err
		}
		set := &resourceSet{}
		for _, row := range rows {
			set.add(row)
		}
		add(run, set)
	}
	return nil
}
