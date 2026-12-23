package apps

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

// designsManifest is the app description of the brief.
const designsManifest = `{"schema":"trebi-app/1","kind":"app","title":"Designs",
  "description":"Furniture designs in 3D, with sizes, cut lists and parts",
  "entry":"web/index.html",
  "runtime":{"uv":{"python":"3.12"}},
  "tools":[{"name":"designs","script":"designs","description":"Make, check and build a design"}],
  "service":null,
  "data":{"database":"app.db","serve":["designs/"]},
  "access":"private_network","skill":"skill/",
  "capabilities":{"connectors":{"read":[],"write":[]},"ask":false},
  "secrets":[]}`

// pulseManifest is an app description with a service.
const pulseManifest = `{"schema":"trebi-app/1","kind":"app","title":"Pulse",
  "description":"Counts the pulses of the day","entry":"web/index.html",
  "runtime":{"uv":{"python":"3.12"}},
  "service":{"script":"pulse","start":"always","restart":"on-failure","health":"/healthz","routes":["/api/"]},
  "data":{"database":"app.db","serve":["out/"]},"access":"local","skill":"skill/",
  "capabilities":{"ask":true},"secrets":["PULSE_KEY"]}`

// pageManifest is an app description of a page with no tool and no service.
const pageManifest = `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html",
  "capabilities":{"db":{"collections":{"notes":{"scope":"viewer"}}}}}`

