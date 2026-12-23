package job

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Discovery is the result of one workspace walk.
type Discovery struct {
	Jobs      []*Job
	Assistant *Job
	Agents    []*Job
}

// Discover walks a workspace root and returns parsed jobs (JOB.md), the
// optional root assistant (TREBI.md), and agents (AGENT.md).
// Broken files still appear with ParseError set.
// otherWorkspaceRoots are registered workspace roots to skip (nested workspaces, B10).
func Discover(workspacePath string, otherWorkspaceRoots ...string) (Discovery, error) {
	skipRoots := make(map[string]bool, len(otherWorkspaceRoots))
	for _, r := range otherWorkspaceRoots {
		if r != "" {
			skipRoots[filepath.Clean(r)] = true
		}
	}
	dv := &discovery{workspacePath: workspacePath, skipRoots: skipRoots, seenAgents: map[string]bool{}}
	var disc Discovery
	err := filepath.WalkDir(workspacePath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if dv.skipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		base := d.Name()
		switch {
		case strings.EqualFold(base, "JOB.md"):
			if j := dv.job(path); j != nil {
				disc.Jobs = append(disc.Jobs, j)
			}
		case strings.EqualFold(base, "AGENT.md"):
			if j := dv.agent(path); j != nil {
				disc.Agents = append(disc.Agents, j)
			}
		}
		return nil
	})
	return disc, err
}

