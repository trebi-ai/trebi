package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"
)

// fakeInspector stands for the browser. It gives its findings on the dark run.
type fakeInspector struct {
	findings []chrome.Finding
	err      error
	runs     []chrome.InspectOptions
}

func (f *fakeInspector) Inspect(_ context.Context, _ string, o chrome.InspectOptions) (chrome.InspectResult, error) {
	f.runs = append(f.runs, o)
	if f.err != nil {
		return chrome.InspectResult{}, f.err
	}
	res := chrome.InspectResult{Browser: "Fake 1"}
	for _, v := range o.Viewports {
		p := chrome.PageResult{Viewport: v.Name, Theme: o.Themes[0]}
		if o.Themes[0] == "dark" {
			p.PNG = []byte("png " + v.Name)
			for _, x := range f.findings {
				if x.Viewport == v.Name {
					p.Findings = append(p.Findings, x)
				}
			}
		}
		res.Pages = append(res.Pages, p)
	}
	return res, nil
}

func TestRenderPasses(t *testing.T) {
	t.Parallel()
	f := &fakeInspector{}
	rep, out := renderPage(t, testRenderer(t, f))
	if rep.Status != CheckPass || rep.Browser != "Fake 1" || len(rep.Findings) != 0 || len(rep.Shots) != 3 {
		t.Fatalf("the report: %+v", rep)
	}
	if raw, err := os.ReadFile(filepath.Join(out, "phone.png")); err != nil || string(raw) != "png phone" {
		t.Fatalf("the phone shot: %q %v", raw, err)
	}
	var stored RenderReport
	raw, err := os.ReadFile(filepath.Join(out, renderReportFile))
	if err != nil || json.Unmarshal(raw, &stored) != nil || stored.Status != CheckPass {
		t.Fatalf("the report file: %s %v", raw, err)
	}
	if len(f.runs) != 2 || len(f.runs[0].Viewports) != 3 || !f.runs[0].Targets["phone"] || !f.runs[0].Targets["tablet"] || f.runs[0].Targets["desktop"] ||
		len(f.runs[1].Viewports) != 1 || !slices.Equal(f.runs[1].Themes, []string{"light"}) {
		t.Fatalf("the runs: %+v", f.runs)
	}
}

func TestRenderRules(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		finding chrome.Finding
		status  CheckStatus
	}{
		"overflow":          {chrome.Finding{Viewport: "desktop", Kind: "overflow"}, CheckFail},
		"console":           {chrome.Finding{Viewport: "phone", Kind: "console"}, CheckFail},
		"exception":         {chrome.Finding{Viewport: "tablet", Kind: "exception"}, CheckFail},
		"axe serious":       {chrome.Finding{Viewport: "phone", Kind: "axe", Impact: "serious"}, CheckFail},
		"axe critical":      {chrome.Finding{Viewport: "desktop", Kind: "axe", Impact: "critical"}, CheckFail},
		"axe moderate":      {chrome.Finding{Viewport: "phone", Kind: "axe", Impact: "moderate"}, CheckPass},
		"target on a phone": {chrome.Finding{Viewport: "phone", Kind: "target"}, CheckFail},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rep, _ := renderPage(t, testRenderer(t, &fakeInspector{findings: []chrome.Finding{tc.finding}}))
			faults, warnings := 1, 0
			if tc.status == CheckPass {
				faults, warnings = 0, 1
			}
			if rep.Status != tc.status || len(rep.Findings) != faults || len(rep.Warnings) != warnings || len(rep.Lines()) != faults {
				t.Fatalf("the report: %+v", rep)
			}
		})
	}
}

func TestRenderLines(t *testing.T) {
	t.Parallel()
	rep := RenderReport{Status: CheckFail, Findings: []RenderFinding{
		{Size: "phone", Route: "/history", Theme: "dark", Kind: "overflow", Message: "The page is 412 px wide.", Target: "t-table"},
		{Size: "phone", Theme: "light", Kind: "axe", Rule: "color-contrast", Message: "Low contrast"},
	}}
	want := []string{"phone 390×844 #/history: The page is 412 px wide. (t-table)", "phone 390×844 #/ light: color-contrast: Low contrast"}
	if got := rep.Lines(); !slices.Equal(got, want) {
		t.Fatalf("the lines are %q, want %q", got, want)
	}
}

func TestRenderRoutes(t *testing.T) {
	t.Parallel()
	var views []string
	for i := range 14 {
		views = append(views, fmt.Sprintf(`{"name":"View %d","type":"list","record":"car"}`, i))
	}
	raw := `{"schema":"trebi-app/1","kind":"app","title":"Car","records":{"car":{"fields":{"name":{"type":"text"}}}},"views":[` + strings.Join(views, ",") + `]}`
	f := &fakeInspector{}
	rep, err := testRenderer(t, f).Render(context.Background(), writeBundle(t, map[string]string{"trebi.json": raw}), App{Name: "car", Manifest: mustManifest(t, raw)}, 0, "", t.TempDir())
	if err != nil || len(rep.Routes) != defaultMaxRoutes || rep.Routes[1] != "/view-0" || len(rep.Warnings) != 1 || rep.Status != CheckPass {
		t.Fatalf("the report: %+v %v", rep, err)
	}
	if !slices.Equal(f.runs[0].Routes, rep.Routes) {
		t.Fatalf("the routes of the run: %v", f.runs[0].Routes)
	}
}

func TestRenderBrowserProblems(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		find, inspect error
		status        CheckStatus
		reason        string
	}{
		"no browser":         {find: core.ErrNoRenderer, status: CheckSkip, reason: noBrowserText},
		"browser fails":      {inspect: errors.New("it did not start"), status: CheckSkip, reason: "it did not start"},
		"page does not load": {inspect: &chrome.Error{Step: "ready", Message: "timeout"}, status: CheckFail},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewRenderer(RenderOptions{Browser: func() (Inspector, error) {
				if tc.find != nil {
					return nil, tc.find
				}
				return &fakeInspector{err: tc.inspect}, nil
			}})
			rep, _ := renderPage(t, r)
			if rep.Status != tc.status || rep.Reason != tc.reason {
				t.Fatalf("the report: %+v", rep)
			}
		})
	}
}

func testRenderer(t *testing.T, f *fakeInspector) *Renderer {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	return NewRenderer(RenderOptions{Elements: lib, Browser: func() (Inspector, error) { return f, nil }})
}

func renderPage(t *testing.T, r *Renderer) (RenderReport, string) {
	t.Helper()
	out := t.TempDir()
	rep, err := r.Render(context.Background(), writeBundle(t, pageFiles()), App{Name: "notes", Manifest: mustManifest(t, pageManifest)}, 0, "", out)
	if err != nil {
		t.Fatal(err)
	}
	return rep, out
}
