// Package skills owns the skill folders of all four scopes and skill_index.
package skills

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"gopkg.in/yaml.v3"
)

// Provenance for skills (D8).
type Provenance string

const (
	ProvenanceAssistant Provenance = "assistant"
	ProvenanceLocal     Provenance = "local"
	ProvenanceGit       Provenance = "git"
	ProvenanceRegistry  Provenance = "registry"
	ProvenanceConnector Provenance = "connector"
	ProvenanceInherited Provenance = "inherited"
	// ProvenanceAgent is a skill that an agent or a job run made.
	ProvenanceAgent Provenance = "agent"
	// ProvenanceToolbed is a skill that toolbed keeps.
	ProvenanceToolbed Provenance = "toolbed"
	// ProvenanceBuiltin is a skill that Trebi ships and writes at each start of the daemon.
	ProvenanceBuiltin Provenance = "builtin"
)

// Placer is the seam that puts a global skill into the harness skill folders
// through toolbed.
type Placer interface {
	PlaceSkill(ctx context.Context, name, dir string, harnesses []tbh.ID) error
	UnplaceSkill(ctx context.Context, name string) error
	SkillPlacement(ctx context.Context, name string) (map[tbh.ID]bool, error)
	// SkillHarnesses gives each harness that reads a skill folder. The value is true when the harness is installed.
	SkillHarnesses(ctx context.Context) (map[tbh.ID]bool, error)
}

// ExternalSkill is one skill that toolbed keeps outside the Trebi layer.
type ExternalSkill struct {
	Name    string
	Dir     string
	Source  string
	Layer   string
	Hash    string
	Version string
}

// ToolbedSource gives the skills that toolbed keeps.
type ToolbedSource interface {
	ExternalSkills(ctx context.Context) ([]ExternalSkill, error)
}

// usageSource counts the runs since a time that used each skill, by ref.
// The runs service implements it: runs imports this package.
type usageSource interface {
	SkillRuns(ctx context.Context, since time.Time) (map[string]int, error)
}

// usedWindow is the window of Used30d: the last 30 days.
const usedWindow = 30 * 24 * time.Hour

// SkillRequirement is a structured requires entry (B12).
type SkillRequirement struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"` // bin|env|mcp
	Satisfied bool   `json:"satisfied"`
}

// Skill is the wire shape (backend-0808 §3.15).
type Skill struct {
	Ref             string             `json:"ref"`
	Name            string             `json:"name"`
	Scope           Scope              `json:"scope"`
	Owner           *Owner             `json:"owner,omitempty"`
	Status          Status             `json:"status"`
	CreatedBy       *CreatedBy         `json:"created_by,omitempty"`
	Note            string             `json:"note,omitempty"`
	Overrides       string             `json:"overrides,omitempty"`
	OverriddenBy    []string           `json:"overridden_by,omitempty"`
	Provenance      Provenance         `json:"provenance"`
	FromConnector   string             `json:"from_connector,omitempty"`
	Description     string             `json:"description,omitempty"`
	Version         string             `json:"version,omitempty"`
	UpdatedAt       time.Time          `json:"updated_at"`
	Hash            string             `json:"hash"`
	SkillMD         string             `json:"skill_md,omitempty"`
	Scripts         []string           `json:"scripts,omitempty"`
	Requires        []SkillRequirement `json:"requires,omitempty"`
	Harnesses       map[string]bool    `json:"harnesses,omitempty"`
	UpdateAvailable bool               `json:"update_available,omitempty"`
	Forked          bool               `json:"forked,omitempty"`
	Jobs            []string           `json:"jobs,omitempty"`
	Revision        int64              `json:"revision"`
	Path            string             `json:"path,omitempty"`
	Used30d         int                `json:"used_30d,omitempty"`
	ArchivedAt      string             `json:"archived_at,omitempty"`
	// Source is set when the skill came from a git remote or a folder.
	Source *Source `json:"source,omitempty"`
	// Origins and Injected are set when the skill was also found in user harness dirs.
	Origins  []harness.SkillOrigin `json:"origins,omitempty"`
	Injected bool                  `json:"injected,omitempty"`
}

// Service manages skill folders + index.
type Service struct {
	st       *store.Store
	log      *slog.Logger
	userHome string // empty: skip inherited discovery (tests)
	owners   Owners // nil: global skills only
	folders  *folderCache
	placer   Placer
	toolbed  ToolbedSource
	usage    usageSource // nil: Used30d stays 0
}

// ErrPrecondition is If-Match / hash mismatch.
var ErrPrecondition = errors.New("precondition failed")

// ErrExists is a create for a skill name that is already on disk.
var ErrExists = errors.New("skill already exists")

// ErrInherited is a mutation against a read-only discovered user skill.
var ErrInherited = errors.New("inherited from user skill dir")

// ErrManaged is a mutation against a skill that a connector owns.
var ErrManaged = errors.New("managed skill: remove the connector instead")

// ErrBuiltin is a change or a deletion of a skill that Trebi ships.
var ErrBuiltin = errors.New("managed skill: Trebi ships it")

// ErrArchived is a change that an archived skill does not take.
var ErrArchived = errors.New("skill archived")

// ErrToolbed is a write against a skill that toolbed keeps.
var ErrToolbed = errors.New("Change this skill in your toolbed file or with the toolbed command") //nolint:staticcheck // exact product copy

// ErrToolsNotReady is a harness placement request with no toolbed seam wired.
var ErrToolsNotReady = errors.New("tools are not ready")

// ErrHarnessAbsent refuses a switch to on for a harness that is not installed. The text is a part of the reply.
var ErrHarnessAbsent = errors.New("is not on this machine")

// A skill name is one directory name under a skills folder.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ErrBadName is a skill name that cannot be a plain directory name.
var ErrBadName = errors.New("skill name must match " + nameRE.String())

// CheckName refuses a name that could reach outside the skills directory.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrBadName, name)
	}
	return nil
}

// New creates a skills service.
func New(st *store.Store) *Service {
	return &Service{st: st, log: slog.Default().With("source", "skills"), folders: newFolderCache()}
}

// WithUserHome sets the home scanned for inherited skills. Empty skips.
func (s *Service) WithUserHome(dir string) *Service {
	s.userHome = dir
	return s
}

// WithPlacer wires the toolbed placement seam.
func (s *Service) WithPlacer(p Placer) *Service {
	s.placer = p
	return s
}

