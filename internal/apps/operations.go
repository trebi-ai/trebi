package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/routing"
)

// Operation is one thing that an app can do. Method and Path are set for the kind api only, and the AI never sees them.
type Operation struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Title       string          `json:"title"`
	Description string          `json:"description,omitempty"`
	Effect      string          `json:"effect"`
	Input       json.RawMessage `json:"input,omitempty"`
	Output      json.RawMessage `json:"output,omitempty"`
	Method      string          `json:"method,omitempty"`
	Path        string          `json:"path,omitempty"`
}

// Operations lists what an app can do: its records, the routes of its service, its tools, and the actions of the open page.
type Operations struct{ apps appReader }

// The kinds of an operation.
const (
	KindRecord = "record"
	KindAPI    = "api"
	KindTool   = "tool"
	KindPage   = "page"
)

// The effects of an operation. A page action has view.
const (
	EffectRead        = "read"
	EffectWrite       = "write"
	EffectDestructive = "destructive"
	EffectView        = "view"
)

// Limits of api.json.
const (
	apiFile          = "api.json"
	maxAPIBytes      = 256 << 10
	maxAPIOperations = 200
	nearOperations   = 3
)

var (
	// ErrNoOperation is an id that the app does not have.
	ErrNoOperation = errors.New("the app has no such operation")

	operationIDRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	openAPIRE     = regexp.MustCompile(`^3\.1\.[0-9]+$`)
	apiMethods    = []string{"get", "put", "post", "delete", "patch"} //nolint:gochecknoglobals // read-only: the methods of api.json
)

// NewOperations makes the operation lists of the apps.
func NewOperations(apps appReader) *Operations { return &Operations{apps: apps} }

// List gives the operations of the app: the records, the routes of the installed version, the tools, then the actions of page. Each kind is sorted by id. Errors: artifacts.ErrNotFound, *artifacts.InvalidError when api.json does not parse.
func (o *Operations) List(ctx context.Context, artifactID string, page []core.PageAction) ([]Operation, error) {
	a, err := o.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	api, err := versionAPI(artifactID, a.InstalledVersion)
	if err != nil {
		return nil, err
	}
	actions := make([]Operation, 0, len(page))
	for _, p := range page {
		actions = append(actions, Operation{ID: "page." + p.Name, Kind: KindPage, Title: p.Title, Description: p.Description, Effect: EffectView, Input: p.Input})
	}
	var out []Operation
	for _, kind := range [][]Operation{recordOperations(a.Manifest.Records), api, a.Manifest.toolOperations(), actions} {
		slices.SortFunc(kind, func(x, y Operation) int { return cmp.Compare(x.ID, y.ID) })
		out = append(out, kind...)
	}
	return out, nil
}

// Get gives one stored operation of the app. Errors: ErrNoOperation with the closest ids, and the errors of List.
func (o *Operations) Get(ctx context.Context, artifactID, id string) (Operation, error) {
	all, err := o.List(ctx, artifactID, nil)
	if err != nil {
		return Operation{}, err
	}
	ids := make([]string, len(all))
	for i, op := range all {
		if op.ID == id {
			return op, nil
		}
		ids[i] = op.ID
	}
	slices.SortStableFunc(ids, func(x, y string) int { return cmp.Compare(routing.EditDistance(x, id), routing.EditDistance(y, id)) })
	err = fmt.Errorf("%w: %q", ErrNoOperation, id)
	if len(ids) > 0 {
		err = fmt.Errorf("%w; the closest are %s", err, strings.Join(ids[:min(len(ids), nearOperations)], ", "))
	}
	return Operation{}, err
}

// checkAPI checks api.json of an app with a service.
func (m Manifest) checkAPI(fsys fs.FS) []core.FieldError {
	if m.Service == nil {
		return nil
	}
	f, err := fsys.Open(apiFile)
	if err != nil {
		return []core.FieldError{{Field: apiFile, Message: "is missing. Run `trebi app spec <dir>`."}}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxAPIBytes+1))
	if err != nil {
		return []core.FieldError{{Field: apiFile, Message: err.Error()}}
	}
	_, errs := ParseAPI(raw)
	return errs
}

