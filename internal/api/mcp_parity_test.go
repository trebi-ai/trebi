package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestMCPCatalogCoversRouteUniverse(t *testing.T) {
	t.Parallel()
	universe := mcpRouteUniverse(t)
	covered := map[string]bool{}
	for tool, actions := range tools.NewCatalog() {
		for name, entry := range actions {
			for _, route := range entry.Routes {
				if !universe[route] {
					t.Errorf("%s.%s declares route %q, which no route file registers", tool, name, route)
				}
				covered[route] = true
			}
		}
	}
	for route := range universe {
		if covered[route] {
			continue
		}
		if _, excluded := mcpExcluded[route]; !excluded {
			t.Errorf("route %q has no MCP action and no exclusion entry", route)
		}
	}
	for route, reason := range mcpExcluded {
		if covered[route] {
			t.Errorf("excluded route %q (%s) is also covered by an action", route, reason)
		}
		if !universe[route] {
			t.Errorf("excluded route %q (%s) is not a registered pattern", route, reason)
		}
	}
}

// TestAlertActionsReachCatalog checks that the assistant can do each
// action that a health alert offers.
func TestAlertActionsReachCatalog(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := alerts.New(st, alerts.Options{})
	covered := map[string]bool{}
	for _, actions := range tools.NewCatalog() {
		for _, entry := range actions {
			for _, route := range entry.Routes {
				covered[route] = true
			}
		}
	}
	mux := mcpTestMux()
	for _, kind := range []alerts.Kind{alerts.KindJobStalled, alerts.KindRunStuck, alerts.KindSkipBlocked, alerts.KindRequestReminder, alerts.KindSendHeld, alerts.KindArtifactAccess, alerts.KindAppApproval,
		alerts.KindToolNeeded, alerts.KindToolChanged, alerts.KindQuestion} {
		opts := alerts.RaiseOpts{Kind: kind, WorkspaceID: "ws", JobID: "job_1", RunID: "01ABC", RequestID: "req_1"}
		switch kind {
		case alerts.KindSendHeld:
			opts.Subject = "send/held/ob1"
		case alerts.KindQuestion:
			opts.Subject = "question/qs_1"
		case alerts.KindArtifactAccess:
			opts.Subject = "artifact/art_1/access"
		case alerts.KindAppApproval:
			opts.Subject = "app/art_1/approval"
		case alerts.KindToolNeeded:
			opts.Subject = "tool/ask/tas_1/ffmpeg"
		case alerts.KindToolChanged:
			opts.Subject = "tool/changed/himalaya 1.2.0→3.0.0"
		}
		id, err := svc.Raise(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		it, err := svc.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range it.Actions {
			if !strings.HasPrefix(a.Route, "/v1/") {
				continue
			}
			method := http.MethodPost
			if a.Kind == alerts.ActionViewRun {
				method = http.MethodGet
			}
			req, _ := http.NewRequest(method, a.Route, nil)
			if _, pattern := mux.Handler(req); !covered[pattern] {
				t.Errorf("%s action %s: %s %s maps to %q, which no catalog action covers", kind, a.Kind, method, a.Route, pattern)
			}
		}
	}
}

func TestMCPCatalogSamplesHitDeclaredRoutes(t *testing.T) {
	t.Parallel()
	mux := mcpTestMux()
	for tool, actions := range tools.NewCatalog() {
		for name, entry := range actions {
			samples := append([]tools.Input{entry.Sample}, entry.Samples...)
			hit := map[string]bool{}
			for i, sample := range samples {
				built, err := entry.Build(sample)
				if err != nil {
					t.Errorf("%s.%s sample %d: build: %v", tool, name, i, err)
					continue
				}
				req, err := http.NewRequest(built.Method, "http://parity.internal"+built.Path, nil)
				if err != nil {
					t.Fatalf("%s.%s sample %d: request: %v", tool, name, i, err)
				}
				_, pattern := mux.Handler(req)
				if !slices.Contains(entry.Routes, pattern) {
					t.Errorf("%s.%s sample %d hit %q; want one of %v", tool, name, i, pattern, entry.Routes)
					continue
				}
				hit[pattern] = true
			}
			for _, route := range entry.Routes {
				if !hit[route] {
					t.Errorf("%s.%s declares route %q but no sample hits it", tool, name, route)
				}
			}
		}
	}
}

func TestMCPDocsCoverEveryCatalogAction(t *testing.T) {
	t.Parallel()
	for tool, actions := range tools.NewCatalog() {
		doc, err := tools.ReadDoc(tool)
		if err != nil {
			t.Errorf("tool %q: read mcpdocs/%s.md: %v", tool, tool, err)
			continue
		}
		text := string(doc)
		for name := range actions {
			if !strings.Contains(text, "### "+name+"\n") {
				t.Errorf("tool %q: mcpdocs/%s.md does not document action %q", tool, tool, name)
			}
		}
	}
}

// A destructive action must document its confirm gate, or a model calls it,
// gets `confirm_required`, and has no field name to retry with.
func TestMCPDocsDocumentConfirmOnGatedActions(t *testing.T) {
	t.Parallel()
	gate := newConfirmGate()
	for tool, actions := range tools.NewCatalog() {
		doc, err := tools.ReadDoc(tool)
		if err != nil {
			t.Errorf("tool %q: read docs: %v", tool, err)
			continue
		}
		for name, entry := range actions {
			gated := false
			for _, route := range entry.Routes {
				if _, ok := gate.routes[route]; ok {
					gated = true
				}
			}
			if !gated {
				continue
			}
			section := tools.DocSection(string(doc), name)
			if section == "" {
				t.Errorf("%s.%s: no docs section", tool, name)
				continue
			}
			if !strings.Contains(section, "`confirm`") {
				t.Errorf("%s.%s hits a confirm-gated route but its docs do not name the confirm field", tool, name)
			}
			if _, ok := entry.Sample["confirm"]; !ok {
				t.Errorf("%s.%s sample omits confirm; the parity sample would be refused", tool, name)
			}
		}
	}
}

// mcpExcluded lists the routes no MCP action covers, with the reason. The
// dump mode of GET /v1/stream is covered by system.bus_poll; only its
// follow mode (a query parameter, not a pattern) stays out.
var mcpExcluded = map[string]string{
	"POST /v1/apps/{id}/notify":         "the service of an app sends notices; an agent tells a person with its own escalation",
	"PUT /v1/people/{name}/password":    "a password is for a person; the assistant must not read it",
	"PUT /v1/apps/{id}/guest-password":  "a password is for a person; the assistant must not read it",
	"POST /v1/backups/key":              "the recovery key is for a person; the assistant must not read it",
	"PUT /v1/backups/key":               "the recovery key is for a person; the assistant must not read it",
	"POST /v1/backups/key/reveal":       "the recovery key is for a person; the assistant must not read it",
	"POST /v1/backups/key/saved":        "the recovery key is for a person; the assistant must not read it",
	"POST /v1/backups/key/fetch":        "the recovery key is for a person; the assistant must not read it",
	"POST /v1/backups/key/peer":         "only another machine of the account asks for the recovery key",
	"POST /v1/backups/reset":            "it deletes each backup of the account; only a person does it",
	"GET /v1/backups/files/{op}":        "a download for a person; the tool action save_file writes the file to a path",
	"POST /v1/mobile/log":               "a phone sends its own log",
	"PUT /v1/presence":                  "a device reports its own use",
	"GET /v1/notices":                   "a device reads the notices that it shows",
	"GET /v1/templates/{name}/export":   "binary download; the tool action export writes the bundle into the workspace",
	"PUT /v1/system/notifications":      "tray-only report",
	"GET /v1/secrets/exec/{request_id}": "the CLI of a command polls it; a tool call never runs a command",
	"POST /v1/workspaces/import":        "only another machine of the account sends a workspace archive here",
	"POST /v1/machines/self/check":      "only the source machine of a move calls it; the person uses workspace.move_check",
	// Session-only controls: a session rides one conversation; the chat
	// tools cover send and events (plan G.2).
	"POST /v1/assistant/native/test":                "the Test connection button is a settings-page affordance; it writes nothing",
	"POST /v1/conversations/{id}/close":             "the CLI chat and the drawer close their own session",
	"POST /v1/conversations/{id}/permissions/{pid}": "permission answers go through the drawer or the chat prompt",
	"POST /v1/conversations/{id}/mode":              "the mode picker lives in the drawer",
	"POST /v1/conversations/{id}/revert":            "revert runs from the drawer diff card",
	"GET /v1/conversations/{id}/view/stream":        "only the screen of a person calls it",
	"GET /v1/conversations/{id}/activity":           "the run transcript gives the assistant the same data",
	"GET /v1/runs/{id}/activity":                    "the run transcript gives the assistant the same data",
	"POST /v1/conversations/{id}/view":              "only the screen of a person calls it",
	"POST /v1/conversations/{id}/view/results":      "only the screen of a person calls it",
	"POST /v1/speech/transcriptions":                "the recording of a person; an agent receives the text",
	"GET /v1/workspaces/{id}/agents/{name}/email":   "address reveal is a UI copy affordance; the agent payload carries the masked form",
	"GET /v1/workspaces/{id}/agents":                "superseded by cross-workspace GET /v1/agents",
	"GET /v1/proposals":                             "proposal review is a human UI/CLI workflow",
	"POST /v1/proposals/{id}/decide":                "decisions are human-only and blocked from MCP",
	"GET /v1/runs/{id}/attach":                      "WebSocket terminal",
	"GET /v1/harnesses/{name}/login/attach":         "WebSocket login TUI",
	"POST /v1/agent-hook/{event}":                   "internal harness hook, not a client operation",
	"GET /v1/connectors/{ref}/mcp":                  "MCP proxy of an online server; a harness speaks MCP to it, not a tool",
	"POST /v1/connectors/{ref}/mcp":                 "MCP proxy of an online server; a harness speaks MCP to it, not a tool",
	"DELETE /v1/connectors/{ref}/mcp":               "MCP proxy of an online server; a harness speaks MCP to it, not a tool",
	"POST /v1/skills/{name}/update":                 "alias of refresh (same handler)",
	"POST /v1/apps/{id}/tools/{tool}/launch":        "the CLI of a run starts the tool in its own process; a tool call never runs a program",
	"POST /v1/apps/{id}/tools/{tool}/end":           "the CLI of a run reports the end of its own tool",
	"POST /v1/apps/{id}/mcp":                        "the MCP server of an app chat; only its session reaches it",
	"POST /v1/artifacts/{id}/bridge":                "a page calls it through the host shell; the assistant uses the connector and data tools",
	"POST /v1/artifacts/{id}/bridge/confirm":        "the confirm dialog of a page write; only a person in the host shell answers it",
	"POST /v1/share-passwords/{ref}/reveal":         "copying a saved password is a UI and CLI affordance; the assistant shares with it by name",
	"GET /v1/tools/{name}/mcp":                      "MCP proxy of a toolbed server; a harness speaks MCP to it, not a tool",
	"POST /v1/tools/{name}/mcp":                     "MCP proxy of a toolbed server; a harness speaks MCP to it, not a tool",
	"DELETE /v1/tools/{name}/mcp":                   "MCP proxy of a toolbed server; a harness speaks MCP to it, not a tool",
}

// mcpRouteUniverse extracts every registered /v1 pattern from the route
// sources. It is the MCP analogue of the CLI parity rule's route set.
func mcpRouteUniverse(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("routes_*.go")
	if err != nil {
		t.Fatal(err)
	}
	universe := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue // test sources are not route registrations
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mcpRouteRe.FindAllStringSubmatch(string(b), -1) {
			universe[m[1]+" "+m[2]] = true
		}
	}
	if len(universe) == 0 {
		t.Fatal("route universe is empty: run from internal/api")
	}
	return universe
}

