package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/urfave/cli/v3"
)

// wsRow is one row of workspace list output (JSON keys stay exported).
type wsRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Origin string `json:"origin"`
	Active string `json:"active"`
	// Admins holds the names of the admin persons; it is set for a local
	// workspace only.
	Admins []string `json:"admins,omitempty"`
}

func workspaceCommand() *cli.Command {
	return &cli.Command{
		Name:  "workspace",
		Usage: "manage workspaces and sticky context",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "list local daemon workspaces and linked remote workspaces",
				Flags: []cli.Flag{
					limitFlag(),
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runWorkspaceList,
			},
			{
				Name:      "create",
				Aliases:   []string{"add"},
				Usage:     "register a local folder, or link a remote workspace (--url/--remote)",
				ArgsUsage: "[path]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "display name (default: basename of path)"},
					&cli.StringFlag{Name: "handle", Usage: "fixed name in the email address, 2-20 of a-z 0-9 - (default: from the name)"},
					&cli.StringSliceFlag{Name: "admin", Usage: "email address of an admin; repeat for more (required, except with --url --id). Each address makes one person with the role admin; admins get the alerts of the workspace"},
					&cli.StringFlag{Name: "admin-name", Usage: "name of the person of the first --admin (default: the part of the address before @)"},
					&cli.BoolFlag{Name: "mkdir", Aliases: []string{"create"}, Usage: "make the folder if missing; path optional with --name"},
					&cli.StringFlag{Name: "url", Aliases: []string{"remote"}, Usage: "remote trebid base URL"},
					&cli.StringFlag{Name: "id", Usage: "existing remote workspace id to link (with --url)"},
					&cli.BoolFlag{Name: "use", Usage: "set sticky context to this workspace after create"},
					&cli.BoolFlag{Name: "skip-check", Usage: "skip remote health check"},
				},
				Action: runWorkspaceAdd,
			},
			{
				Name:      "show",
				Usage:     "show one workspace",
				ArgsUsage: "<id|name>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON (always on)"}},
				Action:    runWorkspaceShow,
			},
			{
				Name:      "move-check",
				Usage:     "check that another machine has the tools, the global skills and the connectors that the runs of a workspace used",
				ArgsUsage: "<id|name> <machine> [--fix [tool...]]",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}, &cli.StringFlag{Name: "since", Usage: "for example 30d or 72h"},
					&cli.StringSliceFlag{Name: "fix", Usage: "write the named tools (each tool that the machine can get, with no name) with their sources into the tool file of the workspace; the machine gets them with the move"},
					forceFlag("writes the tools with --fix")},
				Action: runWorkspaceMoveCheck,
			},
			{
				Name:      "usage",
				Usage:     "what the runs of a workspace used in a window",
				ArgsUsage: "<id|name>",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
					&cli.StringFlag{Name: "since", Usage: "for example 30d or 72h"}},
				Action: runWorkspaceUsage,
			},
			{
				Name:      "use",
				Usage:     "set sticky workspace context (local id/name or linked remote)",
				ArgsUsage: "<id|name>",
				Action:    runWorkspaceUse,
			},
			{
				Name:   "current",
				Usage:  "print sticky workspace context",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runWorkspaceCurrent,
			},
			{
				Name:      "delete",
				Aliases:   []string{"remove"},
				Usage:     "remove a workspace from Trebi; the folder stays unless --delete-folder",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					forceFlag("required; removes the workspace from Trebi"),
					&cli.BoolFlag{Name: "delete-folder", Usage: "also delete the workspace folder on disk"},
				},
				Action: runWorkspaceRemove,
			},
			{
				Name:      "rename",
				Usage:     "rename a workspace",
				ArgsUsage: "<id> <new-name>",
				Action:    runWorkspaceRename,
			},
			{
				Name:      "move",
				Usage:     "move a workspace folder and rewrite absolute paths inside it, or move the workspace to another machine",
				ArgsUsage: "<id|name> <new-path|machine>",
				Flags: []cli.Flag{
					forceFlag("required; moves the folder or the workspace"),
					&cli.BoolFlag{Name: "mkdir", Usage: "create the destination parent if missing"},
					&cli.BoolFlag{Name: "dry-run", Usage: "report rewrites without moving"},
					&cli.StringSliceFlag{Name: "copy-skill", Usage: "a global skill that the move copies to the other machine; repeat for each one"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runWorkspaceMove,
			},
			{
				Name:      "set",
				Usage:     "update workspace name, handle, git_enabled, people, alert settings, notify route, or agent chain limits",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "display name"},
					&cli.StringFlag{Name: "handle", Usage: "fixed name in the email address; only before the workspace has an address"},
					&cli.BoolFlag{Name: "chains", Usage: "agents can ask each other (--chains=false turns it off)"},
					&cli.IntFlag{Name: "chain-max-hops", Usage: "chain depth limit, 1 to 20"},
					&cli.IntFlag{Name: "chain-max-turns", Usage: "chain turn limit, 1 to 500"},
					&cli.FloatFlag{Name: "chain-max-usd", Usage: "chain cost limit in USD; 0 is no limit"},
					&cli.IntFlag{Name: "chain-pair-per-hour", Usage: "asks from one agent to another in one hour, 1 to 1000"},
					&cli.BoolFlag{Name: "git-enabled", Usage: "write git_enabled to trebi.yaml"},
					&cli.StringFlag{Name: "alerts", Usage: `alert levels as a JSON object, or null to clear (e.g. '{"off":["updates"]}'); it replaces the whole key. Each person gets an alert on the channels of their own order`},
					&cli.StringFlag{Name: "notify", Usage: `notify route as JSON, or null to inherit (e.g. '[{"via":"email","to":"ops@acme.com"}]'): the copies of an alert to explicit addresses and rooms`},
					&cli.StringFlag{Name: "contacts", Usage: `people that agents and jobs may send to and receive from, as a JSON list of addresses, @domains, or <connection>:<id>, or null to clear (e.g. '["ops@acme.com","@acme.com"]')`},
					&cli.StringFlag{Name: "people", Usage: `the people of the workspace, as a JSON list of {name, ids, role}; role is admin or member (default member), at least one person is an admin, and it replaces the list. It decides which chats each session can read (e.g. '[{"name":"Emma","ids":["whatsapp:123@lid","emma@acme.com"],"role":"member"}]')`},
					&cli.BoolFlag{Name: "yes", Aliases: []string{"y", "confirm"}, Usage: "the user agreed to the change of --people; the assistant needs it"},
				},
				Action: runWorkspaceSet,
			},
			{
				Name:  "person",
				Usage: "change one person of a workspace",
				Commands: []*cli.Command{
					{
						Name:      "set",
						Usage:     "set the role, the ids, or the notification order of one person; a workspace keeps at least one admin",
						ArgsUsage: "<id|name> <person>",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "role", Usage: "role of the person: admin or member"},
							&cli.StringFlag{Name: "ids", Usage: "the new ids of the person, comma separated: addresses or <connection>:<id>; the list replaces the old one"},
							&cli.StringFlag{Name: "order", Usage: "the order of the person: steps that commas separate. A step is app, email, daily, or a connection name, with a delay after @: \"app, whatsapp@2h, daily\""},
							&cli.StringFlag{Name: "quiet", Usage: "quiet hours of the person, HH:MM-HH:MM; an item that is not urgent waits for their end"},
							&cli.StringFlag{Name: "zone", Usage: "the time zone of the quiet hours, for example America/Sao_Paulo; the zone of this machine is the default"},
							&cli.StringFlag{Name: "daily-at", Usage: "the time of the daily email, HH:MM"},
							&cli.StringSliceFlag{Name: "group", Usage: "the mode of an alert group for the person: <group>=now|daily|quiet|off; repeat for more"},
							&cli.StringFlag{Name: "urgent", Usage: "what makes an item urgent for the person: payment,deadline,new_person,agent says; none turns all four off"},
							&cli.BoolFlag{Name: "yes", Aliases: []string{"y", "confirm"}, Usage: "the user agreed to the change; the assistant needs it"},
						},
						Action: runWorkspacePersonSet,
					},
				},
			},
			{
				Name:      "handle-check",
				Usage:     "check a handle for the workspace email address",
				ArgsUsage: "<handle>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Usage: "the workspace that would use the handle"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runWorkspaceHandleCheck,
			},
			{
				Name:  "email",
				Usage: "workspace mail address",
				Commands: []*cli.Command{
					{
						Name:      "show",
						Usage:     "show the workspace address (masked unless --reveal)",
						ArgsUsage: "[id|name]",
						Flags: []cli.Flag{
							&cli.BoolFlag{Name: "reveal", Usage: "print the full local part"},
							&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
						},
						Action: runWorkspaceEmailShow,
					},
					{
						Name:      "rotate",
						Usage:     "mint a new address; the old address retires",
						ArgsUsage: "[id|name]",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "handle", Usage: "new workspace handle for the address"},
							&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
							&cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the rotate"},
						},
						Action: runWorkspaceEmailRotate,
					},
				},
			},
			workspaceFoldersCommand(),
			{
				Name:      "unlink",
				Usage:     "remove a client-side remote workspace link (does not delete the workspace; see workspace remove)",
				ArgsUsage: "<id|name>",
				Action: func(_ context.Context, c *cli.Command) error {
					id := c.Args().Get(0)
					if id == "" {
						return fmt.Errorf("id or name required")
					}
					if err := RemoveLinkedWorkspace(id); err != nil {
						return err
					}
					// Clear sticky if it pointed at this link.
					st, err := stickyFor(c)
					if err != nil {
						return err
					}
					if st != nil {
						if st.WorkspaceID == id || equalFoldName(id, st.Name) {
							if err := ClearStickyContext(); err != nil {
								return err
							}
						}
					}
					fmt.Fprintf(outWriter(c), "unlinked %s\n", id)
					return nil
				},
			},
		},
	}
}

