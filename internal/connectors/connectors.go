// Package connectors loads connections, resolves their manifests through the
// package, connection, and workspace layers, and supervises one process per
// connection. A connection is one account of a connector type with up to
// three capabilities: actions, events, and a channel.
package connectors

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/streamlog"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

var (
	// ErrNotFound is a missing connection.
	ErrNotFound = errors.New("connector not found")
	// ErrInherited is a mutation against a read-only discovered MCP server.
	ErrInherited = errors.New("inherited from user MCP config")
	// ErrReserved is a write against a native connector name.
	ErrReserved = errors.New("connector name is reserved")
	// ErrExists is a create with a slug that another connection has.
	ErrExists = errors.New("connector already exists")
	// ErrNoEvents is a lifecycle action on a connector with no events block.
	ErrNoEvents = errors.New("connector has no events block")
	// ErrLoadFailed is a write to a connection whose folder does not load.
	ErrLoadFailed = errors.New("connection did not load")
	// ErrDuplicate is an injected event whose source id is already stored.
	ErrDuplicate = errors.New("event source id already recorded")
	// ErrEventNotFound is a redispatch of a missing events row.
	ErrEventNotFound = errors.New("event not found")
	errUnknownType   = errors.New("type is not in events.types")
)

// AmbiguousError is a connector name that matches more than one row.
type AmbiguousError struct {
	Name string
	IDs  []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("connector name %q is ambiguous; use id (%s)", e.Name, strings.Join(e.IDs, ", "))
}

// StateStopped is the state that a StatusHook gets when the session of a
// process ends.
const StateStopped = "stopped"

// StatusHook is told about each adapter state change of a connection, and
// about the end of a session (StateStopped). The daemon wires it to the
// outbox, so held rows wake on connected, and to the secret cache.
type StatusHook func(ctx context.Context, id, state string)

// FloodHook is told about an event that Trebi dropped because the queue of
// the job is full. The daemon wires it to the trigger_flood alert.
type FloodHook func(ctx context.Context, workspaceID, job, connection string)

// Service stores connections and supervises their processes.
type Service struct {
	st    *store.Store
	ws    *workspaces.Service
	sk    *skills.Service
	queue *dispatch.Queue
	log   *slog.Logger

	mu        sync.Mutex
	procs     map[string]*proc                                   // by connection id
	conns     map[string]Connection                              // by connection id
	slugs     map[string]string                                  // slug → connection id
	loadErr   map[string]error                                   // folder name → load error; blocks writes to that connection
	overrides map[string]map[string]workspaces.ConnectorOverride // workspace → slug
	flows     map[string]*Flow                                   // by connection id and flow id
	keyChecks map[string]string                                  // connection id → error of the last failed key check
	started   bool                                               // StartAll ran; reconcile starts new connections
	writeMu   sync.Mutex                                         // held across read, check, and save of a write
	logMu     sync.Mutex                                         // serializes stream log appends and rotations
	rss       rssCache                                           // one process table scan per list
	runCtx    context.Context                                    // process lifetime; not the caller's (HTTP) context
	mcpFinder MCPFinder                                          // finds the MCP entries of the harnesses
	version   string                                             // daemon version for initialize
	onStatus  StatusHook
	onFlood   FloodHook
	wg        sync.WaitGroup

	secretSrc secretSource   // nil: no secret reference expands
	manifests *manifestCache // parsed manifests by folder
	catalog   Catalog
	relHTTP   *http.Client
	githubURL string
	// releaseAPI lets a release that the plain link does not give come
	// through the GitHub API. A fixture release host with no fixture API
	// never reaches the real API.
	releaseAPI bool
	gh         *githublink.Client
	updates    map[string]Pending   // connection id → newer version on its track or branch
	inspected  map[string]inspected // resolved fingerprint → MCP inspection
	checks     map[string]staged    // link check id → staging folder
	pkgErr     map[string]error     // connection id → last package restore error
	srcErr     map[string]error     // connection id → last link update check error

	// now, sleep, and the session intervals are injectable for tests.
	now       func() time.Time
	sleep     func(context.Context, time.Duration) bool
	pingEvery time.Duration
	authEvery time.Duration

	trigMu     sync.Mutex
	trigFP     string
	trigByConn map[string][]cachedTrig
	claims     map[roomClaim]workspaces.JobRow // room → the job that replies in it

	convs     conversationProbe  // nil: no conversation is open
	aud       *audience.Service  // nil: events get no audience
	jr        *journal.Service   // nil: own messages get no journal row
	qs        *questions.Service // nil: a quoted reply marks no question
	reactions reactionLog        // nil: a channel reaction shows on no message
	filled    sync.Map           // audience.Place → true: FillLegacy ran for the place

	batchClock dispatch.BatchClock // tick times of batch triggers

	oauth       *mcpauth.Client
	cloudReturn string           // return page on Trebi Cloud
	loginCloud  LoginCloud       // nil: no cloud return page
	localURL    string           // API address on this computer
	oauthStates map[string]*Flow // OAuth state → open flow

	hooks        HookProvider  // nil: no connection gets a hosted hook
	webhookWake  chan struct{} // wakes the webhook queue
	webhookEvery time.Duration

	routeDecider RouteDecider // nil: the router step asks a person
	onRouteWait  RouteWaitHook
	routerWake   chan struct{} // wakes the router worker
	routerEvery  time.Duration
	routeMu      sync.Mutex // serializes the writes of conversation choices
}

// conversationProbe reports whether a job conversation is open (plan A.9).
type conversationProbe interface {
	// within is the limit after the last run; 0 is no limit.
	ConversationOpen(ctx context.Context, workspaceID, job, key string, within time.Duration) (bool, error)
}

// cachedTrig is one route in the index. The index keeps inactive targets,
// broken routes, and routes that get nothing for the dependents list;
// dispatch skips a route that gets nothing.
type cachedTrig struct {
	row      workspaces.JobRow // the target row; ID "" when the target is missing
	j        *job.Job
	tr       job.Trigger // routing.Route.Trigger(connection); tr.Route is the route id
	route    routing.Route
	mode     string // the mode of the routes file
	file     *routing.File
	active   bool
	disabled bool   // gets: off
	broken   string // "" or the reason that dispatch starts no run
}

// roomClaim is one room of a connector in one workspace.
type roomClaim struct{ ws, slug, room string }

// live reports whether dispatch looks at the route.
func (c cachedTrig) live() bool { return c.active && !c.disabled }

// NativeMeta carries the native identity of an injected event.
type NativeMeta struct {
	SourceID string
	Identity string
	Room     string
	Thread   string
	Sender   string
	Type     string
	Text     string // what a person reads; contains tests it
	Subject  string // the title of the thread, for example the subject of a mail
}

// eventRecord is one persisted ingress event. connector is the type and
// instance the connection id.
type eventRecord struct {
	id         string
	connector  string
	instance   string
	raw        string
	trace      string
	receivedAt string
	payload    any
	sourceID   string
	identity   string
	sender     string
	eventType  string
	room       string
	thread     string
	catchUp    bool
	text       string
	replyTo    string
	root       string // the conversation root (plan A.7)
	subject    string // the thread title, for example the subject of a mail
	builtins   bool   // a trebi-connector/1 event or a mapped lines event; it gets the built-in vars
	bot        bool
	self       bool
	roomName   string
	roomKind   string
	members    []string // the people of the room, when the connector reports them
	ts         string
	slug       string // the connection slug at dispatch
	threadless bool   // a channel without the threads feature: the room is the conversation (plan A.8)
}

