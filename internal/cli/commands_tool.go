package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/pmezard/go-difflib/difflib"
	atb "github.com/trebi-ai/agent-toolbed"
	atbcli "github.com/trebi-ai/agent-toolbed/cli"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/toolbed"
)

// RunToolbed runs the toolbed command tree of the library, with
// the toolbed home of Trebi, and gives its exit code. app.Main calls it when
// the binary runs as toolbed (the link in <toolbed home>/bin). It
// writes the user file and the hooks; only the daemon writes the Trebi layer.
func RunToolbed(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dir := home.ToolbedDir()
	h := atb.NewHome(dir)
	opts := atbcli.Options{
		Name:   atb.SelfCommand,
		Usage:  "the tools that the agents of this machine use",
		Home:   dir,
		Build:  api.Version,
		Layers: []atb.LayerFile{{Name: atb.LayerProduct, Label: "Trebi", Path: filepath.Join(h.Layers(), "trebi.yaml"), SkillsDir: home.SkillsDir()}},
		Stdin:  stdin, Stdout: stdout, Stderr: stderr,
	}
	opts.Self = []string{filepath.Join(h.Bin(), atb.SelfCommand)}
	return atbcli.Run(ctx, opts, args)
}

// IsToolbed reports whether argv0 names the toolbed link.
func IsToolbed(argv0 string) bool {
	return strings.TrimSuffix(filepath.Base(argv0), ".exe") == atb.SelfCommand
}

