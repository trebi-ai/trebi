package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
)

func notifyCommand() *cli.Command {
	scopeFlags := func(extra ...cli.Flag) []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace name or id"},
			&cli.StringFlag{Name: "agent", Usage: "agent name, for example cmo"},
			&cli.StringFlag{Name: "job", Usage: "job name (needs a workspace)"},
			&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
		}, extra...)
	}
	return &cli.Command{
		Name:  "notify",
		Usage: "tell people news in the Inbox, show and send the digest, and show the alert routes and levels",
		Commands: []*cli.Command{
			{
				Name: "send", Usage: "put news in the Inbox of people and tell what happened for each person; news from a chat that the person is not in goes out at once, and other news goes out with the next digest",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "title", Usage: "one line that tells the news"},
					&cli.StringFlag{Name: "text", Usage: "the details, in Markdown"},
					&cli.StringFlag{Name: "artifact", Usage: "a page that the item opens: an id, a name, or name@n"},
					&cli.StringSliceFlag{Name: "to", Usage: "a person of the workspace; repeat for more (default: the people of the agent)"},
					&cli.StringFlag{Name: "key", Usage: "replace the open item that has the same key"},
					&cli.BoolFlag{Name: "urgent", Usage: "send a notice to the app now, also in quiet hours"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace name or id (default in a run: its workspace)"},
					&cli.StringFlag{Name: "agent", Usage: "the agent that tells the news (default in a run: its agent)"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runNotifySend,
			},
			{
				Name: "digest", Usage: "show or send the next digest of a person",
				Commands: []*cli.Command{
					{Name: "show", Usage: "show the next digest and send nothing", ArgsUsage: "[person]",
						Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}}, Action: runNotifyDigestShow},
					{Name: "send", Usage: "send the next digest now", ArgsUsage: "[person]",
						Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}}, Action: runNotifyDigestSend},
				},
			},
			{
				Name: "route", Usage: "show the resolved alert route and the level of each alert kind that a layer sets",
				Flags:  scopeFlags(&cli.StringFlag{Name: "kind", Usage: "alert kind; show its level in the scope"}),
				Action: runNotifyRoute,
			},
			{
				Name: "groups", Usage: "list the alert groups, their kinds, and the alerts of today",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runNotifyGroups,
			},
			{
				Name: "person", Usage: "show the notification order of a person: the steps, the urgent rules, and the problem of each step",
				ArgsUsage: "<workspace> <person>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:    runNotifyPerson,
			},
			{
				Name: "settings", Usage: "show or change what a person gets on the own devices, and the quiet hours", ArgsUsage: "[person]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "answers", Usage: "a notice when an agent answers: on or off"},
					&cli.StringFlag{Name: "quiet", Usage: "the hours with no sound, for example 22:00-07:00, or off"},
					&cli.StringMapFlag{Name: "device", Usage: "<device id>=on|off; repeat for more"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runNotifySettings,
			},
			{
				Name: "test", Usage: "send one test message per usable step; with --person, on each step of the order of that person",
				Flags:  scopeFlags(&cli.StringFlag{Name: "person", Usage: "test the order of this person of the workspace"}, &cli.IntFlag{Name: "step", Value: -1, Usage: "test only this step index"}),
				Action: runNotifyTest,
			},
		},
	}
}

func notifyScope(c *cli.Command) request.NotifyScope {
	sc := request.NotifyScope{Agent: c.String("agent"), Job: c.String("job"), Kind: c.String("kind"), Person: c.String("person")}
	if w := workspaceArg(c); w != "" {
		sc.Workspace = resolveWorkspaceHint(c, w)
	}
	return sc
}

func runNotifySend(_ context.Context, c *cli.Command) error {
	if c.String("title") == "" {
		return errors.New("--title is required")
	}
	spec := request.NotifySendSpec{
		Agent: c.String("agent"), To: c.StringSlice("to"), Title: c.String("title"), Text: c.String("text"),
		Artifact: c.String("artifact"), Key: c.String("key"), Urgent: c.Bool("urgent"),
	}
	if w := workspaceArg(c); w != "" {
		spec.Workspace = resolveWorkspaceHint(c, w)
	}
	return show(c, spec.Build(), func(w io.Writer, body struct {
		IDs    []string `json:"ids"`
		People []struct {
			Text string `json:"text"`
		} `json:"people"`
	}) error {
		for _, p := range body.People {
			fmt.Fprintln(w, p.Text)
		}
		fmt.Fprintf(w, "in the Inbox: %s\n", strings.Join(body.IDs, ", "))
		return nil
	})
}

