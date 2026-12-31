// Package api serves the /v1 HTTP API + SSE bus.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	atb "github.com/trebi-ai/agent-toolbed"
	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/ext"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/chart"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/decisions/policies"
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
	"github.com/trebi-ai/trebi/internal/jobchanges"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/launch"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/mcpclient"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/onboarding"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/proposals"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/relay"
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
	"github.com/trebi-ai/trebi/internal/ui"
	"github.com/trebi-ai/trebi/internal/uploads"
	"github.com/trebi-ai/trebi/internal/webhooks"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// Version is reported on health. Stamped at build time; "dev" in a plain build.
var Version = "dev" //nolint:gochecknoglobals // -ldflags target, set once before main serves

// UIVersion is the embedded SPA version, empty when no UI is embedded.
var UIVersion = "" //nolint:gochecknoglobals // -ldflags target, set once before main serves

// Server is the trebid HTTP API.
type Server struct {
	st   *store.Store
	runs *runs.Service
	// ownRuns is the runs service that New built. The daemon closes the
	// one that it binds.
	ownRuns    *runs.Service
	ws         *workspaces.Service
	files      *files.Service
	uploads    *uploads.Store
	alerts     *alerts.Service
	sendGate   *alerts.SendGate
	channels   *channels.Service
	skills     *skills.Service
	connectors *connectors.Service
	secrets    *secretsvc.Service
	conv       *conversations.Service
	drafts     *drafts.Service
	aud        *audience.Service
	signIn     *signin.Service
	jr         *journal.Service
	qs         *questions.Service
	followups  *followups.Service
	outbox     *outbox.Service
	router     *notify.Resolver
	harness    *harness.Service
	usage      *harness.UsagePoller
	sched      *schedule.Service
	pauses     *pauses.Service
	email      *email.Service
	cloud      *cloudlink.Service
	links      *machines.Links
	backup     *backup.Service
	machines   *machines.Service
	toolbed    *toolbed.Service
	runItems   *runitems.Service
	moves      *moves.Service
	mobile     *mobile.Service
	selfCheck  func(context.Context) relay.ConnectionReport
	rootOnce   sync.Once
	root       http.Handler
	hooks      *webhooks.Service
	folders    *folders.Service
	proposals  *proposals.Service
	changes    *jobchanges.Service
	requests   *requests.Service
	chains     *chains.Service
	artifacts  *artifacts.Service
	// apps reaches the apps rows for the text of the artifact delete. nil keeps the old text.
	apps       *apps.Service    // nil until bound
	appSup     *apps.Supervisor // nil until bound
	approvals  *apps.Approvals  // nil until bound: no person can allow or deny an app
	reviews    *apps.Reviews    // nil until bound: no one can review an app
	appRecords *apps.Records    // nil until bound
	appFiles   *apps.Files

	appSchedules *apps.ScheduleRunner      // nil until bound
	appNotifier  *apps.Notifier            // nil until bound
	appTokens    *apps.Tokens              // bound with appNotifier
	appChats     *apps.Chats               // nil until bound: chat is unavailable
	screens      *screens                  // the open windows of the agent chats
	speech       *speech.Service           // speech to text on this machine
	shares       *artifacts.Shares         // nil until bound
	sharePws     *artifacts.SharePasswords // nil until bound
	elements     *elements.Library         // nil answers 404 at /_t/
	charts       *chart.Renderer           // draws the chart images of a mail; nil without elements
	artModel     artifacts.Model           // answers the ask capability of a page; nil until bound
	decisions    *decisions.Service
	launch       *launch.Launcher
	state        *state.Store
	onboarding   *onboarding.Service
	// catalog is the registry client; it follows the configured list.
	catalog *registry.Live

	startedAt time.Time
	drain     bool
	shadow    bool
	// notifications is the status that the tray last reported; "" before a report.
	notifications string
	mu            sync.RWMutex
	done          chan struct{}
	doneOnce      sync.Once
	log           *slog.Logger
	queue         *dispatch.Queue

	// ctx ends in Shutdown. Background rounds use it, and bg tracks them.
	ctx    context.Context
	cancel context.CancelFunc
	bg     sync.WaitGroup

	// The doctor summary cache. A background refresher computes it every
	// minute and on a config change; the request path only reads it
	// (plan 2026-09-26 H).
	doctorMu     sync.Mutex
	doctorCached map[string]int
	doctorKick   chan struct{}

	// The assistant session stack. New builds a standalone default;
	// BindAssistant swaps in the daemon's shared instances.
	asst        *assistant.Manager
	asstStore   *assistant.Store
	asstResolve *assistant.Resolver
	asstDoctor  *assistant.Doctor
	nativeProbe *assistant.NativeProbe

	upgrader   websocket.Upgrader
	httpServer *http.Server
	listener   net.Listener
	scheme     string // http or https, set at listen

	apiMux     *http.ServeMux
	apiWrapped http.Handler
	toolsReg   *tools.Registry
	mcpHTTP    http.Handler
	// mcpClients writes the settings of the AI apps on this machine. exe is
	// the trebi path that a stdio entry runs.

	exe string

	ext          ext.Set
	lookupLatest func() (tag, url, dmgURL string, err error)
	latest       latestCache
	restarter    DaemonRestarter
	findBrowser  func() (string, error)

	// appsListener is the app address. It is nil until bound; then a write of
	// apps.network applies at once. The daemon binds it after /v1 starts to
	// serve, so that late write is atomic.
	appsListener atomic.Pointer[apps.Listener]
}

