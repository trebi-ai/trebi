package moves

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"

	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/toolbed"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// usageSource reads what the runs of a workspace used. *runs.Service
// satisfies it.
type usageSource interface {
	WorkspaceUsage(ctx context.Context, workspaceID string, since time.Duration) (*runs.WorkspaceUsage, error)
}

// toolLister writes tools with their sources into the tool file of a
// workspace and gets the tools of a workspace. *toolbed.Service satisfies it.
type toolLister interface {
	SetSources(ctx context.Context, workspaceID string, sources map[string]string) error
	Sync(ctx context.Context, workspaceID string) (toolbed.SyncResult, error)
}

// The actions of an item of a check: what solves the gap on the other
// machine.
const (
	ActionGet    CheckAction = "get"     // the tool file of the workspace gets the tool and its source
	ActionCopy   CheckAction = "copy"    // the move copies the skill
	ActionByHand CheckAction = "by_hand" // a person copies the tool, then checks again
	ActionLogin  CheckAction = "login"   // a person logs in to the connector after the move
	ActionNone   CheckAction = "none"
)

// CheckState is ready (nothing to fix), fix (things to fix), or unknown
// (the other machine did not answer; Reason says why).
type CheckState string

// The states of a check.
const (
	CheckReady   CheckState = "ready"
	CheckFix     CheckState = "fix"
	CheckUnknown CheckState = "unknown"
)

// CheckAction names what solves a gap.
type CheckAction string

// CheckItem is the answer of the other machine for one item, with the
// action that solves a gap. Source is the source of a tool.
type CheckItem struct {
	machines.CheckItem
	Action CheckAction `json:"action"`
	Source string      `json:"source,omitempty"`
}

// Check is the result of a needs check before a move.
type Check struct {
	WorkspaceID string      `json:"workspace_id"`
	MachineID   string      `json:"machine_id"`
	Machine     string      `json:"machine"`
	State       CheckState  `json:"state"`
	Reason      string      `json:"reason,omitempty"`
	Since       time.Time   `json:"since"`
	Items       []CheckItem `json:"items"`
	Fix         int         `json:"fix"`
	Notes       int         `json:"notes"`
}

// The reasons of an unknown check, and the default window of a check.
const (
	ReasonOffline      = "offline"
	ReasonUpdateNeeded = "update_needed"
	ReasonError        = "error"
	CheckSince         = 30 * 24 * time.Hour
)

// Check asks the other machine whether it has what the runs of the
// workspace used in the window. A gap is an answer, not an error: only the
// refusals of the machine, the workspace and the usage read are errors.
func (s *Service) Check(ctx context.Context, wsID, ref string, since time.Duration) (*Check, error) {
	ws, m, err := s.moveTarget(ctx, wsID, ref)
	if err != nil {
		return nil, err
	}
	if ws.ArchivedAt != nil {
		return nil, fmt.Errorf("%w: %s", ErrArchived, nameOf(ws.MovedTo))
	}
	if since <= 0 {
		since = CheckSince
	}
	if s.opts.Usage == nil {
		return nil, errors.New("the usage of a workspace is not wired")
	}
	usage, err := s.opts.Usage.WorkspaceUsage(ctx, wsID, since)
	if err != nil {
		return nil, err
	}
	out := &Check{WorkspaceID: wsID, MachineID: m.ID, Machine: m.Name, Since: usage.Since, Items: []CheckItem{}}
	req, asks := checkRequest(usage)
	res, reason, err := s.askMachine(ctx, m.ID, req)
	if err != nil {
		out.State, out.Reason = CheckUnknown, reason
		return out, nil
	}
	listed := s.listedSources(ctx, ws)
	for _, it := range res.Items {
		item := CheckItem{CheckItem: it, Action: ActionNone, Source: asks.sources[it.Name]}
		item.Action = checkAction(it, res.Items, asks)
		if item.Action == ActionGet && item.Kind == machines.CheckKindTool && item.Source != "" && listed[it.Name] == item.Source {
			// The tool file of the workspace has the tool with that source: the
			// target gets it with the move, so there is nothing left to do.
			item.Action, item.Detail = ActionNone, "listed"
		}
		out.Items = append(out.Items, item)
		switch item.Action {
		case ActionGet, ActionCopy, ActionByHand:
			out.Fix++
		case ActionLogin:
			out.Notes++
		}
	}
	out.State = CheckReady
	if out.Fix > 0 {
		out.State = CheckFix
	}
	return out, nil
}

