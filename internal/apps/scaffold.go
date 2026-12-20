package apps

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"unicode"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// ScaffoldOpts is one new app: its name, its title, its description, and whether it has a service.
type ScaffoldOpts struct {
	Name        string
	Title       string
	Description string
	Service     bool
}

// scaffoldFile is one file of a new app: its path in the folder, and its text.
type scaffoldFile struct {
	path string
	body string
}

// scaffoldData is what the templates read: the options of the app, the Python that the app uses, and the first letter of the title.
type scaffoldData struct {
	ScaffoldOpts
	Python string
	Mark   string
}

// Scaffold writes a new app into a folder: the files of the templates, then the lock file that uv makes. It does not call `uv init`, so the files are fixed. The app passes the check of a save as it is.
type Scaffold struct {
	uv *UV
}

// The layout of the templates in scaffold/.
const (
	scaffoldRoot = "scaffold"
	tmplSuffix   = ".tmpl"
	// scaffoldPython is the Python of a new app. Each template names it, and the lock of uv asks for it.
	scaffoldPython = "3.12"
	// packageDir is the folder of the templates that becomes src/<package>/.
	packageDir = "src/package"
	// lockOutput is the most output of `uv lock` that an error keeps.
	lockOutput = 64 << 10
)

//go:embed all:scaffold
var scaffoldFS embed.FS

// ErrDirNotEmpty is a new app in a folder that holds a file.
var ErrDirNotEmpty = errors.New("the folder is not empty")

// scaffoldNameRE is the name of a new app: an artifact name that starts with a letter, so that it is also a Python package name.
var scaffoldNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// scaffoldServiceFiles are the templates of a service. Write writes them only with ScaffoldOpts.Service.
var scaffoldServiceFiles = []string{ //nolint:gochecknoglobals // the list of the templates of a service, never mutated
	packageDir + "/logs.py",
	packageDir + "/server.py",
	"tests/test_server.py",
}

// NewScaffold makes the scaffold. uv runs `uv lock --python <python>` on the new folder.
func NewScaffold(uv *UV) *Scaffold { return &Scaffold{uv: uv} }

// Write writes the app o into dir, then runs `uv lock --python <python>` in dir. dir must be absent or empty. It returns the paths of the files that it wrote, relative to dir and in alphabetical order. Errors: *artifacts.InvalidError, ErrDirNotEmpty, artifacts.ErrNoUV (then it writes no file), the end of ctx, and a failure of `uv lock`: the files stay, and the error says how to make the lock file.
func (s *Scaffold) Write(ctx context.Context, dir string, o ScaffoldOpts) ([]string, error) {
	if err := o.Check(); err != nil {
		return nil, err
	}
	if err := checkEmptyDir(dir); err != nil {
		return nil, err
	}
	run, err := s.lockCommand(dir)
	if err != nil {
		return nil, err
	}
	files, err := o.render()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b scaffoldFile) int { return strings.Compare(a.path, b.path) })
	paths := make([]string, 0, len(files))
	for _, f := range files {
		dst := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return paths, err
		}
		if err := os.WriteFile(dst, []byte(f.body), 0o644); err != nil {
			return paths, err
		}
		paths = append(paths, f.path)
	}
	return paths, runLock(ctx, run, dir)
}

// lockCommand is `uv lock --python <python>` for dir: the bundle of an app needs its lock file. The Python is the one of the app, so uv downloads no other Python to lock. Errors: artifacts.ErrNoUV.
func (s *Scaffold) lockCommand(dir string) (procgroup.Command, error) {
	if s.uv == nil {
		return procgroup.Command{}, artifacts.ErrNoUV
	}
	return s.uv.Command(dir, os.Environ(), "lock", "--python", scaffoldPython)
}