// IndexFingerprint is a cheap mtime/size stamp of definition files in a workspace.
func IndexFingerprint(workspacePath string, otherWorkspaceRoots ...string) (string, error) {
	skipRoots := make(map[string]bool, len(otherWorkspaceRoots))
	for _, r := range otherWorkspaceRoots {
		if r != "" {
			skipRoots[filepath.Clean(r)] = true
		}
	}
	dv := &discovery{workspacePath: workspacePath, skipRoots: skipRoots, seenAgents: map[string]bool{}}
	h := sha256.New()
	err := filepath.WalkDir(workspacePath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if dv.skipDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		base := d.Name()
		if !strings.EqualFold(base, "JOB.md") && !strings.EqualFold(base, "TREBI.md") && !strings.EqualFold(base, "AGENT.md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", path, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// TemplatesDir is the folder name of the agent templates of a workspace. It
// is in the workspace root, and discovery does not enter it.
const TemplatesDir = "templates"

// ErrTemplatePath is the error of a path under <workspace>/templates/.
var ErrTemplatePath = errors.New("a file under templates/ belongs to a template, not to a job")

// DiscoverPath parses one index-relevant file in a workspace. A missing file
// returns (nil, nil). Non-definition files return (nil, nil).
func DiscoverPath(workspacePath, filePath string, otherWorkspaceRoots ...string) (*Job, error) {
	skipRoots := make(map[string]bool, len(otherWorkspaceRoots))
	for _, r := range otherWorkspaceRoots {
		if r != "" {
			skipRoots[filepath.Clean(r)] = true
		}
	}
	dv := &discovery{workspacePath: workspacePath, skipRoots: skipRoots, seenAgents: map[string]bool{}}
	if rel, err := filepath.Rel(filepath.Join(workspacePath, TemplatesDir), filePath); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, ErrTemplatePath
	}
	if _, err := os.Stat(filePath); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	base := filepath.Base(filePath)
	switch {
	case strings.EqualFold(base, "JOB.md"):
		return dv.job(filePath), nil
	case strings.EqualFold(base, "AGENT.md"):
		return dv.agent(filePath), nil
	}
	return nil, nil
}

// discovery holds the walk state for one workspace root.
type discovery struct {
	workspacePath string
	skipRoots     map[string]bool
	seenAgents    map[string]bool // lowercase index names (C.2 duplicate rule)
}

// skipDir reports whether the walk must not enter the directory.
func (dv *discovery) skipDir(path, name string) bool {
	if name == ".git" || name == "node_modules" || name == ".trebi" {
		return true
	}
	if path == dv.workspacePath {
		return false
	}
	// The agent templates of the workspace are not jobs.
	if name == TemplatesDir && filepath.Dir(path) == dv.workspacePath {
		return true
	}
	// Registered nested workspace root (B10).
	if dv.skipRoots[filepath.Clean(path)] {
		return true
	}
	// Nested workspace: child trebi.yaml means separate workspace (B26).
	if _, err := os.Stat(filepath.Join(path, "trebi.yaml")); err == nil {
		return true
	}
	// The skills of a workspace, agent, or job. A job or agent folder with
	// the reserved name is still read, so its row can carry the error.
	if dv.reservedSkills(path) {
		return !siblingExists(path, "JOB.md") && !siblingExists(path, "AGENT.md")
	}
	return false
}

// SkillsDir is the folder name that holds the skills of a workspace, an
// agent, or a job.
const SkillsDir = "skills"

// reservedSkills reports a skills folder directly in the workspace root or
// in an agent or job folder.
func (dv *discovery) reservedSkills(dir string) bool {
	if filepath.Base(dir) != SkillsDir {
		return false
	}
	parent := filepath.Dir(dir)
	return parent == dv.workspacePath || siblingExists(parent, "JOB.md") || siblingExists(parent, "AGENT.md")
}

// reservedErr is the parse error of a job or agent in a reserved folder.
func (dv *discovery) reservedErr(j *Job, dir string) {
	if dv.reservedSkills(dir) {
		j.ParseError = JoinParseError(j.ParseError, "the folder name skills is reserved for skills; rename the folder")
	}
}

// job parses a JOB.md and sets its workspace-relative name and owner.
func (dv *discovery) job(path string) *Job {
	// AGENT.md + JOB.md in one directory is the agent's error case (C.2):
	// the AGENT.md row carries the parse error, the JOB.md is not indexed.
	if siblingExists(filepath.Dir(path), "AGENT.md") {
		return nil
	}
	j, parseErr := ParseFile(path)
	if j == nil {
		return nil
	}
	rel, _ := filepath.Rel(dv.workspacePath, filepath.Dir(path))
	j.Name = IndexName("job", rel)
	j.Owner = OwnerOf(j.Name)
	j.WorkspacePath = dv.workspacePath
	if parseErr != nil && j.ParseError == "" {
		j.ParseError = parseErr.Error()
	}
	if j.Owner == "" {
		j.ParseError = JoinParseError(j.ParseError, ErrNoOwner.Error())
	}
	dv.reservedErr(j, filepath.Dir(path))
	j.Prompt = SubstituteJobVars(j.Prompt, j.Dir, dv.workspacePath, j.Name)
	j.ContinuePrompt = SubstituteJobVars(j.ContinuePrompt, j.Dir, dv.workspacePath, j.Name)
	return j
}

// agent parses an AGENT.md, names it <name>, applies the C.2 layout
// rules, and expands {{agent_dir}}/{{workspace_dir}} (C.3).
func (dv *discovery) agent(path string) *Job {
	j, parseErr := ParseFile(path)
	if j == nil {
		return nil
	}
	dir := filepath.Dir(path)
	rel, _ := filepath.Rel(dv.workspacePath, dir)
	j.Name = IndexName("agent", rel)
	j.WorkspacePath = dv.workspacePath
	j.Kind = "agent"
	if parseErr != nil && j.ParseError == "" {
		j.ParseError = parseErr.Error()
	}
	dv.validateAgent(j, rel, dir)
	dv.reservedErr(j, dir)
	if parseErr == nil {
		if err := j.agentFieldsError(); err != nil {
			j.ParseError = JoinParseError(j.ParseError, err.Error())
		}
	}
	j.Prompt = SubstituteAgentVars(j.Prompt, dir, dv.workspacePath)
	if dv.seenAgents[strings.ToLower(j.Name)] {
		j.ParseError = JoinParseError(j.ParseError, fmt.Sprintf("duplicate agent name %s", j.Name))
	}
	dv.seenAgents[strings.ToLower(j.Name)] = true
	return j
}

var agentNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// newAgentNameRe bounds the name of a new agent. The 24 character cap is the
// email tag budget: the name becomes a subaddress.
var newAgentNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)

// NewAgentNameFault returns why a name cannot name a new agent, or "".
func NewAgentNameFault(name string) string {
	switch {
	case !newAgentNameRe.MatchString(name):
		return "agent name must match " + newAgentNameRe.String()
	case name == ReservedAgentNobody:
		return fmt.Sprintf("agent name %q is reserved for routing rules", name)
	case name == AssistantName:
		return fmt.Sprintf("agent name %q is reserved for the assistant", name)
	}
	return ""
}

// ValidateAgent checks that parsed AGENT.md content is valid for one agent
// folder. Proposal approval reuses discovery's rules so an agent cannot
// propose content that changes its kind or violates its naming contract.
func ValidateAgent(j *Job, id string) error {
	if j == nil {
		return fmt.Errorf("agent %q did not parse", id)
	}
	if j.Kind != "agent" {
		j.Kind = "agent"
	}
	if !agentNameRe.MatchString(id) {
		return fmt.Errorf("agent id %q must match [a-z0-9][a-z0-9-]*", id)
	}
	if id == ReservedAgentNobody {
		return fmt.Errorf("agent name %q is reserved for routing rules", id)
	}
	if id == AssistantName {
		return fmt.Errorf("the agent name %s is reserved; rename the folder", id)
	}
	if j.Name != "" && j.Name != id {
		return fmt.Errorf("agent name %q must equal folder name %q", j.Name, id)
	}
	if j.ParseError != "" {
		return fmt.Errorf("%s", j.ParseError)
	}
	return j.agentFieldsError()
}

// MaxAgentDescription bounds the one-line agent description in runes.
const MaxAgentDescription = 200

// ErrAgentDescription marks a missing or bad agent description.
var ErrAgentDescription = errors.New("description")

// CheckAgentDescription applies the agent description rules: one line, 1 to
// MaxAgentDescription runes after trim.
func CheckAgentDescription(desc string) error {
	d := strings.TrimSpace(desc)
	switch {
	case d == "":
		return fmt.Errorf("%w is required: say in one line what to ask this agent for", ErrAgentDescription)
	case strings.ContainsAny(d, "\r\n"):
		return fmt.Errorf("%w must be one line", ErrAgentDescription)
	case utf8.RuneCountInString(d) > MaxAgentDescription:
		return fmt.Errorf("%w is longer than %d characters", ErrAgentDescription, MaxAgentDescription)
	}
	return nil
}

// agentFieldsError checks the AGENT.md keys that other agents read: the
// one-line description and the team names.
func (j *Job) agentFieldsError() error {
	if err := CheckAgentDescription(j.Description); err != nil {
		return err
	}
	if j.Team != nil {
		for _, name := range j.Team.CanAsk {
			if !agentNameRe.MatchString(name) {
				return fmt.Errorf("team.can_ask: %q must match [a-z0-9][a-z0-9-]*", name)
			}
		}
	}
	return nil
}

// validateAgent applies the C.2 layout rules, appending to ParseError.
func (dv *discovery) validateAgent(j *Job, rel, dir string) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	layout := len(parts) == 2 && parts[0] == AgentsDir && parts[1] != ""
	switch {
	case len(parts) >= 3 && parts[0] == AgentsDir:
		j.ParseError = JoinParseError(j.ParseError, "nested agent root: put AGENT.md directly in agents/<name>")
	case !layout:
		j.ParseError = JoinParseError(j.ParseError, "misplaced AGENT.md: expected <workspace>/agents/<name>/AGENT.md")
	}
	if layout && !agentNameRe.MatchString(parts[1]) {
		j.ParseError = JoinParseError(j.ParseError, fmt.Sprintf("agent folder name %q must match [a-z0-9][a-z0-9-]*", parts[1]))
	}
	if layout && parts[1] == AssistantName {
		j.ParseError = JoinParseError(j.ParseError, fmt.Sprintf("the agent name %s is reserved; rename the folder", AssistantName))
	}
	if siblingExists(dir, "JOB.md") {
		j.ParseError = JoinParseError(j.ParseError, "AGENT.md and JOB.md in the same directory")
	}
	if siblingExists(dir, "SOUL.md") {
		j.ParseError = JoinParseError(j.ParseError, "SOUL.md beside AGENT.md is not accepted")
	}
}

