// Package daemon owns long-running trebid workers.
package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/ext"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/drafts"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/onboarding"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/proposals"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/relay"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runitems"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/speech"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/stepactions"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/webhooks"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Options for the control plane.
type Options struct {
	Shadow bool // no connectors / no schedule fire / no queue drain of auto producers
	Drain  bool
	// ScheduleInterval overrides the schedule ticker (default 15s). Tests may set 50ms.
	ScheduleInterval time.Duration
	// FollowUpInterval overrides the follow-up ticker (default 15s). Tests may set 50ms.
	FollowUpInterval time.Duration
	// QueueInterval overrides the queue worker tick (default 2s).
	QueueInterval time.Duration
	// AlertsInterval overrides the AlertService poll tick (default 2s).
	AlertsInterval time.Duration
	// RecordsTick is the read of the live changes of the app records (default 250ms).
	RecordsTick time.Duration
	// AppFeedInterval is the longest time between two reads of the record change feeds (default 5s).
	AppFeedInterval time.Duration
	// AppEventsInterval is the time between two deliveries of events to the apps (default 5s).
	AppEventsInterval time.Duration
	// ReminderInterval is the time between two looks for due reminders of the apps (default 30s).
	ReminderInterval time.Duration
	// ReviewInterval is the time between two looks for a waiting security review of an app (default 5s).
	ReviewInterval time.Duration
	// DoctorInterval overrides the longest time between two doctor syncs (default 60s).
	DoctorInterval time.Duration
	// TurnWatchInterval overrides the transcript watcher tick (default 2s).
	TurnWatchInterval time.Duration
	// ReaperInterval overrides the runs reaper sweep (default 5s).
	ReaperInterval time.Duration
	// RequestsInterval is the request expiry sweep (default 1m).
	RequestsInterval time.Duration
	// AnswerInterval is the time between two looks for an answer that must go
	// back to the chat that asked (default 2s).
	AnswerInterval time.Duration
	// AuthProbeInterval is how often blocked harnesses are re-probed (default 5m; tests 50ms).
	AuthProbeInterval time.Duration
	// EmailInterval overrides the inbound mail poll tick (default: the
	// configured poll_interval, else 30s; tests 50ms).
	EmailInterval time.Duration
	// OutboxInterval overrides the outbox and typing tick (default 1s).
	OutboxInterval time.Duration
	// StateSweepInterval is the state TTL and retired-owner sweep (default 1h).
	StateSweepInterval time.Duration
	// DirectInterval is how often the direct phone listener follows the
	// gate (default 5s). A bind failure waits DirectRetry (default 1m).
	DirectInterval time.Duration
	DirectRetry    time.Duration
	// UpdateCheckInterval is the connector and template update check (default
	// 24h). The first check runs after 10m, or after the interval when it is
	// shorter.
	UpdateCheckInterval time.Duration
	// RosterInterval is the cloud roster refresh (default 5m).
	RosterInterval time.Duration
	// PauseInterval is the pause expiry and auto pause tick (default 10s).
	PauseInterval time.Duration
	// CompactInterval is the dataset compaction tick (default 1h).
	CompactInterval time.Duration
	// ShareInterval is the tick that follows artifact events for the hosted
	// shares (default 2s). ShareRetryInterval is the retry of a failed share (default 5m).
	ShareInterval      time.Duration
	ShareRetryInterval time.Duration
	// ToolsCheckInterval is the tool mismatch check (default
	// toolbed.check_interval, else 5m).
	ToolsCheckInterval time.Duration
	// Now is the queue and trigger policy clock (default time.Now). Tests
	// replace it to pass rate windows without a real wait.
	Now func() time.Time
	Ext ext.Set
	// Version is the daemon version a connector sees in initialize.
	Version string
	// Elements holds the page library of the render check of apps. Nil renders none.
	Elements *elements.Library
}

// ControlPlane wires workers to services.
type ControlPlane struct {
	Store      *store.Store
	Runs       *runs.Service
	Workspaces *workspaces.Service
	Files      *files.Service
	Skills     *skills.Service
	Schedule   *schedule.Service
	Connectors *connectors.Service
	// Secrets binds secret names to sources and resolves them at run start.
	Secrets       *secretsvc.Service
	Catalog       *registry.Live
	Policy        *dispatch.Policy
	Reaper        *runs.Reaper
	Alerts        *alerts.Service
	Conversations *conversations.Service
	// Audience stamps the people of each room and holds the room shares.
	Audience *audience.Service
	// SignIn keeps the passwords of the people and the signed-in browsers of the apps.
	SignIn *signin.Service
	// Journal records what happened for each agent family.
	Journal *journal.Service
	// Questions holds the open questions to people.
	Questions *questions.Service
	// FollowUps holds the one-time agent wakes.
	FollowUps *followups.Service
	// Drafts proposes agents and jobs.
	Drafts *drafts.Service
	// resultSeq is the last bus event that postThreadResults read.
	resultSeq int64
	Channels  *channels.Service
	// Speech turns voice into text on this machine. The API and the channel
	// files share it, because it runs one recording at a time.
	Speech *speech.Service
	// uploads holds the files of messages, and media copies those of channel events.
	uploads *uploads.Store
	media   *channels.Media
	Outbox  *outbox.Service
	// Router resolves alert and test routes.
	Router  *notify.Resolver
	Harness *harness.Service
	// Usage reads the plan limits of each logged-in harness.
	Usage     *harness.UsagePoller
	Email     *email.Service
	Proposals *proposals.Service
	// Changes prunes the kept and undone change records of the step jobs.
	Changes *jobchanges.Service
	Cloud   *cloudlink.Service
	// Machines keeps the self machine row and the heartbeat summary.
	Machines *machines.Service
	// Toolbed owns the tools of runs and the tool asks.
	Toolbed *toolbed.Service
	// RunItems owns which skills, MCP servers, and instructions runs get.
	RunItems *runitems.Service
	// Folders holds the links of folders on this machine to workspaces.
	Folders *folders.Service
	// Links holds the peer links to the other machines of the account.
	Links *machines.Links
	// Backup sends the locked backups of this machine to the cloud.
	Backup    *backup.Service
	Mobile    *mobile.Service // nil until StartPhones
	Relay     *relay.Hub      // nil until StartPhones
	phones    PhoneCloud      // nil until StartPhones
	moves     *moves.Service  // finds the workspaces that another machine took
	takenKick chan struct{}
	Webhooks  *webhooks.Service
	Launcher  *launch.Launcher
	Requests  *requests.Service
	Chains    *chains.Service
	Artifacts *artifacts.Service
	// Apps holds the apps of this machine. It reaches the artifact save through Artifacts.
	Apps *apps.Service
	// AppSupervisor runs the service of each app. The listener of the app address asks it for a service that sleeps.
	AppSupervisor *apps.Supervisor
	// AppSchedules runs the schedules of the apps.
	AppSchedules *apps.ScheduleRunner
	// AppNotifier sends the notices of the apps.
	AppNotifier *apps.Notifier
	// AppReminders sends the reminders of the records.
	AppReminders *apps.Reminders
	// AppRecords are the records of the apps. The listener of the app address serves them.
	AppRecords *apps.Records
	AppFiles   *apps.Files
	// AppFeed is the change feed of the records.
	AppFeed *apps.ChangeFeed
	// AppSnapshots are the fast copies of the records.
	AppSnapshots *apps.Snapshots
	appFeedKick  chan struct{}
	events       appEvents
	// AppTokens holds the tokens that let a service open the bridge of its artifact.
	AppTokens *apps.Tokens
	// AppApprovals asks a person before the first start of a service and before an app opens on the private network. It is the gate of AppSupervisor.
	AppApprovals *apps.Approvals
	// AppReviews keeps the security reviews of the apps.
	AppReviews *apps.Reviews
	// AppChats runs the chat threads of the apps.
	AppChats *apps.Chats
	// Shares keeps the hosted share of each artifact in the cloud.
	Shares *artifacts.Shares
	// SharePasswords keeps the saved passwords that shares use.
	SharePasswords *artifacts.SharePasswords
	// ArtifactModel answers the ask capability of a page.
	ArtifactModel artifacts.Model
	Decisions     *decisions.Service
	Parker        *runs.Parker
	State         *state.Store
	// Pauses holds new work of a harness, a workspace, an agent, or all.
	Pauses *pauses.Service
	// Onboarding holds the setup state of a first run.
	Onboarding *onboarding.Service
	Opts       Options

	// The assistant session stack (plan D). The API server binds these
	// through BindAssistant, so /v1 and the workers drive one set of
	// sessions.
	asst        *assistant.Manager
	asstStore   *assistant.Store
	asstResolve *assistant.Resolver
	asstDoctor  *assistant.Doctor
	asstRT      *agentwire.Runtime
	asstDisp    *toolDispatcher

	log   *slog.Logger
	queue *dispatch.Queue
	// launches are the launches of the queue worker in progress.
	launches *launchTable

	cancel context.CancelFunc
	wg     sync.WaitGroup

	turnMu     sync.Mutex
	turnCursor map[string]transcriptCursor

	startedAt  time.Time
	jobCacheMu sync.Mutex
	notify     *notifyLayers
	picker     *workspacePicker
	jobCache   map[string]parsedJob
}