func TestParseManifest(t *testing.T) {
	t.Parallel()
	m, errs := ParseManifest([]byte(designsManifest))
	if len(errs) > 0 {
		t.Fatalf("the manifest of the brief: %v", errs)
	}
	if m.Schema != core.AppSchema || m.Kind != "app" || m.Title != "Designs" || m.Entry != "web/index.html" || m.WebRoot() != "web/" ||
		!m.HasCode() || m.python() != "3.12" || len(m.Tools) != 1 || m.Tools[0].Name != "designs" || m.Tools[0].Script != "designs" ||
		m.Tools[0].Description != "Make, check and build a design" || m.Service != nil || m.Data.Database != "app.db" ||
		!slices.Equal(m.Data.Serve, []string{"designs/"}) || m.Access != AccessPrivateNetwork || m.Skill != "skill/" || m.Capabilities.Ask {
		t.Fatalf("manifest %+v", m)
	}

	m, errs = ParseManifest([]byte(pageManifest))
	if len(errs) > 0 || m.HasCode() || m.WebRoot() != "" || m.Access != AccessLocal || m.Skill != "skill/" || m.Data.Database != "app.db" || m.Service != nil {
		t.Fatalf("defaults of a page app: %+v %v", m, errs)
	}

	m, errs = ParseManifest([]byte(carManifest))
	if len(errs) > 0 || m.Entry != "" || !m.HasViewsPage() || len(m.Views) != 7 || !strings.Contains(string(m.Views[0].Raw), `"sort":"-done_on"`) {
		t.Fatalf("views with no entry: %+v %v", m, errs)
	}
	row, err := json.Marshal(m)
	if err != nil || !strings.Contains(string(row), `"sort":"-done_on"`) {
		t.Fatalf("the row lost the keys of a view: %s %v", row, err)
	}
	if _, errs = ParseManifest([]byte(withManifest(t, carManifest, func(v map[string]any) { delete(v, "views") }))); !slices.Equal(fieldNames(errs), []string{"manifest.entry"}) {
		t.Fatalf("no entry and no views: %v", errs)
	}

	m, errs = ParseManifest([]byte(pulseManifest))
	// idle_stop belongs to start on_demand: a service that starts always has none.
	if svc := m.Service; len(errs) > 0 || svc == nil || svc.Start != StartAlways || svc.IdleStop != 0 ||
		svc.Restart != RestartOnFailure || svc.Health != "/healthz" || !slices.Equal(svc.Routes, []string{"/api/"}) ||
		!m.Capabilities.Ask || !slices.Equal(m.Secrets, []string{"PULSE_KEY"}) {
		t.Fatalf("defaults of a service: %+v %v", m, errs)
	}
	// The row of an app holds the description as JSON. It must read the same again, for each start mode.
	for _, tc := range []struct {
		start string
		idle  time.Duration
	}{{string(StartAlways), 0}, {string(StartOnDemand), 30 * time.Minute}, {"", 30 * time.Minute}} {
		raw := withManifest(t, pulseManifest, func(v map[string]any) { v["service"].(map[string]any)["start"] = tc.start })
		m, errs = ParseManifest([]byte(raw))
		if svc := m.Service; len(errs) > 0 || svc.IdleStop != Duration(tc.idle) {
			t.Fatalf("start %q: idle_stop %s (err %v)", tc.start, time.Duration(svc.IdleStop), errs)
		}
		encoded, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		again, errs := ParseManifest(encoded)
		if svc := again.Service; len(errs) > 0 || svc.IdleStop != m.Service.IdleStop || svc.Start != m.Service.Start {
			t.Fatalf("start %q: the row reads the description again as %+v (err %v)", tc.start, svc, errs)
		}
	}

	// A duration that the manifest sets by hand stays, and it survives the JSON form of the row.
	hand := withManifest(t, designsManifest, func(v map[string]any) {
		v["service"] = map[string]any{"script": "designs", "idle_stop": "45m", "start": "on_demand"}
	})
	m, errs = ParseManifest([]byte(hand))
	if svc := m.Service; len(errs) > 0 || svc == nil || svc.IdleStop != Duration(45*time.Minute) || svc.Start != StartOnDemand {
		t.Fatalf("idle_stop by hand: %+v %v", m, errs)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	again, errs := ParseManifest(raw)
	againRaw, err := json.Marshal(again)
	// An empty list and no list have one JSON form, so the forms must agree, and not the structs.
	if err != nil || len(errs) > 0 || again.Service.IdleStop != Duration(45*time.Minute) || string(againRaw) != string(raw) {
		t.Fatalf("round trip: %s %v", againRaw, errs)
	}

	// icon is a key of an app description in the contract of the page host core.
	m, errs = ParseManifest([]byte(withManifest(t, designsManifest, func(v map[string]any) { v["icon"] = "web/icon.svg" })))
	if len(errs) > 0 || m.Icon != "web/icon.svg" {
		t.Fatalf("icon: %+v %v", m, errs)
	}

	for _, tc := range []struct {
		name, field, want string
		change            func(m map[string]any)
	}{
		{"another schema", "manifest.schema", "trebi-app/1", func(m map[string]any) { m["schema"] = "trebi-app/2" }},
		{"no schema", "manifest.schema", "trebi-app/1", func(m map[string]any) { delete(m, "schema") }},
		{"another kind", "manifest.kind", "must be app", func(m map[string]any) { m["kind"] = "page" }},
		{"no title", "manifest.title", "is required", func(m map[string]any) { m["title"] = " " }},
		{"a long title", "manifest.title", "1 to 80", func(m map[string]any) { m["title"] = strings.Repeat("é", 81) }},
		{"an entry that leaves the bundle", "manifest.entry", "clean relative path", func(m map[string]any) { m["entry"] = "../index.html" }},
		{"an absolute entry", "manifest.entry", "clean relative path", func(m map[string]any) { m["entry"] = "/web/index.html" }},
		{"the entry at the root of an app with a tool", "manifest.entry", "sub-folder", func(m map[string]any) { m["entry"] = "index.html" }},
		{"a tool name in capitals", "manifest.tools[0].name", "must match", func(m map[string]any) { m["tools"].([]any)[0].(map[string]any)["name"] = "Designs" }},
		{"a tool name that repeats", "manifest.tools[1].name", "must match", func(m map[string]any) {
			m["tools"] = []any{m["tools"].([]any)[0], m["tools"].([]any)[0]}
		}},
		{"a tool script with a space", "manifest.tools[0].script", "must match", func(m map[string]any) { m["tools"].([]any)[0].(map[string]any)["script"] = "run it" }},
		{"a tool with no description", "manifest.tools[0].description", "is required", func(m map[string]any) { m["tools"].([]any)[0].(map[string]any)["description"] = "" }},
		{"a long tool description", "manifest.tools[0].description", "1 to 200", func(m map[string]any) {
			m["tools"].([]any)[0].(map[string]any)["description"] = strings.Repeat("a", 201)
		}},
		{"no python for a tool", "manifest.runtime.uv.python", "is required", func(m map[string]any) { m["runtime"] = map[string]any{"uv": map[string]any{}} }},
		{"a major version only", "manifest.runtime.uv.python", "3.12", func(m map[string]any) { m["runtime"] = map[string]any{"uv": map[string]any{"python": "3"}} }},
		{"a patch version", "manifest.runtime.uv.python", "3.12", func(m map[string]any) { m["runtime"] = map[string]any{"uv": map[string]any{"python": "3.12.1"}} }},
		{"another start mode", "manifest.service.start", "always or on_demand", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "start": "sometimes"} }},
		{"idle_stop with a service that always runs", "manifest.service.idle_stop", "only with start on_demand", func(m map[string]any) {
			m["service"] = map[string]any{"script": "designs", "start": "always", "idle_stop": "30m"}
		}},
		{"a short idle_stop", "manifest.service.idle_stop", "1m to 24h", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "idle_stop": "30s"} }},
		{"a long idle_stop", "manifest.service.idle_stop", "1m to 24h", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "idle_stop": "25h"} }},
		{"an idle_stop that is not a duration", "manifest", `not "soon"`, func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "idle_stop": "soon"} }},
		{"an idle_stop that is not a string", "manifest", "not 30", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "idle_stop": 30} }},
		{"another restart policy", "manifest.service.restart", "on-failure", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "restart": "maybe"} }},
		{"a health path with no slash", "manifest.service.health", "must start with /", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "health": "healthz"} }},
		{"a health path that goes up", "manifest.service.health", "no ..", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "health": "/../healthz"} }},
		{"a route with no slashes", "manifest.service.routes[0]", "must start and end with /", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "routes": []any{"api"}} }},
		{"the root route", "manifest.service.routes[0]", "must not be /", func(m map[string]any) { m["service"] = map[string]any{"script": "designs", "routes": []any{"/"}} }},
		{"a route under another route", "manifest.service.routes[1]", "is a prefix of this route and of another route", func(m map[string]any) {
			m["service"] = map[string]any{"script": "designs", "routes": []any{"/api/", "/api/v1/"}}
		}},
		{"a route over a served data folder", "manifest.service.routes[0]", "is a prefix of this route and of the data folder designs/", func(m map[string]any) {
			m["service"] = map[string]any{"script": "designs", "routes": []any{"/designs/"}}
		}},
		{"a database in capitals", "manifest.data.database", "must match", func(m map[string]any) { m["data"].(map[string]any)["database"] = "App.db" }},
		{"a database with a folder", "manifest.data.database", "must match", func(m map[string]any) { m["data"].(map[string]any)["database"] = "data/app.db" }},
		{"a served folder with no slash", "manifest.data.serve[0]", "ends with /", func(m map[string]any) { m["data"].(map[string]any)["serve"] = []any{"designs"} }},
		{"the served data root", "manifest.data.serve[0]", "must be a clean relative folder", func(m map[string]any) { m["data"].(map[string]any)["serve"] = []any{"/"} }},
		{"a served dot folder", "manifest.data.serve[0]", "must not start with a dot", func(m map[string]any) { m["data"].(map[string]any)["serve"] = []any{".designs/"} }},
		{"a served folder that goes up", "manifest.data.serve[0]", "clean relative folder", func(m map[string]any) { m["data"].(map[string]any)["serve"] = []any{"../designs/"} }},
		{"public access", "manifest.access", "public access comes with Trebi Cloud later", func(m map[string]any) { m["access"] = "public" }},
		{"an unknown access", "manifest.access", "must be local or private_network", func(m map[string]any) { m["access"] = "everyone" }},
		{"a skill folder with no slash", "manifest.skill", "ends with /", func(m map[string]any) { m["skill"] = "skill" }},
		{"a skill folder that goes up", "manifest.skill", "clean relative folder", func(m map[string]any) { m["skill"] = "../skill/" }},
		{"a secret name with a space", "manifest.secrets[0]", "must match", func(m map[string]any) { m["secrets"] = []any{"API KEY"} }},
		{"a secret named PORT", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"PORT"} }},
		{"a secret named PATH", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"PATH"} }},
		{"a secret named HOME", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"HOME"} }},
		{"a secret named TMPDIR", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"TMPDIR"} }},
		{"a secret with a TREBI_ prefix", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"TREBI_APP_TOKEN"} }},
		{"a secret with a UV_ prefix", "manifest.secrets[0]", "Trebi sets this name", func(m map[string]any) { m["secrets"] = []any{"UV_CACHE_DIR"} }},
		{"an unknown key", "manifest", "is not valid", func(m map[string]any) { m["colour"] = "blue" }},
		{"a page key", "manifest", "is not valid", func(m map[string]any) { m["type"] = "app" }},
		{"a capability that only a page uses", "manifest", "is not valid", func(m map[string]any) { m["capabilities"] = map[string]any{"downloads": true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, errs := ParseManifest([]byte(withManifest(t, designsManifest, tc.change)))
			if len(errs) != 1 || errs[0].Field != tc.field || !strings.Contains(errs[0].Message, tc.want) {
				t.Fatalf("errors %v, want one on %s that says %q", errs, tc.field, tc.want)
			}
			_ = m
		})
	}
}

