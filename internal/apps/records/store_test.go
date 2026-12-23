package records

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"
)

const storeSpec = `{
  "car":{"fields":{"name":{"type":"text","required":true}}},
  "service":{"title":"kind","sort":"-done_on","fields":{
    "car":{"type":"link","to":"car"},
    "tire":{"type":"link","to":"car","on_remove":"clear"},
    "kind":{"type":"choice","options":["Oil","Tires"],"default":"Oil"},
    "note":{"type":"text"},
    "story":{"type":"long_text"},
    "km":{"type":"number","max":100000,"decimals":0},
    "cost":{"type":"money","currency":"BRL"},
    "done_on":{"type":"date"},
    "at":{"type":"datetime"},
    "took":{"type":"duration"},
    "paid":{"type":"yes_no"},
    "tags":{"type":"tags"},
    "next":{"type":"repeat"}
  }}}`

// rig is a store on a new file with the types of storeSpec.
type rig struct {
	t  *testing.T
	s  *Store
	at Target
}

func (r rig) add(typ, id, raw string) core.RecordItem {
	r.t.Helper()
	item, err := r.s.Add(context.Background(), r.at, typ, core.RecordWrite{ID: id, Fields: fields(r.t, raw)})
	if err != nil {
		r.t.Fatal(err)
	}
	return item
}

func (r rig) list(query string) (core.RecordPage, error) {
	r.t.Helper()
	v, err := url.ParseQuery(query)
	if err != nil {
		r.t.Fatal(err)
	}
	q, err := ParseQuery(v)
	if err != nil {
		return core.RecordPage{}, err
	}
	return r.s.List(context.Background(), r.at, "service", q)
}

func TestStoreAddGetChangeRemove(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	a := r.add("service", "", `{"note":" first ","km":"45200","cost":"320.50","paid":"yes","tags":"a,b","took":"1h30m"}`)
	if !strings.HasPrefix(a.ID, "rec_") || a.Revision != 1 || a.Title != "Oil" || a.CreatedAt == "" || a.CreatedAt != a.UpdatedAt {
		t.Fatalf("add %+v", a)
	}
	const want = `{"at":null,"car":null,"cost":320.5,"done_on":null,"kind":"Oil","km":45200,"next":null,"note":"first","paid":true,"story":null,"tags":["a","b"],"tire":null,"took":5400}`
	got, err := r.s.Get(ctx, r.at, "service", a.ID)
	if err != nil || wire(got) != want {
		t.Fatalf("get %s %v", wire(got), err)
	}
	b, err := r.s.Change(ctx, r.at, "service", a.ID, core.RecordWrite{Fields: fields(t, `{"note":null,"kind":"Tires"}`)})
	if err != nil || b.Revision != 2 || b.Title != "Tires" || string(b.Fields["note"]) != "null" || string(b.Fields["km"]) != "45200" {
		t.Fatalf("change %+v %v", b, err)
	}
	if _, err := r.s.Add(ctx, r.at, "service", core.RecordWrite{ID: a.ID}); !errors.Is(err, ErrIDTaken) {
		t.Fatalf("add again %v", err)
	}
	if out, err := r.s.Remove(ctx, r.at, "service", a.ID, nil); err != nil || !out.Removed {
		t.Fatalf("remove %+v %v", out, err)
	}
	if _, err := r.s.Get(ctx, r.at, "service", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after remove %v", err)
	}
	if _, err := r.s.Get(ctx, r.at, "boat", a.ID); !errors.Is(err, ErrNoType) {
		t.Fatalf("no type %v", err)
	}
}

func TestStoreRequired(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	_, err := r.s.Add(ctx, r.at, "car", core.RecordWrite{})
	if got := faultFields(err); got != "fields.name" {
		t.Fatal(got)
	}
	r.add("car", "c1", `{"name":"Civic"}`)
	_, err = r.s.Change(ctx, r.at, "car", "c1", core.RecordWrite{Fields: fields(t, `{"name":"  "}`)})
	if got := faultFields(err); got != "fields.name" {
		t.Fatal(got)
	}
}

