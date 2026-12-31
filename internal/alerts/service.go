// Package alerts implements AlertService → inbox items (backend-0808 §7).
package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	agentvisor "github.com/trebi-ai/agent-visor"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// ErrNotFound is returned when an inbox item id does not exist.
var ErrNotFound = errors.New("not found")

// Kind is a closed alert kind.
type Kind string

const (
	KindWaiting            Kind = "waiting"
	KindAuthMissing        Kind = "auth_missing"
	KindLimitExceeded      Kind = "limit_exceeded"
	KindUsageWarning       Kind = "usage_warning"
	KindConnectorUnhealthy Kind = "connector_unhealthy"
	KindRunFailed          Kind = "run_failed"
	KindAgentEscalation    Kind = "agent_escalation"
	KindBudgetExceeded     Kind = "budget_exceeded"
	KindMemoryInvalid      Kind = "memory_invalid"
	KindResumeExhausted    Kind = "resume_exhausted"
	KindMachineDown        Kind = "machine_down"
	KindAgentProposal      Kind = "agent_proposal"
	KindSendFailed         Kind = "send_failed"
	KindActionsInvalid     Kind = "actions_invalid"
	// KindConnectorAuthRequired is a channel that needs a login.
	KindConnectorAuthRequired Kind = "connector_auth_required"
	// KindSecretSourceLocked is a secret source that cannot give values until the user unlocks it.
	KindSecretSourceLocked Kind = "secret_source_locked"
	// KindConnectorUpdate is a catalog version that waits for the user.
	KindConnectorUpdate Kind = "connector_update_available"
	// KindConnectorSubscriptionFailed is a watch that the connector cannot keep.
	KindConnectorSubscriptionFailed Kind = "connector_subscription_failed"
	// KindConnectorSubscriptionAction is a watch that needs a person to finish its setup.
	KindConnectorSubscriptionAction Kind = "connector_subscription_action"
	// KindRequest is a job request that waits for a person.
	KindRequest Kind = "request"
	// KindRequestUndelivered is an answer that could not reach the job.
	KindRequestUndelivered Kind = "request_delivery_failed"
	// KindTriggerFlood is a job whose queue is full, so Trebi drops events.
	KindTriggerFlood Kind = "trigger_flood"
	// KindChainLimited is a chain that reached its limit with no request to
	// raise it.
	KindChainLimited Kind = "chain_limited"
	// KindHarnessUpdateFailed is a harness update that failed its check.
	KindHarnessUpdateFailed Kind = "harness_update_failed"
	// KindArtifactMissing is a JOB.md artifact that a run did not save.
	KindArtifactMissing Kind = "artifact_missing"
	// KindArtifactAccess is an artifact that waits for the user to allow
	// the use of a connection.
	KindArtifactAccess Kind = "artifact_access"
	// KindAppApproval is an app that waits for the user to allow what a
	// version asks for: a service, the private network, a secret, or more.
	KindAppApproval Kind = "app_approval"
	// KindAppScheduleFailed is a schedule of an app that failed several times in a row.
	KindAppScheduleFailed Kind = "app_schedule_failed"
	// KindAppNotice is a message from an app to a person.
	KindAppNotice Kind = "app_notice"
	// KindJobNotice is news of a job or an agent that needs no answer.
	KindJobNotice Kind = "job_notice"
	// KindAppErrors is an app that has many errors in a short time.
	KindAppErrors Kind = "app_errors"
	// KindAppReview is a security review that found something new in an app that is open.
	KindAppReview Kind = "app_review"
	// KindEmailHeld is a reply to an agent thread that waits for the user.
	KindEmailHeld Kind = "email_held"
	// KindSendHeld is a send to a person outside the contacts that waits for
	// the user.
	KindSendHeld Kind = "send_held"
	// KindRecipientRefused is a send whose recipient is outside the send gate.
	KindRecipientRefused Kind = "email_recipient_refused"
	// KindSkillCreated is a skill that an agent or job run made.
	KindSkillCreated Kind = "skill_created"
	// KindTemplateJobRemoved is a linked job that its template no longer has.
	// Trebi keeps the job as an own copy.
	KindTemplateJobRemoved Kind = "template_job_removed"
	// KindTemplateUpdate is a new version of an installed template that waits
	// for the user.
	KindTemplateUpdate Kind = "template_update_available"
	// KindJobStalled is a job whose last automatic runs did not complete.
	KindJobStalled Kind = "job_stalled"
	// KindRunStuck is a run that runs much longer than its job usually does.
	KindRunStuck Kind = "run_stuck"
	// KindSkipBlocked is a job whose runs skip because one run does not end.
	KindSkipBlocked Kind = "skip_blocked"
	// KindRequestReminder is a request that waits too long for an answer.
	KindRequestReminder Kind = "request_reminder"
	// KindHarnessPaused is a harness that Trebi paused near its usage
	// limit. It closes when the pause ends.
	KindHarnessPaused Kind = "harness_paused"
	// KindHarnessBackup is a harness near its limit whose jobs run on its
	// backup. It closes when the limit resets or the jobs are held.
	KindHarnessBackup Kind = "harness_backup"
	// KindPauseEnded is a pause that reached its end time.
	KindPauseEnded Kind = "pause_ended"
	// KindWorkspaceTaken is a workspace that another machine took, so this
	// machine keeps a read-only copy.
	KindWorkspaceTaken Kind = "workspace_taken"
	// KindRouteWait is a message that waits for a person to choose a route.
	KindRouteWait Kind = "route_wait"
	// KindToolNeeded is a job that needs a tool that Trebi must ask about.
	KindToolNeeded Kind = "tool_needed"
	// KindToolChanged is a tool on this machine that differs from the lock.
	KindToolChanged Kind = "tool_changed"
	// KindMCPLogin is an MCP server of this machine that runs do not get before a login.
	KindMCPLogin Kind = "mcp_login"
	// KindToolsReview asks once which items of this machine runs get.
	KindToolsReview Kind = "tools_review"
	// KindQuestion is a question that a job or an agent asked a person in a
	// chat. An answer, a close, or an expiry closes it.
	KindQuestion Kind = "question"
	// KindPhonePair is a device that waits for an admin to pair it.
	KindPhonePair Kind = "phone_pair"
	// KindDoctor is a setup check item. The doctor sync writes it, so it has
	// no registry row and Raise refuses it.
	KindDoctor Kind = "doctor"
)

// Group is the alert group of the kind. It is empty for a kind that is in no
// group; a test keeps every kind in one.
func (k Kind) Group() notify.Group {
	g, _ := notify.GroupOf(string(k))
	return g
}

// InboxKind is the inbox bucket an alert lands in.
type InboxKind string

const (
	InboxApproval   InboxKind = "approval"
	InboxFailure    InboxKind = "failure"
	InboxHealth     InboxKind = "health"
	InboxWatchdog   InboxKind = "watchdog"
	InboxEscalation InboxKind = "escalation"
	InboxRequest    InboxKind = "request"
)

// Severity is the §7 paging severity.
type Severity string

const (
	SeverityAttention Severity = "attention"
	SeverityError     Severity = "error"
	SeverityBlocker   Severity = "blocker"
	SeverityCritical  Severity = "critical"
)

// Action kinds — typed so [fix] is executable, not a label.
const (
	ActionOpenSession = "open_session"
	ActionViewRun     = "view_run"
	// ActionOpen opens a page of an app at its address.
	ActionOpen       = "open"
	ActionRetry      = "retry"
	ActionReAuth     = "re_auth"
	ActionFix        = "fix"
	ActionReview     = "review"
	ActionViewOutbox = "view_outbox"
	ActionLogIn      = "log_in"
	ActionUpdate     = "update"
	ActionStopRun    = "stop_run"
	// ActionResume is a POST route that ends a pause now.
	ActionResume = "resume"
	// ActionHold is a POST route that keeps the jobs of a harness on it.
	ActionHold = "hold"
	// ActionApprove is a POST route that approves the subject.
	ActionApprove = "approve"
	// ActionDeny is a POST route that denies the subject.
	ActionDeny = "deny"
	// ActionAnswer is a POST route that records the answer of a question.
	ActionAnswer = "answer"
	// ActionCloseQuestion is a POST route that closes a question that
	// nobody needs any more.
	ActionCloseQuestion = "close_question"
	// ActionChangeScope opens the change scope dialog of a skill.
	ActionChangeScope = "change_scope"
	// Held mail actions; the route is POST with the scope in the query.
	ActionEmailReleaseOnce   = "email_release_once"
	ActionEmailReleaseThread = "email_release_thread"
	ActionEmailReleaseSender = "email_release_sender"
	ActionEmailReleaseDomain = "email_release_domain"
	ActionEmailIgnore        = "email_ignore"
	// Held send actions; the routes are POST on the outbox row.
	ActionSendRelease         = "send_release"
	ActionSendAllowContact    = "send_allow_contact"
	ActionSendAllowParent     = "send_allow_parent"
	ActionSendAllowConnection = "send_allow_connection"
	ActionSendCancel          = "send_cancel"
	// ActionRouteChoose is a POST that sends a waiting message to one route.
	ActionRouteChoose = "route_choose"
	// ActionRouteReview opens the routing page of a connection.
	ActionRouteReview = "route_review"
	// Tool actions; each route is a POST.
	ActionToolAdd     = "tool_add"
	ActionToolDismiss = "tool_dismiss"
	ActionToolCheck   = "tool_check"
	ActionToolPin     = "tool_pin"
	ActionToolKeep    = "tool_keep"
)

// Subjects of the tool kinds.
const (
	ToolAskSubject     = "tool/ask/"
	ToolChangedSubject = "tool/changed/"
)

