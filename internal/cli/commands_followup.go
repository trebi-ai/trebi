package cli

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

// followUpCommand adds, lists, edits, runs, cancels, and promotes the
// one-time follow-up wakes of an agent.
func followUpCommand() *cli.Command {
	jsonFlag := &cli.BoolFlag{Name: "json", Usage: "emit JSON"}
	return &cli.Command{
		Name:  "follow-up",
		Usage: "wake an agent later, once",
		Commands: []*cli.Command{
			{
				Name:      "add",
				Usage:     "add a follow-up; prints its id",
				ArgsUsage: "<agent> \"<text>\"",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "in", Usage: "a delay such as 30m, 2h, 1d, or 1w"},
					&cli.StringFlag{Name: "at", Usage: "a local time such as \"tomorrow 09:00\" or \"mon 09:00\""},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.StringFlag{Name: "if-missed", Value: "run", Usage: "run or skip when Trebi was off at the due time"},
					&cli.BoolFlag{Name: "continue", Usage: "continue the session of the last run"},
					jsonFlag,
				},
				Action: runFollowUpAdd,
			},
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Usage:   "list follow-ups, earliest due first",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.StringFlag{Name: "agent", Usage: "agent name or id"},
					&cli.StringFlag{Name: "state", Usage: "comma list: waiting, done, skipped, canceled, all"},
					&cli.StringFlag{Name: "due-before", Usage: "RFC3339 time or a duration such as 24h"},
					&cli.StringFlag{Name: "after", Usage: "next page token"},
					&cli.IntFlag{Name: "limit", Usage: "rows per page (default 50)"},
					jsonFlag,
				},
				Action: runFollowUpList,
			},
			{
				Name: "show", Usage: "show one follow-up", ArgsUsage: "<id|prefix>",
				Flags:  []cli.Flag{jsonFlag},
				Action: runFollowUpShow,
			},
			{
				Name: "edit", Usage: "change the time or the text of a waiting follow-up", ArgsUsage: "<id|prefix>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "in", Usage: "a new delay"},
					&cli.StringFlag{Name: "at", Usage: "a new local time"},
					&cli.StringFlag{Name: "text", Usage: "a new text"},
					&cli.IntFlag{Name: "revision", Usage: "give conflict when the row changed after this revision"},
					jsonFlag,
				},
				Action: runFollowUpEdit,
			},
			{
				Name: "run", Usage: "run a waiting follow-up now", ArgsUsage: "<id|prefix>",
				Flags:  []cli.Flag{jsonFlag},
				Action: runFollowUpRun,
			},
			{
				Name: "cancel", Usage: "cancel a waiting follow-up", ArgsUsage: "<id|prefix>",
				Flags:  []cli.Flag{jsonFlag},
				Action: runFollowUpCancel,
			},
			{
				Name: "make-job", Usage: "make a job of the agent from the text, with a schedule", ArgsUsage: "<id|prefix>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "every", Usage: "a repeat such as 6h, \"day 09:00\", or \"mon 09:00\""},
					&cli.StringFlag{Name: "cron", Usage: "a cron expression"},
					&cli.StringFlag{Name: "name", Usage: "the job name (default: a slug of the text)"},
					jsonFlag,
				},
				Action: runFollowUpMakeJob,
			},
		},
	}
}

// followUpShortID is the display id: fu_ and the first eight ULID chars in
// upper case.
func followUpShortID(id string) string {
	prefix, rest, ok := strings.Cut(id, "_")
	if !ok {
		if len(id) > 8 {
			id = id[:8]
		}
		return strings.ToUpper(id)
	}
	if len(rest) > 8 {
		rest = rest[:8]
	}
	return prefix + "_" + strings.ToUpper(rest)
}

func followUpDueLocal(v string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, v)
	}
	return t.Local()
}

func followUpRel(due time.Time) string {
	d := time.Until(due)
	if d <= 0 {
		return "now"
	}
	switch {
	case d >= 24*time.Hour:
		n := int(math.Round(d.Hours() / 24))
		if n < 1 {
			n = 1
		}
		if n == 1 {
			return "in 1 day"
		}
		return fmt.Sprintf("in %d days", n)
	case d >= time.Hour:
		n := int(math.Round(d.Hours()))
		if n < 1 {
			n = 1
		}
		if n == 1 {
			return "in 1 hour"
		}
		return fmt.Sprintf("in %d hours", n)
	default:
		n := int(math.Round(d.Minutes()))
		if n < 1 {
			n = 1
		}
		if n == 1 {
			return "in 1 minute"
		}
		return fmt.Sprintf("in %d minutes", n)
	}
}

