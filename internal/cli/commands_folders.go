package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

func workspaceFoldersCommand() *cli.Command {
	wsFlag := func() cli.Flag {
		return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id or name"}
	}
	return &cli.Command{
		Name:  "folders",
		Usage: "link folders on this machine to workspaces",
		Commands: []*cli.Command{
			{
				Name:  "ls",
				Usage: "list linked folders",
				Flags: []cli.Flag{
					wsFlag(),
					&cli.BoolFlag{Name: "all", Usage: "list the links of all workspaces"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runFoldersList,
			},
			{
				Name:      "add",
				Usage:     "link a folder to a workspace",
				ArgsUsage: "[path]",
				Flags: []cli.Flag{
					wsFlag(),
					&cli.StringFlag{Name: "agent", Required: true, Usage: "main agent of the link (name or id)"},
					&cli.StringFlag{Name: "context", Usage: "context level: none, pointer, matches, or full"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runFoldersAdd,
			},
			{
				Name:      "set",
				Usage:     "change the main agent or context of a link",
				ArgsUsage: "[path]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "agent", Usage: "new main agent (name or id)"},
					&cli.StringFlag{Name: "context", Usage: "context level: none, pointer, matches, or full"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runFoldersSet,
			},
			{
				Name:      "remove",
				Usage:     "remove the link of a folder (the folder and notes stay)",
				ArgsUsage: "[path]",
				Action:    runFoldersRemove,
			},
		},
	}
}

func runFoldersList(_ context.Context, c *cli.Command) error {
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("local daemon: %w (is trebid running?)", err)
	}
	ws := ""
	if !c.Bool("all") {
		ws = workspaceArg(c)
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildFolderList(ws, ""), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	items, _ := body["items"].([]any)
	tbl := newTable(outWriter(c), []string{"FOLDER", "AGENT", "CONTEXT"})
	for _, raw := range items {
		row, _ := raw.(map[string]any)
		tbl.AppendRow(table.Row{
			folders.DisplayPath(mapStr(row, "path")),
			dash(mapStr(row, "agent")),
			mapStr(row, "context"),
		})
	}
	renderTable(tbl)
	return nil
}

func runFoldersAdd(_ context.Context, c *cli.Command) error {
	ws := workspaceArg(c)
	if ws == "" {
		return errors.New("workspace required: pass -w <ws> or --workspace <ws>")
	}
	path := c.Args().Get(0)
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		path = wd
	}
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("local daemon: %w (is trebid running?)", err)
	}
	var link map[string]any
	if err := client.DoHTTP(request.BuildFolderAdd(ws, request.FolderSpec{
		Path: path, Agent: c.String("agent"), Context: c.String("context"),
	}), &link); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, link)
	}
	printLinkedFolder(c, link)
	return nil
}

func runFoldersSet(_ context.Context, c *cli.Command) error {
	agent := setStr(c, "agent")
	contextLevel := setStr(c, "context")
	if agent == nil && contextLevel == nil {
		return errors.New("give --agent or --context")
	}
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("local daemon: %w (is trebid running?)", err)
	}
	item, err := findOwnFolderLink(c, client, c.Args().Get(0))
	if err != nil {
		return err
	}
	var link map[string]any
	if err := client.DoHTTP(request.BuildFolderSet(
		mapStr(item, "workspace_id"), mapStr(item, "id"), agent, contextLevel,
	), &link); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, link)
	}
	printLinkedFolder(c, link)
	return nil
}

func runFoldersRemove(_ context.Context, c *cli.Command) error {
	client, err := localClientFor(c)
	if err != nil {
		return fmt.Errorf("local daemon: %w (is trebid running?)", err)
	}
	item, err := findOwnFolderLink(c, client, c.Args().Get(0))
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildFolderRemove(
		mapStr(item, "workspace_id"), mapStr(item, "id"),
	), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Removed the link of %s. %s keeps its notes.\n",
		folders.DisplayPath(mapStr(item, "path")), mapStr(item, "workspace"))
	return nil
}

func printLinkedFolder(c *cli.Command, link map[string]any) {
	w := outWriter(c)
	fmt.Fprintf(w, "✓ Linked %s to %s (main agent %s).\n",
		folders.DisplayPath(mapStr(link, "path")), mapStr(link, "workspace"), dash(mapStr(link, "agent")))
	fmt.Fprintf(w, "New sessions get: %s.\n", mapStr(link, "context"))
}

// findOwnFolderLink finds the link whose path is exactly the folder. When
// only a parent link covers it, the error names the parent link folder.
func findOwnFolderLink(c *cli.Command, client *APIClient, arg string) (map[string]any, error) {
	path, err := folderLookupPath(arg)
	if err != nil {
		return nil, err
	}
	var own struct {
		Items []map[string]any `json:"items"`
	}
	if err := client.DoHTTP(request.BuildFolderList("", path), &own); err != nil {
		return nil, err
	}
	if len(own.Items) > 0 {
		return own.Items[0], nil
	}
	var all struct {
		Items []map[string]any `json:"items"`
	}
	if err := client.DoHTTP(request.BuildFolderList("", ""), &all); err != nil {
		return nil, err
	}
	bestPath := ""
	for _, item := range all.Items {
		p := mapStr(item, "path")
		if p != "" && p != path && strings.HasPrefix(path, p+string(filepath.Separator)) && len(p) > len(bestPath) {
			bestPath = p
		}
	}
	if bestPath != "" {
		return nil, fmt.Errorf("This folder has no own link. It uses the link of %s. Run the command there, or add a link here.",
			folders.DisplayPath(bestPath))
	}
	return nil, errors.New("This folder has no link. Add one with trebi workspace folders add -w <ws> --agent <agent>.")
}

func folderLookupPath(arg string) (string, error) {
	raw := strings.TrimSpace(arg)
	if raw == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		raw = wd
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if raw == "~" {
			raw = home
		} else if strings.HasPrefix(raw, "~/") {
			raw = filepath.Join(home, raw[2:])
		}
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}
