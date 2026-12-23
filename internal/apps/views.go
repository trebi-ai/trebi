package apps

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"golang.org/x/net/html"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps/records"
)

// ViewSpec is one view of an app. The catalog checks it. Raw holds the whole object, with the keys of its type.
type ViewSpec struct {
	ID      string          `json:"id,omitempty"`
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Record  string          `json:"record,omitempty"`
	Icon    string          `json:"icon,omitempty"`
	Element string          `json:"element,omitempty"`
	Module  string          `json:"module,omitempty"`
	Raw     json.RawMessage `json:"-"`
}

// ViewCatalog is what the kit takes: the view types, the elements, and the icons.
type ViewCatalog struct {
	types    map[string]viewType
	elements map[string]kitElement
	icons    []string
	listing  catalogListing
}

// viewType is one view type of views.schema.json.
type viewType struct {
	required []string
	keys     map[string]*jsonschema.Resolved
	// fieldTypes holds x-field-types: the field types that a key takes.
	fieldTypes map[string][]records.FieldType
}

// kitElement is the attributes of one element. The value is the schema of a JSON attribute, or nil.
type kitElement map[string]*jsonschema.Resolved

// viewFields checks the field names of one view.
type viewFields struct {
	typ   records.Type
	rules map[string][]records.FieldType
	add   func(key, format string, args ...any)
}

// catalogListing is the part of catalog.json that the skill shows.
type catalogListing struct {
	Elements []struct {
		Tag        string            `json:"tag"`
		Summary    string            `json:"summary"`
		Attributes map[string]string `json:"attributes"`
		Example    map[string]string `json:"example"`
		Schema     string            `json:"schema"`
	} `json:"elements"`
	Views []struct {
		Type    string            `json:"type"`
		Summary string            `json:"summary"`
		Keys    map[string]string `json:"keys"`
		Example json.RawMessage   `json:"example"`
	} `json:"views"`
	Icons []string `json:"icons"`
}

const (
	kitBuild = "app@1"
	// viewsFolder is the folder of the files of a views page that the app address serves.
	viewsFolder = "web/"
)

var (
	// plainTags are the elements of elements@1 that the app catalog does not describe. A page can use them.
	plainTags = []string{"t-ask", "t-bars", "t-button", "t-card", "t-dataset", "t-form", "t-markdown", "t-param", "t-query"} //nolint:gochecknoglobals // read-only
	// globalAttributes are the attributes that each HTML element takes. data-, aria-, and on are prefixes.
	globalAttributes = []string{"autofocus", "class", "dir", "draggable", "hidden", "id", "inert", "lang", "part", "popover", "role", "slot", "style", "tabindex", "title", "translate"} //nolint:gochecknoglobals // read-only
	// queryBuiltins are the fields that each record type has.
	queryBuiltins = map[string]records.FieldType{"id": records.FieldText, "created_at": records.FieldDatetime, "updated_at": records.FieldDatetime} //nolint:gochecknoglobals // read-only
)

// UnmarshalJSON reads a view and keeps the whole object.
func (v *ViewSpec) UnmarshalJSON(b []byte) error {
	type plain ViewSpec
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*v = ViewSpec(p)
	v.Raw = slices.Clone(b)
	return nil
}

// MarshalJSON writes the whole object.
func (v ViewSpec) MarshalJSON() ([]byte, error) {
	if v.Raw != nil {
		return v.Raw, nil
	}
	type plain ViewSpec
	return json.Marshal(plain(v))
}

// key is the id of the view in the routes of the views page, as the page makes it.
func (v ViewSpec) key() string {
	return cmp.Or(v.ID, strings.Join(strings.Fields(strings.ToLower(v.Name)), "-"))
}

// HasViewsPage reports an app with views and no page of its own: Trebi then serves the views page as its entry.
func (m Manifest) HasViewsPage() bool { return m.Entry == "" && len(m.Views) > 0 }

