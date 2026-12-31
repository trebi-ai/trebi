package templates

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/store"
)

// ConnectionTypes lists the connections that a workspace sees: type to the
// sorted slugs. An empty workspace id means the global scope.
type ConnectionTypes interface {
	ConnectionTypes(ctx context.Context, workspaceID string) (map[string][]string, error)
}

// ConnectorCatalog lists the catalog versions of a connector type. An empty
// list means that the catalog does not know the type.
type ConnectorCatalog interface {
	Versions(ctx context.Context, name string) ([]registry.IndexVersion, error)
}

// SecretValues gives the stored secret values of this machine. Only the
// export scan reads them.
type SecretValues interface {
	Values(ctx context.Context) ([]string, error)
}

// Sources are the services that the sharing code of the templates service
// needs. A nil field turns its feature off.
type Sources struct {
	GitHub      *githublink.Client
	Connections ConnectionTypes
	Connectors  ConnectorCatalog
	Secrets     SecretValues
	Catalog     Catalog
}

// WithSources sets the sources. Call it once, before the first use.
func (s *Service) WithSources(c Sources) *Service {
	s.src = c
	return s
}

// Errors of the check and the import.
var (
	ErrCheckExpired = errors.New("the check expired")
	ErrBadRequest   = errors.New("bad template source request")
	ErrBadScope     = errors.New("bad install scope")
	ErrTooLarge     = errors.New("template too large")
	ErrNotInstalled = errors.New("template is not installed")
	ErrNoUpdate     = errors.New("no update for the template")
)

// CheckFailedError is the error of an import of a check that cannot import.
type CheckFailedError struct{ Results []CheckResult }

func (e *CheckFailedError) Error() string {
	for _, r := range e.Results {
		if r.Status == ResultFail {
			return "the template cannot be imported: " + r.Message
		}
	}
	return "the template cannot be imported"
}

// ConflictError is the error of an import whose name is taken at the level.
type ConflictError struct{ Conflict Conflict }

func (e *ConflictError) Error() string {
	return fmt.Sprintf("a template with this name exists (%s, %s)", e.Conflict.Scope, e.Conflict.Source)
}

func (e *ConflictError) Is(target error) bool { return target == ErrExists }

// InstallKind says how an installed template came in.
type InstallKind string

// Install kinds.
const (
	InstallFile    InstallKind = "file"
	InstallLink    InstallKind = "link"
	InstallCatalog InstallKind = "catalog"
)

// PendingUpdate is a newer version that a check found. Nothing applies it
// before the user approves.
type PendingUpdate struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	CheckedAt string `json:"checked_at"`
}

// Install is one installed template: a read-only package that is pinned to
// one version. WorkspaceID is empty for an install for all workspaces. Times
// are RFC 3339 text.
type Install struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	WorkspaceID string             `json:"workspace_id"`
	Package     string             `json:"-"` // <name>/<folder> under the packages folder
	Version     string             `json:"version"`
	Kind        InstallKind        `json:"kind"`
	Link        *githublink.Source `json:"link,omitempty"`
	Catalog     string             `json:"catalog,omitempty"`
	FileName    string             `json:"file_name,omitempty"`
	Publisher   string             `json:"publisher"`
	Digest      string             `json:"digest"`
	ContentHash string             `json:"-"`
	Trust       Trust              `json:"trust"`
	InstalledAt string             `json:"installed_at"`
	CheckedAt   string             `json:"checked_at,omitempty"`
	CheckError  string             `json:"check_error,omitempty"`
	Update      *PendingUpdate     `json:"update,omitempty"`
}

// Scope is the level of the install: workspace or global.
func (i Install) Scope() Source {
	if i.WorkspaceID != "" {
		return SourceWorkspace
	}
	return SourceGlobal
}

// MarshalJSON adds the scope to the wire form.
func (i Install) MarshalJSON() ([]byte, error) {
	type plain Install
	return json.Marshal(struct {
		plain
		Scope Source `json:"scope"`
	}{plain(i), i.Scope()})
}

// dir is the package folder: manifest.json and template/.
func (i Install) dir() string {
	return filepath.Join(home.TemplatePackagesDir(), filepath.FromSlash(i.Package))
}

// templateDir is the template folder of the package.
func (i Install) templateDir() string { return filepath.Join(i.dir(), bundleDir) }