func TestParseManifestReservedTrebiPath(t *testing.T) {
	t.Parallel()
	// _trebi/ under an app is for Trebi: the page bridge of the app lives there.
	const msg = "_trebi/ is for Trebi"
	for _, tc := range []struct {
		name, field string
		change      func(m map[string]any)
	}{
		{"the reserved route", "manifest.service.routes[1]", func(m map[string]any) {
			m["service"] = map[string]any{"script": "designs", "routes": []any{"/api/", "/_trebi/"}}
		}},
		{"a route under the reserved route", "manifest.service.routes[0]", func(m map[string]any) {
			m["service"] = map[string]any{"script": "designs", "routes": []any{"/_trebi/bridge/"}}
		}},
		{"the reserved folder", "manifest.data.serve[0]", func(m map[string]any) {
			m["data"].(map[string]any)["serve"] = []any{"_trebi/"}
		}},
		{"a folder under the reserved folder", "manifest.data.serve[1]", func(m map[string]any) {
			m["data"].(map[string]any)["serve"] = []any{"designs/", "_trebi/x/"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, errs := ParseManifest([]byte(withManifest(t, designsManifest, tc.change)))
			if len(errs) != 1 || errs[0].Field != tc.field || errs[0].Message != msg {
				t.Fatalf("errors %v, want one on %s that says %q", errs, tc.field, msg)
			}
		})
	}

	// A path that only starts like the reserved folder passes.
	m, errs := ParseManifest([]byte(withManifest(t, pulseManifest, func(v map[string]any) {
		v["service"].(map[string]any)["routes"] = []any{"/api/", "/trebi/"}
		v["data"].(map[string]any)["serve"] = []any{"out/", "_trebi-notes/"}
	})))
	if len(errs) > 0 || len(m.Service.Routes) != 2 || len(m.Data.Serve) != 2 {
		t.Fatalf("a path that only starts like the reserved folder must pass: %v", errs)
	}
}

func TestAccessWider(t *testing.T) {
	t.Parallel()
	if AccessPrivateNetwork.Wider(AccessLocal) != true || AccessLocal.Wider(AccessPrivateNetwork) || AccessLocal.Wider(AccessLocal) {
		t.Fatal("private_network is wider than local, and nothing else is wider")
	}
}

func TestAdmitsPython(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		requires string
		python   string
		want     bool
	}{
		{">=3.12,<3.13", "3.12", true},
		{">=3.11", "3.12", true},
		{">=3.12", "3.13", true},
		{">=3.13", "3.12", false},
		{"<3.12", "3.12", false},
		{"<=3.12", "3.12", true},
		{"==3.12", "3.12", true},
		{"!=3.12", "3.12", false},
		{">3.11", "3.12", true},
		{"~=3.11", "3.12", true},
		{"~=3.11.1", "3.12", false},
		{">=3.12, <4", "3.12", true},
		{"===3.12.*", "3.12", true}, // another form: uv decides
		{"", "3.12", true},
	} {
		if got := admitsPython(tc.requires, tc.python); got != tc.want {
			t.Errorf("requires-python %q with Python %s: got %v, want %v", tc.requires, tc.python, got, tc.want)
		}
	}
}