// Assistant is the shared session manager.
func (c *ControlPlane) Assistant() *assistant.Manager { return c.asst }

// AssistantStore is the session and event store.
func (c *ControlPlane) AssistantStore() *assistant.Store { return c.asstStore }

// AssistantResolver merges settings defaults and workspace overrides.
func (c *ControlPlane) AssistantResolver() *assistant.Resolver { return c.asstResolve }

// AssistantDoctor reports assistant findings.
func (c *ControlPlane) AssistantDoctor() *assistant.Doctor { return c.asstDoctor }

// AssistantRuntime exposes the agent-wire runtime; tests inject the fake
// driver through SetDriver.
func (c *ControlPlane) AssistantRuntime() *agentwire.Runtime { return c.asstRT }

// SetToolDispatcher points the native session driver at the API server, so
// its tool calls reach the same /v1 surface.
func (c *ControlPlane) SetToolDispatcher(d tools.Dispatcher) {
	c.asstDisp.set(d)
}

// toolDispatcher is the late-bound dispatcher for the native loop. The
// daemon builds the sessions before the HTTP server exists.
type toolDispatcher struct {
	mu sync.Mutex
	d  tools.Dispatcher
}

func (t *toolDispatcher) set(d tools.Dispatcher) {
	t.mu.Lock()
	t.d = d
	t.mu.Unlock()
}

func (t *toolDispatcher) Dispatch(ctx context.Context, req request.HTTPRequest) (int, []byte, error) {
	t.mu.Lock()
	d := t.d
	t.mu.Unlock()
	if d == nil {
		return 0, nil, errors.New("no dispatcher bound")
	}
	return d.Dispatch(ctx, req)
}

type parsedJob struct {
	hash string
	job  *job.Job
	path string
	// tplRev and ownerHash are the template revision and the file hash of
	// the owner agent. A linked job reads both, so a change drops the entry.
	tplRev    int
	ownerHash string
}