func toolCommand() *cli.Command {
	jsonFlag := &cli.BoolFlag{Name: "json", Usage: "emit JSON"}
	wsFlag := &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id or name"}
	dryRunFlag := &cli.BoolFlag{Name: "dry-run", Usage: "show the change and write nothing"}
	yesFlag := &cli.BoolFlag{Name: "yes", Usage: "apply with no question"}
	return &cli.Command{
		Name:  "tool",
		Usage: "the tools that runs on this machine can use",
		Commands: []*cli.Command{
			{Name: "list", Aliases: []string{"ls"}, Usage: "list the tools of Trebi, of you, and of each workspace", Flags: []cli.Flag{jsonFlag}, Action: runToolList},
			{Name: "show", Usage: "show one tool", ArgsUsage: "<name>", Flags: []cli.Flag{jsonFlag}, Action: runToolShow},
			{Name: "add", Usage: "add a tool to the tools of Trebi and get it on this machine", ArgsUsage: "<name>",
				Flags: []cli.Flag{jsonFlag, wsFlag, &cli.StringFlag{Name: "from", Usage: "exact source, for example github:owner/repo"}}, Action: runToolAdd},
			{Name: "remove", Aliases: []string{"rm"}, Usage: "remove a tool from the tools of Trebi; the copy stays", ArgsUsage: "<name>", Action: runToolRemove},
			{Name: "pin", Usage: "end a version change: the other machines follow this machine, or --keep the earlier version for jobs", ArgsUsage: "<name>",
				Flags: []cli.Flag{jsonFlag, &cli.BoolFlag{Name: "keep", Usage: "keep the earlier version for jobs"}}, Action: runToolPin},
			{Name: "sync", Usage: "get the tools of one workspace, or of all", Flags: []cli.Flag{jsonFlag, wsFlag}, Action: runToolSync},
			{Name: "import", Usage: "add the tools that past runs or agent sessions used; never installs",
				Flags: []cli.Flag{jsonFlag,
					&cli.StringSliceFlag{Name: "from", Usage: "runs, or session logs: claude, codex, shell"},
					&cli.StringFlag{Name: "used-since", Usage: "for example 30d or 72h"},
					&cli.StringSliceFlag{Name: "select", Usage: "only these candidates"},
					&cli.BoolFlag{Name: "dry-run", Usage: "show the candidates and add nothing"},
					&cli.BoolFlag{Name: "yes", Usage: "add with no question"},
				}, Action: runToolImport},
			{Name: "used", Usage: "the tools that runs used and that no tool list of Trebi or of a workspace has",
				Flags: []cli.Flag{jsonFlag, wsFlag, &cli.StringFlag{Name: "since", Usage: "for example 30d or 72h"}}, Action: runToolUsed},
			{Name: "hooks", Usage: "show or set the tools in Claude and Codex outside Trebi",
				Flags: []cli.Flag{jsonFlag, &cli.BoolFlag{Name: "on", Usage: "turn on"}, &cli.BoolFlag{Name: "off", Usage: "turn off"}}, Action: runToolHooks},
			{Name: "instructions", Usage: "the global instructions of the harnesses on this machine: show, diff, set, import, or scan a folder",
				Flags: []cli.Flag{jsonFlag}, Action: runToolInstructions,
				Commands: []*cli.Command{
					{Name: "diff", Usage: "show the text change of each harness file from the one copy", ArgsUsage: "[harness]",
						Flags: []cli.Flag{jsonFlag}, Action: runToolInstructionsDiff},
					{Name: "set", Usage: "set the source of the instructions and the harnesses that link to it, or turn them off",
						ArgsUsage: "<source> [--harness h]... | --off",
						Flags: []cli.Flag{jsonFlag,
							&cli.StringSliceFlag{Name: "harness", Usage: "a harness that links to the one copy; repeat for each harness"},
							&cli.BoolFlag{Name: "off", Usage: "remove the entry; each link becomes a plain file again"},
							dryRunFlag}, Action: runToolInstructionsSet},
					{Name: "import", Usage: "adopt the global instruction file of a harness as the one copy", ArgsUsage: "<harness>",
						Flags: []cli.Flag{jsonFlag, dryRunFlag, yesFlag}, Action: runToolInstructionsImport},
					{Name: "scan", Usage: "scan a folder for CLAUDE.md and GEMINI.md files with other text than the AGENTS.md next to them", ArgsUsage: "[root]",
						Flags: []cli.Flag{jsonFlag,
							&cli.BoolFlag{Name: "fix", Usage: "replace each file that differs with the one line @AGENTS.md, after a backup"},
							dryRunFlag, yesFlag}, Action: runToolInstructionsScan},
				}},
			toolItemsCommand(),
			toolMCPStartCommand(),
			{Name: "login", Usage: "start the login of a tool", ArgsUsage: "<name>", Flags: []cli.Flag{jsonFlag}, Action: runToolLogin},
			{Name: "logout", Usage: "end the login of a tool", ArgsUsage: "<name>", Flags: []cli.Flag{jsonFlag}, Action: runToolLogout},
			{Name: "env", Usage: "set or remove a value of the token of a tool", Commands: []*cli.Command{
				{Name: "set", Usage: "set one value of the token of a tool", ArgsUsage: "<name> <key>",
					Flags: []cli.Flag{jsonFlag, &cli.StringFlag{Name: "value-file", Usage: "read the value from a file (`-` for stdin)"}}, Action: runToolEnvSet},
				{Name: "remove", Aliases: []string{"rm"}, Usage: "remove one value of the token of a tool", ArgsUsage: "<name> <key>",
					Flags: []cli.Flag{jsonFlag}, Action: runToolEnvRemove},
			}},
			{Name: "need", Usage: "the tools that a workspace needs", Commands: []*cli.Command{
				{Name: "list", Aliases: []string{"ls"}, Usage: "list the needs of a workspace", Flags: []cli.Flag{jsonFlag, wsFlag}, Action: runToolNeedList},
				{Name: "add", Usage: "add a tool to the needs of a workspace", ArgsUsage: "<name>", Flags: []cli.Flag{jsonFlag, wsFlag}, Action: runToolNeedEdit(request.BuildWorkspaceToolAdd)},
				{Name: "remove", Aliases: []string{"rm"}, Usage: "remove a tool from the needs of a workspace", ArgsUsage: "<name>", Flags: []cli.Flag{jsonFlag, wsFlag}, Action: runToolNeedEdit(request.BuildWorkspaceToolRemove)},
			}},
			{Name: "ask", Usage: "answer a tool question of the Inbox", Commands: []*cli.Command{
				{Name: "add", Usage: "add the tool; the waiting run continues", ArgsUsage: "<id>", Flags: []cli.Flag{jsonFlag}, Action: runToolAsk("add")},
				{Name: "check", Usage: "check again after a person installed the tool", ArgsUsage: "<id>", Flags: []cli.Flag{jsonFlag}, Action: runToolAsk("check")},
				{Name: "dismiss", Usage: "answer not now; the waiting run ends", ArgsUsage: "<id>", Flags: []cli.Flag{jsonFlag}, Action: runToolAsk("dismiss")},
			}},
		},
	}
}

