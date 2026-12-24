package runitems

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// SkillSource keeps the skills of Trebi. *skills.Service implements it.
type SkillSource interface {
	List(ctx context.Context, o skills.ListOpts) ([]skills.Skill, error)
	Create(ctx context.Context, o skills.CreateOpts) (*skills.Skill, error)
	Delete(ctx context.Context, r skills.Ref) error
}

// LoginSource holds the logins of the remote servers. *connectors.Service
// implements it.
type LoginSource interface {
	OAuthClient() *mcpauth.Client
	BeginToolLogin(ctx context.Context, tool, url string) (connectors.LoginStart, error)
	TypeTitle(typ string) string
}

// AlertSink raises and closes inbox items. *alerts.Service implements it.
type AlertSink interface {
	Raise(ctx context.Context, o alerts.RaiseOpts) (string, error)
	ResolveSubject(ctx context.Context, subject, how string) error
}

// Options are the parts that the service reads. Alerts can be nil.
type Options struct {
	Store  *store.Store
	Config func() *config.Config
	Skills SkillSource
	Bed    BedSource
	Logins LoginSource
	Alerts AlertSink
}

// Service owns the choices and the items of Trebi, and reads this machine.
type Service struct {
	o       Options
	home    string // of the user
	st      *store.Store
	log     *slog.Logger
	machine *machine
	checks  chan struct{}
	adds    sync.Mutex      // one download of a skill at a time
	mu      sync.Mutex      // guards a read of the choices with its write
	last    string          // hash of the items of the last check
	asked   map[string]bool // addresses that a check was asked for
}

// New builds the service.
func New(o Options) *Service {
	log := slog.Default().With("source", "runitems")
	user := harness.UserHome()
	return &Service{o: o, home: user, st: o.Store, log: log, machine: newMachine(user, o.Bed, log), checks: make(chan struct{}, 1), asked: map[string]bool{}}
}

// own is an item that Trebi holds.
type own struct {
	source    string
	locked    bool
	removable bool
	text      string // the description of a skill, or the text of a section
	dir       string // the folder of a skill
	mcp       agentwire.MCPServer
}

// entry is one item with its choice.
type entry struct {
	kind   Kind
	name   string
	own    *own
	found  *found
	choice choice
	seen   seen
}

func (e *entry) key() itemKey { return itemKey{e.kind, e.name} }

func (e *entry) id() string { return e.key().id() }

func (e *entry) kept() bool { return e.own == nil && e.found.kept }

func (e *entry) locked() bool { return e.own != nil && e.own.locked }

// runsFor tells that the runs of a harness get the item by its choice.
func (e *entry) runsFor(harness string) bool {
	if e.locked() {
		return true
	}
	if on, ok := e.choice.except[harness]; ok {
		return on
	}
	return e.choice.all
}

// server gives the server that the first harness in order uses.
func (e *entry) server(order ...string) server {
	if e.own != nil {
		return serverOf(e.own.mcp)
	}
	return e.found.pick(order...).server
}

// servers gives each different address of the item: the one of the default
// harness, then the ones of the other harnesses.
func (e *entry) servers(v *view) []server {
	out := []server{e.server(v.def())}
	for _, h := range v.harnesses {
		srv := e.server(h.Base, v.def())
		if !slices.ContainsFunc(out, func(o server) bool { return o.url == srv.url }) {
			out = append(out, srv)
		}
	}
	return out
}

// bodyHash is the hash that finds an item after a new name or address.
func (e *entry) bodyHash(order ...string) string {
	switch {
	case e.kind == KindMCP:
		if url := e.server(order...).url; url != "" {
			return hashOf(url)
		}
	case e.kind == KindInstruction && e.own != nil:
		return hashOf(e.own.text)
	case e.kind == KindInstruction:
		return e.found.pick(order...).section.BodyHash
	}
	return ""
}

// view is one consistent read of all items.
type view struct {
	cfg       *config.Config
	harnesses []Harness
	entries   []*entry
	errs      []ScanError
	state     map[string]string
}