func TestCheckBundle(t *testing.T) {
	t.Parallel()
	// The bundle of the brief passes.
	m, errs := ParseManifest([]byte(designsManifest))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if errs = m.CheckBundle(designsBundle(t, designsManifest)); len(errs) > 0 {
		t.Fatalf("the bundle of the brief: %v", errs)
	}
	iconManifest := withManifest(t, designsManifest, func(v map[string]any) { v["icon"] = "web/icon.svg" })
	mIcon, iconErrs := ParseManifest([]byte(iconManifest))
	if len(iconErrs) > 0 {
		t.Fatalf("the description with an icon: %v", iconErrs)
	}
	for _, tc := range []struct {
		name  string
		m     Manifest
		fsys  fstest.MapFS
		field string
		want  string
	}{
		{"no lock file", m, without(designsBundle(t, designsManifest), "uv.lock"), "uv.lock", "is not in the bundle"},
		{"no pyproject", m, without(designsBundle(t, designsManifest), "pyproject.toml"), "pyproject.toml", "is not in the bundle"},
		{"a tool script that pyproject does not define", m, with(designsBundle(t, designsManifest), "pyproject.toml",
			"[project]\nrequires-python = \">=3.12\"\n\n[project.scripts]\nother = \"designs.cli:main\"\n"), "pyproject.toml", `[project.scripts] has no entry "designs"`},
		{"a requires-python that refuses the app", m, with(designsBundle(t, designsManifest), "pyproject.toml",
			"[project]\nrequires-python = \">=3.13\"\n\n[project.scripts]\ndesigns = \"designs.cli:main\"\n"), "pyproject.toml", `does not admit Python 3.12`},
		{"a pyproject that does not parse", m, with(designsBundle(t, designsManifest), "pyproject.toml", "[project\n"), "pyproject.toml", "is not valid"},
		{"an icon above 64 KiB", mIcon, with(designsBundle(t, iconManifest), "web/icon.svg", strings.Repeat("x", maxIconBytes+1)), "manifest.icon", "at most 64 KiB"},
		{"an icon that is not in the bundle", mIcon, designsBundle(t, withManifest(t, designsManifest, func(v map[string]any) { v["icon"] = "web/none.svg" })), "manifest.icon", "is not in the bundle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := tc.m.CheckBundle(tc.fsys)
			if len(errs) != 1 || errs[0].Field != tc.field || !strings.Contains(errs[0].Message, tc.want) {
				t.Fatalf("errors %v, want one on %s that says %q", errs, tc.field, tc.want)
			}
		})
	}

	// The bundle has the skill folder, and it holds no SKILL.md.
	skill := without(with(designsBundle(t, designsManifest), "skill/other.md", "# Other\n"), "skill/SKILL.md")
	if errs := m.CheckBundle(skill); len(errs) != 1 || errs[0].Field != "skill/SKILL.md" {
		t.Fatalf("a skill folder with no SKILL.md: %v", errs)
	}
	// A service runs a script too, and pyproject.toml must define it.
	withService := withManifest(t, designsManifest, func(v map[string]any) { v["service"] = map[string]any{"script": "missing"} })
	svc, _ := ParseManifest([]byte(withService))
	errs = svc.CheckBundle(with(with(designsBundle(t, withService), "api.json", emptyAPI), "pyproject.toml",
		"[project]\nrequires-python = \">=3.12\"\n\n[project.scripts]\ndesigns = \"designs.cli:main\"\n"))
	if len(errs) != 1 || errs[0].Field != "pyproject.toml" || !strings.Contains(errs[0].Message, `has no entry "missing"`) {
		t.Fatalf("a service script that pyproject does not define: %v", errs)
	}
	// The manifest names the skill folder, and the bundle has no skill folder at all.
	errs = m.CheckBundle(without(designsBundle(t, designsManifest), "skill/SKILL.md"))
	if len(errs) != 1 || errs[0].Field != "skill/SKILL.md" {
		t.Fatalf("a named skill folder with no SKILL.md: %v", errs)
	}
	// A page app names no skill folder and has none: nothing to check. It needs no pyproject.toml.
	page, _ := ParseManifest([]byte(pageManifest))
	if errs := page.CheckBundle(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<p>Notes</p>")}}); len(errs) > 0 {
		t.Fatalf("a page app with no pyproject.toml passes: %v", errs)
	}
	// The manifest names no skill folder, and the bundle has the folder without SKILL.md.
	errs = page.CheckBundle(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<p>Notes</p>")}, "skill/other.md": &fstest.MapFile{Data: []byte("x\n")}})
	if len(errs) != 1 || errs[0].Field != "skill/SKILL.md" {
		t.Fatalf("a skill folder that the bundle brings with no SKILL.md: %v", errs)
	}
	// A page app with an icon at or below 64 KiB passes, and one above 64 KiB gives the icon error.
	pageIcon, _ := ParseManifest([]byte(withManifest(t, pageManifest, func(m map[string]any) { m["icon"] = "icon.svg" })))
	pageIconBundle := func(size int) fstest.MapFS {
		return fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte("<p>Notes</p>")},
			"icon.svg":   &fstest.MapFile{Data: []byte(strings.Repeat("x", size))},
		}
	}
	if errs := pageIcon.CheckBundle(pageIconBundle(1 << 10)); len(errs) > 0 {
		t.Fatalf("a page app with a 1 KiB icon: %v", errs)
	}
	if errs := pageIcon.CheckBundle(pageIconBundle(maxIconBytes + 1)); len(errs) != 1 || errs[0].Field != "manifest.icon" || !strings.Contains(errs[0].Message, "at most 64 KiB") {
		t.Fatalf("a page app with an icon above 64 KiB: %v", errs)
	}
	if got := fieldNames(m.CheckBundle(without(without(designsBundle(t, designsManifest), "uv.lock"), "skill/SKILL.md"))); !slices.Equal(got, []string{"uv.lock", "skill/SKILL.md"}) {
		t.Fatalf("each file error shows: %v", got)
	}
	// An app with a tool and an icon above 64 KiB gives the icon error with the other errors.
	tooBigIcon := with(without(without(designsBundle(t, iconManifest), "uv.lock"), "skill/SKILL.md"), "web/icon.svg", strings.Repeat("x", maxIconBytes+1))
	if got := fieldNames(mIcon.CheckBundle(tooBigIcon)); !slices.Equal(got, []string{"uv.lock", "skill/SKILL.md", "manifest.icon"}) {
		t.Fatalf("each file error and the icon error shows: %v", got)
	}
}