// New builds a control plane.
func New(st *store.Store, opts Options) *ControlPlane {
	ws := workspaces.New(st)
	cfg, _ := config.Load()
	maxBytes := files.DefaultMaxBytes
	if cfg != nil {
		maxBytes = cfg.Files.MaxBytesOrDefault()
		ws.WithRoot(cfg.Workspaces.RootOrDefault())
	}
	fs := files.New(maxBytes)
	r := runs.New(st, ws, fs)
	sec := secretsvc.New(st, secrets.HomeDir(), nil, nil)
	sec.SetHarnessLabel(harness.Label)
	r.WithSecrets(sec)
	agentcli.SetSecretStatus(sec)
	r.SetMemoryResolver(ws)
	r.SetRelatedSwitch(ws)
	if cfg != nil {
		r.SetRelatedConfig(cfg.Defaults.Related.Resolved())
	}
	r.SetBudgetGate(ws)
	r.SetKitSource(ws)
	r.SetStepSource(ws)
	r.SetOutputsResolver(ws)
	pz := pauses.New(st)
	r.SetPauseGate(pz)
	limits := state.DefaultLimits()
	if cfg != nil {
		d := cfg.Defaults.State.Resolved()
		limits.OwnerRows, limits.OwnerBytes = d.MaxRows, d.MaxBytes
	}
	jr := journal.New(st)
	qs := questions.New(st, jr, ws)
	followUps := followups.New(st, followups.WithDefaultTimeZone(userTimeZone))
	r.WithJournal(jr).WithQuestions(qs)
	stateStore := state.NewStore(st.DB(), limits, r, nil).WithJournal(jr)
	jr.WithRecords(stateStore)
	r.SetStateBriefer(stateStore)
	ws.SetStateBriefer(stateStore)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	startedAt := opts.Now()
	q := dispatch.NewQueueWithClock(st, opts.Now)
	conv := conversations.New(st).WithRuns(r).WithQueue(q).WithWorkspaces(ws).WithJournal(jr)
	pol := dispatch.NewPolicy()
	sk := skills.New(st).WithOwners(ws).WithUsage(r)
	catalog := registry.NewLive(nil)
	gh := githublink.NewClient(nil, os.Getenv(githublink.EnvAPI), githublink.NewGHLogin())
	connector := connectors.New(st, ws, sk).WithVersion(opts.Version).WithConversations(r).
		WithQueue(q).WithBatchClock(dispatch.NewBatchClock(opts.Now())).WithJournal(jr).WithQuestions(qs).
		WithInstall(connectors.InstallConfig{Catalog: catalog, GitHub: gh})
	ws.Templates().WithSources(templates.Sources{GitHub: gh, Connections: connector, Connectors: catalog, Secrets: sec, Catalog: catalog})
	aud := audience.New(st, ws, connector.IDOf)
	conv.WithAudience(aud)
	conv.BindOwner(config.OwnerName)
	connector.WithAudience(aud)
	connector.BindReactions(conv)
	r.WithViewers(conv, aud)
	r.WithActions(connector).WithSkills(sk).WithTemplates(ws)
	tb := toolbed.New(st, toolbed.Options{Home: home.ToolbedDir(), Strict: cfg != nil && cfg.Toolbed.Strict(),
		Path: os.Getenv("PATH"), Build: opts.Version}).WithWorkspaces(ws).WithRuns(r).WithConnectors(connector)
	sk.WithToolbed(tb)
	folderApps, appsErr := folders.NewApps(folders.AppsOptions{TrebiHome: home.Base()})
	if appsErr != nil {
		slog.Default().Warn("folder apps", "err", appsErr)
	}
	foldersSvc := folders.New(st, ws, jr, folderApps)
	if cfg != nil {
		foldersSvc.SetRelatedConfig(cfg.Defaults.Related.Resolved())
	}
	r.WithTools(tb)
	connector.SetSecrets(sec)
	sec.SetProvider(connector.SecretProvider())
	ob := outbox.New(st)
	em := email.New(st).WithConversations(conv).WithOutbox(ob)
	r.WithEmail(em)
	var alertsSvc *alerts.Service // set below; the gate reads it on use
	sendGate := alerts.NewSendGate(func() *workspaces.Service { return ws }, func() *alerts.Service { return alertsSvc })
	ch := channels.New(st, ob, connector, conv, sendGate).WithJournal(jr).WithQuestions(qs)
	connector.OnStatus(func(ctx context.Context, instance, state string) {
		if state != protocol.StateConnected {
			sec.Forget(instance)
			return
		}
		if _, err := ob.Release(ctx, instance); err != nil {
			slog.Default().Warn("outbox release", "connector", instance, "err", err)
		}
	})
	ob.Register(outbox.KindEmail, em.Outbound(), emailPolicy)
	ob.Register(outbox.KindChannel, ch, channelPolicy)
	var reqSvc *requests.Service // set below; the asker reads it on use
	ops := connectors.NewOperations(connector, r, stepactions.NewAsker(func() *requests.Service { return reqSvc }), sendGate, ob).WithJournal(jr)
	ops.Register(ob)
	cl := cloudlink.New(st).WithMail(em)
	cloudAPI := config.DefaultCloudAPIURL
	if cfg != nil {
		cloudAPI = cfg.Cloud.APIURLOrDefault()
	}
	if authStore, err := mcpauth.OpenStore(atb.NewHome(home.ToolbedDir()).MCPAuth(), mcpauth.StoreOptions{Path: os.Getenv("PATH")}); err != nil {
		slog.Default().Error("mcpauth.store", "source", "daemon", "err", err)
	} else {
		connector.WithOAuth(mcpauth.NewClient(authStore, nil, mcpauth.Config{
			ClientName: "Trebi", ClientURI: "https://trebi.ai",
			CIMDURL: cloudAPI + "/oauth/client.json", ExtraRedirects: []string{cloudAPI + connectors.ReturnPath},
		}))
	}
	connector.WithCloudReturn(cloudAPI + connectors.ReturnPath)
	login := cloudLogin{cl: cl, conn: connector, url: cloudAPI + connectors.ReturnPath}
	connector.WithLoginCloud(login)
	cl.WithLogin(login)
	hk := webhooks.New(st, connector, cl)
	cl.WithWebhooks(hk)
	connector.WithHooks(hk)
	proposalSvc := proposals.NewService(st, fs, ws, r)
	changes := jobchanges.New(st, ws, r, st)
	launcher := launch.NewLauncher(ws, r).WithFollowUps(followUps)
	r.SetStepChildren(launcher)
	reqOpts := requests.Options{}
	if cfg != nil {
		reqOpts = requests.Options{ExpireAfter: cfg.Requests.ExpireAfterDuration(), Retain: cfg.Requests.RetainDuration()}
	}
	reqSvc = requests.NewService(st, r, cl, requests.NewReportStore(home.RequestsDir()), reqOpts).WithTimeZone(userTimeZone)
	// The actions of a request form run through the outbox as the person. The
	// same adapter queues the calls and settles their outcome. The time zone
	// of the user is the zone of the window of a pace with no time zone.
	ra := newRequestActions(ops, ob, email.NewRenderer(), reqSvc)
	ops.WithSettler(ra)
	reqSvc.WithActions(ra)
	r.SetStepAsker(reqSvc)
	ws.WithStepActions(connector.WithApprovals(reqSvc.Granted).StepActionIssues)
	chainSvc := chains.NewService(st, ws, conv, r, reqSvc, slog.Default().With("source", "chains"))
	launcher.WithSteps(q, chainSvc)
	reqSvc.WithDecider(requests.SourceChain, chainSvc)
	sec.SetTrebiActions(config.SecretActionStore{})
	requests.NewSecretBridge(reqSvc, sec).Wire()
	sched := schedule.New(st, schedule.WithDefaultTimeZone(userTimeZone))
	onb := onboarding.New(st)
	artCfg := artifacts.ConfigFrom(cfg)
	artBlobs := artifacts.NewBlobs(home.ArtifactBlobsDir(), max(artCfg.MaxBytes, artifacts.MaxDataFileBytes))
	artSvc := artifacts.NewService(st, artBlobs, r, ws, artCfg).
		WithOperations(connectors.NewOperations(connector, r, nil, nil, nil)).WithSchedule(sched).WithJournal(jr)
	if key, err := artifacts.LoadLinkKey(home.ArtifactLinkKeyPath()); err != nil {
		slog.Error("artifacts.link_key", "source", "daemon", "err", err)
	} else if _, err := artSvc.WithHost(key); err != nil {
		slog.Error("artifacts.host", "source", "daemon", "err", err)
	}
	bun := apps.NewBun(tb, home.BunDir())
	appsSvc := apps.New(st, bun, artSvc, apps.Options{Schedules: sched})
	artSvc.WithApps(appsSvc)
	// The runs of an agent get the apps that it uses: the jobs service names the agent of a run, and the runs ask the apps at each launch.
	appsSvc.WithAgents(ws).WithPeople(aud)
	r.WithAppActions(appsSvc)
	// The supervisor waits for the address of Trebi on this machine: the server of /v1 sets it when it listens.
	appTokens := apps.NewTokens()
	appSup := apps.NewSupervisor(st, appsSvc, bun, sec, appTokens, apps.SupervisorOptions{Shadow: opts.Shadow})
	appsSvc.WithSupervisor(appSup)
	appDBs := records.NewPool()
	appRecords := apps.NewRecords(appsSvc, appDBs)
	appsSvc.WithRecords(appRecords).WithPoints(apps.NewPoints(appsSvc, appDBs, appSup))
	appFiles := apps.NewFiles(appsSvc, appDBs)
	artSvc.WithAppRecords(appRecords)
	appFeed := apps.NewChangeFeed(appsSvc, appDBs)
	// The gate of a save: the supervisor probes the health step. With no config, the checker uses its default limit.
	checkTimeout := time.Duration(0)
	if cfg != nil {
		checkTimeout = cfg.Apps.CheckTimeoutDuration()
	}
	checkOpts := apps.CheckOptions{Timeout: checkTimeout}
	// A page needs the library of the build, so a daemon with none does not render.
	if opts.Elements != nil {
		checkOpts.Render = apps.NewRenderer(apps.RenderOptions{Elements: opts.Elements})
	}
	appsSvc.WithChecker(apps.NewChecker(bun, appSup, checkOpts))
	artSvc.WithAppTokens(appTokens)
	ws.WithReportLayouts(artSvc)
	artGate := artifacts.NewRunGate(artSvc, r, nil)
	shares := artifacts.NewShares(st, artSvc, cl)
	sharePws := artifacts.NewSharePasswords(shares, secrets.HomeDir())
	shares.WithPasswords(sharePws)
	em.WithArtifacts(artSvc)
	parker := runs.NewParker(r, launcher, reqSvc, chainSvc, artGate, toolbed.NewGate(tb), runs.NewRestartGate(r))
	r.SetParker(parker)
	c := &ControlPlane{
		Speech:         speech.New(tb, home.SpeechDir(), speech.DefaultPins()),
		uploads:        uploads.NewStore(st, home.UploadsDir(), 0),
		Store:          st,
		Runs:           r,
		Workspaces:     ws,
		Files:          fs,
		Proposals:      proposalSvc,
		Changes:        changes,
		Skills:         sk,
		Schedule:       sched,
		Connectors:     connector,
		Secrets:        sec,
		Catalog:        catalog,
		Policy:         pol,
		Reaper:         runs.NewReaper(r).WithInterval(opts.ReaperInterval),
		Conversations:  conv,
		Audience:       aud,
		Journal:        jr,
		Questions:      qs,
		FollowUps:      followUps,
		Channels:       ch,
		Outbox:         ob,
		Harness:        harness.New(st, agentcli.DefaultDriver{}, harness.Options{Visor: r.HarnessVisor}),
		Email:          em,
		Cloud:          cl,
		Webhooks:       hk,
		Launcher:       launcher,
		Requests:       reqSvc,
		Chains:         chainSvc,
		Artifacts:      artSvc,
		Apps:           appsSvc,
		AppSupervisor:  appSup,
		AppRecords:     appRecords,
		AppFiles:       appFiles,
		AppFeed:        appFeed,
		AppSnapshots:   apps.NewSnapshots(appsSvc, appFeed),
		appFeedKick:    make(chan struct{}, 1),
		events:         appEvents{backend: appSup},
		AppTokens:      appTokens,
		SignIn:         signin.New(st, ws),
		Shares:         shares,
		SharePasswords: sharePws,
		Parker:         parker,
		State:          stateStore,
		Pauses:         pz,
		Onboarding:     onb,
		Opts:           opts,
		log:            slog.Default().With("source", "daemon"),
		queue:          q,
		launches:       newLaunchTable(),
		startedAt:      startedAt,
	}
	c.Usage = harness.NewUsagePoller(harness.NewUsageStore(st), c.Harness, harness.UsagePollEvery).WithReadHook(c)
	pz.SetEndHook(c)
	r.SetLimitHook(c)
	ch.WithLiveTurns(c)
	conv.WithUploads(c.uploads)
	c.media = channels.NewMedia(st, c.uploads, ch, c.Speech, nil, c.log)
	c.media.OnReady(c.releaseMedia)
	conv.BindChatHandlers(c)
	r.BindUnread(conv.Requeue)
	chainSvc.WithTranscripts(c)
	c.Links = machines.NewLinks(st, cl, opts.Version)
	c.Machines = machines.New(st, c.Harness, agentcli.HarnessLocator{}, connector, cl).WithVersion(opts.Version).WithTimeZone(userTimeZone).WithCloud(cl, ws).WithLinks(c.Links).WithSecrets(sec)
	c.Backup = backup.New(st, ws, backup.Options{
		Cloud: cl, Entitled: func() bool { return cl.Entitlement().Has(entitle.Backup) },
		Machines: c.Machines, Dial: c.Links.Dial, Usage: r, Now: opts.Now,
		Runs: r, Chats: chats{c}, Apps: appsSvc, Connections: connector, Pauses: pz, Schedules: sched,
	})
	c.takenKick = make(chan struct{}, 1)
	c.moves = moves.New(st, ws, moves.Options{Machines: c.Machines, Cloud: cl, Apps: appsSvc, Runs: r, Chats: chats{c}, Tell: c.tellTaken, Now: opts.Now})
	r.SetWorkspaceGate(c.workspaceGate)
	sec.SetJobs(secretJobs{c: c})
	cl.WithCapabilities(c.Machines)
	cl.WithOnChange(c.reselectEmail)
	cl.WithOnChange(c.syncMachine)
	cl.WithOnChange(c.kickTaken)
	cl.WithOnTaken(c.kickTaken)
	approvalQuestion := func(ctx context.Context, runID string) string {
		a, err := r.PendingApproval(ctx, runID)
		if err != nil || a == nil {
			return ""
		}
		return a.Prompt
	}
	c.notify = &notifyLayers{c: c}
	c.notify.setGlobal(cfg)
	c.picker = &workspacePicker{c: c}
	c.picker.setDefault(cfg)
	em.WithWorkspacePicker(c.picker)
	em.WithStyles(c.Workspaces)
	c.Router = notify.NewResolver(c.notify, connectorChannels{conn: connector}, em.Configured)
	pushAllowed := func() bool { return cl.Status().Linked && cl.Entitlement().Has(entitle.RemoteAccess) }
	c.Alerts = newAlerts(st, opts, cfg, alerts.Options{Email: em, Push: cl, Router: c.Router, Outbox: ob, Actions: r, Skills: sk, ApprovalQuestion: approvalQuestion, Request: reqSvc.Get, PersonWait: reqSvc.PersonWait, HarnessVersion: c.Harness.Version, BackupTakes: c.backupTakesRun,
		ConnectionTitle: connector.Title, ConnectionSees: func(ref, ws string) bool { return connector.HiddenIn(ref, ws) == nil }, SecretSource: c.secretSource,
		People: peopleSource{ws: ws, aud: aud, threads: conv.Recipients}, Devices: c.devices, PushAllowed: pushAllowed,
		Owner: config.OwnerName, LocalNotify: func() bool { return config.Live().Notify.ThisMachineOn() }})
	alertsSvc = c.Alerts
	tb.WithAlerts(c.Alerts)
	c.Toolbed = tb
	c.RunItems = runitems.New(runitems.Options{Store: st, Config: config.Live, Skills: sk, Bed: tb, Logins: connector, Alerts: c.Alerts})
	sk.WithMachine(c.RunItems)
	r.WithItems(c.RunItems)
	connector.WithMCPFinder(c.RunItems)
	c.Alerts.WithMCPFinder(c.RunItems)
	c.Folders = foldersSvc
	if opts.ToolsCheckInterval <= 0 && cfg != nil {
		c.Opts.ToolsCheckInterval = cfg.Toolbed.CheckIntervalDuration()
	}
	c.Alerts.SetDoctor(c.Alerts.CollectDoctorFindings)
	chainSvc.WithAlerts(c.Alerts)
	artGate.WithAlerts(c.Alerts)
	artSvc.WithAlerts(c.Alerts)
	r.SetStepActions(stepactions.New(stepactions.Options{Runs: r, Connectors: connector, Operations: ops, Channels: ch,
		Email: em, Outbox: ob, Alerts: c.Alerts, Files: fs, Workspaces: ws, State: stateStore,
		Emit: func(ctx context.Context, ev store.BusEvent) {
			if _, err := st.Append(ctx, ev); err != nil {
				slog.Default().Warn("bus append failed", "topic", ev.Topic, "err", err)
			}
		}}))
	// The approvals need the alerts: their Inbox item asks the person. They are the gate of the supervisor, and the listener asks them before an answer on the private network.
	c.AppApprovals = apps.NewApprovals(st, artSvc, c.Alerts, appsSvc).WithRefresher(appSup).WithMigrations(appRecords).WithAgents(ws)
	appsSvc.WithApprovals(c.AppApprovals)
	c.AppReviews = apps.NewReviews(st, artSvc, appsSvc, reviewModel{cfg: config.Live}).WithAlerts(c.Alerts).WithWatcher(c.AppApprovals).WithShares(shares).
		WithSwitch(func() bool { return config.Live().Apps.SecurityReviewOn() })
	shares.WithGate(c.AppReviews)
	c.AppApprovals.WithReviews(c.AppReviews)
	appsSvc.WithReviews(c.AppReviews)
	c.AppSchedules = apps.NewScheduleRunner(appsSvc, c.AppSupervisor, c.Alerts)
	c.AppNotifier = apps.NewNotifier(appsSvc, c.Audience, c.Alerts, c.AppApprovals)
	appsSvc.AppLog().NotifyErrors(c.AppNotifier)
	c.AppReminders = apps.NewReminders(appsSvc, c.AppNotifier, c.AppFeed, userTimeZone)
	appsSvc.WithReminders(c.AppReminders)
	appSup.WithGate(c.AppApprovals)
	appRecords.OnWrite(c.KickAppFeed)
	c.Alerts.SetProposalContent(func(ctx context.Context, id string) (string, string, bool) {
		p, err := c.Proposals.Get(ctx, id)
		if err != nil {
			return "", "", false
		}
		return p.BaseContent, p.Proposed, true
	})
	c.Alerts.SetFailureRouter(c)
	connector.OnFlood(c.raiseFlood)
	ws.SetBudgetAlerter(c)
	c.buildAssistant(cfg, ws, conv, maxBytes)
	c.buildAppChats(cfg, appsSvc, conv)
	c.asst.SetSecrets(sec)
	c.buildDecisions(artBlobs)
	c.configureCloud(cfg)
	c.configureEmail(cfg)
	return c
}

