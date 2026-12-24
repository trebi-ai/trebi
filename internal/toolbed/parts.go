package toolbed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/mcpclient"
	"github.com/trebi-ai/trebi/internal/skills"
)

// ToolSkill is one skill that toolbed keeps outside the Trebi layer.
type ToolSkill struct {
	Name      string   `json:"name"`
	Tool      string   `json:"tool"`
	Layer     string   `json:"layer"`
	Source    string   `json:"source"`
	Dir       string   `json:"dir"`
	Hash      string   `json:"hash,omitempty"`
	Version   string   `json:"version,omitempty"`
	Pointer   bool     `json:"pointer,omitempty"`
	Harnesses []tbh.ID `json:"harnesses"`
	Placed    bool     `json:"placed,omitempty"`
}

// PlaceSkill sets the skill part of a tool in the Trebi layer and syncs its
// links. An empty harness list removes the part.
func (s *Service) PlaceSkill(ctx context.Context, name, dir string, harnesses []tbh.ID) error {
	if err := s.layerOn(); err != nil {
		return err
	}
	changed := false
	err := s.editLayer(func(c *atb.Config) (bool, error) {
		var err error
		if len(harnesses) == 0 {
			changed, err = c.RemoveSkill(name)
			return changed, err
		}
		changed, err = c.SetSkill(name, atb.SkillSpec{From: atb.SkillSource("local:" + dir), Harnesses: harnesses})
		return changed, err
	})
	if err != nil {
		return err
	}
	if !changed && len(harnesses) == 0 {
		return nil
	}
	s.emit(ctx, "tool.updated", "tool", name)
	return s.syncPart(ctx, name, atb.PartSkills)
}

// UnplaceSkill removes the skill part of a tool from the Trebi layer and
// syncs, so toolbed removes its links.
func (s *Service) UnplaceSkill(ctx context.Context, name string) error {
	return s.PlaceSkill(ctx, name, "", nil)
}

// SkillPlacement gives the harness placement state of the Trebi skill of a
// tool.
func (s *Service) SkillPlacement(ctx context.Context, name string) (map[tbh.ID]bool, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	rows, err := b.SkillList(ctx, atb.SkillListOptions{})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Tool == name && r.Layer == atb.LayerProduct {
			out := make(map[tbh.ID]bool, len(r.Placed))
			for h, on := range r.Placed {
				out[h] = on
			}
			return out, nil
		}
	}
	return map[tbh.ID]bool{}, nil
}

// SkillHarnesses gives each harness that reads a skill folder that toolbed
// can write. The value is true when the harness is installed.
func (s *Service) SkillHarnesses(ctx context.Context) (map[tbh.ID]bool, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	facts := b.Facts()
	out := map[tbh.ID]bool{}
	for _, id := range tbh.IDs() {
		if facts.HasSkillFolder(id) {
			out[id] = facts.Installed(id)
		}
	}
	return out, nil
}

// Skills gives the skills of the user and includes layers, excluding the
// Trebi layer.
func (s *Service) Skills(ctx context.Context) ([]ToolSkill, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	rows, err := b.SkillList(ctx, atb.SkillListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]ToolSkill, 0, len(rows))
	for _, r := range rows {
		if r.Layer == atb.LayerProduct {
			continue
		}
		harnesses := slices.Clone(r.Harnesses)
		if harnesses == nil {
			harnesses = []tbh.ID{}
		}
		out = append(out, ToolSkill{
			Name: r.Name, Tool: r.Tool, Layer: string(r.Layer), Source: r.Source,
			Dir: r.Path, Hash: r.Hash, Version: r.Version, Pointer: r.Pointer,
			Harnesses: harnesses,
		})
	}
	return out, nil
}

// ExternalSkills adapts toolbed skills for the skills service.
func (s *Service) ExternalSkills(ctx context.Context) ([]skills.ExternalSkill, error) {
	list, err := s.Skills(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]skills.ExternalSkill, 0, len(list))
	for _, t := range list {
		out = append(out, skills.ExternalSkill{
			Name: t.Name, Dir: t.Dir, Source: t.Source, Layer: t.Layer, Hash: t.Hash, Version: t.Version,
		})
	}
	return out, nil
}

func (s *Service) syncPart(ctx context.Context, name string, part atb.Part) error {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return err
	}
	_, err = b.Sync(ctx, atb.SyncOptions{Tools: []string{name}, Parts: []atb.Part{part}})
	return err
}

// mcpClientIDs are the AI apps of the Connect page in display order.
var mcpClientIDs = []mcpclient.ID{ //nolint:gochecknoglobals // fixed table
	mcpclient.ClaudeDesktop, mcpclient.Claude, mcpclient.Codex, mcpclient.Grok,
	mcpclient.OpenCode, mcpclient.OpenCodeDesktop, mcpclient.Cursor, mcpclient.VSCode, mcpclient.JSON,
}

