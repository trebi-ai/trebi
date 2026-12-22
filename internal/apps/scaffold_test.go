package apps

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/adrg/frontmatter"
	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// scaffoldProject is pyproject.toml of a new app: the settings that the gate of a save reads.
type scaffoldProject struct {
	Project struct {
		Name           string            `toml:"name"`
		Version        string            `toml:"version"`
		Description    string            `toml:"description"`
		RequiresPython string            `toml:"requires-python"`
		Dependencies   []string          `toml:"dependencies"`
		Scripts        map[string]string `toml:"scripts"`
	} `toml:"project"`
	BuildSystem struct {
		Requires []string `toml:"requires"`
		Backend  string   `toml:"build-backend"`
	} `toml:"build-system"`
	DependencyGroups struct {
		Dev []string `toml:"dev"`
	} `toml:"dependency-groups"`
	Tool struct {
		UV struct {
			Sources map[string]struct {
				Path string `toml:"path"`
			} `toml:"sources"`
			BuildBackend struct {
				ModuleName string `toml:"module-name"`
			} `toml:"build-backend"`
		} `toml:"uv"`
		Ruff struct {
			LineLength    int      `toml:"line-length"`
			ExtendExclude []string `toml:"extend-exclude"`
			Src           []string
			Lint          struct {
				Select []string `toml:"select"`
			} `toml:"lint"`
		} `toml:"ruff"`
		Ty struct {
			Environment struct {
				PythonVersion string `toml:"python-version"`
			} `toml:"environment"`
			Src struct {
				Include []string `toml:"include"`
			} `toml:"src"`
			Terminal struct {
				ErrorOnWarning *bool `toml:"error-on-warning"`
			} `toml:"terminal"`
		} `toml:"ty"`
		Pytest struct {
			IniOptions struct {
				TestPaths []string `toml:"testpaths"`
			} `toml:"ini_options"`
		} `toml:"pytest"`
	} `toml:"tool"`
}