func followUpAgeShort(due time.Time) string {
	d := time.Until(due)
	if d < 0 {
		d = -d
	}
	days := int(math.Round(d.Hours() / 24))
	if days < 1 {
		hours := int(math.Round(d.Hours()))
		if hours < 1 {
			return "now"
		}
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dd", days)
}

func followUpSourceLabel(f followups.FollowUp) string {
	base := "you"
	detail := f.Source.App
	switch f.Source.Kind {
	case "agent", "job":
		base = f.Agent
		if f.Source.Kind == "job" {
			detail = "job"
		} else {
			detail = "run"
		}
	case "assistant":
		if detail == "" {
			detail = "assistant"
		}
	case "mcp":
		if detail == "" {
			detail = "mcp"
		}
	}
	if detail == "" || detail == "cli" {
		return base
	}
	return base + " · " + detail
}

// followUpFullID reports whether ref is a full fu_ ULID.
func followUpFullID(ref string) bool {
	if !strings.HasPrefix(ref, "fu_") || len(ref) != 29 {
		return false
	}
	for _, r := range ref[3:] {
		if !strings.ContainsRune("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", r) {
			return false
		}
	}
	return true
}

// followUpRef resolves a full id or a unique short prefix through the API.
func followUpRef(client *APIClient, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("a follow-up id is required")
	}
	ref = strings.ToLower(ref)
	if followUpFullID(ref) {
		return ref, nil
	}
	var body struct {
		FollowUps []followups.FollowUp `json:"follow_ups"`
	}
	path := request.FollowUpQuery{IDPrefix: ref}.Path()
	if err := client.GetJSON(path, &body); err != nil {
		return "", err
	}
	switch len(body.FollowUps) {
	case 0:
		return "", fmt.Errorf("no follow-up matches %q", ref)
	case 1:
		return body.FollowUps[0].ID, nil
	default:
		return "", fmt.Errorf("%q matches more than one follow-up", ref)
	}
}

func runFollowUpAdd(_ context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) < 2 {
		return fmt.Errorf("usage: trebi follow-up add <agent> \"<text>\" (--in <dur> | --at <time>)")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	folder, _ := os.Getwd()
	session := "new"
	if c.Bool("continue") {
		session = "continue"
	}
	req := request.FollowUpAdd{
		Agent: args[0], Text: strings.Join(args[1:], " "),
		Workspace: c.String("workspace"), In: c.String("in"), At: c.String("at"),
		IfMissed: c.String("if-missed"), Session: session,
		Client: request.FollowUpClient{App: "cli", Folder: folder},
	}.Build()
	var f followups.FollowUp
	if err := client.DoHTTP(req, &f); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, f)
	}
	due := f.DueAt.Local()
	fmt.Fprintf(outWriter(c), "✓ Follow-up %s for %s: %s (%s).\n",
		followUpShortID(f.ID), f.Agent, due.Format("Mon Jan 2, 15:04"), followUpRel(due))
	return nil
}

func runFollowUpList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	q := request.FollowUpQuery{
		Workspace: c.String("workspace"), Agent: c.String("agent"), State: c.String("state"),
		DueBefore: c.String("due-before"), After: c.String("after"), Limit: c.Int("limit"),
	}
	var body struct {
		FollowUps []followups.FollowUp `json:"follow_ups"`
		Next      string               `json:"next"`
		Counts    struct {
			Waiting int `json:"waiting"`
		} `json:"counts"`
	}
	if err := client.GetJSON(q.Path(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"ID", "Agent", "When", "From", "Text"})
	for _, f := range body.FollowUps {
		due := f.DueAt.Local()
		tbl.AppendRow(table.Row{
			followUpShortID(f.ID),
			f.Agent,
			fmt.Sprintf("%s  %s", due.Format("Mon Jan 2 15:04"), followUpAgeShort(due)),
			followUpSourceLabel(f),
			f.Text,
		})
	}
	renderTable(tbl)
	return nil
}