// WithToolbed wires the toolbed skills source.
func (s *Service) WithToolbed(t ToolbedSource) *Service {
	s.toolbed = t
	return s
}

// WithUsage wires the source of the run counts of Used30d. Nil leaves it 0.
func (s *Service) WithUsage(u usageSource) *Service {
	s.usage = u
	return s
}

// List discovers global skills (unioned with inherited user-home skills)
// and the skills of every workspace, agent, and job. Overrides and
// OverriddenBy are set over the full set before opts filters it. Used30d is
// the count of the runs of the last 30 days that used the skill, by ref.
func (s *Service) List(ctx context.Context, opts ListOpts) ([]Skill, error) {
	sn, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := sn.List(opts)
	used := s.usageCounts(ctx)
	for i := range out {
		out[i].Used30d = used[out[i].Ref]
	}
	return out, nil
}

// Get returns one skill; includeMD loads SKILL.md body. Overrides and
// OverriddenBy are set.
func (s *Service) Get(ctx context.Context, r Ref, includeMD bool) (*Skill, error) {
	sk, err := s.get(ctx, r, includeMD)
	if err != nil {
		return nil, err
	}
	if all, err := s.List(ctx, ListOpts{}); err == nil {
		for _, other := range all {
			if other.Ref == sk.Ref {
				sk.Overrides, sk.OverriddenBy = other.Overrides, other.OverriddenBy
				break
			}
		}
	}
	return sk, nil
}

// Named finds the skills of one name in all scopes, global first.
func (s *Service) Named(ctx context.Context, name string) ([]Skill, error) {
	sn, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var out []Skill
	for _, sk := range sn.all {
		if sk.Name == name {
			out = append(out, sk)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Scope == ScopeGlobal && out[j].Scope != ScopeGlobal })
	return out, nil
}

// CreateOpts is one new skill. Give SkillMD, or Source to pull the bundle.
type CreateOpts struct {
	Ref        Ref
	SkillMD    string
	Provenance Provenance
	Source     *Source
	CreatedBy  *CreatedBy
	// Pending keeps the skill out of runs until Approve.
	Pending bool
	// Note is a short text from the maker, such as a request to share the
	// skill wider.
	Note string
}

// maxNote is the longest note a skill keeps.
const maxNote = 500

func (o CreateOpts) provenance() (Provenance, error) {
	prov := o.Provenance
	if prov == "" {
		prov = ProvenanceLocal
	}
	if o.Source != nil {
		prov = ProvenanceGit
		if o.Source.Kind == "folder" {
			prov = ProvenanceLocal
		}
	}
	if prov == ProvenanceInherited {
		return "", fmt.Errorf("provenance inherited is discovered, not created")
	}
	if prov == ProvenanceBuiltin {
		return "", fmt.Errorf("provenance builtin is written by Trebi, not created")
	}
	if prov == ProvenanceConnector && o.Ref.Scope != ScopeGlobal {
		return "", fmt.Errorf("a connector skill is always global")
	}
	return prov, nil
}

// write fills dir from the source, or writes SKILL.md.
func (o CreateOpts) write(ctx context.Context, dir string) error {
	if o.Source != nil {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		return o.Source.fetch(ctx, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	md := o.SkillMD
	if md == "" {
		md = "# " + o.Ref.Name + "\n\nSkill body.\n"
	}
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644)
}

// Create writes a new skill folder and its index row.
func (s *Service) Create(ctx context.Context, opts CreateOpts) (*Skill, error) {
	if opts.Ref.Scope == "" {
		opts.Ref.Scope = ScopeGlobal
	}
	if err := opts.Ref.Check(); err != nil {
		return nil, err
	}
	if len(opts.Note) > maxNote {
		return nil, fmt.Errorf("note is longer than %d characters", maxNote)
	}
	prov, err := opts.provenance()
	if err != nil {
		return nil, err
	}
	o, dir, err := s.owner(ctx, opts.Ref)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrExists, opts.Ref)
	}
	if err := opts.write(ctx, dir); err != nil {
		return nil, err
	}
	s.folders.forget(dir)
	// A read can index the new folder before this insert, so the insert upserts.
	var srcKind, srcRef string
	if opts.Source != nil {
		srcKind, srcRef = opts.Source.Kind, opts.Source.ref()
	}
	status := StatusActive
	if opts.Pending {
		status = StatusPending
	}
	by := opts.CreatedBy
	if by == nil {
		by = &CreatedBy{}
	}
	attrs := map[string]string{"provenance": string(prov), "scope": string(opts.Ref.Scope), "workspace": o.WorkspaceID, "status": string(status)}
	if srcKind != "" {
		attrs["source"] = srcKind
	}
	if by.ActorKind != "" {
		attrs["actor_kind"], attrs["job"], attrs["run_id"] = by.ActorKind, by.Job, by.RunID
	}
	if opts.Note != "" {
		attrs["note"] = opts.Note
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO skill_index (ref, name, scope, owner_id, workspace_id, provenance, path, hash, updated_at,
				source_kind, source_ref, created_by_kind, created_by_job, created_by_run, status, note)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(ref) DO UPDATE SET name=excluded.name, scope=excluded.scope, owner_id=excluded.owner_id, workspace_id=excluded.workspace_id,
				provenance=excluded.provenance, path=excluded.path, hash=excluded.hash, updated_at=excluded.updated_at,
				source_kind=excluded.source_kind, source_ref=excluded.source_ref, created_by_kind=excluded.created_by_kind,
				created_by_job=excluded.created_by_job, created_by_run=excluded.created_by_run, status=excluded.status, note=excluded.note`,
			opts.Ref.String(), opts.Ref.Name, string(opts.Ref.Scope), opts.Ref.Owner, o.WorkspaceID, string(prov), dir, hashDir(dir), now,
			store.NullStr(srcKind), store.NullStr(srcRef), store.NullStr(by.ActorKind), store.NullStr(by.Job), store.NullStr(by.RunID),
			string(status), store.NullStr(opts.Note))
		return err
	}, store.BusEvent{
		Topic: "skill.created", Entity: "skill", EntityID: opts.Ref.String(), Action: "created", Attrs: attrs,
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, opts.Ref, true)
}

// Update replaces SKILL.md (If-Match via hash) and/or harness projection.
// Harness links exist only for global skills.
func (s *Service) Update(ctx context.Context, r Ref, skillMD, ifMatch string, harnesses map[string]bool) (*Skill, error) {
	if r.Scope == ScopeGlobal && s.toolbed != nil {
		if list, err := s.toolbed.ExternalSkills(ctx); err == nil {
			for _, sk := range list {
				if sk.Name == r.Name {
					return nil, ErrToolbed
				}
			}
		}
	}
	cur, err := s.Get(ctx, r, false)
	if err != nil {
		return nil, err
	}
	if cur.Provenance == ProvenanceInherited || cur.Provenance == ProvenanceToolbed || cur.Provenance == ProvenanceBuiltin {
		return nil, guard(cur)
	}
	if ifMatch != "" && ifMatch != cur.Hash {
		return nil, fmt.Errorf("%w: hash mismatch", ErrPrecondition)
	}
	if harnesses != nil && r.Scope != ScopeGlobal {
		return nil, fmt.Errorf("harness links are only for global skills; a %s skill is in the runs of its owner", r.Scope)
	}
	if harnesses != nil && cur.ArchivedAt != "" {
		return nil, fmt.Errorf("%w: unarchive it to change the harness links", ErrArchived)
	}
	if err := s.requireInstalled(ctx, harnesses); err != nil {
		return nil, err
	}
	if skillMD != "" {
		old, _ := os.ReadFile(filepath.Join(cur.Path, "SKILL.md"))
		skillMD = keepArchiveKeys(string(old), skillMD)
		if err := os.WriteFile(filepath.Join(cur.Path, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
			return nil, err
		}
	}
	if harnesses != nil {
		if s.placer == nil {
			return nil, ErrToolsNotReady
		}
		placed, err := s.placer.SkillPlacement(ctx, r.Name)
		if err != nil {
			return nil, err
		}
		if err := s.placer.PlaceSkill(ctx, r.Name, cur.Path, mergeHarnesses(placed, harnesses)); err != nil {
			return nil, err
		}
	}
	if err := s.touch(ctx, cur, nil); err != nil {
		return nil, err
	}
	return s.Get(ctx, r, true)
}

// Touch records a change on disk under a skill folder: the hash and the
// time move, and skill.updated is emitted.
func (s *Service) Touch(ctx context.Context, r Ref) error {
	cur, err := s.get(ctx, r, false)
	if err != nil {
		return err
	}
	return s.touch(ctx, cur, nil)
}

// Delete removes a skill folder (refused for connector and inherited provenance).
func (s *Service) Delete(ctx context.Context, r Ref) error {
	cur, err := s.Get(ctx, r, false)
	if err != nil {
		return err
	}
	if err := guard(cur); err != nil {
		return err
	}
	if r.Scope == ScopeGlobal && s.placer != nil {
		if err := s.placer.UnplaceSkill(ctx, r.Name); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(cur.Path); err != nil {
		return err
	}
	s.folders.forget(cur.Path)
	attrs := map[string]string{}
	if cur.Owner != nil && cur.Owner.WorkspaceID != "" {
		attrs["workspace"] = cur.Owner.WorkspaceID
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM skill_index WHERE ref=?`, r.String())
		return err
	}, store.BusEvent{
		Topic: "skill.deleted", Entity: "skill", EntityID: r.String(), Action: "deleted", Attrs: attrs,
	})
	return err
}

