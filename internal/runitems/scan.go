package runitems

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/skills"
)

// BedSource reads the skill folders of the harnesses and gives the addresses
// of the proxy. *toolbed.Service implements it.
type BedSource interface {
	ScanSkills(ctx context.Context) (atb.SkillScan, error)
	Home() string
	// ToolMCPURL is the proxy address of a server, for the runs.
	ToolMCPURL(name string) string
}

// ScanError is a harness file that Trebi cannot read. Message never quotes
// the file.
type ScanError struct {
	Harness string `json:"harness"`
	Kind    Kind   `json:"kind"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

// place is one place of this machine that holds an item. It never holds a
// key: url is empty when the entry has one.
type place struct {
	harnesses []string
	path      string // the harness file, or the skill folder
	dir       string // the folder with the real SKILL.md
	hash      string // two places with one hash hold the same
	text      string // the description of a skill
	section   Section
	server    server
}

// server is what Trebi keeps about an MCP server.
type server struct {
	remote  bool
	hasKey  bool
	address string // for people
	url     string // only with no key
	id      string // a hash of the program or the address
}

func serverOf(m agentwire.MCPServer) server {
	s := server{remote: m.URL != "", hasKey: serverHasKey(m)}
	if !s.remote {
		s.id = harness.MCPFingerprintID(harness.MCPFingerprint("stdio", m.Command, m.Args, ""))
		s.address = SafeCommand(m.Command, m.Args)
		return s
	}
	s.id = harness.MCPFingerprintID(harness.MCPFingerprint("http", "", nil, m.URL))
	s.address = SafeAddress(m.URL)
	if !s.hasKey {
		s.url = m.URL
	}
	return s
}

// found is one item of this machine: one kind and one name.
type found struct {
	kind   Kind
	name   string
	kept   bool
	places []place
}

// pick gives the place that a run of the first harness in order uses.
func (f *found) pick(order ...string) place {
	for _, h := range order {
		for _, p := range f.places {
			if slices.Contains(p.harnesses, fileHarness(h)) {
				return p
			}
		}
	}
	return f.places[0]
}

func (f *found) harnesses() []string {
	out := []string{}
	for _, p := range f.places {
		for _, h := range p.harnesses {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// origins gives the harness files and folders that hold the item.
func (f *found) origins() []harness.Origin {
	var out []harness.Origin
	for _, p := range f.places {
		for _, h := range p.harnesses {
			out = append(out, harness.Origin{Kind: "user", Tool: h, Path: p.path, Key: f.name})
		}
	}
	return out
}

// fileHarness gives the harness whose files base reads.
func fileHarness(base string) string {
	if base == string(agentwire.OpenCode2) {
		return string(agentwire.OpenCode)
	}
	return base
}

// part is the last read of one file, or of all skill folders. A read that
// fails keeps the items of the last good read.
type part struct {
	stamp string
	items []found
	err   *ScanError
}

// machine reads the items of this machine. It reads a file again only after
// a change of its time or size.
type machine struct {
	userHome string
	facts    tbh.Facts
	getenv   func(string) string
	bed      BedSource
	log      *slog.Logger

	mu    sync.Mutex
	parts map[string]*part
}

func newMachine(userHome string, bed BedSource, log *slog.Logger) *machine {
	return &machine{
		userHome: userHome, facts: tbh.NewFacts(userHome, runtime.GOOS, os.Getenv), getenv: os.Getenv,
		bed: bed, log: log, parts: map[string]*part{},
	}
}

// read gives the items by kind and name, in the order of the files.
func (m *machine) read(ctx context.Context, force bool) ([]found, []ScanError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if force {
		for _, p := range m.parts {
			p.stamp = ""
		}
	}
	parts := []*part{m.skills(ctx)}
	for _, id := range m.facts.InstalledIDs() {
		if id != tbh.ClaudeDesktop {
			parts = append(parts, m.servers(string(id)), m.instructions(string(id)))
		}
	}
	items, errs := []found{}, []ScanError{}
	at := map[string]int{}
	for _, p := range parts {
		if p.err != nil {
			errs = append(errs, *p.err)
		}
		for _, f := range p.items {
			key := string(f.kind) + "/" + f.name
			if i, ok := at[key]; ok {
				items[i].places = append(slices.Clone(items[i].places), f.places...)
				continue
			}
			at[key] = len(items)
			items = append(items, f)
		}
	}
	return items, errs
}

func (m *machine) servers(id string) *part {
	f, ok := agentwire.UserMCPFile(agentwire.Harness(id))
	if !ok {
		return &part{}
	}
	paths := []string{agentwire.UserMCPPath(f, m.userHome, runtime.GOOS, m.getenv)}
	if f.Shape == agentwire.MCPShapeOpenCode {
		paths = []string{paths[0] + "c", paths[0]} // OpenCode reads both, and the .jsonc wins
	}
	seen := map[string]bool{"trebi": true}
	return m.file(KindMCP, id, paths, func(path string, data []byte) ([]found, error) {
		list, err := userServers(f, data)
		var out []found
		for _, s := range list {
			if seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			if s.Disabled || s.URL == "" && s.Command == "" {
				continue
			}
			out = append(out, found{kind: KindMCP, name: s.Name, places: []place{{
				harnesses: []string{id}, path: path, hash: hashOf(fmt.Sprint(s)), server: serverOf(s),
			}}})
		}
		return out, err
	})
}

// userServers reads the servers of a harness file. OpenCode accepts comments
// in its file.
func userServers(f agentwire.UserMCP, data []byte) ([]agentwire.MCPServer, error) {
	if f.Shape == agentwire.MCPShapeOpenCode {
		data = agentwire.PlainJSON(data)
	}
	return agentwire.UserMCPServers(f, data)
}

func (m *machine) instructions(id string) *part {
	path, ok := m.facts.InstructionPath(tbh.ID(id))
	if !ok {
		return &part{}
	}
	return m.file(KindInstruction, id, []string{path}, func(path string, data []byte) ([]found, error) {
		var out []found
		for _, s := range Split(data, filepath.Base(path)) {
			out = append(out, found{kind: KindInstruction, name: s.Name, places: []place{{
				harnesses: []string{id}, path: path, hash: s.BodyHash, section: s,
			}}})
		}
		return out, nil
	})
}

// file reads all paths when one of them changed. The error of parse can quote
// the file, so it goes nowhere.
func (m *machine) file(kind Kind, id string, paths []string, parse func(path string, data []byte) ([]found, error)) *part {
	key := string(kind) + "/" + id
	p := m.parts[key]
	if p == nil {
		p = &part{}
		m.parts[key] = p
	}
	changed := ""
	for _, path := range paths {
		changed += stamp(path) + "\n"
	}
	if p.stamp == changed {
		return p
	}
	p.stamp, p.err = changed, nil
	var all []found
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		message := "Trebi cannot open this file."
		if err == nil {
			message = "Trebi cannot read this file. Its format is not correct."
			var items []found
			items, err = parse(path, data)
			all = append(all, items...)
		}
		if err != nil {
			p.err = &ScanError{Harness: id, Kind: kind, Path: path, Message: message}
			m.log.Warn("harness file is not readable", "path", path)
			return p
		}
	}
	p.items = all
	return p
}

// skills reads the skill folders of the harnesses, and the skills that only
// the store of toolbed has.
func (m *machine) skills(ctx context.Context) *part { //nolint:gocyclo // one pass over the folders and the store
	const key = string(KindSkill)
	p := m.parts[key]
	if p == nil {
		p = &part{}
		m.parts[key] = p
	}
	store := atb.NewHome(m.bed.Home()).Skills()
	folders := []string{store}
	for _, f := range m.facts.SkillFolders() {
		folders = append(folders, f.Path)
	}
	changed := stampSkills(folders) + fmt.Sprint(m.facts.InstalledIDs())
	if p.stamp == changed {
		return p
	}
	scan, err := m.bed.ScanSkills(ctx)
	if err != nil {
		m.log.Warn("harness skills", "err", err)
		return p
	}
	p.stamp, p.items = changed, nil
	own := realPath(home.SkillsDir())
	names := map[string]bool{}
	for _, g := range scan.Groups {
		f := found{kind: KindSkill, name: g.Name}
		for _, e := range g.Entries {
			if e.Kind == atb.EntryBroken || e.Kind == atb.EntryNotSkill || e.Kind == atb.EntryVendor {
				continue
			}
			pl, ok := m.skill(e.Path)
			if !ok || inside(own, pl.dir) {
				continue
			}
			pl.hash = cmp.Or(e.Hash, pl.dir)
			for _, h := range e.Harnesses {
				pl.harnesses = append(pl.harnesses, string(h))
			}
			f.places = append(f.places, pl)
		}
		names[g.Name] = true
		if len(f.places) > 0 {
			p.items = append(p.items, f)
		}
	}
	kept, _ := os.ReadDir(store) // no store: toolbed keeps no skill
	for _, e := range kept {
		if pl, ok := m.skill(filepath.Join(store, e.Name())); ok && !names[e.Name()] {
			p.items = append(p.items, found{kind: KindSkill, name: e.Name(), kept: true, places: []place{pl}})
		}
	}
	return p
}

// skill reads the skill folder at path. ok is false with no SKILL.md.
func (m *machine) skill(path string) (place, bool) {
	dir := realPath(harness.ResolveSkillDir(path, m.userHome))
	md := harness.ReadSkillMD(dir, m.userHome)
	if md == nil {
		return place{}, false
	}
	return place{path: path, dir: dir, text: skills.Description(string(md))}, true
}

// stamp changes when the time or the size of a file changes.
func stamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "none"
	}
	return fmt.Sprint(st.ModTime().UnixNano(), st.Size())
}

func stampSkills(folders []string) string {
	var b strings.Builder
	for _, dir := range folders {
		children, _ := os.ReadDir(dir) // a missing folder has no skills
		for _, c := range children {
			p := filepath.Join(dir, c.Name())
			fmt.Fprintln(&b, p, stamp(p), stamp(filepath.Join(p, "SKILL.md")))
		}
	}
	return hashOf(b.String())
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func inside(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// instructionFile gives the global instruction file of a base harness, and
// found, none, or unsupported.
func (m *machine) instructionFile(base string) (path, state string) {
	path, ok := m.facts.InstructionPath(tbh.ID(fileHarness(base)))
	if !ok {
		return "", "unsupported"
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		return path, "none"
	}
	return path, "found"
}