// def is the base of the default harness.
func (v *view) def() string {
	return v.cfg.HarnessBase(defaultHarness(v.cfg))
}

func (v *view) find(id string) (*entry, error) {
	for _, e := range v.entries {
		if e.id() == id {
			return e, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
}

func (v *view) named(kind Kind, name string) *entry {
	for _, e := range v.entries {
		if e.kind == kind && e.name == name {
			return e
		}
	}
	return nil
}

func defaultHarness(cfg *config.Config) string {
	if f := strings.Fields(cfg.Defaults.Command); len(f) > 0 {
		return f[0]
	}
	return "claude"
}

// List gives all items. refresh reads each file again.
func (s *Service) List(ctx context.Context, refresh bool) (List, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, refresh)
	if err != nil {
		return List{}, err
	}
	out := List{Items: []Item{}, Harnesses: v.harnesses, Reviewed: v.state[stateReviewed] != "", Errors: v.errs}
	for _, e := range v.entries {
		out.Items = append(out.Items, s.item(v, e))
	}
	out.Attention = s.attention(v)
	s.settleAlerts(ctx, v) // a login ends outside this service
	return out, nil
}

// Get gives one item with its text and its places.
func (s *Service) Get(ctx context.Context, id string) (Detail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return Detail{}, err
	}
	e, err := v.find(id)
	if err != nil {
		return Detail{}, err
	}
	return s.detail(v, e), nil
}

// MachineSkills lists the skills in the skill folders of the harnesses.
func (s *Service) MachineSkills(ctx context.Context) []harness.MachineSkill {
	var out []harness.MachineSkill
	items, _ := s.machine.read(ctx, false) // List shows the errors
	for i := range items {
		if f := &items[i]; f.kind == KindSkill && !f.kept {
			out = append(out, harness.MachineSkill{Name: f.name, Dir: f.places[0].dir, Origins: f.origins()})
		}
	}
	return out
}

// MachineServers lists the MCP servers in the config files of the harnesses.
func (s *Service) MachineServers(ctx context.Context) []harness.MCPServer {
	var out []harness.MCPServer
	items, _ := s.machine.read(ctx, false) // List shows the errors
	for i := range items {
		f := &items[i]
		if f.kind != KindMCP {
			continue
		}
		sv := f.places[0].server
		m := harness.MCPServer{Name: f.name, Transport: "stdio", Command: sv.address, FingerprintID: sv.id, Origins: f.origins(), Harnesses: f.harnesses()}
		if sv.remote {
			m.Transport, m.Command, m.URL = "http", "", sv.address
		}
		out = append(out, m)
	}
	return out
}

// load reads this machine, the items of Trebi, and the choices. The caller
// holds s.mu.
func (s *Service) load(ctx context.Context, force bool) (*view, error) {
	v := &view{cfg: s.o.Config()}
	v.harnesses = s.harnesses(v.cfg)
	mine, err := s.trebiItems(ctx)
	if err != nil {
		return nil, err
	}
	v.entries = mine
	items, errs := s.machine.read(ctx, force)
	v.errs = errs
	for i := range items {
		f := &items[i]
		if e := v.named(f.kind, f.name); e != nil {
			e.found = f
			continue
		}
		v.entries = append(v.entries, &entry{kind: f.kind, name: f.name, found: f})
	}
	return v, s.settle(ctx, v)
}