// listedSources reads the tools that the tool file of the workspace names
// with a source, by tool name.
func (s *Service) listedSources(ctx context.Context, ws *workspaces.Workspace) map[string]string {
	out := map[string]string{}
	if ws.Path == "" {
		return out
	}
	rf, err := atb.LoadRepoFile(filepath.Join(ws.Path, atb.RepoFileName))
	if err != nil {
		s.log.Warn("workspace.move", "phase", PhaseArchive, "err", err)
		return out
	}
	for name, spec := range rf.Tools {
		if spec.From != "" {
			out[name] = string(spec.From)
		}
	}
	return out
}

// checkAsks is what the source knows next to a check request: the source
// of each tool, and the tool of the set that brings each MCP server.
type checkAsks struct {
	sources  map[string]string // tool name → source
	mcpTools map[string]string // MCP server → tool
}

// checkRequest turns the usage of a workspace into the request for the
// other machine, and collects what the source knows about its items.
func checkRequest(u *runs.WorkspaceUsage) (machines.CheckRequest, checkAsks) {
	var req machines.CheckRequest
	asks := checkAsks{sources: map[string]string{}, mcpTools: map[string]string{}}
	for _, t := range u.Tools {
		need := machines.NeedTool{Name: t.Name, Source: t.Source, Manager: t.Manager, Package: t.Package, Version: t.Version, Runs: t.Runs}
		for _, c := range t.Commands {
			need.Commands = append(need.Commands, c.Name)
		}
		req.Tools = append(req.Tools, need)
		asks.sources[t.Name] = t.Source
	}
	for _, sk := range u.Skills {
		if sk.Scope != skills.ScopeGlobal {
			continue
		}
		req.Skills = append(req.Skills, machines.NeedSkill{Name: sk.Name, Hash: sk.Hash, Runs: sk.UsedRuns})
	}
	for _, m := range u.MCP {
		req.MCP = append(req.MCP, machines.NeedMCP{Name: m.Name, Tool: m.Tool, Runs: m.UsedRuns})
		asks.mcpTools[m.Name] = m.Tool
	}
	for _, c := range u.Connectors {
		req.Connectors = append(req.Connectors, machines.NeedConnector{ID: c.ID, Slug: c.Slug, Title: c.Title, Runs: c.UsedRuns})
	}
	return req, asks
}

// Needs gives what the runs of a workspace use, for the manifest of a backup.
func Needs(u *runs.WorkspaceUsage) *machines.CheckRequest {
	req, _ := checkRequest(u)
	return &req
}

// askMachine sends the request to the machine and reads its answer. An
// error comes with the reason: the machine is offline, runs an older
// Trebi, or answered with an error.
func (s *Service) askMachine(ctx context.Context, machineID string, req machines.CheckRequest) (machines.CheckResult, string, error) {
	rt, err := s.opts.Dial(ctx, machineID)
	if err != nil {
		return machines.CheckResult{}, ReasonOffline, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return machines.CheckResult{}, ReasonError, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://peer/v1/machines/self/check", bytes.NewReader(body))
	if err != nil {
		return machines.CheckResult{}, ReasonError, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	res, err := rt.RoundTrip(httpReq)
	if err != nil {
		return machines.CheckResult{}, ReasonOffline, err
	}
	defer res.Body.Close() //nolint:errcheck // a read-only answer
	if res.StatusCode == http.StatusNotFound {
		return machines.CheckResult{}, ReasonUpdateNeeded, fmt.Errorf("the machine did not answer the check: %s", res.Status)
	}
	if res.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return machines.CheckResult{}, ReasonError, fmt.Errorf("the machine answered %s: %s", res.Status, strings.TrimSpace(string(text)))
	}
	var out machines.CheckResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out); err != nil {
		return machines.CheckResult{}, ReasonError, err
	}
	return out, "", nil
}

