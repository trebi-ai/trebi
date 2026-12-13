// Package secretsvc binds secret names to sources and resolves them. A source
// is the Trebi store (the files in the secrets directory) or a connection
// with a secrets block. It keeps no value on disk. A short memory cache holds
// the values of a provider source.
package secretsvc

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// Errors of the service. A caller maps them to its own error shape.
var (
	ErrUnknownSource = errors.New("unknown secret source")
	ErrNoItem        = errors.New("the source has no item for this reference")
	ErrNeedValue     = errors.New("a value or a reference is required")
	ErrNotConnector  = errors.New("the source is not a connector source")
	ErrFolderShared  = errors.New("this folder is not shared with Trebi")
)

const (
	defaultLimit = 25
	maxLimit     = 100
)

// Provider is a connector source. The daemon adapts the connectors service to it.
type Provider interface {
	Sources(ctx context.Context) ([]secrets.Source, error)
	Resolve(ctx context.Context, source string, refs []string) (values map[string]string, missing []string, err error)
	List(ctx context.Context, source string, f secrets.ItemFilter) (secrets.ItemPage, error)
	Set(ctx context.Context, source, folder, name, field string, v secrets.Secret) (ref string, err error)
	Update(ctx context.Context, source, ref string, v secrets.Secret) error
	Delete(ctx context.Context, source, ref string) error
	SetActions(ctx context.Context, source string, actions map[string]string) error
	SetFolders(ctx context.Context, source string, folders []string) error
}

// Jobs gives the jobs that read each secret name, and the names that one job declares.
type Jobs interface {
	Users(ctx context.Context) (map[string][]secrets.JobUse, error)
	Declared(ctx context.Context, jobID string) ([]string, error)
}

// SaveIn is the input of Save.
type SaveIn struct {
	Value                      secrets.Secret
	Source, Ref, Folder, Field string
}

type cacheEntry struct {
	value   secrets.Secret
	expires time.Time
}

// Service owns the bindings, the activity log, and the value cache.
type Service struct {
	st  *store.Store
	dir secrets.Dir
	log *slog.Logger
	now func() time.Time

	mu           sync.RWMutex
	prov         Provider
	jobs         Jobs
	harnessLabel func(id string) string

	reqs   Requests
	trebiA TrebiActions

	cmu   sync.Mutex
	cache map[string]cacheEntry

	gmu    sync.Mutex
	grants map[string]*runGrants
}

// New builds the service. p and j can be nil and set later.
func New(st *store.Store, dir secrets.Dir, p Provider, j Jobs) *Service {
	return &Service{
		st: st, dir: dir, prov: p, jobs: j,
		log:          slog.Default(),
		now:          time.Now,
		harnessLabel: func(id string) string { return id },
		cache:        map[string]cacheEntry{},
		grants:       map[string]*runGrants{},
	}
}

// SetProvider sets the connector provider. The daemon calls it after it
// builds the connectors service, which needs this service.
func (s *Service) SetProvider(p Provider) {
	s.mu.Lock()
	s.prov = p
	s.mu.Unlock()
}

// SetJobs sets the job lookup.
func (s *Service) SetJobs(j Jobs) {
	s.mu.Lock()
	s.jobs = j
	s.mu.Unlock()
}

// SetHarnessLabel sets the display name of a harness id for the owner of a name.
func (s *Service) SetHarnessLabel(fn func(id string) string) {
	s.mu.Lock()
	s.harnessLabel = fn
	s.mu.Unlock()
}

func trebiSource() secrets.Source {
	return secrets.Source{ID: secrets.SourceTrebi, Title: "Trebi", Kind: secrets.KindTrebi, State: secrets.StateReady}
}

// Values returns the stored secret values of this machine. The template
// export scan is the only reader. It never logs a value.
func (s *Service) Values(context.Context) ([]string, error) {
	names, err := s.dir.List()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		v, err := s.dir.Get(name)
		if err != nil {
			return nil, fmt.Errorf("read secret %s: %w", name, err)
		}
		if v != "" {
			out = append(out, string(v))
		}
	}
	return out, nil
}

// Sources lists the Trebi store and every connector source.
func (s *Service) Sources(ctx context.Context) ([]secrets.Source, error) {
	out := []secrets.Source{s.trebiSrc()}
	p := s.provider()
	if p == nil {
		return out, nil
	}
	more, err := p.Sources(ctx)
	if err != nil {
		return out, err
	}
	return append(out, more...), nil
}

