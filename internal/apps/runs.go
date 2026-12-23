package apps

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// agentDirectory reads the jobs and the agents of the workspaces. *workspaces.Service implements it.
type agentDirectory interface {
	JobByID(ctx context.Context, id string) (*workspaces.JobRow, error)
	JobByName(ctx context.Context, workspaceID, name string) (*workspaces.JobRow, error)
	AgentPeople(ctx context.Context, workspaceID, agent string) ([]string, error)
}

// Names and limits of the apps in the runs.
const (
	// appActionPrefix starts the id of the action of an app.
	appActionPrefix = "app:"
	// toolLaunchLife is how long the token of a tool run opens the app, and how long its launch waits for its end.
	toolLaunchLife = 12 * time.Hour
	// maxToolNotes is the count of notes of one tool run that become rows of the activity.
	maxToolNotes = 20
	// The actors of a tool run or a record write that no agent made.
	personActor    = "person"
	eventsActor    = "events"
	assistantActor = "assistant"
)

// ErrNotAllowed is a run of an agent that does not use the app: the agent does not own the app, and no person added it.
var ErrNotAllowed = errors.New("does not use the app")

// NoToolError is a tool that the app does not have. Tools names the tools of the app. It matches artifacts.ErrNotFound.
type NoToolError struct {
	App, Tool string
	Tools     []string
}

func (e *NoToolError) Error() string {
	return fmt.Sprintf("the app %s has no tool %s; its tools are %s", e.App, e.Tool, strings.Join(e.Tools, ", "))
}

// Is matches artifacts.ErrNotFound.
func (e *NoToolError) Is(target error) bool { return target == artifacts.ErrNotFound }

// WithAgents wires the jobs and the agents of the workspaces. The view of an app then names the agents that use it, a person can set that list, and the runs of an agent get the actions of its apps.
func (s *Service) WithAgents(d agentDirectory) *Service {
	s.agents = d
	return s
}

