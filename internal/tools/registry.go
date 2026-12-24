package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/request"
)

// Dispatcher is the seam. api.Server satisfies it via Dispatch.
type Dispatcher interface {
	Dispatch(ctx context.Context, req request.HTTPRequest) (status int, body []byte, err error)
}

// Registry is one catalog plus a dispatcher. MCP and the native loop both
// call through it.
type Registry struct {
	catalog Catalog
	disp    Dispatcher
	native  bool
	// clientFiles lets a call name a file on the machine of the caller.
	clientFiles bool
}

// NewRegistry serves the full catalog. MCP uses this.
func NewRegistry(d Dispatcher) *Registry {
	return &Registry{catalog: NewCatalog(), disp: d}
}

// NewNativeRegistry serves the catalog with the native deny-list:
// system.shutdown (would kill the loop) and config.set of assistant.*
// (the loop editing its own model/key). Everything else is allowed.
func NewNativeRegistry(d Dispatcher) *Registry {
	return &Registry{catalog: NewCatalog(), disp: d, native: true, clientFiles: true}
}

// WithClientFiles lets a secret call read value_file from the local disk. Only
// a registry that runs on the machine of the caller may set it.
func (r *Registry) WithClientFiles() *Registry {
	r.clientFiles = true
	return r
}

// Catalog returns the underlying action table.
func (r *Registry) Catalog() Catalog { return r.catalog }

// ToolDef is one LLM/MCP tool: an action enum plus a loose input object.
type ToolDef struct {
	Name        string
	Description string
	Actions     []string
	Destructive bool
	Schema      map[string]any
}

// Tools lists one definition per catalog tool. Native omits denied actions
// from the enum. The enum holds the list of the actions, so a description
// only points at the "docs" action. Measured 2026-12-20: 34 tools serialize
// to about 15.5 KiB, under the 21 KiB MCP budget; native adds six
// workspace tools on top.
func (r *Registry) Tools() []ToolDef {
	names := make([]string, 0, len(r.catalog))
	for tool := range r.catalog {
		names = append(names, tool)
	}
	slices.Sort(names)
	out := make([]ToolDef, 0, len(names))
	for _, tool := range names {
		out = append(out, r.toolDef(tool))
	}
	return out
}

func (r *Registry) toolDef(tool string) ToolDef {
	actions := r.catalog[tool]
	names := make([]string, 0, len(actions)+1)
	destructive := false
	for name, e := range actions {
		if r.denied(tool, name) {
			continue
		}
		names = append(names, name)
		destructive = destructive || e.Destructive
	}
	slices.Sort(names)
	names = append(names, "docs")
	return ToolDef{
		Name:        tool,
		Description: fmt.Sprintf("Trebi %s operations. Call %q for the input fields of an action.", tool, "docs"),
		Actions:     names,
		Destructive: destructive,
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type":        "string",
					"enum":        names,
					"description": "'docs' lists the input fields.",
				},
				"input": map[string]any{
					"type":                 "object",
					"description":          "Fields of the action.",
					"additionalProperties": true,
				},
			},
			"required": []string{"action"},
		},
	}
}

// Result is one Call outcome. Status is 0 when dispatch was not reached
// (validation) or when Dispatch returned an error.
type Result struct {
	Status int
	Body   []byte
	Err    error
}

