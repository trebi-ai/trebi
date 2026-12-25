package connectors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// ResolveActions resolves connection slugs or ids into the actions a run
// receives, with the layer of the workspace. An unknown name, an inherited
// name, a disabled name, or a connector with no actions block is an error;
// runs turns it into ErrActionsInvalid. A CLI action gets the state and
// cache folders of its connection (D10), so one run can use the CLI actions
// of one connection per type only. modes maps a slug or an id to its send
// mode. A connection that sends through Trebi gets no tool of its own for
// that; the run sends with trebi channel send.
func (s *Service) ResolveActions(ctx context.Context, workspaceID string, names []string, modes map[string]job.SendMode) ([]runs.ConnectorAction, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out := make([]runs.ConnectorAction, 0, len(names))
	cliTypes := map[string]string{}
	for _, name := range names {
		act, err := s.resolveAction(ctx, workspaceID, name, modes, cliTypes)
		if err != nil {
			return nil, err
		}
		out = append(out, act)
	}
	return out, nil
}

// resolveKit resolves a kit name and checks that it has an actions block.
func (s *Service) resolveKit(name, workspaceID string) (Resolved, error) {
	r, err := s.Resolve(name, workspaceID)
	if errors.Is(err, ErrNotFound) {
		if row, gerr := s.Get(name); gerr == nil && fmt.Sprint(row["provenance"]) == "inherited" {
			return Resolved{}, fmt.Errorf("connector %q is an MCP server of this machine; a run gets it when it is on in the Tools page", name)
		}
		return Resolved{}, fmt.Errorf("connector %q not found", name)
	}
	if err != nil {
		return Resolved{}, fmt.Errorf("connector %q: %w", name, err)
	}
	if r.Manifest.Actions == nil {
		return Resolved{}, fmt.Errorf("connector %q has no actions block", name)
	}
	return r, nil
}

// resolveAction resolves one kit name into an action.
func (s *Service) resolveAction(ctx context.Context, workspaceID, name string, modes map[string]job.SendMode, cliTypes map[string]string) (runs.ConnectorAction, error) {
	r, err := s.resolveKit(name, workspaceID)
	if err != nil {
		return runs.ConnectorAction{}, err
	}
	a := r.Manifest.Actions
	act := runs.ConnectorAction{ID: r.ID, Slug: r.Slug, Title: r.Title, BinDir: r.BinDir()}
	mode := r.SendMode(modes)
	if r.CanSend() {
		act.Send = mode
	}
	act.Checked = !r.RawSends() || mode == job.SendTrebi
	if r.RawSends() && mode == job.SendTrebi {
		act.BinDir, act.Hint = "", r.trebiSendHint()
		act.Env = map[string]string{"TREBI_WORKSPACE": workspaceID}
		act.Note = r.Slug + ": sends through Trebi"
		dir, err := r.writeCheckedCommands()
		if err != nil {
			return runs.ConnectorAction{}, fmt.Errorf("connector %q: %w", name, err)
		}
		act.CheckedDir = dir
		return act, nil
	}
	if a.MCP == nil && a.CLI == nil && len(a.Operations) > 0 {
		// The daemon runs the operations; the run gets no binary and no secret (D13).
		act.BinDir, act.Hint = "", operationsHint(r, false)
		if dir := r.SkillDir(); dir != "" {
			act.Skill, act.SkillDir = r.Type, dir
		}
		return act, nil
	}
	if err := s.mcpAction(ctx, name, r, &act); err != nil {
		return runs.ConnectorAction{}, err
	}
	if err := s.cliAction(ctx, name, r, &act, cliTypes); err != nil {
		return runs.ConnectorAction{}, err
	}
	return act, nil
}

