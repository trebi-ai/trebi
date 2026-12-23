package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/request"
)

// appLogsCommand is `trebi app logs`. ws makes the workspace flag of the app group.
func appLogsCommand(ws func() cli.Flag) *cli.Command {
	return &cli.Command{
		Name:      "logs",
		ArgsUsage: "<app>",
		Usage:     "show the log of an app: its service, its pages, and what Trebi does for it",
		Flags: []cli.Flag{
			ws(),
			&cli.StringSliceFlag{Name: "source", Usage: "service, page, or trebi; repeat for more"},
			&cli.StringFlag{Name: "level", Usage: "debug, info, warn, or error: this level and higher"},
			&cli.StringFlag{Name: "trace", Usage: "the lines of one request"},
			&cli.StringFlag{Name: "thread", Usage: "the lines of one chat thread"},
			&cli.StringFlag{Name: "since", Usage: "a duration before now such as 1h, or an RFC 3339 time"},
			&cli.StringFlag{Name: "q", Usage: "a text in the line"},
			&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 200, Usage: "the number of lines; 5000 at most"},
			&cli.BoolFlag{Name: "follow", Aliases: []string{"f"}, Usage: "keep reading and print new lines"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: runAppLogs,
		Commands: []*cli.Command{{
			Name:      "detail",
			ArgsUsage: "<app>",
			Usage:     "turn on detailed logs for a short time, or turn them off; a run cannot",
			Flags: []cli.Flag{
				ws(),
				&cli.IntFlag{Name: "minutes", Value: 30, Usage: "from 1 to 120"},
				&cli.BoolFlag{Name: "off", Usage: "turn detailed logs off"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runAppLogDetail,
		}},
	}
}

// runAppLogs is `trebi app logs`.
func runAppLogs(ctx context.Context, c *cli.Command) error {
	a, err := appArg(c, "logs <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	q := request.LogQuery{Sources: c.StringSlice("source"), Level: c.String("level"), Trace: c.String("trace"), Thread: c.String("thread"),
		Since: c.String("since"), Q: c.String("q"), Limit: c.Int("lines"), Follow: c.Bool("follow")}
	w := outWriter(c)
	row := func(x apps.LogLine) []any {
		trace := x.Trace
		if len(trace) > 11 {
			trace = trace[:11]
		}
		return []any{x.TS.Local().Format("01-02 15:04:05.000"), x.Level, x.Source, x.Event, cmp.Or(x.Msg, x.Err), trace}
	}
	if q.Follow {
		return client.StreamSSE(ctx, a.LogsPath(q), func(event, data string) error {
			if event != "log" {
				return nil
			}
			if c.Bool("json") {
				_, err := fmt.Fprintln(w, data)
				return err
			}
			var x apps.LogLine
			if err := json.Unmarshal([]byte(data), &x); err != nil {
				return err
			}
			_, err := fmt.Fprintf(w, "%s  %-5s  %-7s  %s  %s  %s\n", row(x)...)
			return err
		})
	}
	var body struct {
		Items       []apps.LogLine `json:"items"`
		NextCursor  string         `json:"next_cursor"`
		DetailUntil *time.Time     `json:"detail_until"`
	}
	if err := client.GetJSON(a.LogsPath(q), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	t := newTable(w, []string{"TIME", "LEVEL", "SOURCE", "EVENT", "MESSAGE", "TRACE"})
	for _, x := range body.Items {
		t.AppendRow(row(x))
	}
	t.Render()
	return nil
}

// runAppLogDetail is `trebi app logs detail`.
func runAppLogDetail(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "logs detail <app>")
	if err != nil {
		return err
	}
	minutes := c.Int("minutes")
	switch {
	case c.Bool("off"):
		minutes = 0
	case minutes < 1:
		return errors.New("--minutes must be from 1 to 120; use --off to turn detailed logs off")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		DetailUntil *time.Time `json:"detail_until"`
	}
	if err := client.DoHTTP(a.LogDetail(minutes), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	if body.DetailUntil == nil {
		_, err = fmt.Fprintln(outWriter(c), "Detailed logs are off.")
	} else {
		_, err = fmt.Fprintf(outWriter(c), "Detailed logs are on until %s.\n", body.DetailUntil.Local().Format("15:04"))
	}
	return err
}
