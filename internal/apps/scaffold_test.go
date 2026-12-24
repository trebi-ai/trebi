package apps

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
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

// TestScaffoldRecordsSaves proves that a save of a new records app passes with no check step and no runtime, and makes its tables.
func TestScaffoldRecordsSaves(t *testing.T) {
	t.Run("plain", func(t *testing.T) { saveRecordsScaffold(t, false) })
	t.Run("chat", func(t *testing.T) { saveRecordsScaffold(t, true) })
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
