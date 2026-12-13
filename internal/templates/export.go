package templates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/trebi-ai/trebi/internal/job"
)

// ErrBadVersion is the error of an export version that is not semver.
var ErrBadVersion = errors.New("bad template version")

// SecretInFileError says that a file of the template holds a stored secret
// value. The export stops.
type SecretInFileError struct{ Path string }

func (e *SecretInFileError) Error() string {
	return fmt.Sprintf("%s holds a stored secret value; remove it before you export", e.Path)
}

// ExportOpts is the request of Export. An empty Version takes the publish
// file, then 0.0.<revision>.
type ExportOpts struct{ Version string }

// ExportResult is the answer of ExportTo. Path is relative to the workspace.
type ExportResult struct {
	Path     string   `json:"path"`
	Size     int64    `json:"size"`
	Digest   string   `json:"digest"`
	Manifest Manifest `json:"manifest"`
}

// minSecretLen is the shortest secret value that the export scan looks for.
const minSecretLen = 8

// Export packs a template of any source into a bundle. It leaves out ids,
// input values, contacts, agent memory, and secrets.
func (s *Service) Export(ctx context.Context, t Target, o ExportOpts) ([]byte, *Manifest, error) {
	tpl, err := s.Get(ctx, t.WorkspaceID, t.Source, t.Name)
	if err != nil {
		return nil, nil, err
	}
	version := o.Version
	if version == "" && tpl.Publish != nil {
		version = tpl.Publish.Version
	}
	if version == "" {
		version = "0.0." + strconv.Itoa(tpl.Revision)
	}
	if !semverRe.MatchString(version) {
		return nil, nil, fmt.Errorf("%w: %q is not a semantic version such as 1.2.0", ErrBadVersion, version)
	}
	tree, err := s.Files(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	if err := s.scanSecrets(ctx, tree); err != nil {
		return nil, nil, err
	}
	types, err := s.connectorTypes(ctx, tpl.WorkspaceID)
	if err != nil {
		return nil, nil, err
	}
	m := tpl.Manifest(version, types)
	var buf bytes.Buffer
	if _, err := Pack(&buf, tree, m); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), &m, nil
}

// connectorTypes maps each connection slug of the scope to its type.
func (s *Service) connectorTypes(ctx context.Context, workspaceID string) (map[string]string, error) {
	out := map[string]string{}
	if s.src.Connections == nil {
		return out, nil
	}
	byType, err := s.src.Connections.ConnectionTypes(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for typ, slugs := range byType {
		for _, slug := range slugs {
			out[slug] = typ
		}
	}
	return out, nil
}

// scanSecrets refuses a tree that has a stored secret value in a file that
// the bundle would hold.
func (s *Service) scanSecrets(ctx context.Context, tree fs.FS) error {
	if s.src.Secrets == nil {
		return nil
	}
	values, err := s.src.Secrets.Values(ctx)
	if err != nil {
		return err
	}
	var needles [][]byte
	for _, v := range values {
		if len(v) >= minSecretLen {
			needles = append(needles, []byte(v))
		}
	}
	if len(needles) == 0 {
		return nil
	}
	files, err := layoutFiles(tree)
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := fs.ReadFile(tree, f.rel)
		if err != nil {
			return err
		}
		for _, n := range needles {
			if bytes.Contains(data, n) {
				return &SecretInFileError{Path: f.rel}
			}
		}
	}
	return nil
}

// ExportTo is Export with the bundle written into a workspace folder. It
// never replaces a file.
func (s *Service) ExportTo(ctx context.Context, t Target, o ExportOpts, workspaceID, rel string) (*ExportResult, error) {
	clean, err := cleanRel(rel)
	if err != nil {
		return nil, err
	}
	root, err := s.roots.WorkspaceRoot(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	dest, err := safePath(root, clean)
	if err != nil {
		return nil, err
	}
	data, m, err := s.Export(ctx, t, o)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(dest); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrExists, clean)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	if err := job.WriteAtomic(dest, data); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return &ExportResult{Path: clean, Size: int64(len(data)), Digest: "sha256:" + hex.EncodeToString(sum[:]), Manifest: *m}, nil
}
