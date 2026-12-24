package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/mcpclient"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/urfave/cli/v3"
)

func mcpCommand() *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "connect an MCP client to this daemon",
		Commands: []*cli.Command{
			{
				Name:  "config",
				Usage: "print the config block for one client",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "client", Value: "json", Usage: "claude-desktop, claude, codex, grok, opencode, opencode2, cursor, vscode, or json"},
					&cli.BoolFlag{Name: "command", Usage: "print the add command instead of the config file block"},
					&cli.BoolFlag{Name: "remote", Usage: "print the Trebi Cloud URL and the steps for Claude and ChatGPT"},
				},
				Action: runMCPConfig,
			},
			{
				Name:    "install",
				Aliases: []string{"add"},
				Usage:   "add Trebi to the settings of one AI app on this machine",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "client", Value: "claude", Usage: "claude-desktop, claude, codex, grok, opencode, or opencode2"},
					&cli.BoolFlag{Name: "dry-run", Usage: "print the command or the file change without running it"},
					&cli.BoolFlag{Name: "replace", Usage: "replace a Trebi entry that has another address"},
				},
				Action: runMCPInstall,
			},
			{
				Name:    "remove",
				Aliases: []string{"rm"},
				Usage:   "take the entry that Trebi made out of the settings of one AI app",
				Flags:   []cli.Flag{&cli.StringFlag{Name: "client", Required: true, Usage: "claude-desktop, claude, codex, grok, opencode, or opencode2"}},
				Action:  runMCPRemove,
			},
			{
				Name:  "status",
				Usage: "show which AI apps on this machine have Trebi",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "json", Usage: "print the API payload"},
				},
				Action: runMCPStatus,
			},
			{
				Name:   "serve",
				Usage:  "bridge stdio JSON-RPC to the daemon /mcp endpoint",
				Action: runMCPServe,
			},
		},
	}
}

// mcpConn reads the local daemon endpoint. It is offline-capable: it reads
// api.json and never calls the daemon.
func mcpConn() (mcpclient.Target, error) {
	client, err := apiJSONClient()
	if err != nil {
		return mcpclient.Target{}, err
	}
	if client.base == "" {
		return mcpclient.Target{}, fmt.Errorf("api.json carries no url (is trebid running?)")
	}
	exe, err := mcpclient.RunningExe()
	if err != nil {
		return mcpclient.Target{}, err
	}
	return mcpclient.Target{URL: client.base + "/mcp", Exe: exe}, nil
}

func runMCPConfig(_ context.Context, c *cli.Command) error {
	if c.Bool("remote") {
		return runMCPConfigRemote(c)
	}
	target, err := mcpConn()
	if err != nil {
		return err
	}
	id, err := mcpclient.ParseID(c.String("client"))
	if err != nil {
		return err
	}
	if c.Bool("command") {
		argv, err := target.AddCommand(id)
		if err != nil {
			return err
		}
		fmt.Fprintln(outWriter(c), strings.Join(argv, " "))
		return nil
	}
	block, err := target.Block(id)
	if err != nil {
		return err
	}
	fmt.Fprint(outWriter(c), block)
	return nil
}

// runMCPConfigRemote prints the remote MCP URL. The client does the OAuth
// flow, so the output holds no secret.
func runMCPConfigRemote(c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var st struct {
		Linked    bool   `json:"linked"`
		RemoteMCP bool   `json:"remote_mcp"`
		McpURL    string `json:"mcp_url"`
	}
	if err := client.GetJSON("/v1/cloud/status", &st); err != nil {
		return err
	}
	w := outWriter(c)
	switch {
	case !st.Linked:
		return fmt.Errorf("this machine is not linked to Trebi Cloud; run trebi cloud link first")
	case st.McpURL == "":
		return fmt.Errorf("Trebi Cloud has not sent the remote URL yet; check trebi cloud status")
	}
	fmt.Fprintln(w, st.McpURL)
	if !st.RemoteMCP {
		fmt.Fprintln(w, "\nRemote access is off. Turn it on: trebi config set cloud.remote_mcp true")
	}
	fmt.Fprintln(w, "\nClaude: Settings > Connectors > Add custom connector > paste the URL.")
	fmt.Fprintln(w, "Claude Code: claude mcp add --transport http trebi "+st.McpURL)
	fmt.Fprintln(w, "Grok: grok.com/connectors > New Connector > Custom > paste the URL.")
	fmt.Fprintln(w, "Grok CLI: grok mcp add trebi "+st.McpURL+", then grok mcp login trebi.")
	fmt.Fprintln(w, "ChatGPT: Settings > Apps > Advanced > Developer mode > Create app > paste the URL.")
	return nil
}

