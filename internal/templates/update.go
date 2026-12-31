package templates

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
)

// TextChange is a text that may differ between two versions.
type TextChange struct {
	Changed bool   `json:"changed"`
	Old     string `json:"old,omitempty"`
	New     string `json:"new,omitempty"`
}

// JobChanges lists the jobs that differ. Added holds the jobs that the new
// version has. Removed holds job names. The other lists hold job names that
// exist in both versions.
type JobChanges struct {
	Added           []ManifestJob `json:"added"`
	Removed         []string      `json:"removed"`
	PromptChanged   []string      `json:"prompt_changed"`
	StepsChanged    []string      `json:"steps_changed"` // steps, inputs, outputs, or on_fail of a step job, or a change between a prompt and steps
	ReportChanged   []string      `json:"report_changed"`
	TriggersChanged []string      `json:"triggers_changed"`
}

// InputChanges lists the inputs that differ. Added holds whole inputs.
type InputChanges struct {
	Added   []Input  `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

// DefaultChanges lists the changes of the defaults of the template.
type DefaultChanges struct {
	HarnessChanged     bool     `json:"harness_changed"`
	SkillPolicyChanged bool     `json:"skill_policy_changed"`
	ConnectorsAdded    []string `json:"connectors_added"`
	ConnectorsRemoved  []string `json:"connectors_removed"`
}

// NameChanges lists names that were added, removed, or changed.
type NameChanges struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

// Changes is what an update changes, for the user to read before approval.
type Changes struct {
	Instructions TextChange     `json:"instructions"`
	Jobs         JobChanges     `json:"jobs"`
	Inputs       InputChanges   `json:"inputs"`
	Defaults     DefaultChanges `json:"defaults"`
	Skills       NameChanges    `json:"skills"`
}

// Diff sets the new version of a template against the old one. It reads the
// report files and the skill folders from Dir of each template, when set.
func Diff(old, next *Template) Changes {
	c := Changes{
		Jobs:     JobChanges{Added: []ManifestJob{}, Removed: []string{}, PromptChanged: []string{}, StepsChanged: []string{}, ReportChanged: []string{}, TriggersChanged: []string{}},
		Inputs:   InputChanges{Added: []Input{}, Removed: []string{}, Changed: []string{}},
		Defaults: DefaultChanges{ConnectorsAdded: []string{}, ConnectorsRemoved: []string{}},
		Skills:   NameChanges{Added: []string{}, Removed: []string{}, Changed: []string{}},
	}
	if old.Body != next.Body {
		c.Instructions = TextChange{Changed: true, Old: old.Body, New: next.Body}
	}
	c.diffJobs(old, next)
	c.diffInputs(old, next)
	c.diffDefaults(old, next)
	c.diffSkills(old, next)
	return c
}

func (c *Changes) diffJobs(old, next *Template) {
	manifest := next.Manifest("", nil).Jobs
	for _, nj := range next.Jobs {
		oj := old.JobNamed(nj.Name)
		if oj == nil {
			i := slices.IndexFunc(manifest, func(m ManifestJob) bool { return m.Name == nj.Name })
			c.Jobs.Added = append(c.Jobs.Added, manifest[i])
			continue
		}
		if oj.Prompt != nj.Prompt {
			c.Jobs.PromptChanged = append(c.Jobs.PromptChanged, nj.Name)
		}
		if stepsText(*oj) != stepsText(nj) {
			c.Jobs.StepsChanged = append(c.Jobs.StepsChanged, nj.Name)
		}
		if !reflect.DeepEqual(oj.SuggestedTriggers, nj.SuggestedTriggers) {
			c.Jobs.TriggersChanged = append(c.Jobs.TriggersChanged, nj.Name)
		}
		if reportFilesOf(old, *oj) != reportFilesOf(next, nj) {
			c.Jobs.ReportChanged = append(c.Jobs.ReportChanged, nj.Name)
		}
	}
	for _, oj := range old.Jobs {
		if next.JobNamed(oj.Name) == nil {
			c.Jobs.Removed = append(c.Jobs.Removed, oj.Name)
		}
	}
}

// stepsText is the steps of a job as text, with the keys that go with them.
func stepsText(j Job) string {
	if j.Steps == nil {
		return ""
	}
	b, _ := json.Marshal([]any{j.Steps, j.Inputs, j.Outputs, j.OnFail})
	return string(b)
}

// reportFilesOf is a digest text of the report files of a job: its report
// folder and the content of each file in it.
func reportFilesOf(t *Template, j Job) string {
	if j.Report == "" || t.Dir == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(j.Report + "\n")
	for _, name := range reportFiles {
		data, err := os.ReadFile(filepath.Join(t.Dir, DirJobs, j.Name, filepath.FromSlash(j.Report), name))
		if err != nil {
			fmt.Fprintf(&b, "%s\x00-\n", name)
			continue
		}
		fmt.Fprintf(&b, "%s\x00%d\x00%s\n", name, len(data), data)
	}
	return b.String()
}

func (c *Changes) diffInputs(old, next *Template) {
	have := map[string]Input{}
	for _, in := range old.Inputs {
		have[in.Key] = in
	}
	keep := map[string]bool{}
	for _, in := range next.Inputs {
		keep[in.Key] = true
		prev, ok := have[in.Key]
		switch {
		case !ok:
			c.Inputs.Added = append(c.Inputs.Added, in)
		case prev != in:
			c.Inputs.Changed = append(c.Inputs.Changed, in.Key)
		}
	}
	for _, in := range old.Inputs {
		if !keep[in.Key] {
			c.Inputs.Removed = append(c.Inputs.Removed, in.Key)
		}
	}
}

func (c *Changes) diffDefaults(old, next *Template) {
	c.Defaults.HarnessChanged = !reflect.DeepEqual(old.Defaults.Harness, next.Defaults.Harness)
	c.Defaults.SkillPolicyChanged = !reflect.DeepEqual(skillPolicyOf(old), skillPolicyOf(next))
	have, want := connectorNames(old), connectorNames(next)
	for _, n := range want {
		if !slices.Contains(have, n) {
			c.Defaults.ConnectorsAdded = append(c.Defaults.ConnectorsAdded, n)
		}
	}
	for _, n := range have {
		if !slices.Contains(want, n) {
			c.Defaults.ConnectorsRemoved = append(c.Defaults.ConnectorsRemoved, n)
		}
	}
}

func skillPolicyOf(t *Template) any {
	if t.Defaults.Kit == nil || t.Defaults.Kit.SkillPolicy == nil {
		return nil
	}
	return t.Defaults.Kit.SkillPolicy
}

func connectorNames(t *Template) []string {
	var out []string
	for _, c := range t.Manifest("", nil).Connectors {
		out = append(out, c.Name)
	}
	return out
}

func (c *Changes) diffSkills(old, next *Template) {
	for _, name := range next.Skills {
		if !slices.Contains(old.Skills, name) {
			c.Skills.Added = append(c.Skills.Added, name)
			continue
		}
		if skillHash(old, name) != skillHash(next, name) {
			c.Skills.Changed = append(c.Skills.Changed, name)
		}
	}
	for _, name := range old.Skills {
		if !slices.Contains(next.Skills, name) {
			c.Skills.Removed = append(c.Skills.Removed, name)
		}
	}
}

func skillHash(t *Template, name string) string {
	if t.Dir == "" {
		return ""
	}
	sub, err := fs.Sub(os.DirFS(t.Dir), path.Join(DirSkills, name))
	if err != nil {
		return ""
	}
	h, _ := Hash(sub)
	return h
}

// Codes of Install.CheckError.
const (
	checkNotFound    = "not_found"
	checkRateLimited = "rate_limited"
	checkUnavailable = "unavailable"
)

// UpdateResult is an install with an update that waits for the user.
type UpdateResult struct {
	Name        string `json:"name"`
	WorkspaceID string `json:"workspace_id"`
	From        string `json:"from"`
	To          string `json:"to"`
	Commit      string `json:"commit,omitempty"`
}

// CheckUpdates looks for a newer version of each installed template that can
// get updates. An empty target checks all installs. A target names one
// install (its workspace id, or none for an install for all workspaces) and
// returns the error of the check. A check records its time and its error on
// the install row. A new version emits template.update.available one time.
// A file and a link to a commit never update. A catalog install updates to a
// newer latest version of the index.
func (s *Service) CheckUpdates(ctx context.Context, f Target) ([]UpdateResult, error) {
	var rows []store.TemplateInstallRow
	single := f.Name != ""
	if single {
		r, err := s.st.TemplateInstall(ctx, f.WorkspaceID, f.Name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotInstalled
		}
		if err != nil {
			return nil, err
		}
		rows = []store.TemplateInstallRow{*r}
	} else {
		var err error
		if rows, err = s.st.AllTemplateInstalls(ctx); err != nil {
			return nil, err
		}
	}
	var out []UpdateResult
	var errs []error
	for _, r := range rows {
		in := installOf(r)
		switch {
		case in.Kind == InstallCatalog:
		case in.Kind == InstallLink && in.Link != nil && !in.Link.Pinned():
		default:
			continue
		}
		res, err := s.checkInstall(ctx, in)
		if err != nil {
			s.log.Warn("template.update_check", "template", in.Name, "workspace", in.WorkspaceID, "err", err)
			if single {
				errs = append(errs, err)
			}
			continue
		}
		if res != nil {
			out = append(out, *res)
		}
	}
	return out, errors.Join(errs...)
}

// checkInstall checks the branch of one link install. It returns nil when
// the install is current.
func (s *Service) checkInstall(ctx context.Context, in Install) (*UpdateResult, error) {
	at := s.now().UTC().Format(time.RFC3339)
	if in.Kind == InstallCatalog {
		return s.checkCatalogInstall(ctx, in, at)
	}
	if s.src.GitHub == nil {
		return nil, &githublink.Error{Kind: githublink.ErrUnavailable, Message: "Trebi cannot read links: the link client is not set up."}
	}
	head, err := s.src.GitHub.Head(ctx, *in.Link)
	if err != nil {
		if e := s.st.SetTemplateCheck(ctx, in.ID, at, checkCode(err)); e != nil {
			s.log.Warn("template.update_check", "template", in.Name, "err", e)
		}
		return nil, err
	}
	if head == in.Link.Commit {
		_, err := s.st.SetTemplatePendingUpdate(ctx, in.ID, "", "", at)
		return nil, err
	}
	version := s.versionAt(ctx, *in.Link, head)
	changed, err := s.st.SetTemplatePendingUpdate(ctx, in.ID, version, head, at)
	if err != nil {
		return nil, err
	}
	if changed {
		_, err := s.st.Append(ctx, store.BusEvent{
			Topic: "template.update.available", Entity: "template", EntityID: in.ID, Action: "update_available",
			Attrs: map[string]any{"name": in.Name, "workspace_id": in.WorkspaceID, "version": version, "current": in.Version, "commit": head, "title": s.titleOf(ctx, in)},
		})
		if err != nil {
			s.log.Warn("template.update_check", "template", in.Name, "err", err)
		}
	}
	return &UpdateResult{Name: in.Name, WorkspaceID: in.WorkspaceID, From: in.Version, To: version, Commit: head}, nil
}

// checkCatalogInstall compares an install with the latest version of the
// live index. It returns nil when the install is current.
func (s *Service) checkCatalogInstall(ctx context.Context, in Install, at string) (*UpdateResult, error) {
	fail := func(err error) (*UpdateResult, error) {
		if e := s.st.SetTemplateCheck(ctx, in.ID, at, checkCode(err)); e != nil {
			s.log.Warn("template.update_check", "template", in.Name, "err", e)
		}
		return nil, err
	}
	if s.src.Catalog == nil {
		return fail(fmt.Errorf("%w: no catalog is set up", ErrCatalogUnavailable))
	}
	idx, stale, err := s.src.Catalog.TemplateIndex(ctx)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrCatalogUnavailable, err))
	}
	if stale {
		return fail(fmt.Errorf("%w: the index did not load", ErrCatalogUnavailable))
	}
	i := slices.IndexFunc(idx.Entries, func(e registry.TemplateIndexEntry) bool { return e.Name == in.Catalog })
	if i < 0 {
		return fail(fmt.Errorf("%w: %q is not in the catalog", ErrNotFound, in.Catalog))
	}
	e := idx.Entries[i]
	if v, ok := e.Version(e.Latest); !ok || v.Yanked || !newerVersion(e.Latest, in.Version) {
		_, err := s.st.SetTemplatePendingUpdate(ctx, in.ID, "", "", at)
		return nil, err
	}
	changed, err := s.st.SetTemplatePendingUpdate(ctx, in.ID, e.Latest, "", at)
	if err != nil {
		return nil, err
	}
	if changed {
		_, err := s.st.Append(ctx, store.BusEvent{
			Topic: "template.update.available", Entity: "template", EntityID: in.ID, Action: "update_available",
			Attrs: map[string]any{"name": in.Name, "workspace_id": in.WorkspaceID, "version": e.Latest, "current": in.Version, "title": s.titleOf(ctx, in)},
		})
		if err != nil {
			s.log.Warn("template.update_check", "template", in.Name, "err", err)
		}
	}
	return &UpdateResult{Name: in.Name, WorkspaceID: in.WorkspaceID, From: in.Version, To: e.Latest}, nil
}

// newerVersion reports whether the semantic version next is greater than
// current.
func newerVersion(next, current string) bool {
	n, err := manifest.ParseVersion(next)
	if err != nil {
		return false
	}
	c, err := manifest.ParseVersion(current)
	if err != nil {
		return false
	}
	return n.Compare(c) > 0
}

// titleOf is the title of the installed template, or its name.
func (s *Service) titleOf(ctx context.Context, in Install) string {
	row, err := s.st.TemplateByKey(ctx, string(SourceInstalled), in.WorkspaceID, in.Name)
	if err != nil {
		return in.Name
	}
	if t, err := snapshotOf(row); err == nil && t.Title != "" {
		return t.Title
	}
	return in.Name
}

// versionAt reads the version of the publish file at a commit. A link with
// no readable publish file has the version 0.0.0, as at the import.
func (s *Service) versionAt(ctx context.Context, src githublink.Source, commit string) string {
	data, err := s.src.GitHub.File(ctx, src, commit, PublishFileName)
	if err != nil {
		return "0.0.0"
	}
	l := &loader{}
	t := &Template{}
	l.publish(t, fstest.MapFS{PublishFileName: {Data: data}})
	if t.Publish == nil || t.Publish.Version == "" || l.issues.Err() != nil {
		return "0.0.0"
	}
	return t.Publish.Version
}

// checkCode maps the error of a link check to the code on the install row.
func checkCode(err error) string {
	switch {
	case errors.Is(err, githublink.ErrNotFound), errors.Is(err, ErrNotFound):
		return checkNotFound
	case errors.Is(err, githublink.ErrRateLimited):
		return checkRateLimited
	}
	return checkUnavailable
}

// Update is the preview of one update: the staged check of the new version
// and what it changes.
type Update struct {
	Name        string  `json:"name"`
	WorkspaceID string  `json:"workspace_id"`
	From        string  `json:"from"`
	To          string  `json:"to"`
	Commit      string  `json:"commit,omitempty"`
	CheckID     string  `json:"check_id"`
	Changes     Changes `json:"changes"`
	Check       *Check  `json:"check"`
}

// NewRequired lists the required inputs of the new version that the old
// version did not have or did not require. An agent needs a value for each.
func (u Update) NewRequired() []string {
	if u.Check == nil || u.Check.Template == nil {
		return nil
	}
	var keys []string
	for _, in := range u.Changes.Inputs.Added {
		if in.Required {
			keys = append(keys, in.Key)
		}
	}
	for _, key := range u.Changes.Inputs.Changed {
		if i := slices.IndexFunc(u.Check.Template.Inputs, func(in Input) bool { return in.Key == key }); i >= 0 && u.Check.Template.Inputs[i].Required {
			keys = append(keys, key)
		}
	}
	return keys
}

// pendingInstall finds the install of a target that has a pending update.
func (s *Service) pendingInstall(ctx context.Context, t Target) (Install, error) {
	if t.Source != "" && t.Source != SourceInstalled {
		return Install{}, ErrNotInstalled
	}
	row, err := s.st.TemplateInstall(ctx, t.WorkspaceID, t.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Install{}, ErrNotInstalled
	}
	if err != nil {
		return Install{}, err
	}
	in := installOf(*row)
	switch {
	case in.Update == nil:
		return in, ErrNoUpdate
	case in.Kind == InstallCatalog && in.Update.Version != "":
	case in.Kind == InstallLink && in.Link != nil && in.Update.Commit != "":
	default:
		return in, ErrNoUpdate
	}
	return in, nil
}

// PrepareUpdate stages the pending version of an install as a check and
// sets it against the installed version. It changes nothing else.
func (s *Service) PrepareUpdate(ctx context.Context, t Target) (*Update, error) {
	in, err := s.pendingInstall(ctx, t)
	if err != nil {
		return nil, err
	}
	s.SweepStaging()
	var chk *Check
	if in.Kind == InstallCatalog {
		chk, err = s.stageCatalog(ctx, in.WorkspaceID, in.Catalog, in.Update.Version, in.ID)
	} else {
		src := *in.Link
		src.Commit = in.Update.Commit
		chk, err = s.stageLink(ctx, in.WorkspaceID, src, in.Name, in.ID)
	}
	if err != nil {
		return nil, err
	}
	u := &Update{Name: in.Name, WorkspaceID: in.WorkspaceID, From: in.Version, To: in.Update.Version, Commit: in.Update.Commit, CheckID: chk.ID, Check: chk}
	if chk.Manifest != nil {
		u.To = chk.Manifest.Version
	}
	old, err := s.Get(ctx, in.WorkspaceID, SourceInstalled, in.Name)
	if old == nil || chk.Template == nil {
		return u, err
	}
	u.Changes = Diff(old, chk.Template)
	return u, nil
}

// ApplyUpdate installs the staged version of a check on the install of the
// target. The check must come from PrepareUpdate for the pending commit and
// must be able to import. The template keeps its id and gets a new revision.
// Trebi removes the old package folder when no install names it.
func (s *Service) ApplyUpdate(ctx context.Context, t Target, checkID string) (*Template, error) {
	in, err := s.stageUpdate(ctx, t, checkID)
	if err != nil {
		return nil, err
	}
	s.chkMu.Lock()
	delete(s.checks, checkID)
	s.chkMu.Unlock()
	if _, _, err := s.SyncKey(ctx, SourceInstalled, in.WorkspaceID, in.Name); err != nil {
		return nil, err
	}
	if _, err := s.GC(ctx); err != nil {
		s.log.Warn("template.gc", "err", err)
	}
	return s.Get(ctx, in.WorkspaceID, SourceInstalled, in.Name)
}

// stageUpdate checks the update, moves the staging folder to its package
// folder, and stores the new version of the install row with its event.
func (s *Service) stageUpdate(ctx context.Context, t Target, checkID string) (Install, error) {
	s.pkgMu.Lock()
	defer s.pkgMu.Unlock()
	in, err := s.pendingInstall(ctx, t)
	if err != nil {
		return in, err
	}
	st, err := s.stagedCheck(checkID)
	if err != nil {
		return in, err
	}
	chk := &st.check
	if chk.InstallID != in.ID || !chk.matches(in.Update) {
		return in, ErrCheckExpired
	}
	if !chk.CanImport || st.dir == "" {
		return in, &CheckFailedError{Results: chk.Results}
	}
	m := chk.Manifest
	final := home.TemplatePackageDir(m.Name, st.folder)
	made, err := placePackage(st, final)
	if err != nil {
		return in, err
	}
	row := store.TemplateInstallRow{
		ID: in.ID, Kind: string(chk.Kind), Package: m.Name + "/" + st.folder, Version: m.Version, Catalog: in.Catalog, FileName: in.FileName,
		Publisher: m.Publisher, Trust: string(chk.Trust), Digest: st.digest, ContentHash: st.contentHash,
	}
	attrs := map[string]any{"name": in.Name, "workspace_id": in.WorkspaceID, "from": in.Version, "to": m.Version}
	if chk.Link != nil {
		b, _ := json.Marshal(chk.Link)
		row.LinkJSON = string(b)
		attrs["commit"] = chk.Link.Commit
	}
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if err := store.SetTemplateInstallVersion(ctx, tx, row); err != nil {
			return err
		}
		_, err := store.AppendInTx(tx, store.BusEvent{
			Topic: "template.updated.version", Entity: "template", EntityID: in.ID, Action: "version_updated", Attrs: attrs,
		})
		return err
	})
	if err != nil {
		if made {
			_ = os.RemoveAll(final) // best effort; the update did not happen
		}
		if errors.Is(err, sql.ErrNoRows) {
			return in, ErrNotInstalled
		}
		return in, err
	}
	return in, nil
}

// matches reports whether the check is the one of the pending update: the
// same commit for a link, the same version for a catalog template.
func (c *Check) matches(u *PendingUpdate) bool {
	switch {
	case c.Link != nil:
		return c.Link.Commit == u.Commit
	case c.Catalog != nil:
		return c.Catalog.Version == u.Version
	}
	return false
}