// Call runs one tool action. ctx cancel cuts an in-flight dispatch.
func (r *Registry) Call(ctx context.Context, tool, action string, in Input) Result {
	if in == nil {
		in = Input{}
	}
	if action == "docs" {
		doc, err := r.Docs(tool)
		if err != nil {
			return fail("internal", "no docs for tool "+tool)
		}
		return Result{Status: 200, Body: []byte(doc)}
	}
	entry, ok := r.catalog[tool][action]
	if action == "" || !ok || r.denied(tool, action) {
		msg := fmt.Sprintf("unknown action %q for tool %q; action %q lists the valid ones", action, tool, "docs")
		if owners := r.owners(action); len(owners) > 0 {
			msg += fmt.Sprintf("; %s is on %s", action, strings.Join(owners, ", "))
		}
		return fail("validation", msg)
	}
	if r.native && nativeConfigDenied(tool, action, in) {
		return fail("validation", "assistant.* config is not writable by the native assistant")
	}
	if tool == "secret" && action == "exec" {
		return fail("validation", ErrSecretExec.Error())
	}
	if tool == "secret" && action == "set" {
		resolved, err := r.secretValue(in)
		if err != nil {
			return fail("validation", err.Error())
		}
		in = resolved
	}
	if tool == "tool" && action == "env_set" {
		resolved, err := r.toolEnvValue(in)
		if err != nil {
			return fail("validation", err.Error())
		}
		in = resolved
	}
	built, err := entry.Build(in)
	if err == nil && tool == "app" && action == "file_put" {
		if !r.clientFiles {
			return fail("validation", "file_put works only through the trebi mcp bridge on your machine")
		}
		built, err = FileRequest(in)
	}
	if err != nil {
		return fail("validation", err.Error())
	}
	if r.disp == nil {
		return fail("internal", "dispatch: no dispatcher")
	}
	status, body, err := r.disp.Dispatch(ctx, built)
	if err != nil {
		return Result{Err: err}
	}
	if status == http.StatusPaymentRequired && tool == "request" {
		res := fail("plan_required", RequestPlanMessage)
		res.Status = status
		return res
	}
	if status < 400 {
		if entry.Transform != nil {
			body, err = entry.Transform(in, status, body)
			var large errTooLarge
			if errors.As(err, &large) {
				res := fail("too_large", large.Error())
				res.Status = http.StatusRequestEntityTooLarge
				return res
			}
			if err != nil {
				return fail("internal", "transform: "+err.Error())
			}
		}
		if entry.Bounded {
			body, err = BoundBody(in, body, entry.Tail)
			if err != nil {
				return fail("validation", err.Error())
			}
		}
	}
	return Result{Status: status, Body: body}
}

// errTooLarge is a reply that a transform refuses for its size.
type errTooLarge string

func (e errTooLarge) Error() string { return string(e) }

// Docs is the docs action: signatures plus embedded prose.
func (r *Registry) Docs(tool string) (string, error) {
	if _, ok := r.catalog[tool]; !ok {
		return "", fmt.Errorf("unknown tool %q", tool)
	}
	return Docs(tool)
}

func (r *Registry) denied(tool, action string) bool {
	return r.native && nativeDenied[tool][action]
}

// owners lists the tools that have action, for the unknown-action hint.
func (r *Registry) owners(action string) []string {
	var out []string
	for tool, actions := range r.catalog {
		if _, ok := actions[action]; ok && !r.denied(tool, action) {
			out = append(out, tool)
		}
	}
	slices.Sort(out)
	return out
}

var nativeDenied = map[string]map[string]bool{ //nolint:gochecknoglobals // static deny-list
	"system": {"shutdown": true},
}

func nativeConfigDenied(tool, action string, in Input) bool {
	if tool != "config" || action != "set" {
		return false
	}
	if key, err := in.str("key"); err == nil && strings.HasPrefix(key, "assistant.") {
		return true
	}
	values, err := in.obj("values")
	if err != nil || values == nil {
		return false
	}
	for k := range values {
		if strings.HasPrefix(k, "assistant.") {
			return true
		}
	}
	return false
}

// RequestPlanMessage tells a model what to do when the plan does not
// grant requests. The job must not stop on it.
const RequestPlanMessage = "Requests need Trebi Pro. Do not stop the task for this. Continue without the approval if the job allows it, or end the run and report what needs a decision."

func fail(code, message string) Result {
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{"code": code, "message": message},
	})
	status := 400
	if code == "internal" {
		status = 500
	}
	return Result{Status: status, Body: body}
}

type actorKey struct{}

// Actor is the identity marker native attaches so the audit log can
// attribute a catalog call to the run that made it.
type Actor struct {
	Name  string
	RunID string
	Kind  string
	// Job is the index name of the run's job or agent; JobID is its ID.
	Job   string
	JobID string
	// Conversation pins an assistant actor to its session conversation.
	Conversation string
	WorkspaceID  string
	Token        string   // context-local; never persisted or logged
	Scopes       []string // remote MCP grant; context-local, never persisted
	// Person is who uses a paired phone, by name. Every other actor, and
	// another machine of the account, has none.
	Person string
	// ClientID is the id of the phone or machine client, else empty.
	ClientID string
	// App is the artifact id of an app chat actor. Viewer is who chats: owner,
	// person:<name>, or guest:<session id>.
	App, Viewer string
}

