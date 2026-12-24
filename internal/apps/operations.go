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
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/routing"
)

// Operation is one thing that an app can do. Method and Path are set for the kind api only, and the AI never sees them. Hidden says why only the page of the app uses it, and is empty when agents can use it. Missing names the details that it does not have: description, input, input.<name>, and output.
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
	Hidden      string          `json:"hidden,omitempty"`
	Missing     []string        `json:"missing,omitempty"`
	wholeBody   bool            // the field body of the input is the body of the request
}

// Operations lists what an app can do: its records, the routes of its service, its tools, and the actions of the open page.
type Operations struct {
	apps appReader
	svc  *Service // nil: the lists only
	back backends // nil: no service runs
}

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
	operationsPage   = 50
)

// Limits of a call.
const (
	apiCallTime   = 30 * time.Second
	toolCallTime  = time.Minute
	maxCallOutput = 64 << 10
	maxToolStdout = 1 << 20
	maxErrorBody  = 4 << 10
)

const (
	chatActor   = "chat"
	ownerViewer = "owner"
	// The header of a call to a service that names the caller.
	callerHeader = trebiHeaders + "Caller"
)

var (
	// ErrNoOperation is an id that the app does not have.
	ErrNoOperation = errors.New("the app has no such operation")

	operationIDRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	openAPIRE     = regexp.MustCompile(`^3\.1\.[0-9]+$`)
	apiMethods    = []string{"get", "put", "post", "delete", "patch"} //nolint:gochecknoglobals // read-only: the methods of api.json
)

// NewOperations makes the operation lists of the apps. Service.Operations gives one that can also call them.
func NewOperations(apps appReader) *Operations { return &Operations{apps: apps} }

// Operations gives the operations of the apps of s, with their calls.
func (s *Service) Operations() *Operations {
	o := &Operations{apps: s, svc: s}
	if s.sup != nil {
		o.back = s.sup
	}
	return o
}

// Search gives one page of the operations of the app that hold each word of q in the id, the title, or the description. An empty kind is each kind. The items have no schema and no route. cursor is the id of the last item of the page before. Errors: those of List, *artifacts.InvalidError on the field cursor.
func (o *Operations) Search(ctx context.Context, artifactID, q, kind, cursor string, page []core.PageAction) ([]Operation, string, error) {
	all, err := o.List(ctx, artifactID, page)
	if err != nil {
		return nil, "", err
	}
	words := strings.Fields(strings.ToLower(q))
	found := []Operation{}
	for _, op := range all {
		text := strings.ToLower(op.ID + " " + op.Title + " " + op.Description)
		if (kind == "" || op.Kind == kind) && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
			op.Input, op.Output, op.Method, op.Path = nil, nil, "", ""
			found = append(found, op)
		}
	}
	if cursor != "" {
		i := slices.IndexFunc(found, func(op Operation) bool { return op.ID == cursor })
		if i < 0 {
			return nil, "", &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "cursor", Message: "is not a cursor of this list"}}}
		}
		found = found[i+1:]
	}
	if len(found) > operationsPage {
		return found[:operationsPage], found[operationsPage-1].ID, nil
	}
	return found, "", nil
}