// TestScaffoldUVUsesPackage proves the files of a new uv app, with a tool and with a service: the list, the manifest, the settings of pyproject.toml, the runtime package, and the call of uv.
func TestScaffoldUVUsesPackage(t *testing.T) {
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "service"}[service], func(t *testing.T) {
			o := scaffoldOpts(service)
			f := newFakeUV(t)
			dir, paths := scaffoldDir(t, scaffoldUV(f), o)

			// The scaffold returns its files in order. uv.lock comes from uv, after the files were there.
			want := scaffoldFiles(service)
			if !slices.Equal(paths, want) {
				t.Fatalf("the paths of the scaffold:\n got %v\nwant %v", paths, want)
			}
			locked := append(slices.Clone(want), "uv.lock")
			slices.Sort(locked)
			if got := filesUnder(t, dir); !slices.Equal(got, locked) {
				t.Fatalf("the folder:\n got %v", got)
			}
			calls := f.calls(t)
			real := realPath(t, dir)
			// The lock names the Python of the app, so uv downloads no other Python.
			if len(calls) != 1 || !slices.Equal(calls[0].args, []string{"lock", "--python", "3.12"}) || calls[0].dir != real {
				t.Fatalf("the calls of uv: %+v", calls)
			}
			if got := calls[0].files; !slices.Equal(got, want) {
				t.Fatalf("the files of the folder when uv lock began:\n got %v\nwant %v", got, want)
			}
			for _, p := range paths {
				body := fileOf(t, filepath.Join(dir, filepath.FromSlash(p)))
				if (body != "" && !strings.HasSuffix(body, "\n")) || strings.Contains(body, "{{") {
					t.Errorf("%s: the file does not end with a new line, or holds a template action that stayed", p)
				}
			}

			// The app description parses with the parser of a save, and the bundle passes its check.
			m := scaffoldManifest(t, dir)
			if m.Schema != "trebi-app/1" || m.Kind != "app" || m.Title != o.Title || m.Description != o.Description ||
				m.Entry != "web/index.html" || m.Icon != "web/icon.svg" || m.Access != AccessLocal || m.Data.Database != "app.db" || m.Skill != "skill/" ||
				m.Runtime.UV == nil || m.Runtime.UV.Python != "3.12" || len(m.Tools) != 1 ||
				m.Tools[0].Name != o.Name || m.Tools[0].Script != o.Name || m.Tools[0].Description != "Add and list items" {
				t.Fatalf("the app description: %+v", m)
			}
			// The service starts when a person opens the app, stops after 30 minutes, and answers its health path.
			wantService := &ServiceSpec{Script: "designs-serve", Start: StartOnDemand, IdleStop: Duration(defaultIdleStop), idleStopNamed: true,
				Restart: RestartOnFailure, Health: "/healthz", Routes: []string{"/api/"}}
			if service && !reflect.DeepEqual(m.Service, wantService) {
				t.Fatalf("the service of the app description: %+v", m.Service)
			}
			if !service && m.Service != nil {
				t.Fatalf("a tool app has a service: %+v", m.Service)
			}
			if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
				t.Fatalf("the check of the bundle: %v", errs)
			}

			if lines := runtimePackageLines(os.DirFS(dir), "designs", m); len(lines) != 0 || PackageVersion(os.DirFS(dir), RuntimeUV) == "" {
				t.Fatalf("the runtime package: %v", lines)
			}

			// pyproject.toml holds the settings of the gate: the lock of uv, ruff, ty, and the dev tools.
			var p scaffoldProject
			if meta, err := toml.DecodeFile(filepath.Join(dir, "pyproject.toml"), &p); err != nil {
				t.Fatal(err)
			} else if undecoded := meta.Undecoded(); len(undecoded) > 0 {
				t.Fatalf("pyproject.toml has keys that the test does not read: %v", undecoded)
			}
			deps, dev, scripts := []string{"trebi-app", "typer>=0.12"}, []string{"pytest", "ruff", "ty"}, map[string]string{"designs": "designs.cli:main"}
			if service {
				deps, dev = append(deps, "fastapi>=0.115", "uvicorn>=0.30", "websockets>=15"), append([]string{"httpx2"}, dev...)
				scripts["designs-serve"] = "designs.server:main"
			}
			on := true
			if p.Project.Name != o.Name || p.Project.Version != "0.1.0" || p.Project.Description != o.Description || p.Project.RequiresPython != ">=3.12" ||
				!slices.Equal(p.Project.Dependencies, deps) || !slices.Equal(p.DependencyGroups.Dev, dev) {
				t.Fatalf("the project: %+v", p.Project)
			}
			if !slices.Equal(p.BuildSystem.Requires, []string{"uv_build>=0.8,<0.10"}) || p.BuildSystem.Backend != "uv_build" || p.Tool.UV.BuildBackend.ModuleName != "designs" ||
				p.Tool.UV.Sources["trebi-app"].Path != "trebi-app" || !slices.Equal(p.Tool.Ruff.ExtendExclude, []string{"trebi-app"}) {
				t.Fatalf("the build system: %+v", p.BuildSystem)
			}
			for k, want := range scripts {
				if p.Project.Scripts[k] != want {
					t.Errorf("[project.scripts] %s = %q, want %q", k, p.Project.Scripts[k], want)
				}
			}
			if len(p.Project.Scripts) != len(scripts) {
				t.Errorf("[project.scripts]: %v", p.Project.Scripts)
			}
			if p.Tool.Ruff.LineLength != 100 || !slices.Equal(p.Tool.Ruff.Src, []string{"src", "tests"}) ||
				!slices.Equal(p.Tool.Ruff.Lint.Select, []string{"E", "F", "I", "B", "UP", "SIM", "N", "RUF", "PL", "PT", "ANN"}) ||
				p.Tool.Ty.Environment.PythonVersion != "3.12" || !slices.Equal(p.Tool.Ty.Src.Include, []string{"src", "tests"}) ||
				p.Tool.Ty.Terminal.ErrorOnWarning == nil || *p.Tool.Ty.Terminal.ErrorOnWarning != on ||
				!slices.Equal(p.Tool.Pytest.IniOptions.TestPaths, []string{"tests"}) {
				t.Fatalf("the tools:\nruff %+v\nty %+v\npytest %+v", p.Tool.Ruff, p.Tool.Ty, p.Tool.Pytest)
			}
			if fileOf(t, filepath.Join(dir, ".python-version")) != "3.12\n" {
				t.Errorf(".python-version: %q", fileOf(t, filepath.Join(dir, ".python-version")))
			}

			// The skill of the app names the app, and the page shows the title.
			if fm := scaffoldFrontMatter(t, dir); fm.Name != o.Name || !strings.Contains(fm.Description, o.Title) {
				t.Fatalf("the skill of the app: %+v", fm)
			}
			page := fileOf(t, filepath.Join(dir, "web", "index.html"))
			if !strings.Contains(page, "<title>"+o.Title+"</title>") || strings.Contains(page, `href="/`) || strings.Contains(page, `fetch("/`) {
				t.Errorf("the page: it does not show the title, or it has a link that is not relative")
			}
			if strings.Contains(page, `rel="icon"`) {
				t.Errorf("the page hides the tab icon of the look:\n%s", page)
			}
			icon := fileOf(t, filepath.Join(dir, "web", "icon.svg"))
			if !strings.Contains(icon, ">"+string([]rune(o.Title)[0])+"<") {
				t.Errorf("the icon does not show the first letter of the title:\n%s", icon)
			}
			if service != strings.Contains(page, `fetch("api/items")`) {
				t.Errorf("the page has the call of the API: %v, want %v", strings.Contains(page, `fetch("api/items")`), service)
			}
			// A stop ends the open streams of a service before Trebi sends SIGKILL to its group.
			if service && !strings.Contains(fileOf(t, filepath.Join(dir, "src", "designs", "server.py")), "timeout_graceful_shutdown=2") {
				t.Error("server.py of a service does not end its open streams at a stop")
			}
		})
	}
}