func TestStoreInvalidFields(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	for raw, want := range map[string]string{
		`{"nope":1}`:                  "fields.nope",
		`{"km":1.5,"cost":"x"}`:       "fields.cost fields.km",
		`{"kind":"Glass"}`:            "fields.kind",
		`{"car":"c9"}`:                "fields.car",
		`{"done_on":"2026-02-30"}`:    "fields.done_on",
		`{"km":200000,"note":"fine"}`: "fields.km",
	} {
		_, err := r.s.Add(ctx, r.at, "service", core.RecordWrite{Fields: fields(t, raw)})
		if got := faultFields(err); got != want {
			t.Errorf("%s: %s, want %s", raw, got, want)
		}
	}
	for _, id := range []string{"aggregate", "export", "a b"} {
		_, err := r.s.Add(ctx, r.at, "service", core.RecordWrite{ID: id})
		if got := faultFields(err); got != "id" {
			t.Errorf("id %q: %s", id, got)
		}
	}
}

func TestStoreIfRevision(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	r.add("car", "c1", `{"name":"Civic"}`)
	two := int64(2)
	var rev *RevisionError
	_, err := r.s.Change(ctx, r.at, "car", "c1", core.RecordWrite{IfRevision: &two})
	if !errors.As(err, &rev) || rev.Revision != 1 {
		t.Fatalf("change %v", err)
	}
	if _, err := r.s.Remove(ctx, r.at, "car", "c1", &two); !errors.As(err, &rev) || rev.Revision != 1 {
		t.Fatalf("remove %v", err)
	}
	// Put: 0 adds, -1 replaces or adds, else the revision must match.
	if _, err := r.s.Put(ctx, r.at, "car", "c1", fields(t, `{"name":"Fit"}`), 0); !errors.As(err, &rev) || rev.Revision != 1 {
		t.Fatalf("put 0 %v", err)
	}
	if _, err := r.s.Put(ctx, r.at, "car", "c2", fields(t, `{"name":"Fit"}`), 1); !errors.As(err, &rev) || rev.Revision != 0 {
		t.Fatalf("put at a revision of no record %v", err)
	}
	r.add("service", "s1", `{"note":"n","km":1}`)
	got, err := r.s.Put(ctx, r.at, "service", "s1", fields(t, `{"km":2}`), 1)
	if err != nil || got.Revision != 2 || string(got.Fields["note"]) != "null" || string(got.Fields["kind"]) != "null" || string(got.Fields["km"]) != "2" {
		t.Fatalf("put replaces %s %v", wire(got), err)
	}
	if got, err := r.s.Put(ctx, r.at, "service", "s2", nil, anyRevision); err != nil || got.Revision != 1 {
		t.Fatalf("put adds %+v %v", got, err)
	}
}

func TestStoreLinkBlockAndClear(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	r.add("car", "c1", `{"name":"Civic"}`)
	r.add("car", "c2", `{"name":"Fit"}`)
	r.add("service", "s1", `{"car":"c1","tire":"c2"}`)
	var used *InUseError
	if _, err := r.s.Remove(ctx, r.at, "car", "c1", nil); !errors.As(err, &used) || *used != (InUseError{Type: "service", Field: "car", Count: 1}) {
		t.Fatalf("block %v", err)
	}
	if _, err := r.s.Remove(ctx, r.at, "car", "c2", nil); err != nil {
		t.Fatal(err)
	}
	got, err := r.s.Get(ctx, r.at, "service", "s1")
	if err != nil || string(got.Fields["tire"]) != "null" || got.Revision != 2 {
		t.Fatalf("clear %+v %v", got, err)
	}
}