// DaemonRestarter restarts the daemon through the service manager.
// platform.Service implements it.
type DaemonRestarter interface {
	RestartDaemon() error
}

// Options for New.
type Options struct {
	Shadow         bool
	Drain          bool
	FilesMaxBytes  int64  // 0 = files.DefaultMaxBytes
	WorkspacesRoot string // pathless workspace create; empty refuses it
	Ext            ext.Set
	// LookupLatest overrides the GitHub release lookup used by
	// /v1/system/update. Tests inject a stub so the suite never hits the network.
	LookupLatest func() (tag, url, dmgURL string, err error)
	// Registry overrides the MCP registry client used by the connector
	// catalog. Nil builds one from config.
	Registry *registry.Service
	// Restarter is set only when the service manager runs this daemon.
	// Nil makes POST /v1/system/restart answer 501.
	Restarter DaemonRestarter
	// Elements holds the embedded trebi-elements builds. Nil serves none.
	Elements *elements.Library
	// FindBrowser gives the browser of the render check of apps, for the doctor. Nil is chrome.FindBrowser.
	FindBrowser func() (string, error)
	// PageWait is the wait for the result of an action on an open view. Zero takes the default.
	PageWait time.Duration
	// Speech overrides the speech service, for tests. Nil makes that of this machine.
	Speech *speech.Service
}