// TestScaffoldWriteNames proves the scaffold on a name with hyphens, and on a title and a description with characters that JSON, TOML, YAML, and HTML must escape.
func TestScaffoldWriteNames(t *testing.T) {
	t.Run("a name with hyphens", func(t *testing.T) {
		o := ScaffoldOpts{Name: "my-shop", Title: "My Shop", Description: "Keep a list", Level: ScaffoldService, Runtime: RuntimeUV}
		dir, paths := scaffoldDir(t, scaffoldUV(newFakeUV(t)), o)
		for _, p := range []string{"src/my_shop/cli.py", "src/my_shop/server.py", "tests/test_server.py"} {
			if !slices.Contains(paths, p) {
				t.Errorf("%s is not in the scaffold: %v", p, paths)
			}
		}
		if slices.Contains(paths, "src/my-shop/cli.py") || slices.Contains(paths, "src/package/cli.py") {
			t.Errorf("the folder of the package has the wrong name: %v", paths)
		}
		var p scaffoldProject
		if _, err := toml.DecodeFile(filepath.Join(dir, "pyproject.toml"), &p); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"my-shop": "my_shop.cli:main", "my-shop-serve": "my_shop.server:main"}
		if !maps.Equal(p.Project.Scripts, want) || p.Tool.UV.BuildBackend.ModuleName != "my_shop" {
			t.Fatalf("the scripts %v and the module %q, want %v and my_shop", p.Project.Scripts, p.Tool.UV.BuildBackend.ModuleName, want)
		}
		if cli := fileOf(t, filepath.Join(dir, "src", "my_shop", "cli.py")); !strings.Contains(cli, "open_records()") {
			t.Errorf("cli.py does not import the package:\n%s", cli)
		}
		m := scaffoldManifest(t, dir)
		if len(m.Tools) != 1 || m.Tools[0].Name != "my-shop" || m.Service == nil || m.Service.Script != "my-shop-serve" {
			t.Fatalf("the app description: %+v", m)
		}
		if fm := scaffoldFrontMatter(t, dir); fm.Name != "my-shop" {
			t.Fatalf("the skill of the app names %q", fm.Name)
		}
	})

	t.Run("a title and a description with characters to escape", func(t *testing.T) {
		o := ScaffoldOpts{Name: "designs", Title: `The "Chair" <shop> & more`, Description: "Two lines:\nthe second \"line\"\tends here.\x7f", Level: ScaffoldCode, Runtime: RuntimeUV}
		dir, _ := scaffoldDir(t, scaffoldUV(newFakeUV(t)), o)
		m := scaffoldManifest(t, dir)
		if m.Title != o.Title || m.Description != o.Description {
			t.Fatalf("the app description lost text: %q %q", m.Title, m.Description)
		}
		var p scaffoldProject
		if _, err := toml.DecodeFile(filepath.Join(dir, "pyproject.toml"), &p); err != nil {
			t.Fatalf("pyproject.toml is not valid: %v", err)
		}
		if p.Project.Description != o.Description {
			t.Errorf("the description in pyproject.toml: %q", p.Project.Description)
		}
		if fm := scaffoldFrontMatter(t, dir); fm.Name != "designs" || !strings.Contains(fm.Description, o.Title) {
			t.Errorf("the skill of the app: %+v", fm)
		}
		if errs := viewCatalog(t).CheckPages(os.DirFS(dir), m.WebRoot()); len(errs) > 0 {
			t.Errorf("the kit page: %v", errs)
		}
		if page := fileOf(t, filepath.Join(dir, "web", "index.html")); !strings.Contains(page, "The &#34;Chair&#34; &lt;shop&gt; &amp; more") {
			t.Errorf("the page does not escape the title:\n%s", page)
		}
		if r := NewChecker(Toolchains{}, nil, CheckOptions{}).bundleStep(os.DirFS(dir), "designs", m); r.Status != CheckPass {
			t.Fatalf("the bundle step: %+v", r)
		}
	})
}

