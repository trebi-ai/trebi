package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runitems"
)

func toolItemsCommand() *cli.Command {
	jsonFlag := &cli.BoolFlag{Name: "json", Usage: "emit JSON"}
	harnessFlag := &cli.StringFlag{Name: "harness", Usage: "only for the runs of this harness"}
	return &cli.Command{
		Name:  "items",
		Usage: "the skills, MCP servers, and instructions that runs get; <item> is an id or a name",
		Commands: []*cli.Command{
			{Name: "list", Aliases: []string{"ls"}, Usage: "list the items", Action: runToolItems,
				Flags: []cli.Flag{jsonFlag, &cli.BoolFlag{Name: "refresh", Usage: "read each file again"}}},
			{Name: "show", Usage: "show one item with its text", ArgsUsage: "<item>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemShow},
			{Name: "on", Usage: "give items to runs", ArgsUsage: "<item>...", Flags: []cli.Flag{jsonFlag, harnessFlag}, Action: runToolItemsSet(true)},
			{Name: "off", Usage: "keep items out of runs", ArgsUsage: "<item>...", Flags: []cli.Flag{jsonFlag, harnessFlag}, Action: runToolItemsSet(false)},
			{Name: "add", Usage: "add an item that only runs use; the source is a folder or link, an address or command, or the text (`-` for stdin)",
				ArgsUsage: "skill|mcp|instruction <name> <source>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemAdd},
			{Name: "edit", Usage: "change the text of an instruction that Trebi keeps (`-` for stdin)", ArgsUsage: "<item> <text>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemEdit},
			{Name: "remove", Aliases: []string{"rm"}, Usage: "remove an item that was added", ArgsUsage: "<item>", Action: runToolItemRemove},
			{Name: "copy", Usage: "copy an instruction for runs and turn the original off", ArgsUsage: "<item> [name]", Flags: []cli.Flag{jsonFlag}, Action: runToolItemCopy},
			{Name: "login", Usage: "start the login of a server", ArgsUsage: "<item>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemLogin},
			{Name: "logout", Usage: "end the login of a server", ArgsUsage: "<item>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemLogout},
			{Name: "preview", Usage: "show what a run of one harness gets", ArgsUsage: "<harness>", Flags: []cli.Flag{jsonFlag}, Action: runToolItemsPreview},
			{Name: "seen", Usage: "mark the new items as seen", Action: runToolItemsSeen,
				Flags: []cli.Flag{&cli.BoolFlag{Name: "reviewed", Usage: "also end the first review"}}},
		},
	}
}

// toolMCPStartCommand becomes the program of a server in a harness file. The
// spec of a run names only the file, because the file can hold a key.
func toolMCPStartCommand() *cli.Command {
	return &cli.Command{
		Name: "mcp-start", Hidden: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "name", Required: true}, &cli.StringFlag{Name: "harness", Required: true}, &cli.StringFlag{Name: "file", Required: true},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			cmd, err := runitems.Program(c.String("harness"), c.String("file"), c.String("name"))
			if err != nil {
				return err
			}
			if cmd.Err != nil {
				return fmt.Errorf("the program of %s is not on this machine", c.String("name"))
			}
			if runtime.GOOS != "windows" {
				return syscall.Exec(cmd.Path, cmd.Args, cmd.Environ()) //nolint:gosec // the user keeps this command in the harness file
			}
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			err = cmd.Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return cli.Exit("", exit.ExitCode())
			}
			return err
		},
	}
}

// toolItemIDs finds the id of each item. A name that two kinds have needs
// the id.
func toolItemIDs(c *cli.Command, usage string, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("usage: trebi tool items " + usage)
	}
	client, err := clientFor(c)
	if err != nil {
		return nil, err
	}
	var l runitems.List
	if err := client.DoHTTP(request.BuildToolItems(false), &l); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		var ids []string
		for _, it := range l.Items {
			if it.ID == name {
				ids = []string{it.ID}
				break
			}
			if strings.EqualFold(it.Name, name) {
				ids = append(ids, it.ID)
			}
		}
		switch len(ids) {
		case 0:
			return nil, fmt.Errorf("no item %q", name)
		case 1:
			out = append(out, ids[0])
		default:
			return nil, fmt.Errorf("%q names more than one item: use the id (%s)", name, strings.Join(ids, ", "))
		}
	}
	return out, nil
}

func toolItemID(c *cli.Command, usage string) (string, error) {
	var first []string
	if n := c.Args().First(); n != "" {
		first = []string{n}
	}
	ids, err := toolItemIDs(c, usage, first)
	if err != nil {
		return "", err
	}
	return ids[0], nil
}

func toolItemText(c *cli.Command, v string) (string, error) {
	if v != "-" {
		return v, nil
	}
	in := io.Reader(os.Stdin)
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	b, err := io.ReadAll(in)
	return string(b), err
}