// mcpRouteRe matches the route literals at the top of every routes_*.go file.
var mcpRouteRe = regexp.MustCompile(`"(GET|POST|PUT|PATCH|DELETE) (/v1/[^"]+)"`)

// mcpTestMux registers every route area on a fresh mux. Route registration
// never dereferences the server, so a zero Server is enough.
func mcpTestMux() *http.ServeMux {
	mux := http.NewServeMux()
	s := &Server{}
	s.routeAgents(mux)
	s.routeApps(mux)
	s.routeSignIn(mux)
	s.routeArtifacts(mux)
	s.routeDecisions(mux)
	s.routeConnectorOperations(mux)
	s.routeAssistant(mux)
	s.routeConversations(mux)
	s.routeSpeech(mux)
	s.routeDrafts(mux)
	s.routeEvents(mux)
	s.routeFiles(mux)
	s.routeFolders(mux)
	s.routeUploads(mux)
	s.routeEmail(mux)
	s.routeHooks(mux)
	s.routeHarness(mux)
	s.routePauses(mux)
	s.routeMachines(mux)
	s.routeBackups(mux)
	s.routeTools(mux)
	s.routeToolItems(mux)
	s.routeMCPClients(mux)
	s.routeOnboarding(mux)
	s.routeInbox(mux)
	s.routeOutbox(mux)
	s.routeNotify(mux)
	s.routePresence(mux)
	s.routeChains(mux)
	s.routeConnectors(mux)
	s.routeRouting(mux)
	s.routeJobs(mux)
	s.routeSteps(mux)
	s.routeMemory(mux)
	s.routeMobile(mux)
	s.routeQueue(mux)
	s.routeProposals(mux)
	s.routeJobChanges(mux)
	s.routeRequests(mux)
	s.routeRuns(mux)
	s.routeSettings(mux)
	s.routeSecrets(mux)
	s.routeSkills(mux)
	s.routeTemplates(mux)
	s.routeState(mux)
	s.routeJournal(mux)
	s.routeQuestions(mux)
	s.routeFollowUps(mux)
	s.routeSystem(mux)
	s.routeWorkspaces(mux)
	return mux
}