// buildAssistant wires the assistant session stack (plan D): store,
// resolver, agent-wire runtime with the native driver, and the manager. The
// conversations service prompts through the manager.
func (c *ControlPlane) buildAssistant(cfg *config.Config, ws *workspaces.Service, conv *conversations.Service, maxFileBytes int64) {
	timing := assistant.ResolverTiming{}
	if cfg != nil {
		timing = assistant.ResolverTiming{
			IdleClose:         cfg.Assistant.IdleCloseDuration(),
			PermissionTimeout: cfg.Assistant.PermissionTimeoutDuration(),
			StartTimeout:      cfg.Assistant.StartTimeoutDuration(),
			MaxLive:           cfg.Assistant.MaxLiveOrDefault(),
		}
	}
	// The provider config is read live, so a save lands without a restart
	// (plan 2026-09-26 G). LiveNativeConfig merges the native model with the
	// assistant.model fallback.
	nativeFn := assistant.LiveNativeConfig
	c.asstDisp = &toolDispatcher{}
	c.asstStore = assistant.NewStore(c.Store)
	// The runtime runs the native harness in this process and probes the
	// vendor harnesses. The visor of the runs service runs their sessions.
	c.asstRT = agentwire.New(agentwire.Options{ClientName: "trebi", Logger: c.log})
	assistant.RegisterNativeDriver(c.asstRT, nativeFn, c.asstDisp, c.asstStore, maxFileBytes)
	c.asstResolve = assistant.NewResolver(freshConfigSource{}, ws, c.asstRT, nativeFn, timing)
	c.asstDoctor = &assistant.Doctor{Res: c.asstResolve, Workspaces: func(ctx context.Context) ([]assistant.WorkspaceInfo, error) {
		list, err := ws.List(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]assistant.WorkspaceInfo, 0, len(list))
		for _, w := range list {
			out = append(out, assistant.WorkspaceInfo{ID: w.ID, Name: w.Name, Path: w.Path})
		}
		return out, nil
	}}
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	c.asst = assistant.NewManager(c.asstRT, c.asstStore, conv, c.asstResolve, ws, wsMemory{ws}, c,
		assistant.Options{
			MCPURL:       "http://127.0.0.1:" + c.mcpPort(cfg) + "/mcp",
			TrebiExe:     exe,
			SkillsDir:    home.SkillsDir(),
			Skills:       c.Skills,
			Items:        c.RunItems,
			MaxFileBytes: maxFileBytes,
			Host:         c.Runs.SessionHost,
			Log:          c.log,
		})
	c.asst.SetWorkspaceGate(c.workspaceGate)
	conv.WithAssistant(c.asst)
	c.Runs.SetTrebiMCP(c.asst.TrebiMCP)
	c.asst.OnTurnEnd(c.onAssistantTurnEnd)
	c.asst.OnBlock(c.onAssistantBlock)
}

