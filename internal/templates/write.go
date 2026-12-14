package templates

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/trebi-ai/trebi/internal/job"
	"gopkg.in/yaml.v3"
)

// CreateOpts is the request of Create. Content is the full TEMPLATE.md when
// set. Without it Trebi writes a short TEMPLATE.md from Title and
// Description.
type CreateOpts struct {
	Source                                         Source
	WorkspaceID, Name, Title, Description, Content string
}

// CopyOpts is the request of Copy. An empty NewName keeps the name.
type CopyOpts struct {
	FromSource      Source
	FromWorkspaceID string
	Name            string
	To              Source
	ToWorkspaceID   string
	NewName         string
}

// SaveOpts is one atomic save. A nil value in Jobs removes the job folder.
type SaveOpts struct {
	Content *string
	Jobs    map[string]*string
	IfMatch string
}

// dirOf finds the origin and the root folder of a source that the user owns.
func (s *Service) dirOf(ctx context.Context, src Source, ws string) (*dirOrigin, string, error) {
	o := s.origin(src, ws)
	if o == nil {
		return nil, "", fmt.Errorf("%w: %q", ErrBadSource, src)
	}
	do, ok := o.(*dirOrigin)
	if !ok {
		return nil, "", ErrReadOnly
	}
	root, err := do.root(ctx, ws)
	if err != nil {
		return nil, "", err
	}
	return do, root, nil
}

// editable finds the folder of a template that the user owns.
func (s *Service) editable(ctx context.Context, t Target) (*dirOrigin, string, error) {
	do, root, err := s.dirOf(ctx, t.Source, t.norm().WorkspaceID)
	if err != nil {
		return nil, "", err
	}
	if err := ValidName(t.Name); err != nil {
		return nil, "", err
	}
	dir := filepath.Join(root, t.Name)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, "", ErrNotFound
	}
	return do, dir, nil
}

// newDir makes an empty folder next to the place of a new template. The
// caller fills it and renames it with place.
func newDir(root, name string) (string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, "."+name+".new-")
}

// place renames a filled folder to its name. An existing folder is ErrExists.
func place(tmp, dest string) error {
	if _, err := os.Lstat(dest); err == nil {
		return ErrExists
	}
	return os.Rename(tmp, dest)
}

// Create makes a template folder with a new id.
func (s *Service) Create(ctx context.Context, o CreateOpts) (*Template, error) {
	tg := Target{Source: o.Source, WorkspaceID: o.WorkspaceID, Name: o.Name}.norm()
	do, root, err := s.dirOf(ctx, tg.Source, tg.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := ValidName(tg.Name); err != nil {
		return nil, err
	}
	if s.installTaken(ctx, tg) {
		return nil, ErrExists
	}
	content := []byte(o.Content)
	if o.Content == "" {
		if content, err = newTemplateMD(o.Title, o.Description); err != nil {
			return nil, err
		}
	}
	if content, err = job.WithID(content, NewID()); err != nil {
		return nil, err
	}
	if _, err := LoadFS(fstest.MapFS{FileTemplate: {Data: content}}, tg.Name); err != nil {
		return nil, err
	}
	defer s.lock(tg)()
	tmp, err := newDir(root, tg.Name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := job.WriteAtomic(filepath.Join(tmp, FileTemplate), content); err != nil {
		return nil, err
	}
	if err := place(tmp, filepath.Join(root, tg.Name)); err != nil {
		return nil, err
	}
	t, _, err := s.sync(ctx, do, tg.WorkspaceID, tg.Name)
	return t, err
}

func newTemplateMD(title, description string) ([]byte, error) {
	if strings.TrimSpace(title) == "" {
		return nil, &InvalidError{Issues: job.IssueList{{Path: FileTemplate + ":title", Code: job.CodeTemplateFileInvalid, Severity: job.SeverityError, Message: "title is required"}}}
	}
	fm := struct {
		Title       string `yaml:"title"`
		Description string `yaml:"description,omitempty"`
	}{strings.TrimSpace(title), description}
	b, err := yaml.Marshal(fm)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("---\n"), b...), []byte("---\n\n")...), nil
}