func TestStoreListFilters(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.add("car", "c1", `{"name":"Civic"}`)
	r.add("service", "a", `{"car":"c1","tire":"c1","note":"Óleo novo","story":"x:y","km":10,"cost":5,"done_on":"2026-01-01","at":"2026-01-01T10:00:00Z","took":60,"paid":true,"tags":["red","blue"],"next":"FREQ=DAILY"}`)
	r.add("service", "b", `{"kind":"Tires","note":"brake","km":20,"cost":"7.5","done_on":"2026-02-01","at":"2026-02-01T10:00:00Z","took":120,"paid":false,"tags":["blue"]}`)
	r.add("service", "c", `{"kind":null}`)
	for where, want := range map[string]string{
		"id:eq:a": "a", "id:in:a|c": "a c", "car:eq:c1": "a", "car:ne:c1": "b c", "tire:empty:false": "a",
		"kind:eq:Tires": "b", "kind:in:Oil|Tires": "a b", "kind:empty:true": "c",
		"note:contains:ÓLEO": "a", "note:eq:brake": "b", "note:gt:b": "a b", "story:eq:x:y": "a",
		"km:eq:10": "a", "km:ne:10": "b c", "km:lt:20": "a", "km:lte:20": "a b", "km:gt:10": "b", "km:gte:10": "a b", "km:lt:999999": "a b",
		"cost:eq:7.50": "b", "cost:gt:5": "b", "done_on:lt:2026-02-01": "a", "done_on:gte:2026-02-01": "b",
		"at:eq:2026-01-01T07:00:00-03:00": "a", "took:gt:1m": "b", "paid:eq:yes": "a", "paid:eq:false": "b",
		"tags:has:red": "a", "tags:has:blue": "a b", "tags:empty:true": "c", "next:eq:FREQ=DAILY": "a",
		"created_at:gt:2000-01-01T00:00:00Z": "a b c", "updated_at:lt:2000-01-01T00:00:00Z": "",
	} {
		page, err := r.list("sort=id&where=" + url.QueryEscape(where))
		if err != nil || ids(page) != want {
			t.Errorf("%s: %q %v, want %q", where, ids(page), err, want)
		}
	}
	for search, want := range map[string]string{"óleo": "a", "X:Y": "a", "zzz": ""} {
		if page, err := r.list("q=" + url.QueryEscape(search)); err != nil || ids(page) != want {
			t.Errorf("q %s: %q %v", search, ids(page), err)
		}
	}
	var bad *QueryError
	for _, where := range []string{"tags:eq:red", "km:has:1", "km:contains:1", "km:eq:x", "note:empty:maybe", "note:like:a", "note"} {
		if _, err := r.list("where=" + url.QueryEscape(where)); !errors.As(err, &bad) {
			t.Errorf("%s: %v", where, err)
		}
	}
}

func TestStoreListSortAndCursor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for id, raw := range map[string]string{
		"a": `{"done_on":"2026-03-01","km":1}`, "b": `{"done_on":"2026-02-01","km":2}`, "c": `{"done_on":"2026-02-01","km":1}`,
		"d": `{"km":3}`, "e": `{}`, "f": `{"done_on":"2026-01-01"}`,
	} {
		r.add("service", id, raw)
	}
	for sort, want := range map[string]string{"": "a b c f d e", "done_on,-km": "d e f b c a", "km,-done_on": "f e a c b d", "-id": "f e d c b a"} {
		var got []string
		cursor := ""
		for range 10 {
			page, err := r.list("limit=1&sort=" + sort + "&cursor=" + cursor)
			if err != nil {
				t.Fatal(sort, err)
			}
			got = append(got, ids(page))
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("sort %q: %v, want %s", sort, got, want)
		}
	}
	first, err := r.list("limit=3")
	if err != nil {
		t.Fatal(err)
	}
	r.add("service", "0new", `{"done_on":"2026-04-01"}`)
	r.add("service", "znew", `{"done_on":"2025-01-01"}`)
	rest, err := r.list("cursor=" + first.NextCursor)
	if err != nil || ids(first)+" "+ids(rest) != "a b c f znew d e" {
		t.Fatalf("with new rows: %q %q %v", ids(first), ids(rest), err)
	}
	var bad *QueryError
	for _, q := range []string{"sort=km&cursor=" + first.NextCursor, "where=km:eq:1&cursor=" + first.NextCursor, "cursor=abc", "sort=nope", "sort=a,b,c,d", "limit=501"} {
		if _, err := r.list(q); !errors.As(err, &bad) {
			t.Errorf("%s: %v", q, err)
		}
	}
}

func TestStoreListCount(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, raw := range []string{`{"km":1}`, `{"km":2}`, `{"km":3}`} {
		r.add("service", "", raw)
	}
	page, err := r.list("where=km:gt:1&limit=1&count=1")
	if err != nil || page.Total == nil || *page.Total != 2 || len(page.Items) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	counts, err := r.s.Counts(context.Background(), r.at)
	if err != nil || counts["service"] != 3 || counts["car"] != 0 {
		t.Fatal(counts, err)
	}
}

