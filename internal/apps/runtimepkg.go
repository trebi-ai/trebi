package apps

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	core "github.com/trebi-ai/trebi-artifacts"
)

// The patterns name each kind of file, so no cache or lock of a local run goes into the binary.
//
//go:embed runtime/releases.json runtime/bun/*.json runtime/bun/*.ts
var runtimeFS embed.FS

// runtimeFolder holds the copy of the package at the root of a bundle.
const runtimeFolder = "trebi-app"

// RuntimePackage is one version of the common code of the apps.
type RuntimePackage struct {
	Version string `json:"version"`
	Sum     string `json:"sha256"`
}

// runtimeReleases is each released package. releases.json is append only.
var runtimeReleases = func() (out []RuntimePackage) { //nolint:gochecknoglobals // embedded release facts
	raw, err := runtimeFS.ReadFile("runtime/releases.json")
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		panic("apps: runtime/releases.json: " + err.Error())
	}
	return out
}()

// CurrentPackage is the package of this Trebi, and its files.
func CurrentPackage() (RuntimePackage, fs.FS, error) {
	var p RuntimePackage
	files, err := fs.Sub(runtimeFS, "runtime/bun")
	if err != nil {
		return p, nil, err
	}
	if p.Version, err = packageVersion(files); err != nil {
		return p, nil, err
	}
	p.Sum, err = PackageSum(files)
	return p, files, err
}

// PackageSum is the SHA-256 over each file of a package, in the order of the
// paths. It leaves out what a save leaves out. A link or a special file gives
// an error.
func PackageSum(fsys fs.FS) (string, error) {
	h := sha256.New()
	// WalkDir reads each folder in the order of the names.
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if p != "." && core.Skip(p+"/") {
				return fs.SkipDir
			}
			return nil
		case core.Skip(p):
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s: is not a regular file", p)
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00%s", p, len(raw), raw)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// KnownPackage finds the release with the sum.
func KnownPackage(sum string) (RuntimePackage, bool) {
	for _, p := range runtimeReleases {
		if p.Sum == sum {
			return p, true
		}
	}
	return RuntimePackage{}, false
}

// WritePackage replaces <dir>/trebi-app/ with the package of this Trebi.
func WritePackage(dir string) (RuntimePackage, error) {
	p, files, err := CurrentPackage()
	if err != nil {
		return p, err
	}
	tmp, err := os.MkdirTemp(dir, ".trebi-write-")
	if err != nil {
		return p, err
	}
	defer func() { _ = os.RemoveAll(tmp) }() // gone after the rename
	if err := os.CopyFS(tmp, files); err != nil {
		return p, err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return p, err
	}
	target := filepath.Join(dir, runtimeFolder)
	if err := os.RemoveAll(target); err != nil {
		return p, err
	}
	return p, os.Rename(tmp, target)
}

// PackageVersion is the version that the copy in the bundle names, changed or
// not. It is "" when the bundle has no readable copy.
func PackageVersion(bundle fs.FS) string {
	files, err := fs.Sub(bundle, runtimeFolder)
	if err != nil {
		return ""
	}
	v, _ := packageVersion(files) // no version is ""
	return v
}

func packageVersion(files fs.FS) (string, error) {
	raw, err := fs.ReadFile(files, bunConfig)
	if err != nil {
		return "", err
	}
	var meta struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", fmt.Errorf("%s: %w", bunConfig, err)
	}
	return meta.Version, nil
}

// runtimePackage checks the copy of the package in a bundle. fault refuses the
// save. note names a newer version.
func runtimePackage(bundle fs.FS) (fault, note string) {
	info, err := fs.Lstat(bundle, runtimeFolder)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ""
	}
	changed := runtimeFolder + "/: is changed. Do not edit it. Run `trebi app upgrade <dir>` to restore it."
	if err != nil || !info.IsDir() {
		return changed, ""
	}
	files, err := fs.Sub(bundle, runtimeFolder)
	if err != nil {
		return changed, ""
	}
	sum, err := PackageSum(files)
	if err != nil {
		return changed, ""
	}
	known, ok := KnownPackage(sum)
	if !ok {
		return changed, ""
	}
	current, _, err := CurrentPackage()
	if err != nil || current.Version == known.Version {
		return "", ""
	}
	return "", fmt.Sprintf("%s/: version %s is older than version %s of this Trebi. Run `trebi app upgrade <dir>` to get it.", runtimeFolder, known.Version, current.Version)
}

// runtimePackageLines is the bundle rule of the package.
func runtimePackageLines(fsys fs.FS, _ string, _ Manifest) []string {
	if fault, _ := runtimePackage(fsys); fault != "" {
		return []string{fault}
	}
	return nil
}