// TestScaffoldPassesStaticBundleStep proves that the bundle step of the check passes on the folder of a new app.
func TestScaffoldPassesStaticBundleStep(t *testing.T) {
	c := NewChecker(Toolchains{}, nil, CheckOptions{})
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "service"}[service], func(t *testing.T) {
			dir, _ := scaffoldDir(t, scaffoldUV(newFakeUV(t)), scaffoldOpts(service))
			if r := c.bundleStep(os.DirFS(dir), "designs", scaffoldManifest(t, dir)); r.Status != CheckPass || r.Output != "" {
				t.Fatalf("the bundle step on a new app: %+v", r)
			}
			// The skill of the app names the app of the bundle.
			if r := c.bundleStep(os.DirFS(dir), "shop", scaffoldManifest(t, dir)); r.Status != CheckFail || !strings.Contains(r.Output, `names "designs", but the app is "shop"`) {
				t.Fatalf("the bundle step under another name: %+v", r)
			}
		})
	}
}

// TestScaffoldPassesGateWithFakeUV proves the order of the check and the files that each step needs. It proves nothing about the real tools.
func TestScaffoldPassesGateWithFakeUV(t *testing.T) {
	steps := []string{"bundle pass", "lock pass", "sync pass", "format pass", "lint pass", "types pass", "tests pass"}

	// A tool app passes each step of uv, and its health step is skip.
	dir, _ := scaffoldDir(t, scaffoldUV(newFakeUV(t)), scaffoldOpts(false))
	c, _ := newChecker(t, CheckOptions{})
	report, err := c.Check(context.Background(), dir, "designs", scaffoldManifest(t, dir), CheckRun{})
	if err != nil || !report.Passed {
		t.Fatalf("the check of a new tool app: %v\n%s", err, reportText(report))
	}
	if got := stepStatuses(report); !slices.Equal(got, append(steps, "health skip", "render skip")) {
		t.Fatalf("the steps are %v", got)
	}

	// A service app passes too: the helper service answers the health path of the scaffold.
	dir, _ = scaffoldDir(t, scaffoldUV(newFakeUV(t)), scaffoldOpts(true))
	c, f := newProbingChecker(t, CheckOptions{})
	report, err = c.Check(context.Background(), dir, "designs", scaffoldManifest(t, dir), CheckRun{})
	if err != nil || !report.Passed {
		t.Fatalf("the check of a new service app: %v\n%s", err, reportText(report))
	}
	if got := stepStatuses(report); !slices.Equal(got, append(steps, "health pass", "render skip")) {
		t.Fatalf("the steps are %v", got)
	}
	if last := lastStep(report); last.Command != "uv run --frozen designs-serve" || !strings.Contains(last.Output, "listening on port") {
		t.Fatalf("the health step: %+v", last)
	}
	assertGone(t, "the check of a new service app", f.begun(t))
}

