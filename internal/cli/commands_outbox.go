package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

func outboxCommand() *cli.Command {
	idAction := func(verb string, build func(string) request.HTTPRequest) cli.ActionFunc {
		return func(_ context.Context, c *cli.Command) error {
			id := c.Args().Get(0)
			if id == "" {
				return fmt.Errorf("usage: trebi outbox %s <id>", verb)
			}
			client, err := clientFor(c)
			if err != nil {
				return err
			}
			var row map[string]any
			if err := client.DoHTTP(build(id), &row); err != nil {
				return err
			}
			if c.Bool("json") {
				return encodeJSON(c, row)
			}
			if verb == "show" {
				printOutboxRow(c, row)
				return nil
			}
			fmt.Fprintf(outWriter(c), "outbox %s %s\n", mapStr(row, "id"), mapStr(row, "status"))
			return nil
		}
	}
	jsonFlag := []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}}
	return &cli.Command{
		Name:  "outbox",
		Usage: "outgoing messages: channel replies, email, alerts",
		Commands: []*cli.Command{
			{
				Name:    "list",
				Aliases: []string{"ls"},
				Usage:   "list outbox rows, newest first",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "kind", Usage: "email|channel"},
					&cli.StringFlag{Name: "status", Usage: "pending|sending|sent|failed|canceled"},
					&cli.StringFlag{Name: "purpose", Usage: "reply|send|alert|report|test|daily"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace name or id"},
					&cli.StringFlag{Name: "conversation", Usage: "conversation id"},
					&cli.StringFlag{Name: "inbox", Usage: "inbox item id"},
					&cli.StringFlag{Name: "batch", Usage: "batch id: the rows that go out with one pace"},
					&cli.StringFlag{Name: "run", Usage: "run id"},
					&cli.StringFlag{Name: "query", Aliases: []string{"q"}, Usage: "text in room, recipients, connection, subject, or body"},
					&cli.StringFlag{Name: "cursor", Usage: "pagination cursor (row id)"},
					&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Usage: "max rows"},
					&cli.BoolFlag{Name: "held", Usage: "only the sends that wait for a person"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runOutboxList,
			},
			{Name: "show", Usage: "show one outbox row", ArgsUsage: "<id>", Flags: jsonFlag, Action: idAction("show", request.BuildOutboxGet)},
			{Name: "retry", Usage: "send a failed or canceled row again", ArgsUsage: "<id>", Flags: jsonFlag, Action: idAction("retry", request.BuildOutboxRetry)},
			{Name: "cancel", Usage: "stop a pending or failed row", ArgsUsage: "<id>", Flags: jsonFlag, Action: idAction("cancel", request.BuildOutboxCancel)},
			{
				Name:      "release",
				Usage:     "send a held message (a person only)",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "allow", Usage: "also add an entry to the contacts of the sending agent: contact, parent, or connection"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runOutboxRelease,
			},
		},
	}
}

func runOutboxRelease(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi outbox release <id> [--allow contact|parent|connection]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildOutboxRelease(id, cmp.Or(c.String("allow"), "once")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	row, _ := body["row"].(map[string]any)
	fmt.Fprintf(outWriter(c), "outbox %s %s\n", mapStr(row, "id"), mapStr(row, "status"))
	if added, _ := body["added"].([]any); len(added) > 0 {
		fmt.Fprintf(outWriter(c), "sent and allowed: %v\n", added)
	}
	if also, _ := body["also_sent"].([]any); len(also) > 0 {
		ids := make([]string, 0, len(also))
		for _, a := range also {
			m, _ := a.(map[string]any)
			ids = append(ids, mapStr(m, "id"))
		}
		fmt.Fprintf(outWriter(c), "also sent %d: %s\n", len(ids), strings.Join(ids, ", "))
	}
	return nil
}

func runOutboxList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	q := request.OutboxQuery{
		Kind: c.String("kind"), Status: c.String("status"), Purpose: c.String("purpose"),
		Conversation: c.String("conversation"), Inbox: c.String("inbox"), Batch: c.String("batch"), Run: c.String("run"),
		Query: c.String("query"), Cursor: c.String("cursor"), Limit: c.Int("limit"), Held: c.Bool("held"),
	}
	if w := workspaceArg(c); w != "" {
		q.Workspace = resolveWorkspaceHint(c, w)
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildOutboxListPath(q), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	rows, _ := body["outbox"].([]any)
	w := outWriter(c)
	tbl := newTable(w, []string{"ID", "Kind", "Purpose", "Status", "Attempts", "To", "Error"})
	for _, r := range rows {
		row, _ := r.(map[string]any)
		tbl.AppendRow(table.Row{
			mapStr(row, "id"), mapStr(row, "kind"), mapStr(row, "purpose"),
			colorStatus(w, mapStr(row, "status")), mapStr(row, "attempts"),
			dash(outboxTo(row)), dash(truncateDisplay(mapStr(row, "error"), 60)),
		})
	}
	renderTable(tbl)
	if next := mapStr(body, "next_cursor"); next != "" {
		fmt.Fprintf(w, "next cursor: %s\n", next)
	}
	return nil
}

// outboxTo is the address column of one outbox row: the room, else the
// email recipients.
func outboxTo(row map[string]any) string {
	return cmp.Or(mapStr(row, "room"), mapStr(row, "recipients"))
}

func printOutboxRow(c *cli.Command, row map[string]any) {
	w := outWriter(c)
	for _, f := range []struct{ label, key string }{
		{"ID", "id"}, {"Kind", "kind"}, {"Purpose", "purpose"}, {"Status", "status"},
		{"Attempts", "attempts"}, {"Workspace", "workspace_id"}, {"Instance", "instance"},
		{"Room", "room"}, {"Thread", "thread"}, {"Recipients", "recipients"}, {"Hold", "hold_reason"}, {"Subject", "subject"}, {"Next", "next_attempt_at"},
		{"Batch", "batch_id"},
		{"Sent", "sent_at"}, {"Error", "error"}, {"Body", "body"},
	} {
		if v := mapStr(row, f.key); v != "" {
			fmt.Fprintf(w, "%-10s %s\n", f.label+":", v)
		}
	}
}