const (
	keyArchivedAt    = "archived_at"
	keyArchivedLinks = "archived_links"
)

// Archive writes archived_at into SKILL.md. An archived skill stays on disk
// but leaves every run, the harness homes, and the assistant. A global skill
// keeps the names of its harness links in archived_links. A second archive
// keeps the first time.
func (s *Service) Archive(ctx context.Context, r Ref, ifMatch string, now time.Time) (*Skill, error) {
	cur, err := s.archiveTarget(ctx, r, ifMatch)
	if err != nil {
		return nil, err
	}
	if cur.ArchivedAt != "" {
		return cur, nil
	}
	md := setFrontmatterKey(cur.SkillMD, keyArchivedAt, now.UTC().Format(time.RFC3339))
	if r.Scope == ScopeGlobal {
		var links []string
		if s.placer != nil {
			if placed, err := s.placer.SkillPlacement(ctx, r.Name); err == nil {
				for h, on := range placed {
					if on {
						links = append(links, string(h))
					}
				}
			}
			sort.Strings(links)
			if err := s.placer.UnplaceSkill(ctx, r.Name); err != nil {
				return nil, err
			}
		}
		if len(links) > 0 {
			md = setFrontmatterKey(md, keyArchivedLinks, strings.Join(links, ","))
		}
	}
	return s.writeArchive(ctx, r, cur, md, true)
}

// Unarchive removes archived_at and puts the harness links back.
func (s *Service) Unarchive(ctx context.Context, r Ref, ifMatch string) (*Skill, error) {
	cur, err := s.archiveTarget(ctx, r, ifMatch)
	if err != nil {
		return nil, err
	}
	if cur.ArchivedAt == "" {
		return cur, nil
	}
	meta, _ := frontmatter(cur.SkillMD)
	md := setFrontmatterKey(setFrontmatterKey(cur.SkillMD, keyArchivedAt, ""), keyArchivedLinks, "")
	if r.Scope == ScopeGlobal && s.placer != nil {
		var links []tbh.ID
		for _, h := range strings.Split(meta[keyArchivedLinks], ",") {
			if id, err := tbh.ParseID(strings.TrimSpace(h)); err == nil && !slices.Contains(links, id) {
				links = append(links, id)
			}
		}
		if err := s.placer.PlaceSkill(ctx, r.Name, cur.Path, links); err != nil {
			return nil, err
		}
	}
	return s.writeArchive(ctx, r, cur, md, false)
}

// ArchivedDir reports a skill folder whose SKILL.md has archived_at.
func ArchivedDir(dir string) bool { return archivedAtOf(dir) != "" }

func archivedAtOf(dir string) string {
	md, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	meta, _ := frontmatter(string(md))
	return meta[keyArchivedAt]
}

// keepArchiveKeys copies the archive keys of old into md when md lacks them.
func keepArchiveKeys(old, md string) string {
	oldMeta, _ := frontmatter(old)
	newMeta, _ := frontmatter(md)
	for _, k := range []string{keyArchivedAt, keyArchivedLinks} {
		if _, has := newMeta[k]; !has && oldMeta[k] != "" {
			md = setFrontmatterKey(md, k, oldMeta[k])
		}
	}
	return md
}