// TestScaffoldRefuses proves that the scaffold writes nothing for a bad name, a bad title, a folder with a file, or a machine with no uv. It proves that a lock that fails keeps the files.
func TestScaffoldRefuses(t *testing.T) {
	ctx := context.Background()

	t.Run("a bad name", func(t *testing.T) {
		for _, name := range []string{"3d", "Shop", "my_shop", "-shop", "", "a.b", strings.Repeat("a", 64)} {
			o := scaffoldOpts(false)
			o.Name = name
			_, err := NewScaffold(Toolchains{}).Write(ctx, filepath.Join(t.TempDir(), "app"), o)
			var inv *artifacts.InvalidError
			if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "name" {
				t.Errorf("%q: %v, want one failure on the field name", name, err)
			}
		}
	})

	t.Run("a name that is a word of Python", func(t *testing.T) {
		// The package of the app has the name of the app, and a word of Python cannot be the name of a module.
		for _, name := range []string{"class", "import", "try", "lambda", "yield"} {
			o := scaffoldOpts(false)
			o.Name = name
			pkg := o.Package()
			err := o.Check()
			var inv *artifacts.InvalidError
			if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "name" || !strings.Contains(inv.Fields[0].Message, pkg) ||
				!strings.Contains(err.Error(), "word of Python") {
				t.Errorf("%q: %v, want one failure on the field name that says why", name, err)
			}
		}
		// A soft word of Python is a good name, and so is a word inside a longer name.
		for _, name := range []string{"match", "case", "type", "klass", "imports", "pass-word", "python", "not-a-package", "raise-children"} {
			if o := (ScaffoldOpts{Name: name, Title: name, Level: ScaffoldCode, Runtime: RuntimeUV}); o.Check() != nil {
				t.Errorf("%q: %v, want no failure", name, o.Check())
			}
		}
	})

	t.Run("a chat on an app with code", func(t *testing.T) {
		o := scaffoldOpts(false)
		o.Chat = true
		var inv *artifacts.InvalidError
		if err := o.Check(); !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "chat" {
			t.Errorf("%v, want one failure on the field chat", err)
		}
	})

	t.Run("a bad title", func(t *testing.T) {
		for _, title := range []string{"", "   ", strings.Repeat("é", maxTitleRunes+1)} {
			o := scaffoldOpts(false)
			o.Title = title
			_, err := NewScaffold(Toolchains{}).Write(ctx, filepath.Join(t.TempDir(), "app"), o)
			var inv *artifacts.InvalidError
			if !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "title" {
				t.Errorf("%q: %v, want one failure on the field title", title, err)
			}
		}
		// A title of 80 characters passes, also with spaces around it.
		o := scaffoldOpts(false)
		o.Title = " " + strings.Repeat("é", maxTitleRunes) + " "
		dir, _ := scaffoldDir(t, scaffoldUV(newFakeUV(t)), o)
		if m := scaffoldManifest(t, dir); m.Title != o.Title {
			t.Fatalf("the title of the app description: %q", m.Title)
		}
	})

	t.Run("a folder that is not empty", func(t *testing.T) {
		f := newFakeUV(t)
		dir := t.TempDir()
		keep := filepath.Join(dir, "note.txt")
		if err := os.WriteFile(keep, []byte("keep me\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := NewScaffold(Toolchains{UV: scaffoldUV(f)}).Write(ctx, dir, scaffoldOpts(false)); !errors.Is(err, ErrDirNotEmpty) {
			t.Fatalf("a folder with a file: %v, want ErrDirNotEmpty", err)
		}
		if got := folderNames(t, dir); !slices.Equal(got, []string{"note.txt"}) {
			t.Fatalf("the folder holds %v", got)
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Fatalf("uv ran: %+v", calls)
		}
		// A file in place of the folder is an error too.
		file := filepath.Join(t.TempDir(), "designs")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := NewScaffold(Toolchains{}).Write(ctx, file, scaffoldOpts(false)); err == nil {
			t.Fatal("a file in place of the folder gave no error")
		}
	})

	t.Run("no uv on the machine", func(t *testing.T) {
		for _, uv := range []*UV{nil, NewUV("", "", "")} {
			dir := filepath.Join(t.TempDir(), "designs")
			if _, err := NewScaffold(Toolchains{UV: uv}).Write(ctx, dir, scaffoldOpts(true)); !errors.Is(err, artifacts.ErrNoUV) {
				t.Errorf("a machine with no uv: %v, want ErrNoUV", err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the scaffold wrote files with no uv: %v", err)
			}
		}
	})

	t.Run("a lock that fails keeps the files", func(t *testing.T) {
		f := newFakeUV(t)
		f.exit("1")
		dir := filepath.Join(t.TempDir(), "designs")
		paths, err := NewScaffold(Toolchains{UV: scaffoldUV(f)}).Write(ctx, dir, scaffoldOpts(true))
		want := "uv lock in " + dir + ": exit status 1\nfake uv: the install failed on purpose\n" +
			"The files of the app are in " + dir + ". Run `uv lock` in " + dir + " when uv works"
		if err == nil || err.Error() != want {
			t.Fatalf("the error of a failed lock:\n got %v\nwant %s", err, want)
		}
		if !slices.Equal(paths, scaffoldFiles(true)) || !slices.Equal(filesUnder(t, dir), scaffoldFiles(true)) {
			t.Fatalf("the files after a failed lock:\n got %v", filesUnder(t, dir))
		}
	})

	t.Run("the end of the context", func(t *testing.T) {
		f := newFakeUV(t)
		f.hold()
		defer f.release() // lets the held call end, when the kill did not reach it
		dir := filepath.Join(t.TempDir(), "designs")
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() { // ends when the scaffold returns; the test reads done
			_, err := NewScaffold(Toolchains{UV: scaffoldUV(f)}).Write(ctx, dir, scaffoldOpts(false))
			done <- err
		}()
		waittest.Until(t, "the call of uv lock", func() bool { return len(f.calls(t)) == 1 })
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("the scaffold after the end of its context: %v, want context.Canceled", err)
		}
		waitGroupGone(t, f.begun(t)[0])
	})
}

// TestScaffoldDenoFiles proves the files of a new Deno app, with a tool and with a service.
func TestScaffoldDenoFiles(t *testing.T) {
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "service"}[service], func(t *testing.T) {
			want := []string{
				"deno.json", "deno.lock", "skill/SKILL.md", "src/cli.ts",
				"tests/cli_test.ts", "tests/fixture.ts",
				"trebi-app/database.ts", "trebi-app/deno.json", "trebi-app/logs.ts", "trebi-app/mod.ts", "trebi-app/notify.ts",
				"trebi-app/operations.ts", "trebi-app/records.ts",
				"trebi-app/server.ts", "trebi-app/settings.ts", "trebi-app/viewer.ts",
				"trebi.json", "web/icon.svg", "web/index.html",
			}
			if service {
				want = append(want, "api.json", "src/api.ts", "src/server.ts", "tests/api_test.ts", "web/deno.json", "web/src/main.ts")
				slices.Sort(want)
			}
			_, _, paths := denoScaffold(t, service)
			if !slices.Equal(paths, want) {
				t.Fatalf("the paths of the scaffold:\n got %v\nwant %v", paths, want)
			}
		})
	}
}

