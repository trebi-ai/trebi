package secretsvc

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// fakeProvider is a connector source in memory.
type fakeProvider struct {
	mu       sync.Mutex
	sources  map[string]*fakeSource
	resolves map[string]int // source -> Resolve calls
}

type fakeSource struct {
	src   secrets.Source
	items map[string]string // ref -> value
	auth  bool              // Resolve answers auth_required
}

func (f *fakeProvider) Sources(context.Context) ([]secrets.Source, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []secrets.Source
	for _, s := range f.sources {
		out = append(out, s.src)
	}
	slices.SortFunc(out, func(a, b secrets.Source) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeProvider) Resolve(_ context.Context, source string, refs []string) (map[string]string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolves[source]++
	s := f.sources[source]
	if s.auth {
		return nil, nil, protocol.NewError(protocol.CodeAuthRequired, "locked")
	}
	vals := map[string]string{}
	var missing []string
	for _, r := range refs {
		if v, ok := s.items[r]; ok {
			vals[r] = v
		} else {
			missing = append(missing, r)
		}
	}
	return vals, missing, nil
}

func (f *fakeProvider) List(_ context.Context, source string, flt secrets.ItemFilter) (secrets.ItemPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var items []secrets.SourceItem
	for ref := range f.sources[source].items {
		items = append(items, secrets.SourceItem{Ref: ref, Name: ref})
	}
	return secrets.ItemPage{Items: items, Total: len(items)}, nil
}

func (f *fakeProvider) Set(_ context.Context, source, folder, name, field string, v secrets.Secret) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := folder + "/" + name
	if field != "" {
		ref += "#" + field
	}
	f.sources[source].items[ref] = string(v)
	return ref, nil
}

func (f *fakeProvider) Update(_ context.Context, source, ref string, v secrets.Secret) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources[source].items[ref] = string(v)
	return nil
}

func (f *fakeProvider) Delete(_ context.Context, source, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sources[source].items, ref)
	return nil
}

func (f *fakeProvider) SetActions(_ context.Context, source string, a map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources[source].src.Actions = a
	return nil
}

func (f *fakeProvider) SetFolders(_ context.Context, source string, folders []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources[source].src.Folders = folders
	return nil
}

func (f *fakeProvider) set(source, ref, value string) {
	f.mu.Lock()
	f.sources[source].items[ref] = value
	f.mu.Unlock()
}

func (f *fakeProvider) setState(source string, st secrets.SourceState) {
	f.mu.Lock()
	f.sources[source].src.State = st
	f.mu.Unlock()
}

func (f *fakeProvider) calls(source string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolves[source]
}

type fakeJobs map[string][]secrets.JobUse

func (j fakeJobs) Users(context.Context) (map[string][]secrets.JobUse, error) { return j, nil }

