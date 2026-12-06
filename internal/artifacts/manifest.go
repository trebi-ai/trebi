package artifacts

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/mail"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/language"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/schedule"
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
// page. Params are the values that a person can change; a dataset source
// takes them as "{param.x}". Trebi stores the other capabilities and does not
// use them yet.
type Manifest struct {
	Type         Kind                       `json:"type"`
	Entry        string                     `json:"entry"`
	Elements     string                     `json:"elements,omitempty"`
	Capabilities map[string]json.RawMessage `json:"capabilities,omitempty"`
	Datasets     map[string]json.RawMessage `json:"datasets,omitempty"`
	Params       json.RawMessage            `json:"params,omitempty"`
	Report       *ReportSpec                `json:"report,omitempty"`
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
	case KindDoc:
		if m.Entry == "" {
			m.Entry = DocEntry
		} else if !strings.HasSuffix(m.Entry, ".md") {
			errs = append(errs, FieldError{Field: "manifest.entry", Message: fmt.Sprintf("%q must be a .md file for a doc", m.Entry)})
		}
	case KindCanvas:
		if m.Entry == "" {
			m.Entry = CanvasEntry
		} else if !strings.HasSuffix(m.Entry, ".json") {
			errs = append(errs, FieldError{Field: "manifest.entry", Message: fmt.Sprintf("%q must be a .json file for a canvas", m.Entry)})
		}
	default:
		errs = append(errs, FieldError{Field: "manifest.type", Message: fmt.Sprintf("unknown type %q; use app, doc, or canvas", m.Type)})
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
	specs, dsErrs := m.datasets()
	errs = append(errs, dsErrs...)
	params, paramErrs := m.params()
	errs = append(errs, paramErrs...)
	errs = append(errs, checkSourceRefs(specs, params)...)
	errs = append(errs, m.checkReport()...)
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	if len(errs) > 0 {
		return nil, errs
	}
	return &m, nil
}

// ReportSpec is the report block of a doc. The daemon fills Template with
// the data at Data, checks the data against Schema, and stores the result as
// the entry of the version. ParseManifest sets the defaults.
type ReportSpec struct {
	Template string         `json:"template,omitempty"`
	Schema   string         `json:"schema,omitempty"`
	Data     string         `json:"data,omitempty"`
	Example  string         `json:"example,omitempty"`
	Subject  string         `json:"subject,omitempty"`
	To       []string       `json:"to,omitempty"`
	Locale   string         `json:"locale,omitempty"`
	Theme    *job.StyleYAML `json:"theme,omitempty"`
}

// Default paths and locale of a report.
const (
	ReportTemplate = "report.md.tmpl"
	ReportSchema   = "schema.json"
	ReportData     = "data.json"
	ReportLocale   = "en-US"
)

const reportField = "manifest.report"

// checkReport checks the report block and sets its defaults.
func (m *Manifest) checkReport() []FieldError {
	r := m.Report
	if r == nil {
		return nil
	}
	var errs []FieldError
	if m.Type != KindDoc {
		errs = append(errs, FieldError{Field: reportField, Message: "a report must be a doc; set type to doc"})
	}
	r.Template, r.Schema, r.Data = cmp.Or(r.Template, ReportTemplate), cmp.Or(r.Schema, ReportSchema), cmp.Or(r.Data, ReportData)
	r.Locale = cmp.Or(r.Locale, ReportLocale)
	seen := map[string]string{m.Entry: "entry", ManifestPath: "manifest"}
	for _, f := range []struct{ key, path string }{{"template", r.Template}, {"schema", r.Schema}, {"data", r.Data}, {"example", r.Example}} {
		if f.path == "" {
			continue
		}
		field := reportField + "." + f.key
		if msg := pathProblem(f.path); msg != "" {
			errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf("%q %s", f.path, msg)})
			continue
		}
		if other, ok := seen[f.path]; ok {
			errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf("%q is also the %s; use another path", f.path, other)})
			continue
		}
		seen[f.path] = f.key
	}
	if _, err := language.Parse(r.Locale); err != nil {
		errs = append(errs, FieldError{Field: reportField + ".locale", Message: fmt.Sprintf("%q is not a locale such as en-US or pt-BR", r.Locale)})
	} else if r.Subject != "" {
		if _, err := newReportTemplate("subject", r.Locale).Parse(r.Subject); err != nil {
			errs = append(errs, FieldError{Field: reportField + ".subject", Message: templateMessage(err)})
		}
	}
	for _, to := range r.To {
		if _, err := mail.ParseAddress(to); err != nil {
			errs = append(errs, FieldError{Field: reportField + ".to", Message: fmt.Sprintf("%q is not an email address", to)})
		}
	}
	if r.Theme != nil {
		if err := r.Theme.Validate(); err != nil {
			errs = append(errs, FieldError{Field: reportField + ".theme", Message: strings.TrimPrefix(err.Error(), "email.style.")})
		}
	}
	return errs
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