func installOf(r store.TemplateInstallRow) Install {
	in := Install{
		ID: r.ID, Name: r.Name, WorkspaceID: r.WorkspaceID, Package: r.Package, Version: r.Version, Kind: InstallKind(r.Kind),
		Catalog: r.Catalog, FileName: r.FileName, Publisher: r.Publisher, Digest: r.Digest, ContentHash: r.ContentHash,
		Trust: Trust(r.Trust), InstalledAt: r.InstalledAt, CheckedAt: r.CheckedAt, CheckError: r.CheckError,
	}
	if r.LinkJSON != "" {
		var l githublink.Source
		if json.Unmarshal([]byte(r.LinkJSON), &l) == nil {
			in.Link = &l
		}
	}
	if r.UpdateVersion != "" || r.UpdateCommit != "" {
		in.Update = &PendingUpdate{Version: r.UpdateVersion, Commit: r.UpdateCommit, CheckedAt: r.CheckedAt}
	}
	return in
}

// installedOrigin serves the installed templates of one level.
type installedOrigin struct {
	st    *store.Store
	level Source // workspace or global
	gc    func(context.Context) ([]string, error)
}

func (o *installedOrigin) Kind() Source   { return SourceInstalled }
func (o *installedOrigin) ReadOnly() bool { return true }

func (o *installedOrigin) Names(ctx context.Context, ws string) ([]string, error) {
	scope, ok := o.scope(ws)
	if !ok {
		return nil, nil
	}
	rows, err := o.st.TemplateInstalls(ctx, scope)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.Name)
	}
	return names, nil
}

// Open returns the template folder of the package, also when the folder is
// gone: the loader then reports a missing TEMPLATE.md, and the doctor reports
// the package.
func (o *installedOrigin) Open(ctx context.Context, ws, name string) (fs.FS, string, error) {
	row, err := o.row(ctx, ws, name)
	if err != nil {
		return nil, "", err
	}
	dir := installOf(*row).templateDir()
	return os.DirFS(dir), dir, nil
}

// Remove deletes the install row and the package folders that nothing names.
// It emits no event: Delete does.
func (o *installedOrigin) Remove(ctx context.Context, ws, name string) error {
	row, err := o.row(ctx, ws, name)
	if err != nil {
		return err
	}
	err = o.st.WithTx(ctx, func(tx *sql.Tx) error { return store.DeleteTemplateInstall(ctx, tx, row.ID) })
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := o.gc(ctx); err != nil {
		slog.Warn("template.gc", "source", "templates", "err", err)
	}
	return nil
}

// checkTTL is how long a check and its staging folder stay valid.
const checkTTL = time.Hour

// Groups of a CheckResult.
const (
	groupSource     = "source"
	groupBundle     = "bundle"
	groupManifest   = "manifest"
	groupTemplate   = "template"
	groupConnectors = "connectors"
	groupSkills     = "skills"
	groupCatalog    = "catalog"
)

// Values of Check.Updates.
const (
	UpdatesNone    = "none"
	UpdatesApprove = "approve"
)

// maxFound caps Check.Found.
const maxFound = 50

// CheckRequest says what to check. One of URL, Path, Data and Catalog is
// set. Path is a file in the workspace WorkspaceID. FileName is the name of
// Data. Catalog is the name of a catalog template, and Version is its version
// (empty is the latest). The workspace also sets the scope of the connections
// that the check counts.
type CheckRequest struct {
	URL, Path, WorkspaceID, FileName string
	Data                             []byte
	Catalog, Version                 string
}

// CatalogRef names the catalog template of a check.
type CatalogRef struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// FileInfo describes the file of a check.
type FileInfo struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// Need is a connector that the template names.
type Need struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Title     string   `json:"title"`
	Installed bool     `json:"installed"`
	Slugs     []string `json:"slugs"`
	InCatalog bool     `json:"in_catalog"`
}

// Conflict is a template that holds the name at one level.
type Conflict struct {
	Scope       Source `json:"scope"`
	WorkspaceID string `json:"workspace_id"`
	Source      Source `json:"source"`
}

// Check is the report of one source before an import. Template is the staged
// template: it has no id and it has the source installed.
type Check struct {
	ID        string             `json:"id"`
	Kind      InstallKind        `json:"kind"`
	URL       string             `json:"url,omitempty"`
	Link      *githublink.Source `json:"link,omitempty"`
	File      *FileInfo          `json:"file,omitempty"`
	Catalog   *CatalogRef        `json:"catalog,omitempty"`
	InstallID string             `json:"-"`
	Manifest  *Manifest          `json:"manifest"`
	Template  *Template          `json:"template"`
	Trust     Trust              `json:"trust"`
	Updates   string             `json:"updates"`
	Needs     []Need             `json:"needs"`
	Conflicts []Conflict         `json:"conflicts"`
	Results   []CheckResult      `json:"results"`
	Found     []string           `json:"found"`
	CanImport bool               `json:"can_import"`
	ExpiresAt time.Time          `json:"expires_at"`
}

// MarshalJSON sends the template as its View.
func (c Check) MarshalJSON() ([]byte, error) {
	type plain Check
	out := struct {
		plain
		Template *View `json:"template"`
	}{plain: plain(c)}
	if c.Template != nil {
		v := c.Template.View()
		out.Template = &v
	}
	return json.Marshal(out)
}