// trebiItems lists the global skills of Trebi, then the added servers and
// sections.
func (s *Service) trebiItems(ctx context.Context) ([]*entry, error) {
	list, err := s.o.Skills.List(ctx, skills.ListOpts{Scope: skills.ScopeGlobal})
	if err != nil {
		return nil, fmt.Errorf("list the skills: %w", err)
	}
	var out []*entry
	for _, sk := range list {
		o := &own{source: "Added for runs", removable: true, text: sk.Description, dir: sk.Path}
		switch sk.Provenance {
		case skills.ProvenanceInherited, skills.ProvenanceToolbed:
			continue
		case skills.ProvenanceBuiltin:
			o.source, o.locked, o.removable = "Built in", true, false
		case skills.ProvenanceConnector:
			o.source, o.removable = s.o.Logins.TypeTitle(sk.FromConnector)+" connector", false
		}
		if sk.CreatedBy != nil && sk.CreatedBy.ActorKind != "user" && o.removable {
			o.source = sourceOf(noteAssistant)
		}
		if sk.Status == skills.StatusActive {
			out = append(out, &entry{kind: KindSkill, name: sk.Name, own: o})
		}
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT kind, name, body, note FROM run_item_own ORDER BY kind, created_at, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e := &entry{own: &own{removable: true}}
		var body, note string
		if err := rows.Scan(&e.kind, &e.name, &body, &note); err != nil {
			return nil, err
		}
		e.own.source = sourceOf(note)
		if e.kind == KindInstruction {
			e.own.text = body
		} else if err := json.Unmarshal([]byte(body), &e.own.mcp); err != nil {
			s.log.Warn("an added server is not readable", "name", e.name) // the other items still work
			continue
		}
		e.own.mcp.Name = e.name
		out = append(out, e)
	}
	return out, rows.Err()
}

// harnesses lists the turned-on harnesses, the default first.
func (s *Service) harnesses(cfg *config.Config) []Harness {
	out := []Harness{}
	for _, info := range harness.List(cfg, nil) {
		if !info.Enabled {
			continue
		}
		h := Harness{Name: info.Name, Label: info.Label, Base: cfg.HarnessBase(info.Name), LoadsItself: []Kind{}}
		held := agentwire.OwnSetupSupport(agentwire.Harness(h.Base))
		for _, k := range []struct {
			kind Kind
			held bool
		}{{KindSkill, held.Skills}, {KindMCP, held.MCP}, {KindInstruction, held.Instructions}} {
			if !k.held {
				h.LoadsItself = append(h.LoadsItself, k.kind)
			}
		}
		h.Default = h.Name == defaultHarness(cfg)
		h.InstructionsPath, h.Instructions = s.machine.instructionFile(h.Base)
		if h.Default {
			out = slices.Insert(out, 0, h)
			continue
		}
		out = append(out, h)
	}
	return out
}

func (s *Service) detail(v *view, e *entry) Detail {
	d := Detail{Item: s.item(v, e), Variants: []Variant{}}
	if e.own != nil {
		d.Path = e.own.dir
		if e.kind == KindInstruction {
			d.Text = e.own.text
		}
	} else {
		p := e.found.pick(v.def())
		d.Path, d.Text = p.path, p.section.Text
	}
	if e.kind == KindInstruction {
		d.Hash = hashOf(d.Text)
	}
	if e.found == nil {
		return d
	}
	at := map[string]int{}
	for _, p := range e.found.places {
		i, ok := at[p.hash]
		if !ok {
			i = len(d.Variants)
			at[p.hash] = i
			d.Variants = append(d.Variants, Variant{Path: p.path, Text: p.section.Text, Address: p.server.address})
		}
		d.Variants[i].Harnesses = append(d.Variants[i].Harnesses, p.harnesses...)
	}
	if len(d.Variants) == 1 {
		d.Variants = []Variant{}
	}
	return d
}

