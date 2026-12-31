package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

// questionCommand asks, lists, answers, and closes the open questions to
// people. In a run, a question belongs to the job of the run.
func questionCommand() *cli.Command {
	jsonFlag := &cli.BoolFlag{Name: "json", Usage: "emit JSON"}
	return &cli.Command{
		Name:  "question",
		Usage: "record a question to a person in a chat, and its answer",
		Commands: []*cli.Command{
			{
				Name: "ask", Usage: "record a question that you sent in a chat, or ask a person of another chat with --to; prints its id", ArgsUsage: `"<text>"`,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "subject", Usage: "your key of the question, for example a payment stem"},
					&cli.IntFlag{Name: "item", Usage: "the item number in a message with more than one question"},
					&cli.StringFlag{Name: "to", Usage: "a person of the workspace (default: the people of the thread); Trebi sends the question to a person of another chat"},
					&cli.StringFlag{Name: "via", Usage: "the connection of the chat"},
					&cli.StringFlag{Name: "room", Usage: "the room id of the chat"},
					&cli.StringFlag{Name: "thread", Usage: "the thread id in the chat"},
					&cli.StringFlag{Name: "message", Usage: "the id of the message that asks"},
					&cli.StringFlag{Name: "expires", Usage: "time until the question expires (default 7d, at most 30d)"},
					&cli.StringFlag{Name: "due", Usage: "the time by which the answer is needed (for example 2h or 2026-12-20T18:00)"},
					&cli.BoolFlag{Name: "urgent", Usage: "the agent marks the question urgent"},
					&cli.BoolFlag{Name: "again", Usage: "ask a subject that is open or answered once more"},
					&cli.StringFlag{Name: "owner", Usage: "job or agent name, or assistant (needed for a person at the command line)"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace of the owner"},
					jsonFlag,
				},
				Action: runQuestionAsk,
			},
			{
				Name: "ls", Aliases: []string{"list"}, Usage: "list the questions, newest first",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "status", Usage: "comma list: open, answered, closed, expired"},
					&cli.StringFlag{Name: "owner", Usage: "self in a run; else a job or agent name, or assistant"},
					&cli.StringFlag{Name: "job", Usage: "outside a run: only the questions of this job of the owner"},
					&cli.StringFlag{Name: "room", Usage: "<connection>/<room id> or ui/<conversation id>"},
					&cli.StringFlag{Name: "subject", Usage: "only this subject"},
					&cli.BoolFlag{Name: "due", Usage: "only open questions with no reply and no reminder for --age"},
					&cli.StringFlag{Name: "age", Usage: "the age of a due question (default 6h)"},
					&cli.IntFlag{Name: "limit", Usage: "rows per page (default 50, at most 200)"},
					&cli.StringFlag{Name: "cursor", Usage: "next_cursor of the previous page"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace to list"},
					jsonFlag,
				},
				Action: runQuestionList,
			},
			{
				Name: "show", Usage: "show one question", ArgsUsage: "<id>",
				Flags:  []cli.Flag{jsonFlag},
				Action: runQuestionShow,
			},
			{
				Name: "answer", Usage: "record the answer of a question", ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "text", Usage: "the answer", Required: true},
					&cli.StringFlag{Name: "by", Usage: "who answered (default: you)"},
					&cli.IntFlag{Name: "revision", Usage: "fail when the question changed after this revision"},
					jsonFlag,
				},
				Action: runQuestionAnswer,
			},
			{
				Name: "close", Usage: "close a question that is no longer needed", ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "reason", Usage: "why the question is closed"},
					&cli.IntFlag{Name: "revision", Usage: "fail when the question changed after this revision"},
					jsonFlag,
				},
				Action: runQuestionClose,
			},
			{
				Name: "remind", Usage: "record a reminder that you sent for a question", ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "message", Usage: "the id of the reminder message"},
					jsonFlag,
				},
				Action: runQuestionRemind,
			},
		},
	}
}