// New builds an API server.
func New(st *store.Store, opts Options) *Server {
	if opts.FindBrowser == nil {
		opts.FindBrowser = chrome.FindBrowser
	}
	ws := workspaces.New(st).WithRoot(opts.WorkspacesRoot)
	fs := files.New(opts.FilesMaxBytes)
	r := runs.New(st, ws, fs)
	r.SetMemoryResolver(ws)
	r.SetRelatedSwitch(ws)
	r.SetBudgetGate(ws)
	pz := pauses.New(st)
	r.SetPauseGate(pz)
	r.SetKitSource(ws)
	r.SetStepSource(ws)
	r.SetOutputsResolver(ws)
	q := dispatch.NewQueue(st)
	sk := skills.New(st).WithOwners(ws).WithUsage(r)
	r.WithSkills(sk).WithTemplates(ws)
	jr := journal.New(st)
	qs := questions.New(st, jr, ws)
	r.WithJournal(jr).WithQuestions(qs)
	conn := connectors.New(st, ws, sk).WithConversations(r).WithJournal(jr).WithQuestions(qs)
	if authStore, err := mcpauth.OpenStore(atb.NewHome(home.ToolbedDir()).MCPAuth(), mcpauth.StoreOptions{Path: os.Getenv("PATH")}); err != nil {
		slog.Default().Error("mcpauth.store", "source", "http_server", "err", err)
	} else {
		conn.WithOAuth(mcpauth.NewClient(authStore, nil, mcpauth.Config{
			ClientName: "Trebi", ClientURI: "https://trebi.ai",
			CIMDURL: config.DefaultCloudAPIURL + "/oauth/client.json", ExtraRedirects: []string{config.DefaultCloudAPIURL + connectors.ReturnPath},
		}))
	}
	conn.WithCloudReturn(config.DefaultCloudAPIURL + connectors.ReturnPath)
	aud := audience.New(st, ws, conn.IDOf)
	conn.WithAudience(aud)
	sec := secretsvc.New(st, secrets.HomeDir(), nil, nil)
	sec.SetHarnessLabel(configHarnessLabel)
	r.WithSecrets(sec)
	conn.SetSecrets(sec)
	sec.SetProvider(conn.SecretProvider())
	catalog := registry.NewLive(opts.Registry)
	gh := githublink.NewClient(nil, os.Getenv(githublink.EnvAPI), githublink.NewGHLogin())
	ws.Templates().WithSources(templates.Sources{GitHub: gh, Connections: conn, Connectors: catalog, Secrets: sec, Catalog: catalog})
	cl := cloudlink.New(st)
	fu := followups.New(st, followups.WithDefaultTimeZone(followUpTimeZone))
	l := launch.NewLauncher(ws, r).WithFollowUps(fu)
	r.SetStepChildren(l)
	stateStore := state.NewStore(st.DB(), stateLimits(), r, nil).WithJournal(jr)
	jr.WithRecords(stateStore)
	r.SetStateBriefer(stateStore)
	ws.SetStateBriefer(stateStore)
	conv := conversations.New(st).WithRuns(r).WithQueue(q).WithWorkspaces(ws).WithAudience(aud).WithJournal(jr)
	r.WithViewers(conv, aud)
	conn.BindReactions(conv)
	ctx, cancel := context.WithCancel(context.Background())
	folderApps, appsErr := folders.NewApps(folders.AppsOptions{TrebiHome: home.Base()})
	if appsErr != nil {
		slog.Default().Warn("folder apps", "err", appsErr)
	}
	var s *Server
	devices := func() alerts.Devices {
		if s.mobile == nil {
			return nil
		}
		return s.mobile
	}
	s = &Server{
		ctx:          ctx,
		cancel:       cancel,
		st:           st,
		runs:         r,
		ownRuns:      r,
		ws:           ws,
		files:        fs,
		uploads:      uploads.NewStore(st, home.UploadsDir(), uploadsMaxBytes()),
		alerts:       alerts.New(st, alerts.Options{Actions: r, Skills: sk, Devices: devices}),
		skills:       sk,
		connectors:   conn,
		secrets:      sec,
		conv:         conv,
		screens:      newScreens(opts.PageWait),
		drafts:       drafts.New(drafts.Deps{Store: st, Workspaces: ws, Files: fs, Conversations: conv, Connectors: conn, Skills: sk}),
		aud:          aud,
		signIn:       signin.New(st, ws),
		jr:           jr,
		qs:           qs,
		followups:    fu,
		harness:      harness.New(st, agentcli.DefaultDriver{}, harness.Options{Visor: r.HarnessVisor}),
		sched:        schedule.New(st),
		pauses:       pz,
		email:        email.New(st),
		proposals:    proposals.NewService(st, fs, ws, r),
		changes:      jobchanges.New(st, ws, r, st),
		launch:       l,
		state:        stateStore,
		onboarding:   onboarding.New(st),
		requests:     requests.NewService(st, r, cl, requests.NewReportStore(home.RequestsDir()), requests.Options{}),
		catalog:      catalog,
		cloud:        cl,
		hooks:        webhooks.New(st, conn, cl),
		folders:      folders.New(st, ws, jr, folderApps),
		startedAt:    time.Now().UTC(),
		shadow:       opts.Shadow,
		drain:        opts.Drain || opts.Shadow,
		done:         make(chan struct{}),
		log:          slog.Default().With("source", "http_server"),
		queue:        q,
		ext:          opts.Ext,
		lookupLatest: opts.LookupLatest,
		restarter:    opts.Restarter,
		findBrowser:  opts.FindBrowser,
		elements:     opts.Elements,
		upgrader: websocket.Upgrader{
			CheckOrigin: checkWSOrigin,
		},
	}
	s.selfCheck = relay.NewSelfCheck(relay.SelfCheckOptions{Addrs: func() []string {
		if s.mobile == nil {
			return nil
		}
		return s.mobile.DirectAddrs()
	}}).Check
	r.SetStepAsker(s.requests)
	ws.WithStepActions(conn.WithApprovals(s.requests.Granted).StepActionIssues)
	conv.WithUploads(s.uploads)
	if s.elements != nil {
		s.charts = chart.New(s.elements)
	}
	s.usage = harness.NewUsagePoller(harness.NewUsageStore(st), s.harness, harness.UsagePollEvery)
	s.links = machines.NewLinks(st, cl, Version)
	s.bindMachines()
	s.backup = backup.New(st, ws, backup.Options{
		Cloud: cl, Entitled: func() bool { return cl.Entitlement().Has(entitle.Backup) }, Machines: s.machines, Dial: s.links.Dial, Usage: r,
		Pauses: s.pauses, Schedules: s.sched,
	})
	s.chains = chains.NewService(st, ws, s.conv, r, s.requests, slog.Default().With("source", "chains"))
	l.WithSteps(q, s.chains)
	s.chains.WithAlerts(s.alerts)
	s.requests.WithDecider(requests.SourceChain, s.chains)
	artConf, _ := config.Load()
	artCfg := artifacts.ConfigFrom(artConf)
	artBlobs := artifacts.NewBlobs(home.ArtifactBlobsDir(), max(artCfg.MaxBytes, artifacts.MaxDataFileBytes))
	s.artifacts = artifacts.NewService(st, artBlobs, r, ws, artCfg).
		WithContinuer(artContinuer{s}).WithOperations(connectors.NewOperations(s.connectors, r, s.asker(), nil, nil)).
		WithSchedule(s.sched).WithAlerts(s.alerts).WithJournal(jr)
	if key, err := artifacts.LoadLinkKey(home.ArtifactLinkKeyPath()); err != nil {
		s.log.Error("artifacts.link_key", "err", err)
	} else if _, err := s.artifacts.WithHost(key); err != nil {
		s.log.Error("artifacts.host", "err", err)
	}
	s.bindElements()
	s.email.WithArtifacts(s.artifacts)
	ws.WithReportLayouts(s.artifacts)
	s.decisions = decisions.NewService(st, artBlobs, func() config.DecisionsConfig {
		if c, err := config.Load(); err == nil && c != nil {
			return c.Decisions
		}
		return config.DecisionsConfig{}
	})
	s.decisions.Register(policies.EmailReply())
	s.decisions.Register(policies.Route())
	s.connectors.WithRouteDecider(s.decisions)
	toolsCfg, _ := config.Load()
	s.toolbed = toolbed.New(st, toolbed.Options{Home: home.ToolbedDir(), Strict: toolsCfg != nil && toolsCfg.Toolbed.Strict(),
		Path: os.Getenv("PATH"), Build: Version}).WithWorkspaces(ws).WithRuns(r).WithAlerts(s.alerts).WithConnectors(s.connectors)
	if s.speech = opts.Speech; s.speech == nil {
		s.speech = speech.New(s.toolbed, home.SpeechDir(), speech.DefaultPins())
	}
	// The machines service reads the tools for the needs check of a move.
	s.bindMachines()
	sk.WithToolbed(s.toolbed)
	r.WithTools(s.toolbed)
	s.runItems = runitems.New(runitems.Options{Store: st, Config: config.Live, Skills: sk, Bed: s.toolbed, Logins: s.connectors, Alerts: s.alerts})
	sk.WithMachine(s.runItems)
	r.WithItems(s.runItems)
	conn.WithMCPFinder(s.runItems)
	s.alerts.WithMCPFinder(s.runItems)
	r.SetParker(runs.NewParker(r, l, s.requests, s.chains, artifacts.NewRunGate(s.artifacts, r, s.alerts), toolbed.NewGate(s.toolbed), runs.NewRestartGate(r)))
	s.connectors.WithInstall(connectors.InstallConfig{Catalog: s.catalog, GitHub: gh})
	_ = s.connectors.Load() // the service keeps the error; the list route and the daemon report it
	s.outbox = outbox.New(st)
	s.email.WithOutbox(s.outbox)
	s.outbox.Register(outbox.KindEmail, s.email.Outbound(), outbox.Policy{Base: 30 * time.Second, Max: 10 * time.Minute, Attempts: 5})
	s.sendGate = alerts.NewSendGate(func() *workspaces.Service { return s.ws }, func() *alerts.Service { return s.alerts })
	s.channels = channels.New(st, s.outbox, s.connectors, s.conv, s.sendGate).WithJournal(jr).WithQuestions(qs)
	s.outbox.Register(outbox.KindChannel, s.channels, outbox.Policy{Base: 5 * time.Second, Max: 5 * time.Minute, Attempts: 5})
	s.operations().Register(s.outbox)
	r.SetStepActions(stepactions.New(stepactions.Options{Runs: r, Connectors: s.connectors, Operations: s.operations(), Channels: s.channels,
		Email: s.email, Outbox: s.outbox, Alerts: s.alerts, Files: fs, Workspaces: ws, State: s.state, Emit: s.appendBus}))
	s.toolsReg = tools.NewRegistry(s)
	s.exe, _ = mcpclient.RunningExe() //nolint:errcheck // an empty path makes the Claude Desktop add fail
	s.buildAssistantStack(opts.FilesMaxBytes)
	s.mcpHTTP = s.newMCPHandler()
	return s
}