// Delivery states of an inbox item. Empty means no delivery ran.
const (
	DeliveryPending   = "pending"
	DeliveryDelivered = "delivered"
	DeliveryFailed    = "failed"
	DeliveryInboxOnly = "inbox_only"
	// DeliveryLevelInbox is an item whose level is inbox in its scope. Trebi
	// queues no email and no message for it.
	DeliveryLevelInbox = "level_inbox"
	// DeliveryOff is an item whose kind is off in its scope.
	DeliveryOff = "off"
)

// Delivery is one outbox row of an alert route.
type Delivery struct {
	Step   int        `json:"step"`
	Via    string     `json:"via"`
	Target string     `json:"target,omitempty"`
	Status string     `json:"status"`
	Error  string     `json:"error,omitempty"`
	SentAt *time.Time `json:"sent_at,omitempty"`
}

// RouteWaitSubject is the subject of the route_wait item of one message.
func RouteWaitSubject(decisionID, eventID string) string {
	return "route/wait/" + decisionID + "/" + eventID
}

// InboxAction is one executable action on an inbox item (§3.12).
type InboxAction struct {
	Kind  string `json:"kind"`
	Route string `json:"route"`
	Label string `json:"label"`
	// Body is the JSON body of the POST. Empty means no body.
	Body json.RawMessage `json:"body,omitempty"`
	// Button is the short text of a button, when it differs from the label.
	Button string `json:"button,omitempty"`
	// Default marks the action that the UI picks first.
	Default bool `json:"default,omitempty"`
}

// KindSpec is one row of the §7 registry.
type KindSpec struct {
	Kind       Kind
	Severity   Severity
	InboxKind  InboxKind
	Cooldown   time.Duration
	EndReasons []string // B20 allow-list; empty = no gate
	// DismissCooldown keeps the cooldown only after a person closes the
	// item. An auto-resolve ends it, so the next outage raises again.
	DismissCooldown bool
}

// RaiseOpts is the ListOpts-style argument to Raise.
type RaiseOpts struct {
	Kind        Kind
	Subject     string
	Title       string
	Body        string
	Hint        string
	RunID       string
	WorkspaceID string
	// JobID and JobName name the job or agent. Raise fills one from the other.
	JobID     string
	JobName   string
	Connector string
	Harness   string
	TraceID   string
	EndReason string
	SessionID string
	RequestID string
	// Signals say what the item is about. The urgent rules of a person
	// read them.
	Signals Signals
	// TrayOnly keeps the item in the Inbox: it rides no order and no route.
	TrayOnly bool
	// Pending is a skill that waits for approval.
	Pending bool
	// PauseID is the pause of a harness_paused or harness_backup item.
	PauseID string
	// Actions replace the default actions of the kind.
	Actions []InboxAction
	// For is who the caller names for the item. The zero value gives the
	// item to the admins.
	For For

	names Names
	named bool
}

// For is who the caller of Raise names for the item.
type For struct {
	// Person is the name of the person the item is for.
	Person string
	// Agent is the index name or id of the agent the item is for, or of
	// a job: the people of a job are those of its owner agent.
	Agent string
	// Place is the room of the thread the item is for.
	Place *audience.Place
	// Conversation is the id of the thread of Place, when the caller
	// knows it. It has an effect only together with Place.
	Conversation string
}

// ItemPerson is one person of an Inbox item, with the role of the person.
type ItemPerson struct {
	Name string        `json:"name"`
	Role audience.Role `json:"role"`
}

// PeopleSource answers who an item is for. The daemon adapter implements
// it over the workspaces and the audiences.
type PeopleSource interface {
	// Persons lists the persons of a workspace, each with a role. An
	// empty workspace lists the persons of each live workspace.
	Persons(ctx context.Context, ws string) ([]audience.Person, error)
	AgentPeople(ctx context.Context, ws, agent string) ([]string, error)
	// PlacePeople gives the people of the thread conversation when that
	// thread has a list of people, else the people in the place now.
	PlacePeople(ctx context.Context, ws string, p audience.Place, conversation string) ([]string, error)
}

// Devices lists the phones of a person, and the devices that ask to pair.
// mobile.Service implements it.
type Devices interface {
	ForPerson(ctx context.Context, name string) ([]mobile.Client, error)
	Pending(ctx context.Context) ([]mobile.PendingPair, error)
	Used(ctx context.Context, id string, at time.Time, canNotify bool) error
}

// Options configures the consumer and notifier.
type Options struct {
	TickInterval time.Duration
	// DoctorInterval is the longest time between two doctor syncs. Zero uses 60 s.
	DoctorInterval time.Duration
	// DoctorGap is the shortest time between a doctor sync and one that a
	// change event starts. Zero uses 5 s.
	DoctorGap time.Duration
	// Skills is the shared skills service, so the doctor reads skill folders
	// through its cache. Nil builds one per walk.
	Skills          *skills.Service
	WaitingAfter    time.Duration
	WaitingDisabled bool

	// NoticeWait is the longest time that Notify waits for its sends. Zero
	// uses 15 s.
	NoticeWait time.Duration

	// ApprovalQuestion returns the pending approval's question for the item
	// body, or "". Nil leaves the body empty.
	ApprovalQuestion func(ctx context.Context, runID string) string
	// PublicURL is the base of the links in alert mail. Empty uses the
	// listener URL in api.json.
	PublicURL string
	// Request returns a request for its inbox body and mail. Nil leaves the
	// body empty.
	Request func(ctx context.Context, id string) (requests.Request, error)
	// PersonWait gives the time between from and now that a run and its child
	// runs waited for a person, and whether a request is open. Nil gives no wait.
	PersonWait func(ctx context.Context, runID string, from, now time.Time) (d time.Duration, open bool, err error)
	// ProposalContent returns reviewed/proposed content for a proposal email.
	ProposalContent func(ctx context.Context, id string) (base, proposed string, ok bool)
	UsageWarnAt     int
	// Email writes alert mail rows. Nil leaves email steps unusable.
	Email *email.Service
	// Router resolves the notify route of an alert. Outbox holds and sends
	// its rows. A nil value of either keeps every alert in the inbox.
	Router *notify.Resolver
	Outbox *outbox.Service
	Shadow bool // consume bus / write inbox; skip outbound notify
	Drain  bool // same notify suppression as Shadow
	Now    func() time.Time
	Doctor func() []DoctorFinding
	// DoneRetention is how long a Done item stays. Zero uses the default.
	DoneRetention time.Duration
	// Actions checks connector actions in the doctor. Nil skips the check.
	Actions ActionsChecker
	// Push sends approval and request alerts to the paired phones through
	// the cloud. Nil sends no push.
	Push Pusher
	// People names the people of an item. Nil gives an item no people.
	People PeopleSource
	// Devices lists the phones of a person. It is a func, because phones
	// start after alerts. Nil sends no push.
	Devices func() Devices
	// PushAllowed reports whether a push can go out now: the cloud link
	// is on and the plan grants remote access. Nil sends no push.
	PushAllowed func() bool
	// Owner gives the name of the person who uses this machine, or "".
	Owner func() string
	// LocalNotify is the switch for notifications on this machine. Nil is on.
	LocalNotify func() bool
	// HarnessOn reports whether a harness is on. A harness that is off
	// raises no auth alert. Nil treats each harness as on.
	HarnessOn func(name string) bool
	// BackupTakes reports whether the backup of a harness takes the jobs of
	// a run that hit its limit. Nil raises limit_exceeded as before.
	BackupTakes func(ctx context.Context, harness, runID string) bool
	// HarnessVersion gives the version state of a harness for the doctor.
	// Nil skips the version findings.
	HarnessVersion func(ctx context.Context, name string) (agentvisor.Harness, error)
	// StalledAfter is the number of bad automatic runs that raise
	// job_stalled. Zero uses 2.
	StalledAfter int
	// StuckFactor times the median length of the complete runs of a job
	// makes a live run stuck. Zero uses 5.
	StuckFactor int
	// ConnectionTitle gives the display title of a connection ID or slug,
	// or "". Nil shows the slug.
	ConnectionTitle func(ref string) string
	// ConnectionSees reports whether a workspace can use a connection. Nil
	// or an unknown ref reaches every workspace.
	ConnectionSees func(ref, workspaceID string) bool
	// SecretSource tells whether a connection is a secret source, and which
	// jobs read secrets from it. Nil means that no connection is one.
	SecretSource func(ctx context.Context, ref string) (bool, []secrets.JobUse)
}

// Pusher writes the alert frames to the cloud. cloudlink.Service implements it.
type Pusher interface {
	SendAlert(ctx context.Context, a cloudlink.Alert) error
	SendWithdraw(ctx context.Context, w cloudlink.AlertWithdraw) error
}

// DoctorFinding is one system doctor row that may land in the inbox.
type DoctorFinding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	// Fix names the automatic fix. Empty means no automatic fix.
	Fix string `json:"fix,omitempty"`
	// Harness is the harness the finding names, if any.
	Harness string `json:"harness,omitempty"`
	// Key is the dotted config key the finding names, if any.
	Key string `json:"key,omitempty"`
	// Connector is the connection id the finding names, if any.
	Connector string `json:"connector,omitempty"`
}

// inInbox reports whether the doctor sweep writes f to the Inbox. A harness
// home that the first launch makes is no problem for the user.
func (f DoctorFinding) inInbox() bool {
	return f.Code != "harness_home_missing"
}

// Automatic doctor fixes.
const (
	FixWriteConfig = "write_config"
	FixHarnessHome = "harness_home"
)

