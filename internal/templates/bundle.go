package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed" // the schema
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/job"
	"gopkg.in/yaml.v3"
)

// BundleFormat is the format string of manifest.json.
const BundleFormat = "trebi-template/1"

// PublishFileName is the optional publish file at the root of a template
// folder. A bundle does not hold it.
const PublishFileName = "trebi-template.yaml"

const (
	manifestFile     = "manifest.json"
	bundleDir        = "template"
	maxManifestBytes = 1 << 20
	tarOverhead      = 2048 // per entry: headers and padding
)

// BundleLimits bound a bundle: the packed file, the unpacked files, and the
// entries.
var BundleLimits = githublink.Limits{Archive: 8 << 20, Size: 32 << 20, Entries: 2000} //nolint:gochecknoglobals // static limits, never mutated

// Checks of a *BundleError.
const (
	checkArchive       = "archive"
	checkTooLarge      = "too_large"
	checkManifestFirst = "manifest_first"
	checkManifestForm  = "manifest_format"
	checkManifestShape = "manifest_schema"
	checkPath          = "path"
	checkEntryType     = "entry_type"
	checkDuplicate     = "duplicate"
	checkLayout        = "layout"
	checkMismatch      = "manifest_mismatch"
)

// Trust is the trust level of a template that came from outside.
type Trust string

// Trust values.
const (
	TrustOfficial  Trust = "official"
	TrustReviewed  Trust = "reviewed"
	TrustCommunity Trust = "community"
)

// Statuses of a CheckResult.
const (
	ResultPass = "pass"
	ResultWarn = "warn"
	ResultFail = "fail"
)

