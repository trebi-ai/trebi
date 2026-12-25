package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

var (
	// ErrNotInstalled is a catalog entry whose version folder is missing.
	ErrNotInstalled = errors.New("connector version is not installed")
	// ErrDisabled is a connector that the workspace turned off.
	ErrDisabled = errors.New("connector is disabled in this workspace")
	// ErrNotInScope is a connector whose scope does not list the workspace.
	ErrNotInScope = errors.New("connector scope does not include this workspace")
)

// Layer names of a resolve error.
const (
	LayerCatalog   = "catalog"
	LayerGlobal    = "global"
	LayerWorkspace = "workspace"
)

// Resolved is one connection resolved for one workspace.
type Resolved struct {
	ID       string
	Type     string
	Slug     string
	Title    string // the display title: the connection title, else the manifest title
	Version  string
	Track    manifest.Track
	From     string
	Manifest manifest.Manifest
	Inputs   map[string]string
	Dir      string            // the package or manifest folder; "" for inline
	Login    string            // "" is the login of this machine; "own" is a separate login
	Webhook  *protocol.Webhook // the hosted hook; nil when the connection has none
}

// OwnLogin reports whether the connection has a separate login.
func (r Resolved) OwnLogin() bool { return r.Login == LoginOwn }

// BinDir is the folder of the installed binary, or "".
func (r Resolved) BinDir() string {
	if r.Dir == "" {
		return ""
	}
	return filepath.Join(r.Dir, "bin")
}

// SpeaksAsBot reports whether the connection speaks as a bot. A connector
// from a link counts as you, whatever its manifest says.
func (r Resolved) SpeaksAsBot() bool {
	return r.From == FromCatalog && r.Manifest.Channel != nil && r.Manifest.Channel.SpeaksAs == manifest.SpeaksBot
}

// Folder is the connection folder.
func (r Resolved) Folder() Folder { return NewFolder(r.ID) }

// StateDir is TREBI_STATE_DIR of the connection.
func (r Resolved) StateDir() string { return r.Folder().StateDir() }

// CacheDir is TREBI_CACHE_DIR of the connection.
func (r Resolved) CacheDir() string { return r.Folder().CacheDir() }

// WorkDir is the working folder of the adapter: the manifest folder of a
// file connection, else the state folder.
func (r Resolved) WorkDir() string {
	if strings.HasPrefix(r.From, fromFile) && r.Dir != "" {
		return r.Dir
	}
	return r.StateDir()
}

// SkillDir is the skill folder of the manifest, or "" when it has none.
func (r Resolved) SkillDir() string {
	if r.Dir == "" {
		return ""
	}
	dir := filepath.Join(r.Dir, r.Manifest.SkillPath())
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err != nil {
		return ""
	}
	return dir
}

// SetupSkillDir is the pointer skill folder of the installed program, or ""
// when the program gave none.
func (r Resolved) SetupSkillDir() string {
	dir := filepath.Join(r.CacheDir(), "skills")
	if !hasSkillMD(dir) {
		return ""
	}
	return dir
}

func hasSkillMD(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() && d.Name() == "SKILL.md" {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func skillDirs(root string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
			out[e.Name()] = dir
		}
	}
	return out
}

// ErrSelfSecret is a secret source that reads its own secrets.
var ErrSelfSecret = protocol.NewError(protocol.CodeInvalid, "a secret source cannot read its own secrets")

// secretUse is the activity record of a read for connection r.
func secretUse(r Resolved) secrets.Use { return secrets.Use{Actor: "connector:" + r.Slug} }

// expandRefs expands the "secret:NAME" values of env. With no secrets
// service, each reference drops as missing.
func (s *Service) expandRefs(ctx context.Context, r Resolved, env map[string]string) (map[string]string, []string, error) {
	if s.secretSrc == nil {
		out := maps.Clone(env)
		var missing []string
		for k, v := range env {
			if name, ok := secrets.RefName(v); ok {
				delete(out, k)
				missing = append(missing, name)
			}
		}
		slices.Sort(missing)
		return out, missing, nil
	}
	x, err := s.secretSrc.Expand(ctx, env, secretUse(r))
	if err != nil {
		return nil, nil, err
	}
	return x.Env, x.Missing, nil
}

// checkSelfSecret refuses a reference to a name that is bound to the source
// that r is, because the source could not start without its own secrets.
func (s *Service) checkSelfSecret(ctx context.Context, r Resolved, env map[string]string) error {
	if s.secretSrc == nil || r.Manifest.Secrets == nil {
		return nil
	}
	var names []string
	for _, v := range env {
		if name, ok := secrets.RefName(v); ok {
			names = append(names, name)
		}
	}
	for _, b := range s.secretSrc.Bindings(ctx, names) {
		if b.Source == r.ID {
			return ErrSelfSecret
		}
	}
	return nil
}

