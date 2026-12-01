package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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
	return &cli.Command{
		Name:  "channel",
		Usage: "send and read messages through a channel connection",
		Commands: []*cli.Command{
			{
				Name:  "send",
				Usage: "send one message to a room or a person (Trebi checks the recipient)",
				Flags: []cli.Flag{
					via(),
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Sources: cli.EnvVars("TREBI_WORKSPACE"), Usage: "workspace id or name"},
					&cli.StringFlag{Name: "to", Usage: "room id"},
					&cli.StringFlag{Name: "person", Usage: "person id; Trebi opens the room"},
					&cli.StringFlag{Name: "thread", Usage: "post in this thread of the room"},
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
		},
	}
}

func runChannelSend(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	spec := request.ChannelSendSpec{
		Ref: request.ConnectorRef{Ref: c.String("via")}, Workspace: c.String("workspace"),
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
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	switch {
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
	tbl := newTable(outWriter(c), []string{"Time", "From", "Text"})
	for _, raw := range events {
		m, _ := raw.(map[string]any)
		sender, _ := m["sender"].(map[string]any)
		from := dash(mapStr(sender, "name"))
		if from == "-" {
			from = dash(mapStr(sender, "id"))
		}
		tbl.AppendRow(table.Row{dash(mapStr(m, "ts")), from, dash(mapStr(m, "text"))})
	}
	renderTable(tbl)
	printNextCursor(c, body)
	return nil
}