func cacheKey(source, ref string) string { return source + "\x00" + ref }

// Forget drops cached values. With no refs it drops the whole source.
func (s *Service) Forget(source string, refs ...string) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if len(refs) == 0 {
		prefix := source + "\x00"
		for k := range s.cache {
			if strings.HasPrefix(k, prefix) {
				delete(s.cache, k)
			}
		}
		return
	}
	for _, r := range refs {
		delete(s.cache, cacheKey(source, r))
	}
}

// Refresh drops the cache of a source and returns its current state.
func (s *Service) Refresh(ctx context.Context, source string) (secrets.Source, error) {
	s.Forget(source)
	m, err := s.sourceMap(ctx)
	src, ok := m[source]
	if !ok {
		if err != nil {
			return secrets.Source{}, err
		}
		return secrets.Source{}, fmt.Errorf("%w: %s", ErrUnknownSource, source)
	}
	return src, nil
}

// Expand replaces each "secret:NAME" value in env with the secret value. A
// name with no value drops its variable and goes in Missing. A source that
// cannot give values gives a *secrets.LockedError and no values.
func (s *Service) Expand(ctx context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error) {
	out := secrets.Expanded{Env: maps.Clone(env), Used: map[string]secrets.Secret{}}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	var names []string
	for _, v := range env {
		if name, ok := secrets.RefName(v); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	sort.Strings(names)
	vals, missing, err := s.values(ctx, names)
	if err != nil {
		return secrets.Expanded{}, err
	}
	for k, v := range env {
		name, ok := secrets.RefName(v)
		if !ok {
			continue
		}
		if val, found := vals[name]; found {
			out.Env[k] = string(val)
		} else {
			delete(out.Env, k)
		}
	}
	out.Missing = missing
	out.Used = vals
	if u.NoActivity {
		return out, nil
	}
	for _, name := range missing {
		s.log.Info("secret.referenced_missing", "name", name, "run", u.RunID)
	}
	s.recordReads(ctx, vals, u)
	return out, nil
}

type bound struct {
	name string
	ref  string
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// Bindings returns the bindings of names. A name with no binding is absent.
func (s *Service) Bindings(ctx context.Context, names []string) map[string]secrets.Binding {
	if len(names) == 0 {
		return nil
	}
	out, err := s.bindings(ctx, names)
	if err != nil {
		s.log.Warn("secret.bindings", "error", err)
		return nil
	}
	return out
}

// Peek gives, with no provider call, the value of each Trebi-store name and
// "name@revision" for each bound name. A name with neither is absent. The
// connector supervisor uses it to see changes without a vault call.
func (s *Service) Peek(ctx context.Context, names []string) map[string]string {
	out := map[string]string{}
	binds := s.Bindings(ctx, names)
	for _, name := range names {
		if b, ok := binds[name]; ok {
			out[name] = fmt.Sprintf("%s@%d", name, b.Revision)
			continue
		}
		if v, err := s.dir.Get(name); err == nil {
			out[name] = string(v)
		}
	}
	return out
}

type activityRow struct {
	name, source, kind string
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Bind binds name to an item of a connector source. The item must exist.
func (s *Service) Bind(ctx context.Context, name, source, ref string, by secrets.Use) error {
	if err := secrets.CheckUserName(name); err != nil {
		return err
	}
	src, err := s.connectorSource(ctx, source)
	if err != nil {
		return err
	}
	if !reaches(src, refFolder(ref)) {
		return ErrFolderShared
	}
	vals, missing, err := s.provider().Resolve(ctx, source, []string{ref})
	if err != nil {
		return s.wrap(source, err)
	}
	if _, ok := vals[ref]; !ok || slices.Contains(missing, ref) {
		return fmt.Errorf("%w: %s", ErrNoItem, ref)
	}
	_, err = s.rebind(ctx, name, source, ref, secrets.ActivityBind, by)
	return err
}

func encodePage(last string) string { return base64.RawURLEncoding.EncodeToString([]byte(last)) }

func decodePage(tok string) (string, error) {
	if tok == "" {
		return "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil || len(b) == 0 {
		return "", secrets.ErrBadPage
	}
	return string(b), nil
}

func clampLimit(n int) int {
	if n <= 0 {
		return defaultLimit
	}
	return min(n, maxLimit)
}

// refFolder is the folder part of a provider ref: the path before the last
// slash, without a "#field" tail.
func refFolder(ref string) string {
	ref, _, _ = strings.Cut(ref, "#")
	i := strings.LastIndex(ref, "/")
	if i < 0 {
		return ""
	}
	return ref[:i]
}

// reaches reports whether Trebi may use folder in src. A source with no
// folders has no check. A source with folders and an empty list shares none.
func reaches(src secrets.Source, folder string) bool {
	if !src.HasFolders && len(src.Folders) == 0 {
		return true
	}
	for _, f := range src.Folders {
		if inFolder(folder, f) {
			return true
		}
	}
	return false
}

func inFolder(folder, want string) bool {
	if want == "" {
		return true
	}
	want = strings.TrimSuffix(want, "/")
	return folder == want || strings.HasPrefix(folder, want+"/")
}

// List lists the names of all sources, sorted by name. An agent sees only
// the sources that let it list, and only the items in the shared folders.
func (s *Service) List(ctx context.Context, f secrets.Filter, by Actor) (secrets.Page, error) {
	after, err := decodePage(f.Page)
	if err != nil {
		return secrets.Page{}, err
	}
	srcs, err := s.listableSources(ctx, f.Source, by)
	if err != nil {
		return secrets.Page{}, err
	}
	all, err := s.namedItems(ctx, srcs)
	if err != nil {
		return secrets.Page{}, err
	}
	items := s.filterItems(all, srcs, f, by)
	total := len(items)
	if after != "" {
		i := sort.Search(len(items), func(i int) bool { return items[i].Name > after })
		items = items[i:]
	}
	limit := clampLimit(f.Limit)
	page := secrets.Page{Total: total}
	if len(items) > limit {
		items = items[:limit]
		page.Next = encodePage(items[len(items)-1].Name)
	}
	s.fillUse(ctx, items)
	if pend := s.pendingFor(ctx); len(pend) > 0 {
		for i := range items {
			if p, ok := pend[items[i].Name]; ok {
				items[i].Pending = &p
			}
		}
	}
	page.Items = items
	return page, nil
}

// SourceUsers lists the jobs that read a name bound to the source.
func (s *Service) SourceUsers(ctx context.Context, source string) ([]secrets.JobUse, error) {
	j := s.jobLookup()
	if j == nil {
		return nil, nil
	}
	binds, err := s.bindings(ctx, nil)
	if err != nil {
		return nil, err
	}
	users, err := j.Users(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []secrets.JobUse
	for _, name := range slices.Sorted(maps.Keys(binds)) {
		if binds[name].Source != source {
			continue
		}
		for _, u := range users[name] {
			if !seen[u.Name] {
				seen[u.Name] = true
				out = append(out, u)
			}
		}
	}
	return out, nil
}

// Items lists the items of one source. The page holds only the items in the
// shared folders, unless the user sets Unscoped to pick folders.
func (s *Service) Items(ctx context.Context, source string, f secrets.ItemFilter, by Actor) (secrets.ItemPage, error) {
	src, err := s.source(ctx, source)
	if err != nil {
		return secrets.ItemPage{}, err
	}
	if err := s.canList(ctx, by, src); err != nil {
		return secrets.ItemPage{}, err
	}
	if source == secrets.SourceTrebi {
		return s.trebiItems(f)
	}
	f.Unscoped = f.Unscoped && by.IsUser()
	if !browsable(src) || (src.State != secrets.StateReady && !f.Unscoped) {
		return secrets.ItemPage{}, &secrets.LockedError{Sources: []string{source}}
	}
	f.Limit = clampLimit(f.Limit)
	page, err := s.provider().List(ctx, source, f)
	if err != nil {
		return secrets.ItemPage{}, s.wrap(source, err)
	}
	if !f.Unscoped {
		items := page.Items[:0:0]
		for _, it := range page.Items {
			if reaches(src, cmp.Or(it.Folder, refFolder(it.Ref))) {
				items = append(items, it)
			}
		}
		page.Items = items
	}
	return page, nil
}

// Status gives the state of the source of each name. A name with no value
// is in the missing list. It makes no provider call.
func (s *Service) Status(ctx context.Context, names []string) (map[string]secrets.SourceState, []string, error) {
	binds, err := s.bindings(ctx, names)
	if err != nil {
		return nil, nil, err
	}
	states := map[string]secrets.Source{}
	if len(binds) > 0 {
		states, _ = s.sourceMap(ctx)
	}
	out := map[string]secrets.SourceState{}
	var missing []string
	for _, n := range names {
		if b, ok := binds[n]; ok {
			src, found := states[b.Source]
			if !found {
				src.State = secrets.StateStopped
			}
			out[n] = src.State
			continue
		}
		if s.dir.Has(n) {
			out[n] = secrets.StateReady
		} else {
			missing = append(missing, n)
		}
	}
	return out, missing, nil
}

// Activity lists the activity rows, newest first. It never holds a value.
func (s *Service) Activity(ctx context.Context, source, name string, limit int, page string) ([]secrets.Activity, string, error) {
	q := `SELECT id, name, source, kind, COALESCE(run_id, ''), COALESCE(actor, ''), at FROM secret_activity WHERE 1=1`
	var args []any
	if source != "" {
		q += ` AND source = ?`
		args = append(args, source)
	}
	if name != "" {
		q += ` AND name = ?`
		args = append(args, name)
	}
	if page != "" {
		tok, err := decodePage(page)
		if err != nil {
			return nil, "", err
		}
		at, id, ok := strings.Cut(tok, "\x00")
		if !ok {
			return nil, "", secrets.ErrBadPage
		}
		q += ` AND (at < ? OR (at = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	limit = clampLimit(limit)
	q += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []secrets.Activity
	var ids, ats []string
	for rows.Next() {
		var a secrets.Activity
		var id, at string
		if err := rows.Scan(&id, &a.Name, &a.Source, &a.Kind, &a.RunID, &a.Actor, &at); err != nil {
			return nil, "", err
		}
		a.At = store.ParseTS(at)
		out = append(out, a)
		ids = append(ids, id)
		ats = append(ats, at)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = encodePage(ats[limit-1] + "\x00" + ids[limit-1])
	}
	return out, next, nil
}

// filterItems applies the filter and the folder scope of an agent, sorted by name.
func (s *Service) filterItems(all map[string]secrets.Item, srcs map[string]secrets.Source, f secrets.Filter, by Actor) []secrets.Item {
	s.mu.RLock()
	label := s.harnessLabel
	s.mu.RUnlock()
	query := strings.ToLower(f.Query)
	var items []secrets.Item
	for _, n := range slices.Sorted(maps.Keys(all)) {
		it := all[n]
		if src, ok := srcs[it.Source]; !by.IsUser() && (!ok || !reaches(src, refFolder(it.Ref))) {
			continue
		}
		owner, owned := secrets.OwnerOf(n, label)
		if owned != f.Managed {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(n), query) {
			continue
		}
		if f.Source != "" && it.Source != f.Source {
			continue
		}
		if f.Folder != "" && !inFolder(refFolder(it.Ref), f.Folder) {
			continue
		}
		if owned {
			it.Owner = &owner
		}
		items = append(items, it)
	}
	return items
}

// namedItems gives one item for each secret name: the Trebi store files and
// the bindings. A binding wins over a file of the same name.
func (s *Service) namedItems(ctx context.Context, srcs map[string]secrets.Source) (map[string]secrets.Item, error) {
	trebiNames, err := s.dir.List()
	if err != nil {
		return nil, err
	}
	binds, err := s.bindings(ctx, nil)
	if err != nil {
		return nil, err
	}
	all := map[string]secrets.Item{}
	for _, n := range trebiNames {
		all[n] = secrets.Item{Name: n, Source: secrets.SourceTrebi, SourceTitle: trebiSource().Title, Ref: n, Where: "this machine"}
	}
	for n, b := range binds {
		title := srcs[b.Source].Title
		if title == "" {
			title = b.Source
		}
		all[n] = secrets.Item{Name: n, Source: b.Source, SourceTitle: title, Ref: b.Ref, Where: b.Ref}
	}
	return all, nil
}

// listableSources gives the sources by id. For an agent it drops the sources
// whose list action is off, and it refuses a named source that is off.
func (s *Service) listableSources(ctx context.Context, named string, by Actor) (map[string]secrets.Source, error) {
	srcs, _ := s.sourceMap(ctx)
	if by.IsUser() {
		return srcs, nil
	}
	if named != "" {
		if err := s.canList(ctx, by, srcs[named]); err != nil {
			return nil, err
		}
	}
	for id, src := range srcs {
		if s.canList(ctx, by, src) != nil {
			delete(srcs, id)
		}
	}
	return srcs, nil
}

// saveConnector writes a value into a connector source: it updates the item
// at in.Ref, or makes a new item, and then binds the name to it.
func (s *Service) saveConnector(ctx context.Context, name string, in SaveIn, by secrets.Use) (secrets.Binding, error) {
	src, err := s.connectorSource(ctx, in.Source)
	if err != nil {
		return secrets.Binding{}, err
	}
	if !reaches(src, cmp.Or(refFolder(in.Ref), in.Folder)) {
		return secrets.Binding{}, ErrFolderShared
	}
	p := s.provider()
	ref, kind := in.Ref, secrets.ActivityUpdate
	if ref == "" {
		if ref, err = p.Set(ctx, in.Source, in.Folder, name, in.Field, in.Value); err != nil {
			return secrets.Binding{}, s.wrap(in.Source, err)
		}
		kind = secrets.ActivitySet
	} else if err := p.Update(ctx, in.Source, ref, in.Value); err != nil {
		return secrets.Binding{}, s.wrap(in.Source, err)
	}
	return s.rebind(ctx, name, in.Source, ref, kind, by)
}

// bindOnly binds a name to an existing item of a connector source.
func (s *Service) bindOnly(ctx context.Context, name string, in SaveIn, by secrets.Use) (secrets.Binding, error) {
	if in.Ref == "" {
		return secrets.Binding{}, ErrNeedValue
	}
	if err := s.Bind(ctx, name, in.Source, in.Ref, by); err != nil {
		return secrets.Binding{}, err
	}
	return s.Bindings(ctx, []string{name})[name], nil
}

// saveNow writes a value, or binds a name to an item. The result is the
// binding. A Trebi-store name has the source "trebi" and its name as ref.
func (s *Service) saveNow(ctx context.Context, name string, in SaveIn, by secrets.Use) (secrets.Binding, error) {
	if err := secrets.CheckUserName(name); err != nil {
		return secrets.Binding{}, err
	}
	if in.Source == "" || in.Source == secrets.SourceTrebi {
		return s.saveTrebi(ctx, name, in, by)
	}
	if in.Value == "" {
		return s.bindOnly(ctx, name, in, by)
	}
	return s.saveConnector(ctx, name, in, by)
}

// rebind points name at an item, and drops the cache of the item it left.
func (s *Service) rebind(ctx context.Context, name, source, ref, kind string, by secrets.Use) (secrets.Binding, error) {
	old := s.Bindings(ctx, []string{name})[name]
	b, err := s.upsertBinding(ctx, name, source, ref, kind, by)
	if err != nil {
		return secrets.Binding{}, err
	}
	s.Forget(source, ref)
	if old.Source != "" && (old.Source != source || old.Ref != ref) {
		s.Forget(old.Source, old.Ref)
	}
	return b, nil
}

func (s *Service) trebiItems(f secrets.ItemFilter) (secrets.ItemPage, error) {
	after, err := decodePage(f.Page)
	if err != nil {
		return secrets.ItemPage{}, err
	}
	names, err := s.dir.List()
	if err != nil {
		return secrets.ItemPage{}, err
	}
	sort.Strings(names)
	query := strings.ToLower(f.Query)
	var items []secrets.SourceItem
	for _, n := range names {
		if _, owned := secrets.OwnerOf(n, func(string) string { return "" }); owned {
			continue
		}
		if query == "" || strings.Contains(strings.ToLower(n), query) {
			items = append(items, secrets.SourceItem{Ref: n, Name: n})
		}
	}
	page := secrets.ItemPage{Total: len(items)}
	if after != "" {
		i := sort.Search(len(items), func(i int) bool { return items[i].Name > after })
		items = items[i:]
	}
	limit := clampLimit(f.Limit)
	if len(items) > limit {
		items = items[:limit]
		page.Next = encodePage(items[len(items)-1].Name)
	}
	page.Items = items
	return page, nil
}

// fillUse sets UsedBy and LastUsed on the items of one page.
func (s *Service) fillUse(ctx context.Context, items []secrets.Item) {
	if len(items) == 0 {
		return
	}
	if j := s.jobLookup(); j != nil {
		if users, err := j.Users(ctx); err == nil {
			for i := range items {
				items[i].UsedBy = len(users[items[i].Name])
			}
		} else {
			s.log.Warn("secret.users", "error", err)
		}
	}
	names := make([]any, len(items))
	for i, it := range items {
		names[i] = it.Name
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT name, MAX(at) FROM secret_activity
		WHERE kind = 'read' AND name IN (?`+strings.Repeat(`,?`, len(items)-1)+`) GROUP BY name`, names...)
	if err != nil {
		s.log.Warn("secret.last_used", "error", err)
		return
	}
	defer rows.Close()
	last := map[string]time.Time{}
	for rows.Next() {
		var n, at string
		if rows.Scan(&n, &at) == nil {
			last[n] = store.ParseTS(at)
		}
	}
	for i := range items {
		if t, ok := last[items[i].Name]; ok {
			items[i].LastUsed = &t
		}
	}
}

// canList reports whether the caller may see the names of src. An agent needs
// the state on. The state ask counts as off, because a list has no approval.
func (s *Service) canList(ctx context.Context, by Actor, src secrets.Source) error {
	st, err := s.Gate(ctx, by, src.ID, secrets.ActionList)
	if err != nil {
		return err
	}
	if st != manifest.OpOn {
		return &secrets.ActionOffError{Source: src.ID, Title: src.Title, Action: secrets.ActionList}
	}
	return nil
}

// deleteNow removes the binding and the Trebi file of a name. With removeValue,
// it also deletes the item in the source.
func (s *Service) deleteNow(ctx context.Context, name string, removeValue bool, by secrets.Use) error {
	if err := secrets.CheckUserName(name); err != nil {
		return err
	}
	old := s.Bindings(ctx, []string{name})[name]
	source := secrets.SourceTrebi
	if old.Name != "" {
		source = old.Source
		if removeValue {
			if _, err := s.connectorSource(ctx, old.Source); err != nil {
				return err
			}
			if err := s.provider().Delete(ctx, old.Source, old.Ref); err != nil {
				return s.wrap(old.Source, err)
			}
		}
	}
	if err := s.dir.Delete(name); err != nil {
		return err
	}
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM secret_bindings WHERE name = ?`, name); err != nil {
			return err
		}
		return s.addActivity(ctx, tx, []activityRow{{name, source, secrets.ActivityDelete}}, by)
	})
	if err != nil {
		return err
	}
	if old.Name != "" {
		s.Forget(old.Source, old.Ref)
	}
	return nil
}

func (s *Service) saveTrebi(ctx context.Context, name string, in SaveIn, by secrets.Use) (secrets.Binding, error) {
	if in.Value == "" {
		return secrets.Binding{}, ErrNeedValue
	}
	old := s.Bindings(ctx, []string{name})[name]
	if err := s.dir.Set(name, string(in.Value)); err != nil {
		return secrets.Binding{}, err
	}
	kind := secrets.ActivitySet
	if old.Name != "" {
		kind = secrets.ActivityUpdate
	}
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM secret_bindings WHERE name = ?`, name); err != nil {
			return err
		}
		return s.addActivity(ctx, tx, []activityRow{{name, secrets.SourceTrebi, kind}}, by)
	})
	if err != nil {
		return secrets.Binding{}, err
	}
	if old.Name != "" {
		s.Forget(old.Source, old.Ref)
	}
	return secrets.Binding{Name: name, Source: secrets.SourceTrebi, Ref: name, UpdatedAt: s.now().UTC()}, nil
}

// upsertBinding writes the binding and bumps its revision. It removes the
// Trebi file of the name, because the name now lives in the source.
func (s *Service) upsertBinding(ctx context.Context, name, source, ref, kind string, u secrets.Use) (secrets.Binding, error) {
	now := s.now()
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO secret_bindings (name, source, ref, revision, created_at, updated_at)
			VALUES (?, ?, ?, 1, ?, ?)
			ON CONFLICT(name) DO UPDATE SET source = excluded.source, ref = excluded.ref,
				revision = secret_bindings.revision + 1, updated_at = excluded.updated_at`,
			name, source, ref, ts(now), ts(now)); err != nil {
			return err
		}
		return s.addActivity(ctx, tx, []activityRow{{name, source, kind}}, u)
	})
	if err != nil {
		return secrets.Binding{}, err
	}
	if err := s.dir.Delete(name); err != nil {
		return secrets.Binding{}, err
	}
	b := s.Bindings(ctx, []string{name})[name]
	return b, nil
}

// recordReads writes one read row for each name. A write fault does not stop the run.
func (s *Service) recordReads(ctx context.Context, vals map[string]secrets.Secret, u secrets.Use) {
	s.recordNames(ctx, slices.Sorted(maps.Keys(vals)), secrets.ActivityRead, u)
}

// recordNames writes one row of kind for each name, with the source of its binding.
func (s *Service) recordNames(ctx context.Context, names []string, kind string, u secrets.Use) {
	if len(names) == 0 {
		return
	}
	binds := s.Bindings(ctx, names)
	var rows []activityRow
	for _, n := range names {
		src := secrets.SourceTrebi
		if b, ok := binds[n]; ok {
			src = b.Source
		}
		rows = append(rows, activityRow{n, src, kind})
	}
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error { return s.addActivity(ctx, tx, rows, u) })
	if err != nil {
		s.log.Warn("secret.activity", "error", err)
	}
}

func (s *Service) addActivity(ctx context.Context, tx *sql.Tx, rows []activityRow, u secrets.Use) error {
	at := ts(s.now())
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO secret_activity (id, name, source, kind, run_id, actor, at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, ulid.Make().String(), r.name, r.source, r.kind, nullable(u.RunID), nullable(u.Actor), at); err != nil {
			return err
		}
	}
	return nil
}

// bindings loads the bindings of names. It loads all of them for no names.
func (s *Service) bindings(ctx context.Context, names []string) (map[string]secrets.Binding, error) {
	q := `SELECT name, source, ref, revision, updated_at FROM secret_bindings`
	var args []any
	if len(names) > 0 {
		q += ` WHERE name IN (?` + strings.Repeat(`,?`, len(names)-1) + `)`
		for _, n := range names {
			args = append(args, n)
		}
	}
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]secrets.Binding{}
	for rows.Next() {
		var b secrets.Binding
		var at string
		if err := rows.Scan(&b.Name, &b.Source, &b.Ref, &b.Revision, &at); err != nil {
			return nil, err
		}
		b.UpdatedAt = store.ParseTS(at)
		out[b.Name] = b
	}
	return out, rows.Err()
}

// resolveSource reads the cache, then asks the provider for the other refs.
func (s *Service) resolveSource(ctx context.Context, src secrets.Source, bs []bound) (map[string]secrets.Secret, []string, error) {
	got := map[string]secrets.Secret{}
	var ask []string
	var outside []string
	for _, b := range bs {
		if _, ok := got[b.name]; ok {
			continue
		}
		if !reaches(src, refFolder(b.ref)) {
			outside = append(outside, b.name)
			continue
		}
		if v, ok := s.cached(src.ID, b.ref); ok {
			got[b.name] = v
			continue
		}
		if !slices.Contains(ask, b.ref) {
			ask = append(ask, b.ref)
		}
	}
	var vals map[string]string
	var miss []string
	if len(ask) > 0 {
		p := s.provider()
		if p == nil {
			return nil, nil, fmt.Errorf("secret source %s: %w", src.ID, ErrUnknownSource)
		}
		var err error
		vals, miss, err = p.Resolve(ctx, src.ID, ask)
		if err != nil {
			return nil, nil, s.wrap(src.ID, err)
		}
		for ref, v := range vals {
			s.remember(src.ID, ref, secrets.Secret(v), src.CacheSeconds)
		}
	}
	missing := outside
	for _, b := range bs {
		if _, ok := got[b.name]; ok || slices.Contains(outside, b.name) {
			continue
		}
		if v, ok := vals[b.ref]; ok && !slices.Contains(miss, b.ref) {
			got[b.name] = secrets.Secret(v)
			continue
		}
		missing = append(missing, b.name)
	}
	return got, missing, nil
}

// values resolves names. It groups the provider names by source and makes
// one provider call per source for the refs that the cache does not hold.
func (s *Service) values(ctx context.Context, names []string) (map[string]secrets.Secret, []string, error) {
	binds, err := s.bindings(ctx, names)
	if err != nil {
		return nil, nil, err
	}
	vals := map[string]secrets.Secret{}
	var missing []string
	bySource := map[string][]bound{}
	for _, name := range names {
		if b, ok := binds[name]; ok {
			bySource[b.Source] = append(bySource[b.Source], bound{name: name, ref: b.Ref})
			continue
		}
		v, err := s.dir.Get(name)
		if err != nil {
			missing = append(missing, name)
			continue
		}
		vals[name] = v
	}
	if len(bySource) == 0 {
		return vals, missing, nil
	}
	states, err := s.sourceMap(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("secret sources: %w", err)
	}
	locked := &secrets.LockedError{}
	lock := func(source string, bs []bound) {
		locked.Sources = append(locked.Sources, source)
		for _, b := range bs {
			locked.Names = append(locked.Names, b.name)
		}
	}
	for _, source := range slices.Sorted(maps.Keys(bySource)) {
		bs := bySource[source]
		src, ok := states[source]
		if !ok {
			s.log.Warn("secret.source_gone", "source", source)
			for _, b := range bs {
				missing = append(missing, b.name)
			}
			continue
		}
		if src.State != secrets.StateReady {
			lock(source, bs)
			continue
		}
		got, miss, err := s.resolveSource(ctx, src, bs)
		if err != nil {
			var le *secrets.LockedError
			if errors.As(err, &le) {
				lock(source, bs)
				continue
			}
			return nil, nil, err
		}
		maps.Copy(vals, got)
		missing = append(missing, miss...)
	}
	if len(locked.Sources) > 0 {
		sort.Strings(locked.Names)
		return nil, nil, locked
	}
	sort.Strings(missing)
	return vals, missing, nil
}

func (s *Service) remember(source, ref string, v secrets.Secret, ttl int) {
	if ttl <= 0 {
		return
	}
	s.cmu.Lock()
	s.cache[cacheKey(source, ref)] = cacheEntry{value: v, expires: s.now().Add(time.Duration(ttl) * time.Second)}
	s.cmu.Unlock()
}

func (s *Service) cached(source, ref string) (secrets.Secret, bool) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	e, ok := s.cache[cacheKey(source, ref)]
	if !ok {
		return "", false
	}
	if !s.now().Before(e.expires) {
		delete(s.cache, cacheKey(source, ref))
		return "", false
	}
	return e.value, true
}

// wrap turns a provider error into a LockedError when the source needs
// a login, and forgets the cache of the source then. Any other error
// gets the source id.
func (s *Service) wrap(source string, err error) error {
	if err == nil {
		return nil
	}
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Code == protocol.CodeAuthRequired {
		s.Forget(source)
		return &secrets.LockedError{Sources: []string{source}}
	}
	return fmt.Errorf("secret source %s: %w", source, err)
}

// connectorSource returns a ready connector source, or an error that
// tells why the source cannot be used.
func (s *Service) connectorSource(ctx context.Context, id string) (secrets.Source, error) {
	if id == secrets.SourceTrebi {
		return secrets.Source{}, ErrNotConnector
	}
	m, err := s.sourceMap(ctx)
	if err != nil {
		return secrets.Source{}, err
	}
	src, ok := m[id]
	if !ok {
		return secrets.Source{}, fmt.Errorf("%w: %s", ErrUnknownSource, id)
	}
	if src.State != secrets.StateReady {
		return src, &secrets.LockedError{Sources: []string{id}}
	}
	return src, nil
}

// sourceMap indexes Sources by id.
func (s *Service) sourceMap(ctx context.Context) (map[string]secrets.Source, error) {
	list, err := s.Sources(ctx)
	m := make(map[string]secrets.Source, len(list))
	for _, src := range list {
		m[src.ID] = src
	}
	return m, err
}

func (s *Service) trebiSrc() secrets.Source {
	src := trebiSource()
	src.Actions = s.trebiStates()
	return src
}

func (s *Service) jobLookup() Jobs {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.jobs
}

func (s *Service) provider() Provider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.prov
}
