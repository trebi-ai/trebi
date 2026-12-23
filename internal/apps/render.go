package apps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/chrome"
	"github.com/trebi-ai/trebi-artifacts/elements"
)

// StepRender opens the page of the version in a hidden browser.
const StepRender CheckStep = "render"

// RenderSize is one screen size of the render step.
type RenderSize struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// RenderFinding is one fault of a page.
type RenderFinding struct {
	Size    string `json:"size"`
	Route   string `json:"route"`
	Theme   string `json:"theme"`
	Kind    string `json:"kind"`
	Impact  string `json:"impact,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Target  string `json:"target,omitempty"`
	Message string `json:"message"`
}

// RenderShot is the screenshot of one size. File is a name in the folder of the report.
type RenderShot struct {
	Size   string `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	File   string `json:"file"`
}

// RenderReport is the result of the render step of one version.
type RenderReport struct {
	Status    CheckStatus     `json:"status"`
	Reason    string          `json:"reason,omitempty"`
	Browser   string          `json:"browser,omitempty"`
	Routes    []string        `json:"routes"`
	Shots     []RenderShot    `json:"shots"`
	Findings  []RenderFinding `json:"findings"`
	Warnings  []RenderFinding `json:"warnings,omitempty"`
	CheckedAt time.Time       `json:"checked_at"`
}

// Inspector opens a page at several sizes. *chrome.Browser implements it.
type Inspector interface {
	Inspect(ctx context.Context, url string, o chrome.InspectOptions) (chrome.InspectResult, error)
}

// RenderOptions configures the render step. The zero value gives the defaults, with no page library.
type RenderOptions struct {
	// Browser finds the browser of this machine. Its error artifacts.ErrNoRenderer says that there is none.
	Browser  func() (Inspector, error)
	Elements *elements.Library
	// Timeout is the limit of one render.
	Timeout   time.Duration
	MaxRoutes int
	Now       func() time.Time
}

// Renderer opens the pages of an app version and reports their faults.
type Renderer struct {
	o   RenderOptions
	log *slog.Logger
}

const (
	defaultRenderTimeout = 90 * time.Second
	defaultMaxRoutes     = 12
	renderReportFile     = "render.json"
	probeScript          = "/_t/" + kitBuild + "/probe.js"
	noBrowserText        = "No Chrome or Chromium on this machine; the render check did not run."
)

// The sizes of the render step. The first is the phone.
var renderSizes = []RenderSize{{"phone", 390, 844}, {"tablet", 820, 1180}, {"desktop", 1280, 800}} //nolint:gochecknoglobals // read-only

// NewRenderer makes the renderer.
func NewRenderer(o RenderOptions) *Renderer {
	if o.Browser == nil {
		o.Browser = func() (Inspector, error) {
			p, err := chrome.FindBrowser()
			if err != nil {
				return nil, err
			}
			return chrome.New(p, chrome.Options{}), nil
		}
	}
	o.Timeout = cmp.Or(o.Timeout, defaultRenderTimeout)
	o.MaxRoutes = cmp.Or(o.MaxRoutes, defaultMaxRoutes)
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Renderer{o: o, log: slog.Default().With("source", "apps")}
}

// Render serves the bundle in dir on a private address, opens its page and each declared view at each size, and writes the screenshots and the report into out. db holds the records of the check; empty serves none. servicePort is the port of the running service, or 0. A fault of the page is a finding of the report, not an error. With no browser, or a browser that fails, the status is skip. Errors: I/O errors, and the end of ctx or of the limit of the render.
func (r *Renderer) Render(ctx context.Context, dir string, a App, servicePort int, db, out string) (RenderReport, error) {
	rep := RenderReport{Status: CheckPass, Routes: []string{""}, Shots: []RenderShot{}, Findings: []RenderFinding{}, CheckedAt: r.o.Now().UTC()}
	for _, v := range a.Manifest.Views {
		rep.Routes = append(rep.Routes, "/"+url.PathEscape(v.key()))
	}
	if n := len(rep.Routes); n > r.o.MaxRoutes {
		rep.Warnings = append(rep.Warnings, RenderFinding{Kind: "routes",
			Message: fmt.Sprintf("The check opened %d of the %d pages.", r.o.MaxRoutes, n)})
		rep.Routes = rep.Routes[:r.o.MaxRoutes]
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return rep, err
	}
	ctx, cancel := context.WithTimeout(ctx, r.o.Timeout)
	defer cancel()

	opts := PreviewOptions{Files: os.DirFS(dir), Elements: r.o.Elements, ServicePort: servicePort}
	if db != "" {
		h, done := previewRecords(a.Name, db, a.Manifest)
		defer done()
		opts.Records = h
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return rep, err
	}
	srv := &http.Server{Handler: NewPreview(a, opts), ReadHeaderTimeout: readHeaderTimeout}
	go func() { _ = srv.Serve(ln) }() // ends with Close
	defer func() { _ = srv.Close() }()

	if err := r.inspect(ctx, "http://"+ln.Addr().String()+appBase(a.Name), &rep, out); err != nil {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		var step *chrome.Error
		switch {
		case errors.Is(err, core.ErrNoRenderer):
			rep.Status, rep.Reason = CheckSkip, noBrowserText
		case errors.As(err, &step) && step.Step == "ready":
			// The browser runs, and the page does not load.
			rep.Findings = append(rep.Findings, RenderFinding{Kind: "not_ready", Message: "The page did not load in time."})
		default:
			// The error of a browser can end with its stack. The reason has its first line only.
			first, _, _ := strings.Cut(err.Error(), "\n")
			rep.Status, rep.Reason = CheckSkip, first[:min(len(first), 300)]
		}
		if rep.Status == CheckSkip {
			r.log.WarnContext(ctx, "app render skipped", "name", a.Name, "reason", rep.Reason)
		}
	}
	if len(rep.Findings) > 0 {
		rep.Status = CheckFail
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		return rep, err
	}
	return rep, os.WriteFile(filepath.Join(out, renderReportFile), raw, 0o600)
}