func (s *Service) item(v *view, e *entry) Item {
	it := Item{
		ID: e.id(), Kind: e.kind, Name: e.name, Origin: OriginMachine, FoundIn: []string{},
		On: e.choice.all || e.locked(), Exceptions: map[string]bool{},
		Locked: e.locked(), Kept: e.kept(), New: e.own == nil && v.isNew(e),
	}
	maps.Copy(it.Exceptions, e.choice.except)
	if e.found != nil {
		it.FoundIn = e.found.harnesses()
	}
	text, lines, whole := "", 0, false
	if e.own != nil {
		it.Origin, it.Source = OriginTrebi, e.own.source
		it.Removable, it.Editable = e.own.removable, e.kind == KindInstruction
		text, lines = e.own.text, strings.Count(e.own.text, "\n")+1
	} else {
		p := e.found.pick(v.def())
		text = p.text
		if e.kind == KindInstruction {
			text, lines, whole = p.section.Text, p.section.Lines, p.section.Whole
		}
		if it.Kept {
			it.Source = "Toolbed, not in a harness"
		}
	}
	login := LoginNone
	switch e.kind {
	case KindSkill:
		it.Description = text
	case KindInstruction:
		it.Description, _, _ = strings.Cut(strings.TrimPrefix(text, "- "), "\n")
		it.Instruction = &ItemInstruction{Lines: lines, Whole: whole}
	case KindMCP:
		srv := e.server(v.def())
		login = s.login(v, srv)
		if s.waits(v, e) && !login.waits() {
			login = LoginOut // another harness has another address
		}
		it.MCP = &ItemMCP{Transport: "stdio", Address: srv.address, HasKey: srv.hasKey, Login: login}
		if srv.remote {
			it.MCP.Transport = "http"
		}
	}
	it.OnHarnesses = s.onHarnesses(v, e)
	it.RunsOn = v.runsOn(e, login.waits() && len(it.OnHarnesses) == 0)
	return it
}

// onHarnesses lists the harnesses whose runs get the item now.
func (s *Service) onHarnesses(v *view, e *entry) []string {
	out := []string{}
	for _, h := range v.harnesses {
		if e.runsFor(h.Name) && (e.kind != KindMCP || !s.login(v, e.server(h.Base, v.def())).waits()) {
			out = append(out, h.Name)
		}
	}
	return out
}

// runsOn tells in words which runs get the item. waits tells that none gets
// it before a login.
func (v *view) runsOn(e *entry, waits bool) string {
	if e.locked() {
		return "Always on"
	}
	var yes, no []string
	for _, h := range v.harnesses {
		if e.runsFor(h.Name) {
			yes = append(yes, h.Label)
		} else {
			no = append(no, h.Label)
		}
	}
	switch {
	case len(yes) == 0:
		return "Off"
	case waits:
		return "After you log in"
	case len(no) == 0:
		return "All harnesses"
	case len(no) == 1:
		return "All but " + no[0]
	case len(yes) == 1:
		return "Only " + yes[0]
	}
	return fmt.Sprintf("%d of %d harnesses", len(yes), len(v.harnesses))
}

// waits tells that the runs of a harness get the server only after a login.
func (s *Service) waits(v *view, e *entry) bool {
	return e.kind == KindMCP && slices.ContainsFunc(v.harnesses, func(h Harness) bool {
		return e.runsFor(h.Name) && s.login(v, e.server(h.Base, v.def())).waits()
	})
}

func (s *Service) attention(v *view) Attention {
	a := Attention{}
	for _, e := range v.entries {
		if e.own != nil {
			continue
		}
		a.Review = a.Review || v.state[stateReviewed] == ""
		if v.isNew(e) {
			a.New++
		}
	}
	for _, e := range v.entries {
		if s.waits(v, e) {
			a.Logins++
		}
	}
	return a
}

// login gives the login state of a server. Only a remote server with no key
// can need a login.
func (s *Service) login(v *view, srv server) Login {
	client := s.o.Logins.OAuthClient()
	if srv.url == "" || client == nil {
		return LoginNone
	}
	st, err := s.status(srv)
	switch {
	case err != nil:
		s.log.Warn("login of a server", "address", srv.address)
	case st.LoggedIn:
		return LoginIn
	case st.Ended != nil:
		return LoginEnded
	}
	switch v.state[stateNeed+hashOf(srv.url)] {
	case needLogin:
		return LoginOut
	case needNone:
		return LoginNone
	}
	return LoginUnknown
}

func (s *Service) status(srv server) (mcpauth.Status, error) {
	key, err := mcpauth.KeyFor(srv.url)
	if err != nil {
		return mcpauth.Status{}, err
	}
	return s.o.Logins.OAuthClient().Status(key)
}

func (s *Service) emit(ctx context.Context, id string) {
	if _, err := s.st.Append(ctx, store.BusEvent{Topic: "tool.updated", Entity: "tool", EntityID: id, Action: "updated"}); err != nil {
		s.log.Warn("item event", "err", err)
	}
}