// buildAssistantStack wires the default assistant session manager over this
// server's own services (plan F). BindAssistant replaces every part with the
// daemon's shared instances.
func (s *Server) buildAssistantStack(filesMaxBytes int64) {
	cfg, _ := config.Load()
	// The provider config is read live, so a save lands without a restart
	// (plan 2026-09-26 G). LiveNativeConfig merges the native model with the
	// assistant.model fallback.
	nativeFn := assistant.LiveNativeConfig
	s.asstStore = assistant.NewStore(s.st)
	s.nativeProbe = assistant.NewNativeProbe(assistant.NewNativeModel)
	// The runtime runs the native harness and probes the vendor harnesses.
	// The visor of the runs service runs their sessions.
	rt := agentwire.New(agentwire.Options{ClientName: "trebi", ClientVersion: Version, Logger: s.log})
	assistant.RegisterNativeDriver(rt, nativeFn, s, s.asstStore, filesMaxBytes)
	timing := assistant.ResolverTiming{}
	if cfg != nil {
		timing = assistant.ResolverTiming{
			IdleClose:         cfg.Assistant.IdleCloseDuration(),
			PermissionTimeout: cfg.Assistant.PermissionTimeoutDuration(),
			StartTimeout:      cfg.Assistant.StartTimeoutDuration(),
			MaxLive:           cfg.Assistant.MaxLiveOrDefault(),
		}
	}
	res := assistant.NewResolver(freshConfigSource{}, s.ws, rt, nativeFn, timing)
	s.asstResolve = res
	s.asstDoctor = &assistant.Doctor{Res: res, Workspaces: s.assistantWorkspaces}
	s.asst = assistant.NewManager(rt, s.asstStore, s.conv, res, s.ws, wsMemory{s.ws}, nil,
		assistant.Options{
			MCPURL:       s.mcpURLGuess(),
			TrebiExe:     s.exe,
			SkillsDir:    home.SkillsDir(),
			Skills:       s.skills,
			Items:        s.runItems,
			MaxFileBytes: filesMaxBytes,
			Host:         s.runs.SessionHost,
			Log:          s.log,
		})
	s.asst.SetSecrets(s.secrets)
	s.runs.SetTrebiMCP(s.asst.TrebiMCP)
	s.conv.WithAssistant(s.asst)
	s.bindSecretRequests()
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

// assistantWorkspaces adapts the workspace list for the doctor.
func (s *Server) assistantWorkspaces(ctx context.Context) ([]assistant.WorkspaceInfo, error) {
	list, err := s.ws.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]assistant.WorkspaceInfo, 0, len(list))
	for _, ws := range list {
		out = append(out, assistant.WorkspaceInfo{ID: ws.ID, Name: ws.Name, Path: ws.Path})
	}
	return out, nil
}

