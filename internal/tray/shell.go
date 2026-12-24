package tray

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
)

const (
	// ShellScheme is the private URL scheme of the window helper.
	ShellScheme = "ai.trebi.shell"
	// DefaultURL is the daemon URL before the first api.json exists.
	DefaultURL = "http://127.0.0.1:7433"
)

// Shell starts the window helper inside the app bundle.
type Shell struct {
	app string // …/Trebi.app/Contents/Helpers/Trebi.app; "" when absent
}

// NewShell finds the helper in the bundle that holds exe.
func NewShell(exe string) Shell {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	bundle := platform.AppBundle(exe)
	if bundle == "" {
		return Shell{}
	}
	// The bundle puts only the window shell in Helpers, so its name is free.
	apps, err := filepath.Glob(filepath.Join(bundle, "Contents", "Helpers", "*.app"))
	if err != nil || len(apps) == 0 {
		return Shell{}
	}
	return Shell{app: apps[0]}
}

func (s Shell) Available() bool { return s.app != "" }

// OpenURL returns the private URL that tells the shell what to show.
// path must start with "/".
func (s Shell) OpenURL(base, path string) string {
	return ShellScheme + "://open?" + url.Values{"base": {base}, "path": {path}}.Encode()
}

// Open starts the shell, or sends the URL to the running shell.
func (s Shell) Open(base, path string) error { return s.open(s.OpenURL(base, path)) }

// ChooseURL returns the private URL that tells the shell to ask how to use Trebi here.
func (s Shell) ChooseURL() string { return ShellScheme + "://choose" }

// Choose shows the question of the first start.
func (s Shell) Choose() error { return s.open(s.ChooseURL()) }

// Activate starts the shell, or brings the running shell to the front.
func (s Shell) Activate() error { return s.open() }

// StartStep is a step that the start page of the shell shows.
type StartStep string

const (
	StepInstall StartStep = "install"
	StepEngine  StartStep = "engine"
	StepSetup   StartStep = "setup"
)

// ProgressURL returns the private URL that moves the start page to step.
func (s Shell) ProgressURL(step StartStep) string {
	return ShellScheme + "://progress?" + url.Values{"step": {string(step)}}.Encode()
}

// Progress tells the running shell which start step is active.
func (s Shell) Progress(step StartStep) error { return s.open(s.ProgressURL(step)) }

func (s Shell) open(link ...string) error {
	if s.app == "" {
		return fmt.Errorf("no window shell in this build")
	}
	if out, err := exec.Command("open", append([]string{"-a", s.app}, link...)...).CombinedOutput(); err != nil {
		return fmt.Errorf("open shell: %s: %w", out, err)
	}
	return nil
}

// DaemonURL is the URL in api.json, or DefaultURL before the first start.
func DaemonURL() string {
	data, err := os.ReadFile(home.APIJSONPath())
	if err != nil {
		return DefaultURL
	}
	var doc struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.URL == "" {
		return DefaultURL
	}
	return doc.URL
}

// RouteFromLink maps trebi://run/abc?tab=session to /run/abc?tab=session.
// It returns an error for any other scheme. The result is only a UI path.
func RouteFromLink(link string) (string, error) {
	u, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("parse link: %w", err)
	}
	if u.Scheme != "trebi" {
		return "", fmt.Errorf("not a trebi:// link: %q", link)
	}
	p := u.Host + u.Path
	if u.Opaque != "" {
		p = u.Opaque
	}
	route := path.Clean("/" + p)
	if u.RawQuery != "" {
		route += "?" + u.RawQuery
	}
	return route, nil
}