// knownFields is every input key the catalog may read. The docs check probes
// each one against each action: a key that changes the request must be listed.
var knownFields = []tools.DocField{ //nolint:gochecknoglobals // static probe list, never mutated
	{Name: "if_match", Type: "string"}, {Name: "client", Type: "string"}, {Name: "limit", Type: "number"}, {Name: "cursor", Type: "string"},
	{Name: "max_bytes", Type: "number"}, {Name: "lines", Type: "number"}, {Name: "encoding", Type: "string"},
	{Name: "harnesses", Type: "object"}, {Name: "definition", Type: "object"}, {Name: "inputs", Type: "object"},
	{Name: "harness", Type: "string"}, {Name: "kind", Type: "string"}, {Name: "reason", Type: "string"},
	{Name: "conversation_id", Type: "string"}, {Name: "idempotency_key", Type: "string"},
	{Name: "extra_prompt", Type: "string"}, {Name: "prompt", Type: "string"}, {Name: "dry_run", Type: "boolean"},
	{Name: "workspace", Type: "string"}, {Name: "purge", Type: "boolean"}, {Name: "values", Type: "object"},
	{Name: "summary", Type: "string"}, {Name: "revision", Type: "number"}, {Name: "stat", Type: "boolean"},
	{Name: "raw", Type: "boolean"}, {Name: "prefix", Type: "string"}, {Name: "env", Type: "object"},
	{Name: "cwd", Type: "string"}, {Name: "format", Type: "string"}, {Name: "date", Type: "string"},
	{Name: "capability", Type: "string"}, {Name: "provenance", Type: "string"}, {Name: "kit", Type: "object"},
	{Name: "actions", Type: "object"}, {Name: "events", Type: "object"}, {Name: "channel", Type: "object"},
	{Name: "wait_ms", Type: "number"}, {Name: "state", Type: "string"}, {Name: "approval_id", Type: "string"},
	{Name: "channel_type", Type: "string"}, {Name: "channel_ref", Type: "string"},
	{Name: "content", Type: "string"}, {Name: "force", Type: "boolean"}, {Name: "at", Type: "string"},
	{Name: "text", Type: "string"}, {Name: "body", Type: "string"}, {Name: "entry_id", Type: "string"},
	{Name: "status", Type: "string"}, {Name: "note", Type: "string"}, {Name: "change", Type: "string"},
	{Name: "owner", Type: "string"}, {Name: "effective_for", Type: "string"}, {Name: "to_scope", Type: "string"},
	{Name: "to_owner", Type: "string"}, {Name: "to_workspace", Type: "string"}, {Name: "replace", Type: "boolean"},
	{Name: "step", Type: "string"}, {Name: "set", Type: "object"}, {Name: "after", Type: "string"},
	{Name: "from_step", Type: "string"}, {Name: "try", Type: "number"}, {Name: "steps", Type: "array"},
	{Name: "skip_checks", Type: "boolean"}, {Name: "stream", Type: "string"},
	{Name: "from_run", Type: "string"}, {Name: "run_earlier", Type: "boolean"}, {Name: "show", Type: "boolean"},
	{Name: "rename", Type: "string"}, {Name: "skill_scope", Type: "string"}, {Name: "skill_owner", Type: "string"},
	{Name: "reveal", Type: "boolean"},
	{Name: "direction", Type: "string"}, {Name: "thread", Type: "string"},
	{Name: "message", Type: "string"}, {Name: "attachment", Type: "string"}, {Name: "out", Type: "string"},
	{Name: "connector", Type: "string"}, {Name: "connection", Type: "object"}, {Name: "suites", Type: "array"},
	{Name: "slug", Type: "string"}, {Name: "rooms", Type: "array"}, {Name: "allowlist", Type: "array"},
	{Name: "contains", Type: "array"}, {Name: "from", Type: "string"}, {Name: "replies", Type: "string"},
	{Name: "batch", Type: "string"}, {Name: "chat", Type: "string"},
	{Name: "event_id", Type: "string"}, {Name: "event_ids", Type: "array"},
	{Name: "html", Type: "string"}, {Name: "attachments", Type: "array"},
	{Name: "context", Type: "string"}, {Name: "trace_id", Type: "string"}, {Name: "live", Type: "boolean"}, {Name: "data", Type: "boolean"},
	{Name: "since", Type: "string"},
	{Name: "runs", Type: "number"},
	{Name: "types", Type: "array"}, {Name: "field", Type: "string"}, {Name: "fields", Type: "object"},
	{Name: "artifact", Type: "string"}, {Name: "version", Type: "number"}, {Name: "mode", Type: "string"},
	{Name: "selection", Type: "string"}, {Name: "keep_versions", Type: "number"}, {Name: "base", Type: "number"},
	{Name: "from_path", Type: "string"}, {Name: "content_base64", Type: "string"}, {Name: "off", Type: "boolean"},
	{Name: "operation", Type: "string"}, {Name: "input", Type: "object"},
	{Name: "scope", Type: "array"}, {Name: "scopes", Type: "array"}, {Name: "receive", Type: "object"},
	{Name: "q", Type: "string"}, {Name: "delete_folder", Type: "boolean"},
	{Name: "query", Type: "string"}, {Name: "source", Type: "string"}, {Name: "folder", Type: "string"},
	{Name: "managed", Type: "boolean"}, {Name: "ref", Type: "string"}, {Name: "remove_value", Type: "boolean"},
	{Name: "folders", Type: "array"}, {Name: "people", Type: "array"}, {Name: "everyone", Type: "boolean"}, {Name: "browser", Type: "string"}, {Name: "role", Type: "string"}, {Name: "ids", Type: "array"},
	{Name: "admin", Type: "string"},
	{Name: "files", Type: "array"}, {Name: "remove", Type: "array"}, {Name: "edits", Type: "array"},
	{Name: "path", Type: "string"}, {Name: "from_dir", Type: "string"}, {Name: "base_rev", Type: "number"},
	{Name: "decision", Type: "string"}, {Name: "operations", Type: "array"},
	{Name: "block", Type: "string"}, {Name: "quote", Type: "string"}, {Name: "suffix", Type: "string"},
	{Name: "parent_id", Type: "string"}, {Name: "send", Type: "boolean"}, {Name: "comment", Type: "string"},
	{Name: "move_to_notes", Type: "boolean"}, {Name: "jobs", Type: "object"}, {Name: "to", Type: "string"},
	{Name: "new_name", Type: "string"}, {Name: "suggested_triggers", Type: "array"},
	{Name: "check_id", Type: "string"}, {Name: "url", Type: "string"},
	{Name: "catalog", Type: "string"}, {Name: "publisher", Type: "string"}, {Name: "tag", Type: "string"},
	{Name: "as", Type: "string"}, {Name: "featured", Type: "boolean"}, {Name: "works_with", Type: "boolean"},
	{Name: "agent", Type: "string"}, {Name: "in", Type: "string"}, {Name: "due_at", Type: "string"},
	{Name: "if_missed", Type: "string"}, {Name: "session", Type: "string"}, {Name: "client_app", Type: "string"},
	{Name: "client_session", Type: "string"}, {Name: "client_folder", Type: "string"},
	{Name: "due_before", Type: "string"}, {Name: "every", Type: "string"}, {Name: "cron", Type: "string"},
	{Name: "name", Type: "string"}, {Name: "app", Type: "string"}, {Name: "before", Type: "string"},
	{Name: "agents", Type: "array"},
	{Name: "record", Type: "string"}, {Name: "id", Type: "string"}, {Name: "where", Type: "array"}, {Name: "sort", Type: "string"},
	{Name: "count", Type: "boolean"}, {Name: "group", Type: "array"}, {Name: "measure", Type: "array"}, {Name: "if_revision", Type: "number"},
}