// staged is one check with its staging folder.
type staged struct {
	check       Check
	dir         string // empty when the check cannot import
	folder      string // package folder name
	digest      string
	contentHash string
}

// CheckSource reads a bundle file or a GitHub link into a staging folder and
// checks it. It starts no process and writes only in the staging folder.
func (s *Service) CheckSource(ctx context.Context, r CheckRequest) (*Check, error) {
	set := 0
	for _, on := range []bool{r.URL != "", r.Path != "", r.Data != nil, r.Catalog != ""} {
		if on {
			set++
		}
	}
	if set != 1 {
		return nil, fmt.Errorf("%w: give one of url, path, a catalog name or a file", ErrBadRequest)
	}
	s.SweepStaging()
	if r.URL != "" {
		return s.checkLink(ctx, r)
	}
	if r.Catalog != "" {
		return s.stageCatalog(ctx, r.WorkspaceID, r.Catalog, r.Version, "")
	}
	if r.Path != "" {
		var err error
		if r.Data, r.FileName, err = s.workspaceFile(ctx, r.WorkspaceID, r.Path); err != nil {
			return nil, err
		}
	}
	return s.checkFile(ctx, r)
}

// workspaceFile reads a bundle file of a workspace.
func (s *Service) workspaceFile(ctx context.Context, workspaceID, rel string) ([]byte, string, error) {
	if workspaceID == "" {
		return nil, "", fmt.Errorf("%w: path needs a workspace", ErrBadRequest)
	}
	clean, err := cleanRel(rel)
	if err != nil {
		return nil, "", err
	}
	root, err := s.roots.WorkspaceRoot(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	p, err := safePath(root, clean)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%w: %q is not a file in the workspace", ErrBadPath, clean)
	}
	if info.Size() > BundleLimits.Archive {
		return nil, "", fmt.Errorf("%w: the file is larger than %d MiB", ErrTooLarge, BundleLimits.Archive>>20)
	}
	data, err := os.ReadFile(p)
	return data, filepath.Base(p), err
}

func (s *Service) checkFile(ctx context.Context, r CheckRequest) (*Check, error) {
	return s.stageBundle(ctx, r.WorkspaceID, r.Data, r.FileName, nil, "")
}

// stageCatalog checks the bundle of a catalog template. installID is set for
// the check of an update.
func (s *Service) stageCatalog(ctx context.Context, workspaceID, name, version, installID string) (*Check, error) {
	pick, err := s.pickCatalog(ctx, name, version)
	if err != nil {
		return nil, err
	}
	return s.stageBundle(ctx, workspaceID, pick.data, "", pick, installID)
}

// stageBundle reads a bundle into a staging folder and checks it. pick is set
// for a bundle of the catalog.
func (s *Service) stageBundle(ctx context.Context, workspaceID string, data []byte, fileName string, pick *catalogPick, installID string) (*Check, error) {
	b, err := ReadBundle(bytes.NewReader(data))
	var be *BundleError
	switch {
	case errors.As(err, &be) && be.Check == checkTooLarge:
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, be.Message)
	case err != nil:
		return nil, err
	}
	st, err := s.newStaged()
	if err != nil {
		return nil, err
	}
	st.check.InstallID = installID
	st.check.Kind, st.digest = InstallFile, b.Digest
	st.check.File = &FileInfo{Name: fileName, Size: b.Size, Digest: b.Digest}
	st.check.Updates = UpdatesNone
	st.folder = b.Manifest.Version + "+f" + shortDigest(b.Digest)
	if pick != nil {
		st.check.Kind, st.check.File, st.check.Updates = InstallCatalog, nil, UpdatesApprove
		st.check.Catalog = &CatalogRef{Name: pick.entry.Name, Version: pick.version.Version}
		st.check.Trust = pick.trust()
		st.folder = pick.version.Version
	}
	files, err := layoutFiles(b.Tree)
	if err == nil {
		err = writeLayout(b.Tree, files, filepath.Join(st.dir, bundleDir))
	}
	if err != nil {
		_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
		return nil, err
	}
	st.check.Results = []CheckResult{{Group: groupBundle, Check: "archive", Status: ResultPass, Message: "The file is a valid template bundle."}}
	if pick != nil {
		st.check.Results = append(st.check.Results, pick.rows(b.Manifest)...)
	}
	return s.inspect(ctx, st, workspaceID, b.Manifest.Name, &b.Manifest, nil)
}