// DatasetSpec is one entry of datasets in trebi.json. Refresh is a schedule:
// "@every 1h" or a 5-field cron. Columns maps a column name to its declared
// type. Sort and Partition name a column. Write lets the page append rows.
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
		if spec.Refresh != "" {
			if err := schedule.ParseSpec(spec.Refresh); err != nil {
				errs = append(errs, FieldError{Field: field + ".refresh", Message: err.Error()})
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

// Param is one value that a person can change on a page. A dataset source
// reads it as "{param.<name>}".
type Param struct {
	Name    string            `json:"name"`
	Label   string            `json:"label,omitempty"`
	Type    string            `json:"type"`
	Options []string          `json:"options,omitempty"` // enum
	Values  map[string]string `json:"values,omitempty"`  // enum option → source value; default the option
	Default string            `json:"default,omitempty"` // an enum without one starts at its first option
}

// initial is the input of p when the person gives none.
func (p Param) initial() string {
	if p.Default == "" && p.Type == ParamEnum && len(p.Options) > 0 {
		return p.Options[0]
	}
	return p.Default
}

// Param types.
const (
	ParamEnum   = "enum"
	ParamDate   = "date"
	ParamNumber = "number"
)

var paramRefRE = regexp.MustCompile(`^\{param\.([a-z][a-z0-9_]{0,31})\}$`)

const paramsField = "manifest.params"

// params reads and checks the params entry.
func (m *Manifest) params() ([]Param, []FieldError) {
	if len(m.Params) == 0 {
		return nil, nil
	}
	var out []Param
	dec := json.NewDecoder(bytes.NewReader(m.Params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, []FieldError{{Field: paramsField, Message: "must be a list of params with name, label, type, options, values and default"}}
	}
	var errs []FieldError
	seen := map[string]bool{}
	for i, p := range out {
		f := fmt.Sprintf("%s[%d]", paramsField, i)
		if !datasetNameRE.MatchString(p.Name) || seen[p.Name] {
			errs = append(errs, FieldError{Field: f + ".name", Message: fmt.Sprintf("must match %s and be unique", datasetNameRE)})
		}
		seen[p.Name] = true
		errs = append(errs, p.check(f)...)
	}
	return out, errs
}

func (p Param) check(f string) []FieldError {
	var errs []FieldError
	switch p.Type {
	case ParamEnum:
		if len(p.Options) == 0 {
			errs = append(errs, FieldError{Field: f + ".options", Message: "an enum needs at least one option"})
		}
		for k := range p.Values {
			if !slices.Contains(p.Options, k) {
				errs = append(errs, FieldError{Field: f + ".values", Message: fmt.Sprintf("%q is not an option", k)})
			}
		}
	case ParamDate, ParamNumber:
	default:
		errs = append(errs, FieldError{Field: f + ".type", Message: "must be enum, date, or number"})
	}
	if p.Default != "" {
		if _, err := p.value(p.Default); err != nil {
			errs = append(errs, FieldError{Field: f + ".default", Message: err.Error()})
		}
	}
	return errs
}

// value checks one input of p and returns the text that goes to a source.
func (p Param) value(in string) (string, error) {
	switch p.Type {
	case ParamEnum:
		if !slices.Contains(p.Options, in) {
			return "", fmt.Errorf("%q is not one of %s", in, strings.Join(p.Options, ", "))
		}
		if v, ok := p.Values[in]; ok {
			return v, nil
		}
		return in, nil
	case ParamDate:
		if _, err := time.Parse(time.DateOnly, in); err != nil {
			return "", fmt.Errorf("%q is not a date such as 2026-10-10", in)
		}
	case ParamNumber:
		if _, err := strconv.ParseFloat(in, 64); err != nil {
			return "", fmt.Errorf("%q is not a number", in)
		}
	}
	return in, nil
}

// paramInputs merges the inputs of the user over the defaults and checks them.
// given maps each param to its input; values maps it to the source value.
func paramInputs(params []Param, in map[string]string) (given, values map[string]string, err error) {
	given, values = map[string]string{}, map[string]string{}
	for k := range in {
		if !slices.ContainsFunc(params, func(p Param) bool { return p.Name == k }) {
			return nil, nil, invalid("inputs", "unknown parameter %s", k)
		}
	}
	for _, p := range params {
		v := p.initial()
		if x, ok := in[p.Name]; ok {
			v = x
		}
		sv, err := p.value(v)
		if err != nil {
			return nil, nil, invalid("inputs."+p.Name, "%v", err)
		}
		given[p.Name], values[p.Name] = v, sv
	}
	return given, values, nil
}

// checkSourceRefs finds a {param.x} in a dataset source that is not a whole
// value or names no param.
func checkSourceRefs(specs map[string]DatasetSpec, params []Param) []FieldError {
	names := map[string]bool{}
	for _, p := range params {
		names[p.Name] = true
	}
	var errs []FieldError
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		if src := specs[name].Source; src != nil {
			if msg := checkRefs(src.Input, names); msg != "" {
				errs = append(errs, FieldError{Field: "manifest.datasets." + name + ".source.input", Message: msg})
			}
		}
	}
	return errs
}

// checkRefs finds a {param.x} that is not a whole value or names no param.
func checkRefs(v any, params map[string]bool) string {
	switch t := v.(type) {
	case string:
		if m := paramRefRE.FindStringSubmatch(t); m != nil {
			if !params[m[1]] {
				return "unknown parameter " + m[1]
			}
			return ""
		}
		if strings.Contains(t, "{param.") {
			return "a parameter must be a whole value, such as \"{param.period}\""
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			if msg := checkRefs(t[k], params); msg != "" {
				return msg
			}
		}
	case []any:
		for _, x := range t {
			if msg := checkRefs(x, params); msg != "" {
				return msg
			}
		}
	}
	return ""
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
	case strings.HasPrefix(p, buildFolder):
		return "uses the reserved folder " + buildFolder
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