// Copy copies a template folder, gives the copy a new id, and writes from in
// its TEMPLATE.md.
func (s *Service) Copy(ctx context.Context, o CopyOpts) (*Template, error) {
	to := Target{Source: o.To, WorkspaceID: o.ToWorkspaceID, Name: o.NewName}.norm()
	if to.Name == "" {
		to.Name = o.Name
	}
	do, root, err := s.dirOf(ctx, to.Source, to.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := ValidName(to.Name); err != nil {
		return nil, err
	}
	if s.installTaken(ctx, to) {
		return nil, ErrExists
	}
	from, err := s.Get(ctx, o.FromWorkspaceID, o.FromSource, o.Name)
	if err != nil {
		return nil, err
	}
	fsys, _, err := s.origin(from.Source, from.WorkspaceID).Open(ctx, from.WorkspaceID, from.Name)
	if err != nil {
		return nil, err
	}
	defer s.lock(to)()
	if _, err := os.Lstat(filepath.Join(root, to.Name)); err == nil {
		return nil, ErrExists
	}
	tmp, err := newDir(root, to.Name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := copyFolder(fsys, tmp); err != nil {
		return nil, err
	}
	if err := from.stampCopy(tmp); err != nil {
		return nil, err
	}
	if _, err := LoadFS(os.DirFS(tmp), to.Name); err != nil {
		return nil, err
	}
	if err := place(tmp, filepath.Join(root, to.Name)); err != nil {
		return nil, err
	}
	t, _, err := s.sync(ctx, do, to.WorkspaceID, to.Name)
	return t, err
}

// stampCopy writes the from key and a new id into the TEMPLATE.md of the copy in dir.
func (t *Template) stampCopy(dir string) error {
	file := filepath.Join(dir, FileTemplate)
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if data, err = setFrontmatterKey(data, "from", t.copyFrom()); err != nil {
		return err
	}
	if data, err = job.WithID(data, NewID()); err != nil {
		return err
	}
	return job.WriteAtomic(file, data)
}

// installTaken reports whether an install holds the name at the level of a
// target that the user owns.
func (s *Service) installTaken(ctx context.Context, t Target) bool {
	_, err := s.st.TemplateInstall(ctx, t.norm().WorkspaceID, t.Name)
	return err == nil
}

// copyFrom is the from key of a copy of t. A copy of an installed template
// also says which version and kind it came from.
func (t *Template) copyFrom() From {
	f := From{Source: string(t.Source), Name: t.Name, Revision: t.Revision}
	if in := t.Install; in != nil {
		f.Version, f.Kind = in.Version, string(in.Kind)
		if in.Link != nil {
			f.URL = in.Link.URL()
		}
	}
	return f
}

// copyFolder copies the regular files of fsys into dir. A name that starts
// with a dot stays out.
func copyFolder(fsys fs.FS, dir string) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		if info, err := fs.Stat(fsys, p); err != nil || !info.Mode().IsRegular() {
			return nil
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		return job.WriteAtomic(dst, data)
	})
}

// setFrontmatterKey sets one top-level key of the frontmatter. The other
// keys and the body stay.
func setFrontmatterKey(data []byte, key string, value any) ([]byte, error) {
	return setFrontmatter(data, map[string]any{key: value}, nil, false)
}

