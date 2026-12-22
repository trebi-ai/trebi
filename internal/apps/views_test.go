package apps

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trebi-ai/trebi-artifacts/elements"
)

// carManifest is the car care app: records and views, with no page of its own.
const carManifest = `{"schema":"trebi-app/1","kind":"app","title":"Car care",
  "records":{
    "car":{"title":"name","fields":{"name":{"type":"text","required":true},"photo":{"type":"image"}}},
    "service":{"fields":{"kind":{"type":"choice","options":["Oil change","Battery"],"required":true},"car":{"type":"link","to":"car"},
      "done_on":{"type":"date"},"status":{"type":"choice","options":["Planned","Done"]},"cost":{"type":"money","currency":"BRL"},"note":{"type":"long_text"}}}},
  "views":[
    {"name":"History","type":"list","record":"service","sort":"-done_on"},
    {"name":"Cars","type":"gallery","record":"car","image":"photo"},
    {"name":"Schedule","type":"calendar","record":"service","date":"done_on"},
    {"name":"Status","type":"board","record":"service","column":"status","where":{"done_on":{"gte":"2026-11-01"}}},
    {"name":"Spend","type":"chart","record":"service","x":"done_on:month","y":"sum(cost)","kpis":[{"label":"Services","value":"count()"}]},
    {"name":"New service","type":"form","record":"service","fields":["car",{"name":"cost","label":"Price"}]},
    {"name":"Map","type":"custom","element":"car-map","module":"web/map.js"}]}`

func TestLoadViewCatalog(t *testing.T) {
	t.Parallel()
	viewCatalog(t)
	empty, err := elements.New(fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadViewCatalog(empty); !errors.Is(err, elements.ErrNotFound) {
		t.Fatalf("a library with no kit: %v", err)
	}
}

func TestCheckViews(t *testing.T) {
	t.Parallel()
	c := viewCatalog(t)
	bundle := fstest.MapFS{"web/map.js": {}, "map.js": {}}
	m, errs := ParseManifest([]byte(carManifest))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if errs := c.CheckViews(m.Views, m.Records, bundle); len(errs) > 0 {
		t.Fatalf("the car care views: %v", errs)
	}
	for name, tc := range map[string]struct {
		view  string
		field string
	}{
		"unknown type":        {`{"name":"A","type":"tree","record":"car"}`, "type"},
		"no name":             {`{"type":"list","record":"car"}`, "name"},
		"unknown key":         {`{"name":"A","type":"list","record":"car","colour":"red"}`, "colour"},
		"wrong value":         {`{"name":"A","type":"chart","record":"service","x":"done_on","y":"median(cost)"}`, "y"},
		"duplicate id":        {`{"name":"History","type":"list","record":"car"}`, "id"},
		"unknown record":      {`{"name":"A","type":"list","record":"boat"}`, "record"},
		"unknown sort field":  {`{"name":"A","type":"list","record":"car","sort":"-age"}`, "sort"},
		"unknown column":      {`{"name":"A","type":"list","record":"car","columns":["name",{"field":"age"}]}`, "columns"},
		"group with columns":  {`{"name":"A","type":"list","record":"car","columns":["name"],"group":"name"}`, "group"},
		"unknown where field": {`{"name":"A","type":"list","record":"car","where":{"age":1}}`, "where"},
		"date is no date":     {`{"name":"A","type":"calendar","record":"service","date":"cost"}`, "date"},
		"column is no choice": {`{"name":"A","type":"board","record":"service","column":"done_on"}`, "column"},
		"image is no image":   {`{"name":"A","type":"gallery","record":"car","image":"name"}`, "image"},
		"sum of a choice":     {`{"name":"A","type":"chart","record":"service","x":"done_on","y":"sum(kind)"}`, "y"},
		"month of a choice":   {`{"name":"A","type":"chart","record":"service","x":"kind:month","y":"count()"}`, "x"},
		"tile of no field":    {`{"name":"A","type":"chart","record":"service","x":"done_on","y":"count()","kpis":[{"value":"sum(age)"}]}`, "kpis"},
		"form of no field":    {`{"name":"A","type":"form","record":"car","fields":["id"]}`, "fields"},
		"kit element":         {`{"name":"A","type":"custom","element":"t-map","module":"web/map.js"}`, "element"},
		"element with no -":   {`{"name":"A","type":"custom","element":"map","module":"web/map.js"}`, "element"},
		"module out of web":   {`{"name":"A","type":"custom","element":"car-map","module":"map.js"}`, "module"},
		"module not there":    {`{"name":"A","type":"custom","element":"car-map","module":"web/none.js"}`, "module"},
	} {
		var v ViewSpec
		if err := v.UnmarshalJSON([]byte(tc.view)); err != nil {
			t.Fatal(err)
		}
		views := append(slices.Clone(m.Views), v)
		errs := c.CheckViews(views, m.Records, bundle)
		if want := []string{"manifest.views[7]." + tc.field}; !slices.Equal(fieldNames(errs), want) {
			t.Errorf("%s: %v, want %v", name, errs, want)
		}
	}
}

func TestCheckPages(t *testing.T) {
	t.Parallel()
	c := viewCatalog(t)
	for name, tc := range map[string]struct{ page, want string }{
		"car care page": {`<t-app title="Car care" nav='[{"id":"history","label":"History"}]'><t-action slot="actions" href="#/history/new" onclick="x()">Add</t-action>
			<t-list records="service" meta-fields='["car"]' data-view="history"></t-list><t-table records="service" columns="done_on,cost"></t-table><t-param name="p"></t-param></t-app>`, ""},
		"no kit tag":            {`<h1>Notes</h1><script>"<t-foo>"</script>`, ""},
		"unknown tag":           {"<p>\n<t-foo></t-foo>", "<t-foo> line 2: is not an element of the kit"},
		"unknown attribute":     {`<t-list colour="red"></t-list>`, "<t-list> line 1: has no attribute colour"},
		"bad JSON":              {`<t-table columns='[{"field":'></t-table>`, "<t-table> line 1: columns is not valid JSON"},
		"JSON of another shape": {`<t-app nav='[{"id":"a"}]'></t-app>`, "<t-app> line 1: nav is not valid"},
		"chart spec":            {`<t-chart spec='{"mark":"pie3d"}'></t-chart>`, "<t-chart> line 1: spec is not valid"},
	} {
		errs := c.CheckPages(fstest.MapFS{"web/index.html": {Data: []byte(tc.page)}, "notes.html": {Data: []byte("<t-foo>")}}, "web/")
		switch {
		case tc.want == "" && len(errs) > 0:
			t.Errorf("%s: %v", name, errs)
		case tc.want != "" && (len(errs) != 1 || errs[0].Field != "web/index.html" || !strings.HasPrefix(errs[0].Message, tc.want)):
			t.Errorf("%s: %v, want %q", name, errs, tc.want)
		}
	}
}

func TestCatalogMarkdown(t *testing.T) {
	t.Parallel()
	c := viewCatalog(t)
	md := c.Markdown()
	for _, e := range c.listing.Elements {
		if n := bytes.Count(md, []byte("\n- `"+e.Tag+"`: ")); n != 1 {
			t.Errorf("%s has %d lines", e.Tag, n)
		}
	}
	for _, v := range c.listing.Views {
		if n := bytes.Count(md, []byte("\n- `"+v.Type+"`: ")); n != 1 {
			t.Errorf("%s has %d lines", v.Type, n)
		}
	}
}

func viewCatalog(t *testing.T) *ViewCatalog {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadViewCatalog(lib)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