func printToolItems(c *cli.Command) func(map[string]any) {
	return func(body map[string]any) {
		items, _ := body["items"].([]any)
		tbl := newTable(outWriter(c), []string{"ID", "Kind", "Name", "Runs on", "Origin", "Source"})
		for _, it := range items {
			row, _ := it.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(row, "id"), mapStr(row, "kind"), mapStr(row, "name"), mapStr(row, "runs_on"), mapStr(row, "origin"), dash(mapStr(row, "source"))})
		}
		renderTable(tbl)
		errs, _ := body["errors"].([]any)
		for _, it := range errs {
			row, _ := it.(map[string]any)
			fmt.Fprintf(errWriter(c), "%s: %s\n", mapStr(row, "path"), mapStr(row, "message"))
		}
	}
}

func printToolItem(c *cli.Command) func(map[string]any) {
	return func(it map[string]any) {
		w := outWriter(c)
		for _, f := range []struct{ label, key string }{
			{"ID", "id"}, {"Name", "name"}, {"Kind", "kind"}, {"About", "description"}, {"Runs on", "runs_on"}, {"Origin", "origin"}, {"Source", "source"}, {"Path", "path"},
		} {
			if v := mapStr(it, f.key); v != "" {
				fmt.Fprintf(w, "%-9s %s\n", f.label+":", v)
			}
		}
		if m, _ := it["mcp"].(map[string]any); m != nil {
			fmt.Fprintf(w, "%-9s %s\n%-9s %s\n", "Address:", mapStr(m, "address"), "Login:", mapStr(m, "login"))
		}
		if text := mapStr(it, "text"); text != "" {
			fmt.Fprintf(w, "\n%s\n", text)
		}
	}
}

func runToolItems(_ context.Context, c *cli.Command) error {
	return toolDo(c, request.BuildToolItems(c.Bool("refresh")), printToolItems(c))
}

func runToolItemShow(_ context.Context, c *cli.Command) error {
	id, err := toolItemID(c, "show <item>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItem(id), printToolItem(c))
}

func runToolItemsSet(on bool) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		ids, err := toolItemIDs(c, "on|off <item>... [--harness h]", c.Args().Slice())
		if err != nil {
			return err
		}
		changes := make([]runitems.Change, 0, len(ids))
		for _, id := range ids {
			changes = append(changes, runitems.Change{ID: id, On: &on, Harness: c.String("harness")})
		}
		return toolDo(c, request.BuildToolItemsSet(changes), printToolItems(c))
	}
}

func runToolItemAdd(_ context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) != 3 {
		return errors.New("usage: trebi tool items add skill|mcp|instruction <name> <source>")
	}
	source, err := toolItemText(c, args[2])
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemAdd(args[0], args[1], source), printToolItem(c))
}

func runToolItemEdit(_ context.Context, c *cli.Command) error {
	const usage = "edit <item> <text>"
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi tool items " + usage)
	}
	id, err := toolItemID(c, usage)
	if err != nil {
		return err
	}
	text, err := toolItemText(c, c.Args().Get(1))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var now runitems.Detail
	if err := client.DoHTTP(request.BuildToolItem(id), &now); err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemEdit(id, text, now.Hash), printToolItem(c))
}

func runToolItemRemove(_ context.Context, c *cli.Command) error {
	id, err := toolItemID(c, "remove <item>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildToolItemRemove(id, false), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "removed %s\n", c.Args().First())
	return nil
}

func runToolItemCopy(_ context.Context, c *cli.Command) error {
	id, err := toolItemID(c, "copy <item> [name]")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemCopy(id, c.Args().Get(1)), func(body map[string]any) {
		cp, _ := body["copy"].(map[string]any)
		printToolItem(c)(cp)
	})
}

func runToolItemLogin(_ context.Context, c *cli.Command) error {
	id, err := toolItemID(c, "login <item>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemLogin(id), printToolStart(c))
}

func runToolItemLogout(_ context.Context, c *cli.Command) error {
	id, err := toolItemID(c, "logout <item>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemLogout(id), printToolItem(c))
}

func runToolItemsPreview(_ context.Context, c *cli.Command) error {
	h, err := toolArg(c, "items preview <harness>")
	if err != nil {
		return err
	}
	return toolDo(c, request.BuildToolItemsPreview(h), func(body map[string]any) {
		w := outWriter(c)
		for _, f := range []struct{ label, key string }{{"Skills", "skills"}, {"MCP", "mcp"}} {
			list, _ := body[f.key].([]any)
			names := make([]string, 0, len(list))
			for _, n := range list {
				names = append(names, fmt.Sprint(n))
			}
			fmt.Fprintf(w, "%-9s %s\n", f.label+":", dash(strings.Join(names, ", ")))
		}
		left, _ := body["left_out"].([]any)
		for _, it := range left {
			row, _ := it.(map[string]any)
			fmt.Fprintf(w, "%-9s %s (%s)\n", "Left out:", mapStr(row, "name"), mapStr(row, "reason"))
		}
		fmt.Fprintf(w, "\n%s\n", mapStr(body, "text"))
	})
}

func runToolItemsSeen(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildToolItemsSeen(c.Bool("reviewed")), nil)
}