// ConnectionPatch updates a connection. A present field replaces the stored
// value. A null patch or manifest removes it. A masked input ("***") keeps
// the stored value. A new slug rewrites the references to the old one.
type ConnectionPatch struct {
	Slug     *string            `json:"slug"`
	Title    *string            `json:"title"`
	Version  *string            `json:"version"`
	Track    *string            `json:"track"`
	Login    *string            `json:"login"`
	Inputs   *map[string]string `json:"inputs"`
	Patch    json.RawMessage    `json:"patch"`
	Manifest json.RawMessage    `json:"manifest"`
	// Subscriptions replaces the list. JSON null clears it.
	Subscriptions json.RawMessage `json:"subscriptions"`
	// Scope replaces the workspace ids that see the connection. "global"
	// or JSON null makes it global.
	Scope json.RawMessage `json:"scope"`
	// OAuth replaces the OAuth settings. JSON null removes them.
	OAuth json.RawMessage `json:"oauth"`
	// Receive replaces the events to receive. JSON null keeps all. A change
	// does not restart the process.
	Receive json.RawMessage `json:"receive"`
}

// New creates a connectors service.
func New(st *store.Store, ws *workspaces.Service, sk *skills.Service) *Service {
	return &Service{
		st: st, ws: ws, sk: sk,
		manifests:   &manifestCache{},
		queue:       dispatch.NewQueue(st),
		log:         slog.Default().With("source", "connectors"),
		procs:       make(map[string]*proc),
		conns:       map[string]Connection{},
		slugs:       map[string]string{},
		loadErr:     map[string]error{},
		overrides:   map[string]map[string]workspaces.ConnectorOverride{},
		flows:       map[string]*Flow{},
		updates:     map[string]Pending{},
		inspected:   map[string]inspected{},
		checks:      map[string]staged{},
		pkgErr:      map[string]error{},
		srcErr:      map[string]error{},
		oauthStates: map[string]*Flow{},
		runCtx:      context.Background(),
		now:         time.Now,
		sleep:       sleepCtx,
		pingEvery:   30 * time.Second,
		authEvery:   5 * time.Minute,

		webhookWake:  make(chan struct{}, 1),
		webhookEvery: webhookTick,

		routerWake:  make(chan struct{}, 1),
		routerEvery: routerTick,
	}
}

// MCPFinder reads the MCP entries of the installed harness configs.
type MCPFinder interface {
	FoundMCP(ctx context.Context) ([]harness.MCPServer, error)
}

// WithMCPFinder wires the toolbed reader of the harness MCP files.
func (s *Service) WithMCPFinder(f MCPFinder) *Service {
	s.mcpFinder = f
	return s
}

// WithVersion sets the daemon version that initialize sends.
func (s *Service) WithVersion(v string) *Service {
	s.version = v
	return s
}

// WithConversations sets the probe that finds open job conversations, so a
// reply continues its run (replies: continue).
func (s *Service) WithConversations(p conversationProbe) *Service {
	s.convs = p
	return s
}

// WithAudience sets the audience service that stamps the people of the room
// on each channel event.
func (s *Service) WithAudience(a *audience.Service) *Service {
	s.aud = a
	return s
}

// WithJournal sets the journal that records the own messages of a
// connection in a room with a conversation.
func (s *Service) WithJournal(j *journal.Service) *Service {
	s.jr = j
	return s
}

// reactionLog stores a reaction on the chat message that it names.
type reactionLog interface {
	ReactTx(ctx context.Context, tx *sql.Tx, r conversations.ChannelReaction) error
}

// BindReactions sets the store of the reactions that channels report.
func (s *Service) BindReactions(l reactionLog) {
	s.reactions = l
}

// WithQuestions sets the questions that a quoted reply marks as replied.
func (s *Service) WithQuestions(q *questions.Service) *Service {
	s.qs = q
	return s
}

// WithQueue sets the queue that matched events go to. The daemon passes its
// own, so the queue and the pipeline share one clock.
func (s *Service) WithQueue(q *dispatch.Queue) *Service {
	s.queue = q
	return s
}

// WithBatchClock sets the tick times of batch triggers. The daemon passes
// its start time.
func (s *Service) WithBatchClock(c dispatch.BatchClock) *Service {
	s.batchClock = c
	return s
}

// OnStatus sets the hook for adapter state changes.
func (s *Service) OnStatus(h StatusHook) *Service {
	s.onStatus = h
	return s
}

// OnFlood sets the hook for dropped events.
func (s *Service) OnFlood(h FloodHook) *Service {
	s.onFlood = h
	return s
}

// Load scans the connection folders and the workspace layers into memory. A
// folder that does not load gets a load error; the last good copy of that
// connection stays, and writes to it fail until it loads again. The other
// connections are not affected.
func (s *Service) Load() error {
	conns, errs := readConnections()
	overrides := s.loadOverrides(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range errs {
		if old, ok := s.conns[id]; ok {
			conns[id] = old
		}
	}
	slugs := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(conns)) {
		c := conns[id]
		if other, dup := slugs[c.Slug]; dup {
			errs[id] = fmt.Errorf("slug %q is also used by %s", c.Slug, other)
			delete(conns, id)
			continue
		}
		slugs[c.Slug] = id
	}
	s.conns, s.slugs, s.loadErr, s.overrides = conns, slugs, errs, overrides
	var all []error
	for _, id := range slices.Sorted(maps.Keys(errs)) {
		all = append(all, fmt.Errorf("%s: %w", id, errs[id]))
	}
	return errors.Join(all...)
}

// LoadErr joins the load errors of every folder, or returns nil.
func (s *Service) LoadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []error
	for _, id := range slices.Sorted(maps.Keys(s.loadErr)) {
		all = append(all, fmt.Errorf("%s: %w", id, s.loadErr[id]))
	}
	return errors.Join(all...)
}

// Lookup returns the connection with the slug or the id ref.
func (s *Service) Lookup(ref string) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.conns[ref]; ok {
		return c.clone(), nil
	}
	if id, ok := s.slugs[ref]; ok {
		return s.conns[id].clone(), nil
	}
	if err, ok := s.loadErr[ref]; ok {
		return Connection{}, fmt.Errorf("%w: %s: %v", ErrLoadFailed, ref, err)
	}
	return Connection{}, fmt.Errorf("connector %q not found: %w", ref, ErrNotFound)
}