func (s *Service) checkLink(ctx context.Context, r CheckRequest) (*Check, error) {
	if s.src.GitHub == nil {
		return nil, &githublink.Error{Kind: githublink.ErrUnavailable, Message: "Trebi cannot read links: the link client is not set up."}
	}
	src, refPath, err := githublink.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	if src, err = s.src.GitHub.Resolve(ctx, src, refPath); err != nil {
		return nil, err
	}
	return s.stageLink(ctx, r.WorkspaceID, src, linkName(src), "")
}

// stageLink fetches the folder of a resolved link into a staging folder and
// checks it as the template name. installID is set for the check of an update.
func (s *Service) stageLink(ctx context.Context, workspaceID string, src githublink.Source, name, installID string) (*Check, error) {
	if s.src.GitHub == nil {
		return nil, &githublink.Error{Kind: githublink.ErrUnavailable, Message: "Trebi cannot read links: the link client is not set up."}
	}
	st, err := s.newStaged()
	if err != nil {
		return nil, err
	}
	st.check.InstallID = installID
	srcDir := filepath.Join(st.dir, "src")
	if st.digest, err = s.src.GitHub.Fetch(ctx, src, srcDir, linkLimits()); err != nil {
		_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
		return nil, err
	}
	chk := &st.check
	chk.Kind, chk.Link, chk.URL = InstallLink, &src, src.URL()
	chk.Updates = UpdatesApprove
	if src.Pinned() {
		chk.Updates = UpdatesNone
	}
	tree := os.DirFS(srcDir)
	if _, err := fs.Stat(tree, FileTemplate); err != nil {
		chk.Found = findTemplates(tree)
		chk.Results = []CheckResult{{Group: groupSource, Check: "template", Status: ResultFail, Message: "No template found in this folder."}}
		return s.keep(st, ""), nil
	}
	pf, rows := readPublish(tree)
	chk.Results = rows
	version := "0.0.0"
	if pf != nil && pf.Version != "" {
		version = pf.Version
	}
	files, err := layoutFiles(tree)
	if err == nil {
		err = writeLayout(tree, files, filepath.Join(st.dir, bundleDir))
	}
	if err != nil {
		_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
		return nil, err
	}
	_ = os.RemoveAll(srcDir) // best effort; the package keeps only the layout
	st.folder = version + "+g" + src.Commit[:12]
	return s.inspect(ctx, st, workspaceID, name, nil, &PublishFile{Version: version, Publisher: publisherOf(pf)})
}

func publisherOf(pf *PublishFile) string {
	if pf == nil {
		return ""
	}
	return pf.Publisher
}

// linkLimits bounds a link fetch. The archive limit covers the whole
// repository download; the other limits cover the template folder.
func linkLimits() githublink.Limits {
	l := githublink.DefaultLimits()
	l.Size, l.Entries = BundleLimits.Size, BundleLimits.Entries
	return l
}

// shortDigest is the first 12 hex digits of a sha256:<hex> digest.
func shortDigest(d string) string {
	h := strings.TrimPrefix(d, "sha256:")
	if len(h) > 12 {
		h = h[:12]
	}
	return h
}

// linkName is the template name that a link gets: its last folder, in the
// form of a template name.
func linkName(src githublink.Source) string {
	base := path.Base(src.Path)
	if src.Path == "" {
		base = path.Base(src.Repo)
	}
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > 64 {
		name = strings.Trim(name[:64], "-")
	}
	if ValidName(name) != nil {
		return "template"
	}
	return name
}

// findTemplates lists the folders below tree that hold a TEMPLATE.md.
func findTemplates(tree fs.FS) []string {
	out := []string{}
	_ = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case d.IsDir() && p != "." && strings.HasPrefix(d.Name(), "."):
			return fs.SkipDir
		case d.IsDir() && strings.Count(p, "/") >= 3:
			return fs.SkipDir
		case !d.IsDir() && d.Name() == FileTemplate && p != FileTemplate && len(out) < maxFound:
			out = append(out, path.Dir(p))
		}
		return nil
	})
	slices.Sort(out)
	return out
}

// readPublish reads the optional publish file of a template folder. A bad
// file gives a fail row.
func readPublish(tree fs.FS) (*PublishFile, []CheckResult) {
	l := &loader{}
	t := &Template{}
	l.publish(t, tree)
	var rows []CheckResult
	for _, is := range l.issues {
		rows = append(rows, CheckResult{Group: groupSource, Check: PublishFileName, Status: ResultFail, Message: is.Message, Field: is.Path})
	}
	return t.Publish, rows
}

// newStaged makes the staging folder of a new check.
func (s *Service) newStaged() (*staged, error) {
	id := "chk_" + strings.ToLower(ulid.Make().String())
	dir := home.TemplateStagingDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	st := &staged{dir: dir}
	st.check = Check{
		ID: id, Needs: []Need{}, Conflicts: []Conflict{}, Results: []CheckResult{}, Found: []string{},
		Trust: TrustCommunity, ExpiresAt: s.now().Add(checkTTL).UTC(),
	}
	return st, nil
}