// LoadViewCatalog reads the catalog and the schemas of the kit. Errors: elements.ErrNotFound, and a schema that does not resolve.
func LoadViewCatalog(lib *elements.Library) (*ViewCatalog, error) {
	c := &ViewCatalog{types: map[string]viewType{}, elements: map[string]kitElement{}}
	raw, err := lib.ReadFile(kitBuild, "catalog.json")
	if err != nil {
		return nil, fmt.Errorf("view catalog: %w", err)
	}
	if err := json.Unmarshal(raw, &c.listing); err != nil {
		return nil, fmt.Errorf("view catalog: %w", err)
	}
	c.icons = c.listing.Icons
	for _, e := range c.listing.Elements {
		s, err := readSchema(lib, e.Schema)
		if err != nil {
			return nil, err
		}
		if c.elements[e.Tag], err = newKitElement(lib, s); err != nil {
			return nil, fmt.Errorf("view catalog: %s: %w", e.Tag, err)
		}
	}
	views, err := readSchema(lib, "schema/views.schema.json")
	if err != nil {
		return nil, err
	}
	for name, def := range views.Defs {
		if _, ok := def.Properties["type"]; !ok {
			continue
		}
		if c.types[name], err = newViewType(def); err != nil {
			return nil, fmt.Errorf("view catalog: %s: %w", name, err)
		}
	}
	return c, nil
}

func readSchema(lib *elements.Library, file string) (*jsonschema.Schema, error) {
	raw, err := lib.ReadFile(kitBuild, file)
	if err != nil {
		return nil, fmt.Errorf("view catalog: %s: %w", file, err)
	}
	s := new(jsonschema.Schema)
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, fmt.Errorf("view catalog: %s: %w", file, err)
	}
	return s, nil
}