// toolDo sends one tool request and prints the reply as JSON, or with print.
func toolDo(c *cli.Command, req request.HTTPRequest, print func(map[string]any)) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(req, &body); err != nil {
		return err
	}
	if c.Bool("json") || print == nil {
		return encodeJSON(c, body)
	}
	print(body)
	return nil
}

func toolArg(c *cli.Command, usage string) (string, error) {
	name := strings.TrimSpace(c.Args().First())
	if name == "" {
		return "", errors.New("usage: trebi tool " + usage)
	}
	return name, nil
}

func toolSkillCell(row map[string]any) string {
	skills, _ := row["skills"].([]any)
	if len(skills) == 0 {
		return ""
	}
	states := make([]string, 0, len(skills))
	for _, it := range skills {
		m, _ := it.(map[string]any)
		states = append(states, mapStr(m, "state"))
	}
	return strings.Join(states, ", ")
}

func toolMCPCell(row map[string]any) string {
	m, _ := row["mcp"].(map[string]any)
	if m == nil {
		return ""
	}
	return mapStr(m, "state")
}

func toolLoginCell(row map[string]any) string {
	l, _ := row["login"].(map[string]any)
	if l == nil {
		return ""
	}
	return mapStr(l, "state")
}

func runToolList(_ context.Context, c *cli.Command) error {
	return toolDo(c, request.HTTPRequest{Method: "GET", Path: request.BuildToolsPath()}, func(body map[string]any) {
		items, _ := body["items"].([]any)
		tbl := newTable(outWriter(c), []string{"Name", "Version", "State", "Skill", "MCP", "Login", "Layer", "Used by"})
		for _, it := range items {
			row, _ := it.(map[string]any)
			used, _ := row["used_by"].([]any)
			names := make([]string, 0, len(used))
			for _, u := range used {
				names = append(names, fmt.Sprint(u))
			}
			tbl.AppendRow(table.Row{mapStr(row, "name"), dash(mapStr(row, "version")), mapStr(row, "state"),
				dash(toolSkillCell(row)), dash(toolMCPCell(row)), dash(toolLoginCell(row)),
				dash(mapStr(row, "layer")), dash(strings.Join(names, ", "))})
		}
		renderTable(tbl)
		if hooks, _ := body["hooks"].(map[string]any); hooks != nil {
			fmt.Fprintf(outWriter(c), "\nClaude and Codex outside Trebi: %s\n", mapStr(hooks, "state"))
		}
	})
}