// keepArchiveFile applies keepArchiveKeys to the SKILL.md in dir.
func keepArchiveFile(dir, old string) error {
	path := filepath.Join(dir, "SKILL.md")
	cur, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	md := keepArchiveKeys(old, string(cur))
	if md == string(cur) {
		return nil
	}
	return os.WriteFile(path, []byte(md), 0o644)
}

// setFrontmatterKey sets one top-level key in the frontmatter of md. An empty
// value removes the key. A file with no frontmatter gets one.
func setFrontmatterKey(md, key, value string) string {
	lines := strings.SplitAfter(strings.TrimLeft(md, " \t\r\n"), "\n")
	end := -1
	if strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimRight(lines[i], "\r\n") == "---" {
				end = i
				break
			}
		}
	}
	if end < 0 {
		if value == "" {
			return md
		}
		return "---\n" + key + ": " + value + "\n---\n" + md
	}
	var kept []string
	for _, l := range lines[1:end] {
		if k, _, ok := strings.Cut(l, ":"); ok && !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t") && strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		kept = append(kept, l)
	}
	if value != "" {
		kept = append(kept, key+": "+value+"\n")
	}
	rest := strings.Join(lines[end+1:], "")
	if len(kept) == 0 {
		return rest
	}
	return "---\n" + strings.Join(kept, "") + "---\n" + rest
}

// AddConnectorSkill writes one skill a connector install contributed. The
// skill carries ProvenanceConnector and the connector name as its source, so
// the connector owns its lifetime (Part H.4).
func (s *Service) AddConnectorSkill(ctx context.Context, name, skillMD, connector string) (*Skill, error) {
	if connector == "" {
		return nil, fmt.Errorf("connector required")
	}
	r := GlobalRef(name)
	if err := r.Check(); err != nil {
		return nil, err
	}
	dir := filepath.Join(home.SkillsDir(), name)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrExists, r)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		return nil, err
	}
	if err := s.upsertManaged(ctx, r, dir, ProvenanceConnector, "connector", connector, "skill.created"); err != nil {
		return nil, err
	}
	return s.Get(ctx, r, true)
}

// SyncConnectorSkill copies the skill folder of a resolved connector into
// the managed skills as ProvenanceConnector (Part C.6). A skill of the same
// name that another owner holds is ErrExists. A copy that the same connector
// owns is replaced. With root, srcDir is the connector folder itself, so only
// SKILL.md and the skill folders are copied, not the source tree. Connector
// skills are always global.
func (s *Service) SyncConnectorSkill(ctx context.Context, name, srcDir, connector string, root bool) (*Skill, error) {
	r := GlobalRef(name)
	if err := r.Check(); err != nil {
		return nil, err
	}
	dir := filepath.Join(home.SkillsDir(), name)
	var prov, ref sql.NullString
	err := s.st.DB().QueryRowContext(ctx, `SELECT provenance, source_ref FROM skill_index WHERE ref=?`, r.String()).Scan(&prov, &ref)
	switch {
	case err == nil && (prov.String != string(ProvenanceConnector) || ref.String != connector):
		return nil, fmt.Errorf("%w: %q", ErrExists, name)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return nil, err
	case err != nil:
		if _, statErr := os.Stat(dir); statErr == nil {
			return nil, fmt.Errorf("%w: %q", ErrExists, name)
		}
	}
	exists := err == nil
	tmp := dir + ".sync"
	_ = os.RemoveAll(tmp) // a leftover of a failed sync
	if err := copySkill(tmp, srcDir, root); err != nil {
		_ = os.RemoveAll(tmp) // best effort
		return nil, err
	}
	if err := replaceDir(tmp, dir); err != nil {
		return nil, err
	}
	topic := "skill.created"
	if exists {
		topic = "skill.updated"
	}
	if err := s.upsertManaged(ctx, r, dir, ProvenanceConnector, "connector", connector, topic); err != nil {
		return nil, err
	}
	return s.Get(ctx, r, false)
}

// SyncBuiltinSkill copies the skill folder that Trebi ships, src, into the
// managed skills as ProvenanceBuiltin. The daemon calls it at each start. A
// skill of the same name that another owner holds is ErrExists. A folder
// with the same files changes nothing. A new text replaces the folder and
// emits skill.created or skill.updated. The archive of a person stays: the
// new SKILL.md keeps the archive keys of the old one. Builtin skills are
// always global.
func (s *Service) SyncBuiltinSkill(ctx context.Context, name string, src fs.FS) (*Skill, error) {
	r := GlobalRef(name)
	if err := r.Check(); err != nil {
		return nil, err
	}
	known, err := s.builtinRow(ctx, r)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home.SkillsDir(), name)
	tmp := dir + ".sync"
	defer func() { _ = os.RemoveAll(tmp) }() // best effort: the folder is gone after the rename

	cur, _ := os.ReadFile(filepath.Join(dir, "SKILL.md")) // "" for a new skill
	if err := stageSkill(tmp, src, string(cur)); err != nil {
		return nil, err
	}
	same := hashDir(tmp) == hashDir(dir)
	if same && known {
		return s.Get(ctx, r, false) // nothing changed: no write and no event
	}
	if _, err := os.Stat(dir); err == nil && !known && !same {
		return nil, fmt.Errorf("%w: %q", ErrExists, name) // a skill of another owner holds the name
	}
	topic := "skill.created"
	if known {
		topic = "skill.updated"
	}
	if !same {
		if err := replaceDir(tmp, dir); err != nil {
			return nil, err
		}
	}
	if err := s.upsertManaged(ctx, r, dir, ProvenanceBuiltin, "builtin", "trebi", topic); err != nil {
		return nil, err
	}
	return s.Get(ctx, r, false)
}

// RemoveConnectorSkills removes the skills one connector contributed. It
// returns the names it removed.
func (s *Service) RemoveConnectorSkills(ctx context.Context, connector string) ([]string, error) {
	if connector == "" {
		return nil, nil
	}
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT name FROM skill_index WHERE provenance=? AND source_ref=? AND scope=?`,
		string(ProvenanceConnector), connector, string(ScopeGlobal))
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			names = append(names, name)
		}
	}
	rows.Close()
	sort.Strings(names)
	for _, name := range names {
		// A row from before the name check must not reach RemoveAll.
		if CheckName(name) == nil {
			dir := filepath.Join(home.SkillsDir(), name)
			if err := os.RemoveAll(dir); err != nil {
				return names, err
			}
			s.folders.forget(dir)
		}
		ref := GlobalRef(name).String()
		if _, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM skill_index WHERE ref=?`, ref)
			return err
		}, store.BusEvent{
			Topic: "skill.deleted", Entity: "skill", EntityID: ref, Action: "deleted",
		}); err != nil {
			return names, err
		}
	}
	return names, nil
}

