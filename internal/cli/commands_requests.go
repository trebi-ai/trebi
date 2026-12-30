package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/requests"
)

func requestCommand() *cli.Command {
	return &cli.Command{
		Name:  "request",
		Usage: "ask a person for a decision from a job run, and answer requests",
		Commands: []*cli.Command{
			requestCreateCommand(),
			requestListCommand(),
			requestShowCommand(),
			requestAnswerCommand(),
			requestDismissCommand(),
		},
	}
}

func requestListCommand() *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "list requests, newest first",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "status", Usage: "pending | answered | expired | dismissed | cancelled"},
			&cli.StringFlag{Name: "job", Usage: "job name"},
			&cli.StringFlag{Name: "run", Usage: "run id"},
			&cli.StringFlag{Name: "workspace", Usage: "workspace id or name"},
			&cli.IntFlag{Name: "limit", Usage: "page size"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			return show(c, get(request.BuildRequestListPath(c.String("status"), c.String("run"), c.String("job"), workspaceArg(c), "", c.Int("limit"))), func(w io.Writer, body struct {
				Requests   []requests.Request `json:"requests"`
				NextCursor string             `json:"next_cursor,omitempty"`
			}) error {
				tbl := newTable(w, []string{"ID", "Job", "Forms", "Status", "Title", "Created"})
				for _, r := range body.Requests {
					tbl.AppendRow(table.Row{r.ID, r.JobName, len(r.Forms), r.Status, r.Title, r.CreatedAt.Local().Format("2006-01-02 15:04")})
				}
				renderTable(tbl)
				return nil
			})
		},
	}
}

func requestShowCommand() *cli.Command {
	return &cli.Command{
		Name:      "show",
		Aliases:   []string{"get"},
		ArgsUsage: "<id>",
		Usage:     "show one request, its forms, and its answers",
		Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
		Action: func(_ context.Context, c *cli.Command) error {
			if c.Args().Len() != 1 {
				return fmt.Errorf("usage: trebi request show <id>")
			}
			return show(c, request.BuildRequestGet(c.Args().First()), func(_ io.Writer, r requests.Request) error {
				printRequest(c, r)
				return nil
			})
		},
	}
}

func requestDismissCommand() *cli.Command {
	return &cli.Command{
		Name:      "dismiss",
		ArgsUsage: "<id>",
		Usage:     "close a request with no answer; the job does not continue",
		Action: func(_ context.Context, c *cli.Command) error {
			if os.Getenv("TREBI_RUN_TOKEN") != "" {
				return errors.New("a job run cannot dismiss a request; a person does that")
			}
			if c.Args().Len() != 1 {
				return fmt.Errorf("usage: trebi request dismiss <id>")
			}
			return show(c, request.BuildRequestDismiss(c.Args().First()), func(w io.Writer, r requests.Request) error {
				fmt.Fprintf(w, "dismissed %s\n", r.ID)
				return nil
			})
		},
	}
}

func requestCreateCommand() *cli.Command {
	return &cli.Command{
		Name:  "create",
		Usage: "ask a person (from a job run); the calls of one turn join one request; end your turn after it",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "forms-file", Usage: "JSON array of forms; --title and --summary then describe the request"},
			&cli.StringFlag{Name: "type", Usage: "the one form: confirm | review | choose | form"},
			&cli.StringFlag{Name: "title", Usage: "what the person decides"},
			&cli.StringFlag{Name: "summary", Usage: "markdown context"},
			&cli.StringFlag{Name: "target", Usage: "what the action touches"},
			&cli.StringFlag{Name: "draft", Usage: "review draft text"},
			&cli.StringFlag{Name: "draft-file", Usage: "read the review draft from this file"},
			&cli.StringFlag{Name: "draft-format", Usage: "text | markdown (default: markdown for .md files, else text)"},
			&cli.StringSliceFlag{Name: "option", Usage: "choose option id=label (repeat)"},
			&cli.BoolFlag{Name: "multi", Usage: "choose: allow more than one option"},
			&cli.StringFlag{Name: "schema-file", Usage: "form: flat JSON Schema file"},
			&cli.StringSliceFlag{Name: "allow", Usage: "narrow the allowed decisions (repeat)"},
			&cli.StringFlag{Name: "report", Usage: ".html or .md report inside the working dir"},
			&cli.StringFlag{Name: "expires-in", Usage: "for example 24h (default requests.expire_after)"},
			&cli.BoolFlag{Name: "payment", Usage: "the request is about money: a payment or an order"},
			&cli.BoolFlag{Name: "urgent", Usage: "the agent marks the request urgent"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			body, err := requestCreateBody(c)
			if err != nil {
				return err
			}
			return show(c, request.BuildRequestCreate(body), func(w io.Writer, out struct {
				Request requests.Request `json:"request"`
				Next    string           `json:"next,omitempty"`
				Message string           `json:"message,omitempty"`
			}) error {
				fmt.Fprintf(w, "%s (%d forms)\n", out.Request.ID, len(out.Request.Forms))
				if out.Message != "" {
					fmt.Fprintln(w, out.Message)
				}
				return nil
			})
		},
	}
}