// probeValue returns a value that differs from what the sample carries, so a
// builder that reads the field must produce a different request.

// TestMCPDocsFieldParity is the field-level parity gate: every documented
// field must change the built request, every documented required field must be
// required, and no action may read a field the docs do not list.
func TestMCPDocsFieldParity(t *testing.T) {
	t.Parallel()
	for tool, actions := range tools.NewCatalog() {
		doc, err := tools.ReadDoc(tool)
		if err != nil {
			t.Fatalf("read docs for %s: %v", tool, err)
		}
		for name, entry := range actions {
			section := tools.DocSection(string(doc), name)
			if section == "" {
				t.Errorf("%s.%s has no docs section", tool, name)
				continue
			}
			if _, err := entry.Build(entry.Sample); err != nil {
				t.Errorf("%s.%s: build sample: %v", tool, name, err)
				continue
			}
			fields := tools.DocFields(section)
			documented := map[string]bool{}
			for _, f := range fields {
				documented[f.Name] = true
				assertFieldRead(t, tool, name, f, entry)
			}
			assertNoUndocumentedRead(t, tool, name, entry, documented)
			assertKnownFieldsDocumented(t, tool, name, entry, documented)
		}
	}
}

func TestDocsSignatureBlock(t *testing.T) {
	t.Parallel()
	for tool, actions := range tools.NewCatalog() {
		doc, err := tools.ReadDoc(tool)
		if err != nil {
			t.Fatalf("read docs for %s: %v", tool, err)
		}
		block := tools.DocSignatures(string(doc))
		if !strings.Contains(block, "docs()") {
			t.Errorf("%s: block must list docs()", tool)
		}
		for action := range actions {
			line := sigLine(block, action)
			if line == "" {
				t.Errorf("%s: block has no signature for %q", tool, action)
				continue
			}
			for _, f := range tools.DocFields(tools.DocSection(string(doc), action)) {
				want := f.Name + "?"
				if f.Required {
					want = f.Name
				}
				if !strings.Contains(line, want) {
					t.Errorf("%s.%s: signature omits %q: %s", tool, action, want, line)
				}
			}
		}
	}
}