// GuardMutate refuses writes against inherited user-home skills and
// skills that a connector or Trebi owns.
func (s *Service) GuardMutate(ctx context.Context, r Ref) error {
	sk, err := s.Get(ctx, r, false)
	if err != nil {
		return err
	}
	return guard(sk)
}

// guard refuses a change of a skill that its owner writes: a harness dir of the user, a connector, toolbed, or Trebi.
func guard(sk *Skill) error {
	switch sk.Provenance {
	case ProvenanceInherited:
		return inheritedErr(sk)
	case ProvenanceConnector:
		return ErrManaged
	case ProvenanceToolbed:
		return ErrToolbed
	case ProvenanceBuiltin:
		return ErrBuiltin
	}
	return nil
}

// mergeHarnesses gives the harness IDs that are on after change is applied
// on top of placed. An unknown name in change is skipped.
func mergeHarnesses(placed map[tbh.ID]bool, change map[string]bool) []tbh.ID {
	on := make(map[tbh.ID]bool, len(placed)+len(change))
	for h, isOn := range placed {
		on[h] = isOn
	}
	for h, isOn := range change {
		if id, err := tbh.ParseID(h); err == nil {
			on[id] = isOn
		}
	}
	var out []tbh.ID
	for id, isOn := range on {
		if isOn {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func inheritedErr(sk *Skill) error {
	path := inheritedOriginPath(sk)
	if path != "" {
		return fmt.Errorf("%w: inherited from %s; edit there", ErrInherited, path)
	}
	return fmt.Errorf("%w; edit the origin file", ErrInherited)
}

func inheritedOriginPath(sk *Skill) string {
	if sk == nil {
		return ""
	}
	if len(sk.Origins) > 0 {
		return sk.Origins[0].Path
	}
	return sk.Path
}

func (s *Service) unionInherited(out []Skill) []Skill {
	discovered := harness.DiscoverSkills(s.userHome, nil)
	byName := map[string]int{}
	for i, sk := range out {
		byName[sk.Name] = i
	}
	toolbedSkills := s.toolbedSkills()
	for _, es := range toolbedSkills {
		if _, ok := byName[es.Name]; ok {
			continue
		}
		byName[es.Name] = len(out)
		out = append(out, s.skillFromToolbed(es))
	}
	for _, ds := range discovered {
		if insideDir(ds.Path, filepath.Join(home.ToolbedDir(), "skills")) || insideDir(ds.Path, home.SkillsDir()) {
			continue
		}
		if i, ok := byName[ds.Name]; ok {
			out[i].Origins = ds.Origins
			out[i].Injected = ds.Injected
			continue
		}
		byName[ds.Name] = len(out)
		out = append(out, *s.skillFromDiscovered(ds, false))
	}
	return out
}

// insideDir reports whether the resolved path p is inside dir.
func insideDir(p, dir string) bool {
	if p == "" || dir == "" {
		return false
	}
	rp, err := realPath(p)
	if err != nil {
		return false
	}
	rd, err := realPath(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rd, rp)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Service) mergeInheritedMeta(sk *Skill) {
	if ds := s.inheritedByName(sk.Name); ds != nil {
		sk.Origins = ds.Origins
		sk.Injected = ds.Injected
	}
}

func (s *Service) inheritedByName(name string) *harness.DiscoveredSkill {
	for _, ds := range harness.DiscoverSkills(s.userHome, nil) {
		if ds.Name == name {
			return &ds
		}
	}
	return nil
}

func (s *Service) skillFromDiscovered(ds harness.DiscoveredSkill, includeMD bool) *Skill {
	mdBytes := harness.ReadSkillMD(ds.Path, s.userHome)
	updated := time.Now().UTC()
	f, err := s.folders.read(ds.Path)
	if err == nil {
		updated = f.modTime.UTC()
	}
	harnesses := allHarnesses(false)
	for _, h := range ds.Harnesses {
		harnesses[h] = true
	}
	sk := &Skill{
		Ref:         GlobalRef(ds.Name).String(),
		Name:        ds.Name,
		Scope:       ScopeGlobal,
		Status:      StatusActive,
		Provenance:  ProvenanceInherited,
		Description: Description(string(mdBytes)),
		Version:     skillVersion(string(mdBytes)),
		UpdatedAt:   updated,
		Hash:        f.hash,
		Path:        ds.Path,
		Revision:    1,
		Harnesses:   harnesses,
		Scripts:     f.scripts,
		Requires:    parseRequires(string(mdBytes)),
		Origins:     ds.Origins,
		Injected:    ds.Injected,
	}
	if includeMD {
		sk.SkillMD = string(mdBytes)
	}
	return sk
}

// ProjectForRun links the effective skills of one run into a temp dir and
// returns its path. allow keeps only the named skills (empty keeps all);
// deny drops names. An overwritten skill is never linked.
func (s *Service) ProjectForRun(ctx context.Context, rs RunScope, allow, deny []string) (string, error) {
	resolved, err := s.Resolve(ctx, rs)
	if err != nil {
		return "", err
	}
	out := filepath.Join(os.TempDir(), "trebi-skills-"+ulid.Make().String())
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	for _, r := range resolved {
		if !r.Used || slices.Contains(deny, r.Name) || (len(allow) > 0 && !slices.Contains(allow, r.Name)) {
			continue
		}
		if err := os.Symlink(r.Path, filepath.Join(out, r.Name)); err != nil {
			return "", err
		}
	}
	return out, nil
}

func hashDir(dir string) string {
	h := sha256.New()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		h.Write([]byte(rel))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func frontmatter(md string) (meta map[string]string, body string) {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, "---") {
		return map[string]string{}, md
	}
	rest := strings.TrimPrefix(trimmed, "---")
	parts := strings.SplitN(rest, "\n---", 2)
	if len(parts) != 2 {
		return map[string]string{}, md
	}
	if meta, ok := frontmatterYAML(parts[0]); ok {
		return meta, parts[1]
	}
	return frontmatterLines(parts[0]), parts[1]
}

// frontmatterYAML keeps the top-level keys with a scalar value, as written ("1.10" stays "1.10").
func frontmatterYAML(block string) (map[string]string, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(block), &doc); err != nil {
		return nil, false
	}
	meta := map[string]string{}
	if len(doc.Content) == 0 {
		return meta, true
	}
	m := doc.Content[0]
	if m.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		key := strings.ToLower(strings.TrimSpace(k.Value))
		if key == "" || v.Kind != yaml.ScalarNode {
			continue
		}
		meta[key] = strings.TrimSpace(v.Value)
	}
	return meta, true
}

// frontmatterLines reads front matter that is not valid YAML, such as "description: Use when: x".
// It reads block scalars (">", "|") and skips the indented lines of nested keys.
func frontmatterLines(block string) map[string]string {
	meta := map[string]string{}
	lines := strings.Split(block, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)
		if key == "" {
			continue
		}
		if val != "" && (val[0] == '>' || val[0] == '|') && len(strings.Trim(val[1:], "+-0123456789")) == 0 {
			meta[key], i = blockScalar(lines, i, val[0])
			continue
		}
		meta[key] = strings.Trim(val, `"'`)
	}
	return meta
}