func requestCreateBody(c *cli.Command) (request.RequestCreateBody, error) {
	b := request.RequestCreateBody{ExpiresIn: c.String("expires-in"), Payment: c.Bool("payment"), Urgent: c.Bool("urgent")}
	if f := c.String("forms-file"); f != "" {
		for _, name := range []string{"type", "target", "draft", "draft-file", "draft-format", "option", "multi", "schema-file", "allow", "report"} {
			if c.IsSet(name) {
				return b, fmt.Errorf("--%s describes one form; put it in --forms-file", name)
			}
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return b, err
		}
		if err := json.Unmarshal(data, &b.Forms); err != nil {
			return b, fmt.Errorf("--forms-file %s: want a JSON array of forms: %w", f, err)
		}
		b.Title, b.Summary = c.String("title"), c.String("summary")
		return b, nil
	}
	if c.String("type") == "" || c.String("title") == "" {
		return b, errors.New("give --type and --title, or --forms-file")
	}
	f := request.RequestFormBody{
		Type: c.String("type"), Title: c.String("title"), Summary: c.String("summary"),
		Target: c.String("target"), Multi: c.Bool("multi"), Allow: c.StringSlice("allow"), Report: c.String("report"),
	}
	draft, err := requestDraft(c)
	if err != nil {
		return b, err
	}
	if draft != nil {
		f.Draft = draft
	}
	var opts []request.RequestOption
	for _, o := range c.StringSlice("option") {
		id, label, ok := strings.Cut(o, "=")
		if !ok || id == "" || label == "" {
			return b, fmt.Errorf("--option %q: want id=label", o)
		}
		opts = append(opts, request.RequestOption{ID: id, Label: label})
	}
	if len(opts) > 0 {
		f.Options = opts
	}
	if sf := c.String("schema-file"); sf != "" {
		data, err := os.ReadFile(sf)
		if err != nil {
			return b, err
		}
		if !json.Valid(data) {
			return b, fmt.Errorf("--schema-file %s: not valid JSON", sf)
		}
		f.Schema = data
	}
	b.Forms = []request.RequestFormBody{f}
	return b, nil
}

// requestDraft reads --draft or --draft-file. A .md file defaults to markdown.
func requestDraft(c *cli.Command) (*request.RequestDraft, error) {
	text, file := c.String("draft"), c.String("draft-file")
	if text != "" && file != "" {
		return nil, errors.New("use --draft or --draft-file, not both")
	}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		text = string(data)
	}
	if text == "" && file == "" {
		return nil, nil
	}
	format := c.String("draft-format")
	if format == "" {
		format = "text"
		if strings.HasSuffix(strings.ToLower(file), ".md") {
			format = "markdown"
		}
	}
	return &request.RequestDraft{Format: format, Text: text}, nil
}

func requestAnswerCommand() *cli.Command {
	return &cli.Command{
		Name:      "answer",
		ArgsUsage: "<id> approve|reject|edit|respond|choose|submit",
		Usage:     "answer a request as a person; a request with more forms needs --answers-file",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "answers-file", Usage: "JSON array of form answers: [{idx, decision, ...}]"},
			&cli.StringFlag{Name: "text", Usage: "edit: the changed draft"},
			&cli.StringFlag{Name: "text-file", Usage: "edit: read the changed draft from this file"},
			&cli.StringFlag{Name: "message", Usage: "respond: the reply to the job"},
			&cli.StringSliceFlag{Name: "choice", Usage: "choose: option id (repeat)"},
			&cli.StringFlag{Name: "values-file", Usage: "submit: JSON object of form values"},
			&cli.StringFlag{Name: "note", Usage: "a note to the job"},
			&cli.StringFlag{Name: "action", Usage: "approve, edit, or choose: the id of the action to pick on a form with actions"},
			&cli.StringSliceFlag{Name: "edit", Usage: "choose: <option>=<file> with the changed text of that option (repeat)"},
			&cli.StringFlag{Name: "if-match", Usage: "the request revision"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			if os.Getenv("TREBI_RUN_TOKEN") != "" {
				return errors.New("a job run cannot answer a request; a person does that")
			}
			client, err := clientFor(c)
			if err != nil {
				return err
			}
			b, err := requestAnswerBody(c, client)
			if err != nil {
				return err
			}
			var r requests.Request
			if err := client.DoHTTP(request.BuildRequestAnswer(c.Args().First(), b, c.String("if-match")), &r); err != nil {
				return err
			}
			if c.Bool("json") {
				return encodeJSON(c, r)
			}
			fmt.Fprintf(outWriter(c), "answered %s: %d forms\n", r.ID, len(b.Forms))
			return nil
		},
	}
}