// mcpPort renders the configured API port for the MCP URL.
func (c *ControlPlane) mcpPort(cfg *config.Config) string {
	if cfg != nil {
		if _, p, err := net.SplitHostPort(cfg.API.ListenAddr()); err == nil {
			return p
		}
	}
	return "7433"
}

// freshConfigSource re-reads config.yaml per call, so settings writes land
// in the resolver defaults without a restart.
type freshConfigSource struct{}

func (freshConfigSource) AssistantDefaults() assistant.Settings {
	c, err := config.Load()
	if err != nil || c == nil {
		return assistant.Settings{Accept: slices.Clone(wire.DefaultAccept)}
	}
	return assistant.SettingsFromConfig(c)
}

// wsMemory adapts the workspace memory render to the manager seam.
type wsMemory struct{ ws *workspaces.Service }

func (a wsMemory) Render(ctx context.Context, workspaceID string) (string, error) {
	return a.ws.AssistantMemory(ctx, workspaceID)
}

// newAlerts adds the process options and the notify config to aopts.
func newAlerts(st *store.Store, opts Options, cfg *config.Config, aopts alerts.Options) *alerts.Service {
	aopts.TickInterval, aopts.DoctorInterval, aopts.Shadow = opts.AlertsInterval, opts.DoctorInterval, opts.Shadow
	aopts.HarnessOn = harnessOn
	if cfg != nil {
		if d, ok := cfg.Notify.WaitingAfterDuration(); ok {
			aopts.WaitingAfter = d
		} else {
			aopts.WaitingDisabled = true
		}

		aopts.UsageWarnAt = cfg.Notify.UsageWarnPercent()
		aopts.PublicURL = cfg.UI.PublicURL
		aopts.DoneRetention = cfg.Inbox.DoneRetentionDuration()
	}
	return alerts.New(st, aopts)
}

// Start launches background workers.
func (c *ControlPlane) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	c.cancel = cancel
	// A restore that a stop cut ends before anything reads its workspace.
	if !c.Opts.Shadow {
		if err := c.Backup.RecoverRestores(ctx); err != nil {
			c.log.Error("restore recover", "err", err)
		}
	}
	if !c.Opts.Shadow && c.Folders != nil {
		if err := c.Folders.Repair(ctx); err != nil {
			c.log.Error("folder apps repair", "err", err)
		}
	}
	// The steps of a recovered run and the queue read the connections.
	if !c.Opts.Shadow {
		if err := c.Connectors.Load(); err != nil {
			c.log.Error("connectors load", "path", home.ConnectionsDir(), "err", err)
		}
	}
	if !c.Opts.Shadow { // before a worker or a run of the last process goes on
		c.checkTaken(ctx)
	}
	c.Runs.RebuildRedactors(ctx)
	c.Runs.RecoverCLI(ctx)
	c.Runs.RecoverSteps(ctx)
	if n, err := c.Runs.ExpireStaleApprovals(ctx); err != nil {
		c.log.Warn("expire stale approvals", "err", err)
	} else if n > 0 {
		c.log.Info("expire stale approvals", "runs", n)
	}
	if n, err := c.Runs.RemoveStaleRunFiles(ctx); err != nil {
		c.log.Warn("remove stale run files", "err", err)
	} else if n > 0 {
		c.log.Info("remove stale run files", "count", n)
	}
	c.syncEmailAddresses(ctx)
	c.syncMachine(ctx) // a new workspace then gets the self machine
	c.syncTemplates(ctx)
	c.syncBuiltinSkills(ctx)
	if err := c.importMemoryLogs(ctx); err != nil {
		c.log.Warn("journal import", "err", err)
	}

	// A row left in a turn is paused when it can continue, else closed. A
	// visor session can still run its turn.
	if paused, closed, err := c.asstStore.PauseStale(ctx); err != nil {
		c.log.Warn("assistant pause stale", "error", err)
	} else if paused+closed > 0 {
		c.log.Info("assistant pause stale", "paused", paused, "closed", closed)
	}

	// The cloud socket pushes hosted mail and webhooks. It dials out; the
	// machine opens no port (plan 2026-09-22 Part N).
	c.Cloud.Start(ctx)
	if c.Relay != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.directWorker(ctx)
		}()
	}

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.Reaper.Start(ctx)
	}()

	c.startTools(ctx)

	if !c.Opts.Shadow {
		// A stop in the middle of a copy leaves a file with no row.
		if err := c.uploads.Sweep(ctx); err != nil {
			c.log.Warn("upload sweep", "error", err)
		}
		if err := c.Backup.Recover(ctx); err != nil {
			c.log.Warn("backup recover", "err", err)
		}
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.Backup.Loop(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.queueWorker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.scheduleTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.followUpTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.answerTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.pauseWorker(ctx)
		}()
		// Answers, replies, and restart resumes go out now. A resume can take
		// a while to start, so it must not hold the boot.
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			if err := c.Parker.Recover(ctx); err != nil {
				c.log.Warn("park recover", "err", err)
			}
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.asst.ResumePaused(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.requestsSweep(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.Connectors.StartAll(ctx)
			<-ctx.Done()
		}()
		// The services of the apps start after the server of /v1 gives its address.
		if c.AppSupervisor != nil {
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				c.AppSupervisor.StartAll(ctx)
				<-ctx.Done()
			}()
		}
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.connectorUpdates(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.templateUpdates(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.cloudHooks(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.machineSync(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.takenWorker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.shareSync(ctx)
		}()
	}

	// Alerts keep running in shadow: consuming the bus and writing inbox is
	// observation. Outbound notify is suppressed inside the service when
	// Shadow or Drain is set.
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.Alerts.Run(ctx)
	}()

	// Turn watcher is a consumer: persist assistant replies even under
	// shadow and drain so chat history is complete.
	// Only the runs that end from now on post their result.
	if seq, err := c.Store.LatestSeq(ctx); err == nil {
		c.resultSeq = seq
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.turnWatch(ctx)
	}()

	// The inbound mail loop runs under shadow too: Run skips automatic
	// polls there, and the manual poll route still works.
	c.startEmail(ctx)

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.watchWorkspaces(ctx)
	}()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.busPrune(ctx)
	}()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.datasetCompact(ctx)
	}()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.stateSweep(ctx)
	}()

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.AppRecords.Run(ctx, c.Opts.RecordsTick)
	}()
	c.AppSnapshots.Start(ctx) // a build starts on a read only

	if !c.Opts.Shadow {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.appFeedTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.appEventsTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.reminderTicker(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.reviewTicker(ctx)
		}()
	}

	// The installs of the apps come back at the start, and so does the question of an app that nobody was asked about. The reconcile starts no service, so it runs in shadow mode too.
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if err := c.Apps.Reconcile(ctx); err != nil {
			c.log.Warn("apps reconcile", "error", err)
		}
		if err := c.AppApprovals.Reconcile(ctx); err != nil {
			c.log.Warn("app approvals reconcile", "error", err)
		}
		if err := c.AppReviews.Reconcile(ctx); err != nil {
			c.log.Warn("app reviews reconcile", "error", err)
		}
	}()

	// The outbox worker sends due rows and pulses typing. It skips its tick
	// under shadow and drain (plan G.3).
	if c.Outbox != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.outboxWorker(ctx)
		}()
	}

	if c.Harness != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			// Sync probes each harness program, so it must not block Start.
			if err := c.Harness.Sync(ctx); err != nil && !errors.Is(err, harness.ErrNoVisor) && ctx.Err() == nil {
				c.log.Warn("give the harness modes to the visor", "error", err)
			}
			c.authProbe(ctx)
		}()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			c.Usage.Run(ctx)
		}()
	}
}

