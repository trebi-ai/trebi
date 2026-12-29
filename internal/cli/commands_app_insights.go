package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
)

// appUsageCommand is `trebi app usage`. ws makes the workspace flag of the app group.
func appUsageCommand(ws func() cli.Flag) *cli.Command {
	return &cli.Command{
		Name:      "usage",
		ArgsUsage: "<app>",
		Usage:     "show how people use an app: the visits, the pages, and the buttons",
		Flags: []cli.Flag{
			ws(),
			&cli.StringFlag{Name: "range", Value: "7d", Usage: "24h, 7d, 30d, or 90d"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			a, err := appArg(c, "usage <app>")
			if err != nil {
				return err
			}
			return show(c, get(a.UsagePath(c.String("range"))), printAppUsage)
		},
	}
}

// appProblemsCommand is `trebi app problems`.
func appProblemsCommand(ws func() cli.Flag) *cli.Command {
	flags := func() []cli.Flag { return []cli.Flag{ws(), &cli.BoolFlag{Name: "json", Usage: "emit JSON"}} }
	set := func(name string, state apps.ProblemState, usage string) *cli.Command {
		return &cli.Command{Name: name, ArgsUsage: "<app> <problem>", Usage: usage, Flags: flags(),
			Action: problemAction(name, func(a request.AppRef, id string) request.HTTPRequest { return a.ProblemSet(id, string(state)) },
				func(w io.Writer, p apps.ProblemDetail) error {
					_, err := fmt.Fprintf(w, "%s is %s: %s\n", p.ID, p.State, p.Title)
					return err
				})}
	}
	return &cli.Command{
		Name:      "problems",
		ArgsUsage: "<app>",
		Usage:     "list the problems of an app: equal errors are one problem",
		Flags: append(flags(),
			&cli.StringFlag{Name: "state", Value: string(apps.ProblemOpen), Usage: "open, resolved, or ignored"},
			&cli.StringFlag{Name: "cursor", Usage: "the cursor of the next page, as the last page printed it"},
			limitFlag()),
		Action: runAppProblems,
		Commands: []*cli.Command{
			{Name: "show", ArgsUsage: "<app> <problem>", Usage: "show one problem: the error, its place in the source, and the steps before it", Flags: flags(),
				Action: problemAction("show", func(a request.AppRef, id string) request.HTTPRequest { return get(a.ProblemPath(id)) }, printAppProblem)},
			set("fix", apps.ProblemResolved, "say that the current version has the fix; a new error opens the problem again"),
			set("ignore", apps.ProblemIgnored, "ignore a problem; a run cannot"),
			set("reopen", apps.ProblemOpen, "open a problem again; a run cannot"),
			{Name: "ask", ArgsUsage: "<app> <problem>", Usage: "ask the owner agent of the app to fix a problem; a run cannot", Flags: flags(),
				Action: problemAction("ask", request.AppRef.ProblemAsk, func(w io.Writer, res artifacts.AskResult) error {
					_, err := fmt.Fprintf(w, "asked in the conversation %s\n", res.ConversationID)
					return err
				})},
		},
	}
}

// problemAction is the action of a command on one problem.
func problemAction[T any](name string, build func(request.AppRef, string) request.HTTPRequest, print func(io.Writer, T) error) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		usage := "problems " + name + " <app> <problem>"
		a, err := appArg(c, usage)
		if err != nil {
			return err
		}
		if c.Args().Len() != 2 {
			return fmt.Errorf("usage: trebi app %s", usage)
		}
		return show(c, build(a, c.Args().Get(1)), print)
	}
}

func runAppProblems(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "problems <app>")
	if err != nil {
		return err
	}
	return show(c, get(a.ProblemsPath(c.String("state"), c.String("cursor"), c.Int("limit"))), func(w io.Writer, page apps.ProblemPage) error {
		t := newTable(w, []string{"PROBLEM", "TITLE", "COUNT", "PEOPLE", "VERSIONS", "LAST"})
		for _, p := range page.Items {
			t.AppendRow([]any{p.ID, p.Title, p.Count, p.People, fmt.Sprintf("%d-%d", p.FirstVersion, p.LastVersion), p.LastSeen.Local().Format("01-02 15:04")})
		}
		t.Render()
		fmt.Fprintf(w, "%d open, %d resolved, %d ignored\n", page.Open, page.Resolved, page.Ignored)
		if page.NextCursor != "" {
			fmt.Fprintf(w, "Next page: --cursor %s\n", page.NextCursor)
		}
		return nil
	})
}

func printAppUsage(w io.Writer, u apps.Usage) error {
	fmt.Fprintf(w, "%s: %d people, %d visits, %d pages, %d problems\n", u.Range, u.People, u.Visits, u.Pages, u.Problems)
	if b := u.Before; b != nil {
		fmt.Fprintf(w, "before: %d people, %d visits, %d pages, %d problems\n", b.People, b.Visits, b.Pages, b.Problems)
	}
	t := newTable(w, []string{"WHAT", "NAME", "COUNT"})
	for _, x := range u.TopPages {
		t.AppendRow([]any{"page", x.Title + " " + x.Route, x.Count})
	}
	for _, x := range u.TopClicks {
		t.AppendRow([]any{"click", x.Label, x.Count})
	}
	for _, x := range u.Events {
		t.AppendRow([]any{"event", x.Name, x.Count})
	}
	for _, x := range u.PeopleList {
		t.AppendRow([]any{"person", x.Name, x.Visits})
	}
	for _, x := range u.Browsers {
		t.AppendRow([]any{"browser", x.Browser + " on " + x.OS, x.Visits})
	}
	t.Render()
	return nil
}

func printAppProblem(w io.Writer, p apps.ProblemDetail) error {
	fmt.Fprintf(w, "%s  %s\n%s, %d times, %d people, versions %d to %d, last %s\n", p.ID, p.Title, p.State, p.Count, p.People,
		p.FirstVersion, p.LastVersion, p.LastSeen.Local().Format("2006-01-02 15:04:05"))
	if p.Message == nil { // the caller cannot see the error
		return nil
	}
	fmt.Fprintf(w, "\n%s\n", *p.Message)
	for _, f := range p.Stack {
		fmt.Fprintf(w, "  %s %s:%d\n", f.Function, f.File, f.Line)
	}
	if len(p.Stack) == 0 && *p.RawStack != "" {
		fmt.Fprintln(w, *p.RawStack)
	}
	if len(p.Steps) > 0 {
		fmt.Fprintln(w, "\nSteps before it (UTC):")
	}
	for _, s := range p.Steps {
		fmt.Fprintf(w, "  %s\n", s)
	}
	if *p.Trace != "" {
		fmt.Fprintf(w, "\nThe log of it: --trace %s\n", *p.Trace)
	}
	return nil
}