// SlugOf returns the current slug of a connection id, or "" when the id is
// not a connection. A native id is its own slug.
func (s *Service) SlugOf(id string) string {
	if Native(id) {
		return id
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[id].Slug
}

// IDOf returns the id of a slug or id ref, or "" when no connection has it.
// A native name is its own id.
func (s *Service) IDOf(ref string) string {
	if Native(ref) {
		return ref
	}
	c, err := s.Lookup(ref)
	if err != nil {
		return ""
	}
	return c.ID
}

// ConnectionFor returns the id of a slug or id ref, or "" when no
// connection has it, the workspace turned it off, or its scope does not
// list the workspace.
func (s *Service) ConnectionFor(ref, workspaceID string) string {
	id := s.IDOf(ref)
	if id == "" || !s.visibleIn(workspaceID, s.SlugOf(id)) {
		return ""
	}
	return id
}

// ConnectionTypes lists the connections that the workspace sees: type to the
// sorted slugs. An empty workspace sees every connection.
func (s *Service) ConnectionTypes(_ context.Context, workspaceID string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, c := range s.snapshot() {
		if s.visibleIn(workspaceID, c.Slug) {
			out[c.Type] = append(out[c.Type], c.Slug)
		}
	}
	return out, nil
}

// Create stores a new connection. It fills the id and, when empty, the
// default slug, and returns the stored value. A used slug is ErrExists.
func (s *Service) Create(ctx context.Context, c Connection) (Connection, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	c = c.clone()
	c.ID = NewConnectionID()
	c.Title = strings.TrimSpace(c.Title)
	if c.Slug == "" {
		c.Slug = s.nextSlug(c.Type)
	}
	if err := s.GuardReserved(c.Slug); err != nil {
		return Connection{}, err
	}
	if !s.slugFree(c.Slug, c.ID) {
		return Connection{}, fmt.Errorf("%w: slug %q", ErrExists, c.Slug)
	}
	s.assignLogin(&c)
	if err := s.commit(ctx, c, nil, nil); err != nil {
		_ = NewFolder(c.ID).Remove() // best effort; the create already failed
		return Connection{}, err
	}
	return s.Lookup(c.ID)
}

// Patch applies a field update to a connection. It returns the config files
// that a slug change rewrote.
func (s *Service) Patch(ctx context.Context, ref string, p ConnectionPatch) ([]string, error) {
	if err := s.GuardReserved(ref); err != nil {
		return nil, err
	}
	if err := s.GuardMutate(ref); err != nil {
		return nil, err
	}
	if p.Version != nil {
		if err := s.patchVersion(ctx, ref, *p.Version); err != nil {
			return nil, err
		}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	old, err := s.Lookup(ref)
	if err != nil {
		return nil, err
	}
	if err := s.checkLoaded(old.ID); err != nil {
		return nil, err
	}
	c := old.clone()
	if err := p.apply(&c); err != nil {
		return nil, err
	}
	loginChanged := old.Login != c.Login
	var keep map[string]bool
	if p.Inputs != nil {
		if keep, err = c.keepSecrets(old); err != nil {
			return nil, err
		}
	}
	rw, err := s.rewriteSlug(ctx, old, c)
	if err != nil {
		return nil, err
	}
	if err := s.commit(ctx, c, &old, keep); err != nil {
		if rw != nil {
			rw.rollback()
		}
		return nil, err
	}
	if loginChanged {
		s.mu.Lock()
		clear(s.inspected)
		s.mu.Unlock()
	}
	if rw == nil {
		return nil, nil
	}
	overrides := s.loadOverrides(ctx)
	s.mu.Lock()
	s.overrides = overrides
	s.mu.Unlock()
	return rw.changed(), nil
}

// Delete stops a connection and removes its folder. The skills of its type
// go when no other connection has the type. GC then removes each package
// version that no connection uses.
func (s *Service) Delete(ctx context.Context, ref string) error {
	if err := s.GuardReserved(ref); err != nil {
		return err
	}
	if err := s.GuardMutate(ref); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	c, err := s.Lookup(ref)
	if err != nil {
		if IsConnectionID(ref) && errors.Is(err, ErrLoadFailed) {
			return s.removeBroken(ctx, ref)
		}
		return err
	}
	s.unsyncBeforeDelete(ctx, c.ID)
	s.forgetOAuth(ctx, c)
	s.mu.Lock()
	delete(s.conns, c.ID)
	delete(s.slugs, c.Slug)
	s.forgetLocked(c.ID)
	s.mu.Unlock()
	s.reconcile(ctx)
	s.dropWebhooks(ctx, c.ID)
	s.dropStats(ctx, c.ID)
	if err := NewFolder(c.ID).Remove(); err != nil {
		return fmt.Errorf("remove connection folder: %w", err)
	}
	if !s.ofType(c.Type, c.ID) {
		s.deleteContributedSkills(ctx, c.Type)
	}
	if _, err := s.GC(ctx, false); err != nil {
		s.log.Warn("connector gc", "error", err)
	}
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "connector.deleted", Entity: "connector", EntityID: c.ID, Action: "deleted",
		Attrs: map[string]string{"slug": c.Slug, "type": c.Type},
	}); err != nil {
		s.log.Warn("bus append", "topic", "connector.deleted", "error", err)
	}
	return nil
}

// Override returns the workspace layer of one connection.
func (s *Service) Override(ctx context.Context, workspaceID, ref string) (workspaces.ConnectorOverride, bool, error) {
	if s.ws == nil {
		return workspaces.ConnectorOverride{}, false, nil
	}
	c, err := s.Lookup(ref)
	if err != nil {
		return workspaces.ConnectorOverride{}, false, err
	}
	all, err := s.ws.ConnectorOverrides(ctx, workspaceID)
	if err != nil {
		return workspaces.ConnectorOverride{}, false, err
	}
	ov, ok := all[c.Slug]
	return ov, ok, nil
}

// SetOverride writes, or with nil removes, the workspace layer of a
// connection. The layer can only turn the connection off or patch its
// actions and skill.
func (s *Service) SetOverride(ctx context.Context, workspaceID, ref string, ov *workspaces.ConnectorOverride) error {
	if s.ws == nil {
		return errors.New("workspaces are not available")
	}
	if err := s.GuardReserved(ref); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	c, err := s.Lookup(ref)
	if err != nil {
		return err
	}
	if ov != nil {
		if err := ov.Validate(); err != nil {
			return &ValidationError{Name: c.Slug, Layer: LayerWorkspace, Fields: []FieldError{{Field: "patch", Message: err.Error()}}}
		}
		if !ov.Disabled {
			if _, err := resolveConnection(c, workspaceID, ov, s.manifests); err != nil {
				return err
			}
		}
	}
	if err := s.ws.SetConnectorOverride(ctx, workspaceID, c.Slug, ov); err != nil {
		return err
	}
	overrides := s.loadOverrides(ctx)
	s.mu.Lock()
	s.overrides = overrides
	s.mu.Unlock()
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "connector.updated", Entity: "connector", EntityID: c.ID, Action: "updated",
		Attrs: map[string]string{"workspace": workspaceID, "slug": c.Slug, "type": c.Type},
	}); err != nil {
		s.log.Warn("bus append", "topic", "connector.updated", "error", err)
	}
	return nil
}

// List returns the connection rows, with live status, unioned with inherited
// MCP servers. With a workspace, each row applies the workspace layer.
func (s *Service) List(workspaceID string) []map[string]any {
	stats := s.eventStats()
	var trigs map[string][]cachedTrig
	if s.ws != nil {
		trigs = s.triggerIndex(context.Background()) // List has no request context; the index is cached
	}
	var out []map[string]any
	fpIndex := map[string]int{}
	problems := s.routingProblemCounts(workspaceID)
	for _, c := range s.snapshot() {
		row := s.connectionRow(c, workspaceID, stats, trigs[c.Slug])
		row["routing_problems"] = problems[c.Slug]
		if fp, ok := row["mcp_fingerprint"].(string); ok && fp != "" {
			fpIndex[fp] = len(out)
		}
		delete(row, "mcp_fingerprint")
		out = append(out, row)
	}
	s.mu.Lock()
	broken := map[string]error{}
	for id, err := range s.loadErr {
		if _, ok := s.conns[id]; !ok {
			broken[id] = err
		}
	}
	s.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(broken)) {
		out = append(out, map[string]any{
			"id": id, "type": "", "slug": "", "title": "", "provenance": "managed", "managed": true,
			"capabilities": []string{}, "load_error": broken[id].Error(),
		})
	}
	return s.unionInherited(out, fpIndex)
}

// Get returns one connection row by slug or id.
func (s *Service) Get(ref string) (map[string]any, error) {
	return s.GetFor(ref, "")
}

