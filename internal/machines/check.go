package machines

import (
	"context"
	"slices"

	"github.com/trebi-ai/trebi/internal/skills"
)

// CheckRequest is what the source machine of a move asks this machine: does
// it have the tools, the global skills, the MCP servers and the connectors
// that the runs of a workspace need.
type CheckRequest struct {
	Tools      []NeedTool      `json:"tools"`
	Skills     []NeedSkill     `json:"skills"`
	MCP        []NeedMCP       `json:"mcp"`
	Connectors []NeedConnector `json:"connectors"`
}

// NeedTool is one tool that the runs used, with the commands that the
// source machine knows for it. Source is where any machine gets the exact
// version; it is empty for a tool with no source.
type NeedTool struct {
	Name     string   `json:"name"`
	Commands []string `json:"commands"`
	Source   string   `json:"source,omitempty"`
	Manager  string   `json:"manager,omitempty"`
	Package  string   `json:"package,omitempty"`
	Version  string   `json:"version,omitempty"`
	Runs     int      `json:"runs"`
}

// NeedSkill is one global skill that the runs read. Hash is the hash of the
// text on the source machine.
type NeedSkill struct {
	Name string `json:"name"`
	Hash string `json:"hash,omitempty"`
	Runs int    `json:"runs"`
}

// NeedMCP is one MCP server that the runs called. Tool is the tool of the
// set that brings the server, when there is one.
type NeedMCP struct {
	Name string `json:"name"`
	Tool string `json:"tool,omitempty"`
	Runs int    `json:"runs"`
}

// NeedConnector is one connector that the runs used.
type NeedConnector struct {
	ID    string `json:"id,omitempty"`
	Slug  string `json:"slug,omitempty"`
	Title string `json:"title,omitempty"`
	Runs  int    `json:"runs"`
}

// The states of an item of a check. Found, Missing and CanGet are for each
// kind; Differs is for a skill; LoggedOut is for a connector; Unknown is
// for an item that this machine cannot check.
const (
	CheckFound   = "found"
	CheckMissing = "missing"
	CheckCanGet  = "has_source"
	CheckDiffers = "differs"
)

// The kinds of an item of a check.
const (
	CheckKindTool      = "tool"
	CheckKindSkill     = "skill"
	CheckKindMCP       = "mcp"
	CheckKindConnector = "connector"
)

// CheckItem is the answer of this machine for one item. Version and Path
// are for a tool that is here. Detail says more, for example why a skill
// differs.
type CheckItem struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Path    string `json:"path,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Runs    int    `json:"runs"`
}

// CheckResult is the answer of this machine to a CheckRequest. Version is
// the Trebi version of this machine.
type CheckResult struct {
	Machine string      `json:"machine"`
	Version string      `json:"version"`
	Items   []CheckItem `json:"items"`
}

// toolFinder looks for tools and MCP servers on this machine. The tool
// service implements it.
type toolFinder interface {
	FindTools(ctx context.Context, tools []NeedTool, mcp []NeedMCP) ([]CheckItem, error)
}

// skillGetter reads one skill. The skill service implements it.
type skillGetter interface {
	Get(ctx context.Context, r skills.Ref, includeMD bool) (*skills.Skill, error)
}

// WithTools sets the finder of the tools. Without it, tools and MCP servers
// are unknown.
func (s *Service) WithTools(t toolFinder) *Service {
	s.tools = t
	return s
}

// WithSkills sets the reader of the skills. Without it, skills are unknown.
func (s *Service) WithSkills(g skillGetter) *Service {
	s.skills = g
	return s
}

// Check answers a CheckRequest for this machine. A missing item is an
// answer, not an error: an error is a store or a config error.
func (s *Service) Check(ctx context.Context, req CheckRequest) (CheckResult, error) {
	res := CheckResult{Machine: s.version, Version: s.version, Items: []CheckItem{}}
	if s.tools == nil {
		for _, t := range req.Tools {
			res.Items = append(res.Items, CheckItem{Kind: CheckKindTool, Name: t.Name, State: StateUnknown, Runs: t.Runs})
		}
		for _, m := range req.MCP {
			res.Items = append(res.Items, CheckItem{Kind: CheckKindMCP, Name: m.Name, State: StateUnknown, Runs: m.Runs})
		}
	} else {
		found, err := s.tools.FindTools(ctx, req.Tools, req.MCP)
		if err != nil {
			return CheckResult{}, err
		}
		for _, it := range found {
			i := slices.IndexFunc(res.Items, func(o CheckItem) bool { return o.Kind == it.Kind && o.Name == it.Name })
			if i < 0 {
				res.Items = append(res.Items, it)
				continue
			}
			// A tool and an MCP server of the same name are two rows of one tool.
			if it.State == CheckFound {
				res.Items[i] = it
			}
		}
	}
	for _, n := range req.Skills {
		res.Items = append(res.Items, s.checkSkill(ctx, n))
	}
	for _, n := range req.Connectors {
		res.Items = append(res.Items, s.checkConnector(n))
	}
	return res, nil
}

// checkSkill reads one global skill. No skill is missing, the same hash is
// found, and another hash differs.
func (s *Service) checkSkill(ctx context.Context, n NeedSkill) CheckItem {
	it := CheckItem{Kind: CheckKindSkill, Name: n.Name, State: StateUnknown, Runs: n.Runs}
	if s.skills == nil {
		return it
	}
	sk, err := s.skills.Get(ctx, skills.GlobalRef(n.Name), false)
	switch {
	case err != nil:
		it.State = CheckMissing
	case n.Hash != "" && sk.Hash != "" && sk.Hash != n.Hash:
		it.State = CheckDiffers
		it.Detail = "this machine has its own copy"
	default:
		it.State = CheckFound
		it.Version = sk.Hash
	}
	return it
}

// checkConnector finds the first connection of the slug in any scope. A
// connection that is there and logged in is found, one that is there and
// logged out is logged out, and none is missing.
func (s *Service) checkConnector(n NeedConnector) CheckItem {
	it := CheckItem{Kind: CheckKindConnector, Name: n.Slug, State: CheckMissing, Runs: n.Runs}
	if it.Name == "" {
		it.Name = n.ID
	}
	if s.conns == nil {
		it.State = StateUnknown
		return it
	}
	for _, row := range s.conns.List("") {
		id, _ := row["id"].(string)
		slug, _ := row["slug"].(string)
		if id != n.ID && (n.Slug == "" || slug != n.Slug) {
			continue
		}
		if _, broken := row["load_error"]; broken {
			it.State = StateError
			return it
		}
		_, rerr := s.conns.Resolve(id, "")
		it.State = connectorState(rerr, loginState(row))
		it.Detail = id
		if it.State == StateReady {
			it.State = CheckFound
		}
		return it
	}
	return it
}
