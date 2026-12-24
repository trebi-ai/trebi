package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeTools(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/tools", s.handleToolList)
	mux.HandleFunc("POST /v1/tools", s.handleToolAdd)
	mux.HandleFunc("GET /v1/tools/hooks", s.handleToolHooks)
	mux.HandleFunc("PUT /v1/tools/hooks", s.handleToolHooksSet)
	mux.HandleFunc("GET /v1/tools/instructions", s.handleToolInstructions)
	mux.HandleFunc("GET /v1/tools/instructions/diff", s.handleToolInstructionsDiff)
	mux.HandleFunc("PUT /v1/tools/instructions", s.handleToolInstructionsSet)
	mux.HandleFunc("POST /v1/tools/instructions/import", s.handleToolInstructionsImport)
	mux.HandleFunc("POST /v1/tools/instructions/scan", s.handleToolInstructionsScan)
	mux.HandleFunc("POST /v1/tools/sync", s.handleToolSync)
	mux.HandleFunc("POST /v1/tools/import", s.handleToolImport)
	mux.HandleFunc("GET /v1/tools/used", s.handleToolsUsed)
	mux.HandleFunc("POST /v1/tools/asks/{id}/add", s.handleToolAsk((*toolbed.Service).AddAsk))
	mux.HandleFunc("POST /v1/tools/asks/{id}/check", s.handleToolAsk((*toolbed.Service).CheckAsk))
	mux.HandleFunc("POST /v1/tools/asks/{id}/dismiss", s.handleToolAsk((*toolbed.Service).DismissAsk))
	mux.HandleFunc("GET /v1/tools/{name}", s.handleToolGet)
	mux.HandleFunc("DELETE /v1/tools/{name}", s.handleToolRemove)
	mux.HandleFunc("POST /v1/tools/{name}/pin", s.handleToolPin)
	mux.HandleFunc("GET /v1/tools/{name}/mcp", s.handleToolMCP)
	mux.HandleFunc("POST /v1/tools/{name}/mcp", s.handleToolMCP)
	mux.HandleFunc("DELETE /v1/tools/{name}/mcp", s.handleToolMCP)
	mux.HandleFunc("POST /v1/tools/{name}/login", s.handleToolLogin)
	mux.HandleFunc("POST /v1/tools/{name}/logout", s.handleToolLogout)
	mux.HandleFunc("PUT /v1/tools/{name}/env/{key}", s.handleToolEnvSet)
	mux.HandleFunc("DELETE /v1/tools/{name}/env/{key}", s.handleToolEnvRemove)
	mux.HandleFunc("GET /v1/workspaces/{id}/tools", s.handleWorkspaceTools)
	mux.HandleFunc("POST /v1/workspaces/{id}/tools", s.handleWorkspaceToolAdd)
	mux.HandleFunc("DELETE /v1/workspaces/{id}/tools/{name}", s.handleWorkspaceToolRemove)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents/{agent}/tools", s.handleAgentTools)
	mux.HandleFunc("POST /v1/workspaces/{id}/agents/{agent}/tools", s.handleAgentToolAdd)
	mux.HandleFunc("DELETE /v1/workspaces/{id}/agents/{agent}/tools/{name}", s.handleAgentToolRemove)
}

// BindToolbed swaps in the daemon's toolbed service.
func (s *Server) BindToolbed(t *toolbed.Service) {
	bind(&s.toolbed, t)
	if s.toolbed != nil && s.listener != nil {
		s.toolbed.SetLocalURL(s.localURL())
	}
}