// DoctorFindings returns the findings that land in the inbox: the injected
// provider when set, else the live store snapshot. One walk runs at a time.
func (s *Service) DoctorFindings() []DoctorFinding {
	collect := s.CollectDoctorFindings
	if fn := s.doctorProvider(); fn != nil {
		collect = fn
	}
	return s.doctor.run(collect)
}

// doctorWalk runs one doctor walk at a time, because each walk holds store
// connections. A caller reuses a walk that started after it asked, so the
// result is never older than the call.
type doctorWalk struct {
	mu      sync.Mutex
	started time.Time
	last    []DoctorFinding
}

func (w *doctorWalk) run(collect func() []DoctorFinding) []DoctorFinding {
	asked := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == nil || w.started.Before(asked) {
		w.started = time.Now()
		w.last = collect()
		if w.last == nil {
			w.last = []DoctorFinding{}
		}
	}
	return slices.Clone(w.last)
}

// Service consumes domain events and creates inbox items.
type Service struct {
	st   *store.Store
	log  *slog.Logger
	opts Options

	mcpFinder MCPFinder
	conv      *conversations.Service
	started   time.Time

	mu         sync.Mutex
	lastRaised map[string]time.Time
	digest     map[string]int
	waiting    map[string]waitingEp
	// presence is the use of each device by its id. reported and fronted
	// name the persons with a report, and with a report of an app.
	presence   map[string]*presence
	reported   map[string]bool
	fronted    map[string]bool
	chats      map[string]chatState
	doneTurns  map[string]doneTurn
	stepping   map[string]bool // the rows of the people whose step runs now
	lastPrune  time.Time
	lastHealth time.Time
	doctorNext time.Time
	doctorLast time.Time

	deliverCh     chan deliverJob
	running       atomic.Bool
	failureRouter FailureRouter
	doctor        doctorWalk
	// provMu guards opts.Doctor: SetDoctor can run after the readers start.
	provMu sync.RWMutex
}

// FailureRouter lets the owner of a job take a failure before the inbox.
type FailureRouter interface {
	RouteFailure(ctx context.Context, f RunFailure) (handled bool, err error)
}

type RunFailure struct {
	RunID, WorkspaceID, JobID, JobName, OwnerID, EndReason string
	// Reason is the reason that the run reported, else "".
	Reason string
	// Runtime is the runtime of the run: tui, cli, or steps.
	Runtime string
}

func (s *Service) SetFailureRouter(r FailureRouter) { s.failureRouter = r }

// WithMCPFinder wires the reader of the harness MCP files.
func (s *Service) WithMCPFinder(f MCPFinder) *Service {
	s.mcpFinder = f
	return s
}

// SetDoctor wires the doctor snapshot provider to this service's store.
func (s *Service) SetDoctor(fn func() []DoctorFinding) {
	s.provMu.Lock()
	s.opts.Doctor = fn
	s.provMu.Unlock()
}

func (s *Service) SetProposalContent(fn func(ctx context.Context, id string) (string, string, bool)) {
	s.opts.ProposalContent = fn
}

type waitingEp struct {
	since   time.Time
	runID   string
	ws      string
	jobID   string
	jobName string
	trace   string
	raised  bool
}

type scanner interface {
	Scan(dest ...any) error
}

// New creates an alerts service. opts may be zero.
func New(st *store.Store, opts Options) *Service {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.UsageWarnAt <= 0 {
		opts.UsageWarnAt = 80
	}
	if opts.DoctorInterval <= 0 {
		opts.DoctorInterval = time.Minute
	}
	if opts.DoctorGap <= 0 {
		opts.DoctorGap = 5 * time.Second
	}
	if opts.DoneRetention <= 0 {
		opts.DoneRetention = config.DefaultInboxDoneRetention
	}
	if opts.StalledAfter <= 0 {
		opts.StalledAfter = 2
	}
	if opts.StuckFactor <= 0 {
		opts.StuckFactor = 5
	}
	if opts.NoticeWait <= 0 {
		opts.NoticeWait = 15 * time.Second
	}
	return &Service{
		st:         st,
		log:        slog.Default().With("source", "alerts"),
		opts:       opts,
		lastRaised: map[string]time.Time{},
		digest:     map[string]int{},
		waiting:    map[string]waitingEp{},
		conv:       conversations.New(st),
		started:    opts.Now(),
		presence:   map[string]*presence{},
		reported:   map[string]bool{},
		fronted:    map[string]bool{},
		chats:      map[string]chatState{},
		doneTurns:  map[string]doneTurn{},
		stepping:   map[string]bool{},
		deliverCh:  make(chan deliverJob, deliverQueueSize),
	}
}

// Raise creates or updates an inbox item after registry/dedupe/cooldown.
func (s *Service) Raise(ctx context.Context, opts RaiseOpts) (string, error) {
	spec, ok := Lookup(opts.Kind)
	if !ok {
		return "", fmt.Errorf("unknown alert kind %q", opts.Kind)
	}
	if !spec.allowsEndReason(opts.EndReason) {
		return "", nil
	}
	if err := s.named(ctx, &opts); err != nil {
		return "", err
	}
	if opts.Subject == "" {
		opts.Subject = opts.defaultSubject()
	}
	if opts.Title == "" {
		opts.Title = opts.defaultTitle()
	}
	if opts.Body == "" {
		opts.Body = opts.defaultBody()
	}
	opts.Title = sanitizeText(opts.Title)
	if opts.Kind != KindJobNotice { // Notify checked its Markdown
		opts.Body = sanitizeText(opts.Body)
	}
	opts.Hint = sanitizeText(opts.Hint)
	st := s.level(ctx, opts)
	if st.Level == notify.LevelOff {
		return s.raiseOff(ctx, spec, opts, st)
	}
	active, err := s.findActive(ctx, opts.Kind, opts.Subject)
	if err != nil {
		return "", err
	}
	if active != nil {
		if err := s.updateActive(ctx, active, opts); err != nil {
			return "", err
		}
		return active.ID, s.suppress(ctx, opts, "dedupe")
	}
	if s.inCooldown(spec, opts) {
		return "", s.suppress(ctx, opts, "cooldown")
	}
	return s.insertItem(ctx, spec, opts, st)
}

// ListAlerts returns alert.* bus rows, newest first, optionally since.
// A set workspace keeps rows tagged with it plus untagged (global) rows.
func (s *Service) ListAlerts(ctx context.Context, since time.Time, limit int, workspace string) ([]store.StreamEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	return s.st.ListBusWith(ctx, store.ListBusOpts{
		Topics:    []string{"alert"},
		Limit:     limit,
		Since:     since,
		Desc:      true,
		Workspace: workspace,
	})
}

// ResolveSubject closes the open item for subject, if any.
func (s *Service) ResolveSubject(ctx context.Context, subject, how string) error {
	item, err := s.findActiveBySubject(ctx, subject)
	if err != nil || item == nil {
		return err
	}
	return s.Close(ctx, item.ID, how)
}

// SetBody changes the text of the open item for subject. The title, the read mark, and the delivery stay. With no open item, or with the same text, it does nothing.
func (s *Service) SetBody(ctx context.Context, kind Kind, subject, body string) error {
	item, err := s.findActive(ctx, kind, subject)
	if err != nil || item == nil {
		return err
	}
	if body = sanitizeText(body); body == item.Body {
		return nil
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE inbox_items SET body=?, revision=revision+1, updated_at=? WHERE id=?`,
			body, s.opts.Now().UTC().Format(time.RFC3339Nano), item.ID)
		return err
	}, inboxUpdated(OpUpdate, []string{item.ID}, ""))
	return err
}

// level is the level of the kind of an alert in its scope. With no router,
// every alert is message.
func (s *Service) level(ctx context.Context, o RaiseOpts) notify.KindState {
	if s.opts.Router == nil {
		return notify.KindState{Kind: string(o.Kind), Level: notify.LevelMessage, Source: notify.LayerDefault}
	}
	return s.opts.Router.Level(ctx, s.scope(ctx, o))
}

// raiseOff handles an alert whose kind is off. An open item of the same kind
// and subject closes. Repeats of the same day fold into one closed item.
// Else Trebi writes a closed item, so the kind has a record of its alerts.
func (s *Service) raiseOff(ctx context.Context, spec KindSpec, opts RaiseOpts, st notify.KindState) (string, error) {
	active, err := s.findActive(ctx, opts.Kind, opts.Subject)
	if err != nil {
		return "", err
	}
	if active != nil {
		if err := s.countOff(ctx, active, opts); err != nil {
			return "", err
		}
		if err := s.closeBy(ctx, active.ID, DoneByOff, "off"); err != nil {
			return "", err
		}
		return active.ID, s.suppress(ctx, opts, "off")
	}
	closed, err := s.findClosedOff(ctx, opts.Kind, opts.Subject)
	if err != nil {
		return "", err
	}
	if closed != nil {
		if err := s.countOff(ctx, closed, opts); err != nil {
			return "", err
		}
		return closed.ID, s.suppress(ctx, opts, "dedupe")
	}
	if s.inCooldown(spec, opts) {
		return "", s.suppress(ctx, opts, "cooldown")
	}
	return s.insertItem(ctx, spec, opts, st)
}

// countOff gives the item the title with the repeat count.
func (s *Service) countOff(ctx context.Context, item *InboxItem, opts RaiseOpts) error {
	title := repeatTitle(opts.Title, titleCount(item.Title)+1, time.Time{}, time.Time{})
	nowStr := s.opts.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE inbox_items SET title=?, body=?, hint=?, revision=revision+1, updated_at=? WHERE id=?`,
			title, opts.Body, opts.Hint, nowStr, item.ID)
		return err
	}, inboxUpdated(OpUpdate, []string{item.ID}, ""))
	return err
}