// mcpTargetID maps an AI app to the toolbed harness that places it.
func mcpTargetID(id mcpclient.ID) (tbh.ID, bool) {
	switch id {
	case mcpclient.Claude:
		return tbh.Claude, true
	case mcpclient.ClaudeDesktop:
		return tbh.ClaudeDesktop, true
	case mcpclient.Codex:
		return tbh.Codex, true
	case mcpclient.Grok:
		return tbh.Grok, true
	case mcpclient.OpenCode, mcpclient.OpenCode2:
		return tbh.OpenCode, true
	}
	return "", false
}

func mcpFactsID(id mcpclient.ID) (tbh.ID, bool) {
	if tid, ok := mcpTargetID(id); ok {
		return tid, true
	}
	switch id {
	case mcpclient.OpenCodeDesktop:
		return tbh.OpenCode, true
	case mcpclient.Cursor:
		return tbh.Cursor, true
	}
	return "", false
}

// MCPClients gives the state of the trebi MCP entry in each AI app.
func (s *Service) MCPClients(ctx context.Context, t mcpclient.Target) ([]mcpclient.Status, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	return s.mcpClients(ctx, b, t)
}

//nolint:gocyclo // maps each app to its toolbed placement state.
func (s *Service) mcpClients(ctx context.Context, b Bed, t mcpclient.Target) ([]mcpclient.Status, error) {
	placements := map[tbh.ID]tbh.MCPPlacement{}
	serverURL := ""
	which, err := b.WhichMCP(ctx, "trebi")
	switch {
	case err == nil:
		serverURL = which.Server.URL
		for _, p := range which.Placed {
			if p.Name == "trebi" {
				placements[p.Harness] = p
			}
		}
	case !errors.Is(err, atb.ErrNotFound):
		return nil, err
	}
	facts := b.Facts()
	out := make([]mcpclient.Status, 0, len(mcpClientIDs))
	for _, id := range mcpClientIDs {
		st := mcpclient.Status{Client: id, Label: id.Label()}
		if tid, ok := mcpFactsID(id); ok {
			st.Present = facts.Installed(tid)
		}
		tid, placeable := mcpTargetID(id)
		if !placeable {
			st.CanAdd = false
			if block, berr := t.Block(id); berr == nil {
				st.Entry, st.Block = block, block
			}
			out = append(out, st)
			continue
		}
		p, placed := placements[tid]
		if !placed {
			st.CanAdd = true
			out = append(out, st)
			continue
		}
		st.Present = true
		switch p.State {
		case tbh.MCPPlacedOK:
			st.Added, st.CanAdd, st.Entry = true, true, serverURL
			st.Local = serverURL == t.URL
		case tbh.MCPEdited:
			st.Added, st.CanAdd = true, true
			if serverURL != "" && serverURL == t.URL {
				st.Local, st.Entry = true, serverURL
			}
		case tbh.MCPYours:
			st.Added, st.CanAdd = true, true
		case tbh.MCPManual:
			st.Entry, st.Block = p.Manual, p.Manual
		case tbh.MCPGap:
			st.CanAdd = false
			if block, berr := t.Block(id); berr == nil {
				st.Entry, st.Block = block, block
			}
		}
		out = append(out, st)
	}
	return out, nil
}