// runWorkspaceShow prints one workspace as JSON. The id comes from the
// argument, else from -w <id|name>.
func runWorkspaceUsage(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi workspace usage <id|name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildWorkspaceUsagePath(id, c.String("since"))
	if c.Bool("json") {
		var raw json.RawMessage
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var u runs.WorkspaceUsage
	if err := client.GetJSON(path, &u); err != nil {
		return err
	}
	w := outWriter(c)
	fmt.Fprintf(w, "%d runs since %s\n", u.Runs, u.Since.Format(time.RFC3339))
	skillTbl := newTable(w, []string{"Skill", "Scope"})
	for _, item := range u.Skills {
		skillTbl.AppendRow(table.Row{item.Name, item.Scope})
	}
	if len(u.Skills) > 0 {
		fmt.Fprintln(w, "Skills")
		renderTable(skillTbl)
	}
	connTbl := newTable(w, []string{"Connector", "Calls"})
	for _, item := range u.Connectors {
		connTbl.AppendRow(table.Row{item.Name, item.Calls})
	}
	if len(u.Connectors) > 0 {
		fmt.Fprintln(w, "Connectors")
		renderTable(connTbl)
	}
	mcpTbl := newTable(w, []string{"Server", "Tool"})
	for _, item := range u.MCP {
		mcpTbl.AppendRow(table.Row{item.Name, item.Tool})
	}
	if len(u.MCP) > 0 {
		fmt.Fprintln(w, "MCP servers")
		renderTable(mcpTbl)
	}
	toolTbl := newTable(w, []string{"Tool", "Runs", "Calls", "Coverage"})
	for _, t := range u.Tools {
		toolTbl.AppendRow(table.Row{t.Name, t.Runs, t.Calls, t.Coverage})
	}
	if len(u.Tools) > 0 {
		fmt.Fprintln(w, "Tools")
		renderTable(toolTbl)
	}
	return nil
}

func runWorkspaceShow(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		id = workspaceFlag(c)
	}
	if id == "" {
		return fmt.Errorf("usage: trebi workspace show <id|name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildWorkspaceGetPath(id), &body); err != nil {
		return err
	}
	return encodeJSON(c, body)
}

func runWorkspaceRemove(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi workspace remove <id>")
	}
	what := "removes workspace " + id + " from Trebi; its folder stays"
	if c.Bool("delete-folder") {
		what = "removes workspace " + id + " and deletes its folder"
	}
	confirm, err := confirmed(c, what)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildWorkspaceDelete(id, confirm, c.Bool("delete-folder")), nil); err != nil {
		return err
	}
	if err := clearStickyIfWorkspace(c, id); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "removed %s\n", id)
	return nil
}