func (m Manifest) toolOperations() []Operation {
	out := make([]Operation, 0, len(m.Tools))
	for _, t := range m.Tools {
		input := t.Input
		if !isSet(input) {
			input = json.RawMessage(`{"type":"object"}`)
		}
		out = append(out, Operation{ID: "tool." + t.Name, Kind: KindTool, Title: t.Name, Description: t.Description, Effect: cmp.Or(t.Effect, EffectWrite), Input: input})
	}
	return out
}

// jsonObject is a JSON Schema or a part of one.
type jsonObject = map[string]any

// ParseAPI reads the subset of OpenAPI 3.1 that api.json holds, and gives the routes that are not hidden. Each fault is one FieldError on api.json:<path>.<method>.<field>.
func ParseAPI(raw []byte) ([]Operation, []core.FieldError) {
	var errs []core.FieldError
	add := func(at, format string, args ...any) {
		field := apiFile
		if at != "" {
			field += ":" + at
		}
		errs = append(errs, core.FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if len(raw) > maxAPIBytes {
		add("", "must be at most 256 KiB")
		return nil, errs
	}
	var doc apiDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		add("", "is not valid: %v", err)
		return nil, errs
	}
	for _, f := range doc.faults() {
		add(f.Field, "%s", f.Message)
	}
	var out []Operation
	seen := map[string]bool{}
	count := 0
	for _, path := range slices.Sorted(maps.Keys(doc.Paths)) {
		if !strings.HasPrefix(path, "/") {
			add(path, "must start with /")
		}
		for _, method := range slices.Sorted(maps.Keys(doc.Paths[path])) {
			at := path + "." + method
			if !slices.Contains(apiMethods, method) {
				add(at, "is not a method that api.json admits")
				continue
			}
			count++
			var op apiOperation
			if err := json.Unmarshal(doc.Paths[path][method], &op); err != nil {
				add(at, "is not valid: %v", err)
				continue
			}
			if seen[op.OperationID] {
				add(at+".operationId", "%q is there twice", op.OperationID)
			}
			seen[op.OperationID] = true
			for _, f := range op.faults(doc.Paths[path][method]) {
				add(at+"."+f.Field, "%s", f.Message)
			}
			if op.Hidden == "" {
				out = append(out, op.operation(method, path))
			}
		}
	}
	if count > maxAPIOperations {
		add("paths", "holds %d operations; the limit is %d", count, maxAPIOperations)
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// apiDocument is api.json.
type apiDocument struct {
	OpenAPI    string                                `json:"openapi"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components jsonObject                            `json:"components"`
}

// faults checks the head of the document. Each Field is the name of a key.
func (d apiDocument) faults() []core.FieldError {
	var errs []core.FieldError
	if !openAPIRE.MatchString(d.OpenAPI) {
		errs = append(errs, core.FieldError{Field: "openapi", Message: "must be 3.1.0"})
	}
	if d.Paths == nil {
		errs = append(errs, core.FieldError{Field: "paths", Message: "is required"})
	}
	if d.Components["securitySchemes"] != nil {
		errs = append(errs, core.FieldError{Field: "components.securitySchemes", Message: "is not admitted"})
	}
	return errs
}

// apiOperation is one method of a path of api.json.
type apiOperation struct {
	OperationID string `json:"operationId"`
	Summary     string `json:"summary"`
	Description string `json:"description"`
	Effect      string `json:"x-trebi-effect"`
	Hidden      string `json:"x-trebi-hidden"`
	Parameters  []struct {
		Name        string     `json:"name"`
		In          string     `json:"in"`
		Required    bool       `json:"required"`
		Description string     `json:"description"`
		Schema      jsonObject `json:"schema"`
	} `json:"parameters"`
	RequestBody *apiMessage           `json:"requestBody"`
	Responses   map[string]apiMessage `json:"responses"`
}

// apiMessage is a request body or a response.
type apiMessage struct {
	Content map[string]struct {
		Schema json.RawMessage `json:"schema"`
	} `json:"content"`
}

// faults checks one method. Each Field is the name of a field of the method.
func (op apiOperation) faults(raw json.RawMessage) []core.FieldError {
	var errs []core.FieldError
	add := func(field, format string, args ...any) {
		errs = append(errs, core.FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if !operationIDRE.MatchString(op.OperationID) {
		add("operationId", "%q must match %s", op.OperationID, operationIDRE)
	}
	if strings.TrimSpace(op.Summary) == "" {
		add("summary", "is required")
	}
	if e := op.Effect; e != "" && e != EffectRead && e != EffectWrite && e != EffectDestructive {
		add("x-trebi-effect", "%q must be %s, %s, or %s", e, EffectRead, EffectWrite, EffectDestructive)
	}
	for _, p := range op.Parameters {
		if p.Name == "" || p.In != "path" && p.In != "query" {
			add("parameters", "%q must have a name, and be in the path or the query", p.Name)
		}
	}
	if op.RequestBody != nil {
		if _, ok := op.RequestBody.Content["application/json"]; !ok || len(op.RequestBody.Content) != 1 {
			add("requestBody", "must be application/json only")
		}
	}
	var tree any
	_ = json.Unmarshal(raw, &tree) // the caller parsed the same bytes
	if holdsRef(tree) {
		add("$ref", "is not admitted; put the schema in place")
	}
	return errs
}

// operation gives the operation of a method and a path. Its input is one object: the parameters and the fields of the body.
func (op apiOperation) operation(method, path string) Operation {
	effect := EffectWrite
	switch method {
	case "get":
		effect = EffectRead
	case "delete":
		effect = EffectDestructive
	}
	out := Operation{ID: KindAPI + "." + op.OperationID, Kind: KindAPI, Title: op.Summary, Description: op.Description,
		Effect: cmp.Or(op.Effect, effect), Method: strings.ToUpper(method), Path: path,
		Output: op.Responses["200"].Content["application/json"].Schema}
	var body json.RawMessage
	if op.RequestBody != nil {
		body = op.RequestBody.Content["application/json"].Schema
	}
	if len(op.Parameters) == 0 {
		if out.Input = body; body == nil {
			out.Input = json.RawMessage(`{"type":"object"}`)
		}
		return out
	}
	props, required := jsonObject{}, []string{}
	if body != nil {
		var b struct {
			Type       string     `json:"type"`
			Properties jsonObject `json:"properties"`
			Required   []string   `json:"required"`
		}
		if json.Unmarshal(body, &b) == nil && b.Type == "object" {
			maps.Copy(props, b.Properties)
			required = b.Required
		} else {
			props["body"], required = body, []string{"body"}
		}
	}
	for _, p := range op.Parameters {
		s := maps.Clone(p.Schema)
		if s == nil {
			s = jsonObject{}
		}
		if p.Description != "" {
			s["description"] = p.Description
		}
		props[p.Name] = s
		if p.Required {
			required = append(required, p.Name)
		}
	}
	out.Input = objectSchema(props, required...)
	return out
}

// CanonicalAPI gives raw with sorted keys and no white space, for a compare.
func CanonicalAPI(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return json.Marshal(v)
}

// ChangedOperations gives the sorted operationId of each route that differs between two api.json documents. A document that does not parse has none.
func ChangedOperations(was, now []byte) []string {
	routes := func(raw []byte) map[string]string {
		var doc struct {
			Paths map[string]map[string]any `json:"paths"`
		}
		_ = json.Unmarshal(raw, &doc) // no paths
		out := map[string]string{}
		for path, item := range doc.Paths {
			for method, v := range item {
				if op, ok := v.(jsonObject); ok {
					id, _ := op["operationId"].(string)
					text, _ := json.Marshal([]any{path, method, op}) // parsed JSON marshals
					out[cmp.Or(id, method+" "+path)] = string(text)
				}
			}
		}
		return out
	}
	a, b := routes(was), routes(now)
	var out []string
	for id := range a {
		if a[id] != b[id] {
			out = append(out, id)
		}
	}
	for id := range b {
		if _, ok := a[id]; !ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// recordOperations gives the six operations of each record type.
func recordOperations(spec records.Spec) []Operation {
	var out []Operation
	text := jsonObject{"type": "string"}
	texts := func(description string) jsonObject {
		return jsonObject{"type": "array", "items": text, "description": description}
	}
	for _, t := range spec.Types() {
		fields := jsonObject{}
		var required []string
		for _, f := range t.Fields {
			fields[f.Name] = fieldSchema(f)
			if f.Required && f.Default == nil {
				required = append(required, f.Name)
			}
		}
		where := texts("Filters, each field:op:value")
		q := jsonObject{"type": "string", "description": "A text in the text fields"}
		limit := jsonObject{"type": "integer"}
		revision := jsonObject{"type": "integer", "description": "Fail when the record is not at this revision"}
		values := func(required []string) json.RawMessage { return objectSchema(fields, required...) }
		add := func(verb, title, effect string, props jsonObject, required ...string) {
			out = append(out, Operation{ID: KindRecord + "." + t.Name + "." + verb, Kind: KindRecord,
				Title: fmt.Sprintf(title, t.Label), Effect: effect, Input: objectSchema(props, required...)})
		}
		add("list", "List %s records", EffectRead, jsonObject{"where": where, "q": q, "limit": limit,
			"sort":   jsonObject{"type": "string", "description": "Fields split by commas; -field sorts from high to low"},
			"cursor": text, "count": jsonObject{"type": "boolean"}})
		add("get", "Get %s record", EffectRead, jsonObject{"id": text}, "id")
		add("aggregate", "Total %s records", EffectRead, jsonObject{"where": where, "q": q, "limit": limit,
			"group": texts("A field, or field:day|week|month|year"), "measure": texts("count, sum(f), avg(f), min(f), or max(f)")})
		add("add", "Add %s record", EffectWrite, jsonObject{"id": text, "fields": values(required)}, "fields")
		add("change", "Change %s record", EffectWrite, jsonObject{"id": text, "fields": values(nil), "if_revision": revision}, "id", "fields")
		add("remove", "Remove %s record", EffectDestructive, jsonObject{"id": text, "if_revision": revision}, "id")
	}
	return out
}

// fieldNote says what the value of a field is when the schema does not.
func fieldNote(f records.Field) string {
	switch f.Type {
	case records.FieldNumber, records.FieldMoney:
		return cmp.Or(f.Currency, f.Unit)
	case records.FieldDuration:
		return "A duration, such as 90, 45m, 1h30m, or 2d"
	case records.FieldLink:
		return "The id of a " + f.To + " record"
	case records.FieldImage, records.FieldFile:
		return "A file path under files/"
	case records.FieldRepeat:
		return "A repeat rule, such as FREQ=MONTHLY;INTERVAL=6"
	}
	return ""
}

func fieldSchema(f records.Field) jsonObject {
	s := jsonObject{"type": "string"}
	note := fieldNote(f)
	switch f.Type {
	case records.FieldNumber, records.FieldMoney:
		s["type"] = "number"
		if f.Min != nil {
			s["minimum"] = *f.Min
		}
		if f.Max != nil {
			s["maximum"] = *f.Max
		}
	case records.FieldYesNo:
		s["type"] = "boolean"
	case records.FieldText, records.FieldLongText:
		if f.MaxRunes > 0 {
			s["maxLength"] = f.MaxRunes
		}
	case records.FieldDate:
		s["format"] = "date"
	case records.FieldDatetime:
		s["format"] = "date-time"
	case records.FieldChoice:
		s["enum"] = f.Options
	case records.FieldTags:
		items := jsonObject{"type": "string"}
		if len(f.Options) > 0 {
			items["enum"] = f.Options
		}
		s["type"], s["items"] = "array", items
	}
	if d := strings.Join(slices.DeleteFunc([]string{f.Label, f.Help, note}, func(v string) bool { return v == "" }), ". "); d != "" {
		s["description"] = d
	}
	return s
}

// versionAPI gives the routes of api.json of the installed folder of version n. A version with no folder or no file has none.
func versionAPI(artifactID string, n int) ([]Operation, error) {
	raw, err := os.ReadFile(filepath.Join(home.AppVersionDir(artifactID, n), apiFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ops, errs := ParseAPI(raw)
	if len(errs) > 0 {
		return nil, &artifacts.InvalidError{Fields: errs}
	}
	return ops, nil
}

func objectSchema(props jsonObject, required ...string) json.RawMessage {
	s := jsonObject{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	raw, _ := json.Marshal(s) // parts of parsed JSON marshal
	return raw
}

func holdsRef(v any) bool {
	switch x := v.(type) {
	case jsonObject:
		if _, ok := x["$ref"]; ok {
			return true
		}
		for _, item := range x {
			if holdsRef(item) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(x, holdsRef)
	}
	return false
}