// sigLine returns the one signature line of an action.
func sigLine(block, action string) string {
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(line, action+"(") {
			return line
		}
	}
	return ""
}

// assertFieldRead checks that setting one documented field changes the request
// under at least one sample, and that a documented required field is enforced.
func assertFieldRead(t *testing.T, tool, action string, f tools.DocField, entry tools.Action) {
	t.Helper()
	read := false
	for _, sample := range append([]tools.Input{entry.Sample}, entry.Samples...) {
		base, err := entry.Build(sample)
		if err != nil {
			continue // this sample does not apply to this field
		}
		probe := tools.Input{}
		for k, v := range sample {
			probe[k] = v
		}
		probe[f.Name] = probeValue(f, sample)
		if f.Name == "encoding" {
			probe["content"] = "aGk=" // base64 must decode; the sample text does not
		}
		got, err := entry.Build(probe)
		if err != nil {
			continue
		}
		if !sameRequest(base, got) {
			read = true
			break
		}
	}
	if !read && !entry.Bounded && !readsResponseField(entry, f.Name) && !clientSideField(tool, action, f.Name) {
		t.Errorf("%s.%s documents field %q, but no sample shows the builder reading it", tool, action, f.Name)
	}
	// The confirm gate lives in the API, so a builder must not enforce it.
	if !f.Required || f.Name == "confirm" {
		return
	}
	without := tools.Input{}
	for k, v := range entry.Sample {
		if k != f.Name {
			without[k] = v
		}
	}
	if _, err := entry.Build(without); err == nil {
		t.Errorf("%s.%s documents %q as required, but the builder accepts it missing", tool, action, f.Name)
	}
}