// keep stores a check. A check that cannot import keeps no folder.
func (s *Service) keep(st *staged, contentHash string) *Check {
	st.contentHash = contentHash
	if !st.check.CanImport {
		_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
		st.dir = ""
	}
	s.chkMu.Lock()
	s.checks[st.check.ID] = st
	s.chkMu.Unlock()
	c := st.check
	return &c
}

// writeLayout writes the files of a bundle layout into dir. TEMPLATE.md loses
// its id and from keys.
func writeLayout(tree fs.FS, files []packFile, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		data, mode, err := packEntry(tree, f.rel, f.exec)
		if err != nil {
			return err
		}
		dest := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, fs.FileMode(mode)); err != nil {
			return err
		}
	}
	return nil
}

// inspect loads the staged template, fills the rows of the check, writes
// manifest.json, and stores the check. declared is the manifest of a file.
// publish gives the version and publisher of a link.
func (s *Service) inspect(ctx context.Context, st *staged, workspaceID, name string, declared *Manifest, publish *PublishFile) (*Check, error) {
	chk := &st.check
	tree := os.DirFS(filepath.Join(st.dir, bundleDir))
	t, rows := Lint(tree, name)
	trust := TrustCommunity
	if chk.Kind == InstallCatalog {
		trust = chk.Trust
	}
	t.ID, t.Source, t.ReadOnly, t.Trust = "", SourceInstalled, true, trust
	t.Dir = filepath.Join(st.dir, bundleDir)
	version, publisher := "", ""
	var types map[string]string
	switch {
	case declared != nil:
		version, publisher = declared.Version, declared.Publisher
		types = map[string]string{}
		for _, c := range declared.Connectors {
			types[c.Name] = c.Type
		}
		if !semverRe.MatchString(version) {
			chk.Results = append(chk.Results, CheckResult{Group: groupManifest, Check: "version", Status: ResultFail, Field: "version", Message: "version is not a semantic version such as 1.2.0"})
		}
		if cmp := CompareManifest(*declared, t, types); len(cmp) > 0 {
			chk.Results = append(chk.Results, cmp...)
		} else {
			chk.Results = append(chk.Results, CheckResult{Group: groupManifest, Check: "manifest", Status: ResultPass, Message: "manifest.json matches the files."})
		}
	case publish != nil:
		version, publisher = publish.Version, publish.Publisher
	}
	m := t.Manifest(version, types)
	m.Publisher, m.Trust = publisher, trust
	chk.Manifest, chk.Template = &m, t
	chk.Results = append(chk.Results, rows...)
	chk.Results = append(chk.Results, trustRow(trust))
	needs, needRows := s.needs(ctx, workspaceID, m.Connectors)
	chk.Needs = needs
	chk.Results = append(chk.Results, needRows...)
	chk.Results = append(chk.Results, programRows(tree, t.Skills)...)
	if chk.InstallID == "" {
		chk.Conflicts = s.conflicts(ctx, t.Name, workspaceID)
	}
	chk.CanImport = !slices.ContainsFunc(chk.Results, func(r CheckResult) bool { return r.Status == ResultFail })
	if chk.CanImport {
		head, err := m.JSON()
		if err == nil {
			err = os.WriteFile(filepath.Join(st.dir, manifestFile), head, 0o644)
		}
		if err != nil {
			_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
			return nil, err
		}
	}
	return s.keep(st, t.Hash), nil
}

// trustRow is the row of the trust of a check.
func trustRow(t Trust) CheckResult {
	if t == TrustCommunity {
		return CheckResult{Group: groupSource, Check: "trust", Status: ResultWarn, Message: "Trebi did not review this template."}
	}
	return CheckResult{Group: groupSource, Check: "trust", Status: ResultPass, Message: "Trebi reviewed this template."}
}

// needs matches the connectors of the manifest with the connections of the
// workspace scope and with the connector catalog.
func (s *Service) needs(ctx context.Context, workspaceID string, conns []ManifestConnector) ([]Need, []CheckResult) {
	return s.needsOf(ctx, s.connectionTypes(ctx, workspaceID), conns)
}