// requestAnswerBody reads --answers-file, or builds the answer of a request
// with one form from the decision and the flags.
func requestAnswerBody(c *cli.Command, client *APIClient) (request.RequestAnswerBody, error) {
	b := request.RequestAnswerBody{Via: requests.ViaCLI}
	if f := c.String("answers-file"); f != "" {
		if c.Args().Len() != 1 {
			return b, errors.New("usage: trebi request answer <id> --answers-file <path>")
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return b, err
		}
		if err := json.Unmarshal(data, &b.Forms); err != nil {
			return b, fmt.Errorf("--answers-file %s: want a JSON array of form answers: %w", f, err)
		}
		return b, nil
	}
	if c.Args().Len() != 2 {
		return b, errors.New("usage: trebi request answer <id> approve|reject|edit|respond|choose|submit")
	}
	var r requests.Request
	if err := client.DoHTTP(request.BuildRequestGet(c.Args().First()), &r); err != nil {
		return b, err
	}
	if len(r.Forms) != 1 {
		return b, fmt.Errorf("request %s has %d forms; answer them all with --answers-file", r.ID, len(r.Forms))
	}
	a := request.RequestFormAnswer{
		Idx: r.Forms[0].Idx, Decision: c.Args().Get(1), Text: c.String("text"), Message: c.String("message"),
		Choices: c.StringSlice("choice"), Note: c.String("note"), Action: c.String("action"),
	}
	if f := c.String("text-file"); f != "" {
		data, err := os.ReadFile(f)
		if err != nil {
			return b, err
		}
		a.Text = string(data)
	}
	if f := c.String("values-file"); f != "" {
		data, err := os.ReadFile(f)
		if err != nil {
			return b, err
		}
		if !json.Valid(data) {
			return b, fmt.Errorf("--values-file %s: not valid JSON", f)
		}
		a.Values = data
	}
	for _, e := range c.StringSlice("edit") {
		id, file, ok := strings.Cut(e, "=")
		if !ok || id == "" || file == "" {
			return b, fmt.Errorf("--edit %q: want <option>=<file>", e)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return b, err
		}
		if a.Edits == nil {
			a.Edits = map[string]string{}
		}
		a.Edits[id] = string(data)
	}
	b.Forms = []request.RequestFormAnswer{a}
	return b, nil
}

func printRequest(c *cli.Command, r requests.Request) {
	w := outWriter(c)
	fmt.Fprintf(w, "%s  %s (%d forms)\n", r.ID, r.Title, len(r.Forms))
	fmt.Fprintf(w, "Job: %s   Run: %s   Turn: %d   Status: %s\n", r.JobName, r.RunID, r.Turn, r.Status)
	if r.ExpiresAt != nil && r.Open() {
		fmt.Fprintf(w, "Expires: %s\n", r.ExpiresAt.Local().Format("2006-01-02 15:04"))
	}
	if r.Summary != "" {
		fmt.Fprintf(w, "\n%s\n", r.Summary)
	}
	for _, f := range r.Forms {
		printForm(w, r.ID, f)
	}
	if a := r.Answered; a != nil {
		fmt.Fprintf(w, "\nClosed by %s via %s at %s\n", a.By, a.Via, a.At.Local().Format("2006-01-02 15:04"))
	}
	if r.DeliveryState != requests.DeliveryNone {
		fmt.Fprintf(w, "Delivery: %s %s %s\n", r.DeliveryState, r.DeliveryPath, r.DeliveredRunID)
	}
}