func runFollowUpShow(_ context.Context, c *cli.Command) error {
	ref := c.Args().Get(0)
	if ref == "" {
		return fmt.Errorf("usage: trebi follow-up show <id|prefix>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	id, err := followUpRef(client, ref)
	if err != nil {
		return err
	}
	var f followups.FollowUp
	if err := client.DoHTTP(request.BuildFollowUpGet(id), &f); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, f)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "%s %s\n", followUpShortID(f.ID), f.State)
	fmt.Fprintf(w, "agent: %s\n", f.Agent)
	fmt.Fprintf(w, "when: %s (%s)\n", f.DueAt.Local().Format("Mon Jan 2, 15:04"), followUpRel(f.DueAt.Local()))
	fmt.Fprintf(w, "source: %s\n", followUpSourceLabel(f))
	fmt.Fprintln(w, f.Text)
	if f.RunID != "" {
		fmt.Fprintf(w, "run: %s\n", f.RunID)
	}
	if f.QueueID != "" {
		fmt.Fprintf(w, "queue: %s\n", f.QueueID)
	}
	if f.JobID != "" {
		fmt.Fprintf(w, "job: %s\n", f.Job)
	}
	return nil
}

func runFollowUpEdit(_ context.Context, c *cli.Command) error {
	ref := c.Args().Get(0)
	if ref == "" {
		return fmt.Errorf("usage: trebi follow-up edit <id|prefix> [--at <time> | --in <dur>] [--text <text>]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	id, err := followUpRef(client, ref)
	if err != nil {
		return err
	}
	opts := request.FollowUpEdit{In: c.String("in"), At: c.String("at"), Revision: int64(c.Int("revision"))}
	if c.IsSet("text") {
		text := c.String("text")
		opts.Text = &text
	}
	var f followups.FollowUp
	if err := client.DoHTTP(request.BuildFollowUpEdit(id, opts), &f); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, f)
	}
	due := f.DueAt.Local()
	fmt.Fprintf(outWriter(c), "✓ Follow-up %s for %s: %s (%s).\n",
		followUpShortID(f.ID), f.Agent, due.Format("Mon Jan 2, 15:04"), followUpRel(due))
	return nil
}

func runFollowUpRun(_ context.Context, c *cli.Command) error {
	ref := c.Args().Get(0)
	if ref == "" {
		return fmt.Errorf("usage: trebi follow-up run <id|prefix>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	id, err := followUpRef(client, ref)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.BuildFollowUpRun(id), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	if run, ok := out["run"].(map[string]any); ok {
		fmt.Fprintln(outWriter(c), mapStr(run, "id"))
		return nil
	}
	if qid := mapStr(out, "queue_id"); qid != "" {
		fmt.Fprintln(outWriter(c), qid)
		return nil
	}
	return nil
}

func runFollowUpCancel(_ context.Context, c *cli.Command) error {
	ref := c.Args().Get(0)
	if ref == "" {
		return fmt.Errorf("usage: trebi follow-up cancel <id|prefix>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	id, err := followUpRef(client, ref)
	if err != nil {
		return err
	}
	var f followups.FollowUp
	if err := client.DoHTTP(request.BuildFollowUpCancel(id), &f); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, f)
	}
	fmt.Fprintf(outWriter(c), "✓ Canceled follow-up %s for %s.\n", followUpShortID(f.ID), f.Agent)
	return nil
}

func runFollowUpMakeJob(_ context.Context, c *cli.Command) error {
	ref := c.Args().Get(0)
	if ref == "" {
		return fmt.Errorf("usage: trebi follow-up make-job <id|prefix> (--every <phrase> | --cron <expr>)")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	id, err := followUpRef(client, ref)
	if err != nil {
		return err
	}
	var out struct {
		Job struct {
			Name string `json:"name"`
		} `json:"job"`
	}
	req := request.BuildFollowUpMakeJob(id, request.FollowUpMakeJob{
		Name: c.String("name"), Every: c.String("every"), Cron: c.String("cron"),
	})
	if err := client.DoHTTP(req, &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "✓ Made job %s. The follow-up closed.\n", out.Job.Name)
	return nil
}