// needsOf is needs with the connections of the scope given.
func (s *Service) needsOf(ctx context.Context, byType map[string][]string, conns []ManifestConnector) ([]Need, []CheckResult) {
	needs := []Need{}
	var rows []CheckResult
	for _, c := range conns {
		n := Need{Name: c.Name, Type: c.Type, Title: c.Type, Slugs: slices.Clone(byType[c.Type])}
		if n.Slugs == nil {
			n.Slugs = []string{}
		}
		n.Installed = c.Type == "email" || len(n.Slugs) > 0
		row := CheckResult{Group: groupConnectors, Check: c.Name, Status: ResultPass, Message: "The connector " + c.Type + " is installed.", Field: c.Name}
		if !n.Installed {
			if s.src.Connectors != nil {
				if vs, err := s.src.Connectors.Versions(ctx, c.Type); err == nil && len(vs) > 0 {
					n.InCatalog = true
				}
			}
			row.Status, row.Message = ResultWarn, "The connector "+c.Type+" is not in the catalog."
			if n.InCatalog {
				row.Message = "The connector " + c.Type + " is not installed. Trebi can install it."
			}
		}
		needs = append(needs, n)
		rows = append(rows, row)
	}
	return needs, rows
}

// programRows warns for each skill that holds program files.
func programRows(tree fs.FS, skills []string) []CheckResult {
	var rows []CheckResult
	for _, name := range skills {
		prog := false
		_ = fs.WalkDir(tree, path.Join(DirSkills, name), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || prog {
				return nil
			}
			if info, e := d.Info(); e == nil && isProgram(p, info.Mode()) {
				prog = true
			}
			return nil
		})
		if prog {
			rows = append(rows, CheckResult{
				Group: groupSkills, Check: "program", Status: ResultWarn, Field: name,
				Message: "The skill " + name + " has program files. Trebi runs nothing now. A run of a linked job can run them.",
			})
		}
	}
	return rows
}

func isProgram(name string, mode fs.FileMode) bool {
	if mode&0o111 != 0 {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".sh", ".bash", ".zsh", ".py", ".js", ".mjs", ".ts", ".rb", ".pl", ".php", ".go", ".rs", ".ps1", ".bat", ".cmd":
		return true
	}
	return false
}

// conflicts lists the templates that hold the name at the global level and
// at the level of the workspace, or of each workspace when none is given.
func (s *Service) conflicts(ctx context.Context, name, workspaceID string) []Conflict {
	out := []Conflict{}
	levels := []string{""}
	if workspaceID != "" {
		levels = append(levels, workspaceID)
	} else if ids, err := s.workspaceIDs(ctx); err == nil {
		levels = append(levels, ids...)
	}
	for _, ws := range levels {
		if c, taken := s.nameTaken(ctx, name, ws); taken {
			out = append(out, c)
		}
	}
	return out
}

// nameTaken finds the folder or the install that holds a name at one level.
// An empty workspace id is the global level.
func (s *Service) nameTaken(ctx context.Context, name, workspaceID string) (Conflict, bool) {
	level, own := SourceGlobal, SourceGlobal
	if workspaceID != "" {
		level, own = SourceWorkspace, SourceWorkspace
	}
	if o := s.origin(own, workspaceID); o != nil {
		if _, _, err := o.Open(ctx, workspaceID, name); err == nil {
			return Conflict{Scope: level, WorkspaceID: workspaceID, Source: own}, true
		}
	}
	if _, err := s.st.TemplateInstall(ctx, workspaceID, name); err == nil {
		return Conflict{Scope: level, WorkspaceID: workspaceID, Source: SourceInstalled}, true
	}
	return Conflict{}, false
}

// stagedCheck finds a check that has not expired.
func (s *Service) stagedCheck(id string) (*staged, error) {
	s.chkMu.Lock()
	st, ok := s.checks[id]
	s.chkMu.Unlock()
	if !ok || s.now().After(st.check.ExpiresAt) {
		return nil, ErrCheckExpired
	}
	if st.dir != "" {
		if _, err := os.Stat(st.dir); err != nil {
			return nil, ErrCheckExpired
		}
	}
	return st, nil
}

// GetCheck returns a check that has not expired.
func (s *Service) GetCheck(_ context.Context, id string) (*Check, error) {
	st, err := s.stagedCheck(id)
	if err != nil {
		return nil, err
	}
	c := st.check
	return &c, nil
}

// SweepStaging forgets the checks that expired and removes their folders,
// and each staging folder that no check holds and that is older than a check
// can be.
func (s *Service) SweepStaging() {
	now := s.now()
	var gone []string
	live := map[string]bool{}
	s.chkMu.Lock()
	for id, st := range s.checks {
		if now.After(st.check.ExpiresAt) {
			if st.dir != "" {
				gone = append(gone, st.dir)
			}
			delete(s.checks, id)
			continue
		}
		live[id] = true
	}
	s.chkMu.Unlock()
	for _, dir := range gone {
		if err := os.RemoveAll(dir); err != nil {
			s.log.Warn("template.staging", "dir", dir, "err", err)
		}
	}
	ents, err := os.ReadDir(home.TemplateStagingRoot())
	if err != nil {
		return
	}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || live[e.Name()] || now.Sub(fi.ModTime()) < checkTTL {
			continue
		}
		if err := os.RemoveAll(filepath.Join(home.TemplateStagingRoot(), e.Name())); err != nil {
			s.log.Warn("template.staging", "check", e.Name(), "err", err)
		}
	}
}