func runQuestionAsk(_ context.Context, c *cli.Command) error {
	text := strings.TrimSpace(strings.Join(c.Args().Slice(), " "))
	if text == "" {
		return errors.New(`usage: trebi question ask "<text>" [--to <person>] [--subject <key>] [--via <connection> --room <room>] [--message <id>] [--urgent] [--due <time>]`)
	}
	q := request.QuestionAsk{
		Text: text, Subject: c.String("subject"), Item: c.Int("item"), To: c.String("to"),
		Via: c.String("via"), Room: c.String("room"), Thread: c.String("thread"), Message: c.String("message"),
		Expires: c.String("expires"), Again: c.Bool("again"), Urgent: c.Bool("urgent"), Due: c.String("due"),
	}
	if os.Getenv("TREBI_RUN_ID") == "" {
		q.Owner = c.String("owner")
		switch {
		case q.Owner != "":
			q.Workspace = workspaceFlag(c)
		case os.Getenv("TREBI_RUN_TOKEN") != "": // the assistant, which asks for itself
			q.Workspace = workspaceArg(c)
		default:
			return errors.New("set --owner to a job or agent name, or assistant")
		}
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res questions.Question
	if err := client.DoHTTP(request.BuildQuestionAsk(q), &res); err != nil {
		if msg, ok := questionConflict(err, "already asked"); ok {
			return errors.New(msg)
		}
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintln(outWriter(c), res.ID)
	return nil
}

// questionConflict turns a 409 of the daemon into one line:
// "<lead>: <id> (<age>), <status>".
func questionConflict(err error, lead string) (string, bool) {
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusConflict {
		return "", false
	}
	var env struct {
		Error struct {
			Message string `json:"message"`
			Details struct {
				Existing *questions.Question `json:"existing"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &env) != nil || env.Error.Details.Existing == nil {
		return "", false
	}
	q := env.Error.Details.Existing
	msg := fmt.Sprintf("%s: %s (%s), %s", lead, q.ID, age(time.Now(), q.AskedAt), q.Status)
	if q.Answer != "" {
		msg += ": " + oneLine(q.Answer)
	}
	return msg, true
}

func runQuestionList(_ context.Context, c *cli.Command) error {
	q := request.QuestionQuery{
		Owner: c.String("owner"), Job: c.String("job"), Status: c.String("status"), Room: c.String("room"),
		Subject: c.String("subject"), Due: c.Bool("due"), Age: c.String("age"), Limit: c.Int("limit"), Cursor: c.String("cursor"),
	}
	if os.Getenv("TREBI_RUN_ID") == "" {
		q.Workspace = workspaceFlag(c)
	}
	return show(c, get(q.Path()), func(w io.Writer, res struct {
		Questions  []questions.Question `json:"questions"`
		NextCursor string               `json:"next_cursor,omitempty"`
	}) error {
		now := time.Now()
		tw := newTable(w, []string{"id", "status", "age", "owner", "to", "question"})
		for _, x := range res.Questions {
			tw.AppendRow([]any{x.ID, x.Status, age(now, x.AskedAt), x.Owner, x.To, oneLine(x.Label())})
		}
		tw.Render()
		if res.NextCursor != "" {
			fmt.Fprintf(w, "next: --cursor %s\n", res.NextCursor)
		}
		return nil
	})
}

func runQuestionShow(_ context.Context, c *cli.Command) error {
	return doQuestion(c, "show", func(id string) request.HTTPRequest { return request.BuildQuestionGet(id) })
}

func runQuestionAnswer(_ context.Context, c *cli.Command) error {
	return doQuestion(c, "answer", func(id string) request.HTTPRequest {
		return request.BuildQuestionAnswer(id, c.String("text"), c.String("by"), c.Int("revision"))
	})
}

func runQuestionClose(_ context.Context, c *cli.Command) error {
	return doQuestion(c, "close", func(id string) request.HTTPRequest {
		return request.BuildQuestionClose(id, c.String("reason"), c.Int("revision"))
	})
}

func runQuestionRemind(_ context.Context, c *cli.Command) error {
	return doQuestion(c, "remind", func(id string) request.HTTPRequest { return request.BuildQuestionRemind(id, c.String("message")) })
}

// doQuestion runs the request of one question and prints the question.
func doQuestion(c *cli.Command, verb string, build func(id string) request.HTTPRequest) error {
	id := c.Args().First()
	if id == "" {
		return fmt.Errorf("usage: trebi question %s <id>", verb)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var q questions.Question
	if err := client.DoHTTP(build(id), &q); err != nil {
		if msg, ok := questionConflict(err, "already closed"); ok {
			return errors.New(msg)
		}
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, q)
	}
	out := outWriter(c)
	fmt.Fprintf(out, "%s %s (revision %d)\n", q.ID, q.Status, q.Revision)
	fmt.Fprintf(out, "asked %s by %s", q.AskedAt.Format("2006-01-02 15:04"), q.Owner)
	if q.PlaceName != "" {
		fmt.Fprintf(out, " in %s", q.PlaceName)
	}
	if q.To != "" {
		fmt.Fprintf(out, ", waits for %s", q.To)
	}
	fmt.Fprintln(out)
	if q.Subject != "" {
		fmt.Fprintf(out, "subject: %s\n", q.Subject)
	}
	fmt.Fprintln(out, q.Text)
	if q.RepliedAt != nil {
		fmt.Fprintf(out, "A reply quotes it (%s).\n", q.RepliedAt.Format("2006-01-02 15:04"))
	}
	if q.Answer != "" {
		fmt.Fprintf(out, "answer by %s: %s\n", q.AnsweredBy, q.Answer)
	}
	if q.CloseReason != "" {
		fmt.Fprintf(out, "closed: %s\n", q.CloseReason)
	}
	return nil
}