var (
	// builtinInputKeys are path vars the daemon fills at launch. They are not
	// operator run inputs.
	builtinInputKeys = map[string]bool{
		"job_dir":         true,
		"workspace_dir":   true,
		"agent_dir":       true,
		"agent_jobs":      true,
		"agent_team":      true,
		"report_artifact": true,
	}
	inputPlaceholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	fencedCodeRe       = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~")
	inlineCodeRe       = regexp.MustCompile("`[^`\n]*`")
)

// DiscoverInputKeys returns {{placeholder}} names from a JOB.md prompt body
// that a manual run may bind. Only that body is scanned — sibling files
// (templates/, MEMORY.md, scripts/) are never read. Builtin path vars are
// skipped. Placeholders inside markdown code (inline or fenced) are skipped:
// those document template slots, they are not run inputs.
func DiscoverInputKeys(body string) []string {
	stripped := fencedCodeRe.ReplaceAllString(body, " ")
	stripped = inlineCodeRe.ReplaceAllString(stripped, " ")
	seen := make(map[string]bool)
	keys := make([]string, 0)
	for _, m := range inputPlaceholderRe.FindAllStringSubmatch(stripped, -1) {
		k := m[1]
		if k == "" || builtinInputKeys[k] || seen[k] {
			continue
		}
		seen[k] = true
		keys = append(keys, k)
	}
	return keys
}

