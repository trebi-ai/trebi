package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

func conversationCommand() *cli.Command {
	return &cli.Command{
		Name:  "conversation",
		Usage: "list and inspect conversations",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "list conversations",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "channel", Usage: "origin or connector filter"},
					&cli.StringFlag{Name: "cursor", Usage: "pagination cursor (conversation id)"},
					&cli.StringFlag{Name: "q", Usage: "text in the title or in a message"},
					&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 50, Usage: "max rows"},
					&cli.BoolFlag{Name: "archived", Usage: "list the archived conversations instead"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runConversationList,
			},
			{
				Name:      "show",
				Usage:     "show a conversation",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:    runConversationShow,
			},
			{
				Name:      "activity",
				Usage:     "show the live work of a conversation: the actions of the agent",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					id := c.Args().Get(0)
					if id == "" {
						return fmt.Errorf("usage: trebi conversation activity <id>")
					}
					return showJSON(c, request.BuildConversationActivity(id))
				},
			},
			{
				Name:      "messages",
				Usage:     "list messages in a conversation",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "cursor", Usage: "pagination cursor (message id)"},
					&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 50, Usage: "max rows"},
					&cli.BoolFlag{Name: "latest", Usage: "the newest rows, not the oldest"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runConversationMessages,
			},
			{
				Name:      "media",
				Usage:     "get a voice message, photo, video, or file of a channel message",
				ArgsUsage: "<id> <message> <media>",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "out", Usage: "the file to write; without it, the bytes go to the output"}},
				Action:    runConversationMedia,
			},
			{
				Name:    "create",
				Aliases: []string{"new"},
				Usage:   "create a conversation and point the cli channel at it",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Usage: "optional title"},
					&cli.StringFlag{Name: "agent", Usage: "target an agent (short id)"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runConversationNew,
			},
			{
				Name:      "switch",
				Usage:     "point the cli channel at a conversation",
				ArgsUsage: "<id>",
				Action:    runConversationSwitch,
			},
			{
				Name:      "patch",
				Usage:     "update conversation title or summary",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Usage: "new title"},
					&cli.StringFlag{Name: "summary", Usage: "new summary"},
					&cli.Int64Flag{Name: "revision", Usage: "expected revision"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runConversationPatch,
			},
			markCommand("pin", "pin a conversation for you", request.ConversationPatch{Pinned: new(true)}),
			markCommand("unpin", "remove the pin", request.ConversationPatch{Pinned: new(false)}),
			markCommand("archive", "hide a conversation from your list", request.ConversationPatch{Archived: new(true)}),
			markCommand("unarchive", "bring a conversation back to your list", request.ConversationPatch{Archived: new(false)}),
			markCommand("read", "mark a conversation as read for you", request.ConversationPatch{Unread: new(false)}),
			markCommand("unread", "mark a conversation as unread for you", request.ConversationPatch{Unread: new(true)}),
			{
				Name:      "share",
				Usage:     "share a conversation with people of its workspace",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "person", Usage: "name of a person to add; repeat for more"},
					&cli.StringSliceFlag{Name: "remove", Usage: "name of a person to remove; repeat for more"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					p := request.ConversationPatch{Add: c.StringSlice("person"), Remove: c.StringSlice("remove")}
					if len(p.Add)+len(p.Remove) == 0 {
						return fmt.Errorf("usage: trebi conversation share <id> --person <name>")
					}
					return patchConversation(c, p)
				},
			},
			{
				Name:      "outbox",
				Usage:     "list the channel replies of a conversation",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:    runConversationOutbox,
				Commands: []*cli.Command{
					{
						Name:      "retry",
						Usage:     "retry one failed channel reply",
						ArgsUsage: "<id> <row>",
						Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
						Action:    runConversationOutboxRetry,
					},
				},
			},
			{
				Name:      "view",
				Usage:     "show what the person has open in the app",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					id := c.Args().Get(0)
					if id == "" {
						return fmt.Errorf("usage: trebi conversation view <id>")
					}
					return showJSON(c, request.BuildConversationView(id))
				},
			},
			{
				Name:      "react",
				Usage:     "react to one message with an emoji; --remove takes your reaction away",
				ArgsUsage: "<id> <message> [<emoji>]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "remove", Usage: "remove your reaction"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					id, message, emoji := c.Args().Get(0), c.Args().Get(1), c.Args().Get(2)
					if id == "" || message == "" || (emoji == "") != c.Bool("remove") {
						return fmt.Errorf("usage: trebi conversation react <id> <message> <emoji> | <id> <message> --remove")
					}
					if c.Bool("remove") {
						return showJSON(c, request.BuildConversationUnreact(id, message))
					}
					return showJSON(c, request.BuildConversationReact(id, message, emoji))
				},
			},
			{
				Name:      "act",
				Usage:     "run one action on the open view of the person",
				ArgsUsage: "<id> <name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "input", Usage: "the input as one JSON object"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					id, name := c.Args().Get(0), c.Args().Get(1)
					if id == "" || name == "" {
						return fmt.Errorf("usage: trebi conversation act <id> <name> [--input <json>]")
					}
					var input map[string]any
					if raw := c.String("input"); raw != "" {
						if err := json.Unmarshal([]byte(raw), &input); err != nil {
							return fmt.Errorf("--input is not a JSON object: %w", err)
						}
					}
					return showJSON(c, request.BuildConversationAct(id, name, input))
				},
			},
			{
				Name:      "delete",
				Usage:     "delete a conversation with its messages (closes the assistant session)",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{forceFlag("required; deletes the conversation with its messages and events")},
				Action:    runConversationDelete,
			},
		},
	}
}