// newKitElement resolves the schema of each attribute that holds JSON. A $ref names a file of the schema folder.
func newKitElement(lib *elements.Library, s *jsonschema.Schema) (kitElement, error) {
	out := kitElement{}
	opts := &jsonschema.ResolveOptions{BaseURI: s.ID, Loader: func(u *url.URL) (*jsonschema.Schema, error) {
		return readSchema(lib, "schema/"+path.Base(u.Path))
	}}
	for name, p := range s.Properties {
		content := p.ContentSchema
		// An attribute that takes a string or a list, such as columns.
		if content == nil && slices.ContainsFunc(p.AnyOf, func(a *jsonschema.Schema) bool { return a.Type == "array" }) {
			content = p
		}
		out[name] = nil
		if content == nil {
			continue
		}
		r, err := content.Resolve(opts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[name] = r
	}
	return out, nil
}

func newViewType(def *jsonschema.Schema) (viewType, error) {
	t := viewType{required: def.Required, keys: map[string]*jsonschema.Resolved{}, fieldTypes: map[string][]records.FieldType{}}
	for key, p := range def.Properties {
		if list, ok := p.Extra["x-field-types"].([]any); ok {
			for _, v := range list {
				t.fieldTypes[key] = append(t.fieldTypes[key], records.FieldType(fmt.Sprint(v)))
			}
		}
		if key == "module" {
			p.Pattern = "" // it has a look-ahead that Go cannot read; checkModule is stricter
		}
		r, err := p.Resolve(nil)
		if err != nil {
			return t, fmt.Errorf("%s: %w", key, err)
		}
		t.keys[key] = r
	}
	return t, nil
}

// CheckViews checks the views of an app against the view types, the record types, and the files of the bundle. An unknown icon is only a log line.
func (c *ViewCatalog) CheckViews(views []ViewSpec, spec records.Spec, fsys fs.FS) []core.FieldError {
	var errs []core.FieldError
	seen := map[string]bool{}
	for i, v := range views {
		at := fmt.Sprintf("manifest.views[%d]", i)
		add := func(key, format string, args ...any) {
			errs = append(errs, core.FieldError{Field: at + "." + key, Message: fmt.Sprintf(format, args...)})
		}
		t, ok := c.types[v.Type]
		if !ok {
			add("type", "%q must be one of %s", v.Type, strings.Join(slices.Sorted(maps.Keys(c.types)), ", "))
			continue
		}
		id := v.key()
		if seen[id] {
			add("id", "%q is the id of another view", id)
		}
		seen[id] = true
		if v.Icon != "" && !slices.Contains(c.icons, v.Icon) {
			slog.Warn("app view icon is not in the kit", "source", "apps", "field", at+".icon", "icon", v.Icon)
		}
		raw, err := v.MarshalJSON()
		var obj map[string]any
		if err == nil {
			err = json.Unmarshal(raw, &obj)
		}
		if err != nil {
			add("type", "is not valid: %v", err)
			continue
		}
		before := len(errs)
		t.checkShape(v.Type, obj, add)
		if len(errs) > before {
			continue
		}
		if v.Type == "custom" {
			v.checkCustom(fsys, add)
		}
		if v.Record == "" {
			continue
		}
		typ, ok := spec.Type(v.Record)
		if !ok {
			add("record", "%q is not a record type", v.Record)
			continue
		}
		f := viewFields{typ: typ, rules: t.fieldTypes, add: add}
		for _, key := range slices.Sorted(maps.Keys(obj)) {
			f.check(key, obj)
		}
	}
	return errs
}

// checkShape checks the keys and the values of a view against its type.
func (t viewType) checkShape(name string, obj map[string]any, add func(key, format string, args ...any)) {
	for _, key := range t.required {
		if _, ok := obj[key]; !ok {
			add(key, "is required")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		schema, ok := t.keys[key]
		if !ok {
			add(key, "is not a key of a %s view", name)
			continue
		}
		if err := schema.Validate(obj[key]); err != nil {
			add(key, "is not valid: %v", err)
		}
	}
}

// checkCustom checks the element and the module of a custom view.
func (v ViewSpec) checkCustom(fsys fs.FS, add func(key, format string, args ...any)) {
	if strings.HasPrefix(v.Element, "t-") {
		add("element", "%q must not start with t-, which is for the kit", v.Element)
	}
	if msg := checkModule(fsys, v.Module); msg != "" {
		add("module", "%s", msg)
	}
}

// field adds an error when name is no field, or no field of one of the kinds.
func (f viewFields) field(key, name string, kinds ...records.FieldType) {
	kind, ok := queryBuiltins[name]
	if fd, found := f.typ.Field(name); found {
		kind, ok = fd.Type, true
	}
	switch {
	case !ok:
		f.add(key, "%q is not a field of %s", name, f.typ.Name)
	case len(kinds) > 0 && !slices.Contains(kinds, kind):
		want := make([]string, len(kinds))
		for i, k := range kinds {
			want[i] = string(k)
		}
		f.add(key, "%q is a %s field; use a field of the type %s", name, kind, strings.Join(want, " or "))
	}
}

// check checks one key of a view that names a field of its record type.
func (f viewFields) check(key string, obj map[string]any) {
	v := obj[key]
	text, _ := v.(string)
	switch key {
	case "date", "end", "column", "image", "series":
		f.field(key, text, f.rules[key]...)
	case "group":
		f.group(key, text, obj["columns"] != nil)
	case "sort":
		for _, name := range strings.Split(text, ",") {
			f.field(key, strings.TrimPrefix(strings.TrimSpace(name), "-"))
		}
	case "columns":
		for _, name := range itemNames(v, "field") {
			f.field(key, name)
		}
	case "fields":
		for _, name := range itemNames(v, "name") {
			if _, ok := f.typ.Field(name); !ok {
				f.add(key, "%q is not a field of %s", name, f.typ.Name)
			}
		}
	case "where":
		f.where(key, v)
	case "x":
		f.time(key, text)
	case "y":
		f.measure(key, text)
	case "kpis":
		f.tiles(key, v)
	}
}

// tiles checks the number tiles of a chart.
func (f viewFields) tiles(key string, v any) {
	list, _ := v.([]any)
	for _, item := range list {
		kpi, _ := item.(map[string]any)
		value, _ := kpi["value"].(string)
		f.measure(key, value)
		if trend, _ := kpi["trend"].(string); trend != "" {
			f.time(key, trend)
		}
		f.where(key, kpi["where"])
	}
}

func (f viewFields) group(key, name string, columns bool) {
	f.field(key, name)
	if columns {
		f.add(key, "is not for a list with columns")
	}
}

func (f viewFields) where(key string, v any) {
	m, _ := v.(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(m)) {
		f.field(key, name)
	}
}

// time checks a value such as done_on:month. With a unit, the field is a date.
func (f viewFields) time(key, v string) {
	name, unit, _ := strings.Cut(v, ":")
	if unit == "" {
		f.field(key, name)
		return
	}
	f.field(key, name, records.FieldDate, records.FieldDatetime)
}

// measure checks a value such as sum(cost).
func (f viewFields) measure(key, v string) {
	fn, rest, ok := strings.Cut(v, "(")
	name := strings.TrimSuffix(rest, ")")
	switch {
	case !ok || fn == "count" || name == "":
	case fn == "sum" || fn == "avg":
		f.field(key, name, f.rules["y"]...)
	default:
		f.field(key, name)
	}
}

// itemNames gives the field of each item: a string, or an object with the field under key.
func itemNames(v any, key string) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, item := range list {
		if m, ok := item.(map[string]any); ok {
			item = m[key]
		}
		out[i], _ = item.(string)
	}
	return out
}

// checkModule says why module is not the script of a custom view, or "".
func checkModule(fsys fs.FS, module string) string {
	if !cleanPath(module) || !strings.HasPrefix(module, viewsFolder) || path.Ext(module) != ".js" {
		return fmt.Sprintf("%q must be a .js file under %s", module, viewsFolder)
	}
	if info, err := fs.Stat(fsys, module); err != nil || info.IsDir() {
		return fmt.Sprintf("file %s is not in the bundle", module)
	}
	return ""
}

// CheckPages checks each kit element of the HTML pages under webRoot: the tag, the attributes, and the JSON of an attribute. It does not see a tag that a script makes.
func (c *ViewCatalog) CheckPages(fsys fs.FS, webRoot string) []core.FieldError {
	var errs []core.FieldError
	root := path.Clean("./" + webRoot)
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".html" {
			return err
		}
		page, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		errs = append(errs, c.checkPage(p, page)...)
		return nil
	})
	// A bundle with no web folder has no page. The entry check reports a missing entry.
	if err != nil && (root == "." || !errors.Is(err, fs.ErrNotExist)) {
		errs = append(errs, core.FieldError{Field: root, Message: "cannot be read: " + err.Error()})
	}
	return errs
}