// GetFor returns one row by slug or id with the workspace layer applied. An
// inherited MCP server matches by its id, or by a name no other row has.
func (s *Service) GetFor(ref, workspaceID string) (map[string]any, error) {
	if c, err := s.Lookup(ref); err == nil {
		return s.row(c, workspaceID), nil
	}
	var byName []map[string]any
	for _, row := range s.List(workspaceID) {
		if fmt.Sprint(row["id"]) == ref {
			return row, nil
		}
		if fmt.Sprint(row["slug"]) == ref {
			byName = append(byName, row)
		}
	}
	switch len(byName) {
	case 0:
		return nil, fmt.Errorf("connector %q not found: %w", ref, ErrNotFound)
	case 1:
		return byName[0], nil
	}
	ids := make([]string, len(byName))
	for i, r := range byName {
		ids[i] = fmt.Sprint(r["id"])
	}
	return nil, &AmbiguousError{Name: ref, IDs: ids}
}

// HasEvents reports whether a connection has an events block. A missing ref
// is ErrNotFound.
func (s *Service) HasEvents(ref string) error {
	if _, err := s.Lookup(ref); err != nil {
		if _, gerr := s.Get(ref); gerr != nil {
			return err
		}
		return fmt.Errorf("%w: connector %q is not managed", ErrInherited, ref)
	}
	r, err := s.Resolve(ref, "")
	if err != nil {
		return err
	}
	if r.Manifest.Events == nil {
		return fmt.Errorf("%w: %q", ErrNoEvents, ref)
	}
	return nil
}

// IsChannel reports whether a connection is a channel that can hold a
// conversation.
func (s *Service) IsChannel(ref string) bool {
	r, err := s.Resolve(ref, "")
	return err == nil && slices.Contains(r.Manifest.Modes(), manifest.ModeReply)
}

// ChannelInfo returns the title, the speaker, and the words of a connection.
// A connection that does not resolve gives the zero value, which is not a bot.
func (s *Service) ChannelInfo(ref string) ChannelInfo {
	r, err := s.Resolve(ref, "")
	if err != nil {
		return ChannelInfo{}
	}
	info := ChannelInfo{Title: r.Title, Bot: r.SpeaksAsBot()}
	if r.Manifest.Channel != nil {
		info.Words = r.Manifest.Channel.Words
	}
	return info
}

// GuardReserved refuses record and lifecycle writes against a native
// connector name. The native service still owns its event and cursor rows,
// so InjectEvent and PutCursor do not call it.
func (s *Service) GuardReserved(ref string) error {
	if manifest.Reserved(ref) {
		return fmt.Errorf("%w: %q is a native connector", ErrReserved, ref)
	}
	return nil
}

// GuardMutate refuses writes against inherited MCP rows. A missing ref
// passes, so the caller reports its own not found.
func (s *Service) GuardMutate(ref string) error {
	if _, err := s.Lookup(ref); err == nil || errors.Is(err, ErrLoadFailed) {
		return nil
	}
	row, err := s.Get(ref)
	if err != nil {
		var amb *AmbiguousError
		if errors.As(err, &amb) {
			return err
		}
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if managed, _ := row["managed"].(bool); managed {
		return nil
	}
	if path := inheritedOriginPath(row); path != "" {
		return fmt.Errorf("%w: inherited from %s; edit there", ErrInherited, path)
	}
	return fmt.Errorf("%w; edit the origin file", ErrInherited)
}

// RewritePathPrefix updates the file sources, inline commands, and input
// values that point at old. dryRun reports the slugs without writing. Slugs
// are sorted.
func (s *Service) RewritePathPrefix(old, new string, dryRun bool) ([]string, error) {
	if s == nil || strings.TrimSpace(old) == "" || old == new {
		return nil, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.Load(); err != nil {
		s.log.Warn("connections", "error", err)
	}
	var changed []Connection
	for _, c := range s.snapshot() {
		if c.rewritePaths(old, new) {
			changed = append(changed, c)
		}
	}
	slugs := make([]string, 0, len(changed))
	for _, c := range changed {
		slugs = append(slugs, c.Slug)
	}
	if dryRun {
		return slugs, nil
	}
	for _, c := range changed {
		if err := NewFolder(c.ID).Save(c); err != nil {
			return slugs, err
		}
		s.mu.Lock()
		s.conns[c.ID] = c
		s.mu.Unlock()
	}
	return slugs, nil
}

// GetCursor returns the stored connector cursor of a connection. A missing
// cursor has an empty LastEventID.
func (s *Service) GetCursor(_ context.Context, ref string) (Cursor, error) {
	f, err := s.cursorFolder(ref)
	if err != nil {
		return Cursor{}, err
	}
	return f.Cursor()
}

// PutCursor writes the connector cursor of a connection. Not a bus entity.
func (s *Service) PutCursor(_ context.Context, ref, lastEventID string) error {
	if err := s.GuardMutate(ref); err != nil {
		return err
	}
	f, err := s.cursorFolder(ref)
	if err != nil {
		return err
	}
	return f.SetCursor(Cursor{LastEventID: lastEventID, UpdatedAt: s.now().UTC().Format(time.RFC3339)})
}

// OpenLog returns a reader of the stream log of a connection.
func (s *Service) OpenLog(ref string) (*streamlog.Reader, error) {
	c, err := s.Lookup(ref)
	if err != nil {
		return nil, err
	}
	return NewFolder(c.ID).Log().Open(), nil
}

func (s *Service) foundMCP(ctx context.Context) []harness.MCPServer {
	if s.mcpFinder == nil {
		return nil
	}
	list, err := s.mcpFinder.FoundMCP(ctx)
	if err != nil {
		s.log.Warn("find mcp", "error", err)
		return nil
	}
	return list
}

// row builds the List row of one managed connection with no pass over the
// other connections.
func (s *Service) row(c Connection, workspaceID string) map[string]any {
	var trigs map[string][]cachedTrig
	if s.ws != nil {
		trigs = s.triggerIndex(context.Background()) // the index is cached
	}
	row := s.connectionRow(c, workspaceID, s.eventStats(), trigs[c.Slug])
	row["routing_problems"] = s.routingProblemCounts(workspaceID)[c.Slug]
	fp, _ := row["mcp_fingerprint"].(string)
	delete(row, "mcp_fingerprint")
	if fp != "" {
		for _, srv := range s.foundMCP(context.Background()) {
			if srv.Fingerprint == fp {
				mergeInherited(row, srv)
			}
		}
	}
	return row
}

// Offline is the view of the connections without a Service. The doctor uses
// it. It knows the resolved manifest, the scope, and the workspace layers.
type Offline struct {
	conns     map[string]Connection // by slug
	resolved  map[string]Resolved   // by slug; only the connections that resolve
	overrides map[string]map[string]workspaces.ConnectorOverride
}

// LoadOffline reads every connection folder. overrides are the workspace
// layers (workspace → slug). Each folder that does not load is in the error
// map.
func LoadOffline(overrides map[string]map[string]workspaces.ConnectorOverride) (Offline, map[string]error) {
	conns, errs := readConnections()
	o := Offline{conns: map[string]Connection{}, resolved: map[string]Resolved{}, overrides: overrides}
	for _, c := range conns {
		o.conns[c.Slug] = c
		if r, err := resolveConnection(c, "", nil, diskManifests{}); err == nil {
			o.resolved[c.Slug] = r
		}
	}
	return o, errs
}

// Manifest returns the resolved manifest of a slug. ok is false for an
// unknown slug and for a connection that does not resolve.
func (o Offline) Manifest(slug string) (manifest.Manifest, bool) {
	r, ok := o.resolved[slug]
	return r.Manifest, ok
}

// Resolve returns the resolved connection of a slug, the same as Manifest.
func (o Offline) Resolve(slug string) (Resolved, bool) {
	r, ok := o.resolved[slug]
	return r, ok
}

// HiddenIn returns why the workspace cannot use the slug: ErrNotFound,
// ErrDisabled, or ErrNotInScope. A native name is never ErrNotFound.
func (o Offline) HiddenIn(slug, workspaceID string) error {
	c, ok := o.conns[slug]
	if !ok && !manifest.Reserved(slug) {
		return fmt.Errorf("connector %q not found: %w", slug, ErrNotFound)
	}
	c.Slug = slug
	return c.hiddenIn(workspaceID, o.overrides[workspaceID][slug].Disabled)
}

// sleepCtx waits for d or until ctx is done; it reports whether ctx ended.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		select {
		case <-ctx.Done():
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return true
	case <-t.C:
		return false
	}
}