func runWorkspaceMove(ctx context.Context, c *cli.Command) error { //nolint:gocyclo // path move and machine move share the argument checks
	id, dest := c.Args().Get(0), c.Args().Get(1)
	if id == "" || dest == "" {
		return fmt.Errorf("usage: trebi workspace move <id|name> <new-path|machine>")
	}
	if m, ok, err := machineArg(c, dest); err != nil {
		return err
	} else if ok {
		return runWorkspaceMoveToMachine(ctx, c, id, m)
	}
	dry := c.Bool("dry-run")
	confirm := dry
	if !dry {
		var err error
		confirm, err = confirmed(c, "moves the workspace folder for "+id+" and rewrites absolute paths in its files")
		if err != nil {
			return err
		}
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceMove(id, dest, c.Bool("mkdir"), dry, confirm), &out); err != nil {
		return err
	}
	if !dry {
		if err := updateStickyPath(c, id, mapStr(out, "name"), mapStr(out, "path")); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	from := dest
	if p := mapStr(out, "path"); p != "" {
		from = p
	}
	verb, rewrote := "moved", "rewrote"
	if dry {
		verb, rewrote = "would move", "would rewrite"
	}
	fmt.Fprintf(outWriter(c), "%s %s → %s\n", verb, dash(id), from)
	if n := len(anySlice(out["rewritten"])); n > 0 {
		fmt.Fprintf(outWriter(c), "%s %d file(s)\n", rewrote, n)
	}
	if n := len(anySlice(out["connectors_rewritten"])); n > 0 {
		fmt.Fprintf(outWriter(c), "%s %d connector(s)\n", rewrote, n)
	}
	return nil
}

func anySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func updateStickyPath(c *cli.Command, id, name, newPath string) error {
	if newPath == "" {
		return nil
	}
	st, err := stickyFor(c)
	if err != nil {
		return err
	}
	if st != nil && (st.WorkspaceID == id || equalFoldName(id, st.Name) || equalFoldName(name, st.Name) || st.WorkspaceID == name) {
		st.Path = newPath
		if err := st.Save(); err != nil {
			return err
		}
	}
	if link, ok := FindLinked(id); ok {
		link.Path = newPath
		return link.Save()
	}
	if name != "" {
		if link, ok := FindLinked(name); ok {
			link.Path = newPath
			return link.Save()
		}
	}
	return nil
}

func runWorkspaceRename(_ context.Context, c *cli.Command) error {
	id, name := c.Args().Get(0), c.Args().Get(1)
	if id == "" || name == "" {
		return fmt.Errorf("usage: trebi workspace rename <id> <new-name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildWorkspaceRename(id, name), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "renamed %s → %s\n", id, name)
	return nil
}

func runWorkspaceHandleCheck(_ context.Context, c *cli.Command) error {
	handle := c.Args().Get(0)
	if handle == "" {
		return fmt.Errorf("usage: trebi workspace handle-check <handle> [--workspace <id>]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
	}
	req := request.HTTPRequest{Method: "GET", Path: request.BuildWorkspaceHandleCheckPath(handle, workspaceArg(c))}
	if err := client.DoHTTP(req, &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	if out.OK {
		fmt.Fprintln(outWriter(c), "ok")
		return nil
	}
	fmt.Fprintln(outWriter(c), "not ok: "+out.Reason)
	return nil
}

func runWorkspaceSet(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		// -w <id|name> names the workspace, like the other workspace calls.
		id = workspaceFlag(c)
	}
	if id == "" {
		return fmt.Errorf("usage: trebi workspace set <id> [--name] [--git-enabled] [--people] [--alerts] [--notify] [--contacts]")
	}
	route := map[string]any{}
	for flag, key := range map[string]string{"alerts": "alerts", "notify": "notify", "contacts": "contacts", "people": "people"} {
		if c.IsSet(flag) {
			route[key] = patchValue(key, c.String(flag))
		}
	}
	if c.IsSet("handle") {
		route["handle"] = c.String("handle")
	}
	chains := map[string]any{}
	if c.IsSet("chains") {
		chains["enabled"] = c.Bool("chains")
	}
	for flag, key := range map[string]string{"chain-max-hops": "max_hops", "chain-max-turns": "max_turns", "chain-pair-per-hour": "pair_per_hour"} {
		if c.IsSet(flag) {
			chains[key] = c.Int(flag)
		}
	}
	if c.IsSet("chain-max-usd") {
		chains["max_usd"] = c.Float("chain-max-usd")
	}
	if len(chains) > 0 {
		route["chains"] = chains
	}
	if !c.IsSet("name") && !c.IsSet("git-enabled") && len(route) == 0 {
		return fmt.Errorf("set --name, --handle, --git-enabled, --people, --alerts, --notify, --contacts, or a --chain flag")
	}
	var name *string
	var git *bool
	if c.IsSet("name") {
		n := c.String("name")
		name = &n
	}
	if c.IsSet("git-enabled") {
		g := c.Bool("git-enabled")
		git = &g
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildWorkspacePatch(id, name, git, route, c.Bool("yes")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "updated %s\n", id)
	return nil
}

// runWorkspacePersonSet changes the role, the ids, or the notification order
// of one person. The workspace is the first argument, else the -w flag or
// the sticky context.
func runWorkspacePersonSet(_ context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	id, name := workspaceFlag(c), ""
	if len(args) > 0 {
		name = args[0]
	}
	if len(args) > 1 {
		id, name = args[0], args[1]
	}
	if id == "" || name == "" {
		return fmt.Errorf("usage: trebi workspace person set <id|name> <person> [--role admin|member] [--ids a,b] [--order app,email@30m] [--quiet 22:00-07:00] [--daily-at 08:00] [--group health=daily] [--urgent payment,deadline]")
	}
	p := request.PersonPatch{}
	if c.IsSet("role") {
		role := c.String("role")
		p.Role = &role
	}
	if c.IsSet("ids") {
		var ids []string
		for _, v := range strings.Split(c.String("ids"), ",") {
			if v = strings.TrimSpace(v); v != "" {
				ids = append(ids, v)
			}
		}
		p.IDs = &ids
	}
	notifyFlags := c.IsSet("order") || c.IsSet("quiet") || c.IsSet("zone") || c.IsSet("daily-at") || c.IsSet("group") || c.IsSet("urgent")
	if notifyFlags {
		rail, err := railFlags(c)
		if err != nil {
			return err
		}
		p.Notify = rail
	}
	if p.Role == nil && p.IDs == nil && p.Notify == nil {
		return fmt.Errorf("set --role admin|member, --ids <list>, or a notification flag (--order, --quiet, --daily-at, --group, --urgent)")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var person map[string]any
	if err := client.DoHTTP(request.BuildWorkspacePersonPatch(id, name, p, c.Bool("yes")), &person); err != nil {
		return err
	}
	var ids []string
	for _, v := range anySlice(person["ids"]) {
		ids = append(ids, fmt.Sprint(v))
	}
	fmt.Fprintf(outWriter(c), "updated %s: role %s, ids %s\n", mapStr(person, "name"), mapStr(person, "role"), strings.Join(ids, ", "))
	if rail, ok := person["notify"].(map[string]any); ok {
		urgent, _ := rail["urgent"].(map[string]any)
		printRail(outWriter(c), rail, urgent)
	}
	return nil
}

// railFlags reads the notification flags of a person patch into the notify
// object. A flag that is not set names no part, so that part keeps its
// value. --urgent always names all four switches.
func railFlags(c *cli.Command) (map[string]any, error) {
	rail := map[string]any{}
	for _, part := range []struct {
		flag, key string
		read      func(*cli.Command) (any, error)
	}{
		{"order", "order", orderFlag}, {"quiet", "quiet", quietFlag}, {"daily-at", "daily_at", dailyFlag},
		{"group", "groups", groupsFlag}, {"urgent", "urgent", urgentFlag},
	} {
		if !c.IsSet(part.flag) {
			continue
		}
		v, err := part.read(c)
		if err != nil {
			return nil, err
		}
		rail[part.key] = v
	}
	// The zone is a part of the quiet hours, so it counts as a set of them.
	if _, ok := rail["quiet"]; !ok && c.IsSet("zone") {
		v, err := quietFlag(c)
		if err != nil {
			return nil, err
		}
		rail["quiet"] = v
	}
	return rail, nil
}

func orderFlag(c *cli.Command) (any, error) {
	return notify.ParseOrder(c.String("order"))
}

func quietFlag(c *cli.Command) (any, error) {
	from, to, ok := strings.Cut(strings.ReplaceAll(c.String("quiet"), " ", ""), "-")
	if !ok || !clockRe.MatchString(from) || !clockRe.MatchString(to) {
		return nil, fmt.Errorf("--quiet wants HH:MM-HH:MM, for example 22:00-07:00")
	}
	quiet := map[string]any{"from": from, "to": to}
	if zone := c.String("zone"); zone != "" {
		quiet["zone"] = zone
	}
	return quiet, nil
}

func dailyFlag(c *cli.Command) (any, error) {
	if t := c.String("daily-at"); !clockRe.MatchString(t) {
		return nil, fmt.Errorf("--daily-at wants HH:MM, for example 08:00")
	}
	return c.String("daily-at"), nil
}

func groupsFlag(c *cli.Command) (any, error) {
	groups := map[string]string{}
	for _, g := range c.StringSlice("group") {
		name, mode, ok := strings.Cut(g, "=")
		if !ok {
			return nil, fmt.Errorf("--group wants <group>=now|daily|quiet|off, for example health=daily")
		}
		groups[strings.TrimSpace(name)] = strings.TrimSpace(mode)
	}
	return groups, nil
}

// urgentFlag reads --urgent: the switches that are on, or none for all four
// off. agent is the short name of agent_says.
func urgentFlag(c *cli.Command) (any, error) {
	on := notify.UrgentRules{}
	if list := strings.ToLower(strings.ReplaceAll(c.String("urgent"), " ", "")); list != "none" {
		for _, v := range strings.Split(list, ",") {
			if err := turnUrgent(&on, v); err != nil {
				return nil, err
			}
		}
	}
	return on, nil
}

func turnUrgent(on *notify.UrgentRules, name string) error {
	switch name {
	case "":
	case "payment":
		on.Payment = true
	case "deadline":
		on.Deadline = true
	case "new_person":
		on.NewPerson = true
	case "agent", "agent_says":
		on.AgentSays = true
	default:
		return fmt.Errorf("--urgent knows payment, deadline, new_person, and agent; not %q", name)
	}
	return nil
}

// clockRe is a time of day, HH:MM.
var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// printRail prints the notification order of a person as JSON gives it.
// urgent is the set of rules that are on; nil prints none.
func printRail(w io.Writer, rail, urgent map[string]any) {
	steps, _ := rail["order"].([]any)
	source := ""
	if len(steps) == 0 {
		source = " (the default order)"
	}
	fmt.Fprintf(w, "order%s:", source)
	for i, st := range steps {
		m, _ := st.(map[string]any)
		text := mapStr(m, "via")
		if m["daily"] == true {
			text += " (daily email)"
		}
		if after := mapStr(m, "after"); after != "" {
			text += " after " + after
		}
		if to := mapStr(m, "to"); to != "" {
			text += " to " + to
		}
		if i > 0 {
			fmt.Fprint(w, ",")
		}
		fmt.Fprintf(w, " %d %s", i, text)
	}
	fmt.Fprintln(w)
	if q, ok := rail["quiet"].(map[string]any); ok {
		fmt.Fprintf(w, "quiet hours: %s to %s %s\n", mapStr(q, "from"), mapStr(q, "to"), dash(mapStr(q, "zone")))
	}
	if at := mapStr(rail, "daily_at"); at != "" {
		fmt.Fprintf(w, "daily email: %s\n", at)
	}
	if groups, ok := rail["groups"].(map[string]any); ok {
		for _, g := range slices.Sorted(maps.Keys(groups)) {
			fmt.Fprintf(w, "group %s: %v\n", g, groups[g])
		}
	}
	if urgent != nil {
		var on []string
		for _, rule := range []struct{ key, label string }{{"payment", "payment"}, {"deadline", "deadline"}, {"new_person", "new person"}, {"agent_says", "agent says"}} {
			if urgent[rule.key] == true {
				on = append(on, rule.label)
			}
		}
		fmt.Fprintf(w, "urgent: %s\n", strings.Join(on, ", "))
	}
}

// workspaceEmailArg resolves the optional workspace argument: an explicit
// id/name, else the flag/sticky context.
func workspaceEmailArg(c *cli.Command) (string, error) {
	if id := c.Args().Get(0); id != "" {
		return id, nil
	}
	if id := workspaceFlag(c); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("workspace id/name required (or set sticky context: trebi workspace use)")
}

func runWorkspaceEmailShow(_ context.Context, c *cli.Command) error {
	id, err := workspaceEmailArg(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildWorkspaceEmailGetPath(id, c.Bool("reveal")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Address: %s\n", mapStr(body, "address"))
	fmt.Fprintf(w, "Masked:  %s\n", mapStr(body, "masked"))
	fmt.Fprintf(w, "Created: %s\n", mapStr(body, "created_at"))
	if r := mapStr(body, "rotated_at"); r != "" {
		fmt.Fprintf(w, "Rotated: %s\n", r)
	}
	return nil
}

func runWorkspaceEmailRotate(_ context.Context, c *cli.Command) error {
	id, err := workspaceEmailArg(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceEmailRotate(id, c.String("handle"), c.Bool("yes")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	fmt.Fprintf(outWriter(c), "rotated: %s\n", mapStr(body, "address"))
	return nil
}

func clearStickyIfWorkspace(c *cli.Command, id string) error {
	st, err := stickyFor(c)
	if err != nil {
		return err
	}
	if st == nil {
		return nil
	}
	if st.WorkspaceID == id || equalFoldName(id, st.Name) {
		return ClearStickyContext()
	}
	return nil
}

func runWorkspaceList(_ context.Context, c *cli.Command) error {
	sticky, err := stickyFor(c)
	if err != nil {
		return err
	}
	linked, err := linkedFor(c)
	if err != nil {
		return err
	}
	local, localErr := localClientFor(c)
	if localErr != nil {
		local = nil // the local daemon is optional; linked workspaces still render
	}
	rows := localWorkspaceRows(sticky, local, c.Int("limit"))
	rows = append(rows, linkedWorkspaceRows(sticky, linked)...)

	if c.Bool("json") {
		return encodeJSON(c, map[string]any{"workspaces": rows})
	}
	if len(rows) == 0 {
		fmt.Fprintln(outWriter(c), "(no workspaces; start local daemon or: trebi workspace add --url …)")
		return nil
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"*", "ID", "Name", "Path", "Origin", "Admins"})
	for _, r := range rows {
		tbl.AppendRow(table.Row{r.Active, r.ID, dash(r.Name), dash(r.Path), r.Origin, dash(strings.Join(r.Admins, ", "))})
	}
	renderTable(tbl)
	return nil
}

// localWorkspaceRows lists daemon workspaces (empty when the daemon is offline).
func localWorkspaceRows(sticky *StickyContext, client *APIClient, limit int) []wsRow {
	activeID := ""
	if sticky != nil {
		activeID = sticky.WorkspaceID
	}
	if client == nil {
		return nil
	}
	var body struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	if err := client.GetJSON(request.BuildWorkspacesListPath(limit), &body); err != nil {
		return nil
	}
	var rows []wsRow
	for _, ws := range body.Workspaces {
		id := mapStr(ws, "id")
		act := ""
		if id == activeID && (sticky == nil || !sticky.IsRemote()) {
			act = "*"
		}
		var admins []string
		for _, p := range anySlice(ws["people"]) {
			if person, ok := p.(map[string]any); ok && mapStr(person, "role") == "admin" {
				admins = append(admins, mapStr(person, "name"))
			}
		}
		rows = append(rows, wsRow{
			ID: id, Name: mapStr(ws, "name"), Path: mapStr(ws, "path"),
			Origin: "local", Active: act, Admins: admins,
		})
	}
	return rows
}

func linkedWorkspaceRows(sticky *StickyContext, linked []LinkedWorkspace) []wsRow {
	var rows []wsRow
	for _, w := range linked {
		act := ""
		if sticky != nil && sticky.IsRemote() && sticky.WorkspaceID == w.ID && sticky.URL == w.URL {
			act = "*"
		}
		rows = append(rows, wsRow{
			ID: w.ID, Name: w.Name, Path: w.Path,
			Origin: w.URL, Active: act,
		})
	}
	return rows
}

// errAdminRequired is the usage error of a create with no --admin.
var errAdminRequired = fmt.Errorf("add at least one --admin; that person gets the role admin and the alerts of this workspace")

// adminPeople turns the --admin addresses into admin persons. The first one
// takes --admin-name; each other name is the local part of its address.
func adminPeople(c *cli.Command) []request.Person {
	addrs := c.StringSlice("admin")
	people := make([]request.Person, 0, len(addrs))
	for i, addr := range addrs {
		name := ""
		if i == 0 {
			name = c.String("admin-name")
		}
		p := audience.AdminPerson(name, addr)
		people = append(people, request.Person{Name: p.Name, IDs: p.IDs, Role: string(p.Role)})
	}
	return people
}

func runWorkspaceAdd(_ context.Context, c *cli.Command) error {
	remoteURL := strings.TrimSpace(c.String("url"))
	// Linking an existing remote workspace (--url --id) makes no workspace.
	if len(c.StringSlice("admin")) == 0 && (remoteURL == "" || c.String("id") == "") {
		return errAdminRequired
	}
	if remoteURL == "" {
		path := c.Args().Get(0)
		if path == "" && (!c.Bool("mkdir") || c.String("name") == "") {
			return fmt.Errorf("path required (or --create --name for pathless, or --url/--remote)")
		}
		return workspaceAddLocal(c, path)
	}
	return workspaceAddRemote(c, remoteURL)
}

func workspaceAddLocal(c *cli.Command, path string) error {
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("local daemon: %w (is trebid running?)", err)
	}
	name := c.String("name")
	if name == "" && path != "" {
		name = filepath.Base(path)
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceAdd(path, name, c.String("handle"), adminPeople(c), c.Bool("mkdir")), &out); err != nil {
		return err
	}
	id := mapStr(out, "id")
	if id == "" {
		id = mapStr(out, "workspace_id")
	}
	dispName := mapStr(out, "name")
	if dispName == "" {
		dispName = name
	}
	if p := mapStr(out, "path"); p != "" {
		path = p
	}
	fmt.Fprintf(outWriter(c), "workspace %s path=%s\n", dash(id), path)
	if c.Bool("use") && id != "" {
		st := StickyContext{
			WorkspaceID: id, Name: dispName, Path: path,
		}
		if err := st.Save(); err != nil {
			return err
		}
		fmt.Fprintln(outWriter(c), "sticky context → local "+id)
	}
	return nil
}

func workspaceAddRemote(c *cli.Command, remoteURL string) error {
	remoteURL = strings.TrimRight(remoteURL, "/")
	client := remoteClient(remoteURL)
	if !c.Bool("skip-check") {
		var health map[string]any
		if err := client.GetJSON(request.BuildSystemHealthPath(), &health); err != nil {
			return fmt.Errorf("remote health check failed: %w", err)
		}
	}

	var id, name, path string
	var err error
	switch {
	case c.String("id") != "":
		// Link existing remote workspace.
		id = c.String("id")
		name, path, err = client.FindWorkspace(id, remoteURL)
		if err != nil {
			return err
		}
		if n := c.String("name"); n != "" {
			name = n
		}
	case c.NArg() >= 1 || (c.Bool("mkdir") && c.String("name") != ""):
		// Register path on remote host, then link (path optional with --create --name).
		id, name, path, err = registerRemoteWorkspace(c, client)
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("remote add needs a path (register on host), --create --name, or --id (link existing)")
	}
	if id == "" {
		return fmt.Errorf("remote workspace id missing in response")
	}
	link := LinkedWorkspace{ID: id, Name: name, Path: path, URL: remoteURL}
	if err := link.Save(); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "linked workspace %s @ %s\n", id, remoteURL)
	// Remote add always becomes sticky so later commands use that API endpoint.
	st := link.Sticky()
	if err := st.Save(); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "sticky context → %s (%s)\n", id, remoteURL)
	return nil
}

// registerRemoteWorkspace registers the path argument on the remote host.
func registerRemoteWorkspace(c *cli.Command, client *APIClient) (id, name, path string, err error) {
	path = c.Args().Get(0)
	name = c.String("name")
	create := c.Bool("mkdir")
	if path == "" && (!create || name == "") {
		return "", "", "", fmt.Errorf("remote add needs a path (register on host) or --id (link existing)")
	}
	if name == "" && path != "" {
		name = filepath.Base(path)
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceAdd(path, name, c.String("handle"), adminPeople(c), create), &out); err != nil {
		return "", "", "", err
	}
	id = mapStr(out, "id")
	if id == "" {
		id = mapStr(out, "workspace_id")
	}
	if n := mapStr(out, "name"); n != "" {
		name = n
	}
	if p := mapStr(out, "path"); p != "" {
		path = p
	}
	return id, name, path, nil
}

func runWorkspaceUse(_ context.Context, c *cli.Command) error {
	key := c.Args().Get(0)
	if key == "" {
		return fmt.Errorf("usage: trebi workspace use <id|name>")
	}
	linked, err := linkedFor(c)
	if err != nil {
		return err
	}
	// Linked remote first.
	if link, ok := findLinked(linked, key); ok {
		st := link.Sticky()
		if err := st.Save(); err != nil {
			return err
		}
		fmt.Fprintf(outWriter(c), "sticky context → %s @ %s\n", link.ID, link.URL)
		return nil
	}
	// Local daemon workspace.
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("workspace %q not linked and local daemon unavailable: %w", key, err)
	}
	var body struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	if err := client.GetJSON(request.BuildWorkspacesListPath(0), &body); err != nil {
		return err
	}
	for _, ws := range body.Workspaces {
		id := mapStr(ws, "id")
		name := mapStr(ws, "name")
		if id == key || equalFoldName(key, name) {
			st := StickyContext{
				WorkspaceID: id,
				Name:        name,
				Path:        mapStr(ws, "path"),
			}
			if err := st.Save(); err != nil {
				return err
			}
			fmt.Fprintf(outWriter(c), "sticky context → local %s\n", id)
			return nil
		}
	}
	return fmt.Errorf("workspace %q not found (local or linked)", key)
}

func runWorkspaceCurrent(_ context.Context, c *cli.Command) error {
	st, err := stickyFor(c)
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Fprintln(outWriter(c), "(no sticky workspace; trebi workspace use <id>)")
		return nil
	}
	if c.Bool("json") {
		return encodeJSON(c, st)
	}
	origin := "local"
	if st.IsRemote() {
		origin = st.URL
	}
	fmt.Fprintf(outWriter(c), "workspace_id: %s\n", st.WorkspaceID)
	if st.Name != "" {
		fmt.Fprintf(outWriter(c), "name: %s\n", st.Name)
	}
	if st.Path != "" {
		fmt.Fprintf(outWriter(c), "path: %s\n", st.Path)
	}
	fmt.Fprintf(outWriter(c), "origin: %s\n", origin)
	return nil
}

// resolveWorkspaceID picks the subcommand --workspace / sticky / global -w
// workspace, else the first on the active daemon.
func resolveWorkspaceID(c *cli.Command, client *APIClient) (string, error) {
	if ws := workspaceFlag(c); ws != "" {
		return ws, nil
	}
	var wss struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	if err := client.GetJSON(request.BuildWorkspacesListPath(0), &wss); err != nil {
		return "", err
	}
	if len(wss.Workspaces) == 0 {
		return "", fmt.Errorf("no workspaces")
	}
	return mapStr(wss.Workspaces[0], "id"), nil
}

// machineArg reports whether arg names a machine of the account (id or
// name). A path wins when arg has a separator or starts with "." or "~".
func machineArg(c *cli.Command, arg string) (string, bool, error) {
	if strings.ContainsAny(arg, `/\`) || strings.HasPrefix(arg, ".") || strings.HasPrefix(arg, "~") {
		return "", false, nil
	}
	client, err := clientFor(c)
	if err != nil {
		return "", false, err
	}
	var body struct {
		Machines []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			IsSelf bool   `json:"is_self"`
		} `json:"machines"`
	}
	if err := client.GetJSON(request.BuildMachinesPath(), &body); err != nil {
		return "", false, err
	}
	for _, m := range body.Machines {
		if !m.IsSelf && (m.ID == arg || strings.EqualFold(m.Name, arg)) {
			return m.ID, true, nil
		}
	}
	return "", false, nil
}

// runWorkspaceMoveCheck asks the other machine whether it has what the runs
// of the workspace used. With --fix it first writes the named tools into the
// tool file of the workspace, then it checks again.
func runWorkspaceMoveCheck(ctx context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		id = workspaceFlag(c)
	}
	machine := c.Args().Get(1)
	if id == "" || machine == "" {
		return fmt.Errorf("usage: trebi workspace move-check <id|name> <machine>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if c.IsSet("fix") {
		if _, err := confirmed(c, "writes tools into the tool file of the workspace"); err != nil {
			return err
		}
		var fixed map[string]any
		if err := client.DoHTTP(request.BuildWorkspaceMoveFix(id, machine, c.StringSlice("fix"), c.String("since"), true), &fixed); err != nil {
			return err
		}
		if c.Bool("json") {
			if err := encodeJSON(c, fixed); err != nil {
				return err
			}
		} else {
			tools, _ := fixed["tools"].([]any)
			for _, it := range tools {
				row, _ := it.(map[string]any)
				fmt.Fprintf(outWriter(c), "%s: %s\n", mapStr(row, "name"), dash(mapStr(row, "source")))
			}
			if len(tools) == 0 {
				fmt.Fprintln(outWriter(c), "Nothing to fix.")
			}
		}
	}
	var raw json.RawMessage
	if err := client.DoHTTP(request.BuildWorkspaceMoveCheck(id, machine, c.String("since")), &raw); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, raw)
	}
	var check moves.Check
	if err := json.Unmarshal(raw, &check); err != nil {
		return err
	}
	return renderMoveCheck(outWriter(c), &check)
}

// renderMoveCheck writes the state of the check and one row for each item.
func renderMoveCheck(w io.Writer, check *moves.Check) error {
	switch check.State {
	case moves.CheckReady:
		fmt.Fprintf(w, "Ready: %s has what the runs of this workspace used.\n", check.Machine)
	case moves.CheckUnknown:
		fmt.Fprintf(w, "Unknown: Trebi could not check %s: %s.\n", check.Machine, checkReason(check.Reason))
	default:
		fmt.Fprintf(w, "%d things to fix on %s, %d notes.\n", check.Fix, check.Machine, check.Notes)
	}
	if len(check.Items) == 0 {
		return nil
	}
	tbl := newTable(w, []string{"Kind", "Name", "On " + check.Machine, "Action"})
	for _, it := range check.Items {
		state := it.State
		if it.Detail != "" && it.State != machines.CheckDiffers {
			state += " (" + it.Detail + ")"
		}
		tbl.AppendRow(table.Row{it.Kind, it.Name, state, string(it.Action)})
	}
	renderTable(tbl)
	return nil
}

// checkReason says why the other machine gave no answer.
func checkReason(reason string) string {
	switch reason {
	case moves.ReasonOffline:
		return "that machine is not connected now"
	case moves.ReasonUpdateNeeded:
		return "that machine runs an older Trebi; update Trebi there"
	default:
		return "that machine answered with an error"
	}
}

// runWorkspaceMoveToMachine starts the move and follows it to the end.
func runWorkspaceMoveToMachine(ctx context.Context, c *cli.Command, id, machine string) error {
	confirm, err := confirmed(c, "moves workspace "+id+" with its history and secrets to machine "+machine+"; this machine keeps a read-only copy")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var mv map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceMoveToMachine(id, machine, c.StringSlice("copy-skill"), confirm), &mv); err != nil {
		return err
	}
	ws, moveID := mapStr(mv, "workspace_id"), mapStr(mv, "id")
	phase := ""
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if p := mapStr(mv, "phase"); p != phase {
			phase = p
			if !c.Bool("json") {
				fmt.Fprintf(outWriter(c), "%s\n", p)
			}
		}
		if phase == "done" || phase == "failed" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		if err := client.DoHTTP(request.BuildWorkspaceMoveGet(ws, moveID), &mv); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, mv)
	}
	if phase == "failed" {
		return fmt.Errorf("move failed: %s", mapStr(mv, "error"))
	}
	fmt.Fprintf(outWriter(c), "moved %s to %s\n", id, mapStr(mv, "machine"))
	return nil
}