// cliAction sets the env, the commands, and the skill of a CLI action.
// cliTypes maps a connector type to the slug that already uses it.
func (s *Service) cliAction(ctx context.Context, name string, r Resolved, act *runs.ConnectorAction, cliTypes map[string]string) error {
	if r.Manifest.Actions.CLI == nil {
		return nil
	}
	if other, dup := cliTypes[r.Type]; dup && other != r.Slug {
		return fmt.Errorf("connectors %q and %q are both %s connections; a run can use the CLI actions of one %s connection only", other, r.Slug, r.Type, r.Type)
	}
	cliTypes[r.Type] = r.Slug
	env, missing, err := s.Env(ctx, r)
	if err != nil {
		return err
	}
	s.logMissingSecrets(name, missing)
	act.SecretEnv = r.secretEnv()
	r.folderEnv(env)
	act.Env = env
	act.Commands = r.Manifest.Actions.CLI.Commands
	if ptr := r.SetupSkillDir(); ptr != "" {
		if prog := r.cliProgram(); prog != "" {
			if dir := filepath.Join(ptr, prog); hasSkillMD(dir) {
				act.Skill, act.SkillDir = prog, dir
				return nil
			}
		}
	}
	if dir := r.SkillDir(); dir != "" {
		act.Skill = r.Type
		act.SkillDir = dir
	}
	return nil
}

// mcpAction sets the MCP server of an action.
func (s *Service) mcpAction(ctx context.Context, name string, r Resolved, act *runs.ConnectorAction) error {
	if r.Manifest.Actions.MCP == nil {
		return nil
	}
	srv, missing, err := s.MCPServer(ctx, r)
	if err != nil {
		return err
	}
	s.logMissingSecrets(name, missing)
	if err := s.onlineMCP(ctx, r, srv, act); err != nil {
		return err
	}
	act.MCP = srv
	return nil
}

// onlineMCP points the MCP server of an online connection at the Trebi
// proxy, or in header mode adds the token. A connection with no login
// fails the launch. Other connections stay as they are.
func (s *Service) onlineMCP(ctx context.Context, r Resolved, srv *agentwire.MCPServer, act *runs.ConnectorAction) error {
	login, set, err := s.oauthConn(r)
	if errors.Is(err, ErrNoOAuth) {
		return nil
	}
	if err != nil {
		return err
	}
	tok, err := s.oauthToken(ctx, r, false)
	if errors.Is(err, mcpauth.ErrLoginRequired) {
		return &runs.ConnectorLoginError{Connector: r.ID, Title: r.Title}
	}
	if err != nil {
		return fmt.Errorf("connector %q: get the token: %w", r.Slug, err)
	}
	if set.Mode == OAuthHeader {
		srv.Headers = maps.Clone(srv.Headers)
		if srv.Headers == nil {
			srv.Headers = map[string]string{}
		}
		srv.Headers["Authorization"] = "Bearer " + tok
		if st, err := s.oauth.Status(login.Key); err == nil && !st.Expiry.IsZero() {
			act.Note = fmt.Sprintf("The token of %s expires at %s. After that time, the run cannot use %s.", r.Title, st.Expiry.UTC().Format(time.RFC3339), r.Title)
		}
		return nil
	}
	s.mu.Lock()
	base := s.localURL
	s.mu.Unlock()
	if base == "" {
		return fmt.Errorf("connector %q: Trebi does not know its own address", r.Slug)
	}
	srv.URL = base + "/v1/connectors/" + url.PathEscape(r.ID) + "/mcp"
	srv.Headers = map[string]string{}
	act.RunToken = true
	return nil
}

// GrantActions resolves the read-only action of the connection whose event
// started a run. It is nil when the connection has no read-only operation.
// The action has no MCP server, env, binary, or secret.
func (s *Service) GrantActions(_ context.Context, workspaceID, connector string) (*runs.ConnectorAction, error) {
	r, err := s.Resolve(connector, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("connector %q: %w", connector, err)
	}
	if !slices.ContainsFunc(r.Manifest.Operations(), func(op manifest.Operation) bool { return op.ReadOnly }) {
		return nil, nil //nolint:nilnil // no read-only operation is not an error
	}
	act := &runs.ConnectorAction{ID: r.ID, Slug: r.Slug, Title: r.Title, ReadOnly: true, Hint: operationsHint(r, true)}
	if dir := r.SkillDir(); dir != "" {
		act.Skill, act.SkillDir = r.Type, dir
	}
	return act, nil
}