// TestManifestIconIn proves the icon path of a view: the file must be in the bundle and at most 64 KiB.
func TestManifestIconIn(t *testing.T) {
	t.Parallel()
	small := []core.File{{Path: "web/icon.svg", SizeBytes: maxIconBytes}}
	for _, tc := range []struct {
		name  string
		icon  string
		files []core.File
		want  string
	}{
		{"present and small", "web/icon.svg", small, "web/icon.svg"},
		{"absent from the files", "web/icon.svg", []core.File{{Path: "web/index.html", SizeBytes: 10}}, ""},
		{"above 64 KiB", "web/icon.svg", []core.File{{Path: "web/icon.svg", SizeBytes: maxIconBytes + 1}}, ""},
		{"no icon", "", small, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := Manifest{Icon: tc.icon}
			if got := m.iconIn(tc.files); got != tc.want {
				t.Errorf("iconIn(%v) = %q, want %q", tc.files, got, tc.want)
			}
		})
	}
}

func TestChatSpecCheck(t *testing.T) {
	const claude = `"options":[{"harness":"claude"}]`
	for _, c := range []struct {
		chat, records, want string // want is a part of the error; empty for a good block
	}{
		{chat: claude},
		{chat: `"agent":"ellis"`},
		{chat: claude + `,"tools":"change"`, records: `,"records":{"note":{"fields":{"text":{"type":"text"}}}}`},
		{chat: claude + `,"agent":"ellis"`, want: "options"},
		{chat: `"tools":"read"`, want: "options"},
		{chat: `"options":[{"harness":"grepper"}]`, want: "grepper"},
		{chat: `"options":[{"harness":"codex"}]`, want: "Codex cannot chat in an app"},
		{chat: `"options":[{"harness":"claude","efforts":["minimal"]}]`, want: "minimal"},
		{chat: claude + `,"default":{"harness":"native"}`, want: "default"},
		{chat: claude + `,"tools":"change"`, want: "the app has nothing to change"},
		{chat: claude + `,"tools":"records"`, want: "tools"},
		{chat: claude + `,"tools":"app"`, want: "tools"},
		{chat: claude + `,"daily_tokens":0`, want: "daily_tokens"},
		{chat: claude + `,"instructions":"chat.txt"`, want: "instructions"},
	} {
		raw := `{"schema":"trebi-app/1","kind":"app","title":"Pantry","entry":"index.html","capabilities":{"chat":{` + c.chat + `}}` + c.records + `}`
		_, errs := ParseManifest([]byte(raw))
		if got := fmt.Sprint(errs); c.want == "" && len(errs) > 0 || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: %s", c.chat, got)
		}
	}

	r := newApprovalRig(t, false, nil)
	for name, chat := range map[string]map[string]any{
		"no-file":    {"instructions": "gone.md"},
		"over-limit": {"daily_tokens": 1 << 40},
	} {
		if _, err := saveAs(r.appServices, "ws1", name, chatFiles(t, chat), userOrigin); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
}

