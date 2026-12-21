package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

func notifyCommand() *cli.Command {
	scopeFlags := func(extra ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace name or id"},
			&cli.StringFlag{Name: "agent", Usage: "agent name, for example cmo"},
			&cli.StringFlag{Name: "job", Usage: "job name (needs a workspace)"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		}, extra...)
	}
	return &cli.Command{
		Name:  "notify",
		Usage: "alert routes and levels: show the route and the levels of a scope, send a test along it, list the groups and kinds",
		Commands: []*cli.Command{
			{
				Name: "route", Usage: "show the resolved alert route and the level of each alert kind that a layer sets",
				Flags:  scopeFlags(&cli.StringFlag{Name: "kind", Usage: "alert kind; show its level in the scope"}),
				Action: runNotifyRoute,
			},
			{
				Name: "groups", Usage: "list the alert groups, their kinds, and the alerts of today",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runNotifyGroups,
			},
			{
				Name: "person", Usage: "show the notification order of a person: the steps, the urgent rules, and the problem of each step",
				ArgsUsage: "<workspace> <person>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:    runNotifyPerson,
			},
			{
				Name: "test", Usage: "send one test message per usable step; with --person, on each step of the order of that person",
				Flags:  scopeFlags(&cli.StringFlag{Name: "person", Usage: "test the order of this person of the workspace"}, &cli.IntFlag{Name: "step", Value: -1, Usage: "test only this step index"}),
				Action: runNotifyTest,
			},
		},
	}
}

func notifyScope(c *cli.Command) request.NotifyScope {
	sc := request.NotifyScope{Agent: c.String("agent"), Job: c.String("job"), Kind: c.String("kind"), Person: c.String("person")}
	if w := workspaceArg(c); w != "" {
		sc.Workspace = resolveWorkspaceHint(c, w)
	}
	return sc
}

func runNotifyRoute(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildNotifyRoutePath(notifyScope(c)), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Source:  %s\n", dash(mapStr(body, "source")))
	fmt.Fprintf(w, "Recipients: %s (%s)\n", dash(joinAny(body["recipients"])), mapStr(body, "recipients_source"))
	tbl := newTable(w, []string{"Step", "Via", "To", "Targets", "Problem"})
	steps, _ := body["steps"].([]any)
	for i, s := range steps {
		st, _ := s.(map[string]any)
		tbl.AppendRow(table.Row{i, mapStr(st, "via"), dash(mapStr(st, "to")), dash(joinAny(st["targets"])), dash(mapStr(st, "problem"))})
	}
	renderTable(tbl)
	if len(steps) == 0 {
		fmt.Fprintln(w, "no steps: alerts stay in the inbox")
	}
	kinds := newTable(w, []string{"Kind", "Level", "Source"})
	list, _ := body["kinds"].([]any)
	for _, k := range list {
		km, _ := k.(map[string]any)
		if mapStr(km, "source") != "default" {
			kinds.AppendRow(table.Row{mapStr(km, "kind"), mapStr(km, "level"), mapStr(km, "source")})
		}
	}
	renderTable(kinds)
	fmt.Fprintln(w, "Other kinds: message (default)")
	if level := mapStr(body, "level"); level != "" {
		src := mapStr(body, "level_source")
		if src == "default" {
			fmt.Fprintf(w, "Level: %s (default)\n", level)
		} else {
			fmt.Fprintf(w, "Level: %s (set on %s)\n", level, src)
		}
	}
	return nil
}

func runNotifyGroups(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildNotifyGroupsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Group", "Kind", "Label", "Today"})
	list, _ := body["groups"].([]any)
	for _, g := range list {
		gm, _ := g.(map[string]any)
		kinds, _ := gm["kinds"].([]any)
		for _, k := range kinds {
			km, _ := k.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(gm, "group"), mapStr(km, "kind"), mapStr(km, "label"), mapStr(km, "today")})
		}
	}
	renderTable(tbl)
	return nil
}

func runNotifyTest(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var step *int
	if n := c.Int("step"); n >= 0 {
		step = &n
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildNotifyTest(notifyScope(c), step), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"Step", "Via", "Status", "Outbox", "Error"})
	results, _ := body["results"].([]any)
	for _, r := range results {
		res, _ := r.(map[string]any)
		tbl.AppendRow(table.Row{mapStr(res, "step"), dash(mapStr(res, "via")), colorStatus(w, mapStr(res, "status")), dash(mapStr(res, "outbox_id")), dash(mapStr(res, "error"))})
	}
	renderTable(tbl)
	return nil
}

// runNotifyPerson shows the rail of one person. The workspace is the first
// argument, else the -w flag or the sticky context.
func runNotifyPerson(_ context.Context, c *cli.Command) error {
	id := workspaceFlag(c)
	name := ""
	if args := c.Args().Slice(); len(args) > 0 {
		name = args[0]
	}
	if len(c.Args().Slice()) > 1 {
		id, name = c.Args().Slice()[0], c.Args().Slice()[1]
	}
	if id == "" || name == "" {
		return fmt.Errorf("usage: trebi notify person <workspace> <person>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildNotifyPersonPath(id, name), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	rail, _ := body["rail"].(map[string]any)
	urgent, _ := body["urgent"].(map[string]any)
	source := mapStr(body, "source")
	fmt.Fprintf(w, "Order for %s (%s)\n", name, source)
	printRail(w, rail, urgent)
	tbl := newTable(w, []string{"Step", "Problem", "What to do"})
	for _, p := range anySlice(body["problems"]) {
		m, _ := p.(map[string]any)
		tbl.AppendRow(table.Row{m["step"], mapStr(m, "code"), mapStr(m, "message")})
	}
	if tbl.Length() > 0 {
		renderTable(tbl)
	} else if source == "default" {
		fmt.Fprintln(w, "No problem. This person set no order, so Trebi uses the default.")
	}
	return nil
}

// joinAny joins a JSON string list for display.
func joinAny(v any) string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, fmt.Sprint(x))
	}
	return strings.Join(out, ", ")
}
