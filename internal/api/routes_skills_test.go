package api_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/store"
)

// TestSkillScopes covers D3 to D7: who writes which scope, the run default
// scope, the overwrite order, ambiguous names, move, and review.
func TestSkillScopes(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	wsDir := t.TempDir()
	writeFiles(t, map[string]string{
		filepath.Join(wsDir, "agents", "cmo", "AGENT.md"):       "---\ndescription: Test agent.\nharness: fake\n---\n\nRun growth.\n",
		filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md"): "---\nharness: fake\n---\n\nDo the duty.\n",
		filepath.Join(wsDir, "agents", "beta", "AGENT.md"):      "---\ndescription: Review agent.\nharness: fake\nkit:\n  skill_policy:\n    review: true\n---\n\nBeta.\n",
		filepath.Join(wsDir, "agents", "gamma", "AGENT.md"):     "---\ndescription: Locked agent.\nharness: fake\nkit:\n  skill_policy:\n    create: false\n---\n\nGamma.\n",
		filepath.Join(wsDir, "alpha", "JOB.md"):                 "---\nharness: fake\n---\n\nDo alpha.\n",
	})
	wsID := addWorkspace(t, base, wsDir, "skills")

	cmo := "cmo-token-00000000000000000000000000"
	duty := "duty-token-0000000000000000000000000"
	alpha := "alpha-token-000000000000000000000000"
	beta := "beta-token-00000000000000000000000000"
	gamma := "gamma-token-0000000000000000000000000"
	insertRunCaller(t, st, wsID, "cmo", "agent", cmo)
	insertRunCaller(t, st, wsID, "cmo/duty", "job", duty)
	insertRunCaller(t, st, wsID, "/alpha", "job", alpha)
	insertRunCaller(t, st, wsID, "beta", "agent", beta)
	insertRunCaller(t, st, wsID, "gamma", "agent", gamma)
	cmoID := indexedJobID(t, st, wsID, "cmo")

	md := func(s string) string { return "---\nname: x\ndescription: " + s + "\n---\n\n" + s + "\n" }
	create := func(token string, body map[string]any) (int, map[string]any) {
		t.Helper()
		return doScoped(t, "POST", base+"/v1/skills", token, body)
	}

	cases := []struct {
		name  string
		token string
		body  map[string]any
		want  int
	}{
		{"person global", "", map[string]any{"name": "shared", "skill_md": md("g")}, http.StatusCreated},
		{"person workspace", "", map[string]any{"name": "tone", "skill_md": md("w"), "scope": "workspace", "owner": wsID}, http.StatusCreated},
		{"agent default scope", cmo, map[string]any{"name": "shared", "skill_md": md("a")}, http.StatusCreated},
		{"agent owned job", cmo, map[string]any{"name": "dutyskill", "skill_md": md("j"), "scope": "job", "owner": "cmo/duty"}, http.StatusCreated},
		{"agent other agent", cmo, map[string]any{"name": "x1", "skill_md": md("x"), "scope": "agent", "owner": "beta"}, http.StatusForbidden},
		{"agent global", cmo, map[string]any{"name": "x2", "skill_md": md("x"), "scope": "global"}, http.StatusForbidden},
		{"agent workspace", cmo, map[string]any{"name": "x3", "skill_md": md("x"), "scope": "workspace", "owner": wsID}, http.StatusForbidden},
		{"job default scope", duty, map[string]any{"name": "mine", "skill_md": md("d")}, http.StatusCreated},
		{"job owner agent", duty, map[string]any{"name": "x4", "skill_md": md("x"), "scope": "agent", "owner": "cmo"}, http.StatusForbidden},
		{"job other job", alpha, map[string]any{"name": "x5", "skill_md": md("x"), "scope": "job", "owner": "cmo/duty"}, http.StatusForbidden},
		{"locked kit", gamma, map[string]any{"name": "x6", "skill_md": md("x")}, http.StatusForbidden},
		{"long note", cmo, map[string]any{"name": "x7", "skill_md": md("x"), "note": string(make([]byte, 501))}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		code, body := create(tc.token, tc.body)
		if code != tc.want {
			t.Fatalf("%s: %d %v", tc.name, code, body)
		}
		if tc.name == "agent default scope" {
			owner, _ := body["owner"].(map[string]any)
			by, _ := body["created_by"].(map[string]any)
			if body["scope"] != "agent" || owner["id"] != cmoID || body["provenance"] != "agent" || by["actor_kind"] != "agent" {
				t.Fatalf("run default: %v", body)
			}
		}
	}

	// A read of a name in two scopes gets the global skill; a write is ambiguous.
	code, body := doScoped(t, "GET", base+"/v1/skills/shared", "", nil)
	if code != http.StatusOK || body["scope"] != "global" {
		t.Fatalf("ambiguous read: %d %v", code, body)
	}
	code, body = doScoped(t, "PUT", base+"/v1/skills/shared", "", map[string]any{"skill_md": md("z")})
	if code != http.StatusConflict || errCode(body) != "ambiguous" {
		t.Fatalf("ambiguous write: %d %v", code, body)
	}
	// The agent cannot change the global skill, but it can change its own.
	code, body = doScoped(t, "PUT", base+"/v1/skills/shared?scope=global", cmo, map[string]any{"skill_md": md("z")})
	if code != http.StatusForbidden {
		t.Fatalf("agent global write: %d %v", code, body)
	}
	code, body = doScoped(t, "PUT", base+"/v1/skills/shared/files/run.sh?scope=agent&owner="+cmoID, cmo, map[string]any{"content": "echo\n"})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("agent file write: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo", "skills", "shared", "run.sh")); err != nil {
		t.Fatalf("agent skill folder: %v", err)
	}

	// The agent skill overwrites the global one for runs of the agent and its jobs.
	code, body = doScoped(t, "GET", base+"/v1/skills?effective_for=cmo&workspace="+wsID, "", nil)
	if code != http.StatusOK {
		t.Fatalf("effective: %d %v", code, body)
	}
	byRef := map[string]map[string]any{}
	for _, raw := range body["skills"].([]any) {
		row := raw.(map[string]any)
		byRef[row["ref"].(string)] = row
	}
	agentRef := "agent/" + cmoID + "/shared"
	if byRef[agentRef]["used"] != true || byRef["global/shared"]["overwritten_by"] != agentRef || byRef["workspace/"+wsID+"/tone"]["used"] != true {
		t.Fatalf("effective rows: %v", byRef)
	}

	// Move: a name at the target conflicts unless replace is set.
	code, body = doScoped(t, "POST", base+"/v1/skills/shared/move?scope=agent&owner="+cmoID, "", map[string]any{"to_scope": "global"})
	if code != http.StatusConflict {
		t.Fatalf("move conflict: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/skills/shared/move?scope=agent&owner="+cmoID, cmo, map[string]any{"to_scope": "global", "replace": true})
	if code != http.StatusForbidden {
		t.Fatalf("agent move wider: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/skills/shared/move?scope=agent&owner="+cmoID, "", map[string]any{"to_scope": "global", "replace": true})
	if code != http.StatusOK || body["ref"] != "global/shared" {
		t.Fatalf("move replace: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "shared", "run.sh")); err != nil {
		t.Fatalf("moved files: %v", err)
	}

	// Review: the kit keeps a new skill pending until a person approves it.
	code, body = create(beta, map[string]any{"name": "draft", "skill_md": md("p")})
	if code != http.StatusCreated || body["status"] != "pending" {
		t.Fatalf("review create: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/skills/draft/approve", beta, nil)
	if code != http.StatusForbidden {
		t.Fatalf("run approve: %d %v", code, body)
	}
	code, body = doScoped(t, "POST", base+"/v1/skills/draft/approve", "", nil)
	if code != http.StatusOK || body["status"] != "active" {
		t.Fatalf("approve: %d %v", code, body)
	}
}

func insertRunCaller(t *testing.T, st *store.Store, wsID, job, kind, token string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs
		(id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		"run-"+token[:8], wsID, indexedJobID(t, st, wsID, job), kind, "running", "trace", now, now,
		runs.HashActorToken(token)); err != nil {
		t.Fatal(err)
	}
}

func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSkillArchiveRoute(t *testing.T) {
	_, base, dir := startAPI(t)
	md := "---\nname: x\ndescription: Demo.\n---\n\nBody.\n"
	for _, n := range []string{"keep", "old"} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/skills", map[string]any{"name": n, "skill_md": md}); code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", n, code, body)
		}
	}

	code, body, _ := doJSON(t, "POST", base+"/v1/skills/old/archive", nil)
	if code != http.StatusOK || body["archived_at"] == nil || body["archived_at"] == "" {
		t.Fatalf("archive: %d %v", code, body)
	}
	if txt := readFile(t, filepath.Join(dir, "skills", "old", "SKILL.md")); !strings.Contains(txt, "archived_at:") {
		t.Fatalf("SKILL.md has no archived_at:\n%s", txt)
	}

	names, counts := listNames(t, base+"/v1/skills", "skills")
	if !slices.Equal(names, []string{"keep"}) || counts["archived"] != float64(1) || counts["current"] != float64(1) {
		t.Fatalf("default list: %v %v", names, counts)
	}
	names, _ = listNames(t, base+"/v1/skills?archived=true", "skills")
	if !slices.Equal(names, []string{"old"}) {
		t.Fatalf("archived list: %v", names)
	}
	names, _ = listNames(t, base+"/v1/skills?archived=all", "skills")
	if len(names) != 2 {
		t.Fatalf("all list: %v", names)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/skills?archived=maybe", nil); code != http.StatusBadRequest {
		t.Fatalf("bad archived value: %d %v", code, body)
	}

	// A harness change on an archived skill is refused; the name stays reserved.
	code, body, _ = doJSON(t, "PUT", base+"/v1/skills/old", map[string]any{"skill_md": md, "harnesses": map[string]bool{"claude": true}})
	if code != http.StatusConflict || errCode(body) != "archived" {
		t.Fatalf("put harnesses: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/skills", map[string]any{"name": "old", "skill_md": md})
	if code != http.StatusConflict {
		t.Fatalf("create archived name: %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/skills/old/unarchive", nil)
	if code != http.StatusOK || (body["archived_at"] != nil && body["archived_at"] != "") {
		t.Fatalf("unarchive: %d %v", code, body)
	}
	if txt := readFile(t, filepath.Join(dir, "skills", "old", "SKILL.md")); strings.Contains(txt, "archived_at") {
		t.Fatalf("SKILL.md keeps archived_at:\n%s", txt)
	}
	names, _ = listNames(t, base+"/v1/skills", "skills")
	if len(names) != 2 {
		t.Fatalf("list after unarchive: %v", names)
	}

	// A connector skill cannot be archived.
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	src := t.TempDir()
	writeTestFile(t, filepath.Join(src, "SKILL.md"), "---\nname: conn\ndescription: Connector.\n---\n\nBody.\n")
	if _, err := skills.New(st).SyncConnectorSkill(context.Background(), "conn", src, "conn", true); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/skills/conn/archive", nil)
	if code != http.StatusConflict {
		t.Fatalf("archive connector skill: %d %v", code, body)
	}
}

// TestSkillHarnessSwitches: a global skill shows one switch for each harness
// with a skill folder, and each is off for a new skill. A change to one
// harness keeps the links of the other harnesses. The test reads the links
// on disk only after a switch goes on: toolbed leaves the link of a local
// skill on disk when its switch goes off.
func TestSkillHarnessSwitches(t *testing.T) {
	_, base, _ := startAPI(t)
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The two harnesses of the test are installed: toolbed links a skill only into the folder of an installed harness.
	for _, h := range []string{".claude", ".codex"} {
		if err := os.MkdirAll(filepath.Join(userHome, h), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	md := "---\nname: x\ndescription: Demo.\n---\n\nBody.\n"
	if code, body, _ := doJSON(t, "POST", base+"/v1/skills", map[string]any{"name": "linked", "skill_md": md}); code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, body)
	}
	switches := func() map[string]bool {
		t.Helper()
		code, body, _ := doJSON(t, "GET", base+"/v1/skills/linked", nil)
		if code != http.StatusOK {
			t.Fatalf("get: %d %v", code, body)
		}
		out := map[string]bool{}
		for h, on := range body["harnesses"].(map[string]any) {
			out[h], _ = on.(bool)
		}
		return out
	}
	put := func(change map[string]bool) {
		t.Helper()
		if code, body, _ := doJSON(t, "PUT", base+"/v1/skills/linked", map[string]any{"harnesses": change}); code != http.StatusOK {
			t.Fatalf("put %v: %d %v", change, code, body)
		}
	}
	linked := func(h string) bool {
		t.Helper()
		_, err := os.Lstat(filepath.Join(userHome, h, "skills", "linked"))
		return err == nil
	}
	off := map[string]bool{"claude": false, "codex": false, "opencode": false, "omp": false, "grok": false, "pi": false}
	if got := switches(); !maps.Equal(got, off) {
		t.Fatalf("a new skill: %v", got)
	}
	put(map[string]bool{"codex": true})
	if got := switches(); !got["codex"] || got["claude"] || !linked(".codex") || linked(".claude") {
		t.Fatalf("codex on: %v", got)
	}
	put(map[string]bool{"claude": true})
	if got := switches(); !got["codex"] || !got["claude"] || !linked(".codex") || !linked(".claude") {
		t.Fatalf("claude on keeps codex: %v", got)
	}
	// grok has no folder, so it is not installed.
	before := switches()
	code, body, _ := doJSON(t, "PUT", base+"/v1/skills/linked", map[string]any{"harnesses": map[string]bool{"grok": true}})
	if code != http.StatusConflict || errCode(body) != "conflict" ||
		!strings.Contains(fmt.Sprint(body), "Grok is not on this machine. Install Grok first.") {
		t.Fatalf("grok on: %d %v", code, body)
	}
	if got := switches(); !maps.Equal(got, before) {
		t.Fatalf("a refused switch changes nothing: %v", got)
	}
	put(map[string]bool{"codex": false})
	if got := switches(); got["codex"] || !got["claude"] {
		t.Fatalf("codex off keeps claude: %v", got)
	}
	put(map[string]bool{"claude": false})
	if got := switches(); !maps.Equal(got, off) {
		t.Fatalf("the last switch off: %v", got)
	}
}

// TestSkillBuiltinRoutes proves the routes on a skill that Trebi ships: a
// person reads it, archives it, and unarchives it. Each other write is 409
// conflict, and no create gives the provenance builtin.
func TestSkillBuiltinRoutes(t *testing.T) {
	_, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	t.Cleanup(func() { _ = st.Close() })
	src := fstest.MapFS{"SKILL.md": &fstest.MapFile{Data: []byte("---\nname: trebi-apps\ndescription: The rules of an app.\n---\n\n# Rules\n")}}
	if _, err := skills.New(st).SyncBuiltinSkill(context.Background(), "trebi-apps", src); err != nil {
		t.Fatal(err)
	}
	skill := base + "/v1/skills/trebi-apps"

	code, body, _ := doJSON(t, "GET", skill, nil)
	if code != http.StatusOK || body["provenance"] != "builtin" || body["description"] != "The rules of an app." {
		t.Fatalf("get a builtin skill: %d %v", code, body)
	}
	// Each write that changes the skill is a conflict, also a write of a file in its folder.
	for _, tc := range []struct {
		name, method, url string
		body              map[string]any
	}{
		{"update", "PUT", skill, map[string]any{"skill_md": "# Mine\n"}},
		// The delete keeps its confirm gate, as each delete of a skill does.
		{"delete", "DELETE", skill + "?confirm=1", nil},
		{"refresh", "POST", skill + "/refresh", nil},
	} {
		if code, body, _ := doJSON(t, tc.method, tc.url, tc.body); code != http.StatusConflict || errCode(body) != "conflict" ||
			!strings.Contains(fmt.Sprint(body), "Trebi ships it") {
			t.Errorf("%s: %d %v, want 409 conflict", tc.name, code, body)
		}
	}
	if code, body, _ := doRaw(t, "PUT", skill+"/files/notes.md", nil, []byte("notes\n")); code != http.StatusConflict || errCode(body) != "conflict" {
		t.Errorf("a file of a builtin skill: %d %v, want 409 conflict", code, body)
	}
	// No create gives the provenance builtin: nobody could change that skill after.
	if code, body, _ := doJSON(t, "POST", base+"/v1/skills", map[string]any{"name": "mine", "provenance": "builtin", "skill_md": "# Mine\n"}); code != http.StatusBadRequest {
		t.Fatalf("a create with the provenance builtin: %d %v", code, body)
	}

	// A person can archive the skill, and unarchive it.
	code, body, _ = doJSON(t, "POST", skill+"/archive", nil)
	if code != http.StatusOK || body["archived_at"] == nil || body["archived_at"] == "" || body["provenance"] != "builtin" {
		t.Fatalf("archive a builtin skill: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", skill+"/unarchive", nil)
	if code != http.StatusOK || body["archived_at"] != nil {
		t.Fatalf("unarchive a builtin skill: %d %v", code, body)
	}
	if txt := readFile(t, filepath.Join(dir, "skills", "trebi-apps", "SKILL.md")); strings.Contains(txt, "archived_at") || !strings.Contains(txt, "# Rules") {
		t.Fatalf("SKILL.md after the unarchive:\n%s", txt)
	}
}

// TestSkillTemplateScope: the skill routes read a skill of a template by
// template id or name. A template skill is read-only there.
func TestSkillTemplateScope(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	tplCreate(t, base, wsID, "planner")
	q := "?workspace=" + wsID
	skillMD := "---\nname: voice\ndescription: Voice.\n---\nBody\n"
	if code, _, _ := doRaw(t, "PUT", base+"/v1/templates/planner/files/skills/voice/SKILL.md"+q, nil, []byte(skillMD)); code != 201 {
		t.Fatalf("put skill %d", code)
	}
	code, tpl, _ := doJSON(t, "GET", base+"/v1/templates/planner"+q, nil)
	id, _ := tpl["id"].(string)
	dir, _ := tpl["path"].(string)
	if code != 200 || id == "" || dir == "" {
		t.Fatalf("template %d %v", code, tpl)
	}
	skill := base + "/v1/skills/voice?scope=template&owner="
	for _, tc := range []struct {
		url  string
		code int
	}{
		{skill + id, 200},
		{skill + "planner&workspace=" + wsID, 200},
		{skill + "nope&workspace=" + wsID, 404},
		{skill + "tpl_0000000000", 404},
		{base + "/v1/skills/voice?scope=template", 400},
	} {
		code, body, _ := doJSON(t, "GET", tc.url, nil)
		if code != tc.code {
			t.Fatalf("%s: %d %v want %d", tc.url, code, body, tc.code)
		}
		if code == 200 && body["scope"] != "template" {
			t.Fatalf("%s: scope %v", tc.url, body["scope"])
		}
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/skills/voice?scope=nope", nil)
	if code != 400 || !strings.Contains(fmt.Sprint(body), "template") {
		t.Fatalf("bad scope %d %v", code, body)
	}

	// Writes give 403 and keep the file.
	path := filepath.Join(dir, "skills", "voice", "SKILL.md")
	ref := "?scope=template&owner=" + id
	for _, tc := range []struct {
		method, url string
		body        any
		raw         []byte
	}{
		{"PUT", base + "/v1/skills/voice" + ref, map[string]any{"skill_md": "---\nname: voice\ndescription: New.\n---\nNew\n"}, nil},
		{"DELETE", base + "/v1/skills/voice" + ref + "&confirm=1", nil, nil},
		{"POST", base + "/v1/skills/voice/archive" + ref, map[string]any{}, nil},
		{"PUT", base + "/v1/skills/voice/files/notes.md" + ref, nil, []byte("x")},
	} {
		var code int
		var body map[string]any
		if tc.raw != nil {
			code, body, _ = doRaw(t, tc.method, tc.url, nil, tc.raw)
		} else {
			code, body, _ = doJSON(t, tc.method, tc.url, tc.body)
		}
		if code != 403 || errCode(body) != "forbidden" || !strings.Contains(fmt.Sprint(body), "template page") {
			t.Fatalf("%s %s: %d %v", tc.method, tc.url, code, body)
		}
		if data, _ := os.ReadFile(path); string(data) != skillMD {
			t.Fatalf("%s %s changed the file:\n%s", tc.method, tc.url, data)
		}
	}
}