// Check refuses a name that is not an artifact name that starts with a letter, a name that is a word of Python, and a title that the app description does not admit. Errors: *artifacts.InvalidError.
func (o ScaffoldOpts) Check() error {
	var errs []artifacts.FieldError
	switch {
	case !scaffoldNameRE.MatchString(o.Name):
		errs = append(errs, artifacts.FieldError{Field: "name", Message: "must match " + scaffoldNameRE.String()})
	case pythonKeyword(o.Package()):
		errs = append(errs, artifacts.FieldError{Field: "name",
			Message: fmt.Sprintf("%q is a word of Python, so the package cannot have that name. Use another name.", o.Package())})
	}
	switch n := utf8.RuneCountInString(strings.TrimSpace(o.Title)); {
	case n == 0:
		errs = append(errs, artifacts.FieldError{Field: "title", Message: "is required"})
	case n > maxTitleRunes:
		errs = append(errs, artifacts.FieldError{Field: "title", Message: fmt.Sprintf("must be 1 to %d characters", maxTitleRunes)})
	}
	if len(errs) > 0 {
		return &artifacts.InvalidError{Fields: errs}
	}
	return nil
}

// Package is the name of the Python package of the app: the name with an underscore in place of each hyphen.
func (o ScaffoldOpts) Package() string { return strings.ReplaceAll(o.Name, "-", "_") }

// target is the path in the folder of the new app for the template at rel.
func (o ScaffoldOpts) target(rel string) string {
	if rel == "python-version" {
		return ".python-version"
	}
	return strings.ReplaceAll(rel, packageDir+"/", "src/"+o.Package()+"/")
}

// render gives each file of the new app from the templates of scaffold/. The templates of a service are there only with Service.
func (o ScaffoldOpts) render() ([]scaffoldFile, error) {
	root := template.New("scaffold").Funcs(template.FuncMap{"quote": quote, "html": html.EscapeString})
	mark := ""
	if r := []rune(strings.TrimSpace(o.Title)); len(r) > 0 {
		mark = string(unicode.ToUpper(r[0]))
	}
	var files []scaffoldFile
	err := fs.WalkDir(scaffoldFS, scaffoldRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, tmplSuffix) {
			return err
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(p, scaffoldRoot+"/"), tmplSuffix)
		if !o.Service && slices.Contains(scaffoldServiceFiles, rel) {
			return nil
		}
		raw, err := fs.ReadFile(scaffoldFS, p)
		if err != nil {
			return err
		}
		t, err := root.New(rel).Parse(string(raw))
		if err != nil {
			return fmt.Errorf("template %s: %w", p, err)
		}
		var body strings.Builder
		if err := t.Execute(&body, scaffoldData{ScaffoldOpts: o, Python: scaffoldPython, Mark: mark}); err != nil {
			return fmt.Errorf("template %s: %w", p, err)
		}
		files = append(files, scaffoldFile{path: o.target(rel), body: body.String()})
		return nil
	})
	return files, err
}

// runLock runs `uv lock` that the scaffold built for dir. A failure leaves the files of the app in dir, and the error says how to make the lock file.
func runLock(ctx context.Context, run procgroup.Command, dir string) error {
	out, err := run.Run(ctx, lockOutput)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("uv lock in %s: %w", dir, ctx.Err())
	}
	return fmt.Errorf("uv lock in %s: %v\n%s\nThe files of the app are in %s. Run `uv lock` in %s when uv works",
		dir, err, strings.TrimSpace(string(out)), dir, dir)
}

// pythonKeyword reports whether name is a word of Python. Such a word cannot be the name of a module, so uv cannot build the app.
func pythonKeyword(name string) bool {
	switch name {
	case "and", "as", "assert", "async", "await", "break", "class", "continue", "def", "del", "elif", "else",
		"except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda", "nonlocal", "not",
		"or", "pass", "raise", "return", "try", "while", "with", "yield":
		return true
	}
	return false
}

// quote gives s as a JSON string. TOML reads it as a basic string, and YAML as a double-quoted scalar.
func quote(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "\x7f", `\u007f`)
}

// checkEmptyDir reports whether dir is absent or empty. A folder with a file in it gives ErrDirNotEmpty.
func checkEmptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%w: %s", ErrDirNotEmpty, dir)
	}
	return nil
}