// TestScaffoldDenoManifest proves that the bundle of a new Deno app passes the rules of a save.
func TestScaffoldDenoManifest(t *testing.T) {
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "service"}[service], func(t *testing.T) {
			dir, _, _ := denoScaffold(t, service)
			m := scaffoldManifest(t, dir)
			if m.Runtime.Deno == nil || len(m.Tools) != 1 || m.Tools[0].Script != "src/cli.ts" || (m.Service != nil) != service ||
				(service && m.Service.Script != "src/server.ts") {
				t.Fatalf("the app description: %+v", m)
			}
			if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
				t.Fatalf("the check of the bundle: %v", errs)
			}
			if lines := m.denoBundleLines(os.DirFS(dir)); len(lines) > 0 {
				t.Fatalf("the Deno rules: %v", lines)
			}
			if r := NewChecker(Toolchains{}, nil, CheckOptions{}).bundleStep(os.DirFS(dir), "designs", m); r.Status != CheckPass || r.Output != "" {
				t.Fatalf("the bundle step: %+v", r)
			}
		})
	}
}

// TestScaffoldDenoLockCommands proves that Deno formats the files and installs the packages, then builds the page of a service.
func TestScaffoldDenoLockCommands(t *testing.T) {
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "tool", true: "service"}[service], func(t *testing.T) {
			dir, f, _ := denoScaffold(t, service)
			var got []string
			for _, args := range f.all(t) {
				verb, _, _ := strings.Cut(args, " ")
				got = append(got, verb)
			}
			want := []string{"bundle", "fmt", "install"} // the first bundle warms Deno
			if service {
				want = append(want, "bundle")
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the calls of Deno: %v", f.all(t))
			}
			if call := f.calls(t, "install")[0]; call.dir != realPath(t, dir) || strings.Contains(call.args, "--frozen") {
				t.Fatalf("deno install: %+v", call)
			}
			if service && fileOf(t, filepath.Join(dir, "web", "app.js")) != "built\n" {
				t.Fatal("the scaffold did not build the page")
			}
		})
	}
}

// TestScaffoldNoDenoWritesNothing proves that a machine with no Deno gets no file.
func TestScaffoldNoDenoWritesNothing(t *testing.T) {
	gone := &fakeDeno{}
	gone.gone.Store(true)
	for _, tc := range []Toolchains{{}, {Deno: NewDeno(gone, t.TempDir())}} {
		dir := t.TempDir()
		o := scaffoldOpts(true)
		o.Runtime = ""
		if _, err := NewScaffold(tc).Write(t.Context(), dir, o); !errors.Is(err, artifacts.ErrNoDeno) {
			t.Errorf("a machine with no Deno: %v, want ErrNoDeno", err)
		}
		if got := folderNames(t, dir); len(got) != 0 {
			t.Errorf("the folder holds %v", got)
		}
	}
}

// TestScaffoldRuntimeCheck proves the runtimes that the scaffold admits, and that a word of Python is a bad name for uv only.
func TestScaffoldRuntimeCheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		level   ScaffoldLevel
		runtime RuntimeKind
		field   string
	}{
		{"shop", ScaffoldCode, "", ""},
		{"shop", ScaffoldCode, "go", "runtime"},
		{"class", ScaffoldCode, "", ""},
		{"class", ScaffoldCode, RuntimeDeno, ""},
		{"class", ScaffoldCode, RuntimeUV, "name"},
		{"trebi-app", ScaffoldService, RuntimeDeno, ""},
		{"trebi-app", ScaffoldService, RuntimeUV, "name"},
		{"class", "", "", ""},
		{"shop", "", RuntimeDeno, "runtime"},
		{"shop", "page", "", "level"},
	} {
		err := ScaffoldOpts{Name: tc.name, Title: "Shop", Level: tc.level, Runtime: tc.runtime}.Check()
		var inv *artifacts.InvalidError
		if tc.field == "" && err != nil || tc.field != "" && (!errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != tc.field) {
			t.Errorf("%s on %q: %v, want a failure on %q", tc.name, tc.runtime, err, tc.field)
		}
	}
}