// check checks the attributes of one element.
func (e kitElement) check(attrs []html.Attribute, add func(format string, args ...any)) {
	for _, a := range attrs {
		schema, known := e[a.Key]
		if !known {
			if !globalAttribute(a.Key) {
				add("has no attribute %s", a.Key)
			}
			continue
		}
		value := strings.TrimSpace(a.Val)
		// A list attribute also takes a plain string, such as columns="a,b".
		if schema == nil || value == "" || (schema.Schema().AnyOf != nil && !strings.HasPrefix(value, "[")) {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			add("%s is not valid JSON: %v", a.Key, err)
		} else if err := schema.Validate(v); err != nil {
			add("%s is not valid: %v", a.Key, err)
		}
	}
}

func globalAttribute(name string) bool {
	return slices.Contains(globalAttributes, name) || strings.HasPrefix(name, "data-") ||
		strings.HasPrefix(name, "aria-") || strings.HasPrefix(name, "on")
}

// Markdown is the catalog for the app skill: one line for each element and each view type.
func (c *ViewCatalog) Markdown() []byte {
	var b strings.Builder
	b.WriteString("# The kit catalog\n\nTrebi makes this file from the page library. Load the kit with `<script type=\"module\" src=\"/_t/app@1/index.js\"></script>`.\n\n## Elements\n\n")
	for _, e := range c.listing.Elements {
		var tag strings.Builder
		tag.WriteString("<" + e.Tag)
		for _, name := range slices.Sorted(maps.Keys(e.Example)) {
			quote := `"`
			if strings.Contains(e.Example[name], quote) {
				quote = "'"
			}
			fmt.Fprintf(&tag, " %s=%s%s%s", name, quote, e.Example[name], quote)
		}
		tag.WriteString(">")
		fmt.Fprintf(&b, "- `%s`: %s", e.Tag, e.Summary)
		if names := slices.Sorted(maps.Keys(e.Attributes)); len(names) > 0 {
			fmt.Fprintf(&b, " Attributes: %s.", strings.Join(names, ", "))
		}
		fmt.Fprintf(&b, " Example: `%s`\n", tag.String())
	}
	b.WriteString("\n## View types\n\nThese go in the `views` list of `trebi.json`. A `module` is a `.js` file under `web/`.\n\n")
	for _, v := range c.listing.Views {
		var example bytes.Buffer
		if err := json.Compact(&example, v.Example); err != nil {
			example.Reset()
		}
		fmt.Fprintf(&b, "- `%s`: %s Keys: %s. Example: `%s`\n", v.Type, v.Summary, strings.Join(slices.Sorted(maps.Keys(v.Keys)), ", "),
			strings.Replace(example.String(), `"module":"`, `"module":"`+viewsFolder, 1))
	}
	return []byte(b.String())
}

func (c *ViewCatalog) checkPage(file string, page []byte) []core.FieldError {
	var errs []core.FieldError
	z := html.NewTokenizer(bytes.NewReader(page))
	line := 1
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		at := line
		line += bytes.Count(z.Raw(), []byte("\n"))
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		if !strings.HasPrefix(t.Data, "t-") || slices.Contains(plainTags, t.Data) {
			continue
		}
		add := func(format string, args ...any) {
			errs = append(errs, core.FieldError{Field: file, Message: fmt.Sprintf("<%s> line %d: ", t.Data, at) + fmt.Sprintf(format, args...)})
		}
		element, ok := c.elements[t.Data]
		if !ok {
			add("is not an element of the kit")
			continue
		}
		element.check(t.Attr, add)
	}
	return errs
}