// SubstituteAgentVars expands the AGENT.md body placeholders (C.3).
// {{agent_jobs}} and {{agent_team}} are wake-time and stay literal here.
func SubstituteAgentVars(body, agentDir, workspaceDir string) string {
	return strings.NewReplacer("{{agent_dir}}", agentDir, "{{workspace_dir}}", workspaceDir).Replace(body)
}

// SubstituteJobVars expands {{job_dir}}, {{workspace_dir}} and
// {{report_artifact}} in a JOB.md body. name is the index name of the job.
// Manual run, cron, and the dispatcher all see the same resolved values.
func SubstituteJobVars(body, jobDir, workspaceDir, name string) string {
	return strings.NewReplacer("{{job_dir}}", jobDir, "{{workspace_dir}}", workspaceDir,
		"{{report_artifact}}", ReportArtifactName(name)).Replace(body)
}

// ReportArtifactName is the name of the report artifact of a linked job: the
// slug of its index name, with the slash as a dash.
func ReportArtifactName(name string) string {
	return ArtifactSlug(strings.ReplaceAll(name, "/", "-"))
}

// ExpandVars applies {{key}} substitutions. Unknown keys stay literal.
func ExpandVars(body string, vars map[string]string) string {
	for k, v := range vars {
		if k == "" {
			continue
		}
		body = strings.ReplaceAll(body, "{{"+k+"}}", v)
	}
	return body
}

// ExpandPrompt applies builtin path vars, then extra {{key}} substitutions.
// Extra keys override builtins, so a caller can pin job_dir.
func ExpandPrompt(body, jobDir, workspaceDir string, extra map[string]string) string {
	vars := make(map[string]string, 2+len(extra))
	if jobDir != "" {
		vars["job_dir"] = jobDir
	}
	if workspaceDir != "" {
		vars["workspace_dir"] = workspaceDir
	}
	for k, v := range extra {
		vars[k] = v
	}
	return ExpandVars(body, vars)
}

// AgentsDir is the workspace folder that holds every agent.
const AgentsDir = "agents"

// AssistantName is the reserved name of the workspace assistant. No agent
// folder can use it.
const AssistantName = "assistant"

// IndexName maps a workspace-relative folder to its index name. An agent in
// the layout is <agent>, and a job in the layout is <agent>/<job>. A row
// outside the layout is "/" plus its folder, so it never meets a name in
// the layout. The root is "/".
func IndexName(kind, rel string) string {
	rel = filepath.ToSlash(filepath.Clean(rel))
	parts := strings.Split(rel, "/")
	switch {
	case kind == "agent" && len(parts) == 2 && parts[0] == AgentsDir && parts[1] != "":
		return parts[1]
	case kind != "agent" && len(parts) >= 3 && parts[0] == AgentsDir && parts[1] != "":
		return strings.Join(parts[1:], "/")
	case rel == ".":
		return "/"
	}
	return "/" + rel
}

// Dir maps an index name back to its workspace-relative folder, slash form.
// It is the inverse of IndexName.
func Dir(name string) string {
	switch {
	case name == "/":
		return "."
	case strings.HasPrefix(name, "/"):
		return name[1:]
	}
	return AgentsDir + "/" + name
}

// IsAgentName reports whether a name is an agent in the layout: one segment,
// no leading "/", and not the assistant or an ID.
func IsAgentName(name string) bool {
	return name != "" && name != AssistantName && !strings.Contains(name, "/") && !LooksLikeID(name)
}

