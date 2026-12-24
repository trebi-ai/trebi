package apps

import (
	"cmp"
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
)

// ScaffoldLevel says what a new app has.
type ScaffoldLevel string

// The levels of a new app. ScaffoldCode adds a tool to the records, and ScaffoldService adds a service too.
const (
	ScaffoldRecords ScaffoldLevel = "records"
	ScaffoldCode    ScaffoldLevel = "code"
	ScaffoldService ScaffoldLevel = "service"
)

// ScaffoldOpts is one new app: its name, its title, its description, and its level.
type ScaffoldOpts struct {
	Name        string
	Title       string
	Description string
	Level       ScaffoldLevel // empty is ScaffoldRecords
	Chat        bool          // adds a chat; only a records app
	// The look of the app. An empty field takes the default.
	Color     string
	Icon      string
	ShortName string
}

// scaffoldFile is one file of a new app: its path in the folder, and its text.
type scaffoldFile struct {
	path string
	body string
}

// scaffoldData is what the templates read: the options of the app, and the first letter of the title.
type scaffoldData struct {
	ScaffoldOpts
	Mark string
}

// Scaffold writes a new app into a folder: the files of the templates, the runtime package, then the format, the lock file and the built page that Bun makes. It does not call `bun init`, so the files are fixed. The app passes the check of a save as it is.
type Scaffold struct {
	bun *Bun
}

// The layout of the templates: scaffold/records/ is a records app, and Trebi makes its page from its views. An app with code has scaffold/shared/ and one page: scaffold/code/ or scaffold/service/.
const (
	scaffoldRoot   = "scaffold"
	scaffoldShared = scaffoldRoot + "/shared"
	// scaffoldBlock is the records block of each new app.
	scaffoldBlock = scaffoldRoot + "/records.json.tmpl"
	manifestFile  = "trebi.json"
	tmplSuffix    = ".tmpl"
)

//go:embed all:scaffold
var scaffoldFS embed.FS

// ErrDirNotEmpty is a new app in a folder that holds a file.
var ErrDirNotEmpty = errors.New("the folder is not empty")

// scaffoldNameRE is the name of a new app: an artifact name that starts with a letter.
var scaffoldNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// scaffoldServiceFiles are the templates of a service in scaffold/shared/.
var scaffoldServiceFiles = []string{"api.json", "src/api.ts", "src/server.ts", "tests/api_test.ts", "web/src/main.ts"} //nolint:gochecknoglobals // static list, never mutated

// scaffoldChatFiles are the templates of the chat of a records app.
var scaffoldChatFiles = []string{"skill/CHAT.md", "web/chat.js"} //nolint:gochecknoglobals // static list, never mutated

// NewScaffold makes the scaffold. bun makes the lock file and the built page of the new folder.
func NewScaffold(bun *Bun) *Scaffold { return &Scaffold{bun: bun} }

// Write writes the app o into dir. For an app with code, it then makes its lock file and, for a service, its built page. A records app needs no Bun. dir must be absent or empty. It returns the paths of the files that it wrote, relative to dir and in alphabetical order. Errors: *artifacts.InvalidError, ErrDirNotEmpty, artifacts.ErrNoBun (then it writes no file), the end of ctx, and a failure of Bun: the files stay, and the error says how to make the lock file.
func (s *Scaffold) Write(ctx context.Context, dir string, o ScaffoldOpts) ([]string, error) {
	if err := o.Check(); err != nil {
		return nil, err
	}
	if err := checkEmptyDir(dir); err != nil {
		return nil, err
	}
	o.Level = o.level()
	kit := DefaultDesignKit()
	o.Color = cmp.Or(o.Color, kit.accent)
	o.Icon = cmp.Or(o.Icon, defaultGlyph)
	o.ShortName = cmp.Or(o.ShortName, shortTitle(o.Title))
	files, err := o.render()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(files, func(f scaffoldFile) bool { return f.path == manifestFile })
	m, errs := ParseManifest([]byte(files[i].body))
	if len(errs) > 0 {
		return nil, &artifacts.InvalidError{Fields: errs}
	}
	if m.HasCode() {
		if err := s.bun.Ready(ctx, true); err != nil {
			return nil, err
		}
	}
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
	if !m.HasCode() {
		slices.Sort(paths)
		return paths, nil
	}
	if _, err := WritePackage(dir); err != nil {
		return paths, err
	}
	err = fs.WalkDir(os.DirFS(dir), runtimeFolder, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, p)
		}
		return err
	})
	if err != nil {
		return paths, err
	}
	slices.Sort(paths)
	return paths, s.lock(ctx, dir, m)
}

