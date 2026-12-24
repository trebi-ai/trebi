package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/urfave/cli/v3"
	"gopkg.in/yaml.v3"
)

func jobCommand() *cli.Command {
	return &cli.Command{
		Name:  "job",
		Usage: "manage jobs",
		Commands: append(append(jobManageSubcommands(), jobLinkSubcommands()...),
			runCommand(),
			jobFileSubcommand(),
			jobStepSubcommand(),
			&cli.Command{
				Name:      "status",
				Usage:     "show job + latest run summary",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				},
				Action: runJobStatus,
			},
			&cli.Command{
				Name:      "tail",
				Usage:     "tail log of the latest run for a job",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 200, Usage: "trailing lines"},
				},
				Action: runJobTail,
			},
			&cli.Command{
				Name:      "pause",
				Usage:     "pause (disable) a job",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{ifMatchFlag()},
				Action:    runJobPause,
			},
			&cli.Command{
				Name:      "unpause",
				Usage:     "unpause a job",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{ifMatchFlag()},
				Action:    runJobUnpause,
			},
			&cli.Command{
				Name:      "archive",
				Usage:     "archive a job; it keeps its files and runs but does not start",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}, ifMatchFlag()},
				Action:    func(_ context.Context, c *cli.Command) error { return runJobArchive(c, true) },
			},
			&cli.Command{
				Name:      "unarchive",
				Usage:     "restore an archived job",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}, ifMatchFlag()},
				Action:    func(_ context.Context, c *cli.Command) error { return runJobArchive(c, false) },
			},
			&cli.Command{
				Name:      "rename",
				Usage:     "rename the last part of a job name; the folder moves and the ID stays",
				ArgsUsage: "<name> <to>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				},
				Action: runJobRename,
			},
			&cli.Command{
				Name:      "move",
				Usage:     "give a job another agent or folder; the ID, schedules, state, memory, and runs stay",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.StringFlag{Name: "agent", Usage: "new owner agent; omit to keep the owner"},
					&cli.StringFlag{Name: "folder", Usage: "folder under the agent; \"\" removes it; omit to keep it"},
					&cli.BoolFlag{Name: "dry-run", Usage: "show what changes for the job; do not move"},
					&cli.BoolFlag{Name: "json", Usage: "print the reply as JSON"},
				},
				Action: runJobMove,
			},
			&cli.Command{
				Name:      "validate",
				Usage:     "validate a job or an agent",
				ArgsUsage: "<job or agent name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runJobValidate,
			},
			&cli.Command{
				Name:      "simulate",
				Usage:     "run the event triggers of a job against stored events; launches nothing",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.StringFlag{Name: "file", Usage: "draft JOB.md to simulate in place of the saved job"},
					&cli.StringSliceFlag{Name: "event", Usage: "stored event id (repeatable; default: the newest events of the job connections)"},
					&cli.StringFlag{Name: "since", Usage: "RFC3339 time or a duration such as 24h"},
					&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 20, Usage: "max events (at most 50)"},
					&cli.StringFlag{Name: "route", Usage: "the id of the route to use"},
					&cli.StringSliceFlag{Name: "input", Aliases: []string{"i"}, Usage: "job input value, key=value (repeatable)"},
					&cli.BoolFlag{Name: "preview", Usage: "add the prompt of each event"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runJobSimulate,
			},
			&cli.Command{
				Name:      "usage",
				Usage:     "show what the last runs of a job used: skills, connectors, and tools",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
					&cli.IntFlag{Name: "runs", Value: 30, Usage: "runs to read, newest first (at most 200)"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runJobUsage,
			},
			memorySubcommands(jobMemoryOwner()),
		),
	}
}

