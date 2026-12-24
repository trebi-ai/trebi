package apps

import (
	"context"
	"testing"

	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"
)

// fakeInspector stands for the browser. It gives its findings on the dark run.
type fakeInspector struct {
	findings []chrome.Finding
}

func (f *fakeInspector) Inspect(_ context.Context, _ string, o chrome.InspectOptions) (chrome.InspectResult, error) {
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

func testRenderer(t *testing.T, f *fakeInspector) *Renderer {
	t.Helper()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	return NewRenderer(RenderOptions{Elements: lib, Browser: func() (Inspector, error) { return f, nil }})
}
