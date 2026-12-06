package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
// user (see RequiredOps). The db capability names the collections of the
// page. Trebi stores the other capabilities and datasets and does not use
// them yet.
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
	_, colErrs := m.collections()
	errs = append(errs, colErrs...)
	_, dsErrs := m.datasets()
	errs = append(errs, dsErrs...)
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	if len(errs) > 0 {
		return nil, errs
	}
	return &m, nil
}

// Scopes of a db collection. A shared collection has one set of documents.
// A viewer collection has one set for each viewer.
const (
	ScopeShared = "shared"
	ScopeViewer = "viewer"
)

const dbField = "manifest.capabilities.db"

var collectionRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// collections reads the db capability: the name and the scope of each
// declared collection.
func (m *Manifest) collections() (map[string]string, []FieldError) {
	raw, ok := m.Capabilities[string(CapDB)]
	if !ok {
		return nil, nil
	}
	var spec struct {
		Collections map[string]struct {
			Scope string `json:"scope"`
		} `json:"collections"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return nil, []FieldError{{Field: dbField, Message: "must be an object with collections"}}
	}
	var errs []FieldError
	out := map[string]string{}
	for name, c := range spec.Collections {
		field := dbField + ".collections." + name
		if !collectionRE.MatchString(name) {
			errs = append(errs, FieldError{Field: field, Message: "must start with a letter and use a to z, 0 to 9, _ and - (64 characters at most)"})
			continue
		}
		switch c.Scope {
		case "", ScopeShared:
			out[name] = ScopeShared
		case ScopeViewer:
			out[name] = ScopeViewer
		default:
			errs = append(errs, FieldError{Field: field + ".scope", Message: fmt.Sprintf("must be %s or %s", ScopeShared, ScopeViewer)})
		}
	}
	return out, errs
}

var datasetNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// DatasetSource is the read operation that fills a dataset. Input can name
// params as "{param.x}".
type DatasetSource struct {
	Connection string         `json:"connection"`
	Operation  string         `json:"operation"`
	Input      map[string]any `json:"input,omitempty"`
}

// DatasetSpec is one entry of datasets in trebi.json. Columns maps a column
// name to its declared type. Sort and Partition name a column. Write lets the
// page append rows.
type DatasetSpec struct {
	Source    *DatasetSource    `json:"source,omitempty"`
	Refresh   string            `json:"refresh,omitempty"`
	Write     bool              `json:"write,omitempty"`
	Columns   map[string]string `json:"columns,omitempty"`
	Sort      string            `json:"sort,omitempty"`
	Partition string            `json:"partition,omitempty"`
}

// datasets reads the dataset entries. Unknown keys stay unused. A source that
// is not an object is not a connection source and stays out of the spec.
func (m *Manifest) datasets() (map[string]DatasetSpec, []FieldError) {
	out := map[string]DatasetSpec{}
	var errs []FieldError
	for _, name := range slices.Sorted(maps.Keys(m.Datasets)) {
		field := "manifest.datasets." + name
		if !datasetNameRE.MatchString(name) {
			errs = append(errs, FieldError{Field: field, Message: "must start with a letter and use a to z, 0 to 9 and _ (32 characters at most)"})
			continue
		}
		var raw struct {
			Source json.RawMessage `json:"source"`
			DatasetSpec
		}
		if err := json.Unmarshal(m.Datasets[name], &raw); err != nil {
			errs = append(errs, FieldError{Field: field, Message: "must be an object with source, refresh, write, columns, sort and partition"})
			continue
		}
		spec := raw.DatasetSpec
		spec.Source = nil
		if len(raw.Source) > 0 && raw.Source[0] == '{' {
			var src DatasetSource
			if err := json.Unmarshal(raw.Source, &src); err == nil && src.Connection != "" && src.Operation != "" {
				spec.Source = &src
			}
		}
		for col, typ := range spec.Columns {
			if _, err := ParseColumnType(typ); err != nil {
				errs = append(errs, FieldError{Field: field + ".columns." + col, Message: err.Error()})
			}
		}
		out[name] = spec
	}
	return out, errs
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
