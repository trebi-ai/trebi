package apps

import (
	"encoding/json"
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
		{"no python for a tool", "manifest.runtime.uv.python", "is required", func(m map[string]any) { delete(m, "runtime") }},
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
	for _, tc := range []struct {
		name  string
		fsys  fstest.MapFS
		field string
		want  string
	}{
		{"no lock file", without(designsBundle(t, designsManifest), "uv.lock"), "uv.lock", "is not in the bundle"},
		{"no pyproject", without(designsBundle(t, designsManifest), "pyproject.toml"), "pyproject.toml", "is not in the bundle"},
		{"a tool script that pyproject does not define", with(designsBundle(t, designsManifest), "pyproject.toml",
			"[project]\nrequires-python = \">=3.12\"\n\n[project.scripts]\nother = \"designs.cli:main\"\n"), "pyproject.toml", `[project.scripts] has no entry "designs"`},
		{"a requires-python that refuses the app", with(designsBundle(t, designsManifest), "pyproject.toml",
			"[project]\nrequires-python = \">=3.13\"\n\n[project.scripts]\ndesigns = \"designs.cli:main\"\n"), "pyproject.toml", `does not admit Python 3.12`},
		{"a pyproject that does not parse", with(designsBundle(t, designsManifest), "pyproject.toml", "[project\n"), "pyproject.toml", "is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := m.CheckBundle(tc.fsys)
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
	errs = svc.CheckBundle(with(designsBundle(t, withService), "pyproject.toml",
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
	if got := fieldNames(m.CheckBundle(without(without(designsBundle(t, designsManifest), "uv.lock"), "skill/SKILL.md"))); !slices.Equal(got, []string{"uv.lock", "skill/SKILL.md"}) {
		t.Fatalf("each file error shows: %v", got)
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