// denoScaffold writes the Deno app designs with a fake Deno. It gives the folder, the fake, and the paths of the files.
func denoScaffold(t *testing.T, service bool) (string, *fakeDeno, []string) {
	t.Helper()
	f := newFakeDeno(t)
	o := scaffoldOpts(service)
	o.Runtime = ""
	dir := filepath.Join(t.TempDir(), o.Name)
	paths, err := NewScaffold(Toolchains{Deno: NewDeno(f, t.TempDir())}).Write(t.Context(), dir, o)
	if err != nil {
		t.Fatalf("the scaffold: %v", err)
	}
	return dir, f, paths
}

// scaffoldOpts is the app designs of the tests of the scaffold. With service, the app has a service; else it has a tool.
func scaffoldOpts(service bool) ScaffoldOpts {
	level := ScaffoldCode
	if service {
		level = ScaffoldService
	}
	return ScaffoldOpts{Name: "designs", Title: "Designs", Description: "Keep the designs of the furniture", Level: level, Runtime: RuntimeUV}
}

// scaffoldFiles is the list of the paths of the files that the scaffold writes for the uv app designs, in order.
func scaffoldFiles(service bool) []string {
	files := []string{
		".python-version", "pyproject.toml", "skill/SKILL.md",
		"src/designs/__init__.py", "src/designs/cli.py",
		"tests/conftest.py", "tests/test_cli.py",
		"trebi-app/pyproject.toml", "trebi-app/src/trebi_app/__init__.py", "trebi-app/src/trebi_app/activity.py",
		"trebi-app/src/trebi_app/database.py", "trebi-app/src/trebi_app/logs.py", "trebi-app/src/trebi_app/notify.py", "trebi-app/src/trebi_app/operations.py", "trebi-app/src/trebi_app/py.typed", "trebi-app/src/trebi_app/records.py",
		"trebi-app/src/trebi_app/settings.py", "trebi-app/src/trebi_app/viewer.py",
		"trebi.json", "web/icon.svg", "web/index.html",
	}
	if service {
		files = append(files, "api.json", "src/designs/server.py", "tests/test_server.py")
		slices.Sort(files)
	}
	return files
}

// TestScaffoldDesign proves that a new app has a look: the defaults, or the given one.
func TestScaffoldDesign(t *testing.T) {
	for name, tc := range map[string]struct {
		opts ScaffoldOpts
		want DesignSpec
	}{
		"defaults": {ScaffoldOpts{Title: "Furniture designs"}, DesignSpec{Color: "indigo", Icon: "layout-grid", ShortName: "Furniture", Theme: ThemeAuto}},
		"given": {ScaffoldOpts{Title: "Cars", Color: "blue", Icon: "car", ShortName: "Car care"},
			DesignSpec{Color: "blue", Icon: "car", ShortName: "Car care", Theme: ThemeAuto}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "designs")
			tc.opts.Name = "designs"
			if _, err := NewScaffold(Toolchains{}).Write(t.Context(), dir, tc.opts); err != nil {
				t.Fatal(err)
			}
			if got := scaffoldManifest(t, dir).Design; got != tc.want {
				t.Fatalf("the design: %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestScaffoldRecordsDefault proves that a new app with no level has its records, a skill, and a page only, and needs no runtime.
func TestScaffoldRecordsDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "designs")
	paths, err := NewScaffold(Toolchains{}).Write(t.Context(), dir, ScaffoldOpts{Name: "designs", Title: `The "Designs" <&>`, Description: "Keep them"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"skill/SKILL.md", "trebi.json"}
	if !slices.Equal(paths, want) || !slices.Equal(filesUnder(t, dir), want) {
		t.Fatalf("the files: %v", paths)
	}
	m := scaffoldManifest(t, dir)
	types := m.Records.Types()
	if m.HasCode() || m.RuntimeKind() != "" || len(types) != 1 || types[0].Name != "item" || m.Access != AccessLocal {
		t.Fatalf("the app description: %+v", m)
	}
	if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
		t.Fatalf("the check of the bundle: %v", errs)
	}
	if fm := scaffoldFrontMatter(t, dir); fm.Name != "designs" {
		t.Fatalf("the skill of the app: %+v", fm)
	}
	if errs := viewCatalog(t).CheckViews(m.Views, m.Records, os.DirFS(dir)); !m.HasViewsPage() || len(errs) > 0 {
		t.Fatalf("the views of the app: %+v %v", m.Views, errs)
	}
}

// TestScaffoldRecordsSaves proves that a save of a new records app passes with no check step and no runtime, and makes its tables.
func TestScaffoldRecordsSaves(t *testing.T) {
	t.Run("plain", func(t *testing.T) { saveRecordsScaffold(t, false) })
	t.Run("chat", func(t *testing.T) { saveRecordsScaffold(t, true) })
}

// TestScaffoldCodeLevelHasRecords proves that the code levels of each runtime have the records block of a records app.
func TestScaffoldCodeLevelHasRecords(t *testing.T) {
	want := func() string {
		dir := filepath.Join(t.TempDir(), "designs")
		if _, err := NewScaffold(Toolchains{}).Write(t.Context(), dir, ScaffoldOpts{Name: "designs", Title: "Designs"}); err != nil {
			t.Fatal(err)
		}
		return scaffoldManifest(t, dir).Records.Hash()
	}()
	for _, level := range []ScaffoldLevel{ScaffoldCode, ScaffoldService} {
		for _, runtime := range []RuntimeKind{RuntimeDeno, RuntimeUV} {
			o := ScaffoldOpts{Name: "designs", Title: "Designs", Level: level, Runtime: runtime}
			dir := filepath.Join(t.TempDir(), "designs")
			tc := Toolchains{UV: scaffoldUV(newFakeUV(t)), Deno: NewDeno(newFakeDeno(t), t.TempDir())}
			if _, err := NewScaffold(tc).Write(t.Context(), dir, o); err != nil {
				t.Fatal(err)
			}
			if got := scaffoldManifest(t, dir).Records.Hash(); got != want {
				t.Errorf("%s on %s: the records block differs from that of a records app", level, runtime)
			}
		}
	}
}

// scaffoldDir writes the app o with the scaffold on uv, in a new folder under a temp folder. It gives the folder and the paths of the files.
func scaffoldDir(t *testing.T, uv *UV, o ScaffoldOpts) (string, []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), o.Name)
	paths, err := NewScaffold(Toolchains{UV: uv}).Write(context.Background(), dir, o)
	if err != nil {
		t.Fatalf("the scaffold: %v", err)
	}
	return dir, paths
}

