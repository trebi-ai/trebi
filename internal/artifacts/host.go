package artifacts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"

	core "github.com/trebi-ai/trebi-artifacts"
)

// hostStore is the store of the page host: the versions of the artifacts of a
// service and the React builds that it saved. It implements core.Store and
// core.BuildCache.
type hostStore struct{ s *Service }

// Version maps the artifact and version rows to the version of the host. The
// kind comes from the artifact row. n 0 is the newest version.
func (h hostStore) Version(ctx context.Context, id string, n int) (core.Version, error) {
	n, err := h.s.versionN(ctx, id, n)
	if err != nil {
		return core.Version{}, err
	}
	var v core.Version
	var manifest string
	err = h.s.st.DB().QueryRowContext(ctx, `SELECT a.kind, a.title, v.entry, COALESCE(v.manifest_json, '')
  FROM artifacts a JOIN artifact_versions v ON v.artifact_id = a.id WHERE a.id=? AND v.n=?`, id, n).
		Scan(&v.Kind, &v.Title, &v.Entry, &manifest)
	if errors.Is(err, sql.ErrNoRows) {
		return core.Version{}, ErrNotFound
	}
	if err != nil {
		return core.Version{}, err
	}
	v.ArtifactID, v.N = id, n
	if manifest != "" {
		v.Manifest, _ = ParseManifest([]byte(manifest))
		v.Datasets = slices.Sorted(maps.Keys(v.Manifest.Datasets))
		// An app with records has db with no declaration. The core gates a call on this list.
		if v.Manifest.Records != nil {
			if v.Manifest.Capabilities == nil {
				v.Manifest.Capabilities = map[string]json.RawMessage{}
			}
			v.Manifest.Capabilities[string(CapDB)] = json.RawMessage(`{}`)
		}
	}
	return v, nil
}

// OpenFile returns one file of version n of id.
func (h hostStore) OpenFile(ctx context.Context, id string, n int, path string) (io.ReadCloser, File, error) {
	return h.s.OpenFile(ctx, id, n, path)
}

// LoadBuild reads the React build of version n of id. A version that was
// saved before the build existed is built on its first read.
func (h hostStore) LoadBuild(ctx context.Context, id string, n int) (Build, bool, error) {
	var sha string
	err := h.s.st.DB().QueryRowContext(ctx, `SELECT build_sha256 FROM artifact_versions WHERE artifact_id=? AND n=?`,
		id, n).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return Build{}, false, ErrNotFound
	}
	if err != nil {
		return Build{}, false, err
	}
	if sha == "" {
		if h.s.jsx == nil {
			return Build{}, false, nil
		}
		v, err := h.Version(ctx, id, n)
		if err != nil {
			return Build{}, false, err
		}
		if v.Entry == "" {
			return Build{}, false, nil // an app with views has no page to build
		}
		list, err := h.s.Files(ctx, id, n)
		if err != nil {
			return Build{}, false, err
		}
		files, err := h.s.sources(list)
		if err != nil {
			return Build{}, false, err
		}
		if sha, err = h.s.storeBuild(ctx, files, v.Entry); err != nil {
			return Build{}, false, err
		}
		if _, err := h.s.st.DB().ExecContext(ctx, `UPDATE artifact_versions SET build_sha256=? WHERE artifact_id=? AND n=?`,
			sha, id, n); err != nil {
			return Build{}, false, err
		}
	}
	raw, err := h.s.readBlob(sha)
	if err != nil {
		return Build{}, false, err
	}
	var b Build
	if err := json.Unmarshal(raw, &b); err != nil {
		return Build{}, false, err
	}
	return b, true, nil
}

// SaveBuild stores the React build of version n of id as one blob.
func (h hostStore) SaveBuild(ctx context.Context, id string, n int, b Build) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	sha, _, err := h.s.blobs.Put(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	_, err = h.s.st.DB().ExecContext(ctx, `UPDATE artifact_versions SET build_sha256=? WHERE artifact_id=? AND n=?`, sha, id, n)
	return err
}