func printTool(c *cli.Command) func(map[string]any) {
	return func(t map[string]any) {
		w := outWriter(c)
		for _, f := range []struct{ label, key string }{
			{"Name", "name"}, {"Version", "version"}, {"State", "state"}, {"Layer", "layer"},
			{"Installed by", "installed_by"}, {"Source", "source"}, {"Lock", "lock_version"}, {"Kept", "kept_version"},
		} {
			if v := mapStr(t, f.key); v != "" {
				fmt.Fprintf(w, "%-13s %s\n", f.label+":", v)
			}
		}
		if skills, _ := t["skills"].([]any); len(skills) > 0 {
			parts := make([]string, 0, len(skills))
			for _, it := range skills {
				m, _ := it.(map[string]any)
				parts = append(parts, mapStr(m, "name")+" ("+mapStr(m, "state")+")")
			}
			fmt.Fprintf(w, "%-13s %s\n", "Skills:", strings.Join(parts, ", "))
		}
		if m, _ := t["mcp"].(map[string]any); m != nil {
			fmt.Fprintf(w, "%-13s %s (%s)\n", "MCP:", mapStr(m, "kind"), mapStr(m, "state"))
		}
		if l, _ := t["login"].(map[string]any); l != nil {
			line := mapStr(l, "kind") + " (" + mapStr(l, "state") + ")"
			if p := mapStr(l, "place"); p != "" {
				line += ", in " + p
			}
			fmt.Fprintf(w, "%-13s %s\n", "Login:", line)
		}
	}
}

func printToolStart(c *cli.Command) func(map[string]any) {
	return func(m map[string]any) {
		w := outWriter(c)
		if u := mapStr(m, "url"); u != "" {
			fmt.Fprintf(w, "Open: %s\n", u)
		}
		if f := mapStr(m, "flow"); f != "" {
			fmt.Fprintf(w, "Flow: %s\n", f)
		}
		if done, _ := m["done"].(bool); done {
			fmt.Fprintln(w, "Done")
		}
	}
}

func runToolLogin(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "login <name>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolLogin(name), printToolStart(c))
}

func runToolLogout(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "logout <name>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolLogout(name), printTool(c))
}

func toolEnvArgs(c *cli.Command, usage string) (string, string, error) {
	args := c.Args().Slice()
	if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return "", "", errors.New("usage: trebi tool " + usage)
	}
	return strings.TrimSpace(args[0]), strings.TrimSpace(args[1]), nil
}

func runToolEnvSet(_ context.Context, c *cli.Command) error {
	name, key, err := toolEnvArgs(c, "env set <name> <key> --value-file <path>")
	if err != nil {
		return err
	}
	path := c.String("value-file")
	if path == "" {
		return errors.New("usage: trebi tool env set <name> <key> --value-file <path>")
	}
	var b []byte
	if path == "-" {
		in := io.Reader(os.Stdin)
		if c.Root().Reader != nil {
			in = c.Root().Reader
		}
		b, err = io.ReadAll(in)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	value := strings.TrimRight(string(b), "\r\n")
	return toolDo(c, request.BuildToolEnvSet(name, key, value), printTool(c))
}

func runToolEnvRemove(_ context.Context, c *cli.Command) error {
	name, key, err := toolEnvArgs(c, "env remove <name> <key>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolEnvRemove(name, key), printTool(c))
}

func runToolShow(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "show <name>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolGet(name), printTool(c))
}

func runToolAdd(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "add <name>")
	if err != nil {
		return err
	}
	ws := ""
	if w := c.String("workspace"); w != "" {
		ws = resolveWorkspaceHint(c, w)
	}
	return toolDo(c, request.BuildToolAdd(request.ToolAddBody{Name: name, From: c.String("from"), Workspace: ws}), printTool(c))
}

func runToolRemove(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "remove <name>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildToolRemove(name), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "removed %s from the tools of Trebi\n", name)
	return nil
}

func runToolPin(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "pin <name> [--keep]")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolPin(name, c.Bool("keep")), printTool(c))
}

func runToolSync(_ context.Context, c *cli.Command) error {
	ws := ""
	if w := c.String("workspace"); w != "" {
		ws = resolveWorkspaceHint(c, w)
	}
	return toolDo(c, request.BuildToolSync(ws), func(body map[string]any) {
		items, _ := body["tools"].([]any)
		tbl := newTable(outWriter(c), []string{"Name", "Step", "Version", "Error"})
		for _, it := range items {
			row, _ := it.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(row, "name"), mapStr(row, "case"), dash(mapStr(row, "version")), dash(mapStr(row, "error"))})
		}
		renderTable(tbl)
	})
}

