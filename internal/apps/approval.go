package apps

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Needs is what a version of an app asks for. Connection operations are not
// in it: they are the access rows of the artifact.
type Needs struct {
	// Service is "", on_demand, or always. A service that runs always is
	// wider than one that starts on demand.
	Service string   `json:"service,omitempty"`
	Network bool     `json:"network,omitempty"`
	Ask     bool     `json:"ask,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
	// Notify is the sorted targets of the notices of the app.
	Notify []string `json:"notify,omitempty"`
	// Chat is the chat with the AI.
	Chat *ChatNeed `json:"chat,omitempty"`
	// Destructive is the sorted ids of the operations that delete data.
	Destructive []string `json:"destructive,omitempty"`
	// titles names the ids of Destructive in Lines.
	titles map[string]string
	// Events is the sorted patterns of the events of other apps and of runs.
	Events []string `json:"events,omitempty"`
	// appTitles names the apps of Events in Lines.
	appTitles map[string]string
	// Migration is a change of the stored records that loses or renames data.
	Migration *MigrationNeed `json:"migration,omitempty"`
}

// ChatNeed is what a person allows for the chat of an app. Agent names the agent that sets the choice.
type ChatNeed struct {
	Harnesses []string  `json:"harnesses"`
	Models    []string  `json:"models,omitempty"`
	Tools     ChatTools `json:"tools"`
	Network   bool      `json:"network,omitempty"`
	Agent     string    `json:"agent,omitempty"`
}

// agentLoader reads the choice of an agent. *workspaces.Service implements it.
type agentLoader interface {
	JobByName(ctx context.Context, workspaceID, name string) (*workspaces.JobRow, error)
	Load(ctx context.Context, row workspaces.JobRow) (*job.Job, error)
}

// MigrationNeed is one change of the tables that a person must allow. Hash names the change.
type MigrationNeed struct {
	Hash  string   `json:"hash"`
	Steps []string `json:"steps"`
}

// migrationPlanner plans and applies the changes of the tables of an app. *Records implements it.
type migrationPlanner interface {
	MigrationNeed(ctx context.Context, artifactID string, m Manifest) (*MigrationNeed, error)
	Migrate(ctx context.Context, a App) error
	// CloseNetwork closes the live sockets of the viewers of the private network.
	CloseNetwork(artifactID string)
}

// ApprovalState is how far the approval of an app is. The empty state is an
// app that nobody was asked about.
type ApprovalState string

// Approval is the approval of an app as the pages and the tools read it.
// Missing and Lines are against the newest version. Lines are the lines of
// the Inbox item: what waits for a person, or what a person denied.
type Approval struct {
	ArtifactID       string            `json:"artifact_id"`
	State            ApprovalState     `json:"state"`
	Granted          Needs             `json:"granted"`
	Requested        Needs             `json:"requested"`
	Missing          Needs             `json:"missing"`
	Lines            []string          `json:"lines"`
	Operations       []artifacts.Grant `json:"operations,omitempty"` // the connection operations that wait
	RequestedVersion int               `json:"requested_version,omitempty"`
	DecidedBy        string            `json:"decided_by,omitempty"`
	DecidedAt        *time.Time        `json:"decided_at,omitempty"`
	Revision         int64             `json:"revision"`
}

// DecideOpts is one decision of a person. By names who decided. The default is the user.
type DecideOpts struct {
	Allow bool
	By    string
}

// approvalRecord is one row of app_approvals.
type approvalRecord struct {
	state              ApprovalState
	granted, requested Needs
	requestedVersion   int
	decidedBy          string
	decidedAt          *time.Time
	revision           int64
}

// approvalAttrs are the attrs of the two events of an approval.
type approvalAttrs struct {
	Workspace string        `json:"workspace"`
	State     ApprovalState `json:"state"`
	Version   int           `json:"version"`
	DecidedBy string        `json:"decided_by,omitempty"`
}

// accessBook reads and decides the connection operations of an artifact, and reads the artifact and its owner. *artifacts.Service implements it.
type accessBook interface {
	Access(ctx context.Context, id string) ([]artifacts.Grant, error)
	DecideAccess(ctx context.Context, id string, o artifacts.DecideAccessOpts) ([]artifacts.Grant, error)
	Get(ctx context.Context, id string) (artifacts.Artifact, error)
	Version(ctx context.Context, id string, n int) (artifacts.Version, error)
	Files(ctx context.Context, id string, n int) ([]core.File, error)
	OwnerAgent(ctx context.Context, a *artifacts.Artifact) string
}

// reviewReader gives the newest review of the files of a version, or nil, and the line about it. *Reviews implements it.
type reviewReader interface {
	Latest(ctx context.Context, artifactID, filesSHA string) (*Review, error)
	line(r *Review) string
}

// raiser raises, changes, and resolves Inbox items, and gives the display name of a job or an agent. *alerts.Service implements it.
type raiser interface {
	Raise(ctx context.Context, o alerts.RaiseOpts) (string, error)
	SetBody(ctx context.Context, kind alerts.Kind, subject, body string) error
	ResolveSubject(ctx context.Context, subject, reason string) error
	OwnerTitle(ctx context.Context, workspaceID, name string) string
}

// refresher asks the gate of a service again. *Supervisor implements it.
type refresher interface {
	Refresh(ctx context.Context, artifactID string)
}

// appReader reads the apps. *Service implements it.
type appReader interface {
	Get(ctx context.Context, artifactID string) (App, error)
	List(ctx context.Context, o ListOpts) ([]App, string, error)
}

// Approvals asks a person before the first start of a service of an app, before the app opens on the private network, and when a version asks for more. It is the gate of the supervisor. The listener asks it before an answer on the private network.
type Approvals struct {
	st     *store.Store
	book   accessBook
	alerts raiser
	apps   appReader
	sup    refresher // nil: a decision does not reach the supervisor
	now    func() time.Time
	log    *slog.Logger

	tables migrationPlanner // nil: no app has records
	agents agentLoader      // nil: the chat of an app that names an agent has no AI program
	review reviewReader     // nil: the question has no line about the review
}

// The states of an approval.
const (
	ApprovalNone    ApprovalState = ""
	ApprovalPending ApprovalState = "pending"
	ApprovalAllowed ApprovalState = "allowed"
	ApprovalDenied  ApprovalState = "denied"
)

// The lines of the Inbox item, the names of its item and its events, and the read of its row.
const (
	lineAlways   = "Runs on this machine all the time"
	lineOnDemand = "Starts when someone opens it"
	lineNetwork  = "Opens on your private network"
	lineSecret   = "Uses the secret "
	lineAsk      = "Can ask the AI questions"

	lineChat        = "Can chat with the AI"
	lineChatRead    = "The AI in the chat can read the data of this app"
	lineChatChange  = "The AI in the chat can read and change the data of this app. It asks first."
	lineChatNetwork = "People on your private network can chat with the AI"

	lineNotify      = "Send notices to: "
	lineMigration   = "Change the stored records: "
	lineDestructive = "Agents and the chat can delete data with: "
	lineEvents      = "See: "
	lineReview      = "Security review: "

	approvalSubject = "app/"
	approvalEntity  = "app"
	topicRequested  = "app.approval_requested"
	topicDecided    = "app.approval_decided"

	approvalUpsert = `INSERT INTO app_approvals (artifact_id, state, granted_json, requested_json, requested_version, decided_by, decided_at, revision, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?) ON CONFLICT (artifact_id) DO UPDATE SET state=excluded.state, granted_json=excluded.granted_json,
		requested_json=excluded.requested_json, requested_version=excluded.requested_version, decided_by=excluded.decided_by, decided_at=excluded.decided_at,
		revision=excluded.revision, updated_at=excluded.updated_at`
	approvalUpdate = `UPDATE app_approvals SET state=?, granted_json=?, decided_by=?, decided_at=?, revision=?, updated_at=?
		WHERE artifact_id=? AND revision=?`
	approvalSelect = `SELECT state, granted_json, requested_json, requested_version, decided_by, decided_at, revision FROM app_approvals WHERE artifact_id=?`
)

var (
	// ErrApprovalDenied is a check of a part of an app that a person denied.
	ErrApprovalDenied = errors.New("a person did not allow this app")
	// errApprovalJSON says that a stored grant or request does not parse.
	errApprovalJSON = errors.New("app approval: a stored grant or request is not valid JSON")

	_ Gate = (*Approvals)(nil)
)

// NewApprovals makes the approvals. A decision reaches no supervisor until WithRefresher.
func NewApprovals(st *store.Store, book accessBook, a raiser, apps appReader) *Approvals {
	return &Approvals{st: st, book: book, alerts: a, apps: apps, now: func() time.Time { return time.Now().UTC() },
		log: slog.Default().With("source", "apps")}
}

// WithRefresher sets the supervisor that asks its gate again after a decision.
func (s *Approvals) WithRefresher(r refresher) *Approvals {
	s.sup = r
	return s
}

// WithMigrations adds the changes of the record tables to what a person allows.
func (s *Approvals) WithMigrations(p migrationPlanner) *Approvals {
	s.tables = p
	return s
}

// WithAgents reads the choice of the agent that a chat names.
func (s *Approvals) WithAgents(a agentLoader) *Approvals {
	s.agents = a
	return s
}

// WithReviews wires the security reviews. The question for an app on the private network then has one line with the state of its review. The review never decides.
func (s *Approvals) WithReviews(r reviewReader) *Approvals {
	s.review = r
	return s
}

// ChatAllowed gives nil when a person allowed the chat of the app, and with network also its chat on the private network. A new AI program of the agent of the chat asks again. Errors: ErrNeedsApproval, ErrApprovalDenied, artifacts.ErrNotFound, store errors.
func (s *Approvals) ChatAllowed(ctx context.Context, artifactID string, network bool) error {
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	check := func() error {
		need, err := s.needs(ctx, artifactID, a.Workspace, a.Version, a.Manifest)
		if err != nil {
			return err
		}
		if need.Chat == nil {
			return ErrNeedsApproval
		}
		want := *need.Chat
		want.Network = network
		return s.Check(ctx, artifactID, Needs{Chat: &want})
	}
	err = check()
	if errors.Is(err, ErrNeedsApproval) && a.Manifest.Capabilities.Chat != nil && a.Manifest.Capabilities.Chat.Agent != "" {
		s.askAgain(ctx, a)
		err = check()
	}
	return err
}

// Get gives the approval of an app. An app that nobody was asked about gives the empty state and an empty grant. Errors: artifacts.ErrNotFound, store errors.
func (s *Approvals) Get(ctx context.Context, artifactID string) (Approval, error) {
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return Approval{}, err
	}
	rec, err := s.record(ctx, artifactID)
	if err != nil {
		return Approval{}, err
	}
	ap := rec.view(artifactID)
	need, err := s.needs(ctx, artifactID, a.Workspace, a.Version, a.Manifest)
	if err != nil {
		return Approval{}, err
	}
	ap.Missing = need.Missing(rec.granted)
	ap.Lines = ap.Missing.Lines()
	if ap.Operations, err = s.pending(ctx, artifactID); err != nil {
		return Approval{}, err
	}
	return ap, nil
}

// Granted gives what a person allowed for the app, and the state of its approval. An app that nobody was asked about gives an empty grant. Errors: store errors.
func (s *Approvals) Granted(ctx context.Context, artifactID string) (Needs, ApprovalState, error) {
	rec, err := s.record(ctx, artifactID)
	if err != nil {
		return Needs{}, ApprovalNone, err
	}
	return rec.granted, rec.state, nil
}

// Check gives nil when a person allowed each part of need, ErrApprovalDenied when the approval is denied, and else ErrNeedsApproval. The listener asks before an answer on the private network. A tool asks before its run. Errors: store errors.
func (s *Approvals) Check(ctx context.Context, artifactID string, need Needs) error {
	rec, err := s.record(ctx, artifactID)
	if err != nil {
		return err
	}
	if need.Missing(rec.granted).Empty() {
		return nil
	}
	if rec.state == ApprovalDenied {
		return ErrApprovalDenied
	}
	return ErrNeedsApproval
}

// CanStart is the gate of the supervisor: a service starts when a person allowed each need of the app. The private network is not a need of a start: a start is not an exposure.
func (s *Approvals) CanStart(ctx context.Context, a App) error {
	need, err := s.needs(ctx, a.ArtifactID, a.Workspace, a.Version, a.Manifest)
	if err != nil {
		return err
	}
	// A start gives no chat and no delete: ChatAllowed is the gate of the chat, and a call is the gate of a delete.
	need.Network, need.Chat, need.Destructive = false, nil, nil
	return s.Check(ctx, a.ArtifactID, need)
}

// Saved is the approval step of a save of an app. Activate calls it after the commit and the install, and before the supervisor reloads. A save of a person allows the version: it needs no question. A save of an agent asks nothing when each need of the version is allowed or was asked about already, and no connection operation waits. Else the approval is pending, the Inbox item asks the person, and the supervisor asks its gate again: a service that sleeps then shows that it waits, and a service that runs stops, as a reload makes it stop. It starts no service: the reload that follows asks the gate. Errors: store errors. A raise that fails is logged, and the approval stays pending.
func (s *Approvals) Saved(ctx context.Context, a artifacts.Artifact, v artifacts.Version, m Manifest) error {
	rec, err := s.record(ctx, a.ID)
	if err != nil {
		return err
	}
	need, err := s.needs(ctx, a.ID, a.Workspace, v.N, m)
	if err != nil {
		return err
	}
	first, waits := rec.state == ApprovalNone, rec.state == ApprovalPending
	if v.OriginKind == artifacts.OriginUser {
		rec.requested, rec.requestedVersion = need, v.N
		if err := s.put(ctx, a.ID, a.Workspace, rec.decide(true, artifacts.OriginUser, s.now()), topicDecided); err != nil {
			return err
		}
		if waits {
			s.resolve(ctx, a.ID) // the question of an agent closes when a person saves
		}
		return nil
	}
	ops, err := s.pending(ctx, a.ID)
	if err != nil {
		return err
	}
	// The question is for what the person neither allowed nor heard about: the last version that asked covers its own needs.
	if need.Missing(rec.granted.Union(rec.requested)).Empty() && len(ops) == 0 {
		if waits {
			return s.ReviewEnded(ctx, a.ID) // the question is now about other files
		}
		return nil
	}
	rec.state, rec.requested, rec.requestedVersion, rec.decidedBy, rec.decidedAt, rec.revision = ApprovalPending, need, v.N, "", nil, rec.revision+1
	if err := s.put(ctx, a.ID, a.Workspace, rec, topicRequested); err != nil {
		return err
	}
	// The item lists all that an allow gives: each need that the grant does not cover.
	missing := need.Missing(rec.granted)
	ap := rec.view(a.ID)
	ap.Missing, ap.Lines, ap.Operations = missing, missing.Lines(), ops
	s.raise(ctx, a, ap, v.N, m, first)
	if s.sup != nil {
		// The service takes the state of the question at once: a reload asks the gate only for a service that runs.
		s.sup.Refresh(ctx, a.ID)
	}
	return nil
}

// ReviewEnded writes the text of the open question again, with the state of the review of the newest version. It changes nothing for an app that does not wait for a person. Errors: artifacts.ErrNotFound, store errors.
func (s *Approvals) ReviewEnded(ctx context.Context, artifactID string) error {
	if rec, err := s.record(ctx, artifactID); err != nil || rec.state != ApprovalPending {
		return err
	}
	ap, err := s.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	return s.alerts.SetBody(ctx, alerts.KindAppApproval, ApprovalSubject(artifactID), s.body(ctx, ap, a.Version, a.Manifest))
}

// Decide lets a person allow or deny the approval of an app. An allow adds what the version asked for to the grant. A deny keeps the grant. The connection operations that wait get the same decision. The Inbox item closes, and the supervisor asks its gate again. Errors: artifacts.ErrNotFound; *artifacts.InvalidError when nothing waits for a decision.
func (s *Approvals) Decide(ctx context.Context, artifactID string, o DecideOpts) (Approval, error) {
	a, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return Approval{}, err
	}
	rec, err := s.record(ctx, artifactID)
	if err != nil {
		return Approval{}, err
	}
	if rec.state != ApprovalPending {
		return Approval{}, nothingPending()
	}
	rec = rec.decide(o.Allow, cmp.Or(o.By, artifacts.OriginUser), s.now())
	granted, _, decided, err := rec.columns()
	if err != nil {
		return Approval{}, err
	}
	ts := s.now().UTC().Format(time.RFC3339Nano)
	// The row must still be at the revision that this call read: a decision that landed first makes this one invalid.
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, approvalUpdate, rec.state, granted, rec.decidedBy, decided, rec.revision, ts, artifactID, rec.revision-1)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n == 0 {
			return nothingPending()
		}
		return err
	}, approvalEvent(artifactID, a.Workspace, topicDecided, rec))
	if err != nil {
		return Approval{}, err
	}
	if ops, err := s.pending(ctx, artifactID); err != nil {
		return Approval{}, err
	} else if len(ops) > 0 {
		if _, err := s.book.DecideAccess(ctx, artifactID, artifacts.DecideAccessOpts{Allow: o.Allow, By: rec.decidedBy, App: true}); err != nil {
			return Approval{}, err
		}
	}
	s.resolve(ctx, artifactID)
	// A deny keeps the grant, so the app can stay on the private network.
	if s.tables != nil && !o.Allow && s.Check(ctx, artifactID, Needs{Network: true}) != nil {
		s.tables.CloseNetwork(artifactID)
	}
	if s.tables != nil && o.Allow && rec.requested.Migration != nil {
		// The change must land also when the call ends. Migrate logs a failure.
		_ = s.tables.Migrate(context.WithoutCancel(ctx), a)
	}
	if s.sup != nil {
		s.sup.Refresh(ctx, artifactID)
	}
	return s.Get(ctx, artifactID)
}

// Reconcile asks again for each app whose newest version needs more than a person allowed, while no question waits and nobody denied it. The daemon calls it at its start. It reaches the apps that a save made before the approvals were wired, and a save whose question was not written. Only a store error is an error.
func (s *Approvals) Reconcile(ctx context.Context) error {
	for cursor := ""; ; {
		list, next, err := s.apps.List(ctx, ListOpts{Limit: maxListLimit, Cursor: cursor})
		if err != nil {
			return err
		}
		for _, a := range list {
			if err := ctx.Err(); err != nil {
				return err
			}
			s.askAgain(ctx, a)
		}
		if next == "" {
			return nil
		}
		cursor = next
	}
}

// agentChoice is the AI program, model, and effort of an agent.
func (s *Approvals) agentChoice(ctx context.Context, workspaceID, name string) (core.ChatChoice, error) {
	if s.agents == nil {
		return core.ChatChoice{}, fmt.Errorf("%w: no agents", artifacts.ErrUnavailable)
	}
	row, err := s.agents.JobByName(ctx, workspaceID, name)
	if err != nil {
		return core.ChatChoice{}, fmt.Errorf("%w: the agent %s of the chat: %w", artifacts.ErrUnavailable, name, err)
	}
	j, err := s.agents.Load(ctx, *row)
	if j == nil {
		return core.ChatChoice{}, fmt.Errorf("%w: the agent %s of the chat: %w", artifacts.ErrUnavailable, name, err)
	}
	c := j.Choice(nil)
	return core.ChatChoice{Harness: c.Harness, Model: c.Model, Effort: c.Effort}, nil
}

// needs is what a version asks for: the needs of its description and of its api.json, and the change of its tables.
func (s *Approvals) needs(ctx context.Context, artifactID, workspaceID string, version int, m Manifest) (Needs, error) {
	n := m.Needs()
	if m.Service != nil {
		api, err := versionAPI(artifactID, version)
		if err != nil {
			return n, err
		}
		n.destroys(api)
	}
	if len(n.Events) > 0 {
		if err := s.eventNeeds(ctx, artifactID, workspaceID, &n); err != nil {
			return n, err
		}
	}
	if n.Chat != nil && n.Chat.Agent != "" {
		// An agent that does not load has no AI program; the chat then gives unavailable.
		if c, err := s.agentChoice(ctx, workspaceID, n.Chat.Agent); err == nil {
			n.Chat.Harnesses = []string{c.Harness}
		}
	}
	if s.tables == nil {
		return n, nil
	}
	var err error
	n.Migration, err = s.tables.MigrationNeed(ctx, artifactID, m)
	return n, err
}

// eventNeeds drops the events of the app itself, and reads the titles of the other apps.
func (s *Approvals) eventNeeds(ctx context.Context, artifactID, workspaceID string, n *Needs) error {
	self, err := s.apps.Get(ctx, artifactID)
	if err != nil {
		return err
	}
	n.Events = slices.DeleteFunc(n.Events, func(p string) bool { return ownEvent(p, self.Name) })
	list, _, err := s.apps.List(ctx, ListOpts{Workspace: workspaceID, Limit: maxListLimit})
	if err != nil {
		return err
	}
	n.appTitles = map[string]string{}
	for _, a := range list {
		n.appTitles[a.Name] = a.Manifest.Title
	}
	return nil
}

// askAgain asks for an app whose approval is neither pending nor denied. A store error is logged, and the start goes on.
func (s *Approvals) askAgain(ctx context.Context, a App) {
	fail := func(err error) {
		s.log.WarnContext(ctx, "app approval reconcile", "artifact_id", a.ArtifactID, "err", err)
	}
	if s.tables != nil {
		// A stop of Trebi can leave a change that did not apply. Migrate logs a failure, and refuses what nobody allowed.
		_ = s.tables.Migrate(ctx, a)
	}
	rec, err := s.record(ctx, a.ArtifactID)
	if err != nil {
		fail(err)
		return
	}
	if rec.state == ApprovalPending || rec.state == ApprovalDenied {
		return
	}
	ops, err := s.pending(ctx, a.ArtifactID)
	if err != nil {
		fail(err)
		return
	}
	need, err := s.needs(ctx, a.ArtifactID, a.Workspace, a.Version, a.Manifest)
	if err != nil {
		fail(err)
		return
	}
	if need.Missing(rec.granted).Empty() && len(ops) == 0 {
		return
	}
	art, err := s.book.Get(ctx, a.ArtifactID)
	if err != nil {
		fail(err)
		return
	}
	v, err := s.book.Version(ctx, a.ArtifactID, a.Version)
	if err != nil {
		fail(err)
		return
	}
	if err := s.Saved(ctx, art, v, a.Manifest); err != nil {
		fail(err)
	}
}

// record reads the row of the approval of an app. An app with no row gives the empty record. Errors: store errors.
func (s *Approvals) record(ctx context.Context, artifactID string) (approvalRecord, error) {
	rec, err := scanApproval(s.st.DB().QueryRowContext(ctx, approvalSelect, artifactID))
	if errors.Is(err, sql.ErrNoRows) {
		return approvalRecord{}, nil
	}
	return rec, err
}

// pending lists the connection operations of the app that wait for a person.
func (s *Approvals) pending(ctx context.Context, artifactID string) ([]artifacts.Grant, error) {
	grants, err := s.book.Access(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if ops := slices.DeleteFunc(grants, func(g artifacts.Grant) bool { return g.State != artifacts.AccessPending }); len(ops) > 0 {
		return ops, nil
	}
	return nil, nil // nil, not an empty list: the wire leaves the key out
}

// put writes the row of an approval and its event on the bus in one transaction.
func (s *Approvals) put(ctx context.Context, id, workspace string, rec approvalRecord, topic string) error {
	granted, requested, decided, err := rec.columns()
	if err != nil {
		return err
	}
	ts := s.now().UTC().Format(time.RFC3339Nano)
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, approvalUpsert, id, rec.state, granted, requested, rec.requestedVersion, rec.decidedBy, decided, rec.revision, ts, ts)
		return err
	}, approvalEvent(id, workspace, topic, rec))
	return err
}

// body is the text of the question about version n: a line for each need and each connection operation that waits, and the state of the review of an app on the private network.
func (s *Approvals) body(ctx context.Context, ap Approval, n int, m Manifest) string {
	lines := append(slices.Clone(ap.Lines), operationLines(ap.Operations)...)
	if s.review != nil && m.Access == AccessPrivateNetwork {
		var r *Review
		files, err := s.book.Files(ctx, ap.ArtifactID, n)
		if err == nil {
			r, err = s.review.Latest(ctx, ap.ArtifactID, artifacts.FilesSum(files))
		}
		if err == nil {
			lines = append(lines, s.review.line(r))
		} else {
			s.log.WarnContext(ctx, "app approval review", "artifact_id", ap.ArtifactID, "err", err)
		}
	}
	return strings.Join(lines, "\n")
}

// raise raises the Inbox item of the pending approval of version n. A raise that fails is logged: the approval stays pending.
func (s *Approvals) raise(ctx context.Context, a artifacts.Artifact, ap Approval, n int, m Manifest, first bool) {
	opts := alerts.RaiseOpts{Kind: alerts.KindAppApproval, Subject: ApprovalSubject(a.ID), WorkspaceID: a.Workspace,
		Title: s.title(ctx, a, m, first), Body: s.body(ctx, ap, n, m), Actions: alerts.AppApprovalActions(a.ID, m.Service != nil)}
	if a.OwnerKind != artifacts.OwnerAssistant {
		opts.JobID = a.OwnerID
		opts.For.Agent = a.OwnerID
	}
	if _, err := s.alerts.Raise(ctx, opts); err != nil {
		s.log.WarnContext(ctx, "app approval item", "artifact_id", a.ID, "err", err)
	}
}

// resolve closes the Inbox item of the app when it is open.
func (s *Approvals) resolve(ctx context.Context, id string) {
	if err := s.alerts.ResolveSubject(ctx, ApprovalSubject(id), "decided"); err != nil {
		s.log.WarnContext(ctx, "app approval resolve", "artifact_id", id, "err", err)
	}
}

// title is the title of the Inbox item. A first approval names the agent and what the app wants. A later version names the app.
func (s *Approvals) title(ctx context.Context, a artifacts.Artifact, m Manifest, first bool) string {
	if !first {
		return m.Title + " asks for more"
	}
	who := s.who(ctx, a)
	switch {
	case m.Service != nil:
		return who + " wants to start a new app"
	case m.Access == AccessPrivateNetwork:
		return who + " wants to share " + m.Title + " on your private network"
	}
	return who + " wants to add a new app"
}

// who names the owner of the app as a person reads it: the display name of the agent, else the name of the agent with a capital first letter. An app of the assistant gives "The assistant".
func (s *Approvals) who(ctx context.Context, a artifacts.Artifact) string {
	agent := s.book.OwnerAgent(ctx, &a)
	if agent == "" {
		return "The assistant"
	}
	if title := s.alerts.OwnerTitle(ctx, a.Workspace, agent); title != "" && title != agent {
		return title
	}
	return strings.ToUpper(agent[:1]) + agent[1:]
}

// ownerName is who inside a sentence, for the app artifactID. No approvals and an app that is gone give "the assistant".
func (s *Approvals) ownerName(ctx context.Context, artifactID string) string {
	if s != nil {
		if a, err := s.book.Get(ctx, artifactID); err == nil && s.book.OwnerAgent(ctx, &a) != "" {
			return s.who(ctx, a)
		}
	}
	return "the assistant"
}

// Missing gives the part of n that granted does not cover. A service that runs always covers a service that starts on demand. The reverse is not so.
func (n Needs) Missing(granted Needs) Needs {
	var out Needs
	if serviceRank(n.Service) > serviceRank(granted.Service) {
		out.Service = n.Service
	}
	out.Network = n.Network && !granted.Network
	out.Ask = n.Ask && !granted.Ask
	for _, name := range n.Secrets {
		if !slices.Contains(granted.Secrets, name) {
			out.Secrets = append(out.Secrets, name)
		}
	}
	if !slices.Contains(granted.Notify, targetEveryone) { // everyone covers each target
		for _, t := range n.Notify {
			if !slices.ContainsFunc(granted.Notify, func(g string) bool { return strings.EqualFold(g, t) }) {
				out.Notify = append(out.Notify, t)
			}
		}
	}
	out.Chat = n.Chat.missing(granted.Chat)
	for _, p := range n.Events {
		if !slices.Contains(granted.Events, p) {
			out.Events, out.appTitles = append(out.Events, p), n.appTitles
		}
	}
	for _, id := range n.Destructive {
		if !slices.Contains(granted.Destructive, id) {
			out.Destructive, out.titles = append(out.Destructive, id), n.titles
		}
	}
	if n.Migration != nil && (granted.Migration == nil || granted.Migration.Hash != n.Migration.Hash) {
		out.Migration = n.Migration
	}
	return out
}

// Empty reports whether n asks for nothing.
func (n Needs) Empty() bool {
	return n.Service == "" && !n.Network && !n.Ask && len(n.Secrets) == 0 && len(n.Notify) == 0 && n.Chat == nil && len(n.Destructive) == 0 && len(n.Events) == 0 && n.Migration == nil
}

// GrantsNetwork reports whether a person allowed the app to open on the private network. With no approval, the app does not open there.
func (a *Approval) GrantsNetwork() bool {
	return a != nil && a.Granted.Network
}

// Union is the widest of n and o: the wider service, and each part that one of them has.
func (n Needs) Union(o Needs) Needs {
	out := n
	if serviceRank(o.Service) > serviceRank(n.Service) {
		out.Service = o.Service
	}
	out.Network = n.Network || o.Network
	out.Ask = n.Ask || o.Ask
	out.Secrets = append(slices.Clone(n.Secrets), o.Missing(n).Secrets...)
	out.Notify = notifyTargets(append(slices.Clone(n.Notify), o.Notify...))
	out.Chat = n.Chat.union(o.Chat)
	out.Destructive = appendNew(slices.Clone(n.Destructive), o.Destructive...)
	slices.Sort(out.Destructive)
	out.Events = appendNew(slices.Clone(n.Events), o.Events...)
	slices.Sort(out.Events)
	out.Migration = cmp.Or(o.Migration, n.Migration) // the later change wins
	return out
}

// Lines are the lines of the Inbox item for what n asks for. Connection operations have their own lines.
func (n Needs) Lines() []string {
	lines := []string{}
	switch n.Service {
	case string(StartAlways):
		lines = append(lines, lineAlways)
	case string(StartOnDemand):
		lines = append(lines, lineOnDemand)
	}
	if n.Network {
		lines = append(lines, lineNetwork)
	}
	for _, name := range n.Secrets {
		lines = append(lines, lineSecret+name)
	}
	if n.Ask {
		lines = append(lines, lineAsk)
	}
	if len(n.Notify) > 0 {
		lines = append(lines, lineNotify+notifyWords(n.Notify))
	}
	if n.Chat != nil {
		lines = append(lines, n.Chat.lines()...)
	}
	if len(n.Events) > 0 {
		lines = append(lines, eventLines(n.Events, n.appTitles))
	}
	if len(n.Destructive) > 0 {
		names := make([]string, len(n.Destructive))
		for i, id := range n.Destructive {
			names[i] = cmp.Or(n.titles[id], id)
		}
		lines = append(lines, lineDestructive+strings.Join(names, ", "))
	}
	if n.Migration != nil {
		for _, step := range n.Migration.Steps {
			lines = append(lines, lineMigration+step)
		}
	}
	return lines
}

// Needs is what a version of the app asks for: its service, the private network, the AI, its secrets, and its notices.
func (m Manifest) Needs() Needs {
	n := Needs{Network: m.Access == AccessPrivateNetwork, Ask: m.Capabilities.Ask}
	if c := m.Capabilities.Chat; c != nil {
		chat := &ChatNeed{Harnesses: []string{}, Tools: cmp.Or(c.Tools, ChatToolsNone), Network: c.Network, Agent: c.Agent}
		for _, o := range c.Options {
			chat.Harnesses = append(chat.Harnesses, o.Harness)
			chat.Models = appendNew(chat.Models, o.Models...)
		}
		n.Chat = chat
	}
	if m.Service != nil {
		n.Service = cmp.Or(string(m.Service.Start), string(StartOnDemand))
	}
	for _, name := range m.Secrets {
		if !slices.Contains(n.Secrets, name) {
			n.Secrets = append(n.Secrets, name)
		}
	}
	if spec := m.Capabilities.Notify; spec != nil {
		n.Notify = slices.Clone(spec.To)
	}
	for _, r := range m.Reminders {
		n.Notify = append(n.Notify, r.To)
	}
	n.Notify = notifyTargets(n.Notify)
	n.destroys(append(recordOperations(m.Records), m.toolOperations()...))
	for _, o := range m.On {
		n.Events = appendNew(n.Events, o.Events...)
	}
	slices.Sort(n.Events)
	return n
}

// missing is the part of n that granted does not cover, or nil. A new model names the AI programs of n.
func (n *ChatNeed) missing(granted *ChatNeed) *ChatNeed {
	if n == nil || granted == nil {
		return n
	}
	out := &ChatNeed{Harnesses: []string{}, Network: n.Network && !granted.Network, Agent: n.Agent}
	for _, h := range n.Harnesses {
		if !slices.Contains(granted.Harnesses, h) {
			out.Harnesses = append(out.Harnesses, h)
		}
	}
	for _, id := range n.Models {
		if !slices.Contains(granted.Models, id) {
			out.Models = append(out.Models, id)
		}
	}
	if chatRank(n.Tools) > chatRank(granted.Tools) {
		out.Tools = n.Tools
	}
	if len(out.Harnesses) == 0 && len(out.Models) > 0 {
		out.Harnesses = n.Harnesses
	}
	if len(out.Harnesses) == 0 && out.Tools == "" && !out.Network {
		return nil
	}
	return out
}

// union is the widest of n and o.
func (n *ChatNeed) union(o *ChatNeed) *ChatNeed {
	if n == nil {
		return o
	}
	if o == nil {
		return n
	}
	out := &ChatNeed{Harnesses: appendNew(slices.Clone(n.Harnesses), o.Harnesses...), Models: appendNew(slices.Clone(n.Models), o.Models...),
		Tools: n.Tools, Network: n.Network || o.Network, Agent: cmp.Or(o.Agent, n.Agent)}
	if chatRank(o.Tools) > chatRank(n.Tools) {
		out.Tools = o.Tools
	}
	return out
}

func (n ChatNeed) lines() []string {
	var lines []string
	if len(n.Harnesses) > 0 || n.Tools == ChatToolsNone {
		line := lineChat
		names := make([]string, len(n.Harnesses))
		for i, h := range n.Harnesses {
			names[i] = chatLabel(h)
		}
		if len(names) > 0 {
			line += ": " + strings.Join(names, ", ")
		}
		if len(n.Models) > 0 {
			models := make([]string, len(n.Models))
			for i, id := range n.Models {
				models[i] = modelLabel(n.Harnesses, id)
			}
			line += " (" + strings.Join(models, ", ") + ")"
		}
		lines = append(lines, line)
	}
	switch n.Tools {
	case ChatToolsRead:
		lines = append(lines, lineChatRead)
	case ChatToolsChange:
		lines = append(lines, lineChatChange)
	}
	if n.Network {
		lines = append(lines, lineChatNetwork)
	}
	return lines
}

// destroys adds the destructive operations of ops.
func (n *Needs) destroys(ops []Operation) {
	for _, op := range ops {
		if op.Effect != EffectDestructive {
			continue
		}
		if n.titles == nil {
			n.titles = map[string]string{}
		}
		n.titles[op.ID] = op.Title
		n.Destructive = appendNew(n.Destructive, op.ID)
	}
	slices.Sort(n.Destructive)
}

// view maps the record to the wire shape. Missing and Lines are set against the newest version by the caller.
func (r approvalRecord) view(id string) Approval {
	return Approval{ArtifactID: id, State: r.state, Granted: r.granted, Requested: r.requested, Lines: []string{},
		RequestedVersion: r.requestedVersion, DecidedBy: r.decidedBy, DecidedAt: r.decidedAt, Revision: r.revision}
}

// decide is the record after a person allows or denies it. An allow adds what the version asked for to the grant. A deny keeps the grant. The revision is one more.
func (r approvalRecord) decide(allow bool, by string, at time.Time) approvalRecord {
	at = at.UTC()
	r.state, r.decidedBy, r.decidedAt, r.revision = ApprovalDenied, by, &at, r.revision+1
	if allow {
		r.state, r.granted = ApprovalAllowed, r.granted.Union(r.requested)
	}
	return r
}

// columns are the JSON and the time of the record as the table holds them.
func (r approvalRecord) columns() (granted, requested, decided string, err error) {
	g, err := json.Marshal(r.granted)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %w", errApprovalJSON, err)
	}
	q, err := json.Marshal(r.requested)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %w", errApprovalJSON, err)
	}
	if r.decidedAt != nil {
		decided = r.decidedAt.UTC().Format(time.RFC3339Nano)
	}
	return string(g), string(q), decided, nil
}

// ApprovalSubject is the subject of the Inbox item of the approval of an app.
func ApprovalSubject(id string) string {
	return approvalSubject + id + "/approval"
}

// notifyWords names the notify targets as a person reads them. An app has no owner person, so owner is the admins.
func notifyWords(targets []string) string {
	var words []string
	for _, t := range targets {
		field, isField := strings.CutPrefix(t, fieldTarget)
		switch {
		case t == targetOwner || t == targetAdmins:
			words = appendNew(words, "the admins")
		case t == targetMembers:
			words = append(words, "the members")
		case t == targetRecordOwner:
			words = append(words, "the owner of the record")
		case isField:
			words = append(words, "the person in the record field "+strconv.Quote(strings.ReplaceAll(field, "_", " ")))
		default: // "everyone" or a person name
			words = append(words, t)
		}
	}
	return strings.Join(words, ", ")
}

// chatLabel is the name of an AI program as the pickers show it.
func chatLabel(h string) string {
	if h == "" {
		return h
	}
	return strings.ToUpper(h[:1]) + h[1:]
}

// modelLabel is the name of a model in the model list of one of the harnesses, or its id. It reads no list of a vendor program.
func modelLabel(harnesses []string, id string) string {
	for _, h := range harnesses {
		if !agentwire.SupportsOnly(agentwire.Harness(h)) {
			continue
		}
		for _, m := range agentcli.ListModels(context.Background(), h).Models {
			if m.ID == id && m.Label != "" {
				return m.Label
			}
		}
	}
	return id
}

func appendNew(list []string, more ...string) []string {
	for _, v := range more {
		if !slices.Contains(list, v) {
			list = append(list, v)
		}
	}
	return list
}

// chatRank orders the tools of a chat: none, then read, then change.
func chatRank(t ChatTools) int {
	switch t {
	case ChatToolsChange:
		return 2
	case ChatToolsRead:
		return 1
	}
	return 0
}

// approvalEvent is the thin frame of an approval: the app, its workspace, the state, the version, and who decided.
func approvalEvent(id, workspace, topic string, rec approvalRecord) store.BusEvent {
	return store.BusEvent{Topic: topic, Entity: approvalEntity, EntityID: id, Action: strings.TrimPrefix(topic, "app.approval_"), Revision: rec.revision,
		Attrs: approvalAttrs{Workspace: workspace, State: rec.state, Version: rec.requestedVersion, DecidedBy: rec.decidedBy}}
}

// operationLines are the lines of the Inbox item for the connection operations that wait.
func operationLines(ops []artifacts.Grant) []string {
	lines := make([]string, 0, len(ops))
	for _, g := range ops {
		verb := "Can read"
		if g.Write {
			verb = "Can change"
		}
		lines = append(lines, fmt.Sprintf("%s: %s, %s", verb, g.ConnectionLabel, g.OperationLabel))
	}
	return lines
}

// serviceRank orders the service need: nothing, then on demand, then always.
func serviceRank(mode string) int {
	switch mode {
	case string(StartAlways):
		return 2
	case string(StartOnDemand):
		return 1
	}
	return 0
}

// nothingPending is the error of a decision on an approval that is not pending.
func nothingPending() error {
	return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "decision", Message: "nothing waits for a decision"}}}
}

// scanApproval reads one row of an approval.
func scanApproval(row scanner) (approvalRecord, error) {
	var rec approvalRecord
	var state, granted, requested, decided string
	if err := row.Scan(&state, &granted, &requested, &rec.requestedVersion, &rec.decidedBy, &decided, &rec.revision); err != nil {
		return approvalRecord{}, err
	}
	if err := json.Unmarshal([]byte(granted), &rec.granted); err != nil {
		return approvalRecord{}, fmt.Errorf("%w: %w", errApprovalJSON, err)
	}
	if err := json.Unmarshal([]byte(requested), &rec.requested); err != nil {
		return approvalRecord{}, fmt.Errorf("%w: %w", errApprovalJSON, err)
	}
	rec.state = ApprovalState(state)
	if decided != "" {
		t := store.ParseTS(decided)
		rec.decidedAt = &t
	}
	return rec, nil
}