// runMCPStatus asks the daemon which AI apps on this machine have Trebi.
func runMCPStatus(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Clients []mcpclient.Status `json:"clients"`
	}
	raw, err := client.GetRaw(request.BuildMCPClientsPath())
	if err != nil {
		return err
	}
	if c.Bool("json") {
		_, err = fmt.Fprintln(outWriter(c), strings.TrimSpace(string(raw)))
		return err
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	tbl := newTable(outWriter(c), []string{"App", "On this machine", "Trebi", "Address"})
	for _, s := range body.Clients {
		present, trebi := "no", "not added"
		if s.Present {
			present = "yes"
		}
		switch {
		case s.Local:
			trebi = "added"
		case s.Added:
			trebi = "other address"
		}
		tbl.AppendRow(table.Row{s.Label, present, trebi, dash(s.Entry)})
	}
	tbl.Render()
	return nil
}

// runMCPInstall adds Trebi to one app through the daemon.
func runMCPInstall(_ context.Context, c *cli.Command) error {
	id, err := mcpclient.ParseID(c.String("client"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("dry-run") {
		target, err := mcpConn()
		if err != nil {
			return err
		}
		if argv, err := target.AddCommand(id); err == nil {
			fmt.Fprintln(w, strings.Join(argv, " "))
			return nil
		}
		var file string
		switch id {
		case mcpclient.ClaudeDesktop:
			file = "~/Library/Application Support/Claude/claude_desktop_config.json"
		case mcpclient.OpenCode:
			file = "~/.config/opencode/opencode.json"
		default:
			return fmt.Errorf("client %q %w; use trebi mcp config --client %[1]s", string(id), mcpclient.ErrNoAdd)
		}
		block, err := target.Block(id)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Merge into %s:\n%s", file, block)
		return nil
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res mcpclient.Result
	if err := client.DoHTTP(request.BuildMCPClientAdd(string(id), c.Bool("replace")), &res); err != nil {
		return err
	}
	if res.Already {
		fmt.Fprintf(w, "%s already has Trebi\n", res.Label)
		return nil
	}
	fmt.Fprintf(w, "Added Trebi to %s\n", res.Label)
	if res.Restart {
		fmt.Fprintf(w, "Restart %s to load it.\n", res.Label)
	}
	return nil
}

func runMCPRemove(_ context.Context, c *cli.Command) error {
	id, err := mcpclient.ParseID(c.String("client"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var st mcpclient.Status
	if err := client.DoHTTP(request.BuildMCPClientRemove(string(id)), &st); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "The entry of Trebi is not in %s\n", st.Label)
	return nil
}

// runMCPServe bridges stdio JSON-RPC to the daemon /mcp endpoint, so a client
// that speaks stdio only reaches the same catalog.
func runMCPServe(ctx context.Context, c *cli.Command) error {
	target, err := mcpConn()
	if err != nil {
		return err
	}
	return newMCPBridge(target).run(ctx, os.Stdin, outWriter(c))
}

// mcpBridge forwards one JSON-RPC message at a time to the daemon.
type mcpBridge struct {
	target  mcpclient.Target
	http    *http.Client
	session string
	// secretPut sends the PUT of a secret set. Tests inject a stub.
	secretPut func(request.HTTPRequest) ([]byte, error)
	// envPut sends the PUT of a tool env set. Tests inject a stub.
	envPut func(request.HTTPRequest) ([]byte, error)
	// filePut sends the file of app file_put. Tests inject a stub.
	filePut func(request.HTTPRequest) ([]byte, error)
	// refresh re-reads api.json. Tests inject a stub; production uses mcpConn.
	refresh func() (mcpclient.Target, error)
}

func newMCPBridge(target mcpclient.Target) *mcpBridge {
	return &mcpBridge{target: target, http: &http.Client{}, refresh: mcpConn}
}

// run reads one JSON message per line and writes one reply per line. A
// notification, which carries no id, expects no reply.
func (b *mcpBridge) run(ctx context.Context, in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(in)
	for {
		var msg json.RawMessage
		if err := dec.Decode(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if reply, ok, err := b.secretFileCall(msg); err != nil {
			return err
		} else if ok {
			if _, err := fmt.Fprintln(out, string(reply)); err != nil {
				return err
			}
			continue
		}
		outPath, msg := b.attachmentOut(msg)
		reply, err := b.forward(ctx, msg)
		if err != nil {
			return err
		}
		if outPath != "" && len(reply) > 0 {
			reply, err = b.writeFileReply(reply, outPath)
			if err != nil {
				return err
			}
		}
		if len(reply) == 0 {
			continue
		}
		if _, err := fmt.Fprintln(out, string(reply)); err != nil {
			return err
		}
	}
}

// secretFileCall answers a secret set that names a value_file. The bridge
// runs on the client machine: it reads the file here and sends the PUT to the
// daemon like trebi secret set --from-file. The value never goes through /mcp
// and never reaches the client transcript. Any other message gives handled
// false, and the caller forwards it.
func (b *mcpBridge) secretFileCall(msg json.RawMessage) (reply []byte, handled bool, err error) {
	var frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Action string         `json:"action"`
				Input  map[string]any `json:"input"`
			} `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(msg, &frame) != nil || frame.Method != "tools/call" {
		return nil, false, nil
	}
	isSecret := frame.Params.Name == "secret" && frame.Params.Arguments.Action == "set"
	isToolEnv := frame.Params.Name == "tool" && frame.Params.Arguments.Action == "env_set"
	isAppFile := frame.Params.Name == "app" && frame.Params.Arguments.Action == "file_put"
	if !isSecret && !isToolEnv && !isAppFile {
		return nil, false, nil
	}
	input := frame.Params.Arguments.Input
	if !isAppFile {
		if path, _ := input["value_file"].(string); path == "" {
			return nil, false, nil
		}
		if _, raw := input["value"]; raw {
			return nil, false, nil // the daemon refuses a raw value
		}
	}
	var text string
	var isErr bool
	switch {
	case isAppFile:
		text, isErr = b.putAppFile(input)
	case isToolEnv:
		text, isErr = b.putToolEnvFile(input)
	default:
		text, isErr = b.putSecretFile(input)
	}
	out, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": frame.ID,
		"result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}},
			"isError": isErr,
		},
	})
	return out, true, err
}

// putSecretFile sends the PUT of one secret set. It returns the reply text.
func (b *mcpBridge) putSecretFile(input map[string]any) (string, bool) {
	fail := func(code, msg string) (string, bool) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": msg}})
		return string(body), true
	}
	name, _ := input["name"].(string)
	if name == "" {
		return fail("validation", `input field "name" is required`)
	}
	resolved, err := tools.ResolveValueFile(input)
	if err != nil {
		return fail("validation", err.Error())
	}
	str := func(k string) string { v, _ := resolved[k].(string); return v }
	req := request.BuildSecretPut(name, request.SecretPut{
		Value: str("value"), Source: str("source"), Ref: str("ref"), Folder: str("folder"), Field: str("field"),
	})
	do := b.secretPut
	if do == nil {
		do = putViaClient
	}
	body, err := do(req)
	var se *StatusError
	switch {
	case errors.As(err, &se):
		return string(se.Body), true
	case err != nil:
		return fail("internal", err.Error())
	}
	return string(body), false
}

// putToolEnvFile sends the PUT of one tool env set. It returns the reply text.
func (b *mcpBridge) putToolEnvFile(input map[string]any) (string, bool) {
	fail := func(code, msg string) (string, bool) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": msg}})
		return string(body), true
	}
	name, _ := input["name"].(string)
	if name == "" {
		return fail("validation", `input field "name" is required`)
	}
	key, _ := input["key"].(string)
	if key == "" {
		return fail("validation", `input field "key" is required`)
	}
	resolved, err := tools.ResolveValueFile(input)
	if err != nil {
		return fail("validation", err.Error())
	}
	value, _ := resolved["value"].(string)
	req := request.BuildToolEnvSet(name, key, value)
	do := b.envPut
	if do == nil {
		do = putViaClient
	}
	body, err := do(req)
	var se *StatusError
	switch {
	case errors.As(err, &se):
		return string(se.Body), true
	case err != nil:
		return fail("internal", err.Error())
	}
	return string(body), false
}

// putAppFile reads the file of app file_put on this machine and sends it. It returns the reply text.
func (b *mcpBridge) putAppFile(input map[string]any) (string, bool) {
	fail := func(code, msg string) (string, bool) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code, "message": msg}})
		return string(body), true
	}
	req, err := tools.FileRequest(input)
	if err != nil {
		return fail("validation", err.Error())
	}
	do := b.filePut
	if do == nil {
		do = putViaClient
	}
	body, err := do(req)
	var se *StatusError
	switch {
	case errors.As(err, &se):
		return string(se.Body), true
	case err != nil:
		return fail("internal", err.Error())
	}
	return string(body), false
}

// putViaClient sends one request to the local daemon with the CLI client.
func putViaClient(req request.HTTPRequest) ([]byte, error) {
	client, err := apiJSONClient()
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := client.DoHTTP(req, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// attachmentOut pulls the client-side `out` field of email.attachment before
// the call reaches the daemon, and returns the path plus the call without
// it. The bridge writes the bytes to that path after the reply, so an
// attachment never rides a transcript and the daemon never sees the path.
func (b *mcpBridge) attachmentOut(msg json.RawMessage) (string, json.RawMessage) {
	var frame struct {
		Method string `json:"method"`
		Params struct {
			Name      string `json:"name"`
			Arguments struct {
				Action string         `json:"action"`
				Input  map[string]any `json:"input"`
			} `json:"arguments"`
		} `json:"params"`
	}
	if err := json.Unmarshal(msg, &frame); err != nil {
		return "", msg
	}
	if frame.Method != "tools/call" || frame.Params.Name != "email" ||
		frame.Params.Arguments.Action != "attachment" {
		return "", msg
	}
	path, _ := frame.Params.Arguments.Input["out"].(string)
	if path == "" {
		return "", msg
	}
	var full map[string]any
	if err := json.Unmarshal(msg, &full); err != nil {
		return "", msg
	}
	params, _ := full["params"].(map[string]any)
	args, _ := params["arguments"].(map[string]any)
	input, _ := args["input"].(map[string]any)
	delete(input, "out")
	out, err := json.Marshal(full)
	if err != nil {
		return "", msg
	}
	return path, out
}

// writeFileReply decodes one email.attachment reply, writes the base64 bytes
// to the local path, and replaces the reply with the path. An error reply
// passes through unchanged.
func (b *mcpBridge) writeFileReply(reply json.RawMessage, path string) (json.RawMessage, error) {
	var res struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(reply, &res); err != nil || res.Result.IsError || len(res.Result.Content) == 0 {
		return reply, nil
	}
	var payload struct {
		Size          int    `json:"size"`
		ContentBase64 string `json:"content_base64"`
	}
	if err := json.Unmarshal([]byte(res.Result.Content[0].Text), &payload); err != nil || payload.ContentBase64 == "" {
		return reply, nil
	}
	raw, err := base64.StdEncoding.DecodeString(payload.ContentBase64)
	if err != nil {
		return nil, fmt.Errorf("attachment %s: decode: %w", path, err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return nil, fmt.Errorf("attachment %s: %w", path, err)
	}
	res.Result.Content[0].Text = fmt.Sprintf("wrote %s (%d bytes)", path, len(raw))
	out, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// forward posts one message and returns the reply body, empty for a
// notification. A transport error re-reads api.json once so a daemon
// restart on a new port does not kill the stdio session.
func (b *mcpBridge) forward(ctx context.Context, msg json.RawMessage) ([]byte, error) {
	body, err := b.post(ctx, msg)
	if err == nil || !b.retarget() {
		return body, err
	}
	return b.post(ctx, msg)
}

// retarget reloads the daemon URL from api.json. It reports true only when
// the endpoint actually moved, so a dead daemon is not retried in a loop.
func (b *mcpBridge) retarget() bool {
	if b.refresh == nil {
		return false
	}
	next, err := b.refresh()
	if err != nil || next.URL == "" {
		return false
	}
	if next.URL == b.target.URL {
		return false
	}
	b.target = next
	b.session = ""
	return true
}

func (b *mcpBridge) post(ctx context.Context, msg json.RawMessage) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", b.target.URL, bytes.NewReader(msg))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token := os.Getenv("TREBI_RUN_TOKEN"); token != "" {
		req.Header.Set("X-Trebi-Run-Token", token)
	}
	if b.session != "" {
		req.Header.Set("Mcp-Session-Id", b.session)
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		b.session = id
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	return mcpBodyJSON(resp.Header.Get("Content-Type"), body), nil
}

// mcpBodyJSON unwraps an SSE reply to its JSON payload. A JSON reply passes
// through unchanged.
func mcpBodyJSON(contentType string, body []byte) []byte {
	if !strings.HasPrefix(contentType, "text/event-stream") {
		return bytes.TrimSpace(body)
	}
	var last []byte
	for _, line := range bytes.Split(body, []byte("\n")) {
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			last = bytes.TrimSpace(data)
		}
	}
	return last
}