// mcpURLGuess renders the /mcp endpoint from config before the listener is
// bound. serve() replaces it with the bound address.
func (s *Server) mcpURLGuess() string {
	port := 7433
	if cfg, err := config.Load(); err == nil && cfg != nil {
		if _, p, err := net.SplitHostPort(cfg.API.ListenAddr()); err == nil {
			if v, err := strconv.Atoi(p); err == nil {
				port = v
			}
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
}

// AssistantSource is the daemon-built assistant stack the server binds.
type AssistantSource interface {
	Assistant() *assistant.Manager
	AssistantStore() *assistant.Store
	AssistantResolver() *assistant.Resolver
	AssistantDoctor() *assistant.Doctor
}

// BindAssistant replaces the default assistant stack with the daemon's
// shared instances, so /v1, /mcp, and the workers drive one set of sessions.
func (s *Server) BindAssistant(src AssistantSource) {
	if src == nil {
		return
	}
	if m := src.Assistant(); m != nil {
		s.asst = m
	}
	if st := src.AssistantStore(); st != nil {
		s.asstStore = st
	}
	if res := src.AssistantResolver(); res != nil {
		s.asstResolve = res
	}
	if doc := src.AssistantDoctor(); doc != nil {
		s.asstDoctor = doc
	}
	if s.conv != nil && s.asst != nil {
		s.conv.WithAssistant(s.asst)
	}
	if d, ok := src.(interface{ SetToolDispatcher(tools.Dispatcher) }); ok {
		d.SetToolDispatcher(s)
	}
	if l := s.listener; l != nil {
		s.asst.SetMCPURL(s.boundMCPURL())
	}
}

// BindControlPlane replaces core services with the daemon's shared instances.
// BindCatalog shares the registry client of the control plane.
func (s *Server) BindCatalog(c *registry.Live) {
	if c != nil {
		s.catalog = c
	}
}

func (s *Server) BindControlPlane(runsSvc *runs.Service, ws *workspaces.Service, connectors *connectors.Service, sched *schedule.Service, alertsSvc *alerts.Service, filesSvc *files.Service, skillsSvc *skills.Service, conv *conversations.Service, aud *audience.Service, harnessSvc *harness.Service, emailSvc *email.Service, cloudSvc *cloudlink.Service, hooksSvc *webhooks.Service, launcher *launch.Launcher, reqSvc *requests.Service, artModel artifacts.Model, jr *journal.Service, q *questions.Service) {
	bind(&s.runs, runsSvc)
	bind(&s.ws, ws)
	bind(&s.connectors, connectors)
	if s.listener != nil && s.connectors != nil {
		s.connectors.SetLocalURL(s.localURL())
	}
	bind(&s.sched, sched)
	bind(&s.alerts, alertsSvc)
	bind(&s.files, filesSvc)
	bind(&s.skills, skillsSvc)
	bind(&s.conv, conv)
	bind(&s.aud, aud)
	bind(&s.jr, jr)
	bind(&s.qs, q)
	bind(&s.harness, harnessSvc)
	bind(&s.email, emailSvc)
	if runsSvc != nil && ws != nil && filesSvc != nil {
		s.proposals = proposals.NewService(s.st, s.files, s.ws, s.runs)
		s.changes = jobchanges.New(s.st, s.ws, s.runs, s.st)
	}
	if cloudSvc != nil {
		s.cloud = cloudSvc.WithMCP(s).WithShares(s)
	}
	bind(&s.hooks, hooksSvc)
	bind(&s.launch, launcher)
	bind(&s.requests, reqSvc)
	if artModel != nil {
		s.artModel = artModel
	}
	s.bindSecretRequests()
	s.bindMachines()
}

// BindSecrets swaps in the daemon's secret service and rebuilds the machines
// service over it.
func (s *Server) BindSecrets(x *secretsvc.Service) {
	if x == nil {
		return
	}
	x.SetHarnessLabel(configHarnessLabel)
	s.secrets = x
	if s.runs != nil {
		s.runs.WithSecrets(x)
	}
	s.bindSecretRequests()
	s.bindMachines()
}

// BindUsage swaps in the daemon's plan limits poller, so a refresh and the
// poll loop share one rate limit.
func (s *Server) BindUsage(p *harness.UsagePoller) { bind(&s.usage, p) }

// BindPauses swaps in the daemon's pause service.
func (s *Server) BindPauses(p *pauses.Service) { bind(&s.pauses, p) }

// BindBackup swaps in the daemon's backup service.
func (s *Server) BindBackup(b *backup.Service) { bind(&s.backup, b) }

// BindMobile swaps in the daemon's phone service.
func (s *Server) BindMobile(m *mobile.Service) { bind(&s.mobile, m) }

// BindDrafts swaps in the daemon's drafts service.
func (s *Server) BindDrafts(d *drafts.Service) { bind(&s.drafts, d) }

// BindFollowUps swaps in the daemon's follow-up service.
func (s *Server) BindFollowUps(f *followups.Service) {
	if f == nil {
		return
	}
	s.followups = f
	if s.launch != nil {
		s.launch.WithFollowUps(f)
	}
}

// BindState swaps in the daemon's state store.
func (s *Server) BindState(st *state.Store) { bind(&s.state, st) }

// BindChains swaps in the daemon's chains service.
func (s *Server) BindChains(c *chains.Service) { bind(&s.chains, c) }

// BindAppsListener swaps in the daemon's app listener, so that a write of
// apps.network applies at once.
func (s *Server) BindAppsListener(l *apps.Listener) {
	if l != nil {
		s.appsListener.Store(l)
	}
}

// BindArtifacts swaps in the daemon's artifacts service and wires Ask to
// this server.
func (s *Server) BindArtifacts(a *artifacts.Service) {
	if a != nil {
		s.artifacts = a.WithContinuer(artContinuer{s})
		s.bindElements()
	}
}

// Charts is the renderer of the server, so that one wasm module also draws the app icons. It is nil with no elements library.
func (s *Server) Charts() *chart.Renderer { return s.charts }

// BindApps swaps in the daemon's apps service. The artifact delete names the app of an artifact.
func (s *Server) BindApps(a *apps.Service) { bind(&s.apps, a) }

// BindAppSupervisor swaps in the daemon's supervisor of the app services. A server that listens already gives it the address of Trebi on this machine.
func (s *Server) BindAppSupervisor(sup *apps.Supervisor) {
	bind(&s.appSup, sup)
	if s.appSup != nil && s.listener != nil {
		s.appSup.SetLocalURL(s.localURL())
	}
}

// uploadsMaxBytes reads uploads.max_bytes from config. 0 is the default.
func uploadsMaxBytes() int64 {
	if c, err := config.Load(); err == nil && c != nil {
		return c.Uploads.MaxBytes
	}
	return 0
}

// stateLimits reads the owner limits from config.
func stateLimits() state.Limits {
	limits := state.DefaultLimits()
	if c, err := config.Load(); err == nil && c != nil {
		d := c.Defaults.State.Resolved()
		limits.OwnerRows, limits.OwnerBytes = d.MaxRows, d.MaxBytes
	}
	return limits
}

// bind keeps the current service when the shared one is nil.
func bind[T any](dst **T, v *T) {
	if v != nil {
		*dst = v
	}
}

func checkWSOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	// Same-origin: the SPA served by this daemon passes even on a
	// non-loopback bind (0.0.0.0 or a LAN/Tailscale address), so remote
	// browsers can attach. Cross-site origins still fail.
	reqHost := r.Host
	if host, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = host
	}
	return strings.EqualFold(h, reqHost)
}

