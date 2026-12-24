package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/mcpclient"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// routeMCP mounts the MCP endpoint at /mcp (no /v1 prefix). Handler() must
// store apiWrapped after this runs: tool dispatch re-enters the audit-wrapped
// mux, not the outer auth layer.
func (s *Server) routeMCP(mux *http.ServeMux) {
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mcpHTTP.ServeHTTP(w, r.WithContext(tools.WithVia(r.Context(), "mcp")))
	}))
}

// routeMCPClients holds the routes that show and change which AI apps use
// Trebi. It is apart from routeMCP, which mounts the handler of the protocol.
func (s *Server) routeMCPClients(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/mcp/clients", s.handleMCPClients)
	mux.HandleFunc("POST /v1/mcp/clients/{client}/add", s.handleMCPClientAdd)
	mux.HandleFunc("DELETE /v1/mcp/clients/{client}", s.handleMCPClientRemove)
}

// mcpNetwork tells whether other machines can reach this daemon, so that an
// app on another machine can use Trebi.
type mcpNetwork struct {
	Configured    bool   `json:"configured"`
	TLS           bool   `json:"tls"`
	Insecure      bool   `json:"insecure"`
	On            bool   `json:"on"`
	URL           string `json:"url"`
	RestartNeeded bool   `json:"restart_needed"`
}

// mcpNetwork compares the config with the bound listener.
func (s *Server) mcpNetwork() mcpNetwork {
	var n mcpNetwork
	cfg, err := config.Load()
	if err != nil || cfg == nil {
		cfg = &config.Config{}
	}
	n.Configured = !cfg.API.Loopback()
	n.TLS = cfg.API.TLSEnabled()
	n.Insecure = cfg.API.TLS.Insecure
	if s.listener == nil {
		return n
	}
	host, port, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		return n
	}
	ip := net.ParseIP(host)
	n.On = ip == nil || !ip.IsLoopback()
	if ip != nil && n.On && !ip.IsUnspecified() {
		n.URL = s.boundMCPURL()
	}
	n.RestartNeeded = s.bindDiffers(cfg.API, ip, port)
	return n
}

// bindDiffers reports whether the config asks for another host, port, or TLS
// than the listener has. A host name that is not an IP is not compared.
func (s *Server) bindDiffers(cfg config.APIConfig, bound net.IP, port string) bool {
	if cfg.TLSEnabled() != (s.scheme == "https") {
		return true
	}
	if p := cfg.PortOrDefault(); p != 0 && strconv.Itoa(p) != port {
		return true
	}
	want := net.ParseIP(cfg.HostOrDefault())
	if want == nil && cfg.Loopback() {
		want = net.IPv4(127, 0, 0, 1)
	}
	if want == nil || bound == nil {
		return false
	}
	sameLoopback := want.IsLoopback() && bound.IsLoopback()
	sameWildcard := want.IsUnspecified() && bound.IsUnspecified()
	return !want.Equal(bound) && !sameLoopback && !sameWildcard
}

func (s *Server) handleMCPClients(w http.ResponseWriter, r *http.Request) {
	target := mcpclient.Target{URL: s.boundMCPURL(), Exe: s.exe}
	clients, err := s.toolbed.MCPClients(r.Context(), target)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"clients":   clients,
		"local_url": target.URL,
		"exe":       s.exe,
		"network":   s.mcpNetwork(),
	})
}

