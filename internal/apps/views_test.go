package apps

import (
	"slices"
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
