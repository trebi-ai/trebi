package artifacts

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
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
	a, err := s.Get(ctx, o.ArtifactID)
	if err != nil {
		return Version{}, err
	}
	if a.Workspace != o.Workspace {
		return Version{}, ErrNotFound
	}
	if o.Base != a.LatestVersion {
		return Version{}, &StaleError{Latest: a.LatestVersion}
	}
	v, err := s.Version(ctx, a.ID, o.Base)
	if err != nil {
		return Version{}, err
	}
	if o.BaseRev != nil && *o.BaseRev != v.Rev {
		return Version{}, &StaleError{Latest: a.LatestVersion, Rev: v.Rev}
	}
	p := cmp.Or(o.Path, v.Entry)
	rc, _, err := s.OpenFile(ctx, a.ID, o.Base, p)
	if err != nil {
		return Version{}, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return Version{}, err
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Version{}, invalid("path", "%s is not text", p)
	}
	text := string(raw)
	for i, e := range o.Edits {
		field := "edits[" + strconv.Itoa(i) + "].old"
		if e.Old == "" {
			return Version{}, invalid(field, "is empty")
		}
		switch n := strings.Count(text, e.Old); n {
		case 0:
			return Version{}, invalid(field, "not found in %s", p)
		case 1:
			text = strings.Replace(text, e.Old, e.New, 1)
		default:
			return Version{}, invalid(field, "occurs %d times; add more context", n)
		}
	}
	rev := v.Rev
	return s.Put(ctx, PutOpts{Workspace: a.Workspace, ArtifactID: a.ID, Mode: SavePatch, Note: o.Note,
		Files: []FileInput{{Path: p, Data: []byte(text)}}, Base: &o.Base, BaseRev: &rev, Origin: o.Origin})
}