// assertNoUndocumentedRead checks that the primary sample names no field the
// docs leave out. The extra samples are route probes and may carry a union of
// fields across the tool, so they are not checked here.
func assertNoUndocumentedRead(t *testing.T, tool, action string, entry tools.Action, documented map[string]bool) {
	t.Helper()
	for k := range entry.Sample {
		if !documented[k] {
			t.Errorf("%s.%s reads field %q, which its docs do not list", tool, action, k)
		}
	}
}

// assertKnownFieldsDocumented probes every catalog input key against one
// action: a key that changes the built request must appear in the docs.
func assertKnownFieldsDocumented(t *testing.T, tool, action string, entry tools.Action, documented map[string]bool) {
	t.Helper()
	base, err := entry.Build(entry.Sample)
	if err != nil {
		return
	}
	for _, f := range knownFields {
		if documented[f.Name] {
			continue
		}
		probe := tools.Input{}
		for k, v := range entry.Sample {
			probe[k] = v
		}
		probe[f.Name] = probeValue(f, entry.Sample)
		got, err := entry.Build(probe)
		if err != nil || sameRequest(base, got) {
			continue
		}
		t.Errorf("%s.%s reads field %q, which its docs do not list", tool, action, f.Name)
	}
}

// clientSideField reports a field the local `trebi mcp serve` bridge consumes
// before the call reaches the daemon. The builder never sees it, so the read
// probe cannot find it here.
func clientSideField(tool, action, name string) bool {
	return tool == "secret" && action == "set" && name == "value_file" ||
		tool == "tool" && action == "env_set" && name == "value_file" ||
		tool == "email" && action == "attachment" && name == "out" ||
		tool == "app" && action == "file_put" && name == "path"
}

