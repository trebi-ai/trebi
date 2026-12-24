package connectors_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/home"
)

// TestValidateGitHubSource proves the record rules of a link connection.
func TestValidateGitHubSource(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("3f", 20)
	src := &githublink.Source{Repo: "flarco/cli-tools", Path: "vitally-cli", Ref: "main", Commit: sha}
	base := connectors.Connection{ID: connectors.NewConnectionID(), Type: "vitally", Slug: "vitally", From: connectors.FromGitHub,
		Source: src, Version: "0.1.0", Digest: "sha256:9c1e"}
	cases := []struct {
		name  string
		edit  func(c *connectors.Connection)
		field string // "" is valid
	}{
		{"valid", func(*connectors.Connection) {}, ""},
		{"no source", func(c *connectors.Connection) { c.Source = nil }, "source"},
		{"short commit", func(c *connectors.Connection) { c.Source = &githublink.Source{Repo: src.Repo, Commit: "3f2a"} }, "source.commit"},
		{"bad repo", func(c *connectors.Connection) { c.Source = &githublink.Source{Repo: "nope", Commit: sha} }, "source"},
		{"no version", func(c *connectors.Connection) { c.Version = "" }, "version"},
		{"no digest", func(c *connectors.Connection) { c.Digest = "" }, "digest"},
		{"track", func(c *connectors.Connection) { c.Track = "minor" }, "track"},
		{"manifest", func(c *connectors.Connection) { c.Manifest = &manifest.Manifest{} }, "manifest"},
		{"source on catalog", func(c *connectors.Connection) { c.From = connectors.FromCatalog }, "source"},
		{"digest on inline", func(c *connectors.Connection) {
			c.From, c.Source, c.Manifest = connectors.FromInline, nil, &manifest.Manifest{}
		}, "digest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := base
			tc.edit(&c)
			err := c.Validate()
			if tc.field == "" {
				if err != nil {
					t.Fatalf("valid record: %v", err)
				}
				return
			}
			var ve *connectors.ValidationError
			if !errors.As(err, &ve) || !slices.ContainsFunc(ve.Fields, func(f connectors.FieldError) bool { return f.Field == tc.field }) {
				t.Fatalf("want a %s error, got %v", tc.field, err)
			}
		})
	}
}

// TestLoadKeepsEmptyLogin proves two stored connections of one type with no
// login key load unchanged and both use the login of this machine.
func TestLoadKeepsEmptyLogin(t *testing.T) {
	_, _, svc := openStack(t)
	m := baseManifest("feed")
	m.Events = &manifest.Events{Command: "rss-fetch", Format: manifest.FormatJSON, ID: "id"}
	for _, slug := range []string{"first", "second"} {
		c := connectors.Connection{ID: connectors.NewConnectionID(), Type: "feed", Slug: slug, From: connectors.FromInline, Manifest: &m}
		if err := connectors.NewFolder(c.ID).Save(c); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{}
	for _, e := range mustReadDir(t, home.ConnectionsDir()) {
		p := filepath.Join(home.ConnectionsDir(), e.Name(), "connection.yaml")
		paths = append(paths, p)
	}
	before := map[string][]byte{}
	mods := map[string]os.FileInfo{}
	for _, p := range paths {
		before[p] = mustReadFile(t, p)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		mods[p] = fi
	}
	if err := svc.Load(); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		after := mustReadFile(t, p)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before[p]) || !fi.ModTime().Equal(mods[p].ModTime()) {
			t.Fatalf("load changed %s", p)
		}
	}
	for _, slug := range []string{"first", "second"} {
		c, err := svc.Lookup(slug)
		if err != nil {
			t.Fatal(err)
		}
		if c.Login != "" || c.OwnLogin() {
			t.Fatalf("%s login = %q; want the machine login", slug, c.Login)
		}
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ents
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