// setFrontmatter sets top-level keys of the frontmatter and, when newBody is
// not nil, replaces the body. A nil value removes its key. With merge, a map
// value joins the map that the key holds (a nil entry removes that entry);
// a list or a scalar replaces it.
func setFrontmatter(data []byte, keys map[string]any, newBody *string, merge bool) ([]byte, error) {
	fm, body, has := splitFrontmatter(data)
	var doc yaml.Node
	if has {
		if err := yaml.Unmarshal(fm, &doc); err != nil {
			return nil, err
		}
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	m := doc.Content[0]
	if err := setKeys(m, keys, merge); err != nil {
		return nil, err
	}
	if newBody != nil {
		body = nil
		if text := strings.TrimSpace(*newBody); text != "" {
			body = []byte("\n" + text + "\n")
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	out := append([]byte("---\n"), buf.Bytes()...)
	return append(append(out, "---\n"...), body...), nil
}

// setKeys applies the keys of setFrontmatter to a mapping node.
func setKeys(m *yaml.Node, keys map[string]any, merge bool) error {
	if merge {
		return mergeMapping(m, keys)
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if keys[key] == nil {
			m.Content = removeKey(m.Content, key)
			continue
		}
		if err := putKey(m, mapGet(m, key), key, keys[key]); err != nil {
			return err
		}
	}
	return nil
}

// putKey encodes a value into the node cur of a key, or appends the key when
// cur is nil.
func putKey(m, cur *yaml.Node, key string, value any) error {
	var val yaml.Node
	if err := val.Encode(value); err != nil {
		return err
	}
	if cur != nil {
		*cur = val
	} else {
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &val)
	}
	return nil
}

// mergeMapping joins patch into a mapping node. A nil entry removes its key.
// A map value joins the map of its key; it replaces a scalar or a list, but
// a scalar harness becomes {name: <scalar>} first.
func mergeMapping(m *yaml.Node, patch map[string]any) error {
	for _, key := range slices.Sorted(maps.Keys(patch)) {
		cur := mapGet(m, key)
		switch v := patch[key].(type) {
		case nil:
			m.Content = removeKey(m.Content, key)
		case map[string]any:
			if key == "harness" {
				expandHarness(cur)
			}
			if cur == nil {
				cur = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, cur)
			} else if cur.Kind != yaml.MappingNode {
				*cur = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
			if err := mergeMapping(cur, v); err != nil {
				return err
			}
		default:
			if err := putKey(m, cur, key, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// expandHarness turns a scalar harness node into the mapping {name: <scalar>}
// in place, so a patch of the model or the effort keeps the name.
func expandHarness(cur *yaml.Node) {
	if cur == nil || cur.Kind != yaml.ScalarNode {
		return
	}
	name := cur.Value
	*cur = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if strings.TrimSpace(name) != "" {
		cur.Content = []*yaml.Node{{Kind: yaml.ScalarNode, Value: "name"}, {Kind: yaml.ScalarNode, Value: name}}
	}
}

// removeKey drops one key and its value from the content of a mapping node.
func removeKey(content []*yaml.Node, key string) []*yaml.Node {
	for i := 0; i+1 < len(content); i += 2 {
		if content[i].Value == key {
			return slices.Delete(content, i, i+2)
		}
	}
	return content
}

// change is one file edit. del removes the file or the folder.
type change struct {
	rel  string
	data []byte
	del  bool
}

func (c change) isDefinition() bool {
	return c.rel == FileTemplate || (strings.HasPrefix(c.rel, DirJobs+"/") && path.Base(c.rel) == FileJob)
}

// cleanRel checks a path in a template folder. It must stay inside, and no
// part of it starts with a dot.
func cleanRel(rel string) (string, error) {
	clean := path.Clean(filepath.ToSlash(rel))
	if rel == "" || clean == "." || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q", ErrBadPath, rel)
	}
	for _, part := range strings.Split(clean, "/") {
		if strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("%w: %q starts with a dot", ErrBadPath, rel)
		}
	}
	return clean, nil
}

// safePath joins dir and rel and refuses a link on the way.
func safePath(dir, rel string) (string, error) {
	cur := dir
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: %q goes through a link", ErrBadPath, rel)
		}
	}
	return cur, nil
}

// currentID reads the id key of the TEMPLATE.md in dir.
func currentID(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, FileTemplate))
	if err != nil {
		return ""
	}
	node, _, err := parseFrontmatter(data)
	if err != nil {
		return ""
	}
	if n := mapGet(node, "id"); n != nil {
		return n.Value
	}
	return ""
}

// overlay reads the folder into memory and applies the changes to it.
func overlay(dir string, changes []change) (fstest.MapFS, error) {
	over := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err == nil {
			over[p] = &fstest.MapFile{Data: data}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		if !c.del {
			over[c.rel] = &fstest.MapFile{Data: c.data}
			continue
		}
		delete(over, c.rel)
		for p := range over {
			if strings.HasPrefix(p, c.rel+"/") {
				delete(over, p)
			}
		}
	}
	return over, nil
}