// List gives the operations of the app that agents can use: those of All that are not hidden, then the actions of page. Errors: those of All.
func (o *Operations) List(ctx context.Context, artifactID string, page []core.PageAction) ([]Operation, error) {
	all, err := o.All(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	out := usable(all)
	for i := range out {
		if !isSet(out[i].Input) {
			out[i].Input = json.RawMessage(`{"type":"object"}`)
		}
	}
	actions := make([]Operation, 0, len(page))
	for _, p := range page {
		actions = append(actions, Operation{ID: "page." + p.Name, Kind: KindPage, Title: p.Title, Description: p.Description, Effect: EffectView, Input: p.Input})
	}
	sortByID(actions)
	return append(out, actions...), nil
}

// All gives each endpoint of the app with its missing details, also the hidden ones: the records, the routes of the installed version, then the tools. Each kind is sorted by id. Errors: artifacts.ErrNotFound, *artifacts.InvalidError when api.json does not parse.
func (o *Operations) All(ctx context.Context, artifactID string) ([]Operation, error) {
	a, err := o.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	api, err := versionRoutes(artifactID, a.InstalledVersion)
	if err != nil {
		return nil, err
	}
	out := []Operation{}
	for _, kind := range [][]Operation{recordOperations(a.Manifest.Records), api, a.Manifest.toolOperations()} {
		sortByID(kind)
		out = append(out, kind...)
	}
	for i := range out {
		out[i].Missing = out[i].gaps()
	}
	return out, nil
}

func sortByID(ops []Operation) {
	slices.SortFunc(ops, func(x, y Operation) int { return cmp.Compare(x.ID, y.ID) })
}

// usable drops the hidden operations of ops.
func usable(ops []Operation) []Operation {
	return slices.DeleteFunc(ops, func(op Operation) bool { return op.Hidden != "" })
}

// gaps gives the keys of the details that an agent needs and that op does not have. A hidden operation needs none.
func (op Operation) gaps() []string {
	if op.Hidden != "" {
		return nil
	}
	var out []string
	if strings.TrimSpace(op.Description) == "" {
		out = append(out, "description")
	}
	in := parseSchema(op.Input)
	switch {
	case in.Properties != nil:
		for _, name := range slices.Sorted(maps.Keys(in.Properties)) {
			if parseSchema(in.Properties[name]).Description == "" {
				out = append(out, "input."+name)
			}
		}
	case in.Type == "object" || in.Description == "":
		out = append(out, "input")
	}
	if !parseSchema(op.Output).describes() {
		out = append(out, "output")
	}
	return out
}

// schemaHead is the part of a JSON Schema that says what a value is.
type schemaHead struct {
	Type        any                        `json:"type"` // a text or a list of texts
	Description string                     `json:"description"`
	Properties  map[string]json.RawMessage `json:"properties"`
	Items       json.RawMessage            `json:"items"`
	Values      any                        `json:"additionalProperties"`
}

// parseSchema reads raw. A schema that is absent or is not an object has no head.
func parseSchema(raw json.RawMessage) schemaHead {
	var h schemaHead
	if json.Unmarshal(raw, &h) != nil {
		return schemaHead{}
	}
	h.Description = strings.TrimSpace(h.Description)
	return h
}

// describes reports whether an output of the schema h is known: an object has properties, the items of a list are described, and another value or a map has a text.
func (h schemaHead) describes() bool {
	_, isMap := h.Values.(jsonObject)
	switch {
	case len(h.Properties) > 0:
		return true
	case h.Type == "array":
		return parseSchema(h.Items).describes()
	case h.Type == "object" && !isMap:
		return false
	}
	return h.Description != ""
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

// ErrServiceDown is a call of a service that does not run or does not answer.
var ErrServiceDown = errors.New("the service of the app does not answer")

var pathParamRE = regexp.MustCompile(`\{([^{}/]+)\}`)

// InputError is an input that does not fit the operation. Schema is the input schema of the operation.
type InputError struct {
	Operation string
	Schema    json.RawMessage
	Err       error
}

func (e *InputError) Error() string {
	return fmt.Sprintf("the input of %s does not fit: %v", e.Operation, e.Err)
}

func (e *InputError) Unwrap() error { return e.Err }

// OperationError is the failure of the app itself. Status is the HTTP status of its service, or 0 for a tool.
type OperationError struct {
	Status int
	Body   string
}

func (e *OperationError) Error() string {
	if e.Status == 0 {
		return "the tool of the app failed: " + e.Body
	}
	return fmt.Sprintf("the app answered %d: %s", e.Status, e.Body)
}

// refusal is a call that the caller cannot make. It matches ErrNotAllowed.
type refusal string

func (r refusal) Error() string        { return string(r) }
func (r refusal) Is(target error) bool { return target == ErrNotAllowed }

// Call runs one operation of an app for c, and gives its output as JSON. An output over 64 KiB is cut, with a note. A destructive call of a run or of a chat needs that a person allowed it. Errors: ErrNoOperation, *InputError, ErrNotAllowed, ErrNeedsApproval, ErrApprovalDenied, *OperationError, ErrServiceDown, the end of ctx, and the errors of Records and of ToolLaunch.
func (o *Operations) Call(ctx context.Context, artifactID, id string, input json.RawMessage, c Caller) (json.RawMessage, error) {
	op, err := o.Get(ctx, artifactID, id)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(input)) == 0 || string(bytes.TrimSpace(input)) == "null" {
		input = json.RawMessage("{}")
	}
	if err := op.checkInput(input); err != nil {
		return nil, err
	}
	a, err := o.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	actor, err := o.allow(ctx, a, op, c)
	if err != nil {
		return nil, err
	}
	ctx = WithTrace(ctx, cmp.Or(c.Trace, TraceFrom(ctx), NewTrace()))
	var out []byte
	switch op.Kind {
	case KindRecord:
		out, err = o.callRecord(ctx, a, op, input, c)
	case KindAPI:
		out, err = o.callAPI(ctx, a, op, input, c, actor)
	case KindTool:
		out, err = o.callTool(ctx, a, op, input, c)
	}
	if err != nil {
		return nil, err
	}
	// The records add their own row of the activity.
	if op.Kind != KindRecord && op.Effect != EffectRead && !c.Person {
		o.noteCall(ctx, artifactID, op, actor, c.Thread)
	}
	return cutOutput(out), nil
}

// noteCall adds the row of a change to the activity. The call is done, so a failed row does not fail it.
func (o *Operations) noteCall(ctx context.Context, artifactID string, op Operation, actor, thread string) {
	attrs := map[string]any{"agent": actor, "operation": op.ID}
	if thread != "" {
		attrs["thread"] = thread
	}
	if err := o.svc.RecordActivity(context.WithoutCancel(ctx), artifactID,
		Activity{Kind: ActivityOperation, Actor: actor, Text: "Called " + op.Title}, attrs); err != nil {
		o.svc.log.WarnContext(ctx, "app operation activity", "artifact_id", artifactID, "err", err)
	}
}

// checkInput checks input against the input schema of op.
func (op Operation) checkInput(input json.RawMessage) error {
	fail := func(err error) error { return &InputError{Operation: op.ID, Schema: op.Input, Err: err} }
	var v any
	if err := json.Unmarshal(input, &v); err != nil {
		return fail(err)
	}
	// A null removes a value of a record, and the field schemas do not admit it.
	if m, ok := v.(jsonObject); ok && op.Kind == KindRecord && strings.HasSuffix(op.ID, ".change") {
		if fields, ok := m["fields"].(jsonObject); ok {
			maps.DeleteFunc(fields, func(_ string, x any) bool { return x == nil })
		}
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(op.Input, &schema); err != nil {
		return fmt.Errorf("the schema of %s: %w", op.ID, err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return fmt.Errorf("the schema of %s: %w", op.ID, err)
	}
	if err := resolved.Validate(v); err != nil {
		return fail(err)
	}
	return nil
}

// allow checks that c may run op, and gives the actor of the call.
func (o *Operations) allow(ctx context.Context, a App, op Operation, c Caller) (string, error) {
	if op.Effect != EffectRead {
		if c.remote() {
			return "", refusal("a person on the private network can only read the data of this app")
		}
	}
	if c.Chat {
		tools := ChatToolsNone
		if spec := a.Manifest.Capabilities.Chat; spec != nil {
			tools = cmp.Or(spec.Tools, ChatToolsNone)
		}
		if tools == ChatToolsNone || tools == ChatToolsRead && op.Effect != EffectRead {
			return "", refusal("the chat of this app cannot do " + op.Title)
		}
	}
	actor, err := o.svc.actor(ctx, a, c)
	if err != nil {
		return "", err
	}
	if op.Effect == EffectDestructive && c.needsDeleteGrant() && o.svc.approvals != nil {
		if err := o.svc.approvals.Check(ctx, a.ArtifactID, Needs{Destructive: []string{op.ID}}); err != nil {
			return "", err
		}
	}
	return actor, nil
}

func (o *Operations) callRecord(ctx context.Context, a App, op Operation, input json.RawMessage, c Caller) ([]byte, error) {
	r := o.svc.records
	if r == nil {
		return nil, fmt.Errorf("%w: the records of the apps", artifacts.ErrUnavailable)
	}
	var fields map[string]json.RawMessage
	var w core.RecordWrite
	if err := errors.Join(json.Unmarshal(input, &fields), json.Unmarshal(input, &w)); err != nil {
		return nil, &InputError{Operation: op.ID, Schema: op.Input, Err: err}
	}
	parts := strings.Split(op.ID, ".") // record.<type>.<verb>
	typ, who := parts[1], RecordActor{Caller: c}
	if raw, ok := fields["as"]; ok {
		who.As = textOf(raw)
	}
	var out any
	var err error
	switch parts[2] {
	case "list":
		var q records.Query
		v := queryOf(fields)
		if v.Get("count") == "true" {
			v.Set("count", "1") // the form of the query
		} else {
			v.Del("count")
		}
		if q, err = records.ParseQuery(v); err == nil {
			out, err = r.List(ctx, a.ArtifactID, typ, q, who)
		}
	case "aggregate":
		var q records.AggQuery
		if q, err = records.ParseAggQuery(queryOf(fields)); err == nil {
			out, err = r.Aggregate(ctx, a.ArtifactID, typ, q, who)
		}
	case "get":
		out, err = r.Get(ctx, a.ArtifactID, typ, w.ID, who)
	case "add":
		out, err = r.Add(ctx, a.ArtifactID, typ, w, who)
	case "change":
		id := w.ID
		w.ID = ""
		out, err = r.Change(ctx, a.ArtifactID, typ, id, w, who)
	case "remove":
		out, err = r.Remove(ctx, a.ArtifactID, typ, w.ID, w.IfRevision, who)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (o *Operations) callAPI(ctx context.Context, a App, op Operation, input json.RawMessage, c Caller, actor string) ([]byte, error) { //nolint:gocyclo // one call: its headers and its faults
	if o.back == nil {
		return nil, ErrServiceDown
	}
	path, body, err := op.request(input)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, apiCallTime)
	defer cancel()
	// down gives the end of ctx, or else why the service does not answer.
	down := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", ErrServiceDown, err)
	}
	addr, release, err := o.back.Acquire(callCtx, a.ArtifactID)
	if errors.Is(err, ErrNeedsApproval) {
		return nil, err
	}
	if err != nil {
		return nil, down(err)
	}
	defer release()
	req, err := http.NewRequestWithContext(callCtx, op.Method, "http://"+addr+appsPrefix+a.Name+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Name != "" {
		req.Header.Set(callerHeader, personActor)
	} else if c.Assistant || c.Person || c.Chat {
		req.Header.Set(callerHeader, actor)
	} else {
		req.Header.Set(callerHeader, "agent:"+actor)
	}
	viewer, err := o.svc.viewers.caller(ctx, a, c)
	if err != nil {
		return nil, err
	}
	for h, value := range viewer.headers() {
		req.Header.Set(h, value)
	}
	req.Header.Set("X-Forwarded-Prefix", appsPrefix+a.Name)
	req.Header.Set(traceHeader, TraceFrom(ctx))
	// A redirect stays an answer: a service cannot send the call to another address.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, down(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(io.LimitReader(res.Body, maxCallOutput+1))
	if err != nil {
		return nil, down(err)
	}
	if res.StatusCode >= http.StatusBadRequest {
		return nil, &OperationError{Status: res.StatusCode, Body: string(out[:min(len(out), maxErrorBody)])}
	}
	return out, nil
}

// request gives the path under the base of the app and the body of a call of a route: the path parameters, then the query for GET and DELETE, else a JSON body.
func (op Operation) request(input json.RawMessage) (string, []byte, error) {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(input, &fields) // nil for an input that is not an object: the body is then the input
	path := op.Path
	for _, m := range pathParamRE.FindAllStringSubmatch(op.Path, -1) {
		v := textOf(fields[m[1]])
		if v == "" || v == "." || v == ".." {
			return "", nil, &InputError{Operation: op.ID, Schema: op.Input, Err: fmt.Errorf("%s needs a value", m[1])}
		}
		path = strings.Replace(path, m[0], url.PathEscape(v), 1)
		delete(fields, m[1])
	}
	switch {
	case op.Method == http.MethodGet || op.Method == http.MethodDelete:
		if q := queryOf(fields).Encode(); q != "" {
			path += "?" + q
		}
		return path, nil, nil
	case op.wholeBody:
		return path, fields["body"], nil
	case fields == nil:
		return path, input, nil
	}
	body, err := json.Marshal(fields)
	return path, body, err
}

// callTool runs a tool of an app in Trebi, with the input on stdin. The lines of its stdout that are notes go to the activity, and the rest is the output.
func (o *Operations) callTool(ctx context.Context, a App, op Operation, input json.RawMessage, c Caller) ([]byte, error) { //nolint:gocyclo // one check for each refusal
	name := strings.TrimPrefix(op.ID, KindTool+".")
	// A tool sees all data of its app, so it cannot act as one person.
	if c.Name != "" && a.Manifest.Records.EachPerson() {
		return nil, refusal("only the owner of this machine can do " + op.Title)
	}
	launch, used, err := o.svc.ToolLaunch(ctx, a.ArtifactID, name, c)
	if err != nil {
		return nil, err
	}
	defer o.svc.sup.tokens.Revoke(launch.Env["TREBI_APP_TOKEN"])
	rec, _ := o.svc.launches.take(launch.LaunchID, a.ArtifactID, name, time.Now()) // no CLI reports the end
	callCtx, cancel := context.WithTimeout(ctx, toolCallTime)
	defer cancel()
	cmd, stdout, stderr, err := procgroup.Command{Args: launch.Argv, Dir: launch.Dir, Env: launch.Environ(os.Environ()), Stdin: bytes.NewReader(input)}.Start(callCtx)
	if err != nil {
		return nil, &OperationError{Body: err.Error()}
	}
	var errOut []byte
	var wg sync.WaitGroup
	wg.Go(func() {
		errOut, _ = io.ReadAll(io.LimitReader(stderr, maxErrorBody)) // the exit code tells of a failure
		_, _ = io.Copy(io.Discard, stderr)
	})
	out, readErr := io.ReadAll(io.LimitReader(stdout, maxToolStdout))
	_, _ = io.Copy(io.Discard, stdout)
	wg.Wait()
	err = errors.Join(cmd.Wait(), readErr)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	secret := redact.New(used)
	out, errOut = secret.Bytes(out), secret.Bytes(errOut)
	var rest, notes []string
	for _, line := range strings.Split(string(out), "\n") {
		var n struct {
			Activity string `json:"activity"`
		}
		if json.Unmarshal([]byte(line), &n) == nil && n.Activity != "" {
			notes = append(notes, n.Activity)
			continue
		}
		rest = append(rest, line)
	}
	if err := o.svc.addNotes(ctx, a.ArtifactID, name, rec, notes); err != nil {
		o.svc.log.WarnContext(ctx, "app tool notes", "artifact_id", a.ArtifactID, "err", err)
	}
	out = []byte(strings.TrimSpace(strings.Join(rest, "\n")))
	if err != nil {
		if callCtx.Err() != nil {
			err = fmt.Errorf("it did not end in %s", toolCallTime)
		}
		body := cmp.Or(strings.TrimSpace(string(errOut)), string(out), err.Error())
		return nil, &OperationError{Body: body[:min(len(body), maxErrorBody)]}
	}
	return out, nil
}

// checkAPI checks api.json of an app with a service.
func (m Manifest) checkAPI(fsys fs.FS) []core.FieldError {
	_, errs := m.bundleRoutes(fsys)
	return errs
}

// bundleRoutes gives the routes of api.json of the bundle. An app with no service has none.
func (m Manifest) bundleRoutes(fsys fs.FS) ([]Operation, []core.FieldError) {
	if m.Service == nil {
		return nil, nil
	}
	f, err := fsys.Open(apiFile)
	if err != nil {
		return nil, []core.FieldError{{Field: apiFile, Message: "is missing. Run `trebi app spec <dir>`."}}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxAPIBytes+1))
	if err != nil {
		return nil, []core.FieldError{{Field: apiFile, Message: err.Error()}}
	}
	return ParseAPI(raw)
}

func (m Manifest) toolOperations() []Operation {
	out := make([]Operation, 0, len(m.Tools))
	for _, t := range m.Tools {
		out = append(out, Operation{ID: "tool." + t.Name, Kind: KindTool, Title: t.Name, Description: t.Description, Effect: cmp.Or(t.Effect, EffectWrite),
			Input: t.Input, Output: t.Output})
	}
	return out
}

// jsonObject is a JSON Schema or a part of one.
type jsonObject = map[string]any

// ParseAPI reads the subset of OpenAPI 3.1 that api.json holds, and gives its routes, also the hidden ones. Each fault is one FieldError on api.json:<path>.<method>.<field>.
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
			out = append(out, op.operation(method, path))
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
	OperationID string  `json:"operationId"`
	Summary     string  `json:"summary"`
	Description string  `json:"description"`
	Effect      string  `json:"x-trebi-effect"`
	Hidden      *string `json:"x-trebi-hidden"`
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
	if op.Hidden != nil && strings.TrimSpace(*op.Hidden) == "" {
		add("x-trebi-hidden", "must say why only the page uses the route")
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
	if op.Hidden != nil {
		out.Hidden = *op.Hidden
	}
	var body json.RawMessage
	if op.RequestBody != nil {
		body = op.RequestBody.Content["application/json"].Schema
	}
	if len(op.Parameters) == 0 {
		if out.Input = body; body == nil {
			out.Input = objectSchema(jsonObject{})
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
			out.wholeBody = true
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
	typed := func(typ, description string) jsonObject {
		return jsonObject{"type": typ, "description": description}
	}
	texts := func(description string) jsonObject {
		return jsonObject{"type": "array", "items": jsonObject{"type": "string"}, "description": description}
	}
	id := typed("string", "The id of the record")
	item := jsonObject{"id": id, "type": typed("string", "The type of the record"), "revision": typed("integer", "It grows with each change"),
		"created_at": typed("string", "An RFC 3339 time"), "updated_at": typed("string", "An RFC 3339 time"),
		"title": typed("string", "The title of the record"), "fields": typed("object", "The value of each field, by name; a duration is in seconds")}
	page := jsonObject{"items": jsonObject{"type": "array", "items": jsonObject{"type": "object", "properties": item}},
		"next_cursor": typed("string", "The cursor of the next page; absent on the last page"),
		"total":       typed("integer", "The number of records that match; only with count")}
	totals := jsonObject{"groups": jsonObject{"type": "array", "items": jsonObject{"type": "object", "properties": jsonObject{
		"key": typed("object", "The value of each group field"), "values": typed("object", "The value of each measure")}}},
		"truncated": typed("boolean", "There are more groups")}
	removed := jsonObject{"id": id, "removed": typed("boolean", "The record is gone")}
	for _, t := range spec.Types() {
		fields := jsonObject{}
		var required []string
		for _, f := range t.Fields {
			fields[f.Name] = fieldSchema(f)
			if f.Required && f.Default == nil {
				required = append(required, f.Name)
			}
		}
		each := t.Scope == records.ScopeEachPerson
		if each {
			fields["owner"] = typed("string", "The person who owns the record")
		}
		where := texts("Filters, each field:op:value")
		q := typed("string", "A text in the text fields")
		revision := typed("integer", "Fail when the record is not at this revision")
		values := typed("object", "The value of each field")
		values["properties"] = fields
		if len(required) > 0 {
			values["required"] = required
		}
		changed := typed("object", "The values to change; null removes a value")
		changed["properties"] = fields
		add := func(verb, title, description, effect string, output, props jsonObject, required ...string) {
			if each {
				props["as"] = typed("string", "The person for whom you act")
			}
			out = append(out, Operation{ID: KindRecord + "." + t.Name + "." + verb, Kind: KindRecord, Title: fmt.Sprintf(title, t.Label),
				Description: description, Effect: effect, Input: objectSchema(props, required...), Output: objectSchema(output)})
		}
		add("list", "List %s records", "Gives one page of the records that match the filters.", EffectRead, page, jsonObject{
			"where": where, "q": q, "limit": typed("integer", "The most records of the page"),
			"sort":   typed("string", "Fields split by commas; -field sorts from high to low"),
			"cursor": typed("string", "next_cursor of the page before"), "count": typed("boolean", "Give the total too")})
		add("get", "Get %s record", "Gives one record by its id.", EffectRead, item, jsonObject{"id": id}, "id")
		add("aggregate", "Total %s records", "Gives counts, sums, averages, and limits of the records that match the filters, by group.", EffectRead, totals, jsonObject{
			"where": where, "q": q, "limit": typed("integer", "The most groups"),
			"group": texts("A field, or field:day|week|month|year"), "measure": texts("count, sum(f), avg(f), min(f), or max(f)")})
		add("add", "Add %s record", "Adds one record and gives it back.", EffectWrite, item, jsonObject{
			"id": typed("string", "The id of the new record; Trebi makes one when it is absent"), "fields": values}, "fields")
		add("change", "Change %s record", "Changes the named fields of one record and gives it back.", EffectWrite, item, jsonObject{
			"id": id, "fields": changed, "if_revision": revision}, "id", "fields")
		add("remove", "Remove %s record", "Deletes one record.", EffectDestructive, removed, jsonObject{"id": id, "if_revision": revision}, "id")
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
	case records.FieldPerson:
		return "The name of a person of the workspace"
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

// versionAPI gives the routes of versionRoutes that are not hidden.
func versionAPI(artifactID string, n int) ([]Operation, error) {
	ops, err := versionRoutes(artifactID, n)
	return usable(ops), err
}

// versionRoutes gives the routes of api.json of the installed folder of version n, also the hidden ones. A version with no folder or no file has none.
func versionRoutes(artifactID string, n int) ([]Operation, error) {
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

// textOf is a JSON value as a path or a query holds it: a string with no quotes.
func textOf(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// queryOf is the fields of an input as a query. A list gives its key once for each item.
func queryOf(fields map[string]json.RawMessage) url.Values {
	q := url.Values{}
	for name, raw := range fields {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			list = []json.RawMessage{raw}
		}
		for _, item := range list {
			if v := textOf(item); v != "null" {
				q.Add(name, v)
			}
		}
	}
	return q
}

// cutOutput makes out one JSON value of at most about 64 KiB.
func cutOutput(out []byte) json.RawMessage {
	var v any
	switch {
	case len(out) == 0:
		return json.RawMessage("null")
	case len(out) > maxCallOutput:
		v = jsonObject{"truncated": true, "note": "The output is longer than 64 KiB and is cut.", "text": strings.ToValidUTF8(string(out[:maxCallOutput]), "")}
	case json.Valid(out):
		return out
	default:
		v = string(out)
	}
	raw, _ := json.Marshal(v) // strings and booleans marshal
	return raw
}