// jobManageSubcommands returns the job definition commands: list, show, create, delete, schedule.
func jobManageSubcommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:      "from-thread",
			Usage:     "propose a repeated job from a thread; make it with job accept-draft",
			ArgsUsage: "<conversation id>",
			Flags:     []cli.Flag{&cli.StringFlag{Name: "cadence", Usage: "daily or weekly"}},
			Action: func(_ context.Context, c *cli.Command) error {
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				return printDraft(c, client, request.BuildJobDraft(c.Args().First(), c.String("cadence")))
			},
		},
		acceptDraftCommand("job"),
		{
			Name:  "list",
			Usage: "list jobs",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				&cli.BoolFlag{Name: "detailed", Aliases: []string{"d"}, Usage: "extra columns (path, status)"},
				&cli.BoolFlag{Name: "schedule", Usage: "add SPEC, TIMEZONE, NEXT, LAST columns"},
				&cli.StringFlag{Name: "kind", Value: "job", Usage: "job|agent|all (default job)"},
				&cli.StringFlag{Name: "search", Usage: "substring match on job name"},
				&cli.StringFlag{Name: "harness", Usage: "harness filter (claude, codex, …)"},
				&cli.BoolFlag{Name: "active", Usage: "keep only active (or, with --active=false, paused) jobs"},
				&cli.BoolFlag{Name: "archived", Usage: "list only archived jobs"},
				&cli.BoolFlag{Name: "include-archived", Usage: "list archived jobs with the others"},
			},
			Action: runJobList,
		},
		{
			Name:      "show",
			Usage:     "show job detail",
			ArgsUsage: "<name>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON (always on)"},
			},
			Action: runJobShow,
		},
		{
			Name:      "create",
			Usage:     "create a job of an agent (--agent, --file or stdin for full text, or --prompt and a schedule flag)",
			ArgsUsage: "<name>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "file", Usage: "JOB.md path"},
				&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				&cli.StringFlag{Name: "prompt", Usage: "job body; the daemon composes the front matter"},
				&cli.StringFlag{Name: "harness", Usage: "harness that runs the job (default: the harness of the agent)"},
				&cli.StringFlag{Name: "description", Usage: "job description"},
				&cli.StringFlag{Name: "cron", Usage: "cron trigger, for example \"0 3 * * *\""},
				&cli.StringFlag{Name: "every", Usage: "interval trigger, for example 15m"},
				&cli.StringFlag{Name: "agent", Usage: "required: the agent that owns the job; the job lands in the agent folder"},
				&cli.StringFlag{Name: "folder", Usage: "folder of the job under its agent, with --agent"},
				&cli.BoolFlag{Name: "steps", Usage: "make a job that runs steps, not a prompt; add them with trebi job step add"},
				&cli.BoolFlag{Name: "validate", Usage: "check the definition; write nothing"},
			},
			Action: runJobCreate,
		},
		{
			Name:      "set",
			Usage:     "replace JOB.md (content via --file or stdin)",
			ArgsUsage: "<name>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "file", Usage: "JOB.md path"},
				&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				ifMatchFlag(),
			},
			Action: runJobSet,
		},
		{
			Name:      "patch",
			Usage:     "patch JOB.md frontmatter fields",
			ArgsUsage: "<name> KEY=VALUE …",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"},
				ifMatchFlag(),
			},
			Action: runJobPatch,
		},
		{
			Name:      "delete",
			Usage:     "delete a job file (JOB.md); --purge removes the folder",
			ArgsUsage: "<name>",
			Flags: []cli.Flag{
				forceFlag("required; deletes the job definition"),
				&cli.BoolFlag{Name: "purge", Usage: "remove the job folder, not only JOB.md"},
				ifMatchFlag(),
			},
			Action: runJobDelete,
		},
		{
			Name:      "schedule",
			Usage:     "set schedule: enable|disable|cron|@every",
			ArgsUsage: "<name> <value>",
			Action:    runJobSchedule,
		},
	}
}