// checkChanges refuses a change that leaves one of its own definition files
// with an error. An error in another file does not stop it.
func checkChanges(dir, name string, changes []change) error {
	var files []string
	for _, c := range changes {
		if c.isDefinition() {
			files = append(files, c.rel)
		}
	}
	if len(files) == 0 {
		return nil
	}
	over, err := overlay(dir, changes)
	if err != nil {
		return err
	}
	_, lerr := LoadFS(over, name)
	var inv *InvalidError
	if !errors.As(lerr, &inv) {
		return lerr
	}
	var blocking job.IssueList
	for _, is := range inv.Issues {
		file, _, _ := strings.Cut(is.Path, ":")
		if is.Severity == job.SeverityError && slices.Contains(files, file) {
			blocking = append(blocking, is)
		}
	}
	if len(blocking) > 0 {
		return &InvalidError{Issues: blocking}
	}
	return nil
}

// apply writes the changes. When a write fails, it puts back the files that
// it wrote. The removals come last.
func apply(dir string, changes []change) error {
	type old struct {
		path string
		data []byte
		had  bool
	}
	var done []old
	restore := func() {
		for i := len(done) - 1; i >= 0; i-- {
			if done[i].had {
				_ = job.WriteAtomic(done[i].path, done[i].data) //nolint:errcheck // best effort
			} else {
				_ = os.Remove(done[i].path)
			}
		}
	}
	for _, c := range changes {
		if c.del {
			continue
		}
		p, err := safePath(dir, c.rel)
		if err != nil {
			restore()
			return err
		}
		prev, readErr := os.ReadFile(p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			restore()
			return err
		}
		if err := job.WriteAtomic(p, c.data); err != nil {
			restore()
			return err
		}
		done = append(done, old{path: p, data: prev, had: readErr == nil})
	}
	for _, c := range changes {
		if !c.del {
			continue
		}
		p, err := safePath(dir, c.rel)
		if err == nil {
			err = os.RemoveAll(p)
		}
		if err != nil {
			restore()
			return err
		}
	}
	return nil
}

// match checks the If-Match tag against the hash of the folder.
func match(dir, ifMatch string) error {
	if ifMatch == "" {
		return nil
	}
	h, err := Hash(os.DirFS(dir))
	if err != nil {
		return err
	}
	if h != ifMatch {
		return ErrPrecondition
	}
	return nil
}

// edit runs the steps that every write shares: the lock, If-Match, the
// check, the write, and one sync.
func (s *Service) edit(ctx context.Context, tg Target, ifMatch string, build func(dir string) ([]change, error)) (*Template, error) {
	tg = tg.norm()
	do, dir, err := s.editable(ctx, tg)
	if err != nil {
		return nil, err
	}
	defer s.lock(tg)()
	if err := match(dir, ifMatch); err != nil {
		return nil, err
	}
	changes, err := build(dir)
	if err != nil {
		return nil, err
	}
	if err := checkChanges(dir, tg.Name, changes); err != nil {
		return nil, err
	}
	if err := apply(dir, changes); err != nil {
		return nil, err
	}
	t, _, err := s.sync(ctx, do, tg.WorkspaceID, tg.Name)
	return t, err
}

// keepID puts the id of the folder into new TEMPLATE.md content. The id
// belongs to the folder, not to the text.
func keepID(dir string, content []byte) ([]byte, error) {
	if id := currentID(dir); id != "" {
		return job.WithID(content, id)
	}
	return content, nil
}

// Write writes one file in a template folder. It refuses a write that leaves
// TEMPLATE.md or a JOB.md with an error.
func (s *Service) Write(ctx context.Context, t Target, rel string, data []byte, ifMatch string) (*Template, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return nil, err
	}
	return s.edit(ctx, t, ifMatch, func(dir string) ([]change, error) {
		if clean == FileTemplate {
			var err error
			if data, err = keepID(dir, data); err != nil {
				return nil, err
			}
		}
		return []change{{rel: clean, data: data}}, nil
	})
}

// Remove removes one file or folder in a template folder. It refuses to
// leave TEMPLATE.md or a JOB.md missing.
func (s *Service) Remove(ctx context.Context, t Target, rel string) (*Template, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return nil, err
	}
	return s.edit(ctx, t, "", func(dir string) ([]change, error) {
		p, err := safePath(dir, clean)
		if err != nil {
			return nil, err
		}
		if _, err := os.Lstat(p); err != nil {
			return nil, ErrNotFound
		}
		return []change{{rel: clean, del: true}}, nil
	})
}