// inspect opens each route in the dark theme at each size, and then the entry in the light theme on a phone, for its contrast.
func (r *Renderer) inspect(ctx context.Context, target string, rep *RenderReport, out string) error {
	browser, err := r.o.Browser()
	if err != nil {
		return err
	}
	o := chrome.InspectOptions{Routes: rep.Routes, Themes: []string{"dark"}, Probe: probeScript, Targets: map[string]bool{}}
	for i, s := range renderSizes {
		v := chrome.Viewport{Name: s.Name, Width: s.Width, Height: s.Height, Scale: 1}
		if i < 2 { // a phone and a tablet
			v.Mobile, v.Touch = true, true
			o.Targets[s.Name] = true
		}
		if i == 0 {
			v.Scale = 2 // a sharp screenshot
		}
		o.Viewports = append(o.Viewports, v)
	}
	res, err := browser.Inspect(ctx, target, o)
	if err != nil {
		return err
	}
	rep.Browser = res.Browser
	for _, p := range res.Pages {
		rep.add(p.Findings)
		i := slices.IndexFunc(renderSizes, func(s RenderSize) bool { return s.Name == p.Viewport })
		if p.PNG == nil || i < 0 {
			continue
		}
		shot := RenderShot{Size: p.Viewport, Width: renderSizes[i].Width, Height: renderSizes[i].Height, File: p.Viewport + ".png"}
		if err := os.WriteFile(filepath.Join(out, shot.File), p.PNG, 0o600); err != nil {
			return err
		}
		rep.Shots = append(rep.Shots, shot)
	}
	o.Viewports, o.Routes, o.Themes = o.Viewports[:1], []string{""}, []string{"light"}
	res, err = browser.Inspect(ctx, target, o)
	if err != nil {
		return err
	}
	for _, p := range res.Pages {
		rep.add(p.Findings)
	}
	return nil
}

// Lines is one line for each finding, such as "phone 390×844 #/history: The page scrolls 22 px sideways. (t-table)". A skip has its reason.
func (r RenderReport) Lines() []string {
	if r.Status == CheckSkip {
		return []string{r.Reason}
	}
	lines := make([]string, len(r.Findings))
	for i, f := range r.Findings {
		lines[i] = f.String()
	}
	return lines
}

// String is the finding as one line.
func (f RenderFinding) String() string {
	var b strings.Builder
	if i := slices.IndexFunc(renderSizes, func(s RenderSize) bool { return s.Name == f.Size }); i >= 0 {
		fmt.Fprintf(&b, "%s %d×%d #%s", f.Size, renderSizes[i].Width, renderSizes[i].Height, cmp.Or(f.Route, "/"))
		if f.Theme == "light" {
			b.WriteString(" light")
		}
		b.WriteString(": ")
	}
	if f.Kind == "axe" {
		b.WriteString(f.Rule + ": ")
	}
	b.WriteString(strings.Join(strings.Fields(f.Message), " "))
	if f.Target != "" {
		b.WriteString(" (" + f.Target + ")")
	}
	return b.String()
}

// add sorts the findings of one page. A fault of a rule refuses the version; each other one warns.
func (r *RenderReport) add(found []chrome.Finding) {
	for _, f := range found {
		x := RenderFinding{Size: f.Viewport, Route: f.Route, Theme: f.Theme, Kind: f.Kind, Impact: f.Impact, Rule: f.Rule, Target: f.Target, Message: f.Message}
		rule := f.Kind == "overflow" || f.Kind == "target" || f.Kind == "console" || f.Kind == "exception" ||
			f.Kind == "axe" && (f.Impact == "serious" || f.Impact == "critical")
		if rule {
			r.Findings = append(r.Findings, x)
		} else {
			r.Warnings = append(r.Warnings, x)
		}
	}
}
