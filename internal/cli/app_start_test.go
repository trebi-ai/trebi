package cli

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/tray"
)

// startLog records the calls of the fakes in order.
type startLog struct {
	calls       []string
	installed   bool
	running     bool
	hasShell    bool
	appOnly     bool
	hasData     bool
	installErr  error
	refreshErr  error
	startErr    error
	progressErr error
}

type fakeAppService struct{ l *startLog }

func (f fakeAppService) Installed() bool   { return f.l.installed }
func (f fakeAppService) TrayRunning() bool { return f.l.running }
func (f fakeAppService) Install(o platform.InstallOpts) error {
	f.l.calls = append(f.l.calls, "install "+o.Bin)
	f.l.installed = f.l.installErr == nil
	return f.l.installErr
}
func (f fakeAppService) RefreshPath() (bool, error) {
	f.l.calls = append(f.l.calls, "refresh path")
	return true, f.l.refreshErr
}
func (f fakeAppService) Start() error {
	f.l.calls = append(f.l.calls, "start")
	return f.l.startErr
}
func (f fakeAppService) Uninstall() error {
	f.l.calls = append(f.l.calls, "uninstall")
	f.l.installed = false
	return nil
}

type fakeAppShell struct{ l *startLog }

func (f fakeAppShell) Available() bool { return f.l.hasShell }
func (f fakeAppShell) Open(base, path string) error {
	f.l.calls = append(f.l.calls, "open "+base+path)
	return nil
}
func (f fakeAppShell) Progress(s tray.StartStep) error {
	f.l.calls = append(f.l.calls, "progress "+string(s))
	return f.l.progressErr
}
func (f fakeAppShell) Choose() error {
	f.l.calls = append(f.l.calls, "choose")
	return nil
}
func (f fakeAppShell) Activate() error {
	f.l.calls = append(f.l.calls, "activate")
	return nil
}

func TestAppStart(t *testing.T) {
	t.Parallel()
	base := "http://127.0.0.1:7433"
	tests := []struct {
		name string
		l    startLog
		want []string
		err  bool
	}{
		{
			name: "data with no plist installs and shows the steps in order",
			l:    startLog{hasData: true, hasShell: true},
			want: []string{"open " + base + "/welcome", "progress install", "install /app/Trebi.app/Contents/MacOS/trebi", "progress engine", "start", "progress setup"},
		},
		{
			name: "a new Mac with a shell only asks",
			l:    startLog{hasShell: true},
			want: []string{"choose"},
		},
		{
			name: "only the app shows the window and installs nothing",
			l:    startLog{hasShell: true, appOnly: true, hasData: true},
			want: []string{"activate"},
		},
		{
			name: "an installed daemon wins over the marker",
			l:    startLog{installed: true, running: true, hasShell: true, appOnly: true},
			want: []string{"refresh path", "start", "open " + base + "/"},
		},
		{
			name: "fresh install without a shell only installs and starts",
			l:    startLog{},
			want: []string{"install /app/Trebi.app/Contents/MacOS/trebi", "start"},
		},
		{
			name: "a shell error does not stop the install",
			l:    startLog{hasData: true, hasShell: true, progressErr: errors.New("no window")},
			want: []string{"open " + base + "/welcome", "progress install", "install /app/Trebi.app/Contents/MacOS/trebi", "progress engine", "start", "progress setup"},
		},
		{
			name: "install failure stops before the engine step",
			l:    startLog{hasData: true, hasShell: true, installErr: errors.New("denied")},
			want: []string{"open " + base + "/welcome", "progress install", "install /app/Trebi.app/Contents/MacOS/trebi"},
			err:  true,
		},
		{
			name: "installed with a running tray opens the home page",
			l:    startLog{installed: true, running: true, hasShell: true},
			want: []string{"refresh path", "start", "open " + base + "/"},
		},
		{
			name: "a path refresh error does not stop the start",
			l:    startLog{installed: true, refreshErr: errors.New("denied")},
			want: []string{"refresh path", "start"},
		},
		{
			name: "installed with a stopped tray reports no progress and opens no window",
			l:    startLog{installed: true, hasShell: true},
			want: []string{"refresh path", "start"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := tt.l
			a := testAppStart(&l)
			if err := a.run(); (err != nil) != tt.err {
				t.Fatalf("err %v, want err %v", err, tt.err)
			}
			if !reflect.DeepEqual(l.calls, tt.want) {
				t.Errorf("calls\n got %q\nwant %q", l.calls, tt.want)
			}
		})
	}
}

func TestServiceMode(t *testing.T) {
	base := "http://127.0.0.1:7433"
	install := []string{"open " + base + "/welcome", "progress install", "install " + testAppExe, "progress engine", "start"}
	tests := []struct {
		name   string
		mode   string
		l      startLog
		marker bool // before the call
		want   []string
		after  bool // the marker after the call
		err    bool
	}{
		{name: "app writes the marker", mode: "app", after: true},
		{name: "app is refused with a daemon", mode: "app", l: startLog{installed: true}, err: true},
		{name: "server ends app only and installs", mode: "server", marker: true, want: append(slices.Clone(install), "progress setup")},
		{name: "server starts an installed daemon", mode: "server", l: startLog{installed: true}, marker: true, want: []string{"start", "open " + base + "/"}},
		{name: "a failed start removes the install", mode: "server", l: startLog{startErr: errors.New("denied")}, want: append(slices.Clone(install), "uninstall"), err: true},
		{name: "an unknown mode fails", mode: "cloud", marker: true, after: true, err: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home.SetBase(filepath.Join(t.TempDir(), "trebi"))
			t.Cleanup(func() { home.SetBase("") })
			if tt.marker {
				if err := testAppStart(&startLog{}).mode("app"); err != nil {
					t.Fatal(err)
				}
			}
			l := tt.l
			l.hasShell = true
			if err := testAppStart(&l).mode(tt.mode); (err != nil) != tt.err {
				t.Fatalf("err %v, want err %v", err, tt.err)
			}
			if !reflect.DeepEqual(l.calls, tt.want) {
				t.Errorf("calls\n got %q\nwant %q", l.calls, tt.want)
			}
			if _, err := os.Stat(home.AppOnlyPath()); (err == nil) != tt.after {
				t.Errorf("marker: stat %v, want present %v", err, tt.after)
			}
		})
	}
}

const testAppExe = "/app/Trebi.app/Contents/MacOS/trebi"

func testAppStart(l *startLog) appStart {
	return appStart{
		exe:     testAppExe,
		svc:     fakeAppService{l},
		shell:   fakeAppShell{l},
		url:     func() string { return "http://127.0.0.1:7433" },
		appOnly: func() bool { return l.appOnly },
		hasData: func() bool { return l.hasData },
		log:     slog.Default(),
	}
}