func (s *Server) handleMCPClientAdd(w http.ResponseWriter, r *http.Request) {
	if !onThisMachine(r) {
		writeForbidden(w, "Adding Trebi to an app works only on this machine.")
		return
	}
	id, err := mcpclient.ParseID(r.PathValue("client"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	var body struct {
		Replace bool `json:"replace"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	res, err := s.toolbed.AddMCPClient(r.Context(), id, mcpclient.Target{URL: s.boundMCPURL(), Exe: s.exe})
	var other *mcpclient.OtherEntryError
	switch {
	case errors.Is(err, mcpclient.ErrNotPresent):
		writeErr(w, http.StatusNotFound, "not_found", id.Label()+" is not on this machine. Install "+id.Label()+" first.")
	case errors.Is(err, mcpclient.ErrNoAdd), errors.Is(err, mcpclient.ErrJSONC):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.As(err, &other):
		writeErrDetails(w, http.StatusConflict, "conflict", err.Error(), map[string]string{"entry": other.Entry})
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	default:
		if !res.Already {
			s.appendBus(r.Context(), store.BusEvent{Topic: "system.mcp_client_added", Attrs: map[string]string{"client": string(id)}})
		}
		writeJSON(w, http.StatusOK, res)
	}
}

// handleMCPClientRemove takes the entry that Trebi made out of one AI app.
func (s *Server) handleMCPClientRemove(w http.ResponseWriter, r *http.Request) {
	if !onThisMachine(r) {
		writeForbidden(w, "Removing Trebi from an app works only on this machine.")
		return
	}
	id, err := mcpclient.ParseID(r.PathValue("client"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	st, err := s.toolbed.RemoveMCPClient(r.Context(), id, mcpclient.Target{URL: s.boundMCPURL(), Exe: s.exe})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// newMCPHandler builds the stateless streamable HTTP handler over the
// registry's MCP server (shared with the native harness).
func (s *Server) newMCPHandler() http.Handler {
	srv := s.toolsReg.MCPServer(&mcp.Implementation{Name: "trebi", Version: Version})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
}

// remoteMCPHeaders are the only request headers a forwarded MCP call keeps.
var remoteMCPHeaders = []string{
	"content-type", "accept", "mcp-protocol-version", "mcp-method", "mcp-name", "mcp-session-id",
}

// ServeRemoteMCP runs one cloud-forwarded MCP POST in-process. It trusts the
// socket, not the request: the actor and scope come from the frame.
func (s *Server) ServeRemoteMCP(ctx context.Context, f cloudlink.McpRequest) cloudlink.McpResponse {
	ctx = tools.WithActor(ctx, tools.Actor{
		Kind:   tools.ActorRemote,
		Name:   "remote:" + f.ClientLabel(),
		Scopes: f.Scope,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://remote.mcp/mcp", strings.NewReader(f.Body))
	if err != nil {
		return cloudlink.McpResponse{Status: http.StatusBadRequest, Headers: map[string]string{}}
	}
	for _, k := range remoteMCPHeaders {
		if v := f.Headers[k]; v != "" {
			req.Header.Set(k, v)
		}
	}
	rec := &mcpRecorder{header: http.Header{}}
	req = req.WithContext(tools.WithVia(req.Context(), "mcp"))
	s.mcpHTTP.ServeHTTP(rec, req)
	code := rec.code
	if code == 0 {
		code = http.StatusOK
	}
	headers := map[string]string{}
	for _, k := range []string{"Content-Type", "Mcp-Session-Id"} {
		if v := rec.header.Get(k); v != "" {
			headers[strings.ToLower(k)] = v
		}
	}
	return cloudlink.McpResponse{Status: code, Headers: headers, Body: rec.body.String()}
}

var _ cloudlink.McpSink = (*Server)(nil)

// Dispatch serves one built /v1 request through the audited, confirm-gated mux.
// The local API carries no auth, so there is nothing to skip: every caller is
// already the daemon owner, whether it arrives over /mcp, over /v1, or from the
// native tool loop inside the daemon.
// Native passes actor=assistant and the run ID via tools.WithActor so
// auditMiddleware can attribute the call.
func (s *Server) Dispatch(ctx context.Context, built request.HTTPRequest) (int, []byte, error) {
	if s.apiWrapped == nil {
		return 0, nil, fmt.Errorf("dispatch: handler not mounted")
	}
	var reader *bytes.Reader
	if len(built.Raw) > 0 {
		reader = bytes.NewReader(built.Raw)
	} else if built.Body != nil {
		b, err := json.Marshal(built.Body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(b)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, built.Method, "http://mcp.internal"+built.Path, reader)
	if err != nil {
		return 0, nil, err
	}
	switch {
	case built.ContentType != "":
		req.Header.Set("Content-Type", built.ContentType)
	case len(built.Raw) > 0:
		req.Header.Set("Content-Type", "application/octet-stream")
	case built.Body != nil:
		req.Header.Set("Content-Type", "application/json")
	}
	if built.IfMatch != "" {
		req.Header.Set("If-Match", built.IfMatch)
	}
	if a, ok := tools.ActorFrom(ctx); ok {
		req.Header.Set(tools.HeaderActor, a.Name)
		req.Header.Set(tools.HeaderRunID, a.RunID)
		if a.Token != "" {
			req.Header.Set(tools.HeaderRunToken, a.Token)
		}
	}
	rec := &mcpRecorder{header: http.Header{}}
	if err := serveInProcess(s.apiWrapped, rec, req); err != nil {
		return 0, nil, err
	}
	code := rec.code
	if code == 0 {
		code = http.StatusOK
	}
	return code, rec.body.Bytes(), nil
}

var _ tools.Dispatcher = (*Server)(nil)

// serveInProcess makes an error of the abort that a handler uses to cut a connection: no server takes the panic here.
func serveInProcess(h http.Handler, w http.ResponseWriter, r *http.Request) (err error) {
	defer func() {
		switch v := recover(); v {
		case nil:
		case http.ErrAbortHandler:
			err = errors.New("dispatch: the reply stopped before its end")
		default:
			panic(v)
		}
	}()
	h.ServeHTTP(w, r)
	return nil
}

// mcpRecorder captures one in-process response. Flush exists because the
// /v1/stream dump handler requires an http.Flusher.
type mcpRecorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *mcpRecorder) Header() http.Header { return r.header }

func (r *mcpRecorder) Write(p []byte) (int, error) { return r.body.Write(p) }

func (r *mcpRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}

func (r *mcpRecorder) Flush() {}
