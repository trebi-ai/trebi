package templates

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/registry"
)

// Source says where a template folder lives. A workspace template is
// narrower than a global one, and a global one is narrower than an official
// one. An installed template came from outside. It has the level of its
// install: a workspace id for one workspace, empty for all.
type Source string

// Sources.
const (
	SourceWorkspace Source = "workspace"
	SourceGlobal    Source = "global"
	SourceInstalled Source = "installed"
	SourceOfficial  Source = "official"
)

// Roots gives the folder of a workspace. The workspaces service implements
// it, so this package does not import it.
type Roots interface {
	WorkspaceRoot(ctx context.Context, workspaceID string) (string, error)
}

// Origin is one source of template folders.
type Origin interface {
	Kind() Source
	ReadOnly() bool
	// Names lists the template folder names that the workspace sees.
	Names(ctx context.Context, workspaceID string) ([]string, error)
	// Open returns the folder and its path. The path is empty for an
	// embedded source. A missing folder is ErrNotFound.
	Open(ctx context.Context, workspaceID, name string) (fs.FS, string, error)
}

// idOrigin is an optional seam of an Origin. When it is there, the id comes
// from the origin (for example an install row), and the id and from keys of
// TEMPLATE.md do not count. Trebi writes no id.
type idOrigin interface {
	templateID(ctx context.Context, workspaceID, name string) (string, error)
}

// Remover is an optional seam of an Origin. Delete calls it in place of the
// removal of a folder. A read-only origin without it gives ErrReadOnly.
type Remover interface {
	Remove(ctx context.Context, workspaceID, name string) error
}

// decorator is an optional seam of an Origin. decorate sets the fields that
// the origin knows, such as the trust, on a template that it opened.
type decorator interface {
	decorate(ctx context.Context, workspaceID string, t *Template) error
}

// scopedOrigin is an optional seam of an Origin that holds the templates of
// one workspace. scope gives the workspace id of the Target for the
// workspace id of a call, and false when the call names no workspace. An
// Origin without it is not tied to a workspace.
type scopedOrigin interface {
	scope(workspaceID string) (string, bool)
}

// dirOrigin is a source of folders on disk that the user owns.
type dirOrigin struct {
	kind Source
	root func(ctx context.Context, workspaceID string) (string, error)
}

func (o *dirOrigin) Kind() Source   { return o.kind }
func (o *dirOrigin) ReadOnly() bool { return false }

func (o *dirOrigin) Names(ctx context.Context, workspaceID string) ([]string, error) {
	root, err := o.root(ctx, workspaceID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, e.Name())); err == nil && info.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func (o *dirOrigin) Open(ctx context.Context, workspaceID, name string) (fs.FS, string, error) {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return nil, "", ErrNotFound
	}
	root, err := o.root(ctx, workspaceID)
	if err != nil {
		return nil, "", err
	}
	dir := filepath.Join(root, name)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, "", ErrNotFound
	}
	return os.DirFS(dir), dir, nil
}

// Dir is the path of a template folder, found or not.
func (o *dirOrigin) Dir(ctx context.Context, workspaceID, name string) (string, error) {
	root, err := o.root(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, name), nil
}

//go:embed official
var officialFS embed.FS

// officialOrigin serves the official templates of the build snapshot: the
// latest bundle of each entry that the trebi publisher owns.
type officialOrigin struct{ svc *Service }

func (officialOrigin) Kind() Source   { return SourceOfficial }
func (officialOrigin) ReadOnly() bool { return true }

func (o officialOrigin) Names(context.Context, string) ([]string, error) {
	idx, bundles, err := o.svc.embedded()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range idx.Entries {
		if _, ok := bundles[e.Name+"@"+e.Latest]; ok && e.Publisher == officialPublisher {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

func (o officialOrigin) Open(ctx context.Context, _, name string) (fs.FS, string, error) {
	names, err := o.Names(ctx, "")
	if err != nil {
		return nil, "", err
	}
	if !slices.Contains(names, name) {
		return nil, "", ErrNotFound
	}
	idx, bundles, _ := o.svc.embedded()
	i := slices.IndexFunc(idx.Entries, func(e registry.TemplateIndexEntry) bool { return e.Name == name })
	b, err := ReadBundle(bytes.NewReader(bundles[name+"@"+idx.Entries[i].Latest]))
	if err != nil {
		return nil, "", fmt.Errorf("official template %s: %w", name, err)
	}
	return b.Tree, "", nil
}

// NameUnder returns the template folder name of a path under root. It is
// false for the root itself and for a path outside it. The file watcher uses
// it.
func NameUnder(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	name, _, _ := strings.Cut(rel, string(filepath.Separator))
	return name, true
}

func newWorkspaceOrigin(roots Roots) *dirOrigin {
	return &dirOrigin{kind: SourceWorkspace, root: func(ctx context.Context, id string) (string, error) {
		if id == "" {
			return "", ErrNotFound
		}
		root, err := roots.WorkspaceRoot(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", err
		}
		return filepath.Join(root, job.TemplatesDir), nil
	}}
}

func newGlobalOrigin() *dirOrigin {
	return &dirOrigin{kind: SourceGlobal, root: func(context.Context, string) (string, error) { return home.TemplatesDir(), nil }}
}

// scopeOf gives the workspace id that a Target of o carries, and false when o
// cannot hold a template for the call.
func scopeOf(o Origin, workspaceID string) (string, bool) {
	if so, ok := o.(scopedOrigin); ok {
		return so.scope(workspaceID)
	}
	return "", true
}

// perWorkspace reports whether o holds the templates of single workspaces.
func perWorkspace(o Origin) bool {
	so, ok := o.(scopedOrigin)
	if !ok {
		return false
	}
	ws, _ := so.scope("ws")
	return ws != ""
}

func (o *dirOrigin) scope(ws string) (string, bool) {
	if o.kind == SourceWorkspace {
		return ws, ws != ""
	}
	return "", true
}

// decorate marks the template as official.
func (officialOrigin) decorate(_ context.Context, _ string, t *Template) error {
	t.Trust = TrustOfficial
	return nil
}