// readConnections loads every folder under the connections folder whose name
// is a connection id. A native cursor folder is not a connection.
func readConnections() (map[string]Connection, map[string]error) {
	conns := map[string]Connection{}
	errs := map[string]error{}
	ents, err := os.ReadDir(home.ConnectionsDir())
	if err != nil {
		return conns, errs
	}
	for _, e := range ents {
		if !e.IsDir() || !IsConnectionID(e.Name()) {
			continue
		}
		c, err := NewFolder(e.Name()).Load()
		if err != nil {
			errs[e.Name()] = err
			continue
		}
		conns[c.ID] = c
	}
	return conns, errs
}

// patchVersion moves a connection to version through Update, which installs
// the package and sets the digest. The current version, or the package name
// of a link, is no change.
func (s *Service) patchVersion(ctx context.Context, ref, version string) error {
	c, err := s.Lookup(ref)
	if err != nil {
		return err
	}
	switch version {
	case "":
		return &ValidationError{Name: c.Slug, Fields: []FieldError{{Field: "version", Message: "required"}}}
	case c.Version, c.packageVersion():
		return nil
	}
	return s.Update(ctx, c.ID, version)
}

// checkLoaded refuses a write to a connection whose folder does not load, so
// a write cannot replace a file that the user is still editing.
func (s *Service) checkLoaded(id string) error {
	s.mu.Lock()
	err := s.loadErr[id]
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrLoadFailed, id, err)
	}
	return nil
}

// snapshot returns a copy of every connection, sorted by slug.
func (s *Service) snapshot() []Connection {
	s.mu.Lock()
	out := make([]Connection, 0, len(s.conns))
	for _, c := range s.conns {
		out = append(out, c.clone())
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// ofType reports whether another connection than id has the type typ.
func (s *Service) ofType(typ, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		if c.Type == typ && c.ID != id {
			return true
		}
	}
	return false
}

// emitWrite appends a connector.created/updated bus event with the
// capabilities of the resolved manifest.
func (s *Service) emitWrite(ctx context.Context, topic string, r Resolved) {
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: topic, Entity: "connector", EntityID: r.ID, Action: strings.TrimPrefix(topic, "connector."),
		Attrs: map[string]string{"capabilities": strings.Join(r.Manifest.Capabilities(), ","), "slug": r.Slug, "type": r.Type},
	}); err != nil {
		s.log.Warn("bus append", "topic", topic, "error", err)
	}
}

// nextSlug returns the default slug of a new connection of a type: the type,
// then type-2, type-3, and so on. The caller holds writeMu.
func (s *Service) nextSlug(typ string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := 1; ; n++ {
		slug := typ
		if n > 1 {
			slug = typ + "-" + strconv.Itoa(n)
		}
		if _, used := s.slugs[slug]; !used && CheckSlug(slug) == nil {
			return slug
		}
	}
}

// slugFree reports whether no connection other than id has slug.
func (s *Service) slugFree(slug, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	other, used := s.slugs[slug]
	return !used || other == id
}

// apply writes the present fields of p into c.
func (p ConnectionPatch) apply(c *Connection) error {
	bad := func(field string, err error) error {
		return &ValidationError{Name: c.Slug, Fields: []FieldError{{Field: field, Message: err.Error()}}}
	}
	if p.Slug != nil {
		c.Slug = strings.TrimSpace(*p.Slug)
	}
	if p.Login != nil {
		c.Login = strings.TrimSpace(*p.Login)
	}
	if p.Title != nil {
		c.Title = strings.TrimSpace(*p.Title)
	}
	if p.Track != nil {
		c.Track = manifest.Track(*p.Track)
	}
	if p.Inputs != nil {
		c.Inputs = maps.Clone(*p.Inputs)
	}
	if len(p.Patch) > 0 {
		c.Patch = nil
		if !isNull(p.Patch) {
			if err := json.Unmarshal(p.Patch, &c.Patch); err != nil {
				return bad("patch", err)
			}
		}
	}
	if len(p.Manifest) > 0 {
		c.Manifest = nil
		if !isNull(p.Manifest) {
			var m manifest.Manifest
			if err := decodeStrict(p.Manifest, &m); err != nil {
				return bad("manifest", err)
			}
			c.Manifest = &m
		}
	}
	if len(p.Subscriptions) > 0 {
		c.Subscriptions = nil
		if !isNull(p.Subscriptions) {
			if err := json.Unmarshal(p.Subscriptions, &c.Subscriptions); err != nil {
				return bad("subscriptions", err)
			}
		}
		for i := range c.Subscriptions {
			if c.Subscriptions[i].ID == "" {
				c.Subscriptions[i].ID = NewSubscriptionID()
			}
		}
	}
	if len(p.Scope) > 0 {
		sc, err := p.ScopeValue()
		if err != nil {
			return bad("scope", err)
		}
		c.Scope = sc.normal()
	}
	if len(p.Receive) > 0 {
		c.Receive = nil
		if !isNull(p.Receive) {
			var f EventFilter
			if err := decodeStrict(p.Receive, &f); err != nil {
				return bad("receive", err)
			}
			c.Receive = &f
		}
	}
	return p.applyOAuth(c)
}

// ScopeValue decodes the scope field. Null is global. An empty list is an
// error: use global for all workspaces.
func (p ConnectionPatch) ScopeValue() (Scope, error) {
	if isNull(p.Scope) {
		return nil, nil
	}
	var sc Scope
	if err := json.Unmarshal(p.Scope, &sc); err != nil {
		return nil, err
	}
	if len(sc) == 0 {
		return nil, errors.New("list at least one workspace, or use global")
	}
	return sc, nil
}

// applyOAuth replaces or removes the OAuth settings.
func (p ConnectionPatch) applyOAuth(c *Connection) error {
	if len(p.OAuth) == 0 {
		return nil
	}
	c.OAuth = nil
	if isNull(p.OAuth) {
		return nil
	}
	var o OAuthSettings
	if err := decodeStrict(p.OAuth, &o); err != nil {
		return &ValidationError{Name: c.Slug, Fields: []FieldError{{Field: "oauth", Message: err.Error()}}}
	}
	if err := o.Validate(); err != nil {
		return err
	}
	c.OAuth = &o
	return nil
}

func isNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