func runConversationMedia(ctx context.Context, c *cli.Command) error {
	a := c.Args()
	if a.Len() != 3 {
		return fmt.Errorf("usage: trebi conversation media <id> <message> <media> [--out <file>]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	resp, err := client.openStream(ctx, request.BuildConversationMediaPath(a.Get(0), a.Get(1), a.Get(2)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return saveDownload(c, resp.Body)
}

func runConversationList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws, _ := resolveWorkspaceID(c, client)
	path := request.BuildConversationsListPath(ws, c.String("channel"),
		c.String("agent"), c.String("cursor"), c.String("q"), c.Int("limit"), c.Bool("archived"))
	var body struct {
		Conversations []map[string]any `json:"conversations"`
		NextCursor    string           `json:"next_cursor"`
	}
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"ID", "Workspace", "Key", "Title", "Updated"})
	for _, conv := range body.Conversations {
		tbl.AppendRow(table.Row{
			mapStr(conv, "id"), mapStr(conv, "workspace"),
			dash(mapStr(conv, "key")), dash(mapStr(conv, "title")),
			dash(mapStr(conv, "updated_at")),
		})
	}
	renderTable(tbl)
	return nil
}

func runConversationShow(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation show <id>")
	}
	return showJSON(c, request.BuildConversationGet(id))
}

// showJSON sends one request and prints the reply.
func showJSON(c *cli.Command, req request.HTTPRequest) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(req, &body); err != nil {
		return err
	}
	return encodeJSON(c, body)
}

func runConversationMessages(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation messages <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildConversationMessagesPath(id, c.String("cursor"), c.Int("limit"), c.Bool("latest"))
	var body struct {
		Messages   []map[string]any `json:"messages"`
		NextCursor string           `json:"next_cursor"`
	}
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"ID", "Role", "Channel", "Text"})
	for _, m := range body.Messages {
		tbl.AppendRow(table.Row{
			mapStr(m, "id"), mapStr(m, "role"),
			dash(mapStr(m, "connector")), truncateDisplay(mapStr(m, "text"), 60),
		})
	}
	renderTable(tbl)
	return nil
}

func runConversationOutbox(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation outbox <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildConversationOutboxPath(id)
	var body struct {
		Outbox []map[string]any `json:"outbox"`
	}
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"ID", "Status", "Attempts", "To", "Error"})
	for _, row := range body.Outbox {
		tbl.AppendRow(table.Row{
			mapStr(row, "id"), mapStr(row, "status"), mapStr(row, "attempts"),
			outboxTo(row), dash(mapStr(row, "error")),
		})
	}
	renderTable(tbl)
	return nil
}

func runConversationOutboxRetry(_ context.Context, c *cli.Command) error {
	id, row := c.Args().Get(0), c.Args().Get(1)
	if id == "" || row == "" {
		return fmt.Errorf("usage: trebi conversation outbox retry <id> <row>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildConversationOutboxRetry(id, row), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "outbox %s %s\n", mapStr(out, "id"), mapStr(out, "status"))
	return nil
}

func runConversationNew(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	wsID, err := resolveWorkspaceID(c, client)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildConversationCreate(wsID, c.String("title"), "cli", "cli", wsID,
		c.String("agent"), "", ""), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "conversation %s\n", mapStr(out, "id"))
	return nil
}

func runConversationSwitch(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation switch <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	wsID, err := resolveWorkspaceID(c, client)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildPointerPut("cli", wsID, "", id), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "switched cli → %s\n", id)
	return nil
}

func markCommand(name, usage string, p request.ConversationPatch) *cli.Command {
	return &cli.Command{
		Name:      name,
		Usage:     usage,
		ArgsUsage: "<id>",
		Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
		Action:    func(_ context.Context, c *cli.Command) error { return patchConversation(c, p) },
	}
}

func runConversationPatch(_ context.Context, c *cli.Command) error {
	return patchConversation(c, request.ConversationPatch{
		Title: setStr(c, "title"), Summary: setStr(c, "summary"), Revision: c.Int64("revision"),
	})
}

func patchConversation(c *cli.Command, p request.ConversationPatch) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation %s <id>", c.Name)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildConversationPatch(id, p), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "conversation %s\n", mapStr(out, "id"))
	return nil
}

func runConversationDelete(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return fmt.Errorf("usage: trebi conversation delete <id>")
	}
	if _, err := confirmed(c, "deletes conversation "+id+" with its messages"); err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildConversationDelete(id, true), nil)
}