// blockScalar reads the indented lines after lines[i]. It returns the text and the index of the last line it read.
func blockScalar(lines []string, i int, style byte) (string, int) {
	var text []string
	for i+1 < len(lines) && (strings.TrimSpace(lines[i+1]) == "" || lines[i+1][0] == ' ' || lines[i+1][0] == '\t') {
		i++
		text = append(text, strings.TrimSpace(lines[i]))
	}
	sep := " "
	if style == '|' {
		sep = "\n"
	}
	return strings.TrimSpace(strings.Join(text, sep)), i
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		if line != "" {
			return line
		}
	}
	return ""
}

// Description gives the description of a SKILL.md, else its first line.
func Description(md string) string {
	meta, body := frontmatter(md)
	if d := strings.Join(strings.Fields(meta["description"]), " "); d != "" {
		return d
	}
	return firstLine(body)
}

func skillVersion(md string) string {
	meta, _ := frontmatter(md)
	return strings.TrimSpace(meta["version"])
}

func listScripts(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".sh") || strings.HasSuffix(path, ".py") || strings.HasSuffix(path, ".js") {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, rel)
		}
		return nil
	})
	return out
}

func parseRequires(md string) []SkillRequirement {
	var out []SkillRequirement
	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimSpace(line)
		kind, name, ok := strings.Cut(strings.TrimPrefix(line, "- "), ":")
		if !ok || !strings.HasPrefix(line, "- ") {
			continue
		}
		kind = strings.TrimSpace(kind)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		switch kind {
		case "bin":
			_, err := exec.LookPath(name)
			out = append(out, SkillRequirement{Name: name, Kind: "bin", Satisfied: err == nil})
		case "env":
			satisfied := os.Getenv(name) != ""
			if !satisfied {
				if _, err := os.Stat(filepath.Join(home.SecretsDir(), name)); err == nil {
					satisfied = true
				}
			}
			out = append(out, SkillRequirement{Name: name, Kind: "env", Satisfied: satisfied})
		case "mcp":
			out = append(out, SkillRequirement{Name: name, Kind: "mcp", Satisfied: false})
		}
	}
	return out
}