// scaffoldUV is the uv runtime of the fake uv f.
func scaffoldUV(f *fakeUV) *UV { return NewUV(f.dir, home.UVCacheDir(), home.UVPythonDir()) }

// scaffoldManifest is the app description of a new app as it must come out: the description of a tool app, or that of a service app.
func scaffoldManifest(t *testing.T, dir string) Manifest {
	t.Helper()
	return mustManifest(t, fileOf(t, filepath.Join(dir, "trebi.json")))
}

// scaffoldFrontMatter is the front matter of the skill of the app in dir.
func scaffoldFrontMatter(t *testing.T, dir string) struct{ Name, Description string } {
	t.Helper()
	var fm struct{ Name, Description string }
	raw := fileOf(t, filepath.Join(dir, "skill", "SKILL.md"))
	if _, err := frontmatter.MustParse(strings.NewReader(raw), &fm, frontmatter.NewFormat("---", "---", yaml.Unmarshal)); err != nil {
		t.Fatalf("the front matter of the skill is not valid YAML: %v", err)
	}
	return fm
}

func saveRecordsScaffold(t *testing.T, chat bool) {
	s := newAppServices(t, true, Options{})
	s.withChecker()
	rec := s.withRecords(t)
	dir := filepath.Join(t.TempDir(), "designs")
	paths, err := NewScaffold(Toolchains{}).Write(t.Context(), dir, ScaffoldOpts{Name: "designs", Title: "Designs", Chat: chat})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, p := range paths {
		files[p] = fileOf(t, filepath.Join(dir, filepath.FromSlash(p)))
	}
	v, err := saveAs(s, "ws1", "designs", files, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.apps.Get(t.Context(), v.ArtifactID)
	if err != nil || a.Manifest.Level() != LevelRecords {
		t.Fatalf("the app: %v %+v", err, a)
	}
	applied, _, err := rec.migrator.Applied(t.Context(), a.Manifest.recordsPath(a.ArtifactID))
	if err != nil || applied.Hash() != a.Manifest.Records.Hash() {
		t.Fatalf("the save did not make the tables: %v", err)
	}
	if calls := s.uv.calls(t); len(calls) != 0 {
		t.Fatalf("uv ran: %v", argv(calls))
	}
	m := a.Manifest
	if (m.Capabilities.Chat != nil) != chat || chat != slices.Contains(paths, "web/chat.js") || chat != slices.Contains(paths, "skill/CHAT.md") {
		t.Fatalf("the chat of the app: %+v %v", m.Capabilities.Chat, paths)
	}
	if errs := viewCatalog(t).CheckViews(m.Views, m.Records, os.DirFS(dir)); len(errs) > 0 {
		t.Fatalf("the views of the app: %v", errs)
	}
}