// ImportOpts is the request of Import. Scope is workspace or global. An
// empty Name takes the name of the manifest. Without CheckID, URL or Catalog
// gets a check first. An official catalog template is built in: Import
// returns ErrBuiltIn.
type ImportOpts struct {
	CheckID, URL     string
	Catalog, Version string
	Scope            Source
	WorkspaceID      string
	Name             string
}

// Import installs a checked template for one workspace or for all. It keeps
// the staged files as a package, pinned to the checked version, and stores
// the install. The loader then reads the template, and the bus tells about
// it.
func (s *Service) Import(ctx context.Context, o ImportOpts) (*Template, error) {
	ws, err := s.installLevel(ctx, o.Scope, o.WorkspaceID)
	if err != nil {
		return nil, err
	}
	st, err := s.importCheck(ctx, o)
	if err != nil {
		return nil, err
	}
	chk := &st.check
	if !chk.CanImport || st.dir == "" {
		if slices.ContainsFunc(chk.Results, func(r CheckResult) bool { return r.Check == "built_in" && r.Status == ResultFail }) {
			return nil, ErrBuiltIn
		}
		return nil, &CheckFailedError{Results: chk.Results}
	}
	name := o.Name
	if name == "" {
		name = chk.Manifest.Name
	}
	if err := ValidName(name); err != nil {
		return nil, err
	}
	if err := s.install(ctx, st, name, ws); err != nil {
		return nil, err
	}
	s.chkMu.Lock()
	delete(s.checks, chk.ID)
	s.chkMu.Unlock()
	if _, _, err := s.SyncKey(ctx, SourceInstalled, ws, name); err != nil {
		return nil, err
	}
	return s.Get(ctx, ws, SourceInstalled, name)
}

// installLevel checks the scope of an import and returns its workspace id.
func (s *Service) installLevel(ctx context.Context, scope Source, workspaceID string) (string, error) {
	switch scope {
	case SourceGlobal:
		return "", nil
	case SourceWorkspace:
		if workspaceID == "" {
			return "", fmt.Errorf("%w: scope workspace needs a workspace", ErrBadScope)
		}
		if _, err := s.roots.WorkspaceRoot(ctx, workspaceID); errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		} else if err != nil {
			return "", err
		}
		return workspaceID, nil
	}
	return "", fmt.Errorf("%w: scope must be workspace or global", ErrBadScope)
}

// importCheck finds the check of an import, or makes one for a link.
func (s *Service) importCheck(ctx context.Context, o ImportOpts) (*staged, error) {
	if o.CheckID != "" {
		return s.stagedCheck(o.CheckID)
	}
	if (o.URL == "") == (o.Catalog == "") {
		return nil, fmt.Errorf("%w: give a check id, a url or a catalog name", ErrBadRequest)
	}
	c, err := s.CheckSource(ctx, CheckRequest{URL: o.URL, Catalog: o.Catalog, Version: o.Version, WorkspaceID: o.WorkspaceID})
	if err != nil {
		return nil, err
	}
	return s.stagedCheck(c.ID)
}

// install moves the staging folder to its package folder and stores the
// install row and the bus event in one transaction.
func (s *Service) install(ctx context.Context, st *staged, name, ws string) error {
	m := st.check.Manifest
	s.pkgMu.Lock()
	defer s.pkgMu.Unlock()
	if c, taken := s.nameTaken(ctx, name, ws); taken {
		return &ConflictError{Conflict: c}
	}
	final := home.TemplatePackageDir(m.Name, st.folder)
	made, err := placePackage(st, final)
	if err != nil {
		return err
	}
	now := s.now().UTC().Format(time.RFC3339)
	row := store.TemplateInstallRow{
		ID: NewID(), Name: name, WorkspaceID: ws, Kind: string(st.check.Kind), Package: m.Name + "/" + st.folder, Version: m.Version,
		FileName: fileNameOf(st.check), Publisher: m.Publisher, Trust: string(st.check.Trust), Digest: st.digest, ContentHash: st.contentHash,
		InstalledAt: now, UpdatedAt: now,
	}
	if st.check.Link != nil {
		b, _ := json.Marshal(st.check.Link)
		row.LinkJSON = string(b)
	}
	if st.check.Catalog != nil {
		row.Catalog = st.check.Catalog.Name
	}
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if err := store.InsertTemplateInstall(ctx, tx, row); err != nil {
			return err
		}
		_, err := store.AppendInTx(tx, store.BusEvent{
			Topic: "template.installed", Entity: "template", EntityID: row.ID, Action: "installed",
			Attrs: map[string]any{"name": name, "workspace_id": ws, "kind": row.Kind, "version": row.Version, "trust": row.Trust},
		})
		return err
	})
	if err != nil {
		if made {
			_ = os.RemoveAll(final) // best effort; the install did not happen
		}
		return err
	}
	return nil
}

