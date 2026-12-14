package cloudlink

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	mcpBodyCap   = 4 << 20 // one MCP body, each direction
	mcpSlotCount = 8
	mcpTimeout   = 300 * time.Second
	// mcpHoldWarn is longer than the longest tool long-poll (runs.MaxWait, 120 s).
	mcpHoldWarn = 150 * time.Second

	mcpMethodCap   = 64
	mcpRPCIDCap    = 64
	mcpErrBodyCap  = 4 << 10 // an error reply is always small
	mcpErrMsgCap   = 200
	mcpHeldListCap = 8
)

// JSON-RPC error codes. The cloud uses the same codes for the errors it builds.
const (
	mcpCodeOff     = -32002
	mcpCodeTimeout = -32003
	mcpCodeBusy    = -32004
)

// rpcHead is the JSON-RPC id and method of a request, or of the first
// element of a batch. A body that is not JSON gives the zero value.
type rpcHead struct {
	id     json.RawMessage
	method string
	batch  bool
}

func (f McpRequest) head() rpcHead {
	type call struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	var c call
	var h rpcHead
	if body := strings.TrimSpace(f.Body); strings.HasPrefix(body, "[") {
		var batch []call
		if json.Unmarshal([]byte(body), &batch) != nil || len(batch) == 0 {
			return h
		}
		c, h.batch = batch[0], true
	} else if json.Unmarshal([]byte(body), &c) != nil {
		return h
	}
	h.id, h.method = c.ID, cutRunes(c.Method, mcpMethodCap)
	return h
}