func TestStoreAggregate(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.add("service", "a", `{"done_on":"2026-11-01","cost":"320.50","km":1,"took":10}`) // a Sunday
	r.add("service", "b", `{"done_on":"2026-11-02","cost":"319.50","km":2,"took":20}`) // a Monday
	r.add("service", "c", `{"done_on":"2026-12-08","cost":"1"}`)
	for query, want := range map[string]string{
		"group=done_on:month&measure=sum(cost)&measure=count":                                                      `{"groups":[{"key":{"done_on":"2026-11"},"values":{"count":2,"sum(cost)":640}},{"key":{"done_on":"2026-12"},"values":{"count":1,"sum(cost)":1}}],"truncated":false}`,
		"group=done_on:week&measure=count&limit=2":                                                                 `{"groups":[{"key":{"done_on":"2026-10-26"},"values":{"count":1}},{"key":{"done_on":"2026-11-02"},"values":{"count":1}}],"truncated":true}`,
		"measure=avg(cost)&measure=max(cost)&measure=avg(km)&measure=sum(took)&measure=min(done_on)&where=km:gt:0": `{"groups":[{"key":{},"values":{"avg(cost)":320,"avg(km)":1.5,"max(cost)":320.5,"min(done_on)":"2026-11-01","sum(took)":30}}],"truncated":false}`,
		"measure=sum(cost)&where=km:gt:9":                                                                          `{"groups":[{"key":{},"values":{"sum(cost)":null}}],"truncated":false}`,
	} {
		v, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		q, err := ParseAggQuery(v)
		if err != nil {
			t.Fatal(query, err)
		}
		out, err := r.s.Aggregate(context.Background(), r.at, "service", q)
		raw, _ := json.Marshal(out)
		if err != nil || string(raw) != want {
			t.Errorf("%s: %s %v", query, raw, err)
		}
	}
}

func TestStoreSQLNames(t *testing.T) {
	t.Parallel()
	r, ctx := newRig(t), context.Background()
	const name = `km" FROM car; --`
	var bad *QueryError
	for _, q := range []Query{{Where: []Cond{{name, OpEq, "1"}}}, {Sort: []SortKey{{Field: name}}}} {
		if _, err := r.s.List(ctx, r.at, "service", q); !errors.As(err, &bad) {
			t.Errorf("list %+v: %v", q, err)
		}
	}
	for _, q := range []AggQuery{
		{Group: []Bucket{{Field: name}}, Measures: []Measure{{Func: "count"}}},
		{Measures: []Measure{{"sum", name}}},
	} {
		if _, err := r.s.Aggregate(ctx, r.at, "service", q); !errors.As(err, &bad) {
			t.Errorf("aggregate %+v: %v", q, err)
		}
	}
}

func TestPoolRefusesLinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	other := filepath.Join(t.TempDir(), "other.db")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewPool()
	t.Cleanup(p.CloseAll)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := filepath.Join(t.TempDir(), "app.db")
		if err := os.Symlink(other, path+suffix); err != nil {
			t.Fatal(err)
		}
		_, err := p.Open(ctx, path)
		_, _, readErr := NewMigrator(p).Applied(ctx, path)
		if !errors.Is(err, errLinked) || !errors.Is(readErr, errLinked) {
			t.Errorf("app.db%s: %v %v", suffix, err, readErr)
		}
	}
	// A link in place of the data folder.
	target, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(filepath.Join(target, "app.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, data); err != nil {
		t.Fatal(err)
	}
	_, err := p.Open(ctx, filepath.Join(data, "app.db"))
	_, _, readErr := NewMigrator(p).Applied(ctx, filepath.Join(data, "app.db"))
	if !errors.Is(err, errLinked) || !errors.Is(readErr, errLinked) {
		t.Errorf("a linked folder: %v %v", err, readErr)
	}
	if raw, err := os.ReadFile(other); err != nil || len(raw) != 0 {
		t.Fatal("the other file changed", err)
	}
}

func newRig(t *testing.T) rig {
	t.Helper()
	at := Target{ArtifactID: "a1", Path: filepath.Join(t.TempDir(), "app.db"), Spec: spec(t, storeSpec)}
	if err := Prepare(context.Background(), at.Path, at.Spec); err != nil {
		t.Fatal(err)
	}
	p := NewPool()
	t.Cleanup(p.CloseAll)
	return rig{t, NewStore(p), at}
}

func fields(t *testing.T, raw string) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func ids(p core.RecordPage) string {
	out := make([]string, len(p.Items))
	for i, it := range p.Items {
		out[i] = it.ID
	}
	return strings.Join(out, " ")
}

func wire(it core.RecordItem) string {
	raw, _ := json.Marshal(it.Fields)
	return string(raw)
}

// faultFields are the fields that an InvalidError names.
func faultFields(err error) string {
	var inv *core.InvalidError
	if !errors.As(err, &inv) {
		return "not invalid: " + errorText(err)
	}
	var out []string
	for _, f := range inv.Fields {
		out = append(out, f.Field)
	}
	return strings.Join(out, " ")
}

func errorText(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}