// lock makes the lock file of the app in dir, and the built page of a service. A failure leaves the files in dir, and the error says how to make the lock file.
func (s *Scaffold) lock(ctx context.Context, dir string, m Manifest) error {
	step := "bun install"
	out, err := s.bun.Relock(ctx, dir, m)
	if err == nil && m.Service != nil {
		step = "bun build"
		out, err = s.bun.BuildPage(ctx, dir)
	}
	if err == nil {
		// The title and the description can make a line that the format step of a check refuses.
		step = "bun fmt"
		out, err = s.bun.Format(ctx, dir)
	}
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("%s in %s: %w", step, dir, ctx.Err())
	}
	return fmt.Errorf("%s in %s: %v\n%s\nThe files of the app are in %s. Run `trebi app upgrade %s`, then `trebi app check --fix %s`, when Bun works",
		step, dir, err, strings.TrimSpace(string(out)), dir, dir, dir)
}

// Check refuses a level that is not records, code, or service, a name that is not an artifact name that starts with a letter, and a title that the app description does not admit. Errors: *artifacts.InvalidError.
func (o ScaffoldOpts) Check() error {
	var errs []artifacts.FieldError
	if level := o.level(); level != ScaffoldRecords && level != ScaffoldCode && level != ScaffoldService {
		errs = append(errs, artifacts.FieldError{Field: "level", Message: "must be records, code, or service"})
	}
	if o.Chat && o.level() != ScaffoldRecords {
		errs = append(errs, artifacts.FieldError{Field: "chat", Message: "is for a records app; in an app with code, add the chat by hand"})
	}
	if !scaffoldNameRE.MatchString(o.Name) {
		errs = append(errs, artifacts.FieldError{Field: "name", Message: "must match " + scaffoldNameRE.String()})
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

// Service reports whether the app has a service.
func (o ScaffoldOpts) Service() bool { return o.Level == ScaffoldService }

// level is the level of the app: records when none is named.
func (o ScaffoldOpts) level() ScaffoldLevel { return cmp.Or(o.Level, ScaffoldRecords) }

// render gives each file of the new app from the templates of its level. The templates of a service are there only for ScaffoldService. o.Level is set.
func (o ScaffoldOpts) render() ([]scaffoldFile, error) {
	root := template.New("scaffold").Funcs(template.FuncMap{"quote": quote, "html": html.EscapeString})
	if _, err := root.ParseFS(scaffoldFS, scaffoldBlock); err != nil {
		return nil, fmt.Errorf("template %s: %w", scaffoldBlock, err)
	}
	mark := ""
	if r := []rune(strings.TrimSpace(o.Title)); len(r) > 0 {
		mark = string(unicode.ToUpper(r[0]))
	}
	var files []scaffoldFile
	for _, base := range o.templates() {
		err := fs.WalkDir(scaffoldFS, base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, tmplSuffix) {
				return err
			}
			rel := strings.TrimSuffix(strings.TrimPrefix(p, base+"/"), tmplSuffix)
			if !o.Service() && slices.Contains(scaffoldServiceFiles, rel) {
				return nil
			}
			if !o.Chat && slices.Contains(scaffoldChatFiles, rel) {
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
			if err := t.Execute(&body, scaffoldData{ScaffoldOpts: o, Mark: mark}); err != nil {
				return fmt.Errorf("template %s: %w", p, err)
			}
			files = append(files, scaffoldFile{path: rel, body: body.String()})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// templates are the folders of the level.
func (o ScaffoldOpts) templates() []string {
	page := scaffoldRoot + "/" + string(o.Level)
	if o.Level == ScaffoldRecords {
		return []string{page}
	}
	return []string{scaffoldShared, page}
}

// quote gives s as a JSON string. YAML reads it as a double-quoted scalar.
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