// RPCErrorOf reads the top-level error code and message of a JSON-RPC
// reply, or of the last data line of an SSE reply. It skips a large body.
func RPCErrorOf(contentType, body string) (code int, msg string, ok bool) {
	if len(body) > mcpErrBodyCap {
		return 0, "", false
	}
	if strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
		last := ""
		for _, line := range strings.Split(body, "\n") {
			if rest, found := strings.CutPrefix(strings.TrimRight(line, "\r"), "data:"); found {
				last = rest
			}
		}
		body = last
	}
	var reply struct {
		Error *struct {
			Code    *int   `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &reply) != nil || reply.Error == nil || reply.Error.Code == nil {
		return 0, "", false
	}
	return *reply.Error.Code, cutRunes(reply.Error.Message, mcpErrMsgCap), true
}

func cutRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

type mcpOutcome string

const (
	outcomeOK            mcpOutcome = "ok"
	outcomeRPCError      mcpOutcome = "rpc_error"
	outcomeOff           mcpOutcome = "off"
	outcomeBusy          mcpOutcome = "busy"
	outcomeTimeout       mcpOutcome = "timeout"
	outcomeTooLarge      mcpOutcome = "too_large"
	outcomeReplyTooLarge mcpOutcome = "reply_too_large"
)

func (o mcpOutcome) level(status int) slog.Level {
	switch o {
	case outcomeOK:
		if status >= http.StatusInternalServerError {
			return slog.LevelWarn
		}
		return slog.LevelDebug
	case outcomeRPCError:
		if status >= http.StatusInternalServerError {
			return slog.LevelWarn
		}
		return slog.LevelInfo
	case outcomeOff:
		return slog.LevelInfo
	}
	return slog.LevelWarn
}

// mcpHold is one request that holds a slot.
type mcpHold struct {
	method, client string
	started        time.Time
}

// mcpSlots bounds the concurrent MCP requests and knows who holds them.
type mcpSlots struct {
	mu        sync.Mutex
	size      int
	warnAfter time.Duration
	next      uint64
	held      map[uint64]mcpHold
}

func newMcpSlots(size int, warnAfter time.Duration) *mcpSlots {
	return &mcpSlots{size: size, warnAfter: warnAfter, held: map[uint64]mcpHold{}}
}

// take uses a ticket, not the frame id, so a repeated frame id cannot clash.
func (m *mcpSlots) take(h mcpHold) (ticket uint64, inUse int, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.held) >= m.size {
		return 0, len(m.held), false
	}
	m.next++
	m.held[m.next] = h
	return m.next, len(m.held), true
}

func (m *mcpSlots) give(ticket uint64) {
	m.mu.Lock()
	delete(m.held, ticket)
	m.mu.Unlock()
}

// snapshot lists the holders, oldest first. A nil value holds nothing.
func (m *mcpSlots) snapshot(now time.Time) (inUse int, held []McpHeld) {
	if m == nil {
		return 0, nil
	}
	m.mu.Lock()
	hs := make([]mcpHold, 0, len(m.held))
	for _, h := range m.held {
		hs = append(hs, h)
	}
	m.mu.Unlock()
	sort.Slice(hs, func(i, j int) bool { return hs[i].started.Before(hs[j].started) })
	for _, h := range hs {
		held = append(held, McpHeld{Method: h.method, Client: h.client, AgeMS: now.Sub(h.started).Milliseconds()})
	}
	return len(hs), held
}

// mcpUse gives the slot use to Service.Status.
func (sk *socket) mcpUse() (inUse, size int, held []McpHeld) {
	if sk.mcp == nil {
		return 0, 0, nil
	}
	inUse, held = sk.mcp.snapshot(time.Now())
	return inUse, sk.mcp.size, held
}

type mcpResult struct {
	resp    McpResponse
	outcome mcpOutcome
	inUse   int
	held    []McpHeld // only on busy
}

// handleMcp serves one forwarded MCP request and sends the reply. It runs
// off the read loop, so a slow tool call does not stop heartbeats.
func (sk *socket) handleMcp(ctx context.Context, f McpRequest) {
	start := time.Now()
	head := f.head()
	res := sk.serveMcp(ctx, f, head)
	res.resp.V, res.resp.Type, res.resp.ID = ContractV, "mcp_response", f.ID
	if res.resp.Headers == nil {
		res.resp.Headers = map[string]string{}
	}
	err := sk.writeFrame(res.resp)
	sk.logMcp(ctx, f, head, res, time.Since(start), err)
}

func (sk *socket) serveMcp(ctx context.Context, f McpRequest, head rpcHead) mcpResult {
	if !sk.svc.remoteMCP() {
		return mcpResult{resp: mcpError(head, mcpCodeOff, "Remote access is turned off on this machine. Turn it on in Trebi settings."), outcome: outcomeOff}
	}
	if len(f.Body) > mcpBodyCap {
		r := mcpError(head, mcpCodeBusy, "The request is too large.")
		r.Status = http.StatusRequestEntityTooLarge
		return mcpResult{resp: r, outcome: outcomeTooLarge}
	}
	started := time.Now()
	ticket, inUse, ok := sk.mcp.take(mcpHold{method: head.method, client: f.ClientLabel(), started: started})
	if !ok {
		_, held := sk.mcp.snapshot(started)
		return mcpResult{
			resp:    mcpError(head, mcpCodeBusy, "Your Trebi machine is busy. Try again."),
			outcome: outcomeBusy, inUse: inUse, held: held,
		}
	}
	defer sk.mcp.give(ticket)
	ctx, cancel := context.WithTimeout(ctx, mcpTimeout)
	defer cancel()
	done := make(chan McpResponse, 1)
	// Stop condition: the sink returns; ctx ends only stops the wait.
	go func() { done <- sk.svc.mcp.ServeRemoteMCP(ctx, f) }()
	var warn <-chan time.Time
	if d := sk.mcp.warnAfter; d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		warn = t.C
	}
	var resp McpResponse
wait:
	for {
		select {
		case resp = <-done:
			break wait
		case <-warn:
			sk.svc.log.WarnContext(ctx, "cloud.mcp_held", "id", f.ID, "rpc_id", cutRunes(string(head.id), mcpRPCIDCap), "method", head.method,
				"client", f.ClientLabel(), "held_ms", time.Since(started).Milliseconds(), "slots_in_use", inUse)
		case <-ctx.Done():
			return mcpResult{resp: mcpError(head, mcpCodeTimeout, "The tool call took too long."), outcome: outcomeTimeout, inUse: inUse}
		}
	}
	if len(resp.Body) > mcpBodyCap {
		r := mcpError(head, mcpCodeBusy, "The reply is too large.")
		r.Status = http.StatusBadGateway
		return mcpResult{resp: r, outcome: outcomeReplyTooLarge, inUse: inUse}
	}
	return mcpResult{resp: resp, outcome: outcomeOK, inUse: inUse}
}

// logMcp writes the one record of a request. It never holds the body, the
// params, or the tool arguments; only the reply error code and message.
func (sk *socket) logMcp(ctx context.Context, f McpRequest, head rpcHead, res mcpResult, took time.Duration, writeErr error) {
	resp := res.resp
	args := []any{
		"id", f.ID, "rpc_id", cutRunes(string(head.id), mcpRPCIDCap), "method", head.method, "client", f.ClientLabel(),
		"status", resp.Status, "duration_ms", took.Milliseconds(), "req_bytes", len(f.Body), "res_bytes", len(resp.Body),
	}
	code, msg, isErr := RPCErrorOf(resp.Headers["content-type"], resp.Body)
	if res.outcome == outcomeOK && (isErr || resp.Status >= http.StatusBadRequest) {
		res.outcome = outcomeRPCError
	}
	args = append(args, "outcome", string(res.outcome))
	if isErr {
		args = append(args, "rpc_code", code, "rpc_error", msg)
	}
	if res.outcome != outcomeOff && res.outcome != outcomeTooLarge {
		args = append(args, "slots_in_use", res.inUse)
	}
	if len(res.held) > 0 {
		args = append(args, "held", heldList(res.held), "oldest_ms", res.held[0].AgeMS)
	}
	level := res.outcome.level(resp.Status)
	if writeErr != nil {
		level = slog.LevelWarn
		args = append(args, "err", writeErr)
	}
	sk.svc.log.Log(ctx, level, "cloud.mcp_request", args...)
}

func heldList(held []McpHeld) string {
	if len(held) > mcpHeldListCap {
		held = held[:mcpHeldListCap]
	}
	parts := make([]string, len(held))
	for i, h := range held {
		parts[i] = fmt.Sprintf("%s %s %ds", h.Method, h.Client, h.AgeMS/1000)
	}
	return strings.Join(parts, "; ")
}

// mcpError builds a JSON-RPC error reply for the request id. A
// notification or a batch has no single id and gets 202 with no body.
func mcpError(head rpcHead, code int, msg string) McpResponse {
	if head.batch || len(head.id) == 0 || string(head.id) == "null" {
		return McpResponse{Status: http.StatusAccepted, Headers: map[string]string{}}
	}
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      head.id,
		"error":   map[string]any{"code": code, "message": msg},
	})
	return McpResponse{
		Status:  http.StatusOK,
		Headers: map[string]string{"content-type": "application/json"},
		Body:    string(body),
	}
}