// connectorStopWait bounds the wait for connector supervisors at shutdown.
const connectorStopWait = 10 * time.Second

// Stop cancels workers and waits.
func (c *ControlPlane) Stop() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.Relay != nil {
		c.Relay.CloseAll(relay.CodeDaemonStopping)
	}
	c.Links.Close()
	c.Drafts.Close()
	c.Backup.Close()
	c.moves.Close()
	c.Cloud.Stop()
	c.AppSnapshots.Stop()
	c.Reaper.Stop()
	// Runs and assistant turns pause at the same time, so that the stop
	// stays under the launchd ExitTimeOut.
	var stops sync.WaitGroup
	if c.Runs != nil {
		stops.Add(1)
		go func() {
			defer stops.Done()
			// The reaper stopped first, so it cannot end a run during the
			// detach. The sessions stay alive in the visor.
			c.Runs.DetachStepRuns(context.Background())
			c.Runs.DetachCLIRuns(context.Background())
			c.Runs.CloseCLIRuns(context.Background())
		}()
	}
	if c.asst != nil {
		stops.Add(1)
		go func() {
			defer stops.Done()
			_ = c.asst.Shutdown(context.Background()) // always nil
			_ = c.asstRT.Close(context.Background())  // always nil
		}()
	}
	stops.Wait()
	if c.Connectors != nil {
		c.Connectors.StopAll()
		ctx, cancel := context.WithTimeout(context.Background(), connectorStopWait)
		if err := c.Connectors.Wait(ctx); err != nil {
			c.log.Warn("connectors stop", "err", err)
		}
		cancel()
	}
	c.media.Close()
	// The app address stopped before, so no request reaches a service of an app now.
	c.AppSchedules.Close()
	if c.AppSupervisor != nil {
		c.AppSupervisor.StopAll()
		ctx, cancel := context.WithTimeout(context.Background(), connectorStopWait)
		if err := c.AppSupervisor.Wait(ctx); err != nil {
			c.log.Warn("apps stop", "err", err)
		}
		cancel()
	}
	c.wg.Wait()
	c.Toolbed.Close()
}

// buildAppChats wires the chats of the apps to the assistant engine. A thread runs with the profile of its app.
func (c *ControlPlane) buildAppChats(cfg *config.Config, appsSvc *apps.Service, conv *conversations.Service) {
	opts := apps.ChatOptions{MCPURL: c.asst.MCPURL}
	if cfg != nil {
		opts.MaxLive, opts.PerApp, opts.DailyTokensMax = cfg.Apps.Chat.MaxLive, cfg.Apps.Chat.PerApp, cfg.Apps.Chat.DailyTokensMax
	}
	c.AppChats = apps.NewChats(c.Store, appsSvc, c.AppApprovals, conv, c.asst, c.asstStore, c.asstResolve, opts)
	c.asst.SetProfiler(c.AppChats)
	c.asst.OnTurnEnd(c.AppChats.TurnEnded)
	appsSvc.WithChats(c.AppChats)
}

// configureEmail maps the email config block onto the service and picks
// exactly one transport (plan 2026-09-22 Part D). A block with an
// unresolvable token or a bad poll interval leaves the channel off;
// doctor reports the cause, the daemon still boots. A Worker URL and a
// hosted link at once is a config error that doctor reports and that
// leaves the Worker path running.
func (c *ControlPlane) configureEmail(cfg *config.Config) {
	c.notify.setGlobal(cfg)
	c.picker.setDefault(cfg)
	c.Email.SetPublicURL(cfg.UI.PublicURL)
	mode, _ := emailTransportMode(cfg, c.Cloud.Entitlement())
	if mode == emailOff {
		c.Email.Configure(nil, nil)
		return
	}
	interval, err := cfg.Email.PollIntervalDuration()
	if err != nil {
		c.log.Warn("email poll interval", "error", err)
		c.Email.Configure(nil, nil)
		return
	}
	settings := &email.Settings{
		Domain:           cfg.Email.Domain,
		PollInterval:     interval,
		RequireDMARC:     cfg.Email.DMARCRequired(),
		FromName:         cfg.Email.FromSenderName(),
		ContentRetention: cfg.Email.ContentRetention(),
	}
	if mode == emailHosted {
		c.Email.Configure(settings, cloudTransport{cl: c.Cloud})
		return
	}
	token, err := cfg.Email.ResolveToken()
	if err != nil {
		c.log.Warn("email token", "error", err)
		c.Email.Configure(nil, nil)
		return
	}
	settings.Worker = cfg.Email.Worker
	settings.Token = token
	c.Email.Configure(settings, email.NewClient(cfg.Email.Worker, token))
}

// syncEmailAddresses mints addresses for workspaces that lack one. With
// the channel off it is a no-op.
func (c *ControlPlane) syncEmailAddresses(ctx context.Context) {
	if !c.Email.Configured() {
		return
	}
	list, err := c.Workspaces.List(ctx)
	if err != nil {
		c.log.Warn("email sync list", "error", err)
		return
	}
	refs := make([]email.WorkspaceRef, len(list))
	for i, ws := range list {
		refs[i] = email.WorkspaceRef{ID: ws.ID, Handle: ws.Handle}
	}
	if err := c.Email.SyncAddresses(ctx, refs); err != nil {
		c.log.Warn("email sync", "error", err)
	}
}

// logsImportedFlag marks that the Log entries of each MEMORY.md are notes.
const logsImportedFlag = "journal.logs_imported"

// importMemoryLogs moves the Log entries of each v2 MEMORY.md into legacy
// notes, one time, and writes each file back as v3. A failed file keeps the
// flag unset, so the next start tries again.
func (c *ControlPlane) importMemoryLogs(ctx context.Context) error {
	if _, done, err := c.Store.GetFlag(logsImportedFlag); err != nil || done {
		return err
	}
	list, err := c.Workspaces.List(ctx)
	if err != nil {
		return err
	}
	admins, err := c.Audience.Stamp(ctx, audience.Place{}, []audience.Member{audience.Admins})
	if err != nil {
		return err
	}
	var nFiles, notes, failed int
	for _, ws := range list {
		type target struct{ owner, dir, aud string }
		targets := []target{{ws.ID, ws.Path, admins}}
		rows, err := c.Workspaces.ListJobs(ctx, ws.ID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			targets = append(targets, target{row.ID, filepath.Dir(row.Path), audience.Legacy})
		}
		for _, t := range targets {
			n, done, err := c.importMemoryLog(ctx, ws.ID, ws.Path, t.dir, t.owner, t.aud)
			if err != nil {
				failed++
				c.log.Warn("journal import file", "workspace", ws.ID, "owner", t.owner, "err", err)
				continue
			}
			if done {
				nFiles++
				notes += n
			}
		}
	}
	c.log.Info("journal.imported", "files", nFiles, "notes", notes, "failed", failed)
	if failed > 0 {
		return fmt.Errorf("%d memory files failed", failed)
	}
	return c.Store.SetFlag(logsImportedFlag, time.Now().UTC().Format(time.RFC3339))
}