// Runs returns the runs service.
func (s *Server) Runs() *runs.Service { return s.runs }

// Workspaces returns the workspace service.
func (s *Server) Workspaces() *workspaces.Service { return s.ws }

// SetCLIDriver installs a subprocess driver override on the runs service
// (tests; production uses the built-in per-harness drivers).
func (s *Server) SetCLIDriver(d agentwire.Driver) { s.runs.SetCLIDriver(d) }

// Alerts returns the alert service (tests).
func (s *Server) Alerts() *alerts.Service { return s.alerts }

// Skills returns the skills service.
func (s *Server) Skills() *skills.Service   { return s.skills }
func (s *Server) Toolbed() *toolbed.Service { return s.toolbed }

// Assistant returns the session manager.
func (s *Server) Assistant() *assistant.Manager { return s.asst }

// AssistantStore returns the assistant session store.
func (s *Server) AssistantStore() *assistant.Store { return s.asstStore }

// Email returns the email channel service.
func (s *Server) Email() *email.Service { return s.email }

// Cloud returns the hosted link service.
func (s *Server) Cloud() *cloudlink.Service { return s.cloud }

// Hooks returns the hosted webhook service.
func (s *Server) Hooks() *webhooks.Service { return s.hooks }

// Handler returns the root mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routeSystem(mux)
	s.routeWorkspaces(mux)
	s.routeAssistant(mux)
	s.routeAgents(mux)
	s.routeChains(mux)
	s.routeMemory(mux)
	s.routeFiles(mux)
	s.routeFolders(mux)
	s.routeUploads(mux)
	s.routeJobs(mux)
	s.routeSteps(mux)
	s.routeRuns(mux)
	s.routeProposals(mux)
	s.routeJobChanges(mux)
	s.routeRequests(mux)
	s.routeQueue(mux)
	s.routeEvents(mux)
	s.routeInbox(mux)
	s.routeConversations(mux)
	s.routeSpeech(mux)
	s.routeDrafts(mux)
	s.routeConnectors(mux)
	s.routeRouting(mux)
	s.routeHarness(mux)
	s.routePauses(mux)
	s.routeMachines(mux)
	s.routeBackups(mux)
	s.routeTools(mux)
	s.routeToolItems(mux)
	s.routeOnboarding(mux)
	s.routeSettings(mux)
	s.routeSecrets(mux)
	s.routeSkills(mux)
	s.routeTemplates(mux)
	s.routeEmail(mux)
	s.routeOutbox(mux)
	s.routeNotify(mux)
	s.routePresence(mux)
	s.routeHooks(mux)
	s.routeMobile(mux)
	s.routeState(mux)
	s.routeJournal(mux)
	s.routeQuestions(mux)
	s.routeFollowUps(mux)
	s.routeArtifacts(mux)
	s.routeApps(mux)
	s.routeSignIn(mux)
	s.routeDecisions(mux)
	s.routeConnectorOperations(mux)
	s.routeMCP(mux)
	s.routeMCPClients(mux)
	s.routeLoginReturn(mux)
	// Dispatch from catalog tools re-enters here, audit-wrapped and
	// noTraversal-wrapped. MCP and native dispatch share that path.
	s.apiMux = mux
	// The run use noter sits next to the confirm gate: the other gates
	// refuse before it, and it sees the status of the handler itself.
	s.apiWrapped = s.actorMiddleware(s.appChatGate(mux, s.auditMiddleware(personGate(s.forwardMachine(noTraversalMiddleware(s.ownedJobPath(mux, s.memberGate(mux, s.personViewGate(newRemoteGate(mux).wrap(newScopeGate(mux).wrap(s.archivedGate(newRunUseNoter(mux, s.runs).wrap(newConfirmGate().wrap(mux))))))))))))))
	// A content link skips the whole chain: its cap is the credential. The
	// host page (/h/) skips it for the same reason. A library file (/_t/)
	// skips it too: the files are public and the frame of a page sends no
	// credential. A plain handler, not a mux, so that every other path
	// reaches the chain uncleaned, with its traversal guard.
	top := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/_t/"); ok {
			switch r.Method {
			case http.MethodGet, http.MethodHead:
				s.handleElementsAsset(w, r, rest)
				return
			case http.MethodOptions:
				contentPreflight(w)
				return
			}
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/h/"); ok {
			if token, _, ok := strings.Cut(rest, "/"); ok {
				switch r.Method {
				case http.MethodGet, http.MethodHead:
					s.hostPage(w, r, token)
					return
				case http.MethodOptions:
					contentPreflight(w)
					return
				}
			}
		}
		if strings.HasPrefix(r.URL.Path, apps.RelayPrefix) {
			s.serveRelayApps(w, r)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/a/"); ok {
			if token, p, ok := strings.Cut(rest, "/"); ok {
				switch r.Method {
				case http.MethodGet, http.MethodHead:
					s.contentLinks(w, r, token, p)
					return
				case http.MethodOptions:
					contentPreflight(w)
					return
				}
			}
		}
		s.apiWrapped.ServeHTTP(w, r)
	})
	if s.ext.UI != nil {
		// The SPA sits beside the API on one mux.
		return ui.Handler(s.ext.UI, top)
	}
	if fsys, ok := ui.FS(); ok {
		return ui.Handler(fsys, top)
	}
	return top
}

