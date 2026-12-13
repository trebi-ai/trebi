// Package templatestest builds a signed snapshot of official templates for
// tests. The real snapshot is vendored from the public catalog.
package templatestest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/templates"
)

//go:embed official
var folders embed.FS

// Version is the version of each fixture template.
const Version = "1.0.0"

// Official returns a signed snapshot of the fixture templates and the key
// that verifies it. Pass both to Service.WithOfficial. Each template has
// the publisher trebi, and the template blank is not featured.
func Official(t testing.TB) (fs.FS, []ed25519.PublicKey) {
	t.Helper()
	root, err := fs.Sub(folders, "official")
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := fs.ReadDir(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	idx := registry.TemplateIndex{Format: registry.TemplateIndexFormat, GeneratedAt: "2026-12-01T00:00:00Z", Entries: []registry.TemplateIndexEntry{}}
	snap := fstest.MapFS{}
	for _, d := range dirs {
		tree, err := fs.Sub(root, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		tpl, err := templates.LoadFS(tree, d.Name())
		if err != nil {
			t.Fatal(err)
		}
		m := tpl.Manifest(Version, nil)
		m.Publisher = "trebi"
		data, digest := packKeepingID(t, tree, m)
		snap["snapshots/"+d.Name()+"/"+Version+".tar.gz"] = &fstest.MapFile{Data: data}
		conns := []string{}
		for _, c := range m.Connectors {
			conns = append(conns, c.Name)
		}
		idx.Entries = append(idx.Entries, registry.TemplateIndexEntry{
			Name: d.Name(), Title: m.Title, Description: m.Description, Publisher: "trebi", Trust: "official",
			Tags: m.Tags, Featured: d.Name() != "blank", Connectors: conns,
			Inputs: []registry.TemplateIndexInput{}, Jobs: []registry.TemplateIndexJob{}, Latest: Version,
			Versions: []registry.IndexVersion{{Version: Version, Digest: digest, URL: "https://example.test/" + d.Name()}},
		})
	}
	body, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	snap["index.json"] = &fstest.MapFile{Data: body}
	snap["index.json.sig"] = &fstest.MapFile{Data: []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, body)))}
	return snap, []ed25519.PublicKey{pub}
}

// packKeepingID packs a template folder the way the catalog does for the
// publisher trebi: TEMPLATE.md keeps its id. templates.Pack drops the id.
func packKeepingID(t testing.TB, tree fs.FS, m templates.Manifest) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	put := func(name string, data []byte) {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	head, err := m.JSON()
	if err != nil {
		t.Fatal(err)
	}
	put("manifest.json", head)
	err = fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := fs.ReadFile(tree, p)
		put("template/"+p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), "sha256:" + hex.EncodeToString(sum[:])
}
