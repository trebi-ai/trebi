package cli

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/request"
)

// channelCommand sends and reads messages through a channel connection. Trebi
// checks the recipients of a send against the contacts of the sender.
func channelCommand() *cli.Command {
	via := func() cli.Flag {
		return &cli.StringFlag{Name: "via", Required: true, Usage: "connection slug or id"}
	}
	limit := func() cli.Flag {
		return &cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Usage: "max rows"}
	}
	asJSON := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "emit JSON"} }
	workspace := func() cli.Flag {
		return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Sources: cli.EnvVars("TREBI_WORKSPACE"), Usage: "workspace id or name"}
	}
	return &cli.Command{
		Name:  "channel",
		Usage: "send and read messages through a channel connection",
		Commands: []*cli.Command{
			{
				Name:  "send",
				Usage: "send one message to a room or a person (Trebi checks the recipient)",
				Flags: []cli.Flag{
					via(), workspace(),
					&cli.StringFlag{Name: "to", Usage: "room id"},
					&cli.StringFlag{Name: "person", Usage: "person id; Trebi opens the room"},
					&cli.StringFlag{Name: "thread", Usage: "thread id; for a new thread, the id of a message in the room itself"},
					&cli.StringFlag{Name: "text", Usage: "message text"},
					&cli.StringFlag{Name: "text-file", Usage: "read the message text from a local file"},
					&cli.StringSliceFlag{Name: "attach", Usage: "attach a local file (repeatable)"},
					&cli.StringFlag{Name: "format", Usage: "text format, for example markdown"},
					&cli.StringFlag{Name: "key", Usage: "key that makes a repeated send of this run one message"},
					asJSON(),
				},
				Action: runChannelSend,
			},
			{
				Name:   "rooms",
				Usage:  "list the rooms of a connection",
				Flags:  []cli.Flag{via(), &cli.StringFlag{Name: "query", Usage: "match on the room name"}, &cli.StringFlag{Name: "kind", Usage: "keep rooms of this kind"}, &cli.StringFlag{Name: "cursor", Usage: "next_cursor of the previous page"}, limit(), asJSON()},
				Action: runChannelRooms,
			},
			{
				Name:   "threads",
				Usage:  "list the threads of a room",
				Flags:  []cli.Flag{via(), &cli.StringFlag{Name: "room", Required: true, Usage: "room id"}, &cli.StringFlag{Name: "cursor", Usage: "next_cursor of the previous page"}, limit(), asJSON()},
				Action: runChannelThreads,
			},
			{
				Name:  "history",
				Usage: "read the messages of a room, newest first",
				Flags: []cli.Flag{
					via(),
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id"},
					&cli.StringFlag{Name: "thread", Usage: "read one thread of the room"},
					&cli.StringFlag{Name: "before", Usage: "next_cursor of the previous page"},
					limit(), asJSON(),
				},
				Action: runChannelHistory,
			},
			{
				Name:      "react",
				Usage:     "add a reaction to a message",
				ArgsUsage: "<emoji>",
				Flags: []cli.Flag{
					via(), workspace(),
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id; in Discord, a thread id for a message in a thread"},
					&cli.StringFlag{Name: "message", Required: true, Usage: "message id"},
					asJSON(),
				},
				Action: func(_ context.Context, c *cli.Command) error {
					s := roomSpec(c)
					s.Emoji = c.Args().First()
					return runRoomAction(c, s.React, "reacted")
				},
			},
			{
				Name:  "new-thread",
				Usage: "make a thread in a room and print its id (--json: .thread.id)",
				Flags: []cli.Flag{
					via(), workspace(),
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id"},
					&cli.StringFlag{Name: "title", Usage: "thread title"},
					&cli.StringFlag{Name: "message", Usage: "start the thread from this message"},
					asJSON(),
				},
				Action: func(_ context.Context, c *cli.Command) error {
					s := roomSpec(c)
					s.Title = c.String("title")
					return runRoomAction(c, s.StartThread, "")
				},
			},
			{
				Name:  "archive",
				Usage: "archive a thread of a room",
				Flags: []cli.Flag{
					via(), workspace(),
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id"},
					&cli.StringFlag{Name: "thread", Required: true, Usage: "thread id"},
					asJSON(),
				},
				Action: func(_ context.Context, c *cli.Command) error {
					return runRoomAction(c, roomSpec(c).ArchiveThread, "archived")
				},
			},
			{
				Name:  "download",
				Usage: "save a file of a message in the workspace and print its path",
				Flags: []cli.Flag{
					via(), workspace(),
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id"},
					&cli.StringFlag{Name: "thread", Usage: "thread id of the message"},
					&cli.StringFlag{Name: "message", Required: true, Usage: "message id"},
					&cli.StringFlag{Name: "attachment", Usage: "file id (see history --json; default the first file of the message)"},
					&cli.StringFlag{Name: "path", Usage: "workspace path (default downloads/<connection>/<message>/<name>)"},
					asJSON(),
				},
				Action: func(_ context.Context, c *cli.Command) error {
					s := roomSpec(c)
					s.Attachment, s.Path = c.String("attachment"), c.String("path")
					return runRoomAction(c, s.Download, "")
				},
			},
			{
				Name:   "members",
				Usage:  "list the chats of a workspace with their people and the shared setting",
				Flags:  []cli.Flag{workspace(), asJSON()},
				Action: runChannelMembers,
			},
			{
				Name:  "share",
				Usage: "share a chat with the household, so that each session of the agents can read it, also its earlier messages",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "via", Required: true, Usage: "connection slug or id, or ui for a chat in the Trebi app"},
					&cli.StringFlag{Name: "room", Required: true, Usage: "room id; for ui, the conversation id"},
					&cli.BoolFlag{Name: "off", Usage: "make the chat private again"},
					&cli.BoolFlag{Name: "yes", Aliases: []string{"y", "confirm"}, Usage: "the user agreed; a share needs it"},
					workspace(), asJSON(),
				},
				Action: runChannelShare,
			},
		},
	}
}