func runToolImport(_ context.Context, c *cli.Command) error {
	b := request.ToolImportBody{From: c.StringSlice("from"), UsedSince: c.String("used-since"), Select: c.StringSlice("select"), DryRun: c.Bool("dry-run")}
	if !b.DryRun && !c.Bool("yes") {
		b.DryRun = true
		defer fmt.Fprintln(errWriter(c), "dry run: add the tools with --yes")
	}
	return toolDo(c, request.BuildToolImport(b), func(body map[string]any) {
		items, _ := body["candidates"].([]any)
		tbl := newTable(outWriter(c), []string{"Name", "Group", "Version", "Sessions"})
		for _, it := range items {
			row, _ := it.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(row, "name"), mapStr(row, "group"), dash(mapStr(row, "version")), mapStr(row, "sessions")})
		}
		renderTable(tbl)
		if added, _ := body["added"].([]any); len(added) > 0 {
			fmt.Fprintf(outWriter(c), "added %d tools\n", len(added))
		}
	})
}

func runToolUsed(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildToolsUsedPath(workspaceFlag(c), c.String("since"))
	if c.Bool("json") {
		var raw json.RawMessage
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var u toolbed.UsedTools
	if err := client.GetJSON(path, &u); err != nil {
		return err
	}
	return renderToolsUsed(outWriter(c), &u)
}

// renderToolsUsed writes one row for each tool that runs used and Trebi
// does not have, with where to add it.
func renderToolsUsed(w io.Writer, u *toolbed.UsedTools) error {
	if len(u.Tools) == 0 {
		fmt.Fprintf(w, "Trebi has each tool that runs used since %s.\n", u.Since.Format(time.RFC3339))
		return nil
	}
	tbl := newTable(w, []string{"Tool", "Runs", "Workspaces", "Source", "Add to"})
	for _, t := range u.Tools {
		names := make([]string, 0, len(t.Workspaces))
		for _, ws := range t.Workspaces {
			names = append(names, ws.Name)
		}
		add := t.Target.Kind
		if t.Target.Kind == toolbed.TargetWorkspace {
			add = t.Target.WorkspaceName
		}
		tbl.AppendRow(table.Row{t.Name, t.Runs, strings.Join(names, ", "), dash(t.Source), add})
	}
	renderTable(tbl)
	return nil
}

func runToolHooks(_ context.Context, c *cli.Command) error {
	req := request.BuildToolHooks()
	switch {
	case c.Bool("on") && c.Bool("off"):
		return errors.New("use --on or --off, not both")
	case c.Bool("on"):
		req = request.BuildToolHooksSet(true)
	case c.Bool("off"):
		req = request.BuildToolHooksSet(false)
	}
	return toolDo(c, req, func(h map[string]any) {
		w := outWriter(c)
		fmt.Fprintf(w, "Claude and Codex outside Trebi: %s\n", mapStr(h, "state"))
		hs, _ := h["harnesses"].([]any)
		for _, x := range hs {
			row, _ := x.(map[string]any)
			fmt.Fprintf(w, "  %-8s %s\n", mapStr(row, "name"), mapStr(row, "state"))
		}
		if cmd := mapStr(h, "shell_command"); cmd != "" {
			fmt.Fprintf(w, "For a plain shell, run: %s\n", cmd)
		}
	})
}

func runToolInstructions(_ context.Context, c *cli.Command) error {
	return toolDo(c, request.BuildToolInstructions(), func(st map[string]any) {
		w := outWriter(c)
		source := mapStr(st, "source")
		if source == "" {
			source = "not managed"
		}
		hash := mapStr(st, "hash")
		if hash == "" {
			hash = "no copy"
		}
		fmt.Fprintf(w, "source: %s\ncopy: %s (%s)\n", source, mapStr(st, "copy"), hash)
		notes, _ := st["notes"].([]any)
		for _, n := range notes {
			fmt.Fprintf(w, "! %v\n", n)
		}
		files, _ := st["files"].([]any)
		tbl := newTable(w, []string{"HARNESS", "PATH", "STATE", "NOTE"})
		for _, it := range files {
			row, _ := it.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(row, "harness"), mapStr(row, "path"), mapStr(row, "state"), mapStr(row, "note")})
		}
		renderTable(tbl)
	})
}