// readsResponseField reports whether one field steers the response transform
// instead of the request, so the built request is rightly unchanged.
func readsResponseField(e tools.Action, name string) bool {
	return e.Transform != nil && (name == "lines" || name == "max_bytes")
}

// sameRequest compares two built requests by every field a change can touch.
func sameRequest(a, b request.HTTPRequest) bool {
	ab, _ := json.Marshal(a.Body)
	bb, _ := json.Marshal(b.Body)
	return a.Method == b.Method && a.Path == b.Path && a.IfMatch == b.IfMatch &&
		a.ContentType == b.ContentType && string(a.Raw) == string(b.Raw) && string(ab) == string(bb)
}

func probeValue(f tools.DocField, sample tools.Input) any {
	switch f.Type {
	case "boolean":
		return sample[f.Name] != true
	case "number":
		if n, ok := sample[f.Name].(float64); ok {
			return n + 1
		}
		return float64(7)
	case "object":
		if f.Name == "values" { // agent key to an object of input values
			return map[string]any{"probe": map[string]any{"k": "1"}}
		}
		return map[string]any{"probe": "1"}
	case "array":
		if f.Name == "attachments" {
			// Message attachments are upload ids; email attachments are file objects.
			if arr, ok := sample[f.Name].([]any); ok && len(arr) > 0 {
				if _, isStr := arr[0].(string); isStr {
					return []any{"probe"}
				}
			}
			return []any{map[string]any{"path": "probe"}}
		}
		if f.Name == "routes" || f.Name == "rules" || f.Name == "changes" || f.Name == "devices" {
			return []any{map[string]any{"probe": "1"}}
		}
		if f.Name == "rows" {
			return []any{[]any{"probe"}}
		}
		if f.Name == "files" {
			return []any{map[string]any{"path": "probe.txt", "content": "probe"}}
		}
		if f.Name == "edits" {
			return []any{map[string]any{"old": "probe", "new": "probe"}}
		}
		if f.Name == "people" {
			// The people of an app are names; the people of a workspace are objects.
			if arr, ok := sample[f.Name].([]any); ok && len(arr) > 0 {
				if _, isStr := arr[0].(string); isStr {
					return []any{"probe"}
				}
			}
			return []any{map[string]any{"name": "probe", "ids": []any{"probe@example.com"}, "role": "admin"}}
		}
		if f.Name == "forms" {
			return []any{map[string]any{"idx": float64(7), "type": "probe", "title": "probe", "decision": "probe"}}
		}
		return []any{"probe"}
	}
	if f.Name == "encoding" {
		return "base64"
	}
	if f.Name == "content_base64" {
		return "cHJvYmU="
	}
	if f.Name == "tz" {
		return "Pacific/Kiritimati" // a zone that never matches the host zone
	}
	if f.Name == "range" && sample[f.Name] != "30d" {
		return "30d" // a valid range the builders accept
	}
	if f.Name == "owner" {
		if sample[f.Name] == "job" {
			return "skill"
		}
		return "job"
	}
	return "probe"
}

// TestGateKeysAreRoutes: a gate looks up the pattern of the mux, so a key
// that no route registers protects nothing.
func TestGateKeysAreRoutes(t *testing.T) {
	t.Parallel()
	mux := mcpTestMux()
	param := regexp.MustCompile(`\{[^}]+\}`)
	check := func(gate, key string) {
		if key == "/mcp" {
			return
		}
		method, path, _ := strings.Cut(key, " ")
		req, err := http.NewRequest(method, param.ReplaceAllString(path, "x"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, pattern := mux.Handler(req); pattern != key {
			t.Errorf("%s gate: key %q hits route %q", gate, key, pattern)
		}
	}
	for key := range newConfirmGate().routes {
		check("confirm", key)
	}
	for key := range newScopeGate(mux).policies {
		check("scope", key)
	}
	for key := range memberRoutes {
		check("member", key)
	}
	remote := newRemoteGate(mux)
	for _, keys := range []map[string]bool{remote.deny, remote.denyMobile, remote.reads} {
		for key := range keys {
			check("remote", key)
		}
	}
}