// CheckResult is one row of a check or a lint.
type CheckResult struct {
	Group   string `json:"group"`
	Check   string `json:"check"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

// Manifest is manifest.json of a bundle. Trebi recomputes it from the files.
type Manifest struct {
	Format        string              `json:"format"`
	Name          string              `json:"name"`
	Title         string              `json:"title"`
	Description   string              `json:"description"`
	Version       string              `json:"version"`
	Icon          string              `json:"icon,omitempty"`
	Tags          []string            `json:"tags"`
	Publisher     string              `json:"publisher,omitempty"`
	Trust         Trust               `json:"trust,omitempty"`
	Inputs        []ManifestInput     `json:"inputs"`
	Jobs          []ManifestJob       `json:"jobs"`
	Connectors    []ManifestConnector `json:"connectors"`
	Skills        []string            `json:"skills"`
	Tools         []string            `json:"tools,omitempty"`
	ReportLayouts []string            `json:"report_layouts"`
	MemorySeed    bool                `json:"memory_seed"`
}

// ManifestInput is one input of the template.
type ManifestInput struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// ManifestJob is one job of the template.
type ManifestJob struct {
	Name              string            `json:"name"`
	Title             string            `json:"title"`
	Description       string            `json:"description"`
	SuggestedTriggers []ManifestTrigger `json:"suggested_triggers"`
}

// ManifestTrigger is a suggested schedule.
type ManifestTrigger struct {
	Cron     string `json:"cron,omitempty"`
	Every    string `json:"every,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// ManifestConnector is a connector that the template names. Name is the name
// in the template text. Type is the connector catalog type.
type ManifestConnector struct {
	Name string       `json:"name"`
	Type string       `json:"type"`
	Send job.SendMode `json:"send,omitempty"`
}

// PublishFile is trebi-template.yaml. The daemon reads version and
// publisher. featured is for the catalog.
type PublishFile struct {
	Version   string `yaml:"version"`
	Publisher string `yaml:"publisher"`
	Featured  bool   `yaml:"featured"`
}

//go:embed trebi-template.schema.json
var schemaJSON []byte

var semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// BundleError is the first fault that makes a file no valid bundle.
type BundleError struct{ Check, Message string }

func (e *BundleError) Error() string { return e.Message }

// Result is the row of a check for this error.
func (e *BundleError) Result() CheckResult {
	group := "bundle"
	if strings.HasPrefix(e.Check, "manifest") {
		group = "manifest"
	}
	return CheckResult{Group: group, Check: e.Check, Status: ResultFail, Message: e.Message}
}

// JSON writes manifest.json: two-space indent, schema order, no HTML escape.
func (m Manifest) JSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m.normalized()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Manifest computes the manifest of a loaded template. types maps a connector
// name of the template to its type. A name that is not in it is its own type,
// so email gives {name: email, type: email}.
func (t *Template) Manifest(version string, types map[string]string) Manifest {
	m := Manifest{
		Format: BundleFormat, Name: t.Name, Title: t.Title, Description: t.Description, Version: version,
		Icon: t.Icon, Tags: slices.Clone(t.Tags), Inputs: []ManifestInput{}, Jobs: []ManifestJob{},
		Skills: slices.Clone(t.Skills), Tools: slices.Clone(t.Tools), ReportLayouts: []string{}, MemorySeed: t.MemorySeed != nil,
	}
	if t.Publish != nil {
		m.Publisher = t.Publish.Publisher
	}
	for _, in := range t.Inputs {
		m.Inputs = append(m.Inputs, ManifestInput{Key: in.Key, Label: in.Label, Type: in.Type, Required: in.Required})
	}
	for _, j := range t.Jobs {
		mj := ManifestJob{Name: j.Name, Title: j.Title, Description: j.Description, SuggestedTriggers: []ManifestTrigger{}}
		for _, tr := range j.SuggestedTriggers {
			mj.SuggestedTriggers = append(mj.SuggestedTriggers, ManifestTrigger{Cron: tr.Cron, Every: tr.Every, Timezone: tr.Timezone})
		}
		m.Jobs = append(m.Jobs, mj)
		if j.Report != "" {
			m.ReportLayouts = append(m.ReportLayouts, j.Name)
		}
	}
	m.Connectors = t.connectors(types)
	return m.normalized()
}

// CompareManifest compares a manifest with the manifest that the files give.
// Each difference is one fail row. trust and publisher do not count.
func CompareManifest(m Manifest, t *Template, types map[string]string) []CheckResult {
	got, want := m.normalized(), t.Manifest(m.Version, types)
	var out []CheckResult
	for _, f := range []struct {
		field     string
		got, want any
	}{
		{"name", got.Name, want.Name}, {"title", got.Title, want.Title}, {"inputs", got.Inputs, want.Inputs},
		{"jobs", got.Jobs, want.Jobs}, {"connectors", got.Connectors, want.Connectors}, {"skills", got.Skills, want.Skills},
		{"tools", got.Tools, want.Tools},
		{"report_layouts", got.ReportLayouts, want.ReportLayouts}, {"memory_seed", got.MemorySeed, want.MemorySeed},
	} {
		if !reflect.DeepEqual(f.got, f.want) {
			out = append(out, CheckResult{
				Group: "manifest", Check: checkMismatch, Status: ResultFail, Field: f.field,
				Message: fmt.Sprintf("manifest.json lists other %s than the files hold", strings.ReplaceAll(f.field, "_", " ")),
			})
		}
	}
	return out
}

// Lint loads a template folder and gives one row for each issue, or one pass
// row. It writes nothing and uses no store.
func Lint(fsys fs.FS, name string) (*Template, []CheckResult) {
	t, err := LoadFS(fsys, name)
	issues := t.Issues
	var inv *InvalidError
	if errors.As(err, &inv) {
		issues = inv.Issues
	}
	var out []CheckResult
	failed := false
	for _, is := range issues {
		status := ResultWarn
		if is.Severity == job.SeverityError {
			status, failed = ResultFail, true
		}
		out = append(out, CheckResult{Group: "template", Check: is.Code, Status: status, Message: is.Message, Field: is.Path})
	}
	if !failed {
		out = append(out, CheckResult{Group: "template", Check: "template", Status: ResultPass, Message: "the template files are valid"})
	}
	if data, err := fs.ReadFile(fsys, FileToolbed); err == nil {
		row := lintToolbed(data)
		out = append(out, row)
	}
	return t, out
}

// lintToolbed checks that a tool set can travel in a template: it must parse
// as a toolbed config, and it must not name a local or own skill or an
// absolute include or state path.
func lintToolbed(data []byte) CheckResult {
	fail := func(msg string) CheckResult {
		return CheckResult{Group: "toolbed", Check: "toolbed", Status: ResultFail, Message: msg}
	}
	f, err := os.CreateTemp("", "trebi-toolbed-*.yaml")
	if err != nil {
		return fail("read toolbed.yaml: " + err.Error())
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fail("read toolbed.yaml: " + err.Error())
	}
	if err := f.Close(); err != nil {
		return fail("read toolbed.yaml: " + err.Error())
	}
	cfg, err := atb.LoadConfig(name)
	if err != nil {
		return fail("toolbed.yaml: " + strings.TrimPrefix(err.Error(), "toolbed: "))
	}
	var issues []string
	for _, tool := range slices.Sorted(maps.Keys(cfg.Tools)) {
		spec := cfg.Tools[tool]
		if spec.Skills == nil {
			continue
		}
		switch spec.Skills.Kind() {
		case atb.SkillOwn, atb.SkillLocal:
			issues = append(issues, fmt.Sprintf("%s: the %s skill cannot travel; use a github:, set:, or command source", tool, spec.Skills.Kind()))
		}
	}
	for _, f := range atb.LintPortable(cfg) {
		issues = append(issues, fmt.Sprintf("%s: %s", f.Subject, f.Text))
	}
	if len(issues) > 0 {
		return fail("toolbed.yaml: " + strings.Join(issues, "; "))
	}
	return CheckResult{Group: "toolbed", Check: "toolbed", Status: ResultPass, Message: "the tool set can travel"}
}

// layout says which files a bundle may hold.
type layout struct{ reports map[string]string } // job name -> report folder

var reportFiles = []string{fileReport, "report.md.tmpl", "schema.json", "example.json"} //nolint:gochecknoglobals // static list

type packFile struct {
	rel  string
	exec bool
}

// Pack writes the bundle of a template folder: a gzip tar with manifest.json
// first, then template/<path> in sorted order. It returns sha256:<hex> of the
// bytes that it writes.
func Pack(w io.Writer, tree fs.FS, m Manifest) (string, error) {
	files, err := layoutFiles(tree)
	if err != nil {
		return "", err
	}
	head, err := m.JSON()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(w, h))
	tw := tar.NewWriter(gz)
	put := func(name string, mode int64, data []byte) error {
		typ := byte(tar.TypeReg)
		if strings.HasSuffix(name, "/") {
			typ = tar.TypeDir
		}
		hdr := &tar.Header{Typeflag: typ, Name: name, Mode: mode, Size: int64(len(data)), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := put(manifestFile, 0o644, head); err != nil {
		return "", err
	}
	exec := map[string]bool{}
	names := map[string]bool{}
	for _, f := range files {
		exec[f.rel] = f.exec
		names[f.rel] = true
		for dir := path.Dir(f.rel); dir != "."; dir = path.Dir(dir) {
			names[dir+"/"] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		data, mode, err := packEntry(tree, name, exec[name])
		if err != nil {
			return "", err
		}
		if err := put(bundleDir+"/"+name, mode, data); err != nil {
			return "", err
		}
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// Bundle is a bundle that ReadBundle accepted. Tree is the template folder
// in memory. Digest and Size are of the packed file.
type Bundle struct {
	Manifest Manifest
	Tree     fs.FS
	Digest   string
	Size     int64
}

// capReader fails with errTooLarge when more than left bytes come out.
type capReader struct {
	r    io.Reader
	left int64
}

var errTooLarge = errors.New("bundle too large")

func (c *capReader) Read(p []byte) (int, error) {
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

// ReadBundle reads and checks a bundle. It runs nothing and writes nothing.
// The error is a *BundleError for a bundle that is not valid.
func ReadBundle(r io.Reader) (*Bundle, error) {
	lim := BundleLimits
	raw, err := io.ReadAll(io.LimitReader(r, lim.Archive+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > lim.Archive {
		return nil, bundleErr(checkTooLarge, "the file is larger than %d MiB", lim.Archive>>20)
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, bundleErr(checkArchive, "the file is not a gzip archive")
	}
	defer gz.Close()
	capped := &capReader{r: gz, left: lim.Size + int64(lim.Entries)*tarOverhead + maxManifestBytes}
	br := &bundleReader{tr: tar.NewReader(capped), lim: lim, tree: fstest.MapFS{}, seen: map[string]bool{}}
	m, err := br.manifest()
	if err != nil {
		return nil, err
	}
	if err := br.entries(); err != nil {
		return nil, err
	}
	if _, err := io.Copy(io.Discard, capped); err != nil {
		return nil, tarErr(err)
	}
	sum := sha256.Sum256(raw)
	return &Bundle{Manifest: m, Tree: br.tree, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(raw))}, nil
}

type bundleReader struct {
	tr    *tar.Reader
	lim   githublink.Limits
	tree  fstest.MapFS
	seen  map[string]bool // every entry name; true for a file
	total int64
	count int
}

var manifestSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) { //nolint:gochecknoglobals // immutable compiled form of the embedded schema
	var s jsonschema.Schema
	if err := json.Unmarshal(schemaJSON, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
})

func bundleErr(check, format string, args ...any) *BundleError {
	return &BundleError{Check: check, Message: fmt.Sprintf(format, args...)}
}

// normalized gives the manifest with no nil list, so that it writes `[]`.
func (m Manifest) normalized() Manifest {
	m.Tags = nonNil(m.Tags)
	m.Inputs = nonNil(m.Inputs)
	m.Jobs = slices.Clone(nonNil(m.Jobs))
	for i := range m.Jobs {
		m.Jobs[i].SuggestedTriggers = nonNil(m.Jobs[i].SuggestedTriggers)
	}
	m.Connectors = nonNil(m.Connectors)
	m.Skills = nonNil(m.Skills)
	if len(m.Tools) == 0 {
		m.Tools = nil
	}
	m.ReportLayouts = nonNil(m.ReportLayouts)
	return m
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// connectors lists the connectors of the template defaults and jobs, by name.
func (t *Template) connectors(types map[string]string) []ManifestConnector {
	found := map[string]ManifestConnector{}
	add := func(d job.LinkDefaults) {
		for _, name := range d.Connectors {
			c, ok := found[name]
			if !ok {
				typ := types[name]
				if typ == "" {
					typ = name
				}
				c = ManifestConnector{Name: name, Type: typ}
			}
			if c.Send == "" {
				c.Send = d.Send[name]
			}
			found[name] = c
		}
	}
	add(job.KitLinkDefaults(t.Defaults.Harness, t.Defaults.Kit))
	for _, j := range t.Jobs {
		if d, err := job.JobLinkDefaults(j.Harness, j.Connectors, nil); err == nil {
			add(d)
		}
	}
	out := make([]ManifestConnector, 0, len(found))
	for _, c := range found {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b ManifestConnector) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func layoutOf(fsys fs.FS) layout {
	l := layout{reports: map[string]string{}}
	entries, _ := fs.ReadDir(fsys, DirJobs)
	for _, e := range entries {
		if e.IsDir() {
			l.reports[e.Name()] = reportFolder(fsys, e.Name())
		}
	}
	return l
}

// reportFolder is the folder that the JOB.md report key names, or report.
func reportFolder(fsys fs.FS, jobName string) string {
	data, err := fs.ReadFile(fsys, path.Join(DirJobs, jobName, FileJob))
	if err != nil {
		return ""
	}
	node, _, err := parseFrontmatter(data)
	if err != nil {
		return ""
	}
	n := mapGet(node, "report")
	if n == nil || n.Kind != yaml.ScalarNode || n.Value == "" {
		return dirReport
	}
	clean := path.Clean(n.Value)
	if clean == "." || !fs.ValidPath(clean) {
		return ""
	}
	return clean
}

func (l layout) allows(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if strings.HasPrefix(p, ".") {
			return false
		}
	}
	switch parts[0] {
	case FileTemplate, FileMemory, FileToolbed:
		return len(parts) == 1
	case DirSkills:
		return len(parts) >= 3
	case DirJobs:
		if len(parts) < 3 {
			return false
		}
		if len(parts) == 3 && parts[2] == FileJob {
			return true
		}
		rep := l.reports[parts[1]]
		dir, file := path.Split(strings.Join(parts[2:], "/"))
		return rep != "" && dir == rep+"/" && slices.Contains(reportFiles, file)
	}
	return false
}

// layoutFiles lists the regular files of the tree that a bundle holds, sorted.
func layoutFiles(tree fs.FS) ([]packFile, error) {
	l := layoutOf(tree)
	var out []packFile
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != "." && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !l.allows(p) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, packFile{rel: p, exec: info.Mode()&0o111 != 0})
		return nil
	})
	slices.SortFunc(out, func(a, b packFile) int { return strings.Compare(a.rel, b.rel) })
	return out, err
}

// ownerless removes the id and from keys of TEMPLATE.md. It leaves the file
// as it is when it has neither.
func ownerless(data []byte) ([]byte, error) {
	node, _, err := parseFrontmatter(data)
	if err != nil {
		return nil, err
	}
	if mapGet(node, "id") == nil && mapGet(node, "from") == nil {
		return data, nil
	}
	return setFrontmatter(data, map[string]any{"id": nil, "from": nil}, nil, false)
}

func tarErr(err error) error {
	if errors.Is(err, errTooLarge) {
		return bundleErr(checkTooLarge, "the unpacked bundle is too large")
	}
	return bundleErr(checkArchive, "the archive is damaged: %v", err)
}

// next reads one header. done is true at the end of the archive.
func (b *bundleReader) next() (hdr *tar.Header, done bool, err error) {
	hdr, err = b.tr.Next()
	if errors.Is(err, tar.ErrInsecurePath) && hdr != nil {
		err = nil // the path check names it
	}
	if errors.Is(err, io.EOF) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, tarErr(err)
	}
	if b.count++; b.count > b.lim.Entries {
		return nil, false, bundleErr(checkTooLarge, "the bundle has more than %d entries", b.lim.Entries)
	}
	return hdr, false, nil
}

func (b *bundleReader) manifest() (Manifest, error) {
	hdr, done, err := b.next()
	if err != nil {
		return Manifest{}, err
	}
	if done || hdr.Name != manifestFile || hdr.Typeflag != tar.TypeReg {
		return Manifest{}, bundleErr(checkManifestFirst, "manifest.json must be the first entry of the file")
	}
	if hdr.Size > maxManifestBytes {
		return Manifest{}, bundleErr(checkManifestShape, "manifest.json is larger than %d MiB", maxManifestBytes>>20)
	}
	data, err := io.ReadAll(b.tr)
	if err != nil {
		return Manifest{}, tarErr(err)
	}
	return decodeManifest(data)
}

// decodeManifest checks manifest.json against the schema and reads it.
func decodeManifest(data []byte) (Manifest, error) {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return Manifest{}, bundleErr(checkManifestShape, "manifest.json is not a JSON object: %v", err)
	}
	if f, _ := doc["format"].(string); f != BundleFormat {
		return Manifest{}, bundleErr(checkManifestForm, "format must be %q", BundleFormat)
	}
	res, err := manifestSchema()
	if err != nil {
		return Manifest{}, err
	}
	if err := res.Validate(doc); err != nil {
		return Manifest{}, bundleErr(checkManifestShape, "manifest.json: %v", err)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, bundleErr(checkManifestShape, "manifest.json: %v", err)
	}
	return m, nil
}

// entries reads each entry after the manifest and checks the layout.
func (b *bundleReader) entries() error {
	for {
		hdr, done, err := b.next()
		if err != nil {
			return err
		}
		if done {
			break
		}
		if err := b.entry(hdr); err != nil {
			return err
		}
	}
	l := layoutOf(b.tree)
	for _, p := range slices.Sorted(maps.Keys(b.tree)) {
		if !l.allows(p) {
			return bundleErr(checkLayout, "%s is not part of a template bundle", p)
		}
	}
	return nil
}

func (b *bundleReader) entry(hdr *tar.Header) error {
	isDir := hdr.Typeflag == tar.TypeDir
	if !isDir && hdr.Typeflag != tar.TypeReg {
		return bundleErr(checkEntryType, "%s: a bundle holds only files and folders", hdr.Name)
	}
	name := strings.TrimSuffix(hdr.Name, "/")
	if name == bundleDir && isDir {
		return nil
	}
	rel, ok := strings.CutPrefix(name, bundleDir+"/")
	if !ok || !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\\x00") || strings.HasSuffix(hdr.Name, "/") != isDir {
		return bundleErr(checkPath, "%s: not a path inside template/", hdr.Name)
	}
	if _, dup := b.seen[rel]; dup {
		return bundleErr(checkDuplicate, "%s is in the file two times", rel)
	}
	b.seen[rel] = !isDir
	if isDir {
		return nil
	}
	if err := b.clash(rel); err != nil {
		return err
	}
	if hdr.Size > b.lim.Size-b.total {
		return bundleErr(checkTooLarge, "the unpacked bundle is larger than %d MiB", b.lim.Size>>20)
	}
	data, err := io.ReadAll(b.tr)
	if err != nil {
		return tarErr(err)
	}
	b.total += int64(len(data))
	mode := fs.FileMode(0o644)
	if hdr.Mode&0o111 != 0 {
		mode = 0o755
	}
	b.tree[rel] = &fstest.MapFile{Data: data, Mode: mode}
	return nil
}

// packEntry reads one entry of a bundle. A folder name ends with a slash.
func packEntry(tree fs.FS, name string, executable bool) ([]byte, int64, error) {
	if strings.HasSuffix(name, "/") {
		return nil, 0o755, nil
	}
	data, err := fs.ReadFile(tree, name)
	if err != nil {
		return nil, 0, err
	}
	if name == FileTemplate {
		if data, err = ownerless(data); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", name, err)
		}
	}
	if executable {
		return data, 0o755, nil
	}
	return data, 0o644, nil
}

// clash fails when a file path is also a folder of another entry.
func (b *bundleReader) clash(rel string) error {
	for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
		if b.seen[dir] {
			return bundleErr(checkDuplicate, "%s is a file and a folder", dir)
		}
	}
	for other := range b.seen {
		if strings.HasPrefix(other, rel+"/") {
			return bundleErr(checkDuplicate, "%s is a file and a folder", rel)
		}
	}
	return nil
}