// AddMCPClient puts the trebi MCP entry into one AI app through toolbed.
//
//nolint:gocyclo // maps app ids and handles toolbed placement states.
func (s *Service) AddMCPClient(ctx context.Context, id mcpclient.ID, t mcpclient.Target) (mcpclient.Result, error) {
	tid, ok := mcpTargetID(id)
	if !ok {
		return mcpclient.Result{}, fmt.Errorf("client %q %w; use trebi mcp config --client %[1]s", string(id), mcpclient.ErrNoAdd)
	}
	if err := s.layerOn(); err != nil {
		return mcpclient.Result{}, err
	}
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return mcpclient.Result{}, err
	}
	if !b.Facts().Installed(tid) {
		return mcpclient.Result{}, fmt.Errorf("install %s first: %w", id.Label(), mcpclient.ErrNotPresent)
	}
	if found, ferr := b.FoundMCP(ctx); ferr == nil {
		for _, f := range found {
			if f.Harness == tid && strings.EqualFold(f.Name, "trebi") && !f.Owned {
				return mcpclient.Result{}, &mcpclient.OtherEntryError{Entry: foundMCPEntry(f)}
			}
		}
	}
	if which, werr := b.WhichMCP(ctx, "trebi"); werr == nil {
		for _, p := range which.Placed {
			if p.Harness != tid || p.Name != "trebi" {
				continue
			}
			switch p.State {
			case tbh.MCPYours, tbh.MCPEdited:
				entry := ""
				if found, ferr := b.FoundMCP(ctx); ferr == nil {
					for _, f := range found {
						if f.Harness == tid && strings.EqualFold(f.Name, "trebi") {
							entry = foundMCPEntry(f)
						}
					}
				}
				return mcpclient.Result{}, &mcpclient.OtherEntryError{Entry: entry}
			case tbh.MCPManual:
				return mcpclient.Result{}, fmt.Errorf("%w: add this entry by hand:\n%s", mcpclient.ErrJSONC, p.Manual)
			}
		}
		if st, err := s.statusOf(ctx, b, id, t); err == nil && st.Added && st.Local && st.Present {
			return mcpclient.Result{Status: st, Already: true}, nil
		}
	} else if !errors.Is(werr, atb.ErrNotFound) {
		return mcpclient.Result{}, werr
	}
	if err := s.editLayer(func(c *atb.Config) (bool, error) {
		spec := c.Tools["trebi"]
		mcp := atb.MCPSpec{URL: t.URL}
		if spec.MCP != nil {
			mcp = *spec.MCP
			mcp.URL = t.URL
		}
		if !slices.Contains(mcp.Harnesses, tid) {
			mcp.Harnesses = append(mcp.Harnesses, tid)
		}
		return c.SetMCP("trebi", mcp)
	}); err != nil {
		return mcpclient.Result{}, err
	}
	if err := s.syncPart(ctx, "trebi", atb.PartMCP); err != nil {
		return mcpclient.Result{}, err
	}
	b2, err := s.openBed(ctx, "", nil)
	if err != nil {
		return mcpclient.Result{}, err
	}
	st, err := s.statusOf(ctx, b2, id, t)
	if err != nil {
		return mcpclient.Result{}, err
	}
	return mcpclient.Result{Status: st, Restart: id == mcpclient.ClaudeDesktop || id == mcpclient.OpenCode}, nil
}

// RemoveMCPClient takes the trebi MCP entry out of one AI app. An entry that
// Trebi did not make stays.
func (s *Service) RemoveMCPClient(ctx context.Context, id mcpclient.ID, t mcpclient.Target) (mcpclient.Status, error) {
	tid, ok := mcpTargetID(id)
	changed := false
	if ok {
		if err := s.editLayer(func(c *atb.Config) (bool, error) {
			spec := c.Tools["trebi"].MCP
			if spec == nil || !slices.Contains(spec.Harnesses, tid) {
				return false, nil
			}
			changed = true
			mcp := *spec
			mcp.Harnesses = slices.DeleteFunc(slices.Clone(mcp.Harnesses), func(h tbh.ID) bool { return h == tid })
			if len(mcp.Harnesses) == 0 { // a list of none means each harness
				return c.RemoveMCP("trebi")
			}
			return c.SetMCP("trebi", mcp)
		}); err != nil {
			return mcpclient.Status{}, err
		}
	}
	if changed {
		if err := s.syncPart(ctx, "trebi", atb.PartMCP); err != nil {
			return mcpclient.Status{}, err
		}
	}
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return mcpclient.Status{}, err
	}
	return s.statusOf(ctx, b, id, t)
}

func foundMCPEntry(f tbh.FoundMCP) string {
	if f.URL != "" {
		return f.URL
	}
	return strings.Join(append([]string{f.Command}, f.Args...), " ")
}

func (s *Service) statusOf(ctx context.Context, b Bed, id mcpclient.ID, t mcpclient.Target) (mcpclient.Status, error) {
	list, err := s.mcpClients(ctx, b, t)
	if err != nil {
		return mcpclient.Status{}, err
	}
	for _, st := range list {
		if st.Client == id {
			return st, nil
		}
	}
	return mcpclient.Status{Client: id, Label: id.Label()}, nil
}

// FoundMCP reads the MCP entries of the installed harness configs, without
// the trebi entry.
func (s *Service) FoundMCP(ctx context.Context) ([]harness.MCPServer, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return nil, err
	}
	found, err := b.FoundMCP(ctx)
	if err != nil {
		return nil, err
	}
	filtered := make([]tbh.FoundMCP, 0, len(found))
	for _, f := range found {
		if strings.EqualFold(f.Name, "trebi") {
			continue
		}
		filtered = append(filtered, f)
	}
	return harness.FromFoundMCP(filtered, nil), nil
}

// ScanSkills reads the skill folders of the harnesses. It writes nothing.
func (s *Service) ScanSkills(ctx context.Context) (atb.SkillScan, error) {
	b, err := s.openBed(ctx, "", nil)
	if err != nil {
		return atb.SkillScan{}, err
	}
	return b.ScanSkills(ctx, atb.ScanOptions{})
}