// assignLogin gives a new connection its own login when another connection
// of the same type, or of the same online server, already uses the login
// of this machine.
func (s *Service) assignLogin(c *Connection) {
	if c.Login != "" {
		return
	}
	var url string
	if r, err := resolveConnection(*c, "", nil, s.manifests); err == nil {
		url = mcpURLOf(r.Manifest)
	}
	var key string
	if url != "" {
		key, _ = mcpauth.KeyFor(url) //nolint:errcheck // a bad address has no canonical key
	}
	for _, other := range s.snapshot() {
		if other.ID == c.ID || other.OwnLogin() {
			continue
		}
		if other.Type == c.Type {
			c.Login = LoginOwn
			return
		}
		if key == "" {
			continue
		}
		r, err := s.Resolve(other.ID, "")
		if err != nil || mcpURLOf(r.Manifest) == "" {
			continue
		}
		if otherKey, err := mcpauth.KeyFor(mcpURLOf(r.Manifest)); err == nil && otherKey == key {
			c.Login = LoginOwn
			return
		}
	}
}

// commit validates c, moves its literal secret inputs to the folder, saves
// the record, emits, and reconciles. With keep set, the inputs were
// replaced: an owned secret that is not in keep and not written again is
// deleted. The caller holds writeMu.
func (s *Service) commit(ctx context.Context, c Connection, old *Connection, keep map[string]bool) error {
	if err := c.Validate(); err != nil {
		return err
	}
	r, err := resolveConnection(c, "", nil, s.manifests)
	if err != nil {
		return err
	}
	if err := c.checkSubscriptions(r.Manifest); err != nil {
		return err
	}
	if err := c.checkReceive(old, r.Manifest); err != nil {
		return err
	}
	f := NewFolder(c.ID)
	owned := c.takeSecrets(r.Manifest)
	if err := f.Create(); err != nil {
		return err
	}
	if err := f.syncSecrets(owned, c.Inputs, keep); err != nil {
		return err
	}
	if err := f.Save(c); err != nil {
		return err
	}
	s.mu.Lock()
	if old != nil {
		delete(s.slugs, old.Slug)
	}
	s.conns[c.ID] = c
	s.slugs[c.Slug] = c.ID
	delete(s.loadErr, c.ID)
	s.mu.Unlock()
	topic := "connector.updated"
	if old == nil {
		topic = "connector.created"
	}
	s.emitWrite(ctx, topic, r)
	s.syncSkill(ctx, r)
	s.reconcile(ctx)
	if old != nil && !slices.EqualFunc(old.Subscriptions, c.Subscriptions, func(a, b Subscription) bool {
		return a.ID == b.ID && a.key() == b.key()
	}) {
		s.syncSubscriptionsAsync(c.ID)
	}
	return nil
}

// syncSkill updates the managed skill of the type from the pointer skill of
// the installed program, else from the catalog skill folder.
func (s *Service) syncSkill(ctx context.Context, r Resolved) {
	ptrs, _ := s.setupSkills(ctx, r)
	dir := r.SkillDir()
	root := filepath.Clean(dir) == filepath.Clean(r.Dir)
	if p := ptrs[r.cliProgram()]; p != "" {
		dir, root = p, true
	}
	if s.sk == nil || dir == "" {
		return
	}
	if _, err := s.sk.SyncConnectorSkill(ctx, r.Type, dir, r.Type, root); err != nil {
		s.log.Warn("connector skill", "connector", r.Slug, "error", err)
	}
}

// setupSkills asks the installed CLI for its pointer skills.
func (s *Service) setupSkills(ctx context.Context, r Resolved) (map[string]string, error) {
	prog := r.cliProgram()
	bin := r.BinDir()
	if prog == "" || bin == "" || r.Manifest.Actions == nil || r.Manifest.Actions.CLI == nil {
		return nil, nil
	}
	if st, err := os.Stat(bin); err != nil || !st.IsDir() {
		return nil, nil
	}
	cache := r.CacheDir()
	if err := os.MkdirAll(cache, 0o700); err != nil {
		s.log.Warn("connector skill", "connector", r.Slug, "error", err)
		return nil, nil
	}
	tmp := filepath.Join(cache, "skills.tmp")
	_ = os.RemoveAll(tmp)
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, filepath.Join(bin, prog), "skills", "--setup", tmp)
	cmd.Env = append(protocol.BaseEnv(os.Environ()),
		"TREBI_STATE_DIR="+r.StateDir(), "TREBI_CACHE_DIR="+r.CacheDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(tmp)
		s.log.Warn("connector skill", "connector", r.Slug, "error", err, "output", strings.TrimSpace(string(out)))
		return nil, nil
	}
	dirs := skillDirs(tmp)
	if len(dirs) == 0 {
		_ = os.RemoveAll(tmp)
		return nil, nil
	}
	dst := filepath.Join(cache, "skills")
	_ = os.RemoveAll(dst)
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		s.log.Warn("connector skill", "connector", r.Slug, "error", err)
		return nil, nil
	}
	outMap := map[string]string{}
	for name, dir := range dirs {
		rel, _ := filepath.Rel(tmp, dir)
		outMap[name] = filepath.Join(dst, rel)
	}
	return outMap, nil
}

// forgetLocked drops the per-connection error and update state of a deleted
// connection. The caller holds s.mu.
func (s *Service) forgetLocked(id string) {
	delete(s.loadErr, id)
	delete(s.updates, id)
	delete(s.pkgErr, id)
	delete(s.srcErr, id)
	delete(s.keyChecks, id)
}

// removeBroken deletes the folder of a connection that does not load. The
// caller holds writeMu.
func (s *Service) removeBroken(ctx context.Context, id string) error {
	if err := NewFolder(id).Remove(); err != nil {
		return fmt.Errorf("remove connection folder: %w", err)
	}
	s.mu.Lock()
	s.forgetLocked(id)
	s.mu.Unlock()
	s.dropStats(ctx, id)
	if _, err := s.st.Append(ctx, store.BusEvent{
		Topic: "connector.deleted", Entity: "connector", EntityID: id, Action: "deleted",
	}); err != nil {
		s.log.Warn("bus append", "topic", "connector.deleted", "error", err)
	}
	return nil
}

// deleteContributedSkills removes the skills of a type. A failure is logged
// and does not undo the delete.
func (s *Service) deleteContributedSkills(ctx context.Context, typ string) {
	if s.sk == nil {
		return
	}
	removed, err := s.sk.RemoveConnectorSkills(ctx, typ)
	if err != nil {
		s.log.Warn("delete contributed skills", "connector", typ, "error", err)
		return
	}
	if len(removed) > 0 {
		s.log.Info("connector skills removed", "connector", typ, "skills", strings.Join(removed, ","))
	}
}

// eventStats is the lifetime event count of one connection, and its
// counts by type in the last hour.
type eventStats struct {
	total       int64
	first, last string
	types       map[string]typeCount
}

// eventStats reads the lifetime stats of each connection in one query.
func (s *Service) eventStats() map[string]eventStats {
	out := map[string]eventStats{}
	if s.st == nil {
		return out
	}
	rows, err := s.st.DB().Query(`SELECT instance, events_total, COALESCE(first_event_at,''), COALESCE(last_event_at,'') FROM connection_stats`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st eventStats
		if rows.Scan(&id, &st.total, &st.first, &st.last) == nil {
			out[id] = st
		}
	}
	for id, types := range s.typeCounts(s.now()) {
		st := out[id]
		st.types = types
		out[id] = st
	}
	return out
}