// digestBody is the answer of the two digest calls.
type digestBody struct {
	Person string    `json:"person"`
	To     string    `json:"to"`
	Next   time.Time `json:"next"`
	Empty  bool      `json:"empty"`
	email.Digest
}

func runNotifyDigestShow(_ context.Context, c *cli.Command) error {
	return show(c, get(request.BuildNotifyDigestPath(c.Args().Get(0))), func(w io.Writer, d digestBody) error {
		if d.Empty {
			fmt.Fprintln(w, "Nothing new, so no digest goes out.")
			return nil
		}
		fmt.Fprintf(w, "To:      %s (%s)\nNext:    %s\nSubject: %s\n\n%s", d.Person, dash(d.To), d.Next.Local().Format("2006-01-02 15:04"), d.Subject, d.Text())
		return nil
	})
}

func runNotifyDigestSend(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildNotifyDigestSend(c.Args().Get(0)), func(w io.Writer, d digestBody) error {
		if d.Empty {
			fmt.Fprintln(w, "Nothing new, so no digest goes out.")
			return nil
		}
		fmt.Fprintf(w, "sent to %s: %s\n", d.To, d.Subject)
		return nil
	})
}

func runNotifyRoute(_ context.Context, c *cli.Command) error {
	return show(c, get(request.BuildNotifyRoutePath(notifyScope(c))), func(w io.Writer, body map[string]any) error {
		fmt.Fprintf(w, "Source:  %s\n", dash(mapStr(body, "source")))
		tbl := newTable(w, []string{"Step", "Via", "To", "Targets", "Problem"})
		steps, _ := body["steps"].([]any)
		for i, s := range steps {
			st, _ := s.(map[string]any)
			tbl.AppendRow(table.Row{i, mapStr(st, "via"), dash(mapStr(st, "to")), dash(joinAny(st["targets"])), dash(mapStr(st, "problem"))})
		}
		renderTable(tbl)
		if len(steps) == 0 {
			fmt.Fprintln(w, "no steps: each person gets the item on the channels of their own order")
		}
		kinds := newTable(w, []string{"Kind", "Level", "Source"})
		list, _ := body["kinds"].([]any)
		for _, k := range list {
			km, _ := k.(map[string]any)
			if mapStr(km, "source") != "default" {
				kinds.AppendRow(table.Row{mapStr(km, "kind"), mapStr(km, "level"), mapStr(km, "source")})
			}
		}
		renderTable(kinds)
		fmt.Fprintln(w, "Other kinds: message (default)")
		if level := mapStr(body, "level"); level != "" {
			src := mapStr(body, "level_source")
			if src == "default" {
				fmt.Fprintf(w, "Level: %s (default)\n", level)
			} else {
				fmt.Fprintf(w, "Level: %s (set on %s)\n", level, src)
			}
		}
		return nil
	})
}

func runNotifyGroups(_ context.Context, c *cli.Command) error {
	return show(c, get(request.BuildNotifyGroupsPath()), func(w io.Writer, body map[string]any) error {
		tbl := newTable(w, []string{"Group", "Kind", "Label", "Today"})
		list, _ := body["groups"].([]any)
		for _, g := range list {
			gm, _ := g.(map[string]any)
			kinds, _ := gm["kinds"].([]any)
			for _, k := range kinds {
				km, _ := k.(map[string]any)
				tbl.AppendRow(table.Row{mapStr(gm, "group"), mapStr(km, "kind"), mapStr(km, "label"), mapStr(km, "today")})
			}
		}
		renderTable(tbl)
		return nil
	})
}

func runNotifyTest(_ context.Context, c *cli.Command) error {
	var step *int
	if n := c.Int("step"); n >= 0 {
		step = &n
	}
	return show(c, request.BuildNotifyTest(notifyScope(c), step), func(w io.Writer, body map[string]any) error {
		tbl := newTable(w, []string{"Step", "Via", "Status", "Outbox", "Error"})
		results, _ := body["results"].([]any)
		for _, r := range results {
			res, _ := r.(map[string]any)
			tbl.AppendRow(table.Row{mapStr(res, "step"), dash(mapStr(res, "via")), colorStatus(w, mapStr(res, "status")), dash(mapStr(res, "outbox_id")), dash(mapStr(res, "error"))})
		}
		renderTable(tbl)
		return nil
	})
}