// checkAction says what solves the gap of an item on the other machine.
// all is the full answer of that machine, and asks what the source knows.
func checkAction(it machines.CheckItem, all []machines.CheckItem, asks checkAsks) CheckAction {
	switch it.Kind {
	case machines.CheckKindTool:
		switch it.State {
		case machines.CheckCanGet:
			return ActionGet
		case machines.CheckMissing:
			return ActionByHand
		}
	case machines.CheckKindSkill:
		switch it.State {
		case machines.CheckMissing:
			return ActionCopy
		case machines.CheckDiffers:
			return ActionNone // the other machine keeps its copy
		}
	case machines.CheckKindMCP:
		if it.State == machines.CheckMissing {
			// The tool of the set that brings the server makes the target
			// get the server, when the target can get that tool.
			tool := asks.mcpTools[it.Name]
			if i := slices.IndexFunc(all, func(t machines.CheckItem) bool { return t.Kind == machines.CheckKindTool && t.Name == tool }); i >= 0 && all[i].State == machines.CheckCanGet {
				return ActionGet
			}
			return ActionByHand
		}
	case machines.CheckKindConnector:
		if it.State == machines.CheckMissing || it.State == machines.StateLoggedOut {
			return ActionLogin
		}
	}
	return ActionNone
}

// FixTool is one tool of a fix. The tool file of the workspace has the
// tool with its source, so the target gets it with the move.
type FixTool struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// FixResult is the reply of a fix.
type FixResult struct {
	Tools []FixTool `json:"tools"`
}

// Fix writes the named tools with their sources into the tool file of the
// workspace, so the target gets them with the move. Only a tool whose
// action is get counts; when no named tool has that action, the fix is
// refused. The reply lists each tool that the write put in the file.
func (s *Service) Fix(ctx context.Context, wsID, ref string, tools []string, since time.Duration) (*FixResult, error) {
	check, err := s.Check(ctx, wsID, ref, since)
	if err != nil {
		return nil, err
	}
	if s.opts.Tools == nil {
		return nil, errors.New("the tools of a workspace are not wired")
	}
	sources := map[string]string{}
	for _, it := range check.Items {
		if it.Action != ActionGet || it.Kind != machines.CheckKindTool || it.Source == "" {
			continue
		}
		if len(tools) > 0 && !slices.Contains(tools, it.Name) {
			continue
		}
		sources[it.Name] = it.Source
	}
	if len(sources) == 0 {
		return nil, ErrNothingToFix
	}
	if err := s.opts.Tools.SetSources(ctx, wsID, sources); err != nil {
		return nil, err
	}
	out := &FixResult{Tools: []FixTool{}}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		out.Tools = append(out.Tools, FixTool{Name: name, Source: sources[name]})
	}
	return out, nil
}

// syncTools gets the tools of a workspace on this machine after a restore,
// when the tool file of the workspace names some. A failed tool is in the
// reply; it does not fail the restore.
func (s *Service) syncTools(ctx context.Context, wsID string) (toolsSync, error) {
	if s.opts.Tools == nil {
		return toolsSync{}, nil
	}
	res, err := s.opts.Tools.Sync(context.WithoutCancel(ctx), wsID)
	if err != nil {
		return toolsSync{}, err
	}
	var out toolsSync
	for _, t := range res.Tools {
		switch {
		case t.Error != "":
			out.failed = append(out.failed, t.Name)
		case t.Case == string(atb.ActionInstall), t.Case == string(atb.ActionSystem):
			out.got++
		case t.Case == string(atb.ActionNeedsRoot), t.Case == string(atb.ActionNoSource):
			// The plan says that this machine cannot get the tool.
			out.failed = append(out.failed, t.Name)
		}
	}
	return out, nil
}

// toolsSync counts what the tool sync of a restore got.
type toolsSync struct {
	got    int
	failed []string
}