// writeToolErr maps a toolbed error to the error envelope.
func writeToolErr(w http.ResponseWriter, err error) {
	var inUse *toolbed.InUseError
	var confirm *toolbed.ConfirmRequiredError
	switch {
	case errors.As(err, &inUse):
		writeErrDetails(w, http.StatusConflict, "conflict", err.Error(), map[string]any{"workspaces": inUse.Workspaces})
	case errors.As(err, &confirm):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"confirm_required": true, "plan": confirm.Plan})
	case errors.Is(err, toolbed.ErrNotFound), errors.Is(err, workspaces.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, toolbed.ErrInvalid), errors.Is(err, tbh.ErrUnknownHarness):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, toolbed.ErrLayerOff), errors.Is(err, toolbed.ErrNoSource), errors.Is(err, toolbed.ErrAskClosed),
		errors.Is(err, toolbed.ErrNeedsTerminal),
		errors.Is(err, atb.ErrNoMismatch), errors.Is(err, atb.ErrSystemOnly),
		errors.Is(err, atb.ErrReadOnly), errors.Is(err, atb.ErrNeedsAnswer):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusBadGateway, "download_failed", err.Error())
	}
}

func (s *Server) handleToolList(w http.ResponseWriter, r *http.Request) {
	items, err := s.toolbed.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	hooks, err := s.toolbed.Hooks(r.Context())
	if err != nil {
		hooks = toolbed.HookState{State: toolbed.HooksUnavailable, Harnesses: []toolbed.HarnessHook{}}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "hooks": hooks})
}