// withManifest decodes a manifest, changes it, and encodes it again.
func withManifest(t *testing.T, base string, change func(m map[string]any)) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(base), &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// with replaces or adds one file of a bundle.
func with(fsys fstest.MapFS, p, body string) fstest.MapFS {
	fsys[p] = &fstest.MapFile{Data: []byte(body)}
	return fsys
}

// without removes one file of a bundle.
func without(fsys fstest.MapFS, p string) fstest.MapFS {
	delete(fsys, p)
	return fsys
}

// designsBundle is the Designs bundle with another manifest.
func designsBundle(t *testing.T, manifest string) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{}
	for p, body := range designsFiles() {
		fsys[p] = &fstest.MapFile{Data: []byte(body)}
	}
	fsys["trebi.json"] = &fstest.MapFile{Data: []byte(manifest)}
	return fsys
}

// fieldNames lists the fields of errors.
func fieldNames(errs []core.FieldError) []string {
	out := make([]string, len(errs))
	for i, e := range errs {
		out[i] = e.Field
	}
	return out
}

func TestParseManifestRuntime(t *testing.T) {
	t.Parallel()
	bun := func(script string) func(map[string]any) {
		return func(m map[string]any) {
			m["runtime"] = map[string]any{"bun": map[string]any{}}
			delete(m, "tools")
			m["service"] = map[string]any{"script": script}
		}
	}
	recent := func(entries ...string) func(map[string]any) {
		return func(m map[string]any) {
			bun("src/server.ts")(m)
			m["runtime"] = map[string]any{"bun": map[string]any{"recent": entries}}
		}
	}
	for _, tc := range []struct {
		name, field string
		change      func(map[string]any)
	}{
		{"uv only", "", func(map[string]any) {}},
		{"a uv script name", "", func(m map[string]any) { m["service"] = map[string]any{"script": "shop-serve"} }},
		{"both", "manifest.runtime", func(m map[string]any) { m["runtime"].(map[string]any)["bun"] = map[string]any{}; delete(m, "tools") }},
		{"none with a tool", "manifest.runtime", func(m map[string]any) { delete(m, "runtime") }},
		{"none on a page", "", func(m map[string]any) { delete(m, "runtime"); delete(m, "tools") }},
		{"a name", "manifest.service.script", bun("server")},
		{"a path that leaves", "manifest.service.script", bun("src/../x.ts")},
		{"JavaScript", "manifest.service.script", bun("src/x.js")},
		{"a bun version", "manifest", func(m map[string]any) { m["runtime"] = map[string]any{"bun": map[string]any{"version": "1.5.0"}} }},
		{"bun only", "", bun("src/server.ts")},
		{"a recent version", "", recent("@a/hono@5.0.1")},
		{"a recent name with no version", "manifest.runtime.bun.recent[0]", recent("hono")},
		{"a recent version two times", "manifest.runtime.bun.recent[1]", recent("hono@5.0.1", "hono@5.0.1")},
		{"a module of the page of Bun", "manifest.service.script", bun("web/x.ts")},
		{"a secret of Bun", "manifest.secrets[0]", withSecrets("BUN_OPTIONS")},
		{"a secret of Node", "manifest.secrets[0]", withSecrets("NODE_OPTIONS")},
		{"a secret of the colors", "manifest.secrets[0]", withSecrets("NO_COLOR")},
	} {
		_, errs := ParseManifest([]byte(withManifest(t, designsManifest, tc.change)))
		if tc.field == "" && len(errs) > 0 || tc.field != "" && (len(errs) != 1 || errs[0].Field != tc.field) {
			t.Errorf("%s: %v, want %q", tc.name, errs, tc.field)
		}
	}
}

// recordsManifest is a page app that keeps records.
const recordsManifest = `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html",
  "records":{"note":{"fields":{"text":{"type":"text"},"done":{"type":"yes_no"}}}}}`