// findClosedOff returns the item that Trebi closed as off for the kind and
// subject since local midnight.
func (s *Service) findClosedOff(ctx context.Context, kind Kind, subject string) (*InboxItem, error) {
	row := s.st.DB().QueryRowContext(ctx, `
		SELECT `+inboxCols+`
		FROM inbox_items WHERE alert_kind=? AND subject=? AND done_by=? AND created_at >= ?
		ORDER BY created_at DESC LIMIT 1`, string(kind), subject, DoneByOff, s.localMidnight().UTC().Format(time.RFC3339Nano))
	item, err := scanInbox(row, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return item, err
}

// localMidnight is the start of the local day of this machine.
func (s *Service) localMidnight() time.Time {
	y, m, d := s.opts.Now().In(time.Local).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func (s *Service) cooldownKey(opts RaiseOpts) string {
	return string(opts.Kind) + "|" + opts.Subject
}

// alertAttrs copies attrs and tags the alert's workspace when set. A global
// alert carries no attr, so json_extract filters treat it as global (A.1).
func alertAttrs(opts RaiseOpts, attrs map[string]string) map[string]string {
	if opts.WorkspaceID != "" {
		attrs["workspace"] = opts.WorkspaceID
	}
	return attrs
}

func (s *Service) inCooldown(spec KindSpec, opts RaiseOpts) bool {
	if spec.Cooldown <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.lastRaised[s.cooldownKey(opts)]
	return ok && s.opts.Now().Sub(at) < spec.Cooldown
}

func (s *Service) markRaised(opts RaiseOpts) {
	s.mu.Lock()
	s.lastRaised[s.cooldownKey(opts)] = s.opts.Now()
	s.digest[s.cooldownKey(opts)] = 1
	s.mu.Unlock()
}

func (s *Service) suppress(ctx context.Context, opts RaiseOpts, reason string) error {
	_, err := s.st.Append(ctx, store.BusEvent{
		Topic: "alert.suppressed", Entity: "alert", EntityID: opts.Subject, Action: "suppressed",
		TraceID: opts.TraceID,
		Attrs: alertAttrs(opts, map[string]string{
			"kind": string(opts.Kind), "subject": opts.Subject, "reason": reason,
		}),
	})
	return err
}

func (s *Service) findActive(ctx context.Context, kind Kind, subject string) (*InboxItem, error) {
	row := s.st.DB().QueryRowContext(ctx, `
		SELECT `+inboxCols+`
		FROM inbox_items WHERE alert_kind=? AND subject=? AND done_at IS NULL
		ORDER BY created_at DESC LIMIT 1`, string(kind), subject)
	item, err := scanInbox(row, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return item, err
}

// AdminPeopleTx writes the admins as the people of an item that another
// package inserts. The write is in the transaction of the item. When the
// admins cannot be read, the item gets no people: it stays in the Inbox of
// the machine, and no phone shows it.
func (s *Service) AdminPeopleTx(ctx context.Context, tx *sql.Tx, itemID, ws string) error {
	people, err := s.adminPeople(ctx, ws)
	if err != nil {
		s.log.Warn("item people", "id", itemID, "workspace", ws, "error", err)
	}
	return s.writePeopleTx(ctx, tx, itemID, ws, people, nil)
}

// PushAllowed reports whether this machine may push: it has a cloud link and
// the plan grant for remote access.
func (s *Service) PushAllowed() bool {
	return s.opts.PushAllowed != nil && s.opts.PushAllowed()
}

// PushTest sends one test push to the phones of a person. It needs the
// plan, as a push of an item does.
func (s *Service) PushTest(ctx context.Context, person string) error {
	if s.opts.Push == nil {
		return errors.New("the cloud link is off")
	}
	if !s.PushAllowed() {
		return errNoPush
	}
	devices, err := s.Devices(ctx, person)
	if err != nil {
		return err
	}
	var clients []string
	for _, d := range devices {
		if d.CanPush {
			clients = append(clients, d.cloudID)
		}
	}
	if len(clients) == 0 {
		return errors.New("the person has no phone that can get a push")
	}
	return s.opts.Push.SendAlert(ctx, cloudlink.Alert{
		Cursor: "test", Kind: string(InboxRequest), Summary: "Test notification from Trebi",
		MessageID: "test-" + ulid.Make().String(), Clients: clients,
	})
}

// itemPeople names who an item is for. An item of an admin-only group
// (failures, health, usage, updates) goes to the admins: that is the role
// filter. Else the item goes to the person, the thread, or the agent that
// the caller names, in that order. A rule that names nobody, or a lookup of
// the agent or the thread that fails, gives the admins. No People source
// gives none. An error means that the people of the workspace could not be
// read.
func (s *Service) itemPeople(ctx context.Context, ws string, kind Kind, o RaiseOpts) ([]ItemPerson, error) {
	if s.opts.People == nil {
		return nil, nil
	}
	persons, err := s.opts.People.Persons(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("people of %q: %w", ws, err)
	}
	people := audience.NewPeople(persons, nil)
	admins := people.AdminNames()
	if group, ok := notify.GroupOf(string(kind)); !ok || group.AdminOnly() {
		return itemPeopleOf(people, admins), nil
	}
	var names []string
	switch {
	case o.For.Person != "":
		names = []string{o.For.Person}
	case o.For.Place != nil:
		names, err = s.opts.People.PlacePeople(ctx, ws, *o.For.Place, o.For.Conversation)
	case o.For.Agent != "":
		names, err = s.opts.People.AgentPeople(ctx, ws, o.For.Agent)
	default:
		names = admins
	}
	if err != nil {
		s.log.Warn("item people", "kind", kind, "workspace", ws, "error", err)
	}
	if err != nil || len(names) == 0 {
		names = admins
	}
	return itemPeopleOf(people, names), nil
}

// adminPeople gives the admins of the workspace. An empty workspace gives
// the admins of each live workspace.
func (s *Service) adminPeople(ctx context.Context, ws string) ([]ItemPerson, error) {
	if s.opts.People == nil {
		return nil, nil
	}
	persons, err := s.opts.People.Persons(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("people of %q: %w", ws, err)
	}
	people := audience.NewPeople(persons, nil)
	return itemPeopleOf(people, people.AdminNames()), nil
}

// writePeopleTx writes one inbox_people row per person, in the transaction
// of the item. start gives each row its place on the order of that person.
// Nil gives a row that rides no order: the item is in the Inbox only.
func (s *Service) writePeopleTx(ctx context.Context, tx *sql.Tx, itemID, ws string, people []ItemPerson, start func(context.Context, ItemPerson) railStart) error {
	now := s.opts.Now().UTC().Format(time.RFC3339Nano)
	for _, p := range people {
		st := noRail()
		if start != nil {
			st = start(ctx, p)
		}
		var next any
		if st.next != nil {
			next = st.next.UTC().Format(railTime)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_people (inbox_id, workspace_id, person, role, created_at, step, next_at, state)
			VALUES (?,?,?,?,?,?,?,?)`, itemID, ws, p.Name, string(p.Role), now, st.step, next, st.state); err != nil {
			return fmt.Errorf("inbox %s people: %w", itemID, err)
		}
	}
	return nil
}

// insertItem writes the item of a raise, with its people. An item whose
// kind is off is born closed and goes nowhere. A tray-only item is in the
// Inbox only. An item whose kind is at level inbox reaches its people in
// the Inbox of the app only. Each other item starts on the order of each
// of its people.
func (s *Service) insertItem(ctx context.Context, spec KindSpec, opts RaiseOpts, st notify.KindState) (string, error) {
	id := ulid.Make().String()
	now := s.opts.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	actions := opts.defaultActions(id)
	actJSON, _ := json.Marshal(actions)
	off := st.Level == notify.LevelOff
	status := "unread"
	var doneAt, doneBy, delivery any
	if off {
		status, doneAt, doneBy, delivery = "done", nowStr, DoneByOff, DeliveryOff
	}
	people, err := s.itemPeople(ctx, opts.WorkspaceID, opts.Kind, opts)
	if err != nil {
		// The alert must not be lost with its people: the item gets none.
		s.log.Warn("item people", "kind", opts.Kind, "workspace", opts.WorkspaceID, "error", err)
	}
	var start func(context.Context, ItemPerson) railStart
	if !off && !opts.TrayOnly {
		start = s.railBook().starter(opts, now, st.Level == notify.LevelInbox)
	}
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO inbox_items (
			id, kind, subject, title, body, hint, run_id, workspace_id, job_id,
			alert_kind, connector, actions, trace_id, request_id, done_at, done_by, delivery, revision, created_at, updated_at, signals
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?,?)`,
			id, string(spec.InboxKind), opts.Subject, opts.Title, opts.Body, opts.Hint,
			store.NullStr(opts.RunID), store.NullStr(opts.WorkspaceID), store.NullStr(opts.JobID),
			string(opts.Kind), store.NullStr(opts.Connector), string(actJSON), store.NullStr(opts.TraceID),
			store.NullStr(opts.RequestID), doneAt, doneBy, delivery, nowStr, nowStr, opts.Signals.text())
		if err != nil {
			return err
		}
		return s.writePeopleTx(ctx, tx, id, opts.WorkspaceID, people, start)
	}, store.BusEvent{
		Topic: "alert.raised", Entity: "alert", EntityID: id, Action: "created",
		TraceID: opts.TraceID, Revision: 1,
		Attrs: alertAttrs(opts, map[string]string{
			"kind": string(opts.Kind), "subject": opts.Subject, "message": opts.Title, "hint": opts.Hint,
			"level": string(st.Level),
		}),
	})
	if err != nil {
		return "", err
	}
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "inbox.created", Entity: "inbox", EntityID: id, Action: "created", Revision: 1,
		TraceID: opts.TraceID,
		Attrs:   map[string]string{"kind": string(spec.InboxKind), "status": status},
	}); err != nil {
		s.log.Warn("bus append", "topic", "inbox.created", "error", err)
	}
	s.markRaised(opts)
	if off || opts.TrayOnly {
		return id, nil
	}
	s.noticeNewItem(ctx, id, people)
	// The route is the "also send to" of the layers; the order of each
	// person runs from the sweep.
	s.enqueueDeliver(ctx, opts, id)
	return id, nil
}

