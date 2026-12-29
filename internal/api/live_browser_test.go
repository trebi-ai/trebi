//go:build live_browser

package api_test

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// clickPoster is the module that the browser runs in the page. It clicks the button, and it waits until the recorder sent the error.
const clickPoster = `export async function probe() {
	document.querySelector("#poster").click();
	await new Promise((done) => setTimeout(done, 4000));
	return { findings: [] };
}`

// TestLiveAppErrorRoundTrip proves the path of an error with a real browser: a person opens an app from the app listener and clicks a button, the page throws, and Trebi gives one problem, one Inbox item, and the usage. The bundles have no recorder. Set TREBI_TEST_BROWSER to the path of Chrome or Chromium.
func TestLiveAppErrorRoundTrip(t *testing.T) {
	path := os.Getenv("TREBI_TEST_BROWSER")
	if path == "" {
		t.Fatal("set TREBI_TEST_BROWSER to the path of Chrome or Chromium")
	}
	browser := chrome.New(path, chrome.Options{})
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	r := startAppRig(t)
	l := apps.NewListener(r.apps, r.art, apps.ListenerOptions{Approvals: r.appr, Elements: lib})
	addr, err := l.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Shutdown(r.ctx) })
	l.SetBridge(r.srv)

	const button, script = `<button id="poster">Show poster</button>`, `<script src="app.js"></script>`
	ids := map[string]string{}
	for name, page := range map[string]string{
		"plain": `<!doctype html><html><head><title>Movies</title></head><body><h1>Movies</h1>` + button + script + `</body></html>`,
		"kit": `<!doctype html><html><head><title>Movies</title><script type="module" src="/_t/app@1/index.js"></script></head><body>` +
			`<t-app title="Movies" nav='[{"id":"movies","label":"Movies","icon":"list"}]'><section data-view="movies">` + button + `</section></t-app>` + script + `</body></html>`,
	} {
		ids[name] = r.save(t, name, map[string]string{
			"trebi.json":  strings.Replace(appPageManifest, `"entry"`, `"runtime":{},"entry"`, 1),
			"index.html":  page,
			"clicker.mjs": clickPoster,
			"app.js":      "document.querySelector(\"#poster\").addEventListener(\"click\", function showPoster() {\n  throw new Error(\"no poster for Blue Velvet\");\n});\n",
		}, map[string]any{"owner": "agent:ops"})
		res, err := browser.Inspect(t.Context(), "http://"+addr+"/apps/"+name+"/", chrome.InspectOptions{
			Viewports: []chrome.Viewport{{Name: "desktop", Width: 1280, Height: 800}}, Probe: "clicker.mjs", Wait: 30 * time.Second})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Logf("%s: %s: %+v", name, res.Browser, res.Pages[0].Findings)
	}

	for name, id := range ids {
		at := r.base + "/v1/apps/" + id
		_, list, _ := doJSON(t, http.MethodGet, at+"/problems", nil)
		if len(rows(t, list)) != 1 {
			t.Fatalf("%s: the problems: %v", name, list)
		}
		row := item(t, list, 0)
		if row["title"] != "Error after “Show poster”" || row["count"] != 1.0 || row["last_version"] != 1.0 {
			t.Errorf("%s: the problem: %v", name, row)
		}
		_, p, _ := doJSON(t, http.MethodGet, at+"/problems/"+row["id"].(string), nil)
		steps, _ := p["steps"].([]any)
		stack, _ := p["stack"].([]any)
		if p["browser"] != "chrome" || !strings.Contains(p["message"].(string), "no poster for Blue Velvet") || len(steps) == 0 || len(stack) == 0 {
			t.Fatalf("%s: the detail: %v", name, p)
		}
		step, frame := steps[len(steps)-1].(map[string]any), stack[0].(map[string]any)
		if step["kind"] != "click" || step["label"] != "Show poster" || frame["file"] != "app.js" || frame["line"] != 2.0 {
			t.Errorf("%s: the last step %v and the first frame %v", name, step, frame)
		}
	}

	// The notice comes 15 seconds after the error.
	for name, id := range ids {
		var titles []any
		waittest.Until(t, "the Inbox item of "+name, func() bool {
			_, inbox, _ := doJSON(t, http.MethodGet, r.base+"/v1/inbox", nil)
			for _, x := range rows(t, inbox) {
				if x := x.(map[string]any); x["subject"] == "app/"+id+"/problems" {
					titles = append(titles, x["title"])
				}
			}
			return len(titles) > 0
		})
		if len(titles) != 1 || titles[0] != "Notes has a new problem" {
			t.Errorf("%s: the Inbox items: %v", name, titles)
		}
		_, use, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+id+"/usage?range=24h", nil)
		if clicks, _ := use["top_clicks"].([]any); use["visits"] != 1.0 || len(clicks) != 1 || clicks[0].(map[string]any)["label"] != "Show poster" {
			t.Errorf("%s: the usage: %v", name, use)
		}
	}
}