// channelSendHint lists the Trebi commands of a channel connection.
func channelSendHint(slug string, features []string) string {
	hint := fmt.Sprintf("Send with `trebi channel send --via %[1]s --to <room> --text \"...\"` (or --person <user>, --thread <thread id>, --attach <file>). "+
		"Find a room with `trebi channel rooms --via %[1]s`, a thread with `trebi channel threads --via %[1]s --room <room>`, "+
		"and read messages, newest first, with `trebi channel history --via %[1]s --room <room>`.", slug)
	for _, f := range []struct{ feature, line string }{
		{manifest.FeatureReactions, "React with `trebi channel react --via %[1]s --room <room> --message <id> <emoji>`."},
		{manifest.FeatureThreadsCreate, "Make a thread with `trebi channel new-thread --via %[1]s --room <room> --title <title> [--message <id>]`; the message must be in the room itself, not in a thread."},
		{manifest.FeatureThreadsArchive, "Archive a thread with `trebi channel archive --via %[1]s --room <room> --thread <thread>`."},
		{manifest.FeatureAttachmentsGet, "Save a file of a message with `trebi channel download --via %[1]s --room <room> --message <id> [--attachment <file id>]`; it prints the path. Without --attachment it saves the first file of the message."},
	} {
		if slices.Contains(features, f.feature) {
			hint += " " + fmt.Sprintf(f.line, slug)
		}
	}
	return hint
}

// writeCheckedCommands writes one stub for each CLI command of r into
// home.CheckedCommandsDir. A stub refuses and prints the Trebi commands, so
// a copy of the command elsewhere on PATH does not send for the run.
func (r Resolved) writeCheckedCommands() (string, error) {
	a := r.Manifest.Actions
	if a == nil || a.CLI == nil {
		return "", nil
	}
	cmds := slices.DeleteFunc(slices.Clone(a.CLI.Commands), func(c string) bool { return !bareCommand(c) })
	if len(cmds) == 0 {
		return "", nil
	}
	dir := home.CheckedCommandsDir(r.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	msg := (&CheckedError{Slug: r.Slug}).Error() + "\n" + r.trebiSendHint()
	body := []byte("#!/bin/sh\ncat >&2 <<'TREBI_CHECKED'\n" + strings.ReplaceAll(msg, "\nTREBI_CHECKED", "\n TREBI_CHECKED") + "\nTREBI_CHECKED\nexit 1\n")
	for _, c := range cmds {
		path := filepath.Join(dir, c)
		if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, body) {
			continue
		}
		if err := writeFileAtomicMode(path, body, 0o755); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// trebiSendHint is the prompt text of a connection that sends through Trebi.
func (r Resolved) trebiSendHint() string {
	var parts []string
	if r.Manifest.Channel != nil {
		parts = append(parts, r.Title+": "+channelSendHint(r.Slug, r.Manifest.Channel.Features))
	}
	if len(r.Manifest.Operations()) > 0 {
		parts = append(parts, operationsHint(r, false))
	}
	if len(parts) == 0 {
		return r.Title + ": Trebi sends for this connection."
	}
	return strings.Join(parts, "\n")
}

// operationsHint tells the agent how to call the operations of r. With
// readOnly, it lists the read-only operations only.
func operationsHint(r Resolved, readOnly bool) string {
	var b strings.Builder
	if readOnly {
		fmt.Fprintf(&b, "%s started this run. You can read it with `trebi connector call %s <operation> --input key=value`. You cannot change it.", r.Title, r.Slug)
	} else {
		fmt.Fprintf(&b, "%s: run its operations with `trebi connector call %s <operation> --input key=value`.", r.Title, r.Slug)
	}
	for _, op := range r.Manifest.Operations() {
		if readOnly && !op.ReadOnly {
			continue
		}
		fmt.Fprintf(&b, "\n- %s: %s", op.Name, op.Label)
		if op.Input != nil && len(op.Input.Properties) > 0 {
			keys := slices.Sorted(maps.Keys(op.Input.Properties))
			fmt.Fprintf(&b, " (input: %s)", strings.Join(keys, ", "))
		}
	}
	return b.String()
}

func (s *Service) logMissingSecrets(connector string, missing []string) {
	for _, name := range missing {
		s.log.Info("secret.referenced_missing", "name", name, "connector", connector)
	}
}
