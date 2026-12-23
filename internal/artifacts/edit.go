package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	core "github.com/trebi-ai/trebi-artifacts"
)

// TextEdit replaces one text in a file. Old must occur exactly once.
type TextEdit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// EditOpts is one text edit of one file. Base is the version that the
// edits start from. Path defaults to the entry file.
type EditOpts struct {
	Workspace  string
	ArtifactID string
	Base       int
	BaseRev    *int
	Path       string
	Note       string
	Edits      []TextEdit
	Origin     Origin
}

// Edit applies the edits in order to one file of version Base and saves the
// result as a patch of that file. It saves nothing when one edit fails.
func (s *Service) Edit(ctx context.Context, o EditOpts) (Version, error) {
	if len(o.Edits) == 0 {
		return Version{}, invalid("edits", "is required")
	}
	if o.Base < 1 {
		return Version{}, invalid("base", "is required")
	}
	a, v, err := s.editBase(ctx, o)
	if err != nil {
		return Version{}, err
	}
	p := cmp.Or(o.Path, v.Entry)
	if p == "" {
		return Version{}, invalid("path", "is required: this app has no entry file")
	}
	text, err := s.readText(ctx, a.ID, o.Base, p)
	if err != nil {
		return Version{}, err
	}
	text, err = applyTextEdits(text, p, o.Edits)
	if err != nil {
		return Version{}, err
	}
	rev := v.Rev
	return s.Put(ctx, PutOpts{Workspace: a.Workspace, ArtifactID: a.ID, Mode: SavePatch, Note: o.Note,
		Files: []FileInput{{Path: p, Data: []byte(text)}}, Base: &o.Base, BaseRev: &rev, Origin: o.Origin})
}

// editBase loads the artifact and the version that an edit starts from. It
// fails when the base is not the latest version or the revision differs.
func (s *Service) editBase(ctx context.Context, o EditOpts) (Artifact, Version, error) {
	a, err := s.Get(ctx, o.ArtifactID)
	if err != nil {
		return Artifact{}, Version{}, err
	}
	if a.Workspace != o.Workspace {
		return Artifact{}, Version{}, ErrNotFound
	}
	if o.Base != a.LatestVersion {
		return Artifact{}, Version{}, &StaleError{Latest: a.LatestVersion}
	}
	v, err := s.Version(ctx, a.ID, o.Base)
	if err != nil {
		return Artifact{}, Version{}, err
	}
	if o.BaseRev != nil && *o.BaseRev != v.Rev {
		return Artifact{}, Version{}, &StaleError{Latest: a.LatestVersion, Rev: v.Rev}
	}
	return a, v, nil
}

// readText returns one file of a version. The file must be text.
func (s *Service) readText(ctx context.Context, id string, n int, p string) (string, error) {
	rc, _, err := s.OpenFile(ctx, id, n, p)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return "", invalid("path", "%s is not text", p)
	}
	return string(raw), nil
}

// applyTextEdits replaces each Old text of edits once, in order. Each Old
// must occur exactly once at its turn.
func applyTextEdits(text, p string, edits []TextEdit) (string, error) {
	for i, e := range edits {
		field := "edits[" + strconv.Itoa(i) + "].old"
		if e.Old == "" {
			return "", invalid(field, "is empty")
		}
		switch n := strings.Count(text, e.Old); n {
		case 0:
			return "", invalid(field, "not found in %s", p)
		case 1:
			text = strings.Replace(text, e.Old, e.New, 1)
		default:
			return "", invalid(field, "occurs %d times; add more context", n)
		}
	}
	return text, nil
}

// AssetFolder holds the uploaded files of a doc.
const AssetFolder = "assets/"

// assetTypes maps each MIME type that a page can upload to the extension of
// its file.
//
//nolint:gochecknoglobals // static table, never mutated
var assetTypes = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"image/svg+xml": ".svg", "application/pdf": ".pdf",
}

// Asset is one uploaded file of a version.
type Asset = core.Asset

var assetNameRE = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// PutAsset saves an uploaded file of a page as assets/<sha8>-<name> in the
// newest version of id and returns its path. It does nothing when the
// newest version has the file. mime must be png, jpeg, gif, webp, svg, or pdf.
func (s *Service) PutAsset(ctx context.Context, id string, o Origin, name, mime string, r io.Reader) (string, error) {
	ext, ok := assetTypes[strings.ToLower(strings.TrimSpace(mime))]
	if !ok {
		return "", invalid("mime", "%q is not allowed; use png, jpeg, gif, webp, svg, or pdf", mime)
	}
	base := strings.Trim(assetNameRE.ReplaceAllString(strings.TrimSuffix(path.Base(name), path.Ext(name)), "-"), "-")
	if base == "" {
		return "", invalid("name", "is required")
	}
	base = base[:min(len(base), 60)]
	data, err := io.ReadAll(io.LimitReader(r, MaxDownloadBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > MaxDownloadBytes {
		return "", ErrTooLarge
	}
	if len(data) == 0 {
		return "", invalid("content", "is empty")
	}
	sum := sha256.Sum256(data)
	p := AssetFolder + hex.EncodeToString(sum[:4]) + "-" + base + ext
	a, err := s.Get(ctx, id)
	if err != nil {
		return "", err
	}
	files, err := s.Files(ctx, id, a.LatestVersion)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(files, func(f File) bool { return f.Path == p }) {
		return p, nil
	}
	_, err = s.Put(ctx, PutOpts{Workspace: a.Workspace, ArtifactID: id, Mode: SavePatch, Note: "Add " + path.Base(p),
		Files: []FileInput{{Path: p, Data: data}}, Base: &a.LatestVersion, Origin: o})
	return p, err
}

// Assets lists the uploaded files of version n of id. n 0 is the newest.
func (s *Service) Assets(ctx context.Context, id string, n int) ([]Asset, error) {
	files, err := s.Files(ctx, id, n)
	if err != nil {
		return nil, err
	}
	out := []Asset{}
	for _, f := range files {
		if rest, ok := strings.CutPrefix(f.Path, AssetFolder); ok {
			name := rest
			if _, after, found := strings.Cut(rest, "-"); found {
				name = after
			}
			out = append(out, Asset{Path: f.Path, Name: name, MIME: f.MIME, Bytes: f.SizeBytes})
		}
	}
	return out, nil
}
