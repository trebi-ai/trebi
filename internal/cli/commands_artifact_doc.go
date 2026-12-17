package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
)

func artifactCommentCommand(ws func() cli.Flag, jsonFlag func() cli.Flag) *cli.Command {
	send := func() cli.Flag {
		return &cli.BoolFlag{Name: "send", Usage: "send the comment to the owner agent in the chat of the doc"}
	}
	return &cli.Command{
		Name:  "comment",
		Usage: "read and write the comments on a doc",
		Commands: []*cli.Command{
			{
				Name:      "ls",
				Aliases:   []string{"list"},
				ArgsUsage: "<artifact>[@n]",
				Usage:     "list the comments of a doc; @n sets the version that decides orphaned",
				Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "state", Usage: "open | sent | resolved"}, jsonFlag()},
				Action:    runArtifactCommentList,
			},
			{
				Name:      "add",
				ArgsUsage: "<artifact>[@n] <text>",
				Usage:     "start a thread on a block or on a quote of the text",
				Flags: []cli.Flag{ws(),
					&cli.StringFlag{Name: "block", Usage: "id of an element block"},
					&cli.StringFlag{Name: "quote", Usage: "text of the doc to point at"},
					&cli.StringFlag{Name: "prefix", Usage: "text before the quote, to tell equal quotes apart"},
					&cli.StringFlag{Name: "suffix", Usage: "text after the quote"},
					send(), jsonFlag()},
				Action: runArtifactCommentAdd,
			},
			{
				Name:      "reply",
				ArgsUsage: "<artifact> <comment-id> <text>",
				Usage:     "answer a thread",
				Flags:     []cli.Flag{ws(), send(), jsonFlag()},
				Action:    runArtifactCommentReply,
			},
			{
				Name:      "resolve",
				ArgsUsage: "<artifact> <comment-id>",
				Usage:     "resolve a thread",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "reopen", Usage: "open the thread again"}, jsonFlag()},
				Action:    runArtifactCommentResolve,
			},
			{
				Name:      "rm",
				Aliases:   []string{"delete"},
				ArgsUsage: "<artifact> <comment-id>",
				Usage:     "delete a comment and its replies",
				Flags:     []cli.Flag{ws()},
				Action:    runArtifactCommentRemove,
			},
		},
	}
}

func runArtifactCommentList(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "comment ls <artifact>[@n]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	v, _ := strconv.Atoi(n) // latest gives 0, the default
	var body struct {
		Items []artifacts.Comment `json:"items"`
	}
	if err := client.GetJSON(a.CommentsPath(request.ArtifactCommentFilter{Version: v, State: c.String("state")}), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"ID", "State", "Author", "Anchor", "Text"})
	for _, m := range body.Items {
		id, anchor := m.ID, commentAnchor(m)
		if m.ParentID != "" {
			id, anchor = "  "+id, ""
		}
		state := string(m.State)
		if m.Orphaned {
			state += " (orphaned)"
		}
		tbl.AppendRow(table.Row{id, state, m.AuthorKind + ":" + m.Author, anchor, clip(m.Text, 60)})
	}
	renderTable(tbl)
	return nil
}

func commentAnchor(m artifacts.Comment) string {
	switch {
	case m.Anchor.Block != "" && m.Anchor.Quote != "":
		return "#" + m.Anchor.Block + " " + clip(m.Anchor.Quote, 30)
	case m.Anchor.Block != "":
		return "#" + m.Anchor.Block
	}
	return clip(m.Anchor.Quote, 30)
}

func clip(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

func runArtifactCommentAdd(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi artifact comment add <artifact>[@n] <text>")
	}
	a, n, err := artifactArg(c, "comment add <artifact>[@n] <text>")
	if err != nil {
		return err
	}
	v, _ := strconv.Atoi(n) // latest gives 0, the default
	return postComment(c, a, request.ArtifactCommentAdd{
		Text: c.Args().Get(1), Version: v, Block: c.String("block"), Quote: c.String("quote"),
		Prefix: c.String("prefix"), Suffix: c.String("suffix"), Send: c.Bool("send"),
	})
}