func runToolInstructionsDiff(_ context.Context, c *cli.Command) error {
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi tool instructions diff [harness]")
	}
	return toolDo(c, request.BuildToolInstructionsDiff(c.Args().First()), func(body map[string]any) {
		w := outWriter(c)
		items, _ := body["items"].([]any)
		if len(items) == 0 {
			fmt.Fprintln(w, "no file differs")
			return
		}
		for _, it := range items {
			d, _ := it.(map[string]any)
			before, _ := base64.StdEncoding.DecodeString(mapStr(d, "before"))
			after, _ := base64.StdEncoding.DecodeString(mapStr(d, "after"))
			text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
				A: difflib.SplitLines(string(before)), FromFile: "the one copy",
				B: difflib.SplitLines(string(after)), ToFile: mapStr(d, "path"), Context: 3,
			})
			fmt.Fprint(w, text)
		}
		fmt.Fprintln(w, "Run: trebi tool instructions import <harness> to make that text the one copy")
	})
}

func runToolInstructionsSet(_ context.Context, c *cli.Command) error {
	b := request.ToolInstructionsSetBody{From: c.Args().First(), Harnesses: c.StringSlice("harness"),
		Off: c.Bool("off"), DryRun: c.Bool("dry-run")}
	if c.Args().Len() > 1 || b.Off && (b.From != "" || len(b.Harnesses) > 0) || !b.Off && b.From == "" {
		return errors.New("usage: trebi tool instructions set <source> [--harness h]... [--dry-run], or trebi tool instructions set --off")
	}
	return toolDo(c, request.BuildToolInstructionsSet(b), instructionReport(c, b.DryRun))
}

func runToolInstructionsImport(_ context.Context, c *cli.Command) error {
	name, err := toolArg(c, "instructions import <harness>")
	if err != nil {
		return err
	}
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi tool instructions import <harness> [--dry-run] [--yes]")
	}
	return toolApply(c, "", func(confirm, dry bool) request.HTTPRequest {
		return request.BuildToolInstructionsImport(name, confirm, dry)
	}, instructionReport(c, true), instructionReport(c, false))
}

// runToolInstructionsScan scans a folder, or the current folder. Only --fix
// writes, so only --fix asks.
func runToolInstructionsScan(_ context.Context, c *cli.Command) error {
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi tool instructions scan [root] [--fix] [--dry-run] [--yes]")
	}
	root, err := filepath.Abs(c.Args().First())
	if err != nil {
		return err
	}
	fix := c.Bool("fix")
	if !fix {
		return toolDo(c, request.BuildToolInstructionsScan(root, false, false, false), instructionScan(c, false))
	}
	return toolApply(c, "--fix", func(confirm, dry bool) request.HTTPRequest {
		return request.BuildToolInstructionsScan(root, fix, confirm, dry)
	}, instructionScan(c, true), instructionScan(c, false))
}