// dropStats removes the lifetime stats and the type counts of a deleted
// connection.
func (s *Service) dropStats(ctx context.Context, id string) {
	if s.st == nil {
		return
	}
	if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM connection_stats WHERE instance=?`, id); err != nil {
		s.log.Warn("drop connection stats", "connector", id, "error", err)
	}
	if _, err := s.st.DB().ExecContext(ctx, `DELETE FROM connection_event_counts WHERE instance=?`, id); err != nil {
		s.log.Warn("drop connection event counts", "connector", id, "error", err)
	}
}

// connectionRow builds the wire row of one connection. The live fields of
// its process are at the top of the row.
func (s *Service) connectionRow(c Connection, workspaceID string, stats map[string]eventStats, trigs []cachedTrig) map[string]any {
	inputs := MaskInputs(c.Inputs)
	for _, name := range NewFolder(c.ID).Secrets() {
		if _, ok := inputs[name]; !ok {
			inputs[name] = maskValue
		}
	}
	row := map[string]any{
		"id":           c.ID,
		"type":         c.Type,
		"slug":         c.Slug,
		"title":        c.Title,
		"provenance":   "managed",
		"managed":      true,
		"from":         c.From,
		"track":        string(c.track()),
		"inputs":       inputs,
		"capabilities": []string{},
		"update":       nil,
		"folder":       NewFolder(c.ID).Dir(),
	}
	row["subscriptions"] = []Subscription{}
	if len(c.Subscriptions) > 0 {
		row["subscriptions"] = c.Subscriptions
	}
	if c.Version != "" {
		row["version"] = c.Version
	}
	if c.Digest != "" {
		row["digest"] = c.Digest
	}
	if err := s.loadErrOf(c.ID); err != nil {
		row["load_error"] = err.Error()
	}
	if u := s.availableUpdate(c.ID); u.Version != "" {
		row["update"] = u
	}
	if c.Source != nil {
		row["source"] = map[string]any{"repo": c.Source.Repo, "path": c.Source.Path, "ref": c.Source.Ref, "commit": c.Source.Commit, "url": c.Source.URL()}
	}
	row["scope"] = c.Scope.Wire()
	if c.OAuth != nil {
		row["oauth"] = c.OAuth
	}
	r, err := s.Resolve(c.ID, s.fillWorkspace(row, c, workspaceID))
	if err != nil {
		row["resolve_error"] = err.Error()
		return row
	}
	env, missing := s.peekEnv(r)
	if len(missing) > 0 {
		row["resolve_error"] = "missing secrets: " + strings.Join(missing, ", ")
	}
	m := r.Manifest
	row["title"] = r.Title
	row["description"] = m.Description
	row["icon"] = m.Icon
	row["version"] = r.Version
	row["track"] = string(r.Track)
	row["publisher"] = m.Publisher
	if c.From == FromGitHub {
		row["publisher"] = PublisherUnverified // Trebi did not review a link
	}
	row["warning"] = m.Warning
	row["manifest"] = m
	row["capabilities"] = m.Capabilities()
	s.fillActions(row, r, env, missing)
	s.fillLive(row, c.ID, m, r.SpeaksAsBot(), stats[c.ID])
	fillReceive(row, c, m, stats[c.ID].types, trigs)
	row["login"] = s.loginRow(r, env, row["auth"])
	return row
}

// loadErrOf returns the load error of one folder, or nil.
func (s *Service) loadErrOf(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr[id]
}

// fillWorkspace adds the workspace fields to a row. It returns the
// workspace whose layer applies, or "" when the connection is off or out of
// scope there.
func (s *Service) fillWorkspace(row map[string]any, c Connection, workspaceID string) string {
	if workspaceID == "" {
		return ""
	}
	row["workspace"] = workspaceID
	row["in_scope"] = c.Scope.Includes(workspaceID)
	switch err := s.hiddenIn(workspaceID, c.Slug); {
	case errors.Is(err, ErrDisabled):
		row["disabled"] = true
		return ""
	case errors.Is(err, ErrNotInScope):
		return ""
	}
	return workspaceID
}

// fillActions adds the actions block and the MCP fingerprint to a row.
func (s *Service) fillActions(row map[string]any, r Resolved, env map[string]string, missing []string) {
	if r.Manifest.Actions == nil {
		return
	}
	row["actions"] = actionsRow(r)
	peek := func(in map[string]string) (map[string]string, []string, error) {
		out, miss := s.peekRefs(in)
		return out, miss, nil
	}
	if srv, _, err := s.mcpServerWith(r, env, missing, peek); err == nil && srv != nil {
		transport := "stdio"
		if srv.URL != "" {
			transport = "http"
		}
		row["mcp_fingerprint"] = harness.MCPFingerprint(transport, srv.Command, srv.Args, srv.URL)
	}
}

// actionsRow renders the actions block: the CLI commands with the missing
// ones, and the MCP server with masked values.
func actionsRow(r Resolved) map[string]any {
	a := r.Manifest.Actions
	row := map[string]any{"mcp": nil, "cli": nil}
	if a.MCP != nil {
		row["mcp"] = map[string]any{
			"registry": a.MCP.Registry, "name": a.MCP.Name, "version": a.MCP.Version,
			"command": a.MCP.Command, "args": orEmptySlice(a.MCP.Args),
			"env": MaskInputs(a.MCP.Env), "url": a.MCP.URL, "headers": MaskInputs(a.MCP.Headers),
		}
	}
	if a.CLI != nil {
		path := r.PathEnv(os.Getenv("PATH"))
		missing := []string{}
		for _, cmd := range a.CLI.Commands {
			if lookPath(cmd, path) == "" {
				missing = append(missing, cmd)
			}
		}
		row["cli"] = map[string]any{
			"commands": orEmptySlice(a.CLI.Commands),
			"skill":    r.Type,
			"missing":  missing,
		}
	}
	return row
}

// lookPath finds cmd on the given PATH, or returns "".
func lookPath(cmd, path string) string {
	if strings.Contains(cmd, "/") {
		if _, err := os.Stat(cmd); err == nil {
			return cmd
		}
		return ""
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, cmd)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	if p, err := exec.LookPath(cmd); err == nil && path == "" {
		return p
	}
	return ""
}

// eventsRow renders the events block of the manifest.
func eventsRow(e manifest.Events) map[string]any {
	row := map[string]any{
		"protocol": e.Protocol,
		"command":  e.Command,
		"restart":  e.Restart,
		"types":    orEmptySlice(e.Types),
	}
	if e.Protocol == manifest.ProtocolLines {
		row["format"] = e.Format
		row["id"] = e.ID
		row["ts"] = e.TS
		row["identity"] = e.Identity
		row["room"], row["room_name"], row["thread"] = e.Room, e.RoomName, e.Thread
		row["sender"], row["sender_name"] = e.Sender, e.SenderName
		row["type"], row["text"] = e.Type, e.Text
		if e.Poll > 0 {
			row["poll_ms"] = e.Poll.Std().Milliseconds()
		}
		if e.Catchup != nil {
			row["catchup"] = map[string]any{
				"command":    e.Catchup.Command,
				"max_events": e.Catchup.MaxEvents,
				"timeout_ms": e.Catchup.Timeout.Std().Milliseconds(),
			}
		}
	}
	return row
}

// unionInherited appends discovered MCP servers and folds the metadata of a
// connection that already declares the same server.
func (s *Service) unionInherited(out []map[string]any, fpIndex map[string]int) []map[string]any {
	discovered := s.foundMCP(context.Background())
	usedNames := map[string]int{}
	for _, row := range out {
		usedNames[fmt.Sprint(row["slug"])]++
	}
	for _, srv := range discovered {
		usedNames[srv.Name]++
	}
	for _, srv := range discovered {
		if i, ok := fpIndex[srv.Fingerprint]; ok && srv.Fingerprint != "" {
			mergeInherited(out[i], srv)
			continue
		}
		id := "inherited:" + srv.Name
		if usedNames[srv.Name] > 1 {
			id = "inherited:" + srv.Name + "-" + harness.MCPFingerprintID(srv.Fingerprint)
		}
		row := map[string]any{
			"id": id, "type": "", "slug": srv.Name, "title": srv.Name, "provenance": "inherited", "managed": false,
			"capabilities": []string{"actions"},
			"actions": map[string]any{"mcp": map[string]any{
				"command": srv.Command, "args": []string{},
				"url": srv.URL, "transport": srv.Transport,
				"env": map[string]string{}, "headers": map[string]string{},
			}, "cli": nil},
			"transport": srv.Transport, "harnesses": srv.Harnesses,
			"injected": srv.Injected, "origins": srv.Origins,
		}
		out = append(out, row)
	}
	return out
}

// mergeInherited folds the metadata of a discovered MCP server into the row
// of the connection that declares it.
func mergeInherited(row map[string]any, srv harness.MCPServer) {
	row["origins"] = srv.Origins
	row["harnesses"] = srv.Harnesses
	row["injected"] = srv.Injected
	row["transport"] = srv.Transport
}

func inheritedOriginPath(row map[string]any) string {
	switch origins := row["origins"].(type) {
	case []harness.MCPOrigin:
		if len(origins) > 0 {
			return origins[0].Path
		}
	case []any:
		if len(origins) > 0 {
			if m, ok := origins[0].(map[string]any); ok {
				return fmt.Sprint(m["path"])
			}
		}
	}
	return ""
}

// rewritePaths rewrites every path field of c that starts with old.
func (c *Connection) rewritePaths(old, new string) bool {
	changed := false
	rewrite := func(p *string) {
		if next, ok := workspaces.RewritePathPrefix(*p, old, new); ok {
			*p = next
			changed = true
		}
	}
	if path := c.FilePath(); path != "" {
		if next, ok := workspaces.RewritePathPrefix(path, old, new); ok {
			c.From = fromFile + next
			changed = true
		}
	}
	for k, v := range c.Inputs {
		rewrite(&v)
		c.Inputs[k] = v
	}
	if m := c.Manifest; m != nil {
		if m.Events != nil {
			rewrite(&m.Events.Command)
			if m.Events.Catchup != nil {
				rewrite(&m.Events.Catchup.Command)
			}
		}
		if m.Actions != nil && m.Actions.MCP != nil {
			rewrite(&m.Actions.MCP.Command)
			for i := range m.Actions.MCP.Args {
				rewrite(&m.Actions.MCP.Args[i])
			}
		}
	}
	return changed
}

// cursorFolder returns the folder that holds the cursor of ref. A native
// connector keeps its cursor in a folder named after it.
func (s *Service) cursorFolder(ref string) (Folder, error) {
	if manifest.Reserved(ref) {
		return Folder{dir: home.ConnectionDir(ref)}, nil
	}
	c, err := s.Lookup(ref)
	if err != nil {
		return Folder{}, err
	}
	return NewFolder(c.ID), nil
}

// appendLog appends one line to the stream log of a connection.
func (s *Service) appendLog(id, stream, line string) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	_ = NewFolder(id).Log().Append(s.now(), stream, line) //nolint:errcheck // a lost log line is not an error
}

// decodeStrict decodes JSON and rejects unknown fields.
func decodeStrict(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// orEmptySlice returns a copy of in, or an empty slice for nil, so JSON
// shows [] and not null.
func orEmptySlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return slices.Clone(in)
}

// keepSecrets drops each input that comes back as the mask and has an owned
// secret, and returns those names. It puts back the stored value of each
// other masked input.
func (c *Connection) keepSecrets(old Connection) (map[string]bool, error) {
	keep := map[string]bool{}
	owned := NewFolder(c.ID).Secrets()
	for k, v := range c.Inputs {
		if v == maskValue && slices.Contains(owned, k) {
			delete(c.Inputs, k)
			keep[k] = true
		}
	}
	return keep, keepMasked(c.Slug, c.Inputs, old.Inputs)
}

// rewriteSlug rewrites the config files when the slug changes. It returns
// nil when the slug stays.
func (s *Service) rewriteSlug(ctx context.Context, old, c Connection) (*slugRewrite, error) {
	if c.Slug == old.Slug {
		return nil, nil
	}
	if err := CheckSlug(c.Slug); err != nil {
		return nil, &ValidationError{Name: old.Slug, Fields: []FieldError{{Field: "slug", Message: err.Error()}}}
	}
	if !s.slugFree(c.Slug, c.ID) {
		return nil, fmt.Errorf("%w: slug %q", ErrExists, c.Slug)
	}
	rw := &slugRewrite{old: old.Slug, new: c.Slug}
	if err := rw.apply(s.slugFiles(ctx)); err != nil {
		rw.rollback()
		return nil, err
	}
	if err := rw.renameRoutes(s.workspacePaths(ctx)); err != nil {
		rw.rollback()
		return nil, err
	}
	return rw, nil
}

// takeSecrets moves each literal value of a secret input out of the inputs
// and returns them.
func (c *Connection) takeSecrets(m manifest.Manifest) map[string]string {
	owned := map[string]string{}
	if m.Setup == nil {
		return owned
	}
	for _, in := range m.Setup.Inputs {
		v, ok := c.Inputs[in.Name]
		if !in.Secret || !ok || v == "" || strings.HasPrefix(v, "secret:") {
			continue
		}
		owned[in.Name] = v
		delete(c.Inputs, in.Name)
	}
	return owned
}

// fillLive adds the events, channel, and auth fields of a connection row:
// the live session when the process runs, else the manifest.
func (s *Service) fillLive(row map[string]any, id string, m manifest.Manifest, speaksBot bool, stats eventStats) {
	p := s.procByName(id)
	if m.Events != nil {
		row["events"] = eventsRow(*m.Events)
		pos, _ := NewFolder(id).Cursor()
		row["status"] = statusStopped
		row["restarts"] = 0
		row["last_err"] = ""
		row["last_event_id"] = pos.LastEventID
		row["last_event_at"] = stats.last
		row["first_event_at"] = stats.first
		row["counters"] = map[string]any{"events": int64(0), "duplicates": int64(0), "parse_errors": int64(0)}
		if p != nil {
			snap := p.snapshot()
			if snap.running() {
				snap.rssBytes = s.rss.read(snap.pid)
			}
			snap.fill(row)
		}
		// events counts since process start; events_total survives restarts.
		row["counters"].(map[string]any)["events_total"] = stats.total
	}
	if m.Channel != nil {
		speaksAs := manifest.SpeaksYou
		if speaksBot {
			speaksAs = manifest.SpeaksBot
		}
		row["channel"] = map[string]any{
			"features":  orEmptySlice(m.Channel.Features),
			"limits":    m.Channel.Limits,
			"modes":     m.Modes(),
			"speaks_as": speaksAs,
			"words": map[string]string{
				"room":   m.Channel.Words.RoomWord(),
				"parent": m.Channel.Words.ParentWord(),
			},
		}
	}
	if p != nil {
		snap := p.snapshot()
		row["auth"] = snap.authRow()
		row["links"] = orEmptySlice(snap.auth.Links)
		row["features"] = orEmptySlice(snap.features())
		row["limits"] = snap.limits(m)
	} else {
		row["links"] = []any{}
		row["features"] = orEmptySlice(m.Features())
		if m.Channel != nil {
			row["limits"] = m.Channel.Limits
		}
	}
}