// Save writes TEMPLATE.md and many JOB.md files in one step. It makes one
// revision and one template.updated. When a file has an error, it writes
// nothing.
func (s *Service) Save(ctx context.Context, t Target, o SaveOpts) (*Template, error) {
	for name := range o.Jobs {
		if err := ValidName(name); err != nil {
			return nil, err
		}
	}
	return s.edit(ctx, t, o.IfMatch, func(dir string) ([]change, error) {
		var changes []change
		if o.Content != nil {
			data, err := keepID(dir, []byte(*o.Content))
			if err != nil {
				return nil, err
			}
			changes = append(changes, change{rel: FileTemplate, data: data})
		}
		names := make([]string, 0, len(o.Jobs))
		for name := range o.Jobs {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			rel := path.Join(DirJobs, name)
			if text := o.Jobs[name]; text != nil {
				changes = append(changes, change{rel: path.Join(rel, FileJob), data: []byte(*text)})
			} else if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel))); err == nil {
				changes = append(changes, change{rel: rel, del: true})
			}
		}
		return changes, nil
	})
}

// PatchOpts is one patch of TEMPLATE.md. Fields maps a frontmatter key to its
// new value; nil removes the key. Instructions replaces the body.
type PatchOpts struct {
	Fields       map[string]any
	Instructions *string
	IfMatch      string
}

// Patch changes keys of the TEMPLATE.md frontmatter and its body, and leaves
// the rest. It refuses a result that the loader rejects.
func (s *Service) Patch(ctx context.Context, t Target, o PatchOpts) (*Template, error) {
	if _, bad := o.Fields["id"]; bad {
		return nil, fmt.Errorf("%w: the id is not patchable", ErrBadPath)
	}
	return s.edit(ctx, t, o.IfMatch, func(dir string) ([]change, error) {
		data, err := os.ReadFile(filepath.Join(dir, FileTemplate))
		if err != nil {
			return nil, err
		}
		out, err := setFrontmatter(data, o.Fields, o.Instructions, true)
		if err != nil {
			return nil, err
		}
		return []change{{rel: FileTemplate, data: out}}, nil
	})
}

// JobPatchOpts is one patch of a template JOB.md. Fields maps a frontmatter
// key to its new value; nil removes the key. Prompt replaces the body.
type JobPatchOpts struct {
	Fields  map[string]any
	Prompt  *string
	IfMatch string
}

// PatchJob changes keys of the frontmatter of jobs/<job>/JOB.md and its body,
// and leaves the rest. It refuses a result that the loader rejects.
func (s *Service) PatchJob(ctx context.Context, t Target, name string, o JobPatchOpts) (*Template, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	rel := path.Join(DirJobs, name, FileJob)
	return s.edit(ctx, t, o.IfMatch, func(dir string) ([]change, error) {
		p, err := safePath(dir, rel)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		out, err := setFrontmatter(data, o.Fields, o.Prompt, true)
		if err != nil {
			return nil, err
		}
		return []change{{rel: rel, data: out}}, nil
	})
}

// Files gives a read view of the files of a template folder, also for an
// embedded official template.
func (s *Service) Files(ctx context.Context, t Target) (fs.FS, error) {
	t = t.norm()
	o := s.origin(t.Source, t.WorkspaceID)
	if o == nil {
		return nil, fmt.Errorf("%w: %q", ErrBadSource, t.Source)
	}
	fsys, _, err := o.Open(ctx, t.WorkspaceID, t.Name)
	return fsys, err
}

// Delete removes a template folder and its store row, and emits
// template.deleted. The caller unlinks the users first. An origin that
// implements Remover uninstalls in place of the folder removal.
func (s *Service) Delete(ctx context.Context, t Target) error {
	t = t.norm()
	o := s.origin(t.Source, t.WorkspaceID)
	if o == nil {
		return fmt.Errorf("%w: %q", ErrBadSource, t.Source)
	}
	defer s.lock(t)()
	row, rowErr := s.st.TemplateByKey(ctx, string(t.Source), t.WorkspaceID, t.Name)
	if remover, ok := o.(Remover); ok {
		if err := remover.Remove(ctx, t.WorkspaceID, t.Name); err != nil {
			return err
		}
	} else {
		_, dir, err := s.editable(ctx, t)
		switch {
		case errors.Is(err, ErrNotFound) && rowErr == nil:
			return s.dropRow(ctx, row)
		case err != nil:
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	if rowErr != nil {
		return nil
	}
	return s.dropRow(ctx, row)
}
