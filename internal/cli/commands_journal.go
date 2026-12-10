package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

// noteCommand writes and deletes the notes of the journal. In a run, a note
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
		if t := strings.TrimSpace(text); t == "list" || t == "delete" {
			return fmt.Errorf("use --text to write a note with the text %q", t)
		}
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
