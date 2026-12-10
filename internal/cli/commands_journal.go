package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

// noteCommand writes, lists, and deletes the notes of the journal. In a run, a note
// belongs to the job of the run. A person names the owner.
func noteCommand() *cli.Command {
	return &cli.Command{
		Name:      "note",
		Usage:     "record what a run did, decided, booked, or asked",
		ArgsUsage: `"<text>"`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "text", Usage: "the note text (use it for a text that is exactly list or delete)"},
			&cli.StringFlag{Name: "kind", Value: string(journal.KindNote), Usage: "asked|decided|booked|done|note"},
			&cli.StringFlag{Name: "ref", Usage: "an id that the note is about (a message, a record, a booking)"},
			&cli.StringFlag{Name: "owner", Usage: "job or agent name, or assistant (needed outside a run)"},
			&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace of the owner"},
			&cli.BoolFlag{Name: "private", Usage: "only the admins read the note (default: the household)"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: runNoteAdd,
		Commands: []*cli.Command{
			{
				Name: "list", Usage: "list the newest notes first",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "owner", Usage: "job or agent name, or assistant"},
					&cli.StringFlag{Name: "kind", Value: noteKinds, Usage: "comma list of kinds"},
					&cli.StringFlag{Name: "since", Usage: "7d, 12h, yesterday, or a date"},
					&cli.IntFlag{Name: "limit", Usage: "rows per page (default 50, at most 200)"},
					&cli.StringFlag{Name: "cursor", Usage: "next_cursor of the previous page"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace to list"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runNoteList,
			},
			{
				Name: "delete", Usage: "delete a note by id", ArgsUsage: "<id>",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runNoteDelete,
			},
		},
	}
}

func runNoteAdd(_ context.Context, c *cli.Command) error {
	text := c.String("text")
	if text == "" {
		text = strings.Join(c.Args().Slice(), " ")
	}
	if strings.TrimSpace(text) == "" {
		return errors.New(`usage: trebi note "<text>" [--kind asked|decided|booked|done|note]`)
	}
	spec := request.NoteSpec{Text: text, Kind: c.String("kind"), Ref: c.String("ref"), Owner: c.String("owner"), Private: c.Bool("private")}
	if os.Getenv("TREBI_RUN_ID") == "" {
		if spec.Owner == "" {
			return errors.New("set --owner to a job or agent name, or assistant")
		}
		spec.Workspace = workspaceFlag(c)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var e journal.Entry
	if err := client.DoHTTP(request.BuildNoteAdd(spec), &e); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, e)
	}
	fmt.Fprintln(outWriter(c), e.ID)
	return nil
}