// Agents lists the agents that use an app: its owner agent, then the agents that a person added, by name. Errors: artifacts.ErrNotFound.
func (s *Service) Agents(ctx context.Context, id string) ([]AgentRef, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	a, err := s.artifact(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.agentsOf(ctx, a)
}

// SetAgents replaces the agents that use the app beside its owner agent. names are agents of the workspace of the app. by names who set the list. The reply is the agents of the app. Errors: artifacts.ErrNotFound; *artifacts.InvalidError on the field agents[i] for a name that is not an agent of the workspace.
func (s *Service) SetAgents(ctx context.Context, id string, names []string, by string) ([]AgentRef, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	a, err := s.artifact(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.agents == nil {
		return nil, fmt.Errorf("the agents of the app %s: the service reads no jobs", a.Name)
	}
	ids, err := s.agentIDs(ctx, a, names)
	if err != nil {
		return nil, err
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	// The artifact and the app carry the change: the frame is the event of the artifact, at its new revision.
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_agents WHERE artifact_id=?`, id); err != nil {
			return err
		}
		for _, agent := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO app_agents (artifact_id, agent_id, added_by, created_at) VALUES (?,?,?,?)`, id, agent, by, ts); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET revision=revision+1 WHERE id=?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE apps SET revision=revision+1, updated_at=? WHERE artifact_id=?`, ts, id)
		return err
	}, store.BusEvent{Topic: "artifact.updated", Entity: "artifact", EntityID: id, Action: "updated", Revision: a.Revision + 1,
		Attrs: map[string]any{"workspace": a.Workspace, "artifact_id": id, "name": a.Name, "version": a.LatestVersion, "kind": string(a.Kind)}})
	if err != nil {
		return nil, err
	}
	return s.Agents(ctx, id)
}

// agentIDs gives the ids of the agents that names give, sorted. Each name must be an agent of the workspace of the app. The owner is always an agent of the app, and a name that repeats adds nothing. Errors: *artifacts.InvalidError on agents[i].
func (s *Service) agentIDs(ctx context.Context, a artifacts.Artifact, names []string) ([]string, error) {
	owner := ""
	if a.OwnerKind == artifacts.OwnerAgent {
		owner = a.OwnerID
	}
	ids := make([]string, 0, len(names))
	for i, raw := range names {
		name := strings.TrimSpace(raw)
		j, err := s.agents.JobByName(ctx, a.Workspace, name)
		var msg string
		switch {
		case name == "":
			msg = "is empty"
		case errors.Is(err, sql.ErrNoRows):
			msg = "no agent " + name + " in the workspace of the app"
		case err != nil:
			return nil, err
		case j.Kind != runs.KindAgent:
			msg = name + " is a job, not an agent"
		}
		if msg != "" {
			return nil, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: fmt.Sprintf("agents[%d]", i), Message: msg}}}
		}
		if j.ID != owner && !slices.Contains(ids, j.ID) {
			ids = append(ids, j.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// agentsOf lists the owner agent of a and the agents of app_agents that still exist, by name.
func (s *Service) agentsOf(ctx context.Context, a artifacts.Artifact) ([]AgentRef, error) {
	out := []AgentRef{}
	owner := ""
	if a.OwnerKind == artifacts.OwnerAgent && a.OwnerID != "" {
		owner = a.OwnerID
		out = append(out, AgentRef{ID: owner, Name: s.ownerName(ctx, owner), Owner: true})
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT g.agent_id, j.name FROM app_agents g JOIN job_index j ON j.id=g.agent_id
		WHERE g.artifact_id=? ORDER BY j.name, g.agent_id`, a.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AgentRef
		if err := rows.Scan(&r.ID, &r.Name); err != nil {
			return nil, err
		}
		if r.ID != owner {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// agentOf gives the id of the agent of a run: the agent itself for a run of an agent, else the agent that owns the job. It gives "" for a job with no owner agent. Errors: the errors of the directory, but not a job that is gone.
func (s *Service) agentOf(ctx context.Context, jobID string) (string, error) {
	if s.agents == nil || jobID == "" {
		return "", nil
	}
	row, err := s.agents.JobByID(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if row.Kind == runs.KindAgent {
		return row.ID, nil
	}
	return row.OwnerID, nil
}

// usesAgent reports whether the agent owns the app or a person added it to the app.
func (s *Service) usesAgent(ctx context.Context, artifactID, agent string) (bool, error) {
	var yes bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_kind=? AND owner_id=?)
		OR EXISTS(SELECT 1 FROM app_agents WHERE artifact_id=? AND agent_id=?)`, artifactID, artifacts.OwnerAgent, agent, artifactID, agent).Scan(&yes)
	return yes, err
}

// RunActions gives the action of each app of a workspace that the agent of a run uses: the apps of its owner agent, and the apps that list it. An action holds the skill of the app and a prompt line that names its tool command. An app gives no action while its saved version is not installed, and when it has no operation and no skill folder. Errors: store errors, and the errors of the directory.
func (s *Service) RunActions(ctx context.Context, workspaceID, jobID string) ([]runs.ConnectorAction, error) {
	agent, err := s.agentOf(ctx, jobID)
	if err != nil || agent == "" {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, appSelect+` WHERE workspace_id=?
		AND (artifact_id IN (SELECT id FROM artifacts WHERE owner_kind=? AND owner_id=?)
			OR artifact_id IN (SELECT artifact_id FROM app_agents WHERE agent_id=?)) ORDER BY name`,
		workspaceID, artifacts.OwnerAgent, agent, agent)
	if err != nil {
		return nil, err
	}
	apps, err := scanApps(rows)
	if err != nil {
		return nil, err
	}
	out := []runs.ConnectorAction{}
	for _, a := range apps {
		if installReady(a) {
			if act, ok := s.appAction(ctx, a); ok {
				out = append(out, act)
			}
		}
	}
	return out, nil
}

// installReady reports whether the saved version of a can serve a run: its install did not fail, it is the installed version, and an app with code has its install folder. A page app has no install folder until a run needs its skill.
func installReady(a App) bool {
	if a.InstallError != "" || a.InstalledVersion != a.Version || a.InstalledRev != a.Rev {
		return false
	}
	return !a.Manifest.HasCode() || isDir(home.AppVersionDir(a.ArtifactID, a.InstalledVersion))
}

// appAction is the action of an installed app, and false when the app has no operation and no skill folder.
func (s *Service) appAction(ctx context.Context, a App) (runs.ConnectorAction, bool) {
	m := a.Manifest
	skill := s.skillDir(ctx, a)
	api, err := versionAPI(a.ArtifactID, a.InstalledVersion)
	if err != nil {
		s.log.WarnContext(ctx, "app operations", "artifact_id", a.ArtifactID, "err", err)
	}
	ops := len(m.Tools) > 0 || m.HasRecords() || len(api) > 0
	if skill == "" && !ops {
		return runs.ConnectorAction{}, false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s app:", m.Title)
	if skill != "" {
		fmt.Fprintf(&b, " read the skill %s first.", a.Name)
	}
	if len(m.Tools) > 0 {
		if skill != "" {
			b.WriteString(" Run")
		} else {
			b.WriteString(" run")
		}
		fmt.Fprintf(&b, " a tool with `trebi app tool %s <tool> [args]`. Tools: %s", a.Name, toolList(m))
	}
	if m.HasRecords() {
		if len(m.Tools) > 0 && !strings.HasSuffix(b.String(), ".") {
			b.WriteString(".")
		}
		var types []string
		for _, t := range m.Records.Types() {
			types = append(types, t.Name)
		}
		fmt.Fprintf(&b, " Read and write its records with `trebi app records list|get|add|change|remove %s <type>`. Types: %s.", a.Name, strings.Join(types, ", "))
		if m.Records.EachPerson() {
			b.WriteString(" Each person has their own records in some types: add `--as <person>`.")
		}
	}
	if ops {
		if !strings.HasSuffix(b.String(), ".") && !strings.HasSuffix(b.String(), ":") {
			b.WriteString(".")
		}
		fmt.Fprintf(&b, " List what the app can do with `trebi app ops %s`, and run one with `trebi app call %s <op>`.", a.Name, a.Name)
	}
	return runs.ConnectorAction{ID: appActionPrefix + a.Name, Slug: a.Name, Title: m.Title, App: true,
		Skill: a.Name, SkillDir: skill, Hint: b.String()}, true
}

// toolList names each tool of an app with its description.
func toolList(m Manifest) string {
	parts := make([]string, len(m.Tools))
	for i, t := range m.Tools {
		parts[i] = t.Name + ": " + t.Description
	}
	return strings.Join(parts, "; ")
}

// skillDir is the folder of the skill in the install folder of the saved version of a, or "" when the version has no skill folder. A page app has no install: the service writes the files of its version there the first time a run needs its skill.
func (s *Service) skillDir(ctx context.Context, a App) string {
	folder := s.skillFolder(ctx, a.ArtifactID, a.InstalledVersion, a.Manifest)
	if folder == "" {
		return ""
	}
	dir := home.AppVersionDir(a.ArtifactID, a.InstalledVersion)
	if !isDir(dir) && !a.Manifest.HasCode() {
		s.filesMu.Lock()
		defer s.filesMu.Unlock()
		if !isDir(dir) {
			if err := s.unpackVersion(ctx, a, a.InstalledVersion); err != nil {
				s.log.WarnContext(ctx, "app skill folder", "artifact_id", a.ArtifactID, "err", err)
				return ""
			}
			keepFolders(a.ArtifactID, 1) // a page app keeps the version that a run reads only
		}
	}
	skill := filepath.Join(dir, filepath.FromSlash(strings.TrimSuffix(folder, "/")))
	if !isDir(skill) {
		return ""
	}
	return skill
}

// unpackVersion writes the files of version n of a into its install folder. It makes no venv.
func (s *Service) unpackVersion(ctx context.Context, a App, n int) error {
	id := a.ArtifactID
	files, err := s.files.Files(ctx, id, n)
	if err != nil {
		return err
	}
	return unpack(home.AppVersionDir(id, n), pathsOf(files), func(p string) (io.ReadCloser, error) {
		rc, _, err := s.files.OpenFile(ctx, id, n, p)
		return rc, err
	})
}

// Caller is who asks for a tool of an app: a person, the assistant, or a run of a job or of an agent. The run of a job or of an agent names the agent through JobID.
type Caller struct {
	Person      bool
	Name        string // the person of a paired phone; empty is the user of this machine
	Assistant   bool
	RunID       string
	JobID       string
	WorkspaceID string
	Schedule    string // the schedule of the app that Trebi runs
	// Chat is the AI of the chat of the app. Thread is its thread.
	Chat   bool
	Thread string
	// Viewer is who chats. Empty or owner is this machine. Each other value (tailnet:<login>, person:<name>, guest:<login>) can only read.
	Viewer string
	// Trace joins the log lines of a call. Empty makes one.
	Trace string
	// Events is the app that takes its own events.
	Events bool
}

// remote reports whether a viewer who is not the owner of this machine asks.
func (c Caller) remote() bool { return c.Viewer != "" && c.Viewer != ownerViewer }

// needsDeleteGrant reports whether c can delete data of an app only after a person allowed the app to do so: a run and a chat.
func (c Caller) needsDeleteGrant() bool {
	return !c.Person && !c.Assistant && c.Schedule == "" && !c.Events
}

// ToolLaunch is what starts one tool of an app. The CLI of the run runs Argv with Environ. Dir is the install folder of the version, the project of the tool. LaunchID names the end of the run.
type ToolLaunch struct {
	LaunchID string            `json:"launch_id"`
	Dir      string            `json:"dir"`
	Argv     []string          `json:"argv"`
	Env      map[string]string `json:"env"`
}

// Environ is the environment of the tool: the base env and the PATH of environ, and Env over them. No other variable of environ goes to the tool.
func (l ToolLaunch) Environ(environ []string) []string {
	base := protocol.BaseEnv(environ)
	for _, kv := range environ {
		if strings.HasPrefix(kv, "PATH=") {
			base = append(base, kv)
		}
	}
	return mergeEnv(base, l.Env)
}

// ToolEnd is the end of a tool run, as the CLI of the run reports it. Activities are the notes of the tool: lines of its stdout that are JSON objects with a string field activity.
type ToolEnd struct {
	LaunchID   string   `json:"launch_id"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	Activities []string `json:"activities,omitempty"`
}

// launchBook holds the launches of tools that did not end. A record lives as long as the token of its launch, and it answers one end.
type launchBook struct {
	mu   sync.Mutex
	byID map[string]launchRec
}

// launchRec is one launch of a tool that waits for its end.
type launchRec struct {
	ArtifactID, Name, Tool, Actor string
	Until                         time.Time
}

// put keeps a launch, and drops the launches that ended.
func (b *launchBook) put(id string, rec launchRec) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byID == nil {
		b.byID = map[string]launchRec{}
	}
	now := time.Now()
	for k, r := range b.byID {
		if now.After(r.Until) {
			delete(b.byID, k)
		}
	}
	b.byID[id] = rec
}

// take gives the launch id for the app and the tool, and ends it. ok is false for a launch that is unknown or that ended; a launch for another app or tool stays for its own end.
func (b *launchBook) take(id, artifactID, tool string, now time.Time) (launchRec, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rec, ok := b.byID[id]
	if !ok {
		return launchRec{}, false
	}
	if now.After(rec.Until) {
		delete(b.byID, id)
		return launchRec{}, false
	}
	if rec.ArtifactID != artifactID || rec.Tool != tool {
		return launchRec{}, false
	}
	delete(b.byID, id)
	return rec, true
}

// ToolLaunch prepares the run of a tool of an app for a caller. The caller is a person, the assistant, or a run of the owner agent or of an agent that a person added. The needs of the tool must be allowed: its secrets and the AI, and for a run or a chat, the delete of a destructive tool. The second result holds the values of the secrets that the tool reads. It goes to the redactor of the run and never on the wire. Errors: artifacts.ErrNotFound when the app is not there, or *NoToolError when the app has no such tool; ErrNotAllowed; ErrNeedsApproval; ErrApprovalDenied; *MissingSecretsError; artifacts.ErrNoUV; artifacts.ErrNoBun; *artifacts.InvalidError on the field install when the saved version is not installed.
func (s *Service) ToolLaunch(ctx context.Context, id, tool string, c Caller) (ToolLaunch, map[string]secrets.Secret, error) { //nolint:gocyclo // the checks of one launch in their order
	a, err := s.Get(ctx, id)
	if err != nil {
		return ToolLaunch{}, nil, err
	}
	var spec *Tool
	for i := range a.Manifest.Tools {
		if a.Manifest.Tools[i].Name == tool {
			spec = &a.Manifest.Tools[i]
			break
		}
	}
	if spec == nil {
		return ToolLaunch{}, nil, &NoToolError{App: a.Name, Tool: tool, Tools: toolNames(a.Manifest)}
	}
	actor, err := s.actor(ctx, a, c)
	if err != nil {
		return ToolLaunch{}, nil, err
	}
	if s.approvals != nil {
		need := Needs{Ask: a.Manifest.Capabilities.Ask, Secrets: a.Manifest.Secrets}
		if spec.Effect == EffectDestructive && c.needsDeleteGrant() {
			need.Destructive = []string{KindTool + "." + tool}
		}
		if err := s.approvals.Check(ctx, id, need); err != nil {
			return ToolLaunch{}, nil, err
		}
	}
	if s.sup == nil {
		return ToolLaunch{}, nil, fmt.Errorf("the tool %s of the app %s: the service has no supervisor", tool, a.Name)
	}
	if !installReady(a) {
		return ToolLaunch{}, nil, invalidInstall(installProblem(a))
	}
	tc, err := s.sup.tc.For(a.Manifest)
	if err == nil {
		err = tc.Ready(ctx, false)
	}
	if err != nil {
		return ToolLaunch{}, nil, err
	}
	dir := home.AppVersionDir(a.ArtifactID, a.InstalledVersion)
	until := time.Now().Add(toolLaunchLife)
	token := s.sup.tokens.MintUntil(a, a.InstalledVersion, until)
	o := EnvOpts{Tool: true, Token: token,
		Use: secrets.Use{RunID: c.RunID, JobID: c.JobID, WorkspaceID: c.WorkspaceID, Actor: actorPrefix + a.Name}}
	env, used, err := s.sup.Env(ctx, a, o)
	if err != nil {
		s.sup.tokens.Revoke(token)
		return ToolLaunch{}, nil, err
	}
	cmd, err := tc.Command(dir, nil, tc.ToolArgs(dir, a, *spec)...)
	if err != nil {
		s.sup.tokens.Revoke(token)
		return ToolLaunch{}, nil, err
	}
	launchID := strings.ToLower(ulid.Make().String())
	s.launches.put(launchID, launchRec{ArtifactID: id, Name: a.Name, Tool: tool, Actor: actor, Until: until})
	return ToolLaunch{LaunchID: launchID, Dir: dir, Argv: cmd.Args, Env: envMap(env)}, used, nil
}

// toolNames lists the tools of an app.
func toolNames(m Manifest) []string {
	out := make([]string, len(m.Tools))
	for i, t := range m.Tools {
		out[i] = t.Name
	}
	return out
}

// actor checks that c may use a, to run a tool or to reach its records, and gives the actor of the record: the name of the agent, person, or assistant. Errors: ErrNotAllowed.
func (s *Service) actor(ctx context.Context, a App, c Caller) (string, error) {
	if c.Chat {
		return chatActor, nil // Operations.Call checks what the chat can do
	}
	if c.Person {
		return cmp.Or(c.Name, personActor), nil
	}
	if c.Assistant {
		return assistantActor, nil
	}
	if c.Schedule != "" {
		return scheduleActor + c.Schedule, nil
	}
	if c.Events {
		return eventsActor, nil
	}
	agent, err := s.agentOf(ctx, c.JobID)
	if err != nil {
		return "", err
	}
	if agent == "" {
		return "", fmt.Errorf("the run of the job %s has no agent, so it %w %s", c.JobID, ErrNotAllowed, a.Name)
	}
	uses, err := s.usesAgent(ctx, a.ArtifactID, agent)
	if err != nil {
		return "", err
	}
	name := cmp.Or(s.ownerName(ctx, agent), agent)
	if !uses {
		return "", fmt.Errorf("agent %s %w %s; ask a person to add it", name, ErrNotAllowed, a.Name)
	}
	return name, nil
}

// ToolEnd records the end of a tool run that ToolLaunch made: one row of the activity for the run, and one row for each note of the tool, at most 20. A launch answers one end. Errors: artifacts.ErrNotFound when the launch is unknown or ended.
func (s *Service) ToolEnd(ctx context.Context, id, tool string, e ToolEnd) error {
	rec, ok := s.launches.take(e.LaunchID, id, tool, time.Now())
	if !ok {
		return fmt.Errorf("%w: no launch %s of the tool %s waits for an end", artifacts.ErrNotFound, e.LaunchID, tool)
	}
	if e.DurationMS < 0 {
		e.DurationMS = 0
	}
	took := durationText(time.Duration(e.DurationMS) * time.Millisecond)
	text := fmt.Sprintf("Ran %s (%s)", tool, took)
	if e.ExitCode != 0 {
		text = fmt.Sprintf("%s failed after %s", tool, took)
	}
	if err := s.RecordActivity(ctx, id, Activity{Kind: ActivityToolRun, Actor: rec.Actor, Text: text},
		map[string]any{"agent": rec.Actor, "tool": tool, "exit_code": e.ExitCode, "duration_ms": e.DurationMS}); err != nil {
		return err
	}
	return s.addNotes(ctx, id, tool, rec, e.Activities)
}

// addNotes adds the notes of one tool run to the activity of an app, at most 20.
func (s *Service) addNotes(ctx context.Context, id, tool string, rec launchRec, notes []string) error {
	for _, note := range notes[:min(len(notes), maxToolNotes)] {
		if note == "" {
			continue
		}
		if s.sup != nil && !s.sup.notes.allow(id, time.Now()) {
			break // the notes of an app have a limit per hour, as the notes of its service
		}
		if err := s.RecordActivity(ctx, id, Activity{Kind: ActivityNote, Actor: rec.Name, Text: note},
			map[string]any{"agent": rec.Actor, "tool": tool}); err != nil {
			return err
		}
	}
	return nil
}

// durationText is a time as a line of the activity shows it: "0.4 s", "2 s", "45 s", "1m 20s", "1h 05m". A negative time reads as zero.
func durationText(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < 10*time.Second:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", d.Seconds()), ".0") + " s"
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d/time.Minute), int(d/time.Second)%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d/time.Hour), int(d/time.Minute)%60)
}

// envMap turns an environment list into a map.
func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}