// ActorRemote is the Kind of a remote MCP client that the cloud forwards.
const ActorRemote = "remote"

// ActorAppChat is the Kind of the AI of the chat of an app.
const ActorAppChat = "app_chat"

// ActorMobile is the Kind of a paired phone, or of another machine of the
// account, on the relay.
const ActorMobile = "mobile"

// IsMachine reports whether the actor is another machine of the account. The
// name of a phone starts with "mobile:", so a phone cannot imitate one.
func (a Actor) IsMachine() bool {
	return a.Kind == ActorMobile && strings.HasPrefix(a.Name, "machine:")
}

// NeedsPerson reports whether the actor is a phone that is linked to no person.
func (a Actor) NeedsPerson() bool {
	return a.Kind == ActorMobile && a.Person == "" && !a.IsMachine()
}

// ActorShare is the Kind of the viewers of a hosted share. A call of a viewer
// reaches the artifact bridge only; it has no /v1 token.
const ActorShare = "share"

// WithActor stores the native-loop identity on ctx.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom reads the identity marker, if any.
func ActorFrom(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(actorKey{}).(Actor)
	return a, ok
}

type viaKey struct{}

// WithVia marks the transport surface of a call, for example "mcp".
func WithVia(ctx context.Context, via string) context.Context {
	return context.WithValue(ctx, viaKey{}, via)
}

// Via reads the transport surface mark, or "".
func Via(ctx context.Context) string {
	v, _ := ctx.Value(viaKey{}).(string)
	return v
}

// HeaderActor and HeaderRunID are the internal headers Dispatch sets from
// ActorFrom so auditMiddleware can log them.
const (
	HeaderActor    = "X-Trebi-Actor"
	HeaderRunID    = "X-Trebi-Run-Id"
	HeaderRunToken = "X-Trebi-Run-Token"
)

// ErrSecretExec is the answer to the secret exec action of a tool call.
var ErrSecretExec = errors.New("use trebi secret exec in a command; a tool call never gets a value")

// secretValue refuses a raw secret value in a tool call. It reads value_file
// only when the registry runs on the machine of the caller.
func (r *Registry) secretValue(in Input) (Input, error) {
	name, _ := in["name"].(string)
	if v, ok := in["value"]; ok && v != nil && v != "" {
		return nil, fmt.Errorf("do not send the value of secret %s in a tool call: pipe it with trebi secret set %s --from-file -, give value_file through trebi mcp serve, or call secret request", name, name)
	}
	if path, _ := in["value_file"].(string); path != "" && !r.clientFiles {
		return nil, errors.New("value_file works only through the trebi mcp bridge on your machine")
	}
	return ResolveValueFile(in)
}

// toolEnvValue refuses a raw token value in a tool call. It reads value_file
// only when the registry runs on the machine of the caller.
func (r *Registry) toolEnvValue(in Input) (Input, error) {
	name, _ := in["name"].(string)
	key, _ := in["key"].(string)
	if v, ok := in["value"]; ok && v != nil && v != "" {
		return nil, fmt.Errorf("do not send the value of tool %s (%s) in a tool call: give value_file through trebi mcp serve, or set it in Settings", name, key)
	}
	if path, _ := in["value_file"].(string); path != "" && !r.clientFiles {
		return nil, errors.New("value_file works only through the trebi mcp bridge on your machine")
	}
	return ResolveValueFile(in)
}

// ResolveValueFile replaces a secret value_file field with the file contents
// as value, then drops value_file so it never reaches Dispatch. Shared by
// the native registry and the CLI `trebi mcp serve` bridge.
func ResolveValueFile(in Input) (Input, error) {
	if in == nil {
		return in, nil
	}
	path, _ := in["value_file"].(string)
	if path == "" {
		return in, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("value_file %s: %w", path, err)
	}
	out := Input{}
	for k, v := range in {
		if k == "value_file" {
			continue
		}
		out[k] = v
	}
	out["value"] = strings.TrimRight(string(data), "\n")
	return out, nil
}