func runNoteDelete(_ context.Context, c *cli.Command) error {
	id := c.Args().First()
	if id == "" {
		return errors.New("usage: trebi note delete <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res map[string]any
	if err := client.DoHTTP(request.BuildNoteDelete(id), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintf(outWriter(c), "deleted %s\n", id)
	return nil
}

// noteKinds is the kind filter of trebi note list.
const noteKinds = "asked,decided,booked,done,note"

func runNoteList(_ context.Context, c *cli.Command) error {
	q := request.JournalQuery{Owner: c.String("owner"), Kind: c.String("kind"), Since: c.String("since"), Limit: c.Int("limit"), Cursor: c.String("cursor")}
	if os.Getenv("TREBI_RUN_ID") == "" {
		q.Workspace = workspaceFlag(c)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res struct {
		Results    []journal.Entry `json:"results"`
		NextCursor string          `json:"next_cursor,omitempty"`
	}
	if err := client.DoHTTP(request.HTTPRequest{Method: "GET", Path: q.Path()}, &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	now := time.Now()
	tw := newTable(outWriter(c), []string{"id", "kind", "age", "owner", "text"})
	for _, e := range res.Results {
		tw.AppendRow([]any{e.ID, e.Kind, age(now, e.At), e.OwnerID, oneLine(e.Text)})
	}
	tw.Render()
	if res.NextCursor != "" {
		fmt.Fprintf(outWriter(c), "next: --cursor %s\n", res.NextCursor)
	}
	return nil
}

// recallCommand searches what the runs and chats of a family did and said.
func recallCommand() *cli.Command {
	return &cli.Command{
		Name:      "recall",
		Usage:     "search what your other runs and chats did, said, and recorded",
		ArgsUsage: `"<words>"`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "since", Usage: "7d, 12h, yesterday, or a date"},
			&cli.StringFlag{Name: "room", Usage: "<connection>/<room id> or a room id"},
			&cli.StringFlag{Name: "kind", Usage: "comma list: message, run, state, artifact, asked, decided, booked, done, note"},
			&cli.IntFlag{Name: "limit", Value: 8, Usage: "hits (at most 20)"},
			&cli.StringFlag{Name: "owner", Usage: "outside a run: search the family of this job or agent"},
			&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace to search"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: runRecall,
		Commands: []*cli.Command{
			{
				Name: "show", Usage: "show one hit in full, with the messages around it", ArgsUsage: "<id>",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runRecallShow,
			},
		},
	}
}

func runRecall(_ context.Context, c *cli.Command) error {
	text := strings.TrimSpace(strings.Join(c.Args().Slice(), " "))
	if text == "" {
		return errors.New(`usage: trebi recall "<words>" [--since 7d] [--kind note,message]`)
	}
	q := request.JournalQuery{Q: text, Owner: c.String("owner"), Kind: c.String("kind"), Since: c.String("since"), Room: c.String("room"), Limit: c.Int("limit")}
	if os.Getenv("TREBI_RUN_ID") == "" {
		q.Workspace = workspaceFlag(c)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res struct {
		Results []journal.Hit `json:"results"`
	}
	if err := client.DoHTTP(request.HTTPRequest{Method: "GET", Path: q.Path()}, &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	if len(res.Results) == 0 {
		fmt.Fprintln(outWriter(c), "No hits.")
		return nil
	}
	now := time.Now()
	tw := newTable(outWriter(c), []string{"id", "kind", "age", "where", "text"})
	for _, h := range res.Results {
		where := h.Owner
		if h.Place.Room != "" {
			where = h.Place.Instance + "/" + h.Place.Room
		}
		text := h.Snippet
		if h.Kind.IsNote() {
			text = h.Text
		}
		text = oneLine(text)
		if h.More > 0 {
			text += " (+" + strconv.Itoa(h.More) + " more in this chat)"
		}
		tw.AppendRow([]any{h.ID, h.Kind, age(now, h.At), where, text})
	}
	tw.Render()
	return nil
}

func runRecallShow(_ context.Context, c *cli.Command) error {
	id := c.Args().First()
	if id == "" {
		return errors.New("usage: trebi recall show <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var d journal.Detail
	if err := client.DoHTTP(request.BuildJournalGet(id), &d); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, d)
	}
	out := outWriter(c)
	switch {
	case d.Record != nil:
		r := d.Record
		fmt.Fprintf(out, "record %s/%s (owner %s, updated %s)\n%s\n", r.Collection, r.Key, r.OwnerID, r.UpdatedAt.Format(time.RFC3339), r.Body)
	case d.Entry != nil:
		e := d.Entry
		fmt.Fprintf(out, "%s %s at %s (owner %s)\n", e.ID, e.Kind, e.At.Format(time.RFC3339), e.OwnerID)
		if d.Removed {
			fmt.Fprintln(out, "This version is removed.")
		}
		fmt.Fprintln(out, e.Text)
		if len(d.Context) > 0 {
			fmt.Fprintln(out, "\nIn the same chat:")
			for _, x := range d.Context {
				fmt.Fprintf(out, "  %s %s %s: %s\n", x.At.Format("2006-01-02 15:04"), x.Dir, x.Person, oneLine(x.Text))
			}
		}
	}
	return nil
}

// age is the short time from t to now: 5m, 3h, 2d.
func age(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Hour:
		return strconv.Itoa(int(max(d, 0).Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

// oneLine joins the lines of s with spaces.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