func fileNameOf(c Check) string {
	if c.File != nil {
		return c.File.Name
	}
	return ""
}

// placePackage moves the staging folder to final. A folder that holds the
// same files stays, and the staging folder goes. made is true when final is
// new.
func placePackage(st *staged, final string) (made bool, err error) {
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return false, err
	}
	if h, e := Hash(os.DirFS(filepath.Join(final, bundleDir))); e == nil && h == st.contentHash {
		_ = os.RemoveAll(st.dir) // best effort; the sweep removes a leftover
		return false, nil
	}
	if err := os.RemoveAll(final); err != nil {
		return false, err
	}
	return true, os.Rename(st.dir, final)
}

// GC removes each package folder that no install row names. It returns the
// removed folders as <name>/<version>.
func (s *Service) GC(ctx context.Context) ([]string, error) {
	s.pkgMu.Lock()
	defer s.pkgMu.Unlock()
	rows, err := s.st.AllTemplateInstalls(ctx)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, r := range rows {
		keep[r.Package] = true
	}
	root := home.TemplatePackagesDir()
	names, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, n := range names {
		if !n.IsDir() || strings.HasPrefix(n.Name(), ".") {
			continue
		}
		vers, err := os.ReadDir(filepath.Join(root, n.Name()))
		if err != nil {
			continue
		}
		left := len(vers)
		for _, v := range vers {
			rel := n.Name() + "/" + v.Name()
			if keep[rel] {
				continue
			}
			if err := os.RemoveAll(filepath.Join(root, n.Name(), v.Name())); err != nil {
				return removed, err
			}
			removed = append(removed, rel)
			left--
		}
		if left == 0 {
			_ = os.Remove(filepath.Join(root, n.Name())) // only an empty folder goes
		}
	}
	return removed, nil
}

// Codes of a PackageProblem.
const (
	CodePackageMissing = "template_package_missing"
	CodePackageChanged = "template_package_changed"
	CodeNameClash      = "template_name_clash"
)

// PackageProblem is one fault of an install.
type PackageProblem struct {
	Install Install
	Code    string
	Message string
}

// VerifyPackages checks each install against the disk: the package folder
// is there, its files still have the hash of the install, and no folder of
// the user holds the same name at the same level.
func (s *Service) VerifyPackages(ctx context.Context) []PackageProblem {
	rows, err := s.st.AllTemplateInstalls(ctx)
	if err != nil {
		return nil
	}
	var out []PackageProblem
	for _, r := range rows {
		in := installOf(r)
		dir := in.templateDir()
		switch h, err := Hash(os.DirFS(dir)); {
		case errors.Is(err, fs.ErrNotExist) || err == nil && !s.hasTemplateMD(dir):
			out = append(out, PackageProblem{Install: in, Code: CodePackageMissing, Message: "The files of the installed template " + in.Name + " are gone. Import the template again."})
		case err != nil:
			continue
		case h != in.ContentHash:
			out = append(out, PackageProblem{Install: in, Code: CodePackageChanged, Message: "The files of the installed template " + in.Name + " changed. Import the template again."})
		}
		own := SourceGlobal
		if in.WorkspaceID != "" {
			own = SourceWorkspace
		}
		if o := s.origin(own, in.WorkspaceID); o != nil {
			if _, _, err := o.Open(ctx, in.WorkspaceID, in.Name); err == nil {
				out = append(out, PackageProblem{Install: in, Code: CodeNameClash, Message: "A folder and an installed template have the name " + in.Name + ". The folder wins."})
			}
		}
	}
	return out
}

func (s *Service) hasTemplateMD(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, FileTemplate))
	return err == nil
}

func (o *installedOrigin) scope(ws string) (string, bool) {
	if o.level == SourceWorkspace {
		return ws, ws != ""
	}
	return "", true
}

func (o *installedOrigin) row(ctx context.Context, ws, name string) (*store.TemplateInstallRow, error) {
	scope, ok := o.scope(ws)
	if !ok {
		return nil, ErrNotFound
	}
	row, err := o.st.TemplateInstall(ctx, scope, name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return row, err
}

func (o *installedOrigin) templateID(ctx context.Context, ws, name string) (string, error) {
	row, err := o.row(ctx, ws, name)
	if err != nil {
		return "", err
	}
	return row.ID, nil
}

func (o *installedOrigin) decorate(ctx context.Context, ws string, t *Template) error {
	row, err := o.row(ctx, ws, t.Name)
	if err != nil {
		return err
	}
	in := installOf(*row)
	t.Install, t.Trust = &in, in.Trust
	return nil
}