// Declared treats a job name as the job id.
func (j fakeJobs) Declared(_ context.Context, id string) ([]string, error) {
	var out []string
	for name, uses := range j {
		for _, u := range uses {
			if u.Name == id {
				out = append(out, name)
			}
		}
	}
	return out, nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestExpandTrebiStore(t *testing.T) {
	s, _ := newService(t, nil)
	if err := s.dir.Set("API_KEY", "sk-1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Expand(context.Background(), env("KEY", "secret:API_KEY", "PLAIN", "literal"), secrets.Use{RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Env["KEY"] != "sk-1" || got.Env["PLAIN"] != "literal" || len(got.Missing) != 0 {
		t.Fatalf("%+v", got)
	}
	if got.Used["API_KEY"] != "sk-1" {
		t.Fatalf("used: %v", got.Used)
	}
}

func TestExpandProviderOneCallPerSource(t *testing.T) {
	f := newFake("bitwarden", "infisical")
	f.set("bitwarden", "Dev/A#password", "va")
	f.set("bitwarden", "Dev/B#password", "vb")
	f.set("infisical", "/prod/C", "vc")
	s, _ := newService(t, f)
	ctx := context.Background()
	for name, b := range map[string][2]string{"A": {"bitwarden", "Dev/A#password"}, "B": {"bitwarden", "Dev/B#password"}, "C": {"infisical", "/prod/C"}} {
		if _, err := s.upsertBinding(ctx, name, b[0], b[1], secrets.ActivityBind, secrets.Use{}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Expand(ctx, env("X", "secret:A", "Y", "secret:B", "Z", "secret:C"), secrets.Use{RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Env["X"] != "va" || got.Env["Y"] != "vb" || got.Env["Z"] != "vc" {
		t.Fatalf("%v", got.Env)
	}
	if f.calls("bitwarden") != 1 || f.calls("infisical") != 1 {
		t.Fatalf("calls: %v", f.resolves)
	}
}

func TestExpandMissingDropsVar(t *testing.T) {
	s, _ := newService(t, nil)
	got, err := s.Expand(context.Background(), env("GONE", "secret:NOPE", "PLAIN", "literal"), secrets.Use{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Env["GONE"]; ok {
		t.Fatalf("variable stays: %v", got.Env)
	}
	if got.Env["PLAIN"] != "literal" || !slices.Equal(got.Missing, []string{"NOPE"}) {
		t.Fatalf("%+v", got)
	}
}

func TestExpandLockedError(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if _, err := s.upsertBinding(ctx, "A", "bitwarden", "Dev/A", secrets.ActivityBind, secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	f.setState("bitwarden", secrets.StateLocked)
	_, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	var le *secrets.LockedError
	if !errors.As(err, &le) || !errors.Is(err, secrets.ErrSourceLocked) {
		t.Fatalf("got %v", err)
	}
	if !slices.Equal(le.Sources, []string{"bitwarden"}) || !slices.Equal(le.Names, []string{"A"}) {
		t.Fatalf("%+v", le)
	}
	// An auth_required answer from a ready source is the same fault.
	f.setState("bitwarden", secrets.StateReady)
	f.sources["bitwarden"].auth = true
	if _, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{}); !errors.Is(err, secrets.ErrSourceLocked) {
		t.Fatalf("auth_required: got %v", err)
	}
}

func TestExpandBareNameDoesNotExpand(t *testing.T) {
	s, _ := newService(t, nil)
	if err := s.dir.Set("TOKEN", "sk-1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Expand(context.Background(), env("A", "TOKEN"), secrets.Use{})
	if err != nil || got.Env["A"] != "TOKEN" {
		t.Fatalf("%v %v", got.Env, err)
	}
}

func TestSaveTrebiDropsBinding(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	b, err := saveB(ctx, s, "A", SaveIn{Value: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != secrets.SourceTrebi {
		t.Fatalf("%+v", b)
	}
	if len(s.Bindings(ctx, []string{"A"})) != 0 {
		t.Fatal("binding stays")
	}
	if v, err := s.dir.Get("A"); err != nil || v != "local" {
		t.Fatalf("file: %v %v", v, err)
	}
}

func TestSaveProviderSetsAndBinds(t *testing.T) {
	f := newFake("bitwarden")
	s, _ := newService(t, f)
	ctx := context.Background()
	b, err := saveB(ctx, s, "A", SaveIn{Value: "v1", Source: "bitwarden", Folder: "Dev", Field: "password"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != "bitwarden" || b.Ref != "Dev/A#password" || b.Revision != 1 {
		t.Fatalf("%+v", b)
	}
	if f.sources["bitwarden"].items["Dev/A#password"] != "v1" {
		t.Fatal("provider has no value")
	}
	if s.dir.Has("A") {
		t.Fatal("a file stays")
	}
	b, err = saveB(ctx, s, "A", SaveIn{Value: "v2", Source: "bitwarden", Ref: "Dev/A#password"})
	if err != nil || b.Revision != 2 || f.sources["bitwarden"].items["Dev/A#password"] != "v2" {
		t.Fatalf("update: %+v %v", b, err)
	}
	if _, err := s.Save(ctx, "A", SaveIn{Source: "bitwarden"}, Actor{}); !errors.Is(err, ErrNeedValue) {
		t.Fatalf("no value: %v", err)
	}
	if _, err := s.Save(ctx, "A", SaveIn{Value: "x", Source: "nope"}, Actor{}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source: %v", err)
	}
}

func TestBindRemovesFile(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.dir.Set("A", "local"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/Gone", secrets.Use{}); !errors.Is(err, ErrNoItem) {
		t.Fatalf("missing item: %v", err)
	}
	if !s.dir.Has("A") {
		t.Fatal("a failed bind removed the file")
	}
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	if s.dir.Has("A") {
		t.Fatal("the file stays")
	}
	got, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	if err != nil || got.Env["X"] != "va" {
		t.Fatalf("%v %v", got.Env, err)
	}
}

func TestListFilters(t *testing.T) {
	f := newFake("bitwarden")
	s, _ := newService(t, f)
	ctx := context.Background()
	for i := range 30 {
		if err := s.dir.Set(fmt.Sprintf("N%02d", i), "v"); err != nil {
			t.Fatal(err)
		}
	}
	f.set("bitwarden", "Dev/Github Fritz#password", "x")
	f.set("bitwarden", "Dev/api/Sling#password", "x")
	f.set("bitwarden", "Ops/Fly#password", "x")
	for name, ref := range map[string]string{"GH": "Dev/Github Fritz#password", "SL": "Dev/api/Sling#password", "FLY": "Ops/Fly#password"} {
		if err := s.Bind(ctx, name, "bitwarden", ref, secrets.Use{}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(ctx, secrets.Filter{}, Actor{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 25 || page.Total != 33 || page.Next == "" {
		t.Fatalf("default: %d items, total %d, next %q", len(page.Items), page.Total, page.Next)
	}
	page2, err := s.List(ctx, secrets.Filter{Page: page.Next}, Actor{})
	if err != nil || len(page2.Items) != 8 || page2.Next != "" || page2.Items[0].Name <= page.Items[24].Name {
		t.Fatalf("page 2: %d items, next %q, err %v", len(page2.Items), page2.Next, err)
	}
	if page, _ = s.List(ctx, secrets.Filter{Limit: 500}, Actor{}); len(page.Items) != 33 {
		t.Fatalf("limit 500: %d", len(page.Items))
	}
	if page, _ = s.List(ctx, secrets.Filter{Limit: 5}, Actor{}); len(page.Items) != 5 {
		t.Fatalf("limit 5: %d", len(page.Items))
	}
	if page, _ = s.List(ctx, secrets.Filter{Query: "gh"}, Actor{}); len(page.Items) != 1 || page.Items[0].Name != "GH" || page.Total != 1 {
		t.Fatalf("query: %+v", page)
	}
	if page, _ = s.List(ctx, secrets.Filter{Query: "n1"}, Actor{}); page.Total != 10 {
		t.Fatalf("query case: total %d", page.Total)
	}
	if page, _ = s.List(ctx, secrets.Filter{Source: "bitwarden"}, Actor{}); page.Total != 3 || page.Items[0].SourceTitle != "BITWARDEN" {
		t.Fatalf("source: %+v", page)
	}
	if page, _ = s.List(ctx, secrets.Filter{Source: secrets.SourceTrebi}, Actor{}); page.Total != 30 {
		t.Fatalf("trebi source: %d", page.Total)
	}
	if page, _ = s.List(ctx, secrets.Filter{Folder: "Dev"}, Actor{}); page.Total != 2 {
		t.Fatalf("folder prefix: %d", page.Total)
	}
	if page, _ = s.List(ctx, secrets.Filter{Folder: "Dev/api"}, Actor{}); page.Total != 1 {
		t.Fatalf("folder: %d", page.Total)
	}
}

func TestListBadCursor(t *testing.T) {
	s, _ := newService(t, nil)
	_, err := s.List(context.Background(), secrets.Filter{Page: "!!not base64!!"}, Actor{})
	if !errors.Is(err, secrets.ErrBadPage) {
		t.Fatalf("got %v", err)
	}
	if _, _, err := s.Activity(context.Background(), "", "", 0, "!!"); !errors.Is(err, secrets.ErrBadPage) {
		t.Fatalf("activity: %v", err)
	}
}

func TestListManagedOnly(t *testing.T) {
	s, _ := newService(t, nil)
	ctx := context.Background()
	for _, n := range []string{"harness.claude.ANTHROPIC_API_KEY", "cloud_device_key", "MINE"} {
		if err := s.dir.Set(n, "v"); err != nil {
			t.Fatal(err)
		}
	}
	page, _ := s.List(ctx, secrets.Filter{}, Actor{})
	if page.Total != 1 || page.Items[0].Name != "MINE" {
		t.Fatalf("unmanaged: %+v", page)
	}
	page, _ = s.List(ctx, secrets.Filter{Managed: true}, Actor{})
	if page.Total != 2 || page.Items[0].Owner == nil {
		t.Fatalf("managed: %+v", page)
	}
}

func TestListUsedByAndLastUsed(t *testing.T) {
	s, _ := newService(t, nil)
	ctx := context.Background()
	if err := s.dir.Set("A", "v"); err != nil {
		t.Fatal(err)
	}
	s.SetJobs(fakeJobs{"A": {{Name: "j1"}, {Name: "j2"}}})
	if _, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	page, _ := s.List(ctx, secrets.Filter{}, Actor{})
	if it := page.Items[0]; it.UsedBy != 2 || it.LastUsed == nil {
		t.Fatalf("%+v", it)
	}
}

func TestExpandNoActivityWritesNoRow(t *testing.T) {
	s, _ := newService(t, nil)
	ctx := context.Background()
	if err := s.dir.Set("A", "value-12345"); err != nil {
		t.Fatal(err)
	}
	x, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{RunID: "r1", NoActivity: true})
	if err != nil || x.Used["A"] != "value-12345" {
		t.Fatalf("%+v %v", x, err)
	}
	acts, _, err := s.Activity(ctx, "", "A", 0, "")
	if err != nil || len(acts) != 0 {
		t.Fatalf("activity %+v %v", acts, err)
	}
}

func TestActivityNoValue(t *testing.T) {
	f := newFake("bitwarden")
	s, _ := newService(t, f)
	ctx := context.Background()
	const secretValue = "hunter2-very-secret"
	if _, err := s.Save(ctx, "A", SaveIn{Value: secretValue, Source: "bitwarden", Folder: "Dev"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(ctx, "B", SaveIn{Value: secretValue}, Actor{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Expand(ctx, env("X", "secret:A", "Y", "secret:B"), secrets.Use{RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete(ctx, "B", false, Actor{}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.st.DB().Query(`SELECT * FROM secret_activity`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	n := 0
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for _, v := range vals {
			if strings.Contains(v.String, secretValue) {
				t.Fatalf("value in a column: %v", vals)
			}
		}
		n++
	}
	if n != 5 {
		t.Fatalf("rows: got %d want 5", n)
	}
	acts, next, err := s.Activity(ctx, "", "A", 0, "")
	if err != nil || next != "" || len(acts) != 2 || acts[0].Kind != secrets.ActivityRead || acts[0].RunID != "r1" {
		t.Fatalf("%+v %q %v", acts, next, err)
	}
	acts, next, err = s.Activity(ctx, "", "", 2, "")
	if err != nil || len(acts) != 2 || next == "" {
		t.Fatalf("page: %+v %q %v", acts, next, err)
	}
	more, _, err := s.Activity(ctx, "", "", 100, next)
	if err != nil || len(more) != 3 {
		t.Fatalf("next page: %d %v", len(more), err)
	}
}

func TestStatus(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	if err := s.dir.Set("B", "v"); err != nil {
		t.Fatal(err)
	}
	f.setState("bitwarden", secrets.StateLocked)
	st, missing, err := s.Status(ctx, []string{"A", "B", "C"})
	if err != nil || st["A"] != secrets.StateLocked || st["B"] != secrets.StateReady || !slices.Equal(missing, []string{"C"}) {
		t.Fatalf("%v %v %v", st, missing, err)
	}
}

func TestCacheHitWithinTTL(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	before := f.calls("bitwarden")
	for range 2 {
		got, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
		if err != nil || got.Env["X"] != "va" {
			t.Fatalf("%v %v", got.Env, err)
		}
	}
	if n := f.calls("bitwarden") - before; n != 1 {
		t.Fatalf("provider calls: got %d want 1", n)
	}
}

func TestCacheExpires(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, clk := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	before := f.calls("bitwarden")
	_, _ = s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	clk.add(61 * time.Second)
	f.set("bitwarden", "Dev/A", "vb")
	got, _ := s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	if got.Env["X"] != "vb" || f.calls("bitwarden")-before != 2 {
		t.Fatalf("%v, calls %d", got.Env, f.calls("bitwarden")-before)
	}
}

func TestCacheForgetOnSave(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	if _, err := s.Save(ctx, "A", SaveIn{Value: "new", Source: "bitwarden", Ref: "Dev/A"}, Actor{}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	if got.Env["X"] != "new" {
		t.Fatalf("stale value %q", got.Env["X"])
	}
	s.Forget("bitwarden", "Dev/A")
	if _, ok := s.cached("bitwarden", "Dev/A"); ok {
		t.Fatal("ref stays in the cache")
	}
}

func TestCacheForgetOnLock(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	if _, ok := s.cached("bitwarden", "Dev/A"); !ok {
		t.Fatal("no cache entry")
	}
	s.Forget("bitwarden")
	if _, ok := s.cached("bitwarden", "Dev/A"); ok {
		t.Fatal("the source stays in the cache")
	}
	// auth_required from the provider also drops the cache.
	_, _ = s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	f.sources["bitwarden"].auth = true
	s.Forget("bitwarden")
	if _, err := s.Expand(ctx, env("X", "secret:A"), secrets.Use{}); !errors.Is(err, secrets.ErrSourceLocked) {
		t.Fatalf("got %v", err)
	}
}

func TestCacheTTLZero(t *testing.T) {
	f := newFake("bitwarden")
	f.sources["bitwarden"].src.CacheSeconds = 0
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	before := f.calls("bitwarden")
	for range 3 {
		_, _ = s.Expand(ctx, env("X", "secret:A"), secrets.Use{})
	}
	if n := f.calls("bitwarden") - before; n != 3 {
		t.Fatalf("provider calls: got %d want 3", n)
	}
}

func TestPeek(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	s, _ := newService(t, f)
	ctx := context.Background()
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatal(err)
	}
	if err := s.dir.Set("B", "vb"); err != nil {
		t.Fatal(err)
	}
	f.setState("bitwarden", secrets.StateLocked)
	got := s.Peek(ctx, []string{"A", "B", "C"})
	if got["A"] != "A@1" || got["B"] != "vb" || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func (f *fakeProvider) setFolders(source string, folders ...string) {
	f.mu.Lock()
	f.sources[source].src.Folders = folders
	f.mu.Unlock()
}

func TestFoldersLimitBindAndResolve(t *testing.T) {
	f := newFake("bitwarden")
	f.set("bitwarden", "Dev/A", "va")
	f.set("bitwarden", "Private/B", "vb")
	s, _ := newService(t, f)
	ctx := context.Background()

	// Empty Folders means no check.
	if err := s.Bind(ctx, "B", "bitwarden", "Private/B", secrets.Use{}); err != nil {
		t.Fatalf("no folder list: %v", err)
	}
	f.setFolders("bitwarden", "Dev")
	if err := s.Bind(ctx, "C", "bitwarden", "Private/B", secrets.Use{}); !errors.Is(err, ErrFolderShared) {
		t.Fatalf("bind outside: %v", err)
	}
	if err := s.Bind(ctx, "A", "bitwarden", "Dev/A", secrets.Use{}); err != nil {
		t.Fatalf("bind inside: %v", err)
	}
	// B stays bound to a folder that Trebi can no longer reach.
	before := f.calls("bitwarden")
	got, err := s.Expand(ctx, map[string]string{"X": "secret:A", "Y": "secret:B"}, secrets.Use{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Env["X"] != "va" {
		t.Fatalf("inside ref: %v", got.Env)
	}
	if _, ok := got.Env["Y"]; ok || !slices.Contains(got.Missing, "B") {
		t.Fatalf("outside ref must be missing: %v %v", got.Env, got.Missing)
	}
	if f.calls("bitwarden")-before > 1 {
		t.Fatal("the outside ref reached the provider")
	}
	if _, err := s.Save(ctx, "D", SaveIn{Value: "v", Source: "bitwarden", Folder: "Private"}, Actor{}); !errors.Is(err, ErrFolderShared) {
		t.Fatalf("save outside: %v", err)
	}
}

// saveB saves as the user and returns the binding.
func saveB(ctx context.Context, s *Service, name string, in SaveIn) (secrets.Binding, error) {
	o, err := s.Save(ctx, name, in, Actor{})
	return o.Binding, err
}

func env(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func newService(t *testing.T, p Provider) (*Service, *clock) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := New(st, secrets.Dir(t.TempDir()), p, nil)
	clk := &clock{t: time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)}
	s.now = clk.now
	return s, clk
}

func newFake(ids ...string) *fakeProvider {
	f := &fakeProvider{sources: map[string]*fakeSource{}, resolves: map[string]int{}}
	for _, id := range ids {
		f.sources[id] = &fakeSource{
			src:   secrets.Source{ID: id, Title: strings.ToUpper(id), Kind: secrets.KindConnector, State: secrets.StateReady, CacheSeconds: 60},
			items: map[string]string{},
		}
	}
	return f
}

func TestValuesNeverLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s, _ := newService(t, nil)
	if err := s.dir.Set("API_KEY", "sk-secret-value-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.dir.Set("OTHER", "second-value-22"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Values(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"second-value-22", "sk-secret-value-1"}) {
		t.Fatalf("values = %v", got)
	}
	if strings.Contains(buf.String(), "secret-value") || strings.Contains(buf.String(), "second-value") {
		t.Fatalf("a value is in the log: %s", buf.String())
	}
}
