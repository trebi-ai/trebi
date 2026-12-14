package api_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/templates/templatestest"
)

const tplMD = "---\ntitle: Planner\ninputs:\n  - key: tone\n    required: true\n---\n\nYou are {{agent_title}}.\n"

const tplJobMD = "---\ntitle: Weekly\n---\n\nPlan the week in a {{input.tone}} tone.\n"

func TestTemplateRoutes(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	q := "?workspace=" + wsID

	tplCreate(t, base, wsID, "planner")
	code, body, hdr := doJSON(t, "GET", base+"/v1/templates/planner"+q, nil)
	if code != 200 || body["title"] != "Planner" || body["source"] != "workspace" || body["revision"] == nil || hdr.Get("ETag") == "" {
		t.Fatalf("get %d %v", code, body)
	}
	etag := hdr.Get("ETag")

	// A stale If-Match gives 412.
	code, body = doReq(t, "PATCH", base+"/v1/templates/planner"+q, map[string]string{"If-Match": `"stale"`}, map[string]any{"title": "X"})
	if code != 412 || errCode(body) != "precondition_failed" {
		t.Fatalf("stale %d %v", code, body)
	}
	code, body = doReq(t, "PATCH", base+"/v1/templates/planner"+q, map[string]string{"If-Match": etag}, map[string]any{"title": "Planner 2", "icon": "calendar", "instructions": "New text."})
	if code != 200 || body["title"] != "Planner 2" || body["instructions"] != "New text." || body["icon"] != "calendar" {
		t.Fatalf("patch %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/templates/planner"+q, map[string]any{"bogus": 1}); code != 400 {
		t.Fatalf("patch bogus %d %v", code, body)
	}

	// Jobs: add, set, conflict, delete with confirm.
	code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/jobs"+q, map[string]any{"name": "weekly", "title": "Weekly", "prompt": "Plan the week."})
	if code != 201 {
		t.Fatalf("job add %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/jobs"+q, map[string]any{"name": "weekly", "prompt": "x"}); code != 409 {
		t.Fatalf("job add twice %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", base+"/v1/templates/planner/jobs/weekly"+q, map[string]any{"content": tplJobMD}); code != 200 {
		t.Fatalf("job set %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner/jobs/weekly"+q, nil)
	if code != 400 || errCode(body) != "validation" || !strings.Contains(fmt.Sprint(body), "confirm_required") {
		t.Fatalf("job delete without confirm %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner/jobs/weekly"+q+"&confirm=1", nil); code != 200 {
		t.Fatalf("job delete %d %v", code, body)
	}

	// The publish file sets the publish version on the item and the list.
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/planner"+q, nil); code != 200 || !strings.HasPrefix(fmt.Sprint(body["publish_version"]), "0.0.") {
		t.Fatalf("default publish_version %d %v", code, body["publish_version"])
	}
	if issues, ok := body["issues"].([]any); !ok || len(issues) != 0 {
		t.Fatalf("issues %v", body["issues"])
	}
	if code, _, _ = doRaw(t, "PUT", base+"/v1/templates/planner/files/trebi-template.yaml"+q, nil, []byte("version: 2.0.0\n")); code != 201 {
		t.Fatalf("put publish file %d", code)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/planner"+q, nil); code != 200 || body["publish_version"] != "2.0.0" {
		t.Fatalf("publish_version %d %v", code, body["publish_version"])
	}

	// List, copy, official write.
	code, body, _ = doJSON(t, "GET", base+"/v1/templates"+q, nil)
	list, _ := body["templates"].([]any)
	if code != 200 || len(list) != 6 {
		t.Fatalf("list %d %d %v", code, len(list), body)
	}
	if _, has := list[0].(map[string]any)["instructions"]; has {
		t.Fatalf("list item holds the text: %v", list[0])
	}
	for _, it := range list {
		if m, _ := it.(map[string]any); m["name"] == "planner" && m["publish_version"] != "2.0.0" {
			t.Fatalf("list publish_version %v", m["publish_version"])
		}
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/templates?q=research&source=official", nil)
	if list, _ = body["templates"].([]any); code != 200 || len(list) != 1 {
		t.Fatalf("filtered list %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/templates/research/copy"+q, map[string]any{"to": "global", "new_name": "research-mine"})
	if code != 201 || body["source"] != "global" || body["name"] != "research-mine" {
		t.Fatalf("copy %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/templates/research?scope=official", map[string]any{"title": "X"})
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || errCode(body) != "conflict" || details["read_only"] != true {
		t.Fatalf("official write %d %v", code, body)
	}

	// Delete asks for confirm, then answers 204.
	code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner"+q, nil)
	if code != 400 || !strings.Contains(fmt.Sprint(body), "confirm_required") {
		t.Fatalf("delete without confirm %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "DELETE", base+"/v1/templates/planner"+q+"&confirm=1", nil); code != 204 {
		t.Fatalf("delete %d", code)
	}
	if code, _, _ = doJSON(t, "GET", base+"/v1/templates/planner"+q, nil); code != 404 {
		t.Fatalf("get after delete %d", code)
	}
}

func TestTemplatePutAtomic(t *testing.T) {
	base, wsID, wsDir := tplSetup(t)
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")
	if code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/link", map[string]any{"ref": "planner", "description": "Growth lead.", "inputs": map[string]string{"tone": "warm"}}); code != 201 {
		t.Fatalf("link %d %v", code, body)
	}
	code, body, hdr := doJSON(t, "GET", base+"/v1/templates/planner"+q, nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	rev0 := body["revision"].(float64)
	before := streamCount(t, base, "template.updated")

	code, body = doReq(t, "PUT", base+"/v1/templates/planner"+q, map[string]string{"If-Match": hdr.Get("ETag")}, map[string]any{
		"content": tplMD + "More.\n",
		"jobs":    map[string]any{"weekly": tplJobMD, "daily": strings.Replace(tplJobMD, "Weekly", "Daily", 1)},
	})
	if code != 200 || body["revision"].(float64) != rev0+1 {
		t.Fatalf("put %d %v", code, body)
	}
	if n := streamCount(t, base, "template.updated"); n != before+1 {
		t.Fatalf("template.updated frames = %d, want %d", n, before+1)
	}
	// The linked agent gets the new jobs turned off.
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo", "weekly", "JOB.md")); err != nil {
		t.Fatalf("offered job: %v", err)
	}

	// A null job needs confirm.
	code, body, _ = doJSON(t, "PUT", base+"/v1/templates/planner"+q, map[string]any{"jobs": map[string]any{"daily": nil}})
	if code != 400 || !strings.Contains(fmt.Sprint(body), "confirm_required") {
		t.Fatalf("null job without confirm %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/templates/planner"+q, map[string]any{"jobs": map[string]any{"daily": nil}, "confirm": true})
	if code != 200 {
		t.Fatalf("null job with confirm %d %v", code, body)
	}
	data, err := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "daily", "JOB.md"))
	if err != nil || !strings.Contains(string(data), "unlinked_from") || strings.Contains(string(data), "template: planner/daily") {
		t.Fatalf("daily not unlinked: %v\n%s", err, data)
	}

	// A bad job file writes nothing.
	code, body, _ = doJSON(t, "PUT", base+"/v1/templates/planner"+q, map[string]any{"content": tplMD, "jobs": map[string]any{"bad": "---\nbogus: 1\n---\n\nx\n"}})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad job %d %v", code, body)
	}
}

func TestTemplateExportRoutes(t *testing.T) {
	base, wsID, wsDir := tplSetup(t)
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")

	resp, err := http.Get(base + "/v1/templates/planner/export" + q + "&version=1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "planner-1.2.0.trebi-template") {
		t.Fatalf("export %d %v %s", resp.StatusCode, resp.Header, raw)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tar.NewReader(zr).Next(); err != nil || h.Name != "manifest.json" {
		t.Fatalf("first entry %v %v", h, err)
	}

	if code, body, _ := doJSON(t, "GET", base+"/v1/templates/planner/export"+q+"&version=one", nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad version %d %v", code, body)
	}

	req := map[string]any{"scope": "workspace", "workspace": wsID, "path": "out/planner.trebi-template", "version": "1.0.0"}
	code, body, _ := doJSON(t, "POST", base+"/v1/templates/planner/export", req)
	if code != 201 || body["path"] != "out/planner.trebi-template" || body["size"] == nil || body["manifest"] == nil {
		t.Fatalf("export to %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "out", "planner.trebi-template")); err != nil {
		t.Fatal(err)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/export", req); code != 409 || errCode(body) != "conflict" {
		t.Fatalf("export twice %d %v", code, body)
	}
	req["path"] = "../escape.trebi-template"
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/export", req); code != 400 || errCode(body) != "validation" {
		t.Fatalf("escape %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/export", map[string]any{"workspace": wsID}); code != 400 {
		t.Fatalf("no path %d %v", code, body)
	}
}

func TestTemplateFileRoutes(t *testing.T) {
	base, wsID, wsDir := tplSetup(t)
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")
	f := base + "/v1/templates/planner/files"

	if code, _, _ := doRaw(t, "PUT", f+"/skills/tone/SKILL.md"+q, nil, []byte("---\nname: tone\ndescription: Tone.\n---\nBody\n")); code != 201 {
		t.Fatalf("put new %d", code)
	}
	if code, _, _ := doRaw(t, "PUT", f+"/notes.txt"+q, nil, []byte("one")); code != 201 {
		t.Fatalf("put notes %d", code)
	}
	if code, _, _ := doRaw(t, "PUT", f+"/notes.txt"+q, nil, []byte("two")); code != 200 {
		t.Fatalf("put again %d", code)
	}
	// A bad TEMPLATE.md write is refused.
	code, body, _ := doRaw(t, "PUT", f+"/TEMPLATE.md"+q, nil, []byte("---\nbogus: 1\n---\n"))
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad TEMPLATE.md %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", f+q+"&recursive=1", nil)
	if code != 200 || !strings.Contains(fmt.Sprint(body), "notes.txt") || !strings.Contains(fmt.Sprint(body), "TEMPLATE.md") {
		t.Fatalf("list %d %v", code, body)
	}
	resp, err := http.Get(f + "/notes.txt" + q)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "two" {
		t.Fatalf("get %q", got)
	}
	if code, body, _ = doJSON(t, "POST", f+"/move"+q, map[string]any{"from": "notes.txt", "to": "docs/notes.txt"}); code != 200 {
		t.Fatalf("move %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/planner/folders/empty"+q, nil); code != 201 {
		t.Fatalf("mkdir %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner/folders/docs"+q, nil); code != 400 {
		t.Fatalf("rmdir without confirm %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner/folders/docs"+q+"&confirm=1", nil); code != 200 {
		t.Fatalf("rmdir %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", f+"/skills/tone/SKILL.md"+q, nil); code != 200 {
		t.Fatalf("delete %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "templates", "planner", "docs")); !os.IsNotExist(err) {
		t.Fatalf("docs folder stays: %v", err)
	}
	// An official template reads, but does not write.
	code, body, _ = doJSON(t, "GET", base+"/v1/templates/research/files?scope=official", nil)
	if code != 200 || !strings.Contains(fmt.Sprint(body), "TEMPLATE.md") {
		t.Fatalf("official list %d %v", code, body)
	}
	if code, _, _ = doRaw(t, "PUT", base+"/v1/templates/research/files/x.txt?scope=official", nil, []byte("x")); code != 409 {
		t.Fatalf("official put %d", code)
	}
}

func TestAgentLinkRoutes(t *testing.T) {
	base, wsID, wsDir := tplSetup(t)
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")
	doJSON(t, "POST", base+"/v1/templates/planner/jobs"+q, map[string]any{"name": "weekly", "prompt": "Plan the week in a {{input.tone}} tone."})
	a := base + "/v1/workspaces/" + wsID + "/agents/cmo"

	if code, body, _ := doJSON(t, "POST", a+"/link", map[string]any{"ref": "planner"}); code != 400 || !strings.Contains(fmt.Sprint(body), "tone") {
		t.Fatalf("missing input %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "POST", a+"/link", map[string]any{"ref": "nope", "inputs": map[string]string{"tone": "x"}}); code != 404 {
		t.Fatalf("unknown ref %d %v", code, body)
	}
	code, body, _ := doJSON(t, "POST", a+"/link", map[string]any{"ref": "planner", "title": "CMO", "description": "Growth lead.", "inputs": map[string]string{"tone": "warm"}})
	jobs, _ := body["jobs"].([]any)
	if code != 201 || len(jobs) != 1 {
		t.Fatalf("link new %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", a+"/link", map[string]any{"ref": "planner", "inputs": map[string]string{"tone": "warm"}}); code != 409 {
		t.Fatalf("link twice %d %v", code, body)
	}
	own := base + "/v1/workspaces/" + wsID + "/agents/cfo"
	if code, body, _ = doJSON(t, "PUT", own, map[string]any{"title": "CFO", "description": "Money.", "prompt": "Count."}); code != 201 {
		t.Fatalf("own agent %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", own+"/link", map[string]any{"ref": "planner", "inputs": map[string]string{"tone": "dry"}, "move_to_notes": true}); code != 200 {
		t.Fatalf("link existing %d %v", code, body)
	}

	code, body, hdr := doJSON(t, "GET", a+"/template", nil)
	tpl, _ := body["template"].(map[string]any)
	if code != 200 || body["link"] != "linked" || tpl["ref"] != "planner" || tpl["title"] != "Planner" || hdr.Get("ETag") == "" {
		t.Fatalf("template get %d %v", code, body)
	}
	code, body = doReq(t, "PATCH", a+"/template", map[string]string{"If-Match": `"stale"`}, map[string]any{"inputs": map[string]any{"tone": "dry"}})
	if code != 412 {
		t.Fatalf("stale inputs %d %v", code, body)
	}
	code, body = doReq(t, "PATCH", a+"/template", map[string]string{"If-Match": hdr.Get("ETag")}, map[string]any{"inputs": map[string]any{"tone": "dry"}})
	tpl, _ = body["template"].(map[string]any)
	if code != 200 || fmt.Sprint(tpl["inputs"]) != "map[tone:dry]" {
		t.Fatalf("set inputs %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", a+"/template", map[string]any{"inputs": map[string]any{"colour": "red"}}); code != 400 {
		t.Fatalf("undeclared input %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", a+"/unlink", map[string]any{})
	from, _ := body["unlinked_from"].(map[string]any)
	if code != 200 || from["ref"] != "planner" {
		t.Fatalf("unlink %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", a+"/unlink", map[string]any{}); code != 409 {
		t.Fatalf("unlink twice %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", a+"/relink", map[string]any{"move_to_notes": true})
	if code != 200 || body["link"] != "linked" {
		t.Fatalf("relink %d %v", code, body)
	}
	data, _ := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "AGENT.md"))
	if strings.Contains(string(data), "unlinked_from") {
		t.Fatalf("AGENT.md after relink:\n%s", data)
	}
}

func TestJobLinkRoutes(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeLinked(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "linked-ws")
	j := base + "/v1/jobs/cmo%2Fweekly"
	q := "?workspace=" + wsID

	code, body, _ := doJSON(t, "GET", j+"/template"+q, nil)
	if code != 200 || body["linked"] != true || body["ref"] != "planner" || !strings.Contains(fmt.Sprint(body["template_prompt"]), "warm") {
		t.Fatalf("compare %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", j+"/unlink"+q, map[string]any{})
	from, _ := body["unlinked_from"].(map[string]any)
	if code != 200 || from["ref"] != "planner/weekly" {
		t.Fatalf("unlink %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", j+q, nil)
	if code != 200 || body["link"] != "unlinked" || body["template"] != nil {
		t.Fatalf("job after unlink %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", j+"/unlink"+q, map[string]any{}); code != 409 {
		t.Fatalf("unlink twice %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", j+"/relink"+q, map[string]any{"move_to_notes": true}); code != 200 {
		t.Fatalf("relink %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", j+q, nil)
	if code != 200 || body["link"] != "linked" || !strings.Contains(fmt.Sprint(body["notes"]), "Skip holidays.") {
		t.Fatalf("job after relink %d %v", code, body)
	}
}

func TestAgentTemplatesRouteGone(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	if code, _, _ := doJSON(t, "GET", base+"/v1/agent-templates", nil); code != 404 {
		t.Fatalf("agent-templates %d", code)
	}
	code, body, _ := doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/old", map[string]any{"title": "Old", "template": "research"})
	if code != 400 || errCode(body) != "validation" || !strings.Contains(fmt.Sprint(body), "link") {
		t.Fatalf("PUT with template %d %v", code, body)
	}
}

func TestUnlinkedFromAndTitleWire(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeLinked(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "linked-ws")
	q := "?workspace=" + wsID

	code, job, _ := doJSON(t, "GET", base+"/v1/jobs/cmo%2Fweekly"+q, nil)
	tpl, _ := job["template"].(map[string]any)
	if code != 200 || tpl["title"] != "Planner" || job["link"] != "linked" {
		t.Fatalf("job %d %v", code, job)
	}
	code, list, _ := doJSON(t, "GET", base+"/v1/jobs"+q, nil)
	if code != 200 || !strings.Contains(fmt.Sprint(list["jobs"]), "linked") {
		t.Fatalf("job list %d %v", code, list)
	}
	doJSON(t, "POST", base+"/v1/jobs/cmo%2Fweekly/unlink"+q, map[string]any{})
	doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/unlink", map[string]any{})
	for _, url := range []string{base + "/v1/jobs/cmo%2Fweekly" + q, base + "/v1/workspaces/" + wsID + "/agents/cmo"} {
		code, body, _ := doJSON(t, "GET", url, nil)
		from, _ := body["unlinked_from"].(map[string]any)
		if code != 200 || body["link"] != "unlinked" || from["ref"] == nil || from["revision"] == nil || from["at"] == nil {
			t.Fatalf("%s %d %v", url, code, body)
		}
	}
}

func TestTemplateCheckRoutes(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	tplCreate(t, base, wsID, "planner")
	bundle := tplBundle(t, base, wsID, "planner")
	check := base + "/v1/templates/sources/check"

	code, body, _ := doRaw(t, "POST", check+"?filename=planner.trebi-template&workspace="+wsID, nil, bundle)
	if code != 200 || body["can_import"] != true || body["trust"] != "community" || body["updates"] != "none" || body["id"] == nil {
		t.Fatalf("check %d %v", code, body)
	}
	id := fmt.Sprint(body["id"])
	if tpl, _ := body["template"].(map[string]any); tpl["id"] != nil && tpl["id"] != "" || tpl["source"] != "installed" {
		t.Fatalf("staged template %v", body["template"])
	}
	if conflicts, _ := body["conflicts"].([]any); len(conflicts) != 1 {
		t.Fatalf("conflicts %v", body["conflicts"])
	}
	if code, body, _ = doJSON(t, "GET", check+"/"+id, nil); code != 200 || body["id"] != id {
		t.Fatalf("get check %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", check+"/chk_nope", nil); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("missing check %d %v", code, body)
	}

	// A file that is no bundle gives the check rows.
	code, body, _ = doRaw(t, "POST", check, nil, []byte("not a bundle"))
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 422 || errCode(body) != "validation" || details["results"] == nil {
		t.Fatalf("bad bundle %d %v", code, body)
	}
	// An empty JSON body names no source.
	if code, body, _ = doJSON(t, "POST", check, map[string]any{}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("no source %d %v", code, body)
	}
}

func TestTemplateImportRoute(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	tplCreate(t, base, wsID, "planner")
	bundle := tplBundle(t, base, wsID, "planner")
	check := func() string {
		_, body, _ := doRaw(t, "POST", base+"/v1/templates/sources/check?workspace="+wsID, nil, bundle)
		return fmt.Sprint(body["id"])
	}
	imp := base + "/v1/templates/import"

	// The workspace holds a template of this name.
	code, body, _ := doJSON(t, "POST", imp, map[string]any{"source": map[string]any{"check_id": check()}, "scope": "workspace", "workspace": wsID})
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || errCode(body) != "conflict" || details["conflict"] == nil {
		t.Fatalf("clash %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", imp, map[string]any{"source": map[string]any{"check_id": "chk_nope"}, "scope": "global"}); code != 404 {
		t.Fatalf("expired %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", imp, map[string]any{"source": map[string]any{"check_id": check()}, "scope": "global"})
	if code != 201 || body["source"] != "installed" || body["trust"] != "community" || body["install"] == nil || body["read_only"] != true {
		t.Fatalf("import %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/planner?scope=installed", nil); code != 200 || body["source"] != "installed" {
		t.Fatalf("get installed %d %v", code, body)
	}
	// An installed template is read-only.
	if code, _, _ = doRaw(t, "PUT", base+"/v1/templates/planner/files/x.txt?scope=installed", nil, []byte("x")); code != 409 {
		t.Fatalf("put installed %d", code)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/planner/files?scope=installed&recursive=1", nil); code != 200 || !strings.Contains(fmt.Sprint(body), "TEMPLATE.md") {
		t.Fatalf("list installed %d %v", code, body)
	}
	// Uninstall asks to confirm, then removes the install.
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner?scope=installed", nil); code != 400 {
		t.Fatalf("uninstall without confirm %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "DELETE", base+"/v1/templates/planner?scope=installed&confirm=true", nil); code != 204 {
		t.Fatalf("uninstall %d %v", code, body)
	}
	if code, _, _ = doJSON(t, "GET", base+"/v1/templates/planner?scope=installed", nil); code != 404 {
		t.Fatalf("after uninstall %d", code)
	}
}

func TestTemplateUpdateRoutes(t *testing.T) {
	gh := ghfake.New()
	t.Cleanup(gh.Close)
	t.Setenv(githublink.EnvAPI, gh.API.URL)
	files := map[string]ghfake.File{
		"tpl/TEMPLATE.md":         {Body: "---\ntitle: Weekly\n---\n\nPlan the week.\n"},
		"tpl/trebi-template.yaml": {Body: "version: 1.0.0\n"},
	}
	gh.Push("acme/pack", "main", files)
	base, wsID, _ := tplSetup(t)
	code, body, _ := doJSON(t, "POST", base+"/v1/templates/import", map[string]any{"source": map[string]any{"url": "acme/pack/tpl@main"}, "scope": "global"})
	if code != 201 {
		t.Fatalf("import %d %v", code, body)
	}
	upd := base + "/v1/templates/tpl/update"
	if code, body, _ = doJSON(t, "GET", upd, nil); code != 409 {
		t.Fatalf("preview with no update %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/nope/update", nil); code != 400 {
		t.Fatalf("preview of a missing install %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/check-updates", map[string]any{}); code != 200 || len(body["updates"].([]any)) != 0 {
		t.Fatalf("check current %d %v", code, body)
	}

	files["tpl/TEMPLATE.md"] = ghfake.File{Body: "---\ntitle: Weekly\n---\n\nPlan the week well.\n"}
	files["tpl/trebi-template.yaml"] = ghfake.File{Body: "version: 1.1.0\n"}
	gh.Push("acme/pack", "main", files)
	if code, body, _ = doJSON(t, "POST", base+"/v1/templates/check-updates", map[string]any{"name": "tpl"}); code != 200 || len(body["updates"].([]any)) != 1 {
		t.Fatalf("check %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", upd, nil)
	changes, _ := body["changes"].(map[string]any)
	instr, _ := changes["instructions"].(map[string]any)
	if code != 200 || body["from"] != "1.0.0" || body["to"] != "1.1.0" || instr["changed"] != true || body["check_id"] == nil || body["agents"] == nil {
		t.Fatalf("preview %d %v", code, body)
	}
	checkID := body["check_id"]
	if code, body, _ = doJSON(t, "POST", upd, map[string]any{}); code != 400 {
		t.Fatalf("apply with no check %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", upd, map[string]any{"check_id": "chk_nope"}); code != 404 {
		t.Fatalf("apply with a bad check %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", upd, map[string]any{"check_id": checkID, "values": map[string]any{wsID + "/ghost": map[string]any{"a": "b"}}})
	install, _ := body["install"].(map[string]any)
	errs, _ := body["value_errors"].([]any)
	if code != 200 || body["source"] != "installed" || install["version"] != "1.1.0" || len(errs) != 1 {
		t.Fatalf("apply %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", upd, map[string]any{"check_id": checkID}); code != 409 {
		t.Fatalf("second apply %d %v", code, body)
	}
}

// tplBundle exports a template of the workspace and returns the bundle.
func tplBundle(t *testing.T, base, wsID, name string) []byte {
	t.Helper()
	resp, err := http.Get(base + "/v1/templates/" + name + "/export?workspace=" + wsID + "&version=1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("export %d %s", resp.StatusCode, raw)
	}
	return raw
}

func TestTemplateCatalogRoute(t *testing.T) {
	base := startTemplateCatalogAPI(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/templates/catalog", nil)
	entries, _ := body["entries"].([]any)
	if code != 200 || len(entries) != 2 || body["offline"] != false || body["stale"] != false || body["generated_at"] == nil {
		t.Fatalf("list %d %v", code, body)
	}
	if first, _ := entries[0].(map[string]any); first["name"] != "inbox" || first["featured"] != true || first["trust"] != "official" || first["built_in"] != nil || first["needs"] == nil {
		t.Fatalf("first row %v", first)
	}
	for _, c := range []struct {
		query string
		want  int
	}{{"?publisher=acme", 1}, {"?featured=true", 1}, {"?tag=work&tag=home", 0}, {"?tag=work", 2}, {"?q=helper", 1}, {"?limit=1", 2}} {
		code, body, _ = doJSON(t, "GET", base+"/v1/templates/catalog"+c.query, nil)
		if got, _ := body["entries"].([]any); code != 200 || len(got) != c.want && c.query != "?limit=1" {
			t.Fatalf("%s: %d %v", c.query, code, body)
		}
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/catalog?limit=1", nil); body["next_cursor"] != "1" {
		t.Fatalf("page %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/catalog?works_with=true", nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("works_with with no workspace %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/templates/catalog?cursor=x", nil); code != 400 {
		t.Fatalf("bad cursor %d %v", code, body)
	}
}

func TestTemplateCatalogInstallRoute(t *testing.T) {
	base := startTemplateCatalogAPI(t)
	check := base + "/v1/templates/sources/check"
	code, body, _ := doJSON(t, "POST", check, map[string]any{"catalog": "acme-helper"})
	cat, _ := body["catalog"].(map[string]any)
	if code != 200 || body["kind"] != "catalog" || body["trust"] != "reviewed" || body["updates"] != "approve" || body["can_import"] != true || cat["version"] != "1.0.0" {
		t.Fatalf("check %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", check, map[string]any{"catalog": "nope"}); code != 404 {
		t.Fatalf("unknown %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/templates/import", map[string]any{"source": map[string]any{"catalog": "acme-helper", "version": "1.0.0"}, "scope": "global"})
	install, _ := body["install"].(map[string]any)
	if code != 201 || body["source"] != "installed" || body["trust"] != "reviewed" || install["kind"] != "catalog" || install["catalog"] != "acme-helper" {
		t.Fatalf("import %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/templates/catalog?q=helper", nil)
	entries, _ := body["entries"].([]any)
	row, _ := entries[0].(map[string]any)
	if got, _ := row["installed"].([]any); code != 200 || len(got) != 1 {
		t.Fatalf("installed %d %v", code, row)
	}
	// An official template comes with Trebi.
	code, body, _ = doJSON(t, "POST", base+"/v1/templates/import", map[string]any{"source": map[string]any{"catalog": "inbox"}, "scope": "global"})
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || errCode(body) != "conflict" || details["built_in"] != true {
		t.Fatalf("official %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", check, map[string]any{"catalog": "inbox"})
	if code != 200 || body["can_import"] != false || body["trust"] != "official" {
		t.Fatalf("official check %d %v", code, body)
	}
}

func tplCreate(t *testing.T, base, wsID, name string) {
	t.Helper()
	code, body, _ := doJSON(t, "POST", base+"/v1/templates", map[string]any{
		"scope": "workspace", "workspace": wsID, "name": name, "content": tplMD,
	})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
}

func tplSetup(t *testing.T) (base, wsID, wsDir string) {
	t.Helper()
	srv, base, _ := startAPI(t)
	snap, keys := templatestest.Official(t)
	srv.Workspaces().Templates().WithOfficial(snap, keys)
	wsDir = t.TempDir()
	wsID = addWorkspace(t, base, wsDir, "tpl-ws")
	return base, wsID, wsDir
}

// streamCount counts the frames of one topic on the bus.
func streamCount(t *testing.T, base, topic string) int {
	t.Helper()
	resp, err := http.Get(base + "/v1/stream?follow=0&cursor=0&topics=" + topic)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return strings.Count(string(raw), topic)
}

// templateCatalogFixture serves a signed template index with two templates:
// acme-helper (publisher acme) and inbox (publisher trebi).
func templateCatalogFixture(t *testing.T) (url string, pub ed25519.PublicKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle := func(name, publisher string) []byte {
		tree := fstest.MapFS{templates.FileTemplate: {Data: []byte("---\ntitle: " + name + "\ndescription: Plan the week.\ntags: [work]\n---\n\nPlan the week.\n")}}
		tpl, err := templates.LoadFS(tree, name)
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest("1.0.0", nil)
		m.Publisher = publisher
		var buf bytes.Buffer
		if _, err := templates.Pack(&buf, tree, m); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	bundles := map[string][]byte{"acme-helper": bundle("acme-helper", "acme"), "inbox": bundle("inbox", "trebi")}
	var idx []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/v1/templates/"); {
		case p == "index.json":
			_, _ = w.Write(idx)
		case p == "index.json.sig":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, idx))))
		case strings.HasPrefix(p, "snapshots/"):
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "snapshots/"), "/")
			_, _ = w.Write(bundles[name])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	index := registry.TemplateIndex{Format: registry.TemplateIndexFormat, GeneratedAt: "2026-12-01T00:00:00Z"}
	for _, e := range []struct{ name, publisher string }{{"acme-helper", "acme"}, {"inbox", "trebi"}} {
		sum := sha256.Sum256(bundles[e.name])
		index.Entries = append(index.Entries, registry.TemplateIndexEntry{
			Name: e.name, Title: e.name, Description: "Plan the week.", Publisher: e.publisher, Trust: "official", Tags: []string{"work"}, Featured: e.publisher == "trebi",
			Connectors: []string{"email"}, Latest: "1.0.0",
			Versions: []registry.IndexVersion{{Version: "1.0.0", Digest: "sha256:" + hex.EncodeToString(sum[:]), URL: srv.URL + "/v1/templates/snapshots/" + e.name + "/1.0.0.tar.gz"}},
		})
	}
	if idx, err = json.Marshal(index); err != nil {
		t.Fatal(err)
	}
	return srv.URL + "/v1", pub
}

func startTemplateCatalogAPI(t *testing.T) string {
	t.Helper()
	catURL, pub := templateCatalogFixture(t)
	return startCatalogAPIWith(t, func(string) registry.Config {
		return registry.Config{
			Registries:  []config.Registry{{Name: "trebi", URL: catURL, Kind: config.RegistryTrebi}},
			CatalogKeys: []ed25519.PublicKey{pub},
		}
	})
}

func TestTemplateJobPatchRoute(t *testing.T) {
	srv, base, dir := startAPI(t)
	snap, keys := templatestest.Official(t)
	srv.Workspaces().Templates().WithOfficial(snap, keys)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "tpl-ws")
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")
	if code, body, _ := doJSON(t, "POST", base+"/v1/templates/planner/jobs"+q, map[string]any{"name": "weekly", "prompt": "Plan.", "harness": "claude"}); code != 201 {
		t.Fatalf("job add %d %v", code, body)
	}
	p := base + "/v1/templates/planner/jobs/weekly" + q
	code, body, hdr := doJSON(t, "PATCH", p, map[string]any{"harness": map[string]any{"model": "opus"}, "memory": true, "prompt": "Plan the week."})
	jobs, _ := body["jobs"].([]any)
	if code != 200 || hdr.Get("ETag") == "" || len(jobs) != 1 {
		t.Fatalf("patch %d %v", code, body)
	}
	j, _ := jobs[0].(map[string]any)
	h, _ := j["harness"].(map[string]any)
	if j["memory"] != true || j["prompt"] != "Plan the week." || h["name"] != "claude" || h["model"] != "opus" {
		t.Fatalf("job %v", j)
	}
	if code, body, _ = doJSON(t, "PATCH", p, map[string]any{"memory": nil}); code != 200 {
		t.Fatalf("remove memory %d %v", code, body)
	}
	if j, _ = body["jobs"].([]any)[0].(map[string]any); j["memory"] != nil {
		t.Fatalf("memory after null %v", j)
	}
	if code, body, _ = doJSON(t, "PATCH", base+"/v1/templates/planner/jobs/none"+q, map[string]any{"title": "X"}); code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown job %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", p, map[string]any{"bogus": 1}); code != 400 || !strings.Contains(fmt.Sprint(body), "memory") {
		t.Fatalf("unknown key %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PATCH", p, map[string]any{"prompt": 3}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("prompt type %d %v", code, body)
	}
	if code, body = doReq(t, "PATCH", p, map[string]string{"If-Match": `"stale"`}, map[string]any{"title": "X"}); code != 412 || errCode(body) != "precondition_failed" {
		t.Fatalf("stale %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", base+"/v1/templates/research/jobs/research?scope=official", map[string]any{"title": "X"})
	details, _ := body["error"].(map[string]any)["details"].(map[string]any)
	if code != 409 || details["read_only"] != true {
		t.Fatalf("official %d %v", code, body)
	}
	// A run of an agent cannot change a template.
	if code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/link", map[string]any{"ref": "planner", "description": "Growth lead.", "inputs": map[string]string{"tone": "warm"}}); code != 201 {
		t.Fatalf("link %d %v", code, body)
	}
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	tok := "tpl-token-0000000000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", tok, "running")
	if code, body = doScoped(t, "PATCH", p, tok, map[string]any{"title": "X"}); code != http.StatusForbidden {
		t.Fatalf("run token %d %v", code, body)
	}
}

func TestTemplateJobAddMemory(t *testing.T) {
	base, wsID, wsDir := tplSetup(t)
	q := "?workspace=" + wsID
	tplCreate(t, base, wsID, "planner")
	if code, body, _ := doJSON(t, "POST", base+"/v1/templates/planner/jobs"+q, map[string]any{"name": "weekly", "prompt": "Plan.", "memory": true}); code != 201 {
		t.Fatalf("job add %d %v", code, body)
	}
	data, err := os.ReadFile(filepath.Join(wsDir, "templates", "planner", "jobs", "weekly", "JOB.md"))
	if err != nil || !strings.Contains(string(data), "memory: true") {
		t.Fatalf("JOB.md %v\n%s", err, data)
	}
}

func TestAgentModelSourceFromTemplate(t *testing.T) {
	base, wsID, _ := tplSetup(t)
	content := strings.Replace(tplMD, "title: Planner\n", "title: Planner\ndefaults:\n  harness:\n    name: claude\n    model: opus\n", 1)
	if code, body, _ := doJSON(t, "POST", base+"/v1/templates", map[string]any{"scope": "workspace", "workspace": wsID, "name": "planner", "content": content}); code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	a := base + "/v1/workspaces/" + wsID + "/agents/cmo"
	if code, body, _ := doJSON(t, "POST", a+"/link", map[string]any{"ref": "planner", "description": "Growth lead.", "inputs": map[string]string{"tone": "warm"}}); code != 201 {
		t.Fatalf("link %d %v", code, body)
	}
	code, body, _ := doJSON(t, "GET", a, nil)
	if code != 200 || body["model_source"] != "template" || body["resolved_model"] != "opus" || body["harness_source"] != "template" {
		t.Fatalf("agent %d model %v/%v harness %v", code, body["resolved_model"], body["model_source"], body["harness_source"])
	}
}