func runArtifactCommentReply(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 3 {
		return errors.New("usage: trebi artifact comment reply <artifact> <comment-id> <text>")
	}
	a, _, err := artifactArg(c, "comment reply <artifact> <comment-id> <text>")
	if err != nil {
		return err
	}
	return postComment(c, a, request.ArtifactCommentAdd{Text: c.Args().Get(2), ParentID: c.Args().Get(1), Send: c.Bool("send")})
}

func postComment(c *cli.Command, a request.ArtifactRef, add request.ArtifactCommentAdd) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res artifacts.Comment
	if err := client.DoHTTP(a.CommentAdd(add), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintln(outWriter(c), res.ID)
	return nil
}

func runArtifactCommentResolve(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi artifact comment resolve <artifact> <comment-id>")
	}
	a, _, err := artifactArg(c, "comment resolve <artifact> <comment-id>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	state := string(artifacts.CommentResolved)
	if c.Bool("reopen") {
		state = string(artifacts.CommentOpen)
	}
	var res artifacts.Comment
	if err := client.DoHTTP(a.CommentUpdate(c.Args().Get(1), &state, nil, 0), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintf(outWriter(c), "%s %s\n", res.ID, res.State)
	return nil
}

func runArtifactCommentRemove(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi artifact comment rm <artifact> <comment-id>")
	}
	a, _, err := artifactArg(c, "comment rm <artifact> <comment-id>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.CommentDelete(c.Args().Get(1)), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted %s\n", c.Args().Get(1))
	return nil
}

func runArtifactExport(ctx context.Context, c *cli.Command) error {
	if dir := c.String("dir"); dir != "" {
		return artifactDirExport(ctx, c, dir)
	}
	a, n, err := artifactArg(c, "export <artifact>[@n]")
	if err != nil {
		return err
	}
	format := c.String("format")
	out := c.String("out")
	if format == "docx" && out == "" {
		return errors.New("a Word file needs --out <file>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	raw, err := client.DoBytes(a.Export(n, format, nil))
	if err != nil {
		return err
	}
	if out != "" {
		if err := os.WriteFile(out, raw, 0o600); err != nil {
			return err
		}
		fmt.Fprintf(outWriter(c), "wrote %s\n", out)
		return nil
	}
	if bytes.HasPrefix(raw, []byte("PK")) {
		return errors.New("the doc links files in assets/, so the export is a zip file; use --out <file>.zip")
	}
	_, err = outWriter(c).Write(raw)
	return err
}

// runArtifactFill sends the data file of a report: trebi artifact put <name> --data <file>.
func runArtifactFill(c *cli.Command, ref string) error {
	for _, f := range []string{"from", "dir", "path", "remove", "mode", "kind"} {
		if c.IsSet(f) {
			return fmt.Errorf("--data saves only the data file of a report; do not use it with --%s", f)
		}
	}
	data, err := reportData(c.String("data"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res artifactSaved
	if err := client.DoHTTP(request.ArtifactRef{Ref: ref, Workspace: workspaceArg(c)}.Fill(data, c.String("note")), &res); err != nil {
		return staleHint(err, ref)
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintln(outWriter(c), res.line())
	return nil
}

// reportData reads the data file of a report, JSON or YAML, as a JSON object.
func reportData(p string) (json.RawMessage, error) {
	v, err := readDataFile(p)
	if err != nil {
		return nil, err
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, fmt.Errorf("%s: the data of a report must be an object", p)
	}
	return json.Marshal(v)
}

func runArtifactRender(ctx context.Context, c *cli.Command) error {
	if dir := c.String("dir"); dir != "" {
		return artifactDirRender(ctx, c, dir)
	}
	a, n, err := artifactArg(c, "render <artifact>[@n]")
	if err != nil {
		return err
	}
	var data json.RawMessage
	if p := c.String("data"); p != "" {
		if data, err = reportData(p); err != nil {
			return err
		}
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res struct {
		Format  string   `json:"format"`
		Version int      `json:"version"`
		Subject string   `json:"subject"`
		To      []string `json:"to"`
		NoData  bool     `json:"no_data"`
		Content string   `json:"content"`
	}
	if err := client.DoHTTP(a.Render(n, data, c.String("format")), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	if out := c.String("out"); out != "" {
		if err := os.WriteFile(out, []byte(res.Content), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(outWriter(c), "wrote %s\n", out)
		return nil
	}
	_, err = io.WriteString(outWriter(c), res.Content)
	return err
}