// runNotifyPerson shows the rail of one person. The workspace is the first
// argument, else the -w flag or the sticky context.
func runNotifyPerson(_ context.Context, c *cli.Command) error {
	id := workspaceFlag(c)
	name := ""
	if args := c.Args().Slice(); len(args) > 0 {
		name = args[0]
	}
	if len(c.Args().Slice()) > 1 {
		id, name = c.Args().Slice()[0], c.Args().Slice()[1]
	}
	if id == "" || name == "" {
		return fmt.Errorf("usage: trebi notify person <workspace> <person>")
	}
	return show(c, get(request.BuildNotifyPersonPath(id, name)), func(w io.Writer, body map[string]any) error {
		rail, _ := body["rail"].(map[string]any)
		urgent, _ := body["urgent"].(map[string]any)
		source := mapStr(body, "source")
		fmt.Fprintf(w, "Order for %s (%s)\n", name, source)
		printRail(w, rail, urgent)
		tbl := newTable(w, []string{"Step", "Problem", "What to do"})
		for _, p := range anySlice(body["problems"]) {
			m, _ := p.(map[string]any)
			tbl.AppendRow(table.Row{m["step"], mapStr(m, "code"), mapStr(m, "message")})
		}
		if tbl.Length() > 0 {
			renderTable(tbl)
		} else if source == "default" {
			fmt.Fprintln(w, "No problem. This person set no order, so Trebi uses the default.")
		}
		return nil
	})
}

// runNotifySettings shows the settings of a person. With a flag it changes
// them first.
func runNotifySettings(_ context.Context, c *cli.Command) error {
	patch := request.NotifySettingsPatch{Person: c.Args().First()}
	if c.IsSet("answers") {
		on, err := onOff(c.String("answers"))
		if err != nil {
			return err
		}
		patch.Answers = &on
	}
	if quiet := c.String("quiet"); quiet == "off" {
		patch.Quiet = json.RawMessage("null")
	} else if quiet != "" {
		from, to, ok := strings.Cut(quiet, "-")
		if !ok {
			return errors.New("--quiet wants <from>-<to>, for example 22:00-07:00, or off")
		}
		patch.Quiet, _ = json.Marshal(map[string]string{"from": from, "to": to}) // texts always encode
	}
	for id, v := range c.StringMap("device") {
		on, err := onOff(v)
		if err != nil {
			return err
		}
		patch.Devices = append(patch.Devices, request.NotifyDevicePatch{ID: id, Notify: on})
	}
	req := get(request.BuildNotifySettingsPath(patch.Person))
	if patch.Answers != nil || patch.Quiet != nil || patch.Devices != nil {
		req = request.BuildNotifySettingsPatch(patch)
	}
	return show(c, req, func(w io.Writer, body struct {
		Answers bool `json:"answers"`
		Quiet   *struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"quiet"`
		Devices []struct {
			ID     string     `json:"id"`
			Name   string     `json:"name"`
			InUse  bool       `json:"in_use"`
			UsedAt *time.Time `json:"used_at"`
			Notify bool       `json:"notify"`
		} `json:"devices"`
	}) error {
		quiet := "off"
		if body.Quiet != nil {
			quiet = body.Quiet.From + " to " + body.Quiet.To
		}
		fmt.Fprintf(w, "An agent answers: %s\nQuiet hours:      %s\n", switchWord(body.Answers), quiet)
		tbl := newTable(w, []string{"Device", "Name", "Last use", "Notifications"})
		for _, d := range body.Devices {
			used := "-"
			switch {
			case d.InUse:
				used = "in use now"
			case d.UsedAt != nil:
				used = d.UsedAt.Local().Format("2006-01-02 15:04")
			}
			tbl.AppendRow(table.Row{d.ID, dash(d.Name), used, switchWord(d.Notify)})
		}
		renderTable(tbl)
		return nil
	})
}

func switchWord(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// joinAny joins a JSON string list for display.
func joinAny(v any) string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, fmt.Sprint(x))
	}
	return strings.Join(out, ", ")
}