func runJobList(_ context.Context, c *cli.Command) error {
	kind, err := request.ParseJobListKind(c.String("kind"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	archived, err := archivedFilter(c)
	if err != nil {
		return err
	}
	if kind == "agent" {
		return runListAgents(c, client, "jobs", c.Bool("all"))
	}
	active := ""
	if c.IsSet("active") {
		active = strconv.FormatBool(c.Bool("active"))
	}
	path := request.BuildJobsListPath(workspaceFor(c), c.String("search"), c.String("harness"), active, archived)
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	body.Jobs = request.FilterJobsByKindFlag(body.Jobs, kind)
	if c.Bool("schedule") {
		sched, err := client.ScheduleIndex()
		if err != nil {
			return err
		}
		for _, j := range body.Jobs {
			cols := sched[jobScheduleKey(j)]
			j["spec"] = cols.Spec
			j["timezone"] = cols.Timezone
			j["next_due_at"] = cols.Next
			j["last_fired_at"] = cols.Last
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	showKind := kind == "all"
	headers := []string{}
	if showKind {
		headers = append(headers, "Kind")
	}
	headers = append(headers, "Name", "Workspace", "Harness", "Active")
	showArchived := archived != ""
	if showArchived {
		headers = append(headers, "Archived")
	}
	if c.Bool("detailed") {
		headers = append(headers, "Status", "Path")
	}
	if c.Bool("schedule") {
		headers = append(headers, "Spec", "Timezone", "Next", "Last")
	}
	tbl := newTable(w, headers)
	for _, j := range body.Jobs {
		row := table.Row{}
		if showKind {
			row = append(row, dash(mapStr(j, "kind")))
		}
		row = append(row,
			mapStr(j, "name"),
			mapStr(j, "workspace_id", "workspace"),
			dash(mapStr(j, "harness")),
			colorStatus(w, mapStr(j, "active")),
		)
		if showArchived {
			row = append(row, dash(archivedDate(j)))
		}
		if c.Bool("detailed") {
			row = append(row, dash(mapStr(j, "status")), dash(mapStr(j, "path")))
		}
		if c.Bool("schedule") {
			row = append(row,
				dash(mapStr(j, "spec")),
				dash(mapStr(j, "timezone")),
				dash(mapStr(j, "next_due_at")),
				dash(mapStr(j, "last_fired_at")),
			)
		}
		tbl.AppendRow(row)
	}
	renderTable(tbl)
	return nil
}

// JobScheduleCols is the extra job-list columns from GET /v1/schedules.
type JobScheduleCols struct {
	Spec, Timezone, Next, Last string
}

func jobScheduleKey(j map[string]any) string {
	return mapStr(j, "workspace_id", "workspace") + "/" + mapStr(j, "name")
}

func indexSchedules(rows []map[string]any) map[string]JobScheduleCols {
	out := map[string]JobScheduleCols{}
	for _, s := range rows {
		key := mapStr(s, "workspace") + "/" + mapStr(s, "job")
		cur := out[key]
		spec := mapStr(s, "spec")
		if cur.Spec == "" {
			cur.Spec = spec
		} else if spec != "" {
			cur.Spec = cur.Spec + ", " + spec
		}
		tz := mapStr(s, "timezone")
		if cur.Timezone == "" {
			cur.Timezone = tz
		} else if tz != "" && cur.Timezone != tz && !strings.Contains(cur.Timezone, tz) {
			cur.Timezone = cur.Timezone + ", " + tz
		}
		next := mapStr(s, "next_due_at")
		if cur.Next == "" || (next != "" && next < cur.Next) {
			cur.Next = next
		}
		last := mapStr(s, "last_fired_at")
		if last > cur.Last {
			cur.Last = last
		}
		out[key] = cur
	}
	return out
}

func runJobShow(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobGetPath(c.Args().Get(0), workspaceFlag(c))
	var body map[string]any
	if err := client.GetJSON(path, &body); err != nil {
		return err
	}
	return encodeJSON(c, body)
}

// runJobCreate makes a job from flags, from a file, or from stdin. With
// --steps it makes a job that runs steps and has no step yet.
func runJobCreate(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	if c.String("agent") == "" && !strings.Contains(name, "/") {
		return fmt.Errorf("--agent required: a job belongs to an agent (list them with trebi agent ls)")
	}
	spec := request.JobSpec{
		Name: name, Workspace: workspaceFlag(c), Prompt: c.String("prompt"),
		Harness: c.String("harness"), Description: c.String("description"),
		Cron: c.String("cron"), Every: c.String("every"),
		Agent: c.String("agent"), Folder: c.String("folder"),
	}
	steps := c.Bool("steps")
	if steps && (spec.Prompt != "" || spec.Harness != "" || c.String("file") != "" || stdinPiped()) {
		return fmt.Errorf("--steps takes no --prompt, --harness, or --file: a job that runs steps has no prompt; set them on a prompt step")
	}
	switch {
	case steps:
		spec.StepJob = true
	case c.String("file") != "" || stdinPiped():
		read, err := readFileOrStdin(c.String("file"))
		if err != nil {
			return err
		}
		spec.Content = read
	case spec.Prompt == "":
		// A template with no harness lets the daemon apply defaults.command.
		spec.Content = "---\n---\n\nDo the task.\n"
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if c.Bool("validate") {
		var body map[string]any
		if err := client.DoHTTP(spec.BuildValidate(), &body); err != nil {
			return err
		}
		return encodeJSON(c, body)
	}
	if !steps {
		return client.DoHTTP(spec.Build(), nil)
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := client.DoHTTP(spec.Build(), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Created %s (steps, 0 steps). Add a step with trebi job step add.\n", out.Name)
	return nil
}

func runJobSet(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	content, err := readFileOrStdin(c.String("file"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildJobPutMarkdown(name, workspaceFlag(c), content, c.String("if-match")), nil)
}

func runJobPatch(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" || c.NArg() < 2 {
		return fmt.Errorf("usage: trebi job patch <name> KEY=VALUE …")
	}
	fields, err := parseKeyValues(c.Args().Tail())
	if err != nil {
		return err
	}
	patch := make(map[string]any, len(fields))
	for k, v := range fields {
		patch[k] = patchValue(k, v)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildJobPatch(name, workspaceFlag(c), patch, c.String("if-match")), nil)
}

func runJobDelete(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	confirm, err := confirmed(c, "deletes job "+name)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	req := request.BuildJobDelete(name, workspaceFor(c), c.String("if-match"), c.Bool("purge"), confirm)
	if err := client.DoHTTP(req, nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted %s\n", name)
	return nil
}

func runJobPause(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildJobPause(c.Args().Get(0), workspaceFor(c), c.String("if-match"), true), nil)
}

func runJobUnpause(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildJobPause(c.Args().Get(0), workspaceFor(c), c.String("if-match"), false), nil)
}

func runJobArchive(c *cli.Command, archive bool) error {
	verb := "unarchive"
	if archive {
		verb = "archive"
	}
	if c.Args().Len() != 1 {
		return fmt.Errorf("usage: trebi job %s <name>", verb)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	name := c.Args().Get(0)
	if err := client.DoHTTP(request.BuildJobArchive(name, workspaceFlag(c), c.String("if-match"), archive), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "%sd %s\n", verb, name)
	return nil
}

// archivedFilter maps --archived and --include-archived to the archived query.
func archivedFilter(c *cli.Command) (string, error) {
	switch {
	case c.Bool("archived") && c.Bool("include-archived"):
		return "", fmt.Errorf("use --archived or --include-archived, not both")
	case c.Bool("archived"):
		return "true", nil
	case c.Bool("include-archived"):
		return "all", nil
	}
	return "", nil
}

// archivedDate is the day of archived_at in a list row, or "".
func archivedDate(row map[string]any) string {
	day, _, _ := strings.Cut(mapStr(row, "archived_at"), "T")
	return day
}

func runJobRename(_ context.Context, c *cli.Command) error {
	args := c.Args().Slice()
	if len(args) != 2 {
		return fmt.Errorf("usage: trebi job rename <name> <to>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildJobRename(workspaceFlag(c), args[0], args[1]), nil)
}

func runJobMove(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return fmt.Errorf("usage: trebi job move <name> [--agent <name>] [--folder <folder>]")
	}
	m := request.JobMove{DryRun: c.Bool("dry-run")}
	if c.IsSet("agent") {
		agent := c.String("agent")
		if agent == "" {
			return fmt.Errorf("--agent needs a name: a job always belongs to an agent")
		}
		m.Agent = &agent
	}
	if c.IsSet("folder") {
		folder := c.String("folder")
		m.Folder = &folder
	}
	if m.Agent == nil && m.Folder == nil {
		return fmt.Errorf("set --agent or --folder")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		From    string   `json:"from"`
		To      string   `json:"to"`
		Folder  string   `json:"folder"`
		Moved   bool     `json:"moved"`
		Changes []string `json:"changes"`
	}
	var raw json.RawMessage
	if err := client.DoHTTP(request.BuildJobMove(workspaceFlag(c), c.Args().First(), m), &raw); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, raw)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	w := outWriter(c)
	verb := "moved"
	if m.DryRun {
		verb = "would move"
	}
	fmt.Fprintf(w, "%s %s -> %s", verb, out.From, out.To)
	if out.Folder != "" {
		fmt.Fprintf(w, " (folder %s)", out.Folder)
	}
	fmt.Fprintln(w)
	for _, ch := range out.Changes {
		fmt.Fprintf(w, "  - %s\n", ch)
	}
	return nil
}

func runJobValidate(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobValidatePath(c.Args().Get(0), workspaceFlag(c))
	var body map[string]any
	if err := client.PostJSON(path, nil, &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	fmt.Fprintf(outWriter(c), "ok=%v error=%v\n", body["ok"], body["error"])
	issues, _ := body["issues"].([]any)
	if len(issues) == 0 {
		return nil
	}
	tbl := newTable(outWriter(c), []string{"Severity", "Path", "Code", "Message"})
	for _, raw := range issues {
		is, _ := raw.(map[string]any)
		tbl.AppendRow(table.Row{mapStr(is, "severity"), mapStr(is, "path"), mapStr(is, "code"), mapStr(is, "message")})
	}
	renderTable(tbl)
	return nil
}

func runJobSimulate(_ context.Context, c *cli.Command) error {
	if c.NArg() < 1 && c.String("file") == "" {
		return fmt.Errorf("usage: trebi job simulate <name> | --file JOB.md")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	inputs, err := parseInputs(c)
	if err != nil {
		return err
	}
	sim := request.JobSimulate{
		Workspace: workspaceFlag(c), Job: c.Args().Get(0), EventIDs: c.StringSlice("event"),
		Since: c.String("since"), Limit: c.Int("limit"), Preview: c.Bool("preview"),
	}
	if f := c.String("file"); f != "" {
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		sim.Job, sim.Content = "", string(raw)
	}
	sim.RouteID = c.String("route")
	sim.Inputs = inputs
	var body map[string]any
	if err := client.DoHTTP(sim.Build(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	sum, _ := body["summary"].(map[string]any)
	fmt.Fprintf(outWriter(c), "events=%v matched=%v ready=%v\n", sum["events"], sum["matched"], sum["ready"])
	tbl := newTable(outWriter(c), []string{"Event", "Route", "Gate", "Ready", "Missing"})
	results, _ := body["results"].([]any)
	for _, raw := range results {
		res, _ := raw.(map[string]any)
		gate, _ := res["gate"].(map[string]any)
		verdict := "match"
		if gate["matched"] != true {
			verdict = "stop: " + cmp.Or(mapStr(gate, "error"), mapStr(gate, "stage"))
		}
		tbl.AppendRow(table.Row{mapStr(res, "event_id"), dash(mapStr(res, "route_id")), verdict, res["ready"], dash(joinAny(res["missing"]))})
	}
	renderTable(tbl)
	return nil
}

// runJobUsage answers `trebi job usage <name>`. With --json it passes the
// body of the API through unchanged.
func runJobUsage(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job usage <name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	path := request.BuildJobUsagePath(name, workspaceFlag(c), c.Int("runs"))
	if c.Bool("json") {
		var raw json.RawMessage
		if err := client.GetJSON(path, &raw); err != nil {
			return err
		}
		return encodeJSON(c, raw)
	}
	var u runs.JobUsage
	if err := client.GetJSON(path, &u); err != nil {
		return err
	}
	return renderJobUsage(outWriter(c), &u)
}

// renderJobUsage writes the skills, the connectors, and the tools that the
// last runs of a job used, one table each, and one line for each hint.
func renderJobUsage(w io.Writer, u *runs.JobUsage) error {
	count := func(n int, noun string) string {
		if n == 1 {
			return "1 " + noun
		}
		return fmt.Sprintf("%d %ss", n, noun)
	}
	if u.Runs == 0 {
		fmt.Fprintln(w, "No runs yet.")
	} else {
		since := ""
		if u.Since != nil {
			since = u.Since.Format(time.RFC3339)
		}
		fmt.Fprintf(w, "%s since %s\n", count(u.Runs, "run"), since)
	}
	list := func(kind string, items []runs.UsageItem) {
		if len(items) == 0 {
			fmt.Fprintf(w, "%ss: none\n", kind)
			return
		}
		tbl := newTable(w, []string{kind, "Given", "Used", "Calls"})
		for _, item := range items {
			tbl.AppendRow(table.Row{item.Name, item.GivenRuns, item.UsedRuns, item.Calls})
		}
		renderTable(tbl)
	}
	list("Skill", u.Skills)
	list("Connector", u.Connectors)
	list("Tool", u.Tools)
	if u.BasicTools > 0 {
		fmt.Fprintf(w, "and %s\n", count(u.BasicTools, "basic tool"))
	}
	for _, h := range u.Hints {
		fmt.Fprintln(w, "Hint: "+jobHintWords(h, u))
	}
	return nil
}

// jobHintWords writes one hint of the job usage in plain words.
func jobHintWords(h runs.UsageHint, u *runs.JobUsage) string {
	switch h.Kind {
	case runs.HintUnusedConnector:
		// The name of a connector is its id. A person reads its title.
		name := h.Name
		if i := slices.IndexFunc(u.Connectors, func(c runs.UsageItem) bool { return c.Name == h.Name }); i >= 0 {
			name = cmp.Or(u.Connectors[i].Title, u.Connectors[i].Slug, h.Name)
		}
		return fmt.Sprintf("%s was not used in %d runs.", name, h.GivenRuns)
	case runs.HintUnusedSkill:
		return fmt.Sprintf("The skill %s was given in %d runs, but no run read it.", h.Name, h.GivenRuns)
	case runs.HintSkillRarelyRead:
		return fmt.Sprintf("%s ran in %d runs, but its skill %s was read in %d of them.", h.Tool, h.ToolRuns, h.Name, h.UsedRuns)
	}
	return string(h.Kind) + ": " + h.Name
}

func jobMemoryOwner() memoryOwner {
	return memoryOwner{
		noun: "job",
		resolve: func(c *cli.Command) (*APIClient, string, string, error) {
			client, err := clientFor(c)
			if err != nil {
				return nil, "", "", err
			}
			return client, c.Args().Get(0), workspaceFor(c), nil
		},
		root: request.JobMemory,
	}
}

func runJobSchedule(_ context.Context, c *cli.Command) error {
	if c.NArg() < 2 {
		return fmt.Errorf("usage: trebi job schedule <name> <enable|disable|cron|@every …>")
	}
	name := c.Args().Get(0)
	value := strings.Join(c.Args().Tail(), " ")
	ws := workspaceFor(c)
	plan, err := request.PlanJobSchedule(name, ws, value)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if plan.Mode != "put_markdown" {
		if err := client.DoHTTP(plan.HTTP, nil); err != nil {
			return err
		}
		fmt.Fprintf(outWriter(c), "schedule %s: %s\n", name, plan.Mode)
		return nil
	}
	// GET markdown → rewrite triggers → PUT
	var got map[string]any
	if err := client.GetJSON(request.BuildJobGetPath(name, ws), &got); err != nil {
		return err
	}
	md := mapStr(got, "markdown")
	if md == "" {
		return fmt.Errorf("job has no markdown payload")
	}
	newMD, err := request.ApplyScheduleMarkdown(md, value)
	if err != nil {
		return err
	}
	req := request.BuildJobPutMarkdown(name, ws, newMD, mapStr(got, "hash"))
	if err := client.DoHTTP(req, nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "schedule set: %s → %s\n", name, value)
	return nil
}

func runJobStatus(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws := workspaceFlag(c)
	var job map[string]any
	if err := client.GetJSON(request.BuildJobGetPath(name, ws), &job); err != nil {
		return err
	}
	path := request.RunsQuery{Job: name, Workspace: ws, Kind: "job", Limit: 5}.Path()
	var runsBody struct {
		Runs []map[string]any `json:"runs"`
	}
	_ = client.GetJSON(path, &runsBody) // job status remains useful when history is unavailable
	out := map[string]any{"job": job, "recent_runs": runsBody.Runs}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Name:      %s\n", mapStr(job, "name"))
	fmt.Fprintf(w, "Workspace: %s\n", mapStr(job, "workspace", "workspace_id"))
	harness := mapStr(job, "resolved_harness", "harness")
	if mapStr(job, "harness_source") == "agent" {
		harness += " (from the agent)"
	}
	fmt.Fprintf(w, "Harness:   %s\n", harness)
	fmt.Fprintf(w, "Active:    %v\n", job["active"])
	if h, ok := job["handoff"].(map[string]any); ok {
		state, source := "off", "default"
		if h["allowed"] == true {
			state = "on"
		}
		if h["setting"] != nil {
			source = "set"
		}
		fmt.Fprintf(w, "Pass work to agents: %s (%s)\n", state, source)
	}
	fmt.Fprintf(w, "Path:      %s\n", mapStr(job, "path"))
	if len(runsBody.Runs) > 0 {
		r := runsBody.Runs[0]
		fmt.Fprintf(w, "Last run:  %s  status=%s\n", mapStr(r, "id"), mapStr(r, "status"))
	}
	return nil
}

func runJobTail(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws := workspaceFor(c)
	path := request.RunsQuery{Job: name, Workspace: ws, Kind: "job", Limit: 1}.Path()
	var runsBody struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := client.GetJSON(path, &runsBody); err != nil {
		return err
	}
	if len(runsBody.Runs) == 0 {
		return fmt.Errorf("no runs for job %q", name)
	}
	id := mapStr(runsBody.Runs[0], "id")
	text, err := client.RunLogText(id)
	if err != nil {
		return err
	}
	lines := strings.Split(text, "\n")
	n := c.Int("lines")
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	fmt.Fprint(outWriter(c), out)
	if len(out) > 0 && !strings.HasSuffix(out, "\n") {
		fmt.Fprintln(outWriter(c))
	}
	return nil
}

// structuredPatchKeys take a YAML value, so contacts=[admins] sends a list,
// memory=true sends a bool, and null removes the key. Valid JSON is valid
// YAML. Every other key stays text, so title=yes stays "yes".
var structuredPatchKeys = map[string]bool{ //nolint:gochecknoglobals // static key set, never mutated
	"alerts": true, "notify": true, "env_file": true, "keep_runs": true, "related": true, "backup": true,
	"contacts": true, "contacts_other": true, "admins": true, "people": true, "team.handoff": true,
	"triggers": true, "inputs": true, "outputs": true, "connectors": true, "memory": true, "disabled": true,
}

// patchValue decodes the value of a structured key as YAML. A value that does
// not decode stays a string, so the daemon gives the validation error. Only
// the text null or ~ removes a key: an empty value or a comment stays text.
func patchValue(key, v string) any {
	if !structuredPatchKeys[key] {
		return v
	}
	var out any
	if yaml.Unmarshal([]byte(v), &out) != nil {
		return v
	}
	if out == nil && v != "null" && v != "~" {
		return v
	}
	return jsonSafe(out)
}

// jsonSafe turns YAML maps with non-string keys into map[string]any, so that
// encoding/json can marshal the value.
func jsonSafe(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = jsonSafe(e)
		}
		return t
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[fmt.Sprint(k)] = jsonSafe(e)
		}
		return out
	case []any:
		for i, e := range t {
			t[i] = jsonSafe(e)
		}
		return t
	}
	return v
}