// toolApply sends a write that needs a yes from the user. --yes sends
// confirm. --dry-run shows the plan and writes nothing. With neither, the
// daemon answers the plan with confirm_required when the write changes a
// file: the command shows the plan, asks once on a terminal, and sends the
// write when the person agrees. With no terminal, it names the command with
// --yes and exits with code 2. flags are the flags that the named command
// repeats.
func toolApply(c *cli.Command, flags string, send func(confirm, dry bool) request.HTTPRequest, showPlan, showDone func(map[string]any)) error {
	switch {
	case c.Bool("dry-run"):
		return toolDo(c, send(false, true), showPlan)
	case c.Bool("yes"):
		return toolDo(c, send(true, false), showDone)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var done map[string]any
	if err = client.DoHTTP(send(false, false), &done); err != nil {
		plan, ok := confirmPlan(err)
		if !ok {
			return err
		}
		showPlan(plan)
		yes, err := askApply(c, flags)
		if err != nil {
			return err
		}
		if !yes {
			return errors.New("cancelled")
		}
		return toolDo(c, send(true, false), showDone)
	}
	showDone(done)
	return nil
}

// askApply asks once on a terminal and reads the answer. With no terminal,
// it names the command with --yes and gives exit code 2.
func askApply(c *cli.Command, flags string) (bool, error) {
	in := c.Root().Reader
	if in == nil {
		in = os.Stdin
	}
	if f, ok := in.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
		args := c.Args().Slice()
		for i, a := range args {
			args[i] = shellWord(a)
		}
		line := append([]string{c.FullName()}, args...)
		if flags != "" {
			line = append(line, flags)
		}
		fmt.Fprintf(errWriter(c), "No terminal. Run again with --yes: %s --yes\n", strings.Join(line, " "))
		return false, cli.Exit("", 2)
	}
	fmt.Fprint(errWriter(c), "Apply? [y/N] ")
	line, _ := bufio.NewReader(in).ReadString('\n') // EOF reads as no
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// confirmPlan reads the plan of a reply that needs confirm.
func confirmPlan(err error) (map[string]any, bool) {
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusBadRequest {
		return nil, false
	}
	var env struct {
		Error struct {
			Details struct {
				ConfirmRequired bool           `json:"confirm_required"`
				Plan            map[string]any `json:"plan"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &env) != nil || !env.Error.Details.ConfirmRequired {
		return nil, false
	}
	return env.Error.Details.Plan, true
}

// instructionReport prints the report of an import or of a set. A dry run
// says what the write would do.
func instructionReport(c *cli.Command, dry bool) func(map[string]any) {
	return func(rep map[string]any) {
		var lines []string
		if from := mapStr(rep, "from"); from != "" {
			verb := "adopted"
			if dry {
				verb = "would adopt"
			}
			lines = append(lines, fmt.Sprintf("instructions: %s %s as the one copy", verb, from))
		}
		if cfg, _ := rep["config"].(map[string]any); cfg["changed"] == true {
			verb := "changes"
			if dry {
				verb = "would change"
			}
			lines = append(lines, fmt.Sprintf("config: %s %s", mapStr(cfg, "file"), verb))
		}
		if backup := mapStr(rep, "backup"); backup != "" && !dry {
			lines = append(lines, "backup: "+backup)
		}
		changes, _ := rep["sync"].([]any)
		for _, it := range changes {
			ch, _ := it.(map[string]any)
			lines = append(lines, instructionLines(ch)...)
		}
		switch {
		case dry:
			lines = append(lines, "dry run: nothing written")
		case len(lines) == 0:
			lines = append(lines, "instructions: no change")
		}
		for _, l := range lines {
			fmt.Fprintln(outWriter(c), l)
		}
	}
}

// instructionLines is one change of a harness file. A file that stays and a
// failed change are warnings.
func instructionLines(ch map[string]any) []string {
	harness, action, path := mapStr(ch, "harness"), mapStr(ch, "action"), mapStr(ch, "path")
	switch action {
	case "", "keep":
		return nil
	case "leave":
		return []string{"! " + harness + ": " + path + " has other text than the one copy; it stays"}
	case "release":
		return []string{harness + ": " + path + " becomes a plain file again"}
	}
	if errText := mapStr(ch, "error"); errText != "" {
		return []string{"! " + harness + ": " + action + " " + path + ": " + errText}
	}
	return []string{harness + ": " + action + " " + path}
}

// instructionScan prints the files of a scan. A dry run says what a fix
// would do.
func instructionScan(c *cli.Command, dry bool) func(map[string]any) {
	return func(scan map[string]any) {
		w := outWriter(c)
		fmt.Fprintf(w, "root: %s\n", mapStr(scan, "root"))
		files, _ := scan["files"].([]any)
		tbl := newTable(w, []string{"PATH", "NAME", "STATE", "EXTRA"})
		for _, it := range files {
			row, _ := it.(map[string]any)
			extra := ""
			if n, ok := row["extra"].(float64); ok && n > 0 {
				extra = strconv.Itoa(int(n)) + " not in AGENTS.md"
			}
			tbl.AppendRow(table.Row{mapStr(row, "path"), mapStr(row, "name"), mapStr(row, "state"), dash(extra)})
		}
		renderTable(tbl)
		if len(files) == 0 {
			fmt.Fprintln(w, "no CLAUDE.md or GEMINI.md below the root")
		}
		fixed, _ := scan["fixed"].([]any)
		for _, it := range fixed {
			f, _ := it.(map[string]any)
			verb, backup := "fixed", mapStr(f, "backup")
			if dry {
				verb, backup = "would fix", ""
			}
			if backup != "" {
				backup = " (backup " + backup + ")"
			}
			fmt.Fprintf(w, "%s: %s%s\n", verb, mapStr(f, "path"), backup)
		}
		switch {
		case dry && len(fixed) > 0:
			fmt.Fprintln(w, "dry run: nothing written")
		case !dry && len(fixed) == 0 && scanDiffers(files):
			fmt.Fprintln(w, "Run: trebi tool instructions scan <root> --fix")
		}
	}
}

// scanDiffers reports whether one file of a scan has other text.
func scanDiffers(files []any) bool {
	for _, it := range files {
		if row, _ := it.(map[string]any); mapStr(row, "state") == "differs" {
			return true
		}
	}
	return false
}

// shellWord quotes one word that a shell would read as more than one word.
func shellWord(s string) string {
	if strings.ContainsAny(s, " \t\"'") {
		return strconv.Quote(s)
	}
	return s
}

func printNeeds(c *cli.Command) func(map[string]any) {
	return func(body map[string]any) {
		w := outWriter(c)
		for _, k := range []string{"needs", "repository_needs"} {
			items, _ := body[k].([]any)
			for _, it := range items {
				suffix := ""
				if k == "repository_needs" {
					suffix = " (repository)"
				}
				fmt.Fprintf(w, "%v%s\n", it, suffix)
			}
		}
	}
}

func runToolNeedList(_ context.Context, c *cli.Command) error {
	ws := workspaceFlag(c)
	if ws == "" {
		return errors.New("usage: trebi tool need list -w <workspace>")
	}
	return toolDo(c, request.BuildWorkspaceTools(ws), printNeeds(c))
}

func runToolNeedEdit(build func(ws, name string) request.HTTPRequest) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		name, err := toolArg(c, "need add|remove <name> -w <workspace>")
		if err != nil {
			return err
		}
		ws := workspaceFlag(c)
		if ws == "" {
			return errors.New("usage: trebi tool need add|remove <name> -w <workspace>")
		}
		return toolDo(c, build(ws, name), printNeeds(c))
	}
}

func runToolAsk(verb string) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		id, err := toolArg(c, "ask "+verb+" <id>")
		if err != nil {
			return err
		}
		return toolDo(c, request.BuildToolAsk(id, verb), func(a map[string]any) {
			fmt.Fprintf(outWriter(c), "%s: %s %s\n", mapStr(a, "tool"), mapStr(a, "status"), mapStr(a, "case"))
		})
	}
}