// realPath resolves symlinks in p and keeps a missing tail, so a folder that
// does not exist yet still resolves through its existing parents.
func realPath(p string) (string, error) {
	p = filepath.Clean(p)
	var tail string
	for range 64 {
		real, err := filepath.EvalSymlinks(p)
		if err == nil {
			if tail == "" {
				return real, nil
			}
			return filepath.Join(real, tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			target, rerr := os.Readlink(p)
			if rerr != nil {
				return "", rerr
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
			p = filepath.Join(target, tail)
			continue
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		tail = filepath.Join(filepath.Base(p), tail)
		p = parent
	}
	return "", os.ErrInvalid
}

// Source names where a skill comes from, so a refresh can pull it again.
type Source struct {
	// Kind is git or folder.
	Kind string `json:"kind"`
	// URL is the git remote; Path is the folder. Give one.
	URL  string `json:"url,omitempty"`
	Path string `json:"path,omitempty"`
}

// ref returns the single source location, whichever field carries it.
func (src Source) ref() string {
	if src.URL != "" {
		return src.URL
	}
	return src.Path
}

// validate checks the kind and that exactly one location is set.
func (src Source) validate() error {
	switch src.Kind {
	case "git":
		if src.URL == "" {
			return fmt.Errorf("source kind git needs url")
		}
	case "folder":
		if src.Path == "" {
			return fmt.Errorf("source kind folder needs path")
		}
	default:
		return fmt.Errorf("source kind must be git or folder")
	}
	return nil
}

// fetch copies the source into dir. An existing dir is replaced.
func (src Source) fetch(ctx context.Context, dir string) error {
	if err := src.validate(); err != nil {
		return err
	}
	tmp := dir + ".fetch"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := src.fetchInto(ctx, tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if _, err := os.Stat(filepath.Join(tmp, "SKILL.md")); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("source has no SKILL.md")
	}
	if err := os.RemoveAll(dir); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	return os.Rename(tmp, dir)
}

func (src Source) fetchInto(ctx context.Context, tmp string) error {
	if src.Kind == "git" {
		out, err := exec.CommandContext(ctx, "git", "clone", "--depth", "1", src.URL, tmp).CombinedOutput()
		if err != nil {
			return fmt.Errorf("git clone: %s", strings.TrimSpace(string(out)))
		}
		return os.RemoveAll(filepath.Join(tmp, ".git"))
	}
	return copyTree(src.Path, tmp)
}

// Refresh pulls the skill source again. A skill with no source is unchanged.
func (s *Service) Refresh(ctx context.Context, r Ref) (*Skill, bool, error) {
	cur, err := s.Get(ctx, r, false)
	if err != nil {
		return nil, false, err
	}
	if err := guard(cur); err != nil {
		return nil, false, err
	}
	if cur.Source == nil {
		sk, err := s.Get(ctx, r, true)
		return sk, false, err
	}
	src := *cur.Source
	before := cur.Hash
	old, _ := os.ReadFile(filepath.Join(cur.Path, "SKILL.md"))
	if err := src.fetch(ctx, cur.Path); err != nil {
		return nil, false, err
	}
	if err := keepArchiveFile(cur.Path, string(old)); err != nil {
		return nil, false, err
	}
	if hashDir(cur.Path) == before {
		sk, err := s.Get(ctx, r, true)
		return sk, false, err
	}
	if err := s.touch(ctx, cur, map[string]string{"source": src.Kind}); err != nil {
		return nil, false, err
	}
	sk, err := s.Get(ctx, r, true)
	return sk, true, err
}

// builtinRow reports whether the index holds the row of the builtin skill r.
// A row of another owner is ErrExists.
func (s *Service) builtinRow(ctx context.Context, r Ref) (bool, error) {
	var prov string
	err := s.st.DB().QueryRowContext(ctx, `SELECT provenance FROM skill_index WHERE ref=?`, r.String()).Scan(&prov)
	switch {
	case err == nil && prov != string(ProvenanceBuiltin):
		return false, fmt.Errorf("%w: %q", ErrExists, r.Name)
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	return err == nil, nil
}

func (s *Service) toolbedSkills() []ExternalSkill {
	if s.toolbed == nil {
		return nil
	}
	list, err := s.toolbed.ExternalSkills(context.Background())
	if err != nil {
		return nil
	}
	return list
}

func (s *Service) skillFromToolbed(es ExternalSkill) Skill {
	md := harness.ReadSkillMD(es.Dir, s.userHome)
	f, err := s.folders.read(es.Dir)
	updated := time.Now().UTC()
	if err == nil {
		updated = f.modTime.UTC()
	}
	hash := es.Hash
	if hash == "" {
		hash = f.hash
	}
	return Skill{
		Ref: GlobalRef(es.Name).String(), Name: es.Name, Scope: ScopeGlobal, Status: StatusActive,
		Provenance: ProvenanceToolbed, Description: Description(string(md)),
		Version: cmpOr(es.Version, skillVersion(string(md))), UpdatedAt: updated, Hash: hash,
		Path: es.Dir, Revision: 1, Scripts: f.scripts, Requires: parseRequires(string(md)),
	}
}

func (s *Service) archiveTarget(ctx context.Context, r Ref, ifMatch string) (*Skill, error) {
	cur, err := s.Get(ctx, r, true)
	if err != nil {
		return nil, err
	}
	// A person can archive a builtin skill and unarchive it. Each other owner of a skill refuses that.
	if err := guard(cur); err != nil && !errors.Is(err, ErrBuiltin) {
		return nil, err
	}
	if ifMatch != "" && ifMatch != cur.Hash {
		return nil, fmt.Errorf("%w: hash mismatch", ErrPrecondition)
	}
	return cur, nil
}

func (s *Service) writeArchive(ctx context.Context, r Ref, cur *Skill, md string, archived bool) (*Skill, error) {
	if err := os.WriteFile(filepath.Join(cur.Path, "SKILL.md"), []byte(md), 0o644); err != nil {
		return nil, err
	}
	attrs := map[string]string{"archived": strconv.FormatBool(archived), "archived_at": archivedAtOf(cur.Path)}
	if err := s.touch(ctx, cur, attrs); err != nil {
		return nil, err
	}
	return s.Get(ctx, r, true)
}

// get returns one skill without the override fields. Used30d is set.
func (s *Service) get(ctx context.Context, r Ref, includeMD bool) (*Skill, error) {
	if err := r.Check(); err != nil {
		return nil, err
	}
	o, _, err := s.owner(ctx, r)
	if err != nil {
		return nil, err
	}
	sk, err := s.load(ctx, r, o, includeMD)
	if err == nil {
		if r.Scope == ScopeGlobal {
			s.mergeInheritedMeta(sk)
		}
	} else if r.Scope == ScopeGlobal {
		if ds := s.inheritedByName(r.Name); ds != nil {
			sk, err = s.skillFromDiscovered(*ds, includeMD), nil
		}
	}
	if err != nil {
		return nil, err
	}
	sk.Used30d = s.usageCounts(ctx)[sk.Ref]
	return sk, nil
}

// usageCounts gives the count of runs of the last usedWindow that used each
// skill, by ref. No source or a failed read gives nil: the list still answers.
func (s *Service) usageCounts(ctx context.Context) map[string]int {
	if s.usage == nil {
		return nil
	}
	counts, err := s.usage.SkillRuns(ctx, time.Now().UTC().Add(-usedWindow))
	if err != nil {
		s.log.WarnContext(ctx, "skill.usage_failed", "err", err)
		return nil
	}
	return counts
}

func (s *Service) touch(ctx context.Context, cur *Skill, attrs map[string]string) error {
	s.folders.forget(cur.Path)
	now := time.Now().UTC().Format(time.RFC3339)
	ws := ""
	if cur.Owner != nil {
		ws = cur.Owner.WorkspaceID
	}
	if ws != "" {
		if attrs == nil {
			attrs = map[string]string{}
		}
		attrs["workspace"] = ws
	}
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE skill_index SET hash=?, path=?, updated_at=?, archived_at=? WHERE ref=?`,
			hashDir(cur.Path), cur.Path, now, store.NullStr(archivedAtOf(cur.Path)), cur.Ref)
		return err
	}, store.BusEvent{
		Topic: "skill.updated", Entity: "skill", EntityID: cur.Ref, Action: "updated", Attrs: attrs,
	})
	return err
}

// load reads one skill folder and upserts its index row. A folder with no
// row (a file copy, a git pull) gets a local active row.
func (s *Service) load(ctx context.Context, r Ref, o Owner, includeMD bool) (*Skill, error) {
	dir := filepath.Join(home.SkillsDir(), r.Name)
	if r.Scope != ScopeGlobal {
		dir = filepath.Join(o.Dir, "skills", r.Name)
	}
	f, err := s.folders.read(dir)
	if err != nil {
		return nil, fmt.Errorf("skill %s: %w", r, err)
	}
	mdBytes, hash := []byte(f.md), f.hash
	prov := string(ProvenanceLocal)
	status := string(StatusActive)
	var srcKind, srcRef, byKind, byJob, byRun, note sql.NullString
	var rowHash, rowPath, rowArchived string
	rowErr := s.st.DB().QueryRowContext(ctx, `SELECT provenance, source_kind, source_ref,
			created_by_kind, created_by_job, created_by_run, status, note, COALESCE(hash,''), COALESCE(path,''), COALESCE(archived_at,'')
		FROM skill_index WHERE ref=?`, r.String()).Scan(&prov, &srcKind, &srcRef, &byKind, &byJob, &byRun, &status, &note, &rowHash, &rowPath, &rowArchived)

	sk := &Skill{
		Ref:         r.String(),
		Name:        r.Name,
		Scope:       r.Scope,
		Status:      Status(status),
		Note:        note.String,
		Provenance:  Provenance(prov),
		Description: Description(string(mdBytes)),
		Version:     skillVersion(string(mdBytes)),
		UpdatedAt:   f.modTime.UTC(),
		Hash:        hash,
		Path:        dir,
		Revision:    1,
		Scripts:     f.scripts,
		Requires:    parseRequires(string(mdBytes)),
	}
	if r.Scope == ScopeGlobal {
		sk.Harnesses = s.placementState(ctx, r.Name)
	} else {
		owner := o
		sk.Owner = &owner
	}
	if byKind.String != "" {
		sk.CreatedBy = &CreatedBy{ActorKind: byKind.String, Job: byJob.String, RunID: byRun.String}
	}
	if srcKind.String != "" {
		sk.Source = &Source{Kind: srcKind.String}
		if srcKind.String == "connector" {
			sk.FromConnector = srcRef.String
		}
		if srcKind.String == "git" {
			sk.Source.URL = srcRef.String
		} else {
			sk.Source.Path = srcRef.String
		}
	}
	if includeMD {
		sk.SkillMD = string(mdBytes)
	}
	meta, _ := frontmatter(string(mdBytes))
	sk.ArchivedAt = meta[keyArchivedAt]
	if rowErr == nil && rowHash == hash && rowPath == dir && rowArchived == sk.ArchivedAt {
		return sk, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, _ = s.st.DB().ExecContext(ctx, `INSERT INTO skill_index (ref, name, scope, owner_id, workspace_id, provenance, path, hash, updated_at, status, archived_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(ref) DO UPDATE SET hash=excluded.hash, path=excluded.path, updated_at=excluded.updated_at, archived_at=excluded.archived_at`,
		r.String(), r.Name, string(r.Scope), r.Owner, o.WorkspaceID, string(sk.Provenance), dir, hash, now, status, store.NullStr(sk.ArchivedAt)) // the index is a cache of the folder
	return sk, nil
}

// placementState gives the harness map of a global skill: one key for each
// harness that reads a skill folder, false when the skill has no link there.
// A link to a harness outside that list keeps its key. When the list fails,
// the keys are each harness of tbh.IDs.
func (s *Service) placementState(ctx context.Context, name string) map[string]bool {
	ids, placed := tbh.IDs(), map[tbh.ID]bool{}
	if s.placer != nil {
		if list, err := s.placer.SkillHarnesses(ctx); err == nil {
			ids = slices.Collect(maps.Keys(list))
		}
		if p, err := s.placer.SkillPlacement(ctx, name); err == nil {
			placed = p
		}
	}
	out := make(map[string]bool, len(ids)+len(placed))
	for _, id := range ids {
		out[string(id)] = false
	}
	for id, on := range placed {
		out[string(id)] = on
	}
	return out
}

// requireInstalled refuses a change that turns on a harness that is not installed.
func (s *Service) requireInstalled(ctx context.Context, change map[string]bool) error {
	if len(change) == 0 || s.placer == nil {
		return nil
	}
	installed, err := s.placer.SkillHarnesses(ctx)
	if err != nil {
		return err
	}
	for _, id := range tbh.IDs() {
		if on, listed := installed[id]; listed && !on && change[string(id)] {
			label := harness.Label(string(id))
			return fmt.Errorf("%s %w. Install %s first.", label, ErrHarnessAbsent, label) //nolint:staticcheck // exact product copy
		}
	}
	return nil
}

// upsertManaged writes the index row of a managed skill and emits topic. prov is its provenance, and sourceKind with source say who holds it.
func (s *Service) upsertManaged(ctx context.Context, r Ref, dir string, prov Provenance, sourceKind, source, topic string) error {
	s.folders.forget(dir)
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO skill_index (ref, name, scope, owner_id, workspace_id, provenance, path, hash, updated_at, source_kind, source_ref, status)
			VALUES (?,?,?,'','',?,?,?,?,?,?,?)
			ON CONFLICT(ref) DO UPDATE SET path=excluded.path, hash=excluded.hash, updated_at=excluded.updated_at`,
			r.String(), r.Name, string(ScopeGlobal), string(prov), dir, hashDir(dir), now, sourceKind, source, string(StatusActive))
		return err
	}, store.BusEvent{
		Topic: topic, Entity: "skill", EntityID: r.String(), Action: strings.TrimPrefix(topic, "skill."),
		Attrs: map[string]string{"provenance": string(prov)},
	})
	return err
}

// copyTree copies src into dst, skipping .git.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
}

// skillFolders are the folders of a skill next to SKILL.md.
var skillFolders = []string{"references", "scripts", "assets"} //nolint:gochecknoglobals // fixed list, never mutated

// copySkill copies a skill folder to dst. With root, it copies only SKILL.md
// and the skillFolders that exist.
func copySkill(dst, src string, root bool) error {
	if !root {
		return os.CopyFS(dst, os.DirFS(src))
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	body, err := os.ReadFile(filepath.Join(src, "SKILL.md"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dst, "SKILL.md"), body, 0o600); err != nil {
		return err
	}
	for _, sub := range skillFolders {
		if fi, err := os.Stat(filepath.Join(src, sub)); err != nil || !fi.IsDir() {
			continue
		}
		if err := os.CopyFS(filepath.Join(dst, sub), os.DirFS(filepath.Join(src, sub))); err != nil {
			return err
		}
	}
	return nil
}

// stageSkill copies src, a folder that Trebi embeds, into tmp: the folder
// that will replace a skill folder. A source with no SKILL.md is an error,
// because no run could read that skill. cur is the SKILL.md of the folder
// that is there. The new one gets its archive keys, so the archive of a
// person stays.
func stageSkill(tmp string, src fs.FS, cur string) error {
	if err := os.CopyFS(tmp, src); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(tmp, "SKILL.md")); err != nil {
		return fmt.Errorf("the builtin skill has no SKILL.md: %w", err)
	}
	return keepArchiveFile(tmp, cur)
}

// replaceDir puts the folder tmp in place of dir. A reader can see no
// folder for an instant between the two steps.
func replaceDir(tmp, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}