// channelWorkspace is the workspace of a members or share call.
func channelWorkspace(c *cli.Command) (string, error) {
	if ws := cmp.Or(workspaceArg(c), workspaceFor(c)); ws != "" {
		return ws, nil
	}
	return "", errors.New("workspace required: pass --workspace or set the sticky context with trebi workspace use")
}

func runChannelMembers(_ context.Context, c *cli.Command) error {
	ws, err := channelWorkspace(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildWorkspaceRooms(ws), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	rooms, _ := body["rooms"].([]any)
	tbl := newTable(outWriter(c), []string{"Connection", "Room", "Name", "Kind", "People", "Shared"})
	for _, raw := range rooms {
		m, _ := raw.(map[string]any)
		var people []string
		members, _ := m["members"].([]any)
		for _, rm := range members {
			mm, _ := rm.(map[string]any)
			people = append(people, cmp.Or(mapStr(mm, "person"), mapStr(mm, "id")))
		}
		shared := "no"
		if m["shared"] == true {
			shared = "yes"
		}
		tbl.AppendRow(table.Row{mapStr(m, "connection"), mapStr(m, "room"), dash(mapStr(m, "name")), mapStr(m, "kind"),
			dash(strings.Join(people, ", ")), shared})
	}
	renderTable(tbl)
	return nil
}

func runChannelShare(_ context.Context, c *cli.Command) error {
	ws, err := channelWorkspace(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildRoomShare(ws, c.String("via"), c.String("room"), !c.Bool("off"), c.Bool("yes")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	if c.Bool("off") {
		fmt.Fprintf(outWriter(c), "private %s\n", c.String("room"))
		return nil
	}
	fmt.Fprintf(outWriter(c), "shared %s with the household\n", c.String("room"))
	return nil
}

// roomSpec reads the shared flags of a room action.
func roomSpec(c *cli.Command) request.ChannelRoomSpec {
	return request.ChannelRoomSpec{
		Ref: request.ConnectorRef{Ref: c.String("via")}, Workspace: workspaceArg(c),
		Room: c.String("room"), Thread: c.String("thread"), Message: c.String("message"),
	}
}

// runRoomAction sends one room action. done is the plain output; an empty
// done prints the thread id or the saved path.
func runRoomAction(c *cli.Command, build func() (request.HTTPRequest, error), done string) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	req, err := build()
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(req, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	switch th, _ := body["thread"].(map[string]any); {
	case done != "":
		fmt.Fprintln(w, done)
	case th != nil:
		fmt.Fprintln(w, mapStr(th, "id"))
	default:
		fmt.Fprintln(w, mapStr(body, "abs_path"))
	}
	return nil
}

func runChannelSend(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	spec := request.ChannelSendSpec{
		Ref: request.ConnectorRef{Ref: c.String("via")}, Workspace: workspaceArg(c),
		Room: c.String("to"), Person: c.String("person"), Thread: c.String("thread"),
		Text: c.String("text"), Format: c.String("format"), Key: c.String("key"),
	}
	if f := c.String("text-file"); f != "" {
		if spec.Text != "" {
			return errors.New("use --text or --text-file, not both")
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read text file: %w", err)
		}
		spec.Text = string(raw)
	}
	for _, f := range c.StringSlice("attach") {
		raw, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read attachment: %w", err)
		}
		spec.Attachments = append(spec.Attachments, request.EmailFile{
			Name: filepath.Base(f), Content: base64.StdEncoding.EncodeToString(raw),
		})
	}
	req, err := spec.Build()
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(req, &body); err != nil {
		return err
	}
	failed := mapStr(body, "status") == "failed"
	if c.Bool("json") {
		if err := encodeJSON(c, body); err != nil || !failed {
			return err
		}
		return cli.Exit("", 1)
	}
	w := outWriter(c)
	switch {
	case failed:
		return fmt.Errorf("not sent %s: %s", mapStr(body, "outbox_id"), dash(mapStr(body, "error")))
	case body["held"] == true:
		fmt.Fprintf(w, "Held for an admin: %s\n", mapStr(body, "inbox_id"))
	case body["sent"] == true:
		fmt.Fprintf(w, "sent %s\n", mapStr(body, "outbox_id"))
	default:
		fmt.Fprintf(w, "queued %s: %s\n", mapStr(body, "outbox_id"), dash(mapStr(body, "error")))
	}
	return nil
}

func runChannelRooms(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	path := request.BuildConnectorRoomsPath(request.ConnectorRef{Ref: c.String("via")}, c.String("query"), c.String("kind"), c.String("cursor"), c.Int("limit"))
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	rooms, _ := body["rooms"].([]any)
	tbl := newTable(outWriter(c), []string{"ID", "Name", "Kind", "Parent", "Last Activity"})
	for _, raw := range rooms {
		m, _ := raw.(map[string]any)
		tbl.AppendRow(table.Row{mapStr(m, "id"), dash(mapStr(m, "name")), dash(mapStr(m, "kind")),
			dash(mapStr(m, "parent")), dash(mapStr(m, "last_activity_at"))})
	}
	renderTable(tbl)
	printNextCursor(c, body)
	return nil
}

func runChannelThreads(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	path := request.BuildConnectorThreadsPath(request.ConnectorRef{Ref: c.String("via")}, c.String("room"), c.String("cursor"), c.Int("limit"))
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	threads, _ := body["threads"].([]any)
	tbl := newTable(outWriter(c), []string{"ID", "Title", "Last Activity"})
	for _, raw := range threads {
		m, _ := raw.(map[string]any)
		tbl.AppendRow(table.Row{mapStr(m, "id"), dash(mapStr(m, "title")), dash(mapStr(m, "last_activity_at"))})
	}
	renderTable(tbl)
	printNextCursor(c, body)
	return nil
}

func runChannelHistory(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	path := request.BuildConnectorHistoryPath(request.ConnectorRef{Ref: c.String("via")}, c.String("room"), c.String("thread"), c.String("before"), c.Int("limit"))
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	events, _ := body["events"].([]any)
	tbl := newTable(outWriter(c), []string{"ID", "Time", "From", "Text", "Files"})
	for _, raw := range events {
		m, _ := raw.(map[string]any)
		sender, _ := m["sender"].(map[string]any)
		from := dash(mapStr(sender, "name"))
		if from == "-" {
			from = dash(mapStr(sender, "id"))
		}
		var files []string
		atts, _ := m["attachments"].([]any)
		for _, a := range atts {
			at, _ := a.(map[string]any)
			files = append(files, mapStr(at, "id")+" "+mapStr(at, "name"))
		}
		tbl.AppendRow(table.Row{mapStr(m, "id"), dash(mapStr(m, "ts")), from, dash(mapStr(m, "text")), dash(strings.Join(files, ", "))})
	}
	renderTable(tbl)
	printNextCursor(c, body)
	return nil
}
