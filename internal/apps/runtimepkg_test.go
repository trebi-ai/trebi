package apps

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

var runtimeKinds = []RuntimeKind{RuntimeDeno, RuntimeUV}

func TestRuntimeReleasesHaveCurrent(t *testing.T) {
	t.Parallel()
	for _, kind := range runtimeKinds {
		current, _, err := CurrentPackage(kind)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := KnownPackage(kind, current.Sum); !ok || got != current {
			t.Errorf("releases.json does not hold %+v: give the package a new version and add a line", current)
		}
	}
}

func TestRuntimeReleasesAppendOnly(t *testing.T) {
	t.Parallel()
	last := map[RuntimeKind][]int{}
	for _, r := range runtimeReleases {
		var v []int
		for _, part := range strings.Split(r.Version, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				t.Fatalf("version %q: %v", r.Version, err)
			}
			v = append(v, n)
		}
		if slices.Compare(v, last[r.Kind]) <= 0 {
			t.Errorf("%s %s does not rise", r.Kind, r.Version)
		}
		last[r.Kind] = v
	}
}

func TestPackageSum(t *testing.T) {
	t.Parallel()
	sum := func(fsys fs.FS) string {
		t.Helper()
		s, err := PackageSum(fsys)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	base := sum(fstest.MapFS{"a": file("1"), "b/c": file("2")})
	for name, tc := range map[string]struct {
		files fstest.MapFS
		same  bool
	}{
		"other order":  {fstest.MapFS{"b/c": file("2"), "a": file("1")}, true},
		"cache":        {fstest.MapFS{"a": file("1"), "b/c": file("2"), "b/__pycache__/c.pyc": file("x")}, true},
		"changed byte": {fstest.MapFS{"a": file("9"), "b/c": file("2")}, false},
		"new file":     {fstest.MapFS{"a": file("1"), "b/c": file("2"), "d": file("")}, false},
		"renamed file": {fstest.MapFS{"z": file("1"), "b/c": file("2")}, false},
	} {
		if got := sum(tc.files) == base; got != tc.same {
			t.Errorf("%s: same sum = %v", name, got)
		}
	}
	dir := t.TempDir()
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := PackageSum(os.DirFS(dir)); err == nil {
		t.Error("a link gives no error")
	}
}

func TestRuntimePackageLines(t *testing.T) {
	uv := Manifest{Runtime: Runtime{UV: &UVRuntime{}}}
	deno := Manifest{Runtime: Runtime{Deno: &DenoRuntime{}}}
	const changed = "trebi-app/: is changed. Do not edit it. Run `trebi app upgrade <dir>` to restore it."
	edit := func(dir string) string {
		if err := os.WriteFile(filepath.Join(dir, "trebi-app", "mod.ts"), []byte("//"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for name, tc := range map[string]struct {
		dir  string
		m    Manifest
		want []string
	}{
		"no folder":    {t.TempDir(), deno, nil},
		"current deno": {writeCopy(t, RuntimeDeno), deno, nil},
		"current uv":   {writeCopy(t, RuntimeUV), uv, nil},
		"changed file": {edit(writeCopy(t, RuntimeDeno)), deno, []string{changed}},
		"deno in uv":   {writeCopy(t, RuntimeDeno), uv, []string{changed}},
	} {
		if got := runtimePackageLines(os.DirFS(tc.dir), "shop", tc.m); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}

	// An older release passes with a note.
	dir := edit(writeCopy(t, RuntimeDeno))
	sum, err := PackageSum(os.DirFS(filepath.Join(dir, "trebi-app")))
	if err != nil {
		t.Fatal(err)
	}
	releases := runtimeReleases
	t.Cleanup(func() { runtimeReleases = releases })
	runtimeReleases = append(slices.Clone(releases), RuntimePackage{Kind: RuntimeDeno, Version: "0.9.0", Sum: sum})
	if fault, note := runtimePackage(os.DirFS(dir), deno); fault != "" || !strings.Contains(note, "version 0.9.0 is older") {
		t.Errorf("fault %q, note %q", fault, note)
	}
}

func TestWritePackage(t *testing.T) {
	t.Parallel()
	for _, kind := range runtimeKinds {
		dir := t.TempDir()
		for _, p := range []string{"trebi-app/old.ts", "keep.txt"} {
			dst := filepath.Join(dir, p)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		p, err := WritePackage(dir, kind)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 2 {
			t.Errorf("%s: entries %v %v", kind, entries, err)
		}
		m := Manifest{}
		if kind == RuntimeDeno {
			m.Runtime.Deno = &DenoRuntime{}
		} else {
			m.Runtime.UV = &UVRuntime{}
		}
		if lines := runtimePackageLines(os.DirFS(dir), "shop", m); lines != nil {
			t.Errorf("%s: %q", kind, lines)
		}
		if v := PackageVersion(os.DirFS(dir), kind); v != p.Version {
			t.Errorf("%s: version %q, want %q", kind, v, p.Version)
		}
	}
}

// writeCopy writes the current package of kind into a new bundle folder.
func writeCopy(t *testing.T, kind RuntimeKind) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := WritePackage(dir, kind); err != nil {
		t.Fatal(err)
	}
	return dir
}