// importMemoryLog imports the Log of one MEMORY.md. It reports false when
// the file is missing or has no Log.
func (c *ControlPlane) importMemoryLog(ctx context.Context, wsID, root, dir, owner, aud string) (int, bool, error) {
	rel, err := filepath.Rel(root, filepath.Join(dir, "MEMORY.md"))
	if err != nil {
		return 0, false, err
	}
	data, info, err := c.Files.Read(ctx, root, rel)
	if errors.Is(err, files.ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	rest, entries := memory.SplitLegacyLog(data)
	if bytes.Equal(rest, data) {
		return 0, false, nil
	}
	legacy := make([]journal.LegacyEntry, len(entries))
	for i, e := range entries {
		legacy[i] = journal.LegacyEntry{ID: e.ID, At: e.At, Text: e.Text}
	}
	n, err := c.Journal.ImportLegacy(ctx, owner, wsID, aud, legacy)
	if err != nil {
		return 0, false, err
	}
	if _, _, err := c.Files.Write(ctx, root, rel, rest, info.Hash); err != nil {
		return 0, false, err
	}
	return n, true, nil
}

// draining reports the persisted drain flag. Shadow is a process-lifetime
// mode (workers never start); drain is a runtime flag that undrain clears.
func (c *ControlPlane) draining(_ context.Context) bool {
	return c.Store.IsDraining()
}

// findJob resolves a job by name in a workspace. It returns the parsed job
// (nil when absent or unparsable) and its file path.
func (c *ControlPlane) findJob(ctx context.Context, ws, name string) (*job.Job, string) {
	return c.findJobKind(ctx, ws, name, "")
}

// findJobKind matches ref (an ID or a name) and, when kind is set,
// job_index.kind.
func (c *ControlPlane) findJobKind(ctx context.Context, ws, ref, kind string) (*job.Job, string) {
	row, err := c.Workspaces.FindJob(ctx, ws, ref, kind)
	if err != nil {
		return nil, ""
	}
	return c.parseJob(ctx, *row), row.Path
}

// outsideAgent reports a job that must not run, because no agent owns it.
func outsideAgent(j *job.Job) bool {
	return j.Kind == "job" && j.Owner == ""
}

// parseJob parses the file of one job index row through the cache. It
// gives nil for a file that does not parse.
func (c *ControlPlane) parseJob(ctx context.Context, row workspaces.JobRow) *job.Job {
	c.jobCacheMu.Lock()
	if c.jobCache == nil {
		c.jobCache = map[string]parsedJob{}
	}
	if hit, ok := c.jobCache[row.ID]; ok && hit.hash == row.Hash && hit.path == row.Path && hit.tplRev == row.TemplateRev && hit.ownerHash == row.OwnerHash {
		j := hit.job
		c.jobCacheMu.Unlock()
		return j
	}
	c.jobCacheMu.Unlock()
	j, _ := c.Workspaces.Load(ctx, row)
	if j != nil {
		j.WorkspacePath = c.workspacePath(ctx, row.WorkspaceID)
	}
	c.jobCacheMu.Lock()
	c.jobCache[row.ID] = parsedJob{hash: row.Hash, job: j, path: row.Path, tplRev: row.TemplateRev, ownerHash: row.OwnerHash}
	c.jobCacheMu.Unlock()
	return j
}

// foldRuns reads the used set of the finished runs that have none yet: the
// runs of a screen and the runs before the used set existed. It runs before
// the prune, because the prune removes the files that the fold reads. The
// pass writes run rows only, so it also runs in shadow mode.
func (c *ControlPlane) foldRuns(ctx context.Context) {
	if c.Runs == nil {
		return
	}
	if n, err := c.Runs.FoldPending(ctx, 200); err != nil {
		c.log.Warn("run fold", "error", err)
	} else if n > 0 {
		c.log.Info("runs folded", "count", n)
	}
}

// pruneRuns removes the details of the runs past the keep_runs count of
// each job and agent, then the Skipped rows past keep_skips, then the tests
// of steps past their own count.
func (c *ControlPlane) pruneRuns(ctx context.Context) {
	cfg, err := config.Load()
	if err != nil {
		c.log.Warn("run prune: config", "error", err)
		return
	}
	r := runs.Retention{Default: cfg.Defaults.KeepRuns, Jobs: map[string]int{}}
	rows, err := c.Workspaces.ListJobs(ctx, "")
	if err != nil {
		c.log.Warn("run prune: jobs", "error", err)
		return
	}
	for _, row := range rows {
		if j := c.parseJob(ctx, row); j != nil && j.KeepRuns != nil {
			r.Jobs[row.ID] = *j.KeepRuns
		}
	}
	n, err := c.Runs.PruneHistory(ctx, r, time.Now().UTC())
	if err != nil {
		c.log.Warn("run prune", "error", err)
	}
	if n > 0 {
		c.log.Info("runs.pruned", "runs", n)
	}
	if n, err = c.Runs.PruneSkips(ctx, cfg.Defaults.KeepSkips); err != nil {
		c.log.Warn("skip prune", "error", err)
	} else if n > 0 {
		c.log.Info("runs.skips_pruned", "runs", n)
	}
	// A decided change record stays for 30 days. An open one stays until a person decides.
	if n, err := c.Changes.Prune(ctx, time.Now().UTC().Add(-30*24*time.Hour)); err != nil {
		c.log.Warn("change prune", "error", err)
	} else if n > 0 {
		c.log.Info("changes pruned", "rows", n)
	}
	if n, err = c.Runs.PruneTests(ctx, runs.DefaultKeepTests); err != nil {
		c.log.Warn("test prune", "error", err)
	} else if n > 0 {
		c.log.Info("runs.tests_pruned", "runs", n)
	}
}

func (c *ControlPlane) workspacePath(ctx context.Context, id string) string {
	if c.Workspaces == nil || id == "" {
		return ""
	}
	w, err := c.Workspaces.Get(ctx, id)
	if err != nil {
		return ""
	}
	return w.Path
}

// memoryLaunch resolves the MEMORY.md seam for a daemon launch. Nil = off.
func (c *ControlPlane) memoryLaunch(ctx context.Context, wsID string, j *job.Job) *runs.MemoryLaunch {
	if j == nil || !j.Memory {
		return nil
	}
	ws, err := c.Workspaces.Get(ctx, wsID)
	if err != nil {
		c.log.Warn("memory workspace lookup", "workspace", wsID, "err", err)
		return nil
	}
	return runs.NewMemoryLaunch(j, ws.Path)
}

// connectorUpdates runs the connector update check until ctx ends.
func (c *ControlPlane) connectorUpdates(ctx context.Context) {
	every := c.Opts.UpdateCheckInterval
	if every <= 0 {
		every = 24 * time.Hour
	}
	t := time.NewTimer(min(10*time.Minute, every))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			res, err := c.Connectors.CheckUpdates(ctx, "")
			if err != nil {
				c.log.Warn("connector update check", "error", err)
			}
			for _, r := range res {
				c.log.Info("connector update", "connector", r.Slug, "id", r.ID, "from", r.From, "to", r.To, "applied", r.Applied, "error", r.Error)
			}
			t.Reset(every)
		}
	}
}