// Env returns the input defaults and values with user secret references
// expanded, the owned secrets from the folder, and the names of missing
// secrets. A secret source that cannot give values gives a
// *secrets.LockedError.
func (s *Service) Env(ctx context.Context, r Resolved) (map[string]string, []string, error) {
	raw := r.baseEnv()
	if err := s.checkSelfSecret(ctx, r, raw); err != nil {
		return nil, nil, err
	}
	env, missing, err := s.expandRefs(ctx, r, raw)
	if err != nil {
		return nil, nil, err
	}
	return r.withOwned(env), missing, nil
}

// peekRefs is expandRefs with no provider call. A secret of the Trebi store
// gives its value. A bound secret gives "name@revision", so that it counts as
// set and a rebind changes the result. A name with no value drops.
func (s *Service) peekRefs(env map[string]string) (map[string]string, []string) {
	out := maps.Clone(env)
	var names []string
	for _, v := range env {
		if name, ok := secrets.RefName(v); ok {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	var peeked map[string]string
	if s.secretSrc != nil {
		peeked = s.secretSrc.Peek(context.Background(), names)
	}
	var missing []string
	for k, v := range env {
		name, ok := secrets.RefName(v)
		if !ok {
			continue
		}
		if pv, found := peeked[name]; found {
			out[k] = pv
			continue
		}
		delete(out, k)
		if !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return out, missing
}

// peekEnv is Env with no provider call. It also gives the missing names.
func (s *Service) peekEnv(r Resolved) (map[string]string, []string) {
	env, missing := s.peekRefs(r.baseEnv())
	return r.withOwned(env), missing
}

// peekMCPServer is MCPServer with no provider call. A bound secret shows as
// "name@revision". Use it where the real value does not matter.
func (s *Service) peekMCPServer(r Resolved) (*agentwire.MCPServer, error) {
	env, missing := s.peekEnv(r)
	srv, _, err := s.mcpServerWith(r, env, missing, func(in map[string]string) (map[string]string, []string, error) {
		out, miss := s.peekRefs(in)
		return out, miss, nil
	})
	return srv, err
}

// missingInputs lists the labels and names of the required inputs that have
// no value (D13). It makes no provider call.
func (s *Service) missingInputs(r Resolved) []manifest.Input {
	if r.Manifest.Setup == nil {
		return nil
	}
	env, _ := s.peekEnv(r)
	var out []manifest.Input
	for _, in := range r.Manifest.Setup.Inputs {
		if in.Required && strings.TrimSpace(env[in.Name]) == "" {
			out = append(out, in)
		}
	}
	return out
}

// binCommand returns the full path of a bare command in the bin folder, so
// that a caller that looks up the command in its own PATH finds it. Another
// command stays as it is.
func (r Resolved) binCommand(cmd string) string {
	dir := r.BinDir()
	if dir == "" || cmd == "" || strings.Contains(cmd, "/") {
		return cmd
	}
	if p := filepath.Join(dir, cmd); lookPath(p, "") != "" {
		return p
	}
	return cmd
}

// PathEnv prepends the bin folder to path.
func (r Resolved) PathEnv(path string) string {
	if bin := r.BinDir(); bin != "" {
		if path == "" {
			return bin
		}
		return bin + string(os.PathListSeparator) + path
	}
	return path
}

// folderEnv sets the folder env of a connection program: TREBI_STATE_DIR,
// TREBI_CACHE_DIR, and TREBI_LOGIN_DIR only for a separate login. A program
// without login.home ignores TREBI_LOGIN_DIR, so its login stays in
// TREBI_STATE_DIR.
func (r Resolved) folderEnv(env map[string]string) {
	env[protocol.EnvStateDir] = r.StateDir()
	env[protocol.EnvCacheDir] = r.CacheDir()
	if r.OwnLogin() {
		env[protocol.EnvLoginDir] = r.StateDir()
	} else {
		delete(env, protocol.EnvLoginDir)
	}
}

func (r Resolved) cliProgram() string {
	a := r.Manifest.Actions
	if a == nil || a.CLI == nil {
		return ""
	}
	for _, c := range a.CLI.Commands {
		if bareCommand(c) {
			return c
		}
	}
	return ""
}

// owned reads the secrets that the connection folder owns, unless an input sets the name.
func (r Resolved) owned() map[string]string {
	out := map[string]string{}
	if r.ID == "" {
		return out
	}
	f := r.Folder()
	for _, name := range f.Secrets() {
		if _, set := r.Inputs[name]; set {
			continue
		}
		if v, err := f.Secret(name); err == nil {
			out[name] = v
		}
	}
	return out
}

// withOwned adds the owned secrets.
func (r Resolved) withOwned(env map[string]string) map[string]string {
	maps.Copy(env, r.owned())
	return env
}

// secretEnv names the secret of each env key that holds one. An owned secret
// has the slug in its name: a mask set keeps one value for each name.
func (r Resolved) secretEnv() map[string]string {
	out := map[string]string{}
	for k, v := range r.baseEnv() {
		if name, ok := secrets.RefName(v); ok {
			out[k] = name
		}
	}
	for k := range r.owned() {
		out[k] = r.Slug + "/" + k
	}
	return out
}

// baseEnv is the input defaults and values, with "secret:NAME" values as written.
func (r Resolved) baseEnv() map[string]string {
	env := map[string]string{}
	if r.Manifest.Setup != nil {
		for _, in := range r.Manifest.Setup.Inputs {
			if in.Default != "" {
				env[in.Name] = in.Default
			}
		}
	}
	maps.Copy(env, r.Inputs)
	return env
}

// placeholderRE is a ${NAME} input reference in an MCP field.
var placeholderRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// MCPServer builds the MCP server of the actions block. ${NAME} in args, env,
// url, and headers expands from the inputs, and every input is also in the
// server env. It returns nil with no actions.mcp block.
func (s *Service) MCPServer(ctx context.Context, r Resolved) (*agentwire.MCPServer, []string, error) {
	if r.Manifest.Actions == nil || r.Manifest.Actions.MCP == nil {
		return nil, nil, nil
	}
	vals, missing, err := s.Env(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	return s.mcpServerWith(r, vals, missing, func(env map[string]string) (map[string]string, []string, error) {
		return s.expandRefs(ctx, r, env)
	})
}

// mcpServerWith is MCPServer with the env of Env given, so a caller that
// has it does not expand the secrets again.
func (s *Service) mcpServerWith(r Resolved, vals map[string]string, missing []string, refs func(map[string]string) (map[string]string, []string, error)) (*agentwire.MCPServer, []string, error) {
	if r.Manifest.Actions == nil || r.Manifest.Actions.MCP == nil {
		return nil, nil, nil
	}
	m := r.Manifest.Actions.MCP
	if m.Command == "" && m.URL == "" {
		return nil, nil, fmt.Errorf("connector %q: the MCP registry reference %s is not installed; install the connector again", r.Slug, m.Name)
	}
	missing = slices.Clip(missing)
	expand := func(s string) string {
		return placeholderRE.ReplaceAllStringFunc(s, func(ph string) string {
			return vals[ph[2:len(ph)-1]]
		})
	}
	expandMap := func(in map[string]string) map[string]string {
		out := make(map[string]string, len(in))
		for k, v := range in {
			out[k] = expand(v)
		}
		return out
	}
	srv := &agentwire.MCPServer{Name: r.Slug, Command: r.binCommand(m.Command), URL: expand(m.URL)}
	if m.Command != "" {
		env := maps.Clone(vals)
		exp, miss, err := refs(expandMap(m.Env))
		if err != nil {
			return nil, nil, err
		}
		missing = append(missing, miss...)
		maps.Copy(env, exp)
		// The harness starts the server with the run env, so the daemon
		// cannot clean it; the program applies Trebi mode (D14).
		r.folderEnv(env)
		if bin := r.BinDir(); bin != "" {
			env["PATH"] = r.PathEnv(os.Getenv("PATH"))
		}
		srv.Env = env
		for _, a := range m.Args {
			srv.Args = append(srv.Args, expand(a))
		}
	}
	if len(m.Headers) > 0 {
		h, miss, err := refs(expandMap(m.Headers))
		if err != nil {
			return nil, nil, err
		}
		missing = append(missing, miss...)
		srv.Headers = h
	}
	return srv, missing, nil
}

// fingerprint changes when anything that the adapter process sees changes,
// an owned secret included. A bound secret counts by name and revision, and
// a Trebi-store secret by value. It makes no provider call.
func (s *Service) fingerprint(r Resolved) string {
	env, _ := s.peekEnv(r)
	b, _ := json.Marshal(struct {
		M     manifest.Manifest
		Env   map[string]string
		Dir   string
		Login string
		Hook  *protocol.Webhook
	}{r.Manifest, env, r.Dir, r.Login, r.Webhook})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Resolve applies the catalog, connection, and workspace layers of one
// connection. ref is a slug or an id. An empty workspaceID resolves the
// connection alone. The workspace layer can only turn the connection off or
// patch its actions and skill. A workspace outside the scope gets
// ErrNotInScope.
func (s *Service) Resolve(ref, workspaceID string) (Resolved, error) {
	c, err := s.Lookup(ref)
	if err != nil {
		return Resolved{}, err
	}
	var ov *workspaces.ConnectorOverride
	if workspaceID != "" {
		s.mu.Lock()
		if o, found := s.overrides[workspaceID][c.Slug]; found {
			ov = &o
		}
		s.mu.Unlock()
	}
	return resolveConnection(c, workspaceID, ov, s.manifests)
}

// Title is the display title of a connection: its title, else the
// manifest title, else its slug. An unknown ref gives "".
func (s *Service) Title(ref string) string {
	if r, err := s.Resolve(ref, ""); err == nil && r.Title != "" {
		return r.Title
	}
	c, err := s.Lookup(ref)
	if err != nil {
		return ""
	}
	return c.DisplayTitle(c.Slug)
}

func resolveConnection(c Connection, workspaceID string, ov *workspaces.ConnectorOverride, mf manifestReader) (Resolved, error) {
	if err := c.hiddenIn(workspaceID, ov != nil && ov.Disabled); err != nil {
		return Resolved{}, err
	}
	base, dir, err := loadBase(c, mf)
	if err != nil {
		return Resolved{}, err
	}
	m, err := applyPatch(base, c.Patch, c.Slug, LayerGlobal)
	if err != nil {
		return Resolved{}, err
	}
	if ov != nil {
		if err := ov.Validate(); err != nil {
			return Resolved{}, &ValidationError{Name: c.Slug, Layer: LayerWorkspace, Fields: []FieldError{{Field: "patch", Message: err.Error()}}}
		}
		if m, err = applyPatch(m, ov.Patch, c.Slug, LayerWorkspace); err != nil {
			return Resolved{}, err
		}
	}
	m.Name = c.Type
	if err := m.Validate(); err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			ve.Name = c.Slug
			ve.Layer = LayerGlobal
			if ov != nil {
				ve.Layer = LayerWorkspace
			}
		}
		return Resolved{}, err
	}
	m = m.WithDefaults()
	r := Resolved{
		ID: c.ID, Type: c.Type, Slug: c.Slug, Title: c.DisplayTitle(m.Title),
		Version: m.Version, Track: c.track(), From: c.From,
		Manifest: m, Inputs: maps.Clone(c.Inputs), Dir: dir, Login: c.Login,
	}
	if c.From == FromCatalog || c.From == FromGitHub {
		r.Version = c.Version
	}
	return r, nil
}

// loadBase reads the manifest of the connection source.
func loadBase(c Connection, mf manifestReader) (manifest.Manifest, string, error) {
	switch c.From {
	case FromInline:
		if c.Manifest == nil {
			return manifest.Manifest{}, "", &ValidationError{Name: c.Slug, Layer: LayerGlobal,
				Fields: []FieldError{{Field: "manifest", Message: "required for from: inline"}}}
		}
		m := c.Manifest.Clone()
		m.Name = c.Type
		return m, "", nil
	case FromCatalog, FromGitHub:
		dir := home.PackageDir(c.Type, c.packageVersion())
		m, err := mf.Read(dir)
		if errors.Is(err, os.ErrNotExist) {
			return manifest.Manifest{}, "", fmt.Errorf("%w: %s %s", ErrNotInstalled, c.Type, c.packageVersion())
		}
		if err != nil {
			layer := LayerCatalog
			if c.From == FromGitHub {
				layer = LayerGlobal
			}
			return manifest.Manifest{}, "", withLayer(err, c.Slug, layer)
		}
		return m, dir, nil
	default:
		path := c.FilePath()
		m, err := mf.Read(filepath.Dir(path))
		if err != nil {
			return manifest.Manifest{}, "", withLayer(err, c.Slug, LayerGlobal)
		}
		return m, filepath.Dir(path), nil
	}
}

// manifestReader reads the manifest of a connector folder.
type manifestReader interface {
	Read(dir string) (manifest.Manifest, error)
}

// diskManifests reads the file on each call.
type diskManifests struct{}

// Read parses dir/trebi-connector.yaml without the rule check; the resolved
// result is checked after the patches.
func (diskManifests) Read(dir string) (manifest.Manifest, error) { return readManifest(dir) }

func readManifest(dir string) (manifest.Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
	if err != nil {
		return manifest.Manifest{}, err
	}
	return manifest.Parse(data)
}

// manifestCache keeps the parsed manifest of each folder until its file
// changes. A nil cache reads the file each time.
type manifestCache struct {
	mu      sync.Mutex
	entries map[string]cachedManifest
}

type cachedManifest struct {
	mod  time.Time
	size int64
	m    manifest.Manifest
}

// Read returns a copy of the cached manifest while the mod time and size of
// the file stay the same. A parse error is not cached.
func (c *manifestCache) Read(dir string) (manifest.Manifest, error) {
	if c == nil {
		return readManifest(dir)
	}
	fi, err := os.Stat(filepath.Join(dir, manifest.FileName))
	if err != nil {
		return manifest.Manifest{}, err
	}
	c.mu.Lock()
	hit, ok := c.entries[dir]
	c.mu.Unlock()
	if ok && hit.mod.Equal(fi.ModTime()) && hit.size == fi.Size() {
		return hit.m.Clone(), nil
	}
	m, err := readManifest(dir)
	if err != nil {
		return manifest.Manifest{}, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cachedManifest{}
	}
	c.entries[dir] = cachedManifest{mod: fi.ModTime(), size: fi.Size(), m: m.Clone()}
	c.mu.Unlock()
	return m, nil
}

func withLayer(err error, name, layer string) error {
	var ve *ValidationError
	if errors.As(err, &ve) {
		ve.Layer = layer
		return ve
	}
	return &ValidationError{Name: name, Layer: layer, Fields: []FieldError{{Message: err.Error()}}}
}

// applyPatch applies one layer patch.
func applyPatch(m manifest.Manifest, patch map[string]any, name, layer string) (manifest.Manifest, error) {
	if len(patch) == 0 {
		return m, nil
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return m, err
	}
	out, err := manifest.Patch(m, raw)
	if err != nil {
		return m, &ValidationError{Name: name, Layer: layer, Fields: []FieldError{{Field: "patch", Message: err.Error()}}}
	}
	return out, nil
}

// Instances resolves every connection with an events block: one process
// each. A connection that does not resolve is left out; List shows its error.
func (s *Service) Instances() []Resolved {
	var out []Resolved
	for _, c := range s.snapshot() {
		r, err := resolveConnection(c, "", nil, s.manifests)
		if err != nil || r.Manifest.Events == nil {
			continue
		}
		if spec := r.Manifest.SubscriptionSpec(); s.hooks != nil && spec != nil && spec.Webhook != nil && len(c.Subscriptions) > 0 {
			r.Webhook = s.hooks.Hook(r.ID)
		}
		out = append(out, r)
	}
	return out
}

// hiddenIn is the one visibility check of a connection in a workspace: nil
// when the workspace can use it, ErrDisabled when the workspace turned it
// off, and ErrNotInScope when its scope does not list the workspace. An
// empty workspace (a global caller) and a native name are always visible
// unless turned off.
func (s *Service) hiddenIn(workspaceID, slug string) error {
	if workspaceID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.conns[s.slugs[slug]]
	c.Slug = slug
	return c.hiddenIn(workspaceID, s.overrides[workspaceID][slug].Disabled)
}

// visibleIn reports whether the workspace can use the connection.
func (s *Service) visibleIn(workspaceID, slug string) bool {
	return s.hiddenIn(workspaceID, slug) == nil
}

// HiddenIn returns why the workspace cannot use the slug or id ref:
// ErrDisabled or ErrNotInScope. It is nil for a visible or unknown ref.
func (s *Service) HiddenIn(ref, workspaceID string) error {
	slug := s.SlugOf(s.IDOf(ref))
	if slug == "" {
		return nil
	}
	return s.hiddenIn(workspaceID, slug)
}

// loadOverrides reads the workspace layers of every live workspace.
func (s *Service) loadOverrides(ctx context.Context) map[string]map[string]workspaces.ConnectorOverride {
	if s.ws == nil {
		return map[string]map[string]workspaces.ConnectorOverride{}
	}
	ov, err := s.ws.AllConnectorOverrides(ctx)
	if err != nil {
		s.log.Warn("connector overrides", "error", err)
		return map[string]map[string]workspaces.ConnectorOverride{}
	}
	return ov
}

// secretSource expands the secret references of an env. The secrets service
// satisfies it.
type secretSource interface {
	Expand(ctx context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error)
	Peek(ctx context.Context, names []string) map[string]string
	Bindings(ctx context.Context, names []string) map[string]secrets.Binding
}

// SetSecrets sets the secret lookup. Call it before the first start.
func (s *Service) SetSecrets(x secretSource) { s.secretSrc = x }