// Root is the one handler of the loopback listener. The relay hub serves
// each phone stream with it too. It is built once.
func (s *Server) Root() http.Handler {
	s.rootOnce.Do(func() { s.root = s.Handler() })
	return s.root
}

// ListenAndServe binds addr (e.g. 127.0.0.1:0) and serves HTTP.
func (s *Server) ListenAndServe(addr string) (actual string, err error) {
	return s.serve(addr, "", "")
}

// ListenAndServeTLS binds addr and serves HTTPS with the PEM pair.
func (s *Server) ListenAndServeTLS(addr, certFile, keyFile string) (actual string, err error) {
	return s.serve(addr, certFile, keyFile)
}

func (s *Server) serve(addr, certFile, keyFile string) (actual string, err error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	s.listener = ln
	s.httpServer = &http.Server{Handler: s.Root()}
	s.scheme = "http"
	if certFile != "" {
		s.scheme = "https"
	}
	actual = ln.Addr().String()
	// Sessions started from now on inject the bound /mcp URL.
	if s.asst != nil {
		s.asst.SetMCPURL(s.boundMCPURL())
	}
	if s.connectors != nil {
		s.connectors.SetLocalURL(s.localURL())
	}
	if s.toolbed != nil {
		s.toolbed.SetLocalURL(s.localURL())
	}
	if s.appSup != nil {
		s.appSup.SetLocalURL(s.localURL())
	}
	s.startDoctorRefresher()
	// An update of macOS or of Trebi restarts the daemon and can empty the
	// shader cache of the speech program.
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		s.speech.Warm(s.ctx)
	}()
	// Serve exits when Shutdown closes the listener; Server owns that lifetime.
	go func() {
		var err error
		if certFile != "" {
			err = s.httpServer.ServeTLS(ln, certFile, keyFile)
		} else {
			err = s.httpServer.Serve(ln)
		}
		if err != nil && err != http.ErrServerClosed {
			s.log.Error("http serve", "error", err)
		}
	}()
	return actual, nil
}