// templateUpdates runs the update check of the installed templates until ctx
// ends. A found update waits in the inbox for the user.
func (c *ControlPlane) templateUpdates(ctx context.Context) {
	every := c.Opts.UpdateCheckInterval
	if every <= 0 {
		every = 24 * time.Hour
	}
	t := time.NewTimer(min(10*time.Minute, every))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tpl := c.Workspaces.Templates()
			tpl.SweepStaging()
			res, err := tpl.CheckUpdates(ctx, templates.Target{})
			if err != nil {
				c.log.Warn("template update check", "error", err)
			}
			for _, r := range res {
				c.log.Info("template update", "template", r.Name, "workspace", r.WorkspaceID, "from", r.From, "to", r.To)
			}
			if _, err := tpl.GC(ctx); err != nil {
				c.log.Warn("templates gc", "err", err)
			}
			t.Reset(every)
		}
	}
}

// requestsSweep expires requests with no answer and removes old reports.
// It stops on ctx.Done().
func (c *ControlPlane) requestsSweep(ctx context.Context) {
	every := c.Opts.RequestsInterval
	if every <= 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	c.sweepSecretPending(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Requests.Sweep(ctx); err != nil {
				c.log.Warn("requests sweep", "err", err)
			}
			c.sweepSecretPending(ctx)
		}
	}
}

// sweepSecretPending settles the values that wait for a closed request.
func (c *ControlPlane) sweepSecretPending(ctx context.Context) {
	if err := c.Secrets.SweepPending(ctx); err != nil {
		c.log.Warn("secret pending sweep", "err", err)
	}
}

// datasetCompact merges the small files of the datasets on each tick. It runs
// in shadow mode too, like the prune.
func (c *ControlPlane) datasetCompact(ctx context.Context) {
	every := c.Opts.CompactInterval
	if every <= 0 {
		every = time.Hour
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if st, err := c.Artifacts.Compact(ctx, time.Now().UTC()); err != nil {
				c.log.Warn("dataset compact", "error", err)
			} else if st.Merged > 0 {
				c.log.Info("datasets compacted", "datasets", st.Datasets, "files", st.Merged)
			}
		}
	}
}

func (c *ControlPlane) busPrune(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	c.foldRuns(ctx)
	c.pruneRuns(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.foldRuns(ctx)
			c.pruneRuns(ctx)
			n, err := c.Store.PruneBus(ctx, 7*24*time.Hour)
			if err != nil {
				c.log.Warn("bus prune", "error", err)
			} else if n > 0 {
				c.log.Info("bus.pruned", "rows", n)
			}
			if st, err := c.Artifacts.Prune(ctx, time.Now().UTC()); err != nil {
				c.log.Warn("artifact prune", "error", err)
			} else if st.Versions+st.DataVersions+st.Blobs > 0 {
				c.log.Info("artifacts pruned", "versions", st.Versions, "data_versions", st.DataVersions, "blobs", st.Blobs)
			}
			if c.Journal != nil {
				if n, err := c.Journal.Prune(ctx, time.Now().UTC()); err != nil {
					c.log.Warn("journal prune", "error", err)
				} else if n > 0 {
					c.log.Info("journal pruned", "rows", n)
				}
			}
			if c.Questions != nil {
				if n, err := c.Questions.Expire(ctx, time.Now().UTC()); err != nil {
					c.log.Warn("question expiry", "error", err)
				} else if n > 0 {
					c.log.Info("questions expired", "rows", n)
				}
			}
			if n, err := c.Decisions.Prune(ctx, time.Now().UTC()); err != nil {
				c.log.Warn("decision prune", "error", err)
			} else if n > 0 {
				c.log.Info("decisions pruned", "rows", n)
			}
			if n, err := c.Folders.PruneSessions(ctx, time.Now().UTC().Add(-30*24*time.Hour)); err != nil {
				c.log.Warn("folder session prune", "error", err)
			} else if n > 0 {
				c.log.Info("folder sessions pruned", "rows", n)
			}
			if n, err := c.uploads.Prune(ctx, time.Now().UTC()); err != nil {
				c.log.Warn("upload prune", "error", err)
			} else if n > 0 {
				c.log.Info("uploads pruned", "rows", n)
			}
			if c.AppFiles != nil {
				c.AppFiles.SweepAll(ctx, time.Now().UTC())
			}
			if _, err := c.Store.PruneIdempotent(ctx, 24*time.Hour); err != nil {
				c.log.Warn("idempotency prune", "error", err)
			}
			if n, err := c.Secrets.PruneActivity(ctx, secretsvc.ActivityKeep); err != nil {
				c.log.Warn("secret activity prune", "error", err)
			} else if n > 0 {
				c.log.Info("secret activity pruned", "rows", n)
			}
			if c.Connectors != nil {
				if _, err := c.Connectors.PruneEventCounts(ctx, time.Now().UTC()); err != nil {
					c.log.Warn("connection event counts prune", "error", err)
				}
				if _, err := c.Connectors.PruneChoices(ctx, time.Now().UTC()); err != nil {
					c.log.Warn("route choices prune", "error", err)
				}
			}
			// The ingress id ledger keeps one cloud_cursors row per acked
			// frame; old entries go with the same seven-day retention.
			if _, err := c.Store.DB().ExecContext(ctx,
				`DELETE FROM cloud_cursors WHERE stream LIKE 'ingress:%' AND updated_at < ?`,
				time.Now().UTC().Add(-7*24*time.Hour).Format(time.RFC3339)); err != nil {
				c.log.Warn("ingress ledger prune", "error", err)
			}
		}
	}
}

// stateSweep removes expired state rows and the rows of owners retired for
// more than 30 days.
func (c *ControlPlane) stateSweep(ctx context.Context) {
	every := c.Opts.StateSweepInterval
	if every <= 0 {
		every = time.Hour
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			expired, purged, err := c.State.Sweep(ctx)
			if err != nil {
				c.log.Warn("state sweep", "error", err)
			} else if expired+purged > 0 {
				c.log.Info("state.swept", "expired", expired, "purged", purged)
			}
		}
	}
}

func replaceVar(s, k, v string) string {
	return strings.ReplaceAll(s, "{{"+k+"}}", v)
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func dirOf(path string) string {
	if path == "" {
		return home.Base()
	}
	return filepath.Dir(path)
}

// userTimeZone is the zone for schedules with no zone: user.timezone, or the
// zone of this machine. It reads config.yaml on each call, so a change shows
// at once.
func userTimeZone() string {
	cfg, err := config.Load()
	if err != nil {
		return platform.LocalTimeZone()
	}
	return cfg.User.TimeZoneOrLocal()
}

// syncTemplates reads each template folder at start, for changes made while
// the daemon was down.
func (c *ControlPlane) syncTemplates(ctx context.Context) {
	tpl := c.Workspaces.Templates()
	tpl.SweepStaging()
	if _, err := tpl.GC(ctx); err != nil {
		c.log.Warn("templates gc", "err", err)
	}
	ids, err := c.Workspaces.Templates().SyncAll(ctx)
	if err != nil {
		c.log.Warn("templates sync", "err", err)
		return
	}
	if len(ids) > 0 {
		c.log.Info("templates sync", "changed", len(ids))
	}
	for _, id := range ids {
		if err := c.Workspaces.TemplateChanged(ctx, id); err != nil {
			c.log.Warn("template changed", "template", id, "error", err)
		}
	}
}

// syncBuiltinSkills writes the skills that Trebi ships as global skills. It
// runs at each start, also in shadow mode: it writes in the skills folder
// only, and a second run with the same files writes nothing. A failure is
// logged and does not stop the start.
func (c *ControlPlane) syncBuiltinSkills(ctx context.Context) {
	for name, files := range map[string]fs.FS{apps.FrameworkSkill: apps.Framework(), apps.ReviewSkill: apps.ReviewSkillFS()} {
		if _, err := c.Skills.SyncBuiltinSkill(ctx, name, files); err != nil {
			c.log.Error("skill.builtin_failed", "skill", name, "err", err)
		}
	}
}