func printForm(w io.Writer, id string, f requests.Form) {
	fmt.Fprintf(w, "\nForm %d: %s (%s)\n", f.Idx, f.Title, f.Type)
	if f.Target != "" {
		fmt.Fprintf(w, "Target: %s\n", f.Target)
	}
	if f.Summary != "" {
		fmt.Fprintf(w, "%s\n", f.Summary)
	}
	if d := f.Payload.Draft; d != nil {
		fmt.Fprintf(w, "Draft (%s):\n%s\n", d.Format, d.Text)
	}
	for _, o := range f.Payload.Options {
		printOption(w, o)
	}
	for _, a := range f.Payload.Actions {
		printAction(w, a)
	}
	printItems(w, f.Payload)
	if len(f.Payload.Schema) > 0 {
		fmt.Fprintf(w, "Form schema: %s\n", f.Payload.Schema)
	}
	if f.ReportKind != "" {
		fmt.Fprintf(w, "Report: %s (GET /v1/requests/%s/forms/%d/report)\n", f.ReportKind, id, f.Idx)
	}
	fmt.Fprintf(w, "Allowed: %v\n", f.Allow)
	if a := f.Answer; a != nil {
		fmt.Fprintf(w, "Answer: %s\n", a.Decision)
		if a.Action != "" {
			fmt.Fprintf(w, "Action: %s\n", a.Action)
		}
		for _, kv := range []struct{ k, v string }{{"Text", a.Text}, {"Message", a.Message}, {"Note", a.Note}} {
			if kv.v != "" {
				fmt.Fprintf(w, "%s: %s\n", kv.k, kv.v)
			}
		}
		if len(a.Choices) > 0 {
			fmt.Fprintf(w, "Choices: %s\n", strings.Join(a.Choices, ", "))
		}
		if ids := slices.Sorted(maps.Keys(a.Edits)); len(ids) > 0 {
			fmt.Fprintf(w, "Edits: %s\n", strings.Join(ids, ", "))
		}
		if len(a.Values) > 0 {
			fmt.Fprintf(w, "Values: %s\n", a.Values)
		}
	}
	printResults(w, f.Results)
}

// printItems prints the items of a form with their values, and the fields
// that the answer can change.
func printItems(w io.Writer, p requests.Payload) {
	for _, it := range p.Items {
		fmt.Fprintf(w, "  - %s: %s\n", it.ID, it.Label)
		for _, v := range it.Values {
			fmt.Fprintf(w, "    %s: %s\n", v.Name, v.Text)
		}
	}
	if len(p.Fields) > 0 {
		names := make([]string, len(p.Fields))
		for i, f := range p.Fields {
			names[i] = f.Name
		}
		fmt.Fprintf(w, "Fields to change: %s\n", strings.Join(names, ", "))
	}
	if p.Partial {
		fmt.Fprintln(w, "An item with no decision counts as rejected.")
	}
}

// printOption prints one option of a choose form with its draft.
func printOption(w io.Writer, o requests.Option) {
	fmt.Fprintf(w, "  - %s: %s", o.ID, o.Label)
	if o.Group != "" {
		fmt.Fprintf(w, " (%s)", o.Group)
	}
	fmt.Fprintf(w, " %s\n", o.Detail)
	if o.Draft != nil {
		fmt.Fprintf(w, "    Draft (%s):\n%s\n", o.Draft.Format, o.Draft.Text)
	}
}

// printAction prints one action of a form and the call that it binds.
func printAction(w io.Writer, a requests.Action) {
	fmt.Fprintf(w, "  - %s: %s", a.ID, a.Label)
	if a.Default {
		fmt.Fprint(w, " (default)")
	}
	fmt.Fprintf(w, " %s\n", a.Detail)
	c := a.Call
	if c == nil {
		fmt.Fprint(w, "    Runs nothing\n")
		return
	}
	op, conn := c.OperationLabel, c.ConnectionTitle
	if op == "" {
		op = c.Operation
	}
	if conn == "" {
		conn = c.Connection
	}
	fmt.Fprintf(w, "    %s from %s", op, conn)
	if len(c.Recipients) > 0 {
		fmt.Fprintf(w, " to %s", strings.Join(c.Recipients, ", "))
	}
	fmt.Fprintln(w)
}

// printResults prints each call that the answer planned with its status.
func printResults(w io.Writer, results []requests.ActionResult) {
	for _, res := range results {
		name := res.Action
		if res.Option != "" {
			name = res.Option + " " + name
		}
		op := res.OperationLabel
		if op == "" {
			op = res.Operation
		}
		fmt.Fprintf(w, "Result: %s: %s %s", name, res.Status, op)
		if res.OutboxID != "" {
			fmt.Fprintf(w, " (outbox %s)", res.OutboxID)
		}
		if res.Error != "" {
			fmt.Fprintf(w, ": %s", res.Error)
		}
		fmt.Fprintln(w)
	}
}