func (s *Service) updateActive(ctx context.Context, item *InboxItem, opts RaiseOpts) error {
	s.mu.Lock()
	s.digest[s.cooldownKey(opts)]++
	n := s.digest[s.cooldownKey(opts)]
	s.mu.Unlock()
	now := s.opts.Now()
	title := repeatTitle(opts.Title, n, item.CreatedAt, now)
	// An old item that comes back with a new age shows as unread again.
	unread := title != item.Title && now.Sub(item.CreatedAt) > repeatOpenAfter
	nowStr := now.UTC().Format(time.RFC3339Nano)
	actions := opts.defaultActions(item.ID)
	actJSON, _ := json.Marshal(actions)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE inbox_items SET title=?, body=?, hint=?, actions=?,
			read_at=CASE WHEN ? THEN NULL ELSE read_at END, revision=revision+1, updated_at=? WHERE id=?`,
			title, opts.Body, opts.Hint, string(actJSON), unread, nowStr, item.ID)
		return err
	}, inboxUpdated(OpUpdate, []string{item.ID}, ""))
	return err
}

func (s *Service) autoResolve(ctx context.Context, kind Kind, subject, how string) {
	item, err := s.findActive(ctx, kind, subject)
	if err != nil || item == nil {
		return
	}
	if err := s.Close(ctx, item.ID, how); err != nil {
		s.log.Warn("auto-resolve", "kind", kind, "subject", subject, "error", err)
		return
	}
	if spec, _ := Lookup(kind); spec.DismissCooldown {
		s.mu.Lock()
		delete(s.lastRaised, string(kind)+"|"+subject)
		s.mu.Unlock()
	}
}

func (k Kind) String() string { return string(k) }

func (s KindSpec) allowsEndReason(reason string) bool {
	if len(s.EndReasons) == 0 {
		return true
	}
	for _, r := range s.EndReasons {
		if r == reason {
			return true
		}
	}
	return false
}

// Lookup returns the registry row for kind.
func Lookup(kind Kind) (KindSpec, bool) {
	s, ok := kindSpecs()[kind]
	return s, ok
}

func kindSpecs() map[Kind]KindSpec { //nolint:funlen // static §7 table
	return map[Kind]KindSpec{
		KindWaiting: {
			Kind: KindWaiting, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindAuthMissing: {
			Kind: KindAuthMissing, Severity: SeverityBlocker, InboxKind: InboxHealth,
			Cooldown: 5 * time.Minute,
		},
		KindLimitExceeded: {
			Kind: KindLimitExceeded, Severity: SeverityBlocker, InboxKind: InboxHealth,
			Cooldown: 15 * time.Minute,
		},
		KindUsageWarning: {
			Kind: KindUsageWarning, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindConnectorUnhealthy: {
			Kind: KindConnectorUnhealthy, Severity: SeverityBlocker, InboxKind: InboxHealth,
			Cooldown: 8 * time.Hour, DismissCooldown: true,
		},
		KindRunFailed: {
			Kind: KindRunFailed, Severity: SeverityError, InboxKind: InboxFailure,
			Cooldown:   time.Hour,
			EndReasons: []string{"idle_timeout", "max_duration", "failed", "session_gone", "launch", "step", "output"},
		},
		KindAgentEscalation: {
			Kind: KindAgentEscalation, Severity: SeverityAttention, InboxKind: InboxEscalation,
		},
		KindBudgetExceeded: {
			Kind: KindBudgetExceeded, Severity: SeverityAttention, InboxKind: InboxHealth,
			Cooldown: 720 * time.Hour,
		},
		KindMemoryInvalid: {
			Kind: KindMemoryInvalid, Severity: SeverityAttention, InboxKind: InboxHealth,
			Cooldown: 24 * time.Hour,
		},
		KindResumeExhausted: {
			Kind: KindResumeExhausted, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindMachineDown: {
			Kind: KindMachineDown, Severity: SeverityCritical, InboxKind: InboxWatchdog,
		},
		KindAgentProposal: {
			Kind: KindAgentProposal, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindSendFailed: {
			Kind: KindSendFailed, Severity: SeverityError, InboxKind: InboxFailure,
			Cooldown: 10 * time.Minute,
		},
		KindActionsInvalid: {
			Kind: KindActionsInvalid, Severity: SeverityError, InboxKind: InboxHealth,
			Cooldown: time.Hour,
		},
		KindConnectorAuthRequired: {
			Kind: KindConnectorAuthRequired, Severity: SeverityBlocker, InboxKind: InboxHealth,
		},
		KindSecretSourceLocked: {
			Kind: KindSecretSourceLocked, Severity: SeverityBlocker, InboxKind: InboxHealth,
		},
		KindTriggerFlood: {
			Kind: KindTriggerFlood, Severity: SeverityAttention, InboxKind: InboxHealth,
			Cooldown: time.Hour,
		},
		KindConnectorUpdate: {
			Kind: KindConnectorUpdate, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindConnectorSubscriptionFailed: {
			Kind: KindConnectorSubscriptionFailed, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindConnectorSubscriptionAction: {
			Kind: KindConnectorSubscriptionAction, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindRequest: {
			Kind: KindRequest, Severity: SeverityAttention, InboxKind: InboxRequest,
		},
		KindQuestion: {
			Kind: KindQuestion, Severity: SeverityAttention, InboxKind: InboxRequest,
		},
		KindRequestUndelivered: {
			Kind: KindRequestUndelivered, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindHarnessUpdateFailed: {
			Kind: KindHarnessUpdateFailed, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindChainLimited: {
			Kind: KindChainLimited, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindArtifactMissing: {
			Kind: KindArtifactMissing, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindArtifactAccess: {
			Kind: KindArtifactAccess, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindAppApproval: {
			Kind: KindAppApproval, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindAppScheduleFailed: {
			Kind: KindAppScheduleFailed, Severity: SeverityError, InboxKind: InboxFailure,
			Cooldown: 24 * time.Hour, DismissCooldown: true,
		},
		KindJobNotice: {
			Kind: KindJobNotice, Severity: SeverityAttention, InboxKind: InboxEscalation,
		},
		KindAppNotice: {
			Kind: KindAppNotice, Severity: SeverityAttention, InboxKind: InboxEscalation,
		},
		KindAppErrors: {
			Kind: KindAppErrors, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindAppReview: {
			Kind: KindAppReview, Severity: SeverityAttention, InboxKind: InboxEscalation,
		},
		KindEmailHeld: {
			Kind: KindEmailHeld, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindSendHeld: {
			Kind: KindSendHeld, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindRouteWait: {
			Kind: KindRouteWait, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindRecipientRefused: {
			Kind: KindRecipientRefused, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindSkillCreated: {
			Kind: KindSkillCreated, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindTemplateJobRemoved: {
			Kind: KindTemplateJobRemoved, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindTemplateUpdate: {
			Kind: KindTemplateUpdate, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindJobStalled: {
			Kind: KindJobStalled, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindRunStuck: {
			Kind: KindRunStuck, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindSkipBlocked: {
			Kind: KindSkipBlocked, Severity: SeverityError, InboxKind: InboxFailure,
		},
		KindRequestReminder: {
			Kind: KindRequestReminder, Severity: SeverityAttention, InboxKind: InboxRequest,
		},
		KindHarnessPaused: {
			Kind: KindHarnessPaused, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindHarnessBackup: {
			Kind: KindHarnessBackup, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindPauseEnded: {
			Kind: KindPauseEnded, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindWorkspaceTaken: {
			Kind: KindWorkspaceTaken, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindToolNeeded: {
			Kind: KindToolNeeded, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindPhonePair: {
			Kind: KindPhonePair, Severity: SeverityAttention, InboxKind: InboxApproval,
		},
		KindToolChanged: {
			Kind: KindToolChanged, Severity: SeverityAttention, InboxKind: InboxHealth, DismissCooldown: true,
		},
		KindMCPLogin: {
			Kind: KindMCPLogin, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
		KindToolsReview: {
			Kind: KindToolsReview, Severity: SeverityAttention, InboxKind: InboxHealth,
		},
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func runFailedActions(runID string) []InboxAction {
	if runID == "" {
		return []InboxAction{}
	}
	return []InboxAction{
		{Kind: ActionViewRun, Route: "/v1/runs/" + runID, Label: "View run"},
		{Kind: ActionRetry, Route: "/v1/runs/" + runID + "/retry", Label: "Retry"},
	}
}

func unmarshalActions(raw string) []InboxAction {
	out := []InboxAction{}
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		return []InboxAction{}
	}
	return out
}

func parseTime(s string) time.Time { return store.ParseTS(s) }

// jobRef is the job part of a subject: the ID, which a rename keeps.
func (o RaiseOpts) jobRef() string { return firstNonEmpty(o.JobID, o.JobName) }

// fillJob resolves JobID from JobName (an index name)
// or JobName from JobID. A name with no live row keeps an empty JobID.
func (s *Service) fillJob(ctx context.Context, o *RaiseOpts) error {
	db := s.st.DB()
	switch {
	case o.JobID == "" && o.JobName != "" && o.WorkspaceID != "":
		err := db.QueryRowContext(ctx, `SELECT id FROM job_index WHERE workspace_id=? AND name=? AND retired_at IS NULL
			LIMIT 1`, o.WorkspaceID, o.JobName).Scan(&o.JobID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	case o.JobID != "" && o.JobName == "":
		err := db.QueryRowContext(ctx, `SELECT name FROM job_index WHERE id=?`, o.JobID).Scan(&o.JobName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func (o RaiseOpts) defaultSubject() string {
	switch o.Kind {
	case KindWaiting:
		return "run/" + o.RunID
	case KindAuthMissing:
		return "harness/" + o.Harness
	case KindHarnessUpdateFailed:
		return "harness-update/" + o.Harness
	case KindLimitExceeded, KindUsageWarning:
		return "harness/" + firstNonEmpty(o.Harness, o.Connector)
	case KindSecretSourceLocked:
		return "secret_source/" + o.Connector
	case KindConnectorUnhealthy, KindConnectorAuthRequired, KindConnectorUpdate,
		KindConnectorSubscriptionFailed, KindConnectorSubscriptionAction:
		return "connector/" + o.Connector
	case KindRunFailed:
		return "job/" + o.WorkspaceID + "/" + o.jobRef()
	case KindAgentEscalation:
		return "agent/" + o.WorkspaceID + "/" + o.jobRef()
	case KindBudgetExceeded:
		return "budget/" + o.WorkspaceID + "/" + o.jobRef()
	case KindMemoryInvalid:
		return "memory/" + o.WorkspaceID + "/" + o.jobRef()
	case KindResumeExhausted:
		if o.SessionID != "" {
			return "session/" + o.SessionID
		}
		return "run/" + o.RunID
	case KindMachineDown:
		return "machine"
	case KindSendFailed:
		return "outbox"
	case KindActionsInvalid:
		return "actions/" + o.WorkspaceID + "/" + o.jobRef()
	case KindTriggerFlood:
		return "flood/" + o.WorkspaceID + "/" + o.jobRef()
	case KindRequest, KindRequestUndelivered:
		return "request/" + o.RequestID
	case KindChainLimited:
		return "chain/" + o.TraceID
	case KindArtifactMissing:
		return "artifact/" + o.RunID
	case KindJobStalled:
		return "stalled/" + o.WorkspaceID + "/" + o.jobRef()
	case KindSkipBlocked:
		return "blocked/" + o.WorkspaceID + "/" + o.jobRef()
	case KindRunStuck:
		return "stuck/" + o.RunID
	case KindRequestReminder:
		return "request-reminder/" + o.RequestID
	case KindHarnessPaused:
		return "pause/" + o.Harness
	case KindHarnessBackup:
		return "backup/" + o.Harness
	}
	return o.Kind.String()
}

// defaultBody is the item body of a kind that has one by default.
func (o RaiseOpts) defaultBody() string {
	if o.Kind == KindSendHeld {
		return "The person is not on the contact list of " + cmp.Or(o.names.Agent, "the agent") + "."
	}
	return ""
}

// defaultTitle is the item title and the mail subject: one sentence that
// starts with a name.
func (o RaiseOpts) defaultTitle() string { //nolint:gocyclo,cyclop,funlen // one row per kind
	n := o.names
	who := cmp.Or(n.Owner(), "A job")
	app := cmp.Or(n.App, "An AI app")
	conn := cmp.Or(n.Connection, "A connection")
	switch o.Kind {
	case KindWaiting:
		return who + " waits for you"
	case KindAuthMissing:
		return app + " needs you to log in"
	case KindLimitExceeded:
		return app + " reached its usage limit"
	case KindUsageWarning:
		return app + " is close to its usage limit"
	case KindConnectorUnhealthy:
		return conn + " stopped working"
	case KindRunFailed:
		return who + " failed"
	case KindMemoryInvalid:
		return who + " cannot save its memory"
	case KindResumeExhausted:
		return who + " could not continue its run"
	case KindMachineDown:
		return "This machine stopped answering"
	case KindSendFailed:
		return "A message did not send"
	case KindActionsInvalid:
		return who + " did not start: a connection is not ready"
	case KindConnectorAuthRequired:
		return conn + " needs you to log in again"
	case KindSecretSourceLocked:
		return conn + " is locked"
	case KindConnectorUpdate:
		return "Update available for " + conn
	case KindConnectorSubscriptionFailed:
		return "A watch of " + conn + " failed"
	case KindConnectorSubscriptionAction:
		return conn + " needs your help with a watch"
	case KindRequest:
		return who + " asks you to decide"
	case KindRequestUndelivered:
		return who + " did not get your answer"
	case KindTriggerFlood:
		return who + " gets too many events"
	case KindChainLimited:
		return who + " could not ask another agent"
	case KindHarnessUpdateFailed:
		return app + " did not update"
	case KindArtifactMissing:
		return who + " did not save its report"
	case KindArtifactAccess:
		return "An artifact wants to use a connection"
	case KindAppApproval:
		return "An app waits for you"
	case KindAppScheduleFailed:
		return "A schedule of an app fails"
	case KindAppReview:
		return "An app has something to look at"
	case KindEmailHeld:
		return "A reply waits for you"
	case KindSendHeld:
		return "Message to a new person"
	case KindRouteWait:
		return "Choose who gets a " + conn + " message"
	case KindSkillCreated:
		return who + " made a new skill"
	case KindTemplateJobRemoved:
		return who + " has a job that its template removed"
	case KindTemplateUpdate:
		return "A template has an update"
	case KindJobStalled:
		return who + " stopped working"
	case KindRunStuck:
		return "A run of " + who + " does not end"
	case KindSkipBlocked:
		return who + " skips its runs"
	case KindRequestReminder:
		return who + " still waits for your answer"
	case KindHarnessPaused:
		return app + " is paused near its usage limit"
	case KindHarnessBackup:
		return app + " uses its backup"
	case KindPauseEnded:
		return "A pause ended"
	case KindWorkspaceTaken:
		return "A workspace now runs on another machine"
	case KindAgentEscalation:
		return who + " needs your help"
	case KindBudgetExceeded:
		return who + " went over its monthly budget"
	case KindAgentProposal:
		return who + " wants to change its instructions"
	case KindToolNeeded:
		return "This job needs " + cmp.Or(toolOfAsk(o.Subject), "a tool")
	case KindToolChanged:
		return cmp.Or(toolOfChange(o.Subject).tool, "A tool") + " changed on this machine"
	case KindMCPLogin:
		return "Log in to " + cmp.Or(strings.TrimPrefix(o.Subject, "mcp-login/"), "an MCP server") + " for runs"
	case KindToolsReview:
		return "Choose what runs use from this machine"
	case KindQuestion:
		return who + " asks a question"
	case KindPhonePair:
		return "A phone asks to pair"
	}
	return string(o.Kind)
}

func (o RaiseOpts) defaultActions(id string) []InboxAction {
	if len(o.Actions) > 0 {
		return o.Actions
	}
	switch o.Kind {
	case KindRequest, KindRequestReminder:
		if o.RunID == "" {
			return []InboxAction{{Kind: ActionReview, Route: "/inbox/" + id, Label: "Open"}}
		}
		route := "/run/" + url.PathEscape(o.RunID) + "?tab=session&request=" + url.QueryEscape(o.RequestID)
		return []InboxAction{{Kind: ActionReview, Route: route, Label: "Open"}}
	case KindQuestion:
		id := strings.TrimPrefix(o.Subject, "question/")
		if id == "" {
			return []InboxAction{}
		}
		base := "/v1/questions/" + url.PathEscape(id)
		return []InboxAction{
			{Kind: ActionAnswer, Route: base + "/answer", Label: "Answer", Default: true},
			{Kind: ActionCloseQuestion, Route: base + "/close", Label: "Close"},
		}
	case KindWaiting:
		if o.RunID == "" {
			return []InboxAction{}
		}
		return []InboxAction{{Kind: ActionOpenSession, Route: "/v1/runs/" + o.RunID + "/attach", Label: "Open session"}}
	case KindRunFailed, KindJobStalled:
		return runFailedActions(o.RunID)
	case KindRunStuck, KindSkipBlocked:
		if o.RunID == "" {
			return []InboxAction{}
		}
		return []InboxAction{
			{Kind: ActionStopRun, Route: "/v1/runs/" + o.RunID + "/kill", Label: "Stop run"},
			{Kind: ActionViewRun, Route: "/v1/runs/" + o.RunID, Label: "View run"},
		}
	case KindArtifactMissing:
		if o.RunID == "" {
			return []InboxAction{}
		}
		return []InboxAction{{Kind: ActionViewRun, Route: "/v1/runs/" + o.RunID, Label: "View run"}}
	case KindMemoryInvalid:
		return memoryActions(o)
	case KindHarnessPaused:
		if o.PauseID == "" {
			return []InboxAction{}
		}
		return []InboxAction{
			{Kind: ActionResume, Route: "/v1/pauses/" + url.PathEscape(o.PauseID) + "/resume", Label: "Resume now"},
			{Kind: ActionReview, Route: "/settings/harnesses", Label: "Change the end"},
		}
	case KindHarnessBackup:
		acts := []InboxAction{{Kind: ActionReview, Route: "/settings/harnesses?configure=" + url.QueryEscape(o.Harness) + "&tab=limits",
			Label: "Open " + appLabel(o.Harness)}}
		if o.PauseID != "" {
			acts = append(acts, InboxAction{Kind: ActionHold, Route: "/v1/pauses/" + url.PathEscape(o.PauseID) + "/hold", Label: "Pause instead"})
		}
		return acts
	case KindArtifactAccess:
		return artifactAccessActions(strings.TrimSuffix(strings.TrimPrefix(o.Subject, "artifact/"), "/access"))
	case KindAppApproval:
		return AppApprovalActions(strings.TrimSuffix(strings.TrimPrefix(o.Subject, "app/"), "/approval"), false)
	case KindAppScheduleFailed, KindAppReview:
		id, _, _ := strings.Cut(strings.TrimPrefix(o.Subject, "app/"), "/")
		return []InboxAction{{Kind: ActionReview, Route: "/apps/" + url.PathEscape(id), Label: "Open the app"}}
	case KindEmailHeld:
		return emailHeldActions(strings.TrimPrefix(o.Subject, "email/held/"))
	case KindSendHeld:
		return sendHeldActions(connectors.HeldSend{
			OutboxID: strings.TrimPrefix(o.Subject, "send/held/"),
			Scopes:   []contacts.Scope{contacts.ScopeContact}, Default: contacts.ScopeContact,
		})
	case KindConnectorAuthRequired:
		route := "/connectors/" + url.PathEscape(o.Connector) + "?tab=login"
		return []InboxAction{{Kind: ActionLogIn, Route: route, Label: "Log in"}}
	case KindSecretSourceLocked:
		route := "/connectors/" + url.PathEscape(o.Connector) + "?tab=login"
		return []InboxAction{{Kind: ActionLogIn, Route: route, Label: "Unlock"}}
	case KindConnectorSubscriptionFailed, KindConnectorSubscriptionAction:
		route := "/connectors/" + url.PathEscape(o.Connector) + "?tab=events"
		return []InboxAction{{Kind: ActionReview, Route: route, Label: "Open"}}
	case KindConnectorUpdate:
		return []InboxAction{{Kind: ActionUpdate, Route: "/v1/connectors/" + url.PathEscape(o.Connector) + "/update", Label: "Update"}}
	case KindTemplateUpdate:
		return []InboxAction{{Kind: ActionReview, Route: o.templateUpdateRoute(), Label: "Review update"}}
	case KindHarnessUpdateFailed:
		return []InboxAction{{Kind: ActionUpdate, Route: "/v1/harnesses/" + url.PathEscape(o.Harness) + "/update", Label: "Try again"}}
	case KindAuthMissing:
		name := firstNonEmpty(o.Harness, o.Connector)
		if name == "" {
			return []InboxAction{}
		}
		return []InboxAction{{Kind: ActionReAuth, Route: "/v1/harnesses/" + name + "/login", Label: "Log in"}}
	case KindSkillCreated:
		return skillCreatedActions(strings.TrimPrefix(o.Subject, "skill/"), o.Pending)
	case KindToolNeeded:
		return ToolAskActions(o.Subject, ToolAskUndeclared)
	case KindToolChanged:
		return toolChangedActions(o.Subject)
	case KindAgentProposal:
		if o.Subject == "" {
			return []InboxAction{}
		}
		return []InboxAction{{Kind: ActionReview, Route: "/inbox?proposal=" + strings.TrimPrefix(o.Subject, "proposal/"), Label: "Review"}}
	}
	return []InboxAction{}
}

// Cases of a tool ask.
const (
	ToolAskUndeclared = "undeclared"
	ToolAskNeedsAdmin = "needs_admin"
	ToolAskNoSource   = "no_source"
)

// ToolAskActions are the actions of one tool ask. The subject is
// tool/ask/<id>/<tool>.
func ToolAskActions(subject, askCase string) []InboxAction {
	id, tool, _ := strings.Cut(strings.TrimPrefix(subject, ToolAskSubject), "/")
	if id == "" {
		return []InboxAction{}
	}
	base := "/v1/tools/asks/" + url.PathEscape(id)
	notNow := InboxAction{Kind: ActionToolDismiss, Route: base + "/dismiss", Label: "Not now"}
	switch askCase {
	case ToolAskNeedsAdmin:
		return []InboxAction{{Kind: ActionToolCheck, Route: base + "/check", Label: "Check again", Default: true}, notNow}
	case ToolAskNoSource:
		prompt := fmt.Sprintf("A job needs the tool `%s`, but Trebi cannot find a download of it for this machine. Help me get it, then add it to the tools of Trebi.", tool)
		return []InboxAction{{Kind: ActionFix, Route: "/assistant?prompt=" + url.QueryEscape(prompt), Label: "Ask assistant"}, notNow}
	}
	return []InboxAction{{Kind: ActionToolAdd, Route: base + "/add", Label: "Add " + cmp.Or(tool, "the tool"), Default: true}, notNow}
}

// toolOfAsk reads the tool of a tool/ask/<id>/<tool> subject.
func toolOfAsk(subject string) string {
	parts := strings.SplitN(strings.TrimPrefix(subject, ToolAskSubject), "/", 2)
	if len(parts) != 2 {
		return ""
	}
	return parts[1]
}

type toolChange struct{ tool, locked, local string }

// toolOfChange reads a tool/changed/<tool> <locked>→<local> subject.
func toolOfChange(subject string) toolChange {
	tool, rest, _ := strings.Cut(strings.TrimPrefix(subject, ToolChangedSubject), " ")
	locked, local, _ := strings.Cut(rest, "→")
	return toolChange{tool: tool, locked: locked, local: local}
}

// toolChangedActions let the user follow the version of this machine, or
// keep the locked version for jobs.
func toolChangedActions(subject string) []InboxAction {
	c := toolOfChange(subject)
	if c.tool == "" {
		return []InboxAction{}
	}
	route := "/v1/tools/" + url.PathEscape(c.tool) + "/pin"
	return []InboxAction{
		{Kind: ActionToolPin, Route: route, Label: "Follow this machine", Body: json.RawMessage(`{"keep":false}`), Default: true},
		{Kind: ActionToolKeep, Route: route, Label: "Keep " + cmp.Or(c.locked, "the earlier version") + " for jobs", Body: json.RawMessage(`{"keep":true}`)},
	}
}

// artifactAccessActions let the user allow or deny the pending operations
// of one artifact, or open its access list.
func artifactAccessActions(id string) []InboxAction {
	route := "/v1/artifacts/" + url.PathEscape(id) + "/access/decide"
	return []InboxAction{
		{Kind: ActionApprove, Route: route, Label: "Allow", Body: json.RawMessage(`{"decision":"allow"}`), Default: true},
		{Kind: ActionReview, Route: "/artifacts/" + url.PathEscape(id) + "?details=access", Label: "Review"},
		{Kind: ActionDeny, Route: route, Label: "Deny", Body: json.RawMessage(`{"decision":"deny"}`)},
	}
}

// AppApprovalActions let the user allow or deny the approval of one app, or
// open its settings. The allow action starts the app when the app has a
// service. apps.Approvals sets them, because it knows the newest version.
func AppApprovalActions(id string, service bool) []InboxAction {
	route := "/v1/apps/" + url.PathEscape(id) + "/approval/decide"
	allow := "Allow"
	if service {
		allow = "Allow and start"
	}
	return []InboxAction{
		{Kind: ActionApprove, Route: route, Label: allow, Body: json.RawMessage(`{"decision":"allow"}`), Default: true},
		{Kind: ActionReview, Route: "/apps/" + url.PathEscape(id) + "?tab=settings&details=approval", Label: "Show details"},
		{Kind: ActionDeny, Route: route, Label: "Deny", Body: json.RawMessage(`{"decision":"deny"}`)},
	}
}

// itemPeopleOf gives each name its role from the people. A name that the
// people do not hold is a member. A name comes once.
func itemPeopleOf(people audience.People, names []string) []ItemPerson {
	out := make([]ItemPerson, 0, len(names))
	for _, name := range names {
		if slices.ContainsFunc(out, func(p ItemPerson) bool { return strings.EqualFold(p.Name, name) }) {
			continue
		}
		p, _ := people.Lookup(name)
		role := audience.RoleMember
		if p.Admin() {
			role = audience.RoleAdmin
		}
		out = append(out, ItemPerson{Name: cmp.Or(p.Name, name), Role: role})
	}
	return out
}

// memoryActions open the memory tab of the job or agent, or start the
// assistant with a repair prompt. Both routes are UI routes.
func memoryActions(o RaiseOpts) []InboxAction {
	if o.WorkspaceID == "" || o.JobName == "" {
		return []InboxAction{}
	}
	noun, name := memoryOwner(o.JobName)
	page := "/jobs/" + url.PathEscape(o.WorkspaceID) + "/" + url.PathEscape(name)
	if noun == "agent" {
		page = "/agents/" + url.PathEscape(o.WorkspaceID) + "/" + url.PathEscape(name)
	}
	prompt := fmt.Sprintf("Repair the memory of %s `%s` in workspace `%s`. Read it, fix each problem that the check finds, and keep every entry.", noun, name, o.WorkspaceID)
	return []InboxAction{
		{Kind: ActionReview, Route: page + "?tab=memory", Label: "Open memory"},
		{Kind: ActionFix, Route: "/assistant?prompt=" + url.QueryEscape(prompt), Label: "Repair with assistant"},
	}
}

// skillCreatedActions are the actions of a new skill. ref is
// <scope>/<owner-id>/<name>.
func skillCreatedActions(ref string, pending bool) []InboxAction {
	parts := strings.Split(ref, "/")
	if len(parts) != 3 {
		return []InboxAction{}
	}
	q := "?scope=" + url.QueryEscape(parts[0]) + "&owner=" + url.QueryEscape(parts[1])
	page := "/skills/" + url.PathEscape(parts[2]) + q
	actions := []InboxAction{
		{Kind: ActionChangeScope, Route: page + "&dialog=scope", Label: "Change scope…"},
		{Kind: ActionReview, Route: page, Label: "Open"},
	}
	if pending {
		actions = append(actions, InboxAction{Kind: ActionApprove, Route: "/v1/skills/" + url.PathEscape(parts[2]) + "/approve" + q, Label: "Approve"})
	}
	return actions
}

func emailHeldActions(msgID string) []InboxAction {
	base := "/v1/email/messages/" + url.PathEscape(msgID)
	return []InboxAction{
		{Kind: ActionEmailReleaseOnce, Route: base + "/release?scope=once", Label: "Let the agent read it"},
		{Kind: ActionEmailReleaseThread, Route: base + "/release?scope=thread", Label: "Allow in this thread"},
		{Kind: ActionEmailReleaseSender, Route: base + "/release?scope=sender", Label: "Always allow this sender"},
		{Kind: ActionEmailReleaseDomain, Route: base + "/release?scope=domain", Label: "Always allow this domain"},
		{Kind: ActionEmailIgnore, Route: base + "/ignore", Label: "Ignore"},
	}
}

// sendHeldActions are the decisions on a held send: once, each level that
// the send offers, then cancel. The routes carry the scope in the query,
// because the UI posts only the route. Trebi writes the labels and the
// buttons, so every surface shows the same words.
func sendHeldActions(h connectors.HeldSend) []InboxAction {
	base := "/v1/outbox/" + url.PathEscape(h.OutboxID)
	n := h.Names
	contact, parent, conn := cutName(n.Contact), cutName(n.Parent), cutName(n.Connection)
	room, group := cmp.Or(n.RoomWord, "chat"), cmp.Or(n.ParentWord, "group")
	acts := []InboxAction{{Kind: ActionSendRelease, Route: base + "/release?scope=once", Label: "Send once", Button: "Send once"}}
	for _, sc := range h.Scopes {
		a := InboxAction{Route: base + "/release?scope=" + string(sc), Default: sc == h.Default}
		switch sc {
		case contacts.ScopeContact:
			a.Kind = ActionSendAllowContact
			switch {
			case n.DM:
				a.Label = "This person"
			case n.Email:
				a.Label = "This address"
			default:
				a.Label = "This " + room
			}
			a.Label += paren(contact)
			a.Button = allowButton(contact, "Send and add to contacts")
		case contacts.ScopeParent:
			a.Kind = ActionSendAllowParent
			a.Label = "All " + plural(room) + " in " + cmp.Or(parent, "this "+group)
			if n.Email {
				a.Label = "Anyone at " + cmp.Or(parent, "this domain")
			}
			a.Button = allowButton(parent, "Send and allow the "+group)
		case contacts.ScopeConnection:
			a.Kind = ActionSendAllowConnection
			a.Label = "All " + plural(room) + " of " + cmp.Or(conn, "this connection")
			a.Button = allowButton(conn, "Send and allow the connection")
		default:
			continue
		}
		acts = append(acts, a)
	}
	return append(acts, InboxAction{Kind: ActionSendCancel, Route: base + "/cancel", Label: "Do not send", Button: "Do not send"})
}

func allowButton(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return "Send and allow " + name
}

func paren(name string) string {
	if name == "" {
		return ""
	}
	return " (" + name + ")"
}

// cutName shortens a name to 40 runes for a label.
func cutName(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return string(r)
}

// plural adds the English plural to a noun of a manifest.
func plural(w string) string {
	if w == "" {
		return w
	}
	for _, end := range []string{"s", "x", "ch", "sh"} {
		if strings.HasSuffix(w, end) {
			return w + "es"
		}
	}
	return w + "s"
}

// notifyEnv is the extra env of a connector alert send.
func (o RaiseOpts) notifyEnv(id string) map[string]string {
	return map[string]string{
		"TREBI_ALERT_KIND":      string(o.Kind),
		"TREBI_ALERT_TOOL":      o.Harness,
		"TREBI_ALERT_TASK_ID":   o.RunID,
		"TREBI_ALERT_JOB":       o.JobName,
		"TREBI_ALERT_WORKSPACE": o.WorkspaceID,
		"TREBI_ALERT_MESSAGE":   o.Title,
		"TREBI_ALERT_HINT":      o.Hint,
		"TREBI_ALERT_BODY":      o.Body,
		"TREBI_ALERT_RESUME":    id,
		"TREBI_ALERT_CONNECTOR": o.Connector,
	}
}

// pushText is the short text of a chat alert: the title, the body, and
// the link with its button label.
func (o RaiseOpts) pushText(link, label string) string {
	text := o.Title
	if o.Body != "" {
		text += "\n\n" + o.Body
	}
	if link != "" {
		text += "\n\n" + label + ": " + link
	}
	return text
}

// scope is the notify scope of the alert. An alert with no workspace fans
// out to the workspaces that it affects: those that see its connection, or
// else every live workspace.
func (s *Service) scope(ctx context.Context, o RaiseOpts) notify.Scope {
	sc := notify.Scope{WorkspaceID: o.WorkspaceID, Job: o.JobName, Kind: string(o.Kind)}
	if o.WorkspaceID != "" {
		return sc
	}
	live, err := workspaces.New(s.st).LiveIDs(ctx)
	if err != nil {
		s.log.Warn("alert scope", "error", err)
		return sc
	}
	if o.Connector == "" || s.opts.ConnectionSees == nil {
		sc.Workspaces = live
		return sc
	}
	for _, id := range live {
		if s.opts.ConnectionSees(o.Connector, id) {
			sc.Workspaces = append(sc.Workspaces, id)
		}
	}
	return sc
}

// emailSubject is the mail subject. The thread comes from the inbox item,
// so the subject holds no key.
func (o RaiseOpts) emailSubject() string {
	return "[Trebi] " + o.Title
}

// Fallback link of an item with no page of its own.
const openInTrebi = "Open in Trebi"

// link is the UI page of the item under base and the button label: the
// first action that is a UI page, else the page of the object, else the
// inbox item. An empty base gives no link.
func (o RaiseOpts) link(id, base string) (string, string) {
	if base == "" {
		return "", ""
	}
	route, label := o.page(id)
	return strings.TrimRight(base, "/") + route, label
}

func (o RaiseOpts) page(id string) (string, string) { //nolint:cyclop,gocyclo // one row per kind
	for _, a := range o.defaultActions(id) {
		if a.Route == "" || strings.HasPrefix(a.Route, "/v1/") {
			continue
		}
		if o.Kind == KindRequest || o.Kind == KindRequestReminder {
			return a.Route, "Answer"
		}
		return a.Route, a.Label
	}
	harnessPage := "/settings/harnesses"
	switch o.Kind {
	case KindAuthMissing:
		if o.Harness != "" {
			return harnessPage + "/" + url.PathEscape(o.Harness) + "/login", "Log in"
		}
	case KindUsageWarning, KindLimitExceeded:
		return harnessPage, "Open usage"
	case KindHarnessUpdateFailed:
		return harnessPage, "Try again"
	case KindConnectorUpdate:
		return "/connectors/" + url.PathEscape(o.Connector), "Update"
	case KindConnectorUnhealthy:
		return "/connectors/" + url.PathEscape(o.Connector), "Open " + cmp.Or(o.names.Connection, "connection")
	case KindSendFailed:
		if row, ok := strings.CutPrefix(o.Subject, "outbox/"); ok {
			return "/history/outbox/" + url.PathEscape(row), "Open message"
		}
	case KindWaiting:
		if o.RunID != "" && o.Body != "" {
			return "/run/" + url.PathEscape(o.RunID) + "?tab=session", "Answer"
		}
		if o.RunID != "" {
			return "/run/" + url.PathEscape(o.RunID) + "?tab=session", "Open session"
		}
	case KindQuestion:
		return "/inbox/" + id, "Answer"
	}
	if o.RunID != "" {
		return "/run/" + url.PathEscape(o.RunID), "Open run"
	}
	if o.WorkspaceID != "" && o.JobName != "" {
		noun, name := memoryOwner(o.JobName)
		if noun == "agent" {
			return "/agents/" + url.PathEscape(o.WorkspaceID) + "/" + url.PathEscape(name), "Open " + cmp.Or(o.names.Agent, "agent")
		}
		return "/jobs/" + url.PathEscape(o.WorkspaceID) + "/" + url.PathEscape(name), "Open job"
	}
	return "/inbox/" + id, openInTrebi
}

// templateUpdateRoute is the page of the update dialog. The subject is
// template/<workspace id|global>/<name>.
func (o RaiseOpts) templateUpdateRoute() string {
	rest, _ := strings.CutPrefix(o.Subject, "template/")
	ws, name, _ := strings.Cut(rest, "/")
	route := "/agents/templates/" + url.PathEscape(name) + "?scope=installed"
	if ws != "" && ws != "global" {
		route += "&ws=" + url.QueryEscape(ws)
	}
	return route + "&dialog=update"
}

// publicURL is the base of the links in alert mail.
func (s *Service) publicURL() string {
	return cmp.Or(s.opts.PublicURL, home.APIJSONURL())
}

// emailText is the mail body: what happened, then what to do. The email
// service adds the button and the details line.
func (o RaiseOpts) emailText() string {
	var parts []string
	for _, line := range []string{o.Body, o.Hint} {
		if line != "" {
			parts = append(parts, line)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (s *Service) doctorProvider() func() []DoctorFinding {
	s.provMu.RLock()
	defer s.provMu.RUnlock()
	return s.opts.Doctor
}