// OwnerOf returns the owning agent of a job index name: <agent>/<job>…
// gives <agent>. An agent name or an outside name gives "". Doctor reports
// jobs whose owner row is gone.
func OwnerOf(name string) string {
	agent, _, ok := strings.Cut(name, "/")
	if !ok || agent == "" {
		return ""
	}
	return agent
}

func siblingExists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

// Doctor layout codes (Part K). The doctor reports these from index rows.
const (
	CodeAgentMisplaced   = "agent_misplaced"
	CodeAgentNested      = "agent_nested"
	CodeAgentRootJob     = "agent_root_job"
	CodeAgentOrphanedJob = "agent_orphaned_jobs"
	CodeJobOutsideAgent  = "job_outside_agent"
)

// LayoutRow is one job_index row flattened for layout checks.
type LayoutRow struct {
	WorkspaceID, Name, Path, Kind, Owner string
}

// LayoutIssue is one agent layout problem found in index rows.
type LayoutIssue struct {
	Code, Path string
}

// Severity returns the doctor severity of the issue.
func (i LayoutIssue) Severity() string {
	switch i.Code {
	case CodeAgentNested, CodeAgentRootJob:
		return "error"
	default:
		return "warn"
	}
}

// Message names the path and the rule the path breaks.
func (i LayoutIssue) Message() string {
	switch i.Code {
	case CodeAgentNested:
		return fmt.Sprintf("AGENT.md inside another agent: %s. Put AGENT.md directly in agents/<name>/.", i.Path)
	case CodeAgentRootJob:
		return fmt.Sprintf("JOB.md next to AGENT.md is not indexed: %s. Move JOB.md into a subfolder of the agent.", i.Path)
	case CodeAgentOrphanedJob:
		return fmt.Sprintf("job with no AGENT.md owner: %s. Move the jobs to another agent, or make the agent again.", i.Path)
	default:
		return fmt.Sprintf("AGENT.md outside agents/<name>/: %s. Put AGENT.md directly in agents/<name>/.", i.Path)
	}
}

// LayoutIssues classifies agent layout problems in index rows. It mirrors
// validateAgent from the index side: the doctor reads rows, not the walk.
// It stats the filesystem once per agent row (the root JOB.md sibling).
func LayoutIssues(rows []LayoutRow) []LayoutIssue {
	okAgents := map[string]bool{}
	for _, r := range rows {
		if r.Kind == "agent" && IsAgentName(r.Name) {
			okAgents[r.WorkspaceID+"\x00"+r.Name] = true
		}
	}
	var out []LayoutIssue
	for _, r := range rows {
		if r.Kind == "agent" {
			out = append(out, r.agentIssues()...)
			continue
		}
		if r.Kind != "job" {
			continue
		}
		// The stamped owner, or the agent folder a bare JOB.md sits in.
		owner := r.Owner
		if rest, ok := strings.CutPrefix(r.Name, "/"+AgentsDir+"/"); ok && owner == "" && rest != "" && !strings.Contains(rest, "/") {
			owner = rest
		}
		if owner != "" && !okAgents[r.WorkspaceID+"\x00"+owner] {
			out = append(out, LayoutIssue{Code: CodeAgentOrphanedJob, Path: r.Path})
		}
	}
	return out
}

// agentIssues classifies one agent row: nested root, misplaced file, or a
// JOB.md sibling that discovery refused to index.
func (r LayoutRow) agentIssues() []LayoutIssue {
	var out []LayoutIssue
	switch {
	case strings.HasPrefix(r.Name, "/"+AgentsDir+"/"):
		out = append(out, LayoutIssue{Code: CodeAgentNested, Path: r.Path})
	case !IsAgentName(r.Name) && r.Name != AssistantName:
		out = append(out, LayoutIssue{Code: CodeAgentMisplaced, Path: r.Path})
	}
	if siblingExists(filepath.Dir(r.Path), "JOB.md") {
		out = append(out, LayoutIssue{Code: CodeAgentRootJob, Path: r.Path})
	}
	return out
}

// JoinParseError merges two parse errors, dropping empties and repeats. The
// API layer uses it to keep an index row's layout error beside a live parse
// result; the same file error seen by both must not print twice.
func JoinParseError(existing, add string) string {
	switch {
	case existing == "":
		return add
	case add == "" || add == existing:
		return existing
	default:
		return existing + "; " + add
	}
}
