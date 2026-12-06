package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
)

// ManifestPath is the path of the manifest in a bundle.
const ManifestPath = "trebi.json"

const (
	maxPathBytes = 256
	// reservedPrefix is the path of the library mount. A bundle never holds it.
	reservedPrefix = "_t/"
)

// Manifest is the parsed trebi.json of a bundle. The connectors capability
// and the dataset sources name the operations that need the access of the
// user (see RequiredOps). Trebi stores the other capabilities and datasets
// and does not use them yet.
type Manifest struct {
	Type         Kind                       `json:"type"`
	Entry        string                     `json:"entry"`
	Elements     string                     `json:"elements,omitempty"`
	Capabilities map[string]json.RawMessage `json:"capabilities,omitempty"`
	Datasets     map[string]json.RawMessage `json:"datasets,omitempty"`
	Params       json.RawMessage            `json:"params,omitempty"`
}

var elementsRE = regexp.MustCompile(`^[0-9]+$`)

// capabilityKeys is the set of keys that a manifest can use under capabilities.
//
//nolint:gochecknoglobals // static table, never mutated
var capabilityKeys = []string{"data", "connectors", "db", "ask", "downloads", "assets", "comments", "user", "window", "files", "room", "speech"}

// ParseManifest reads and checks a trebi.json. A missing type means app.
func ParseManifest(data []byte) (*Manifest, []FieldError) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, []FieldError{{Field: "manifest", Message: "is not valid: " + err.Error()}}
	}
	if m.Type == "" {
		m.Type = KindApp
	}
	var errs []FieldError
	switch m.Type {
	case KindApp:
	case "doc", "canvas":
		errs = append(errs, FieldError{Field: "manifest.type", Message: fmt.Sprintf("%s comes later; use app", m.Type)})
	default:
		errs = append(errs, FieldError{Field: "manifest.type", Message: fmt.Sprintf("unknown type %q; use app", m.Type)})
	}
	if m.Entry == "" {
		errs = append(errs, FieldError{Field: "manifest.entry", Message: "is required"})
	} else if msg := pathProblem(m.Entry); msg != "" {
		errs = append(errs, FieldError{Field: "manifest.entry", Message: fmt.Sprintf("%q %s", m.Entry, msg)})
	}
	if m.Elements != "" && !elementsRE.MatchString(m.Elements) {
		errs = append(errs, FieldError{Field: "manifest.elements", Message: "must be a major version number such as 1"})
	}
	for key := range m.Capabilities {
		if !slices.Contains(capabilityKeys, key) {
			errs = append(errs, FieldError{Field: "manifest.capabilities." + key, Message: "unknown capability"})
		}
	}
	_, opErrs := m.ops()
	errs = append(errs, opErrs...)
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	if len(errs) > 0 {
		return nil, errs
	}
	return &m, nil
}

// resolveEntry finds the entry of a bundle. The manifest names it. Without
// a manifest the entry is the only file, else index.html.
func resolveEntry(m *Manifest, paths []string) (string, []FieldError) {
	if m != nil {
		if m.Entry == "" {
			return "", []FieldError{{Field: "manifest.entry", Message: "is required"}}
		}
		if !slices.Contains(paths, m.Entry) {
			return "", []FieldError{{Field: "manifest.entry", Message: fmt.Sprintf("file %s is not in the bundle", m.Entry)}}
		}
		return m.Entry, nil
	}
	switch {
	case len(paths) == 1:
		return paths[0], nil
	case slices.Contains(paths, "index.html"):
		return "index.html", nil
	case len(paths) == 0:
		return "", []FieldError{{Field: "files", Message: "is required"}}
	}
	return "", []FieldError{{Field: "files", Message: "a bundle of several files needs index.html; add trebi.json with entry"}}
}

// checkPaths checks the file paths of one version.
func checkPaths(paths []string) []FieldError {
	var errs []FieldError
	seen := map[string]string{}
	for _, p := range paths {
		if msg := pathProblem(p); msg != "" {
			errs = append(errs, FieldError{Field: "path", Message: fmt.Sprintf("%q %s", p, msg)})
			continue
		}
		lower := strings.ToLower(p)
		if other, ok := seen[lower]; ok && other != p {
			errs = append(errs, FieldError{Field: "path", Message: fmt.Sprintf("%q and %q differ only by case", other, p)})
		}
		seen[lower] = p
	}
	return errs
}

func pathProblem(p string) string {
	switch {
	case p == "":
		return "is empty"
	case len(p) > maxPathBytes:
		return fmt.Sprintf("is longer than %d bytes", maxPathBytes)
	case strings.ContainsRune(p, 0):
		return "has a NUL byte"
	case strings.Contains(p, `\`):
		return `has a backslash; use "/"`
	case strings.HasPrefix(p, "/"):
		return "must be relative"
	case strings.HasPrefix(p, reservedPrefix):
		return "uses the reserved folder _t/"
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "must be a clean relative path"
		}
	}
	return ""
}

// fileMIME is the content type of one bundle file. A browser refuses to run
// a script with a wrong type under nosniff, so scripts and styles come first.
func fileMIME(p string, head []byte) string {
	ext := strings.ToLower(path.Ext(p))
	switch ext {
	case ".js", ".mjs", ".cjs":
		return "text/javascript"
	case ".css":
		return "text/css"
	case ".wasm":
		return "application/wasm"
	case ".woff2":
		return "font/woff2"
	case ".json":
		return "application/json"
	}
	if km, ok := extKinds[ext]; ok {
		return km.mime
	}
	if codeExt[ext] {
		return "text/plain; charset=utf-8"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return http.DetectContentType(head)
}