func (s *Server) handleToolGet(w http.ResponseWriter, r *http.Request) {
	t, err := s.toolbed.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleToolAdd(w http.ResponseWriter, r *http.Request) {
	var b toolbed.AddOpts
	if !decodeBody(w, r, &b) {
		return
	}
	b.WorkspaceID = s.workspaceID(r.Context(), b.WorkspaceID)
	t, err := s.toolbed.Add(r.Context(), b)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleToolRemove(w http.ResponseWriter, r *http.Request) {
	if err := s.toolbed.Remove(r.Context(), r.PathValue("name")); err != nil {
		writeToolErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleToolPin(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Keep bool `json:"keep"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	t, err := s.toolbed.Pin(r.Context(), r.PathValue("name"), b.Keep)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (s *Server) handleToolLogin(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.Login(r.Context(), r.PathValue("name"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleToolLogout(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.Logout(r.Context(), r.PathValue("name"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleToolEnvSet(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Value string `json:"value"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	if b.Value == "" {
		writeErr(w, http.StatusBadRequest, "validation", "value is required")
		return
	}
	out, err := s.toolbed.SetEnv(r.Context(), r.PathValue("name"), r.PathValue("key"), b.Value)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleToolEnvRemove(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.DeleteEnv(r.Context(), r.PathValue("name"), r.PathValue("key"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleToolSync(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Workspace string `json:"workspace"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	res, err := s.toolbed.Sync(r.Context(), s.workspaceID(r.Context(), b.Workspace))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleToolImport(w http.ResponseWriter, r *http.Request) {
	var b toolbed.ImportOpts
	if !decodeBody(w, r, &b) {
		return
	}
	res, err := s.toolbed.Import(r.Context(), b)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleToolsUsed gives the tools that runs used in the window and that no
// tool list of Trebi or of a workspace has. The query workspace limits the
// runs to one workspace; since is "30d" or a Go duration.
func (s *Server) handleToolsUsed(w http.ResponseWriter, r *http.Request) {
	res, err := s.toolbed.Used(r.Context(), toolbed.UsedOpts{
		WorkspaceID: r.URL.Query().Get("workspace"),
		Since:       r.URL.Query().Get("since"),
	})
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// sinceParam reads the window of a query: "30d" or a Go duration. Empty is
// 30 days.
func sinceParam(v string) (time.Duration, error) {
	if v == "" {
		return 30 * 24 * time.Hour, nil
	}
	if d, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("since %q is not a number of days", v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("since %q is not a duration", v)
	}
	return d, nil
}

func (s *Server) handleToolHooks(w http.ResponseWriter, r *http.Request) {
	h, err := s.toolbed.Hooks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) handleToolHooksSet(w http.ResponseWriter, r *http.Request) {
	var b struct {
		On *bool `json:"on"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	if b.On == nil {
		writeErr(w, http.StatusBadRequest, "validation", "on is required")
		return
	}
	h, err := s.toolbed.SetHooks(r.Context(), *b.On)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, h)
}

func (s *Server) handleToolInstructions(w http.ResponseWriter, r *http.Request) {
	st, err := s.toolbed.Instructions(r.Context())
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleToolInstructionsDiff(w http.ResponseWriter, r *http.Request) {
	diffs, err := s.toolbed.InstructionDiff(r.Context(), r.URL.Query().Get("harness"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": diffs})
}

func (s *Server) handleToolInstructionsSet(w http.ResponseWriter, r *http.Request) {
	var b toolbed.InstructionSetOpts
	if !decodeBody(w, r, &b) {
		return
	}
	rep, err := s.toolbed.SetInstructions(r.Context(), b)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleToolInstructionsImport(w http.ResponseWriter, r *http.Request) {
	var b toolbed.InstructionImportOpts
	if !decodeBody(w, r, &b) {
		return
	}
	rep, err := s.toolbed.ImportInstructions(r.Context(), b)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleToolInstructionsScan(w http.ResponseWriter, r *http.Request) {
	var b toolbed.InstructionScanOpts
	if !decodeBody(w, r, &b) {
		return
	}
	scan, err := s.toolbed.ScanInstructions(r.Context(), b)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, scan)
}

func (s *Server) handleWorkspaceTools(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.Needs(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleWorkspaceToolAdd(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	if b.Name == "" {
		writeErr(w, http.StatusBadRequest, "validation", "name is required")
		return
	}
	out, err := s.toolbed.AddNeed(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), b.Name)
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAgentTools(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.AgentSet(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), r.PathValue("agent"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAgentToolAdd(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
		From string `json:"from"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	out, err := s.toolbed.AddAgentTool(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), r.PathValue("agent"), toolbed.AddOpts{Name: b.Name, From: b.From})
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAgentToolRemove(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.RemoveAgentTool(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), r.PathValue("agent"), r.PathValue("name"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleToolMCP forwards one MCP request of a run or a conversation to a
// server that it was given: the one of a toolbed tool, else a run item.
func (s *Server) handleToolMCP(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	a, _ := tools.ActorFrom(r.Context())
	var given []string
	harnessName := ""
	switch {
	case a.RunID != "":
		run, err := s.runs.Get(r.Context(), a.RunID)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid run token")
			return
		}
		harnessName = run.Harness
		if run.Tools != nil {
			given = run.Tools.MCP
		}
	case a.Kind == "assistant" && a.Conversation != "":
		rec, err := s.asstStore.Get(r.Context(), a.Conversation)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "invalid run token")
			return
		}
		given, harnessName = rec.ToolMCP, rec.Harness
	default:
		writeErr(w, http.StatusUnauthorized, "unauthorized", "a run token is required")
		return
	}
	if !slices.Contains(given, name) {
		writeErr(w, http.StatusForbidden, "forbidden", "this run has no MCP server of "+name)
		return
	}
	call := connectors.ToolMCPCall{Tool: name, RunID: a.RunID}
	err := toolbed.ErrNotFound // a conversation has only run items
	if a.RunID != "" {
		call.Upstream, err = s.toolbed.ToolMCPUpstream(r.Context(), name, a.RunID)
	}
	if errors.Is(err, toolbed.ErrNotFound) {
		up, err := s.runItems.Upstream(r.Context(), name, harnessName)
		if err != nil {
			writeItemResult(w, 0, nil, err)
			return
		}
		call.Server = up
	} else if err != nil {
		writeToolErr(w, err)
		return
	}
	proxy := connectors.NewMCPProxy(nil, nil, nil).WithToolMCPAuth(s.toolbed)
	if err := proxy.ServeTool(w, r, call); err != nil {
		writeToolErr(w, err)
	}
}

func (s *Server) handleWorkspaceToolRemove(w http.ResponseWriter, r *http.Request) {
	out, err := s.toolbed.RemoveNeed(r.Context(), s.workspaceID(r.Context(), r.PathValue("id")), r.PathValue("name"))
	if err != nil {
		writeToolErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleToolAsk answers a tool ask with op: add, check, or dismiss.
func (s *Server) handleToolAsk(op func(*toolbed.Service, context.Context, string) (toolbed.Ask, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, err := op(s.toolbed, r.Context(), r.PathValue("id"))
		if err != nil {
			writeToolErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	}
}