func TestParseManifestRecords(t *testing.T) {
	t.Parallel()
	m, errs := ParseManifest([]byte(recordsManifest))
	if len(errs) > 0 || !m.HasRecords() || m.HasCode() {
		t.Fatalf("manifest %+v %v", m, errs)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if again, errs := ParseManifest(raw); len(errs) > 0 || again.Records.Hash() != m.Records.Hash() {
		t.Fatalf("the stored form %s: %v", raw, errs)
	}
	if raw, err = json.Marshal(Manifest{}); err != nil || strings.Contains(string(raw), "records") {
		t.Fatalf("an app with no records: %s %v", raw, err)
	}
	_, errs = ParseManifest([]byte(strings.Replace(recordsManifest, `"yes_no"`, `"blob"`, 1)))
	if len(errs) != 1 || errs[0].Field != "manifest.records.note.fields.done.type" {
		t.Fatalf("a bad field: %v", errs)
	}
}

func TestParseManifestRecordsWithDBRefused(t *testing.T) {
	t.Parallel()
	_, errs := ParseManifest([]byte(withManifest(t, recordsManifest, func(m map[string]any) {
		m["capabilities"] = map[string]any{"db": map[string]any{"collections": map[string]any{}}}
	})))
	if len(errs) != 1 || errs[0].Field != "manifest.capabilities.db" {
		t.Fatalf("errors %v", errs)
	}
}

func TestManifestDesignChecks(t *testing.T) {
	app := func(design string) []byte {
		return []byte(`{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"web/index.html","design":` + design + `}`)
	}
	for _, tc := range []struct{ design, field string }{
		{`{"color":"teal","icon":"car","short_name":"Car care","theme":"auto"}`, ""},
		{`{"color":"blue1"}`, "manifest.design.color"},
		{`{"icon":"gone"}`, "manifest.design.icon"},
		{`{"icon":"file:../i.svg"}`, "manifest.design.icon"},
		{`{"short_name":"Thirteen char"}`, "manifest.design.short_name"},
		{`{"theme":"dim"}`, "manifest.design.theme"},
		{`"blue"`, "manifest.design"},
		{`["blue"]`, "manifest.design"},
	} {
		_, errs := ParseManifest(app(tc.design))
		if tc.field == "" && len(errs) > 0 || tc.field != "" && (len(errs) != 1 || errs[0].Field != tc.field) {
			t.Errorf("%s: %v", tc.design, errs)
		}
	}
	m, errs := ParseManifest(app(`{"icon":"file:web/i.svg"}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for name, tc := range map[string]struct {
		files fstest.MapFS
		ok    bool
	}{
		"absent":   {files: fstest.MapFS{}},
		"no shape": {files: fstest.MapFS{"web/i.svg": {Data: []byte(`<svg viewBox="0 0 24 24"/>`)}}},
		"good":     {files: fstest.MapFS{"web/i.svg": {Data: []byte(`<svg viewBox="0 0 24 24"><path d="M0 0"/></svg>`)}}, ok: true},
	} {
		errs := m.CheckBundle(tc.files)
		if tc.ok != (len(errs) == 0) || !tc.ok && errs[0].Field != "manifest.design.icon" {
			t.Errorf("%s: %v", name, errs)
		}
	}
}

func TestDurationDays(t *testing.T) {
	for in, want := range map[string]time.Duration{`"7d"`: 7 * 24 * time.Hour, `"1d12h"`: 36 * time.Hour, `"30m"`: 30 * time.Minute, `"400d"`: -1, `"d"`: -1} {
		var d Duration
		err := d.UnmarshalJSON([]byte(in))
		if (err != nil) != (want < 0) || (err == nil && time.Duration(d) != want) {
			t.Errorf("%s: %s %v", in, time.Duration(d), err)
		}
	}
}

func TestManifestReminders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ reminder, field string }{
		{`{"record":"service","date":"next_due","to":"owner","text":"{car.name|x}"}`, "text"},
		{`{"record":"boat","date":"next_due","to":"owner","text":"x"}`, "record"},
		{`{"record":"service","date":"kind","to":"owner","text":"x"}`, "date"},
		{`{"record":"service","date":"next_due","before":"1d","after":"1d","to":"owner","text":"x"}`, "after"},
		{`{"record":"service","date":"seen_at","at":"09:00","to":"owner","text":"x"}`, "at"},
		{`{"record":"service","date":"next_due","to":"field:kind","text":"x"}`, "to"},
		{`{"record":"service","date":"next_due","to":"record_owner","text":"x"}`, ""},
		{`{"record":"service","date":"next_due","to":"owner","text":"{price}"}`, "text"},
		{`{"record":"service","date":"next_due","to":"owner","text":"x","when":"price:eq:1"}`, "when"},
		{`{"record":"service","date":"next_due","to":"owner","text":"{next_due|date} {car.name}"}`, ""},
	} {
		m, errs := ParseManifest([]byte(`{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"index.html","records":{
			"car":{"fields":{"name":{"type":"text"}}},
			"service":{"fields":{"kind":{"type":"text"},"car":{"type":"link","to":"car"},"next_due":{"type":"date"},"seen_at":{"type":"datetime"}}}},
			"reminders":[` + c.reminder + `]}`))
		switch {
		case c.field == "":
			if len(errs) != 0 || m.Reminders[0].Name != "service-next_due" {
				t.Errorf("%s: %+v", c.reminder, errs)
			}
		case len(errs) != 1 || errs[0].Field != "manifest.reminders[0]."+c.field:
			t.Errorf("%s: %+v", c.reminder, errs)
		}
	}
}

func TestCheckBundleSecretText(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("A", 60)
	// Each key has two parts, so that a scanner of the repository finds none.
	for _, tc := range []struct {
		kind, file, text string
	}{
		{"a private key", "src/a.ts", "-----BEGIN RSA " + "PRIVATE KEY-----"},
		{"an Anthropic key", "src/a.ts", "sk-" + "ant-" + a},
		{"an OpenAI project key", "src/a.ts", "sk-" + "proj-" + a},
		{"a GitHub token", "src/a.ts", "ghp" + "_" + a},
		{"a GitHub token", "src/a.ts", "github" + "_pat_" + a},
		{"a GitLab token", "src/a.ts", "glp" + "at-" + a},
		{"an AWS key ID", "src/a.ts", "AKI" + "A" + a},
		{"a Google API key", "src/a.ts", "AI" + "za" + a},
		{"a Slack token", "src/a.ts", "xox" + "b-" + a},
		{"a Stripe live key", "src/a.ts", "sk" + "_live_" + a},
		{"an npm token", "skill/SKILL.md", "---\nname: designs\ndescription: A page.\n---\nnpm" + "_" + a},
		{"", "web/index.html", `<div class="sk-loading-spinner">9f86d081884c7d659a2feaa0c55ad015a3bf4f1b</div> task-ant-` + a},
		{"", "node_modules/x/key.js", "sk-" + "ant-" + a},
	} {
		// An app with no code.
		errs := Manifest{}.CheckBundle(fstest.MapFS{tc.file: &fstest.MapFile{Data: []byte("key = " + tc.text)}})
		errs = slices.DeleteFunc(errs, func(e core.FieldError) bool { return !strings.Contains(e.Message, "form of") })
		if tc.kind == "" {
			if len(errs) > 0 {
				t.Errorf("%s: %v", tc.file, errs)
			}
			continue
		}
		if len(errs) != 1 || errs[0].Field != tc.file || !strings.Contains(errs[0].Message, "form of "+tc.kind+".") ||
			strings.Contains(errs[0].Message, a[:20]) {
			t.Errorf("%s: %v", tc.kind, errs)
		}
	}
}

func TestCheckBundleBun(t *testing.T) {
	t.Parallel()
	m := Manifest{Runtime: Runtime{Bun: &BunRuntime{}}, Service: &ServiceSpec{Script: "src/server.ts"}}
	const lock = `{
  "lockfileVersion": 1,
  "packages": {
    "@trebi/app": ["@trebi/app@workspace:trebi-app"],
    "ms": ["ms@2.1.3", "", {}, "sha512-a=="],
  },
}
`
	const config = `{"workspaces":["trebi-app"],"dependencies":{"@trebi/app":"workspace:*","ms":"^2.1.3"},"devDependencies":{"@types/node":">=24 <25 || 26.x"}}`
	for _, tc := range []struct {
		name, file, body string // body "-" removes the file
		want             string // the file of the one error; "" when the bundle passes
	}{
		{name: "a good bundle"},
		{name: "files of node_modules", file: "node_modules/ms/.npmrc"},
		{name: "a package of node_modules", file: "node_modules/ms/package.json", body: "{}"},
		{name: "the package of Trebi", file: "trebi-app/package.json", body: "{}"},
		{name: "native code", file: "lib/x.node", want: "lib/x.node"},
		{name: "no config", file: "package.json", body: "-", want: "package.json"},
		{name: "no lock", file: "bun.lock", body: "-", want: "bun.lock"},
		{name: "no script", file: "src/server.ts", body: "-", want: "src/server.ts"},
		{name: "a comment", file: "package.json", body: "{ // no\n}", want: "package.json"},
		{name: "trusted", file: "package.json", body: `{"trustedDependencies":[]}`, want: "package.json"},
		{name: "a script lint", file: "package.json", body: `{"scripts":{"lint":"true"}}`, want: "package.json"},
		{name: "another workspace", file: "package.json", body: `{"workspaces":["web"]}`, want: "package.json"},
		{name: "a git source", file: "package.json", body: `{"dependencies":{"ms":"git+https://x/ms.git"}}`, want: "package.json"},
		{name: "a short git source", file: "package.json", body: `{"dependencies":{"ms":"vercel/ms"}}`, want: "package.json"},
		{name: "a file source", file: "package.json", body: `{"devDependencies":{"ms":"file:../ms"}}`, want: "package.json"},
		{name: "another workspace package", file: "package.json", body: `{"dependencies":{"ms":"workspace:*"}}`, want: "package.json"},
		{name: "bunfig in a folder", file: "web/bunfig.toml", want: "web/bunfig.toml"},
		{name: "a local env", file: ".env.local", want: ".env.local"},
		{name: "npmrc", file: ".npmrc", want: ".npmrc"},
		{name: "a second config", file: "web/package.json", body: "{}", want: "web/package.json"},
		{name: "a lock that does not parse", file: "bun.lock", body: "{", want: "bun.lock"},
		{name: "an empty checksum", file: "bun.lock", body: strings.Replace(lock, "sha512-a==", "", 1), want: "bun.lock"},
		{name: "a git entry", file: "bun.lock", body: `{"packages":{"ms":["ms@git+https://x", {}, "abc123"]}}`, want: "bun.lock"},
		{name: "an install script", file: "bun.lock", body: strings.Replace(lock, "{}", `{ "hasInstallScript": true }`, 1), want: "bun.lock"},
	} {
		fsys := mapFS(map[string]string{"package.json": config, "bun.lock": lock, "src/server.ts": "", "api.json": emptyAPI})
		switch {
		case tc.body == "-":
			delete(fsys, tc.file)
		case tc.file != "":
			with(fsys, tc.file, tc.body)
		}
		errs := m.CheckBundle(fsys)
		if tc.want == "" && len(errs) > 0 || tc.want != "" && (len(errs) != 1 || errs[0].Field != tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, errs, tc.want)
		}
	}
}