// WriteAPIJSON writes the port and URL to api.json. Clients read it to find
// a daemon that bound an ephemeral port.
func (s *Server) WriteAPIJSON(listenAddr string) error {
	if err := home.EnsureDirs(); err != nil {
		return err
	}
	host, portStr, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return err
	}
	port, _ := strconv.Atoi(portStr)
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		// A wildcard bind is dual-stack; 127.0.0.1 is the canonical client
		// URL (Go reports [::] for an IPv4 wildcard on macOS).
		host = "127.0.0.1"
	}
	scheme := s.scheme
	if scheme == "" {
		scheme = "http"
	}
	doc := map[string]any{
		"port": port,
		"url":  scheme + "://" + net.JoinHostPort(host, portStr),
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return os.WriteFile(home.APIJSONPath(), b, 0o600)
}

// boundMCPURL renders the /mcp endpoint on the bound listener.
func (s *Server) boundMCPURL() string {
	if s.listener == nil {
		return s.mcpURLGuess()
	}
	host, port, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		return s.mcpURLGuess()
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	scheme := s.scheme
	if scheme == "" {
		scheme = "http"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/mcp"
}

// Shutdown stops the HTTP server and closes open streams.
func (s *Server) Shutdown(ctx context.Context) error {
	s.doneOnce.Do(func() { close(s.done) })
	s.cancel()
	// A probe that hangs in exec must not hang the shutdown. The waiter ends
	// when the round ends.
	bgDone := make(chan struct{})
	go func() { s.bg.Wait(); close(bgDone) }()
	select {
	case <-bgDone:
	case <-ctx.Done():
	}
	if s.moves != nil {
		s.moves.Close()
	}
	if s.asst != nil {
		_ = s.asst.Shutdown(ctx)
	}
	if s.runs == s.ownRuns {
		s.runs.CloseCLIRuns(ctx)
	}
	if s.httpServer == nil {
		return nil
	}
	return s.httpServer.Shutdown(ctx)
}

// bindElements lets the artifacts service check the elements major of a
// manifest, draw chart images from the ssr build, and build React pages with
// the import map of the react build. With no library all three are off.
func (s *Server) bindElements() {
	if s.elements == nil {
		return
	}
	s.artifacts.WithElements(s.elements).WithCharts(s.charts)
	raw, err := s.elements.ReadFile("react@1", "importmap.json")
	if err != nil {
		s.log.Error("artifacts.import_map", "err", err)
		return
	}
	var m artifacts.ImportMap
	if err := json.Unmarshal(raw, &m); err != nil {
		s.log.Error("artifacts.import_map", "err", err)
		return
	}
	s.artifacts.WithJSX(artifacts.NewJSXBuilder(m))
}

// bindSecretRequests joins the secret service and the requests service.
func (s *Server) bindSecretRequests() {
	if s.secrets == nil || s.requests == nil {
		return
	}
	s.secrets.SetTrebiActions(config.SecretActionStore{})
	requests.NewSecretBridge(s.requests, s.secrets).Wire()
}

// localURL is the API address on the bound listener, for the login return
// page on this computer.
func (s *Server) localURL() string { return strings.TrimSuffix(s.boundMCPURL(), "/mcp") }

func (s *Server) uiVersion() string {
	if s.ext.UI != nil {
		return s.ext.UIVersion
	}
	return UIVersion
}

func (s *Server) edition() string {
	if s.ext.Edition != "" {
		return s.ext.Edition
	}
	return "free"
}

// maskedBody builds one masked list body (plan 2026-09-22 Part G): every
// row passes through payload with the mask flag, and ?reveal=1 unmasks
// all of them and records one audit entry.
func maskedBody[T any](s *Server, r *http.Request, key, audit string, rows []T, payload func(T, bool) map[string]any) map[string]any {
	masked := r.URL.Query().Get("reveal") != "1"
	if !masked {
		s.log.Info(audit, "count", len(rows))
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, payload(row, masked))
	}
	return map[string]any{key: items}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// APIError envelope.
type APIError struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details,omitempty"`
}

type ErrorBody struct {
	Error APIError `json:"error"`
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, ErrorBody{Error: APIError{Code: errCode, Message: msg}})
}

func writeErrDetails(w http.ResponseWriter, code int, errCode, msg string, details any) {
	writeJSON(w, code, map[string]any{
		"error": map[string]any{"code": errCode, "message": msg, "details": details},
	})
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// appendBus emits one bus event after a non-DB write (files, secrets, config).
// Do not use this for DB-backed entities — wrap those with store.AppendEntity
// so the row and the bus frame commit together. A crash must not advance an
// entity past what the bus recorded.
func (s *Server) appendBus(ctx context.Context, ev store.BusEvent) {
	if _, err := s.st.Append(ctx, ev); err != nil {
		s.log.Warn("bus append failed", "topic", ev.Topic, "error", err)
	}
}

// configHarnessLabel gives the label of a harness id from the live config.
func configHarnessLabel(id string) string { return harnessLabeler()(id) }
