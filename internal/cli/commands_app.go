package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	atb "github.com/trebi-ai/agent-toolbed"
	"github.com/urfave/cli/v3"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/toolbed"
)

// toolRunner runs a tool of an app for `trebi app tool`: it starts argv with env, writes the stdout of the tool to out, and gives the exit code of the tool. ctx is the context of the command.
type toolRunner func(ctx context.Context, argv, env []string, out io.Writer) (exitCode int, err error)

// exactTools installs one version of a tool. *toolbed.Service implements it.
type exactTools interface {
	Exact(ctx context.Context, e atb.Exact, install bool) (string, error)
}

// appCommand is the `trebi app` group. run starts a tool of an app for `trebi app tool`; nil starts the tool as a child process. tools gives the Bun of `trebi app check` and `trebi app upgrade`; nil is toolbed. browser is the browser of the render step; nil is the browser of this machine.
func appCommand(run toolRunner, tools exactTools, browser func() (apps.Inspector, error)) *cli.Command { //nolint:funlen // static command table
	ws := func() cli.Flag {
		return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Sources: cli.EnvVars("TREBI_WORKSPACE"), Usage: "workspace id or name, to find an app by its name"}
	}
	jsonFlag := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "emit JSON"} }
	return &cli.Command{
		Name:  "app",
		Usage: "make a new app; check an app before its save; list, read, and control the apps of this machine; run a tool of an app",
		Commands: []*cli.Command{
			{
				Name:      "check",
				ArgsUsage: "[dir]",
				Usage:     "run the checks of a save on the bundle in a folder, in place; needs no daemon; the exit code is 1 when a step fails",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "the name of the app; the default is the name of the folder"},
					&cli.BoolFlag{Name: "fix", Usage: "format the code and build the page with the program of Trebi, then run the checks"},
					&cli.BoolFlag{Name: "no-render", Usage: "do not open the pages in a browser"},
					&cli.StringFlag{Name: "shots", Usage: "the folder for the screenshots; the default is a new temporary folder"},
					&cli.BoolFlag{Name: "json", Usage: "emit the report as JSON"},
				},
				Action: func(ctx context.Context, c *cli.Command) error { return runAppCheck(ctx, c, tools, browser) },
			},
			{
				Name:      "spec",
				ArgsUsage: "[dir]",
				Usage:     "write api.json from the routes that the service of an app lists; needs no daemon",
				Flags:     []cli.Flag{jsonFlag()},
				Action:    func(ctx context.Context, c *cli.Command) error { return runAppSpec(ctx, c, tools) },
			},
			{
				Name:      "new",
				ArgsUsage: "<name>",
				Usage:     "write a new app into a folder: records and a page, and with --level code or service also code with tests; the app passes the check of a save as it is; needs no daemon; the folder is ./<name> when --dir is not set",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "dir", Usage: "the folder to write the app into"},
					&cli.StringFlag{Name: "title", Usage: "the title of the app; the default comes from the name"},
					&cli.StringFlag{Name: "description", Usage: "the description of the app"},
					&cli.StringFlag{Name: "level", Value: string(apps.ScaffoldRecords), Usage: "records (records and a page, no code), code (also a tool), or service (also a service with an API)"},
					&cli.BoolFlag{Name: "service", Usage: "the short form of --level service"},
					&cli.BoolFlag{Name: "chat", Usage: "add a chat about the records; only for the level records"},
					&cli.StringFlag{Name: "color", Usage: "the color of the app: a color name, or #rrggbb"},
					&cli.StringFlag{Name: "icon", Usage: "the icon name of the app"},
					&cli.StringFlag{Name: "short-name", Usage: "the name under the Home Screen icon, at most 12 characters"},
					jsonFlag(),
				},
				Action: func(ctx context.Context, c *cli.Command) error { return runAppNew(ctx, c, tools) },
			},
			{
				Name:      "upgrade",
				ArgsUsage: "[dir]",
				Usage:     "replace the folder trebi-app/ of an app with the version of this Trebi, and update the lock file; needs no daemon",
				Flags:     []cli.Flag{jsonFlag()},
				Action:    func(ctx context.Context, c *cli.Command) error { return runAppUpgrade(ctx, c, tools) },
			},
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Usage:   "list the apps of this machine, by name",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "cursor", Usage: "the cursor of the next page, as the last page printed it"},
					limitFlag(),
					jsonFlag(),
				},
				Action: runAppList,
			},
			{
				Name:      "show",
				ArgsUsage: "<app>",
				Usage:     "show one app: its level, its state, its address, its tools, its service, and the agents that use it",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppShow,
			},
			{
				Name:  "tool",
				Usage: "run a tool of an app with its data, its secrets, and its access; the output is the output of the tool, and the exit code is its exit code; the flags after <tool> go to the tool; Trebi records the run in the activity of the app",
				// Everything after the command goes to the tool: its flags are not the flags of trebi.
				SkipFlagParsing: true,
				ArgsUsage:       "<app> <tool> [args...]",
				Action:          func(ctx context.Context, c *cli.Command) error { return runAppTool(ctx, c, run) },
			},
			{
				Name:      "notify",
				ArgsUsage: "<app>",
				Usage:     "send a notice of an app, to test it",
				Flags: []cli.Flag{ws(),
					&cli.StringSliceFlag{Name: "to", Required: true, Usage: "owner, admins, members, everyone, or a person name"},
					&cli.StringFlag{Name: "title", Required: true, Usage: "title of the notice"},
					&cli.StringFlag{Name: "body", Usage: "text of the notice"},
				},
				Action: runAppNotify,
			},
			{
				Name:  "schedule",
				Usage: "run a schedule of an app",
				Commands: []*cli.Command{{
					Name:      "run",
					ArgsUsage: "<app> <name>",
					Usage:     "run one schedule of an app now, to test it",
					Flags:     []cli.Flag{ws()},
					Action:    runAppScheduleRun,
				}},
			},
			{
				Name:      "reminders",
				ArgsUsage: "<app>",
				Usage:     "show the reminders of an app that wait",
				Flags:     []cli.Flag{ws(), &cli.IntFlag{Name: "limit", Usage: "the most reminders to show (default 50)"}, jsonFlag()},
				Action:    runAppReminders,
			},
			{
				Name:      "agents",
				ArgsUsage: "<app>",
				Usage:     "show the agents that use an app; --add and --remove change that list, and the owner agent always stays; a person and the assistant can change it, a run cannot",
				Flags: []cli.Flag{
					ws(),
					&cli.StringSliceFlag{Name: "add", Usage: "add an agent to the app"},
					&cli.StringSliceFlag{Name: "remove", Usage: "remove an agent from the app"},
					jsonFlag(),
				},
				Action: runAppAgents,
			},
			{
				Name:      "people",
				ArgsUsage: "<app>",
				Usage:     "show who can open an app; --everyone opens it for the workspace, --add and --remove change the selected people, and an admin can always open it; a run cannot change it",
				Flags: []cli.Flag{
					ws(),
					&cli.BoolFlag{Name: "everyone", Usage: "everyone in the workspace can open the app"},
					&cli.StringSliceFlag{Name: "add", Usage: "add a person; only the selected people can then open the app"},
					&cli.StringSliceFlag{Name: "remove", Usage: "remove a person from the selected people"},
					jsonFlag(),
				},
				Action: runAppPeople,
			},
			{
				Name:      "guest-password",
				ArgsUsage: "<app>",
				Usage:     "set or remove the password of an app for people outside the workspace, who can only read; each guest is then signed out; the assistant cannot set one",
				Flags:     append(passwordFlags(), ws(), &cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the removal"}, jsonFlag()),
				Action:    runAppGuestPassword,
			},
			{
				Name:      "pull",
				ArgsUsage: "<app>[@version]",
				Usage:     "write the files of a version of an app into a folder, to change them there; the folder is ./<name> when --dir is not set",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "dir", Usage: "the folder to write the files into"},
					forceFlag("write over the files that are in the folder"),
				},
				Action: runAppPull,
			},
			{
				Name:      "start",
				ArgsUsage: "<app>",
				Usage:     "start the service of an app; a person and the assistant can, a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppControl("start"),
			},
			{
				Name:      "stop",
				ArgsUsage: "<app>",
				Usage:     "stop the service of an app; the stop stays across a restart of Trebi; a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppControl("stop"),
			},
			{
				Name:      "restart",
				ArgsUsage: "<app>",
				Usage:     "stop the service of an app and start it again; a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppControl("restart"),
			},
			{
				Name:      "allow",
				ArgsUsage: "<app>",
				Usage:     "allow what an app asks for, after Trebi asks you in the Inbox: its service, the private network, its secrets, the AI, and its connections; a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppDecide(true),
			},
			{
				Name:      "deny",
				ArgsUsage: "<app>",
				Usage:     "deny what an app asks for; the app stays stopped; a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppDecide(false),
			},
			{
				Name:      "review",
				ArgsUsage: "<app>",
				Usage:     "ask a second AI to look for security problems in a version of an app; it lowers the risk and proves nothing; a run cannot",
				Flags: []cli.Flag{ws(), jsonFlag(),
					&cli.BoolFlag{Name: "full", Usage: "make all checks, as a cloud link needs; without it, the review is short"},
					&cli.IntFlag{Name: "version", Usage: "the version to review; the default is the newest version"},
					&cli.BoolFlag{Name: "wait", Usage: "wait for the end and print what it found; the exit code is 1 when the review did not pass"}},
				Action: runAppReview,
			},
			{
				Name:      "reviews",
				ArgsUsage: "<app>",
				Usage:     "list the security reviews of an app, newest first",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppReviews,
			},
			appLogsCommand(ws),
			appRecordsCommand(ws),
			{Name: "ops", ArgsUsage: "<app> [query]", Usage: "list what an app can do", Action: runAppOps,
				Flags: []cli.Flag{&cli.BoolFlag{Name: "all", Usage: "show each endpoint, also those that only the page of the app uses"},
					&cli.StringFlag{Name: "kind", Usage: "record, api, or tool"},
					&cli.StringFlag{Name: "cursor", Usage: "the cursor of the next page"}, ws(), jsonFlag()}},
			{Name: "call", ArgsUsage: "<app> <op>", Usage: "run one thing that an app can do", Action: runAppCall, DisableSliceFlagSeparator: true,
				Flags: []cli.Flag{&cli.StringFlag{Name: "input", Usage: "the input as one JSON object"},
					&cli.StringSliceFlag{Name: "set", Usage: "a value of the input, k=v; v is read as JSON, or else as text"},
					&cli.BoolFlag{Name: "yes", Usage: "allow an operation that deletes data"}, ws(), jsonFlag()}},
			{
				Name:  "file",
				Usage: "keep and read the files and photos of an app",
				Commands: []*cli.Command{
					{Name: "put", ArgsUsage: "<app> <type> <field> <path>", Usage: "keep a file for a field, and print the path for the record",
						Flags: []cli.Flag{ws(), jsonFlag()}, Action: runAppFilePut},
					{Name: "get", ArgsUsage: "<app> <path>", Usage: "read a stored file",
						Flags: []cli.Flag{ws(), &cli.StringFlag{Name: "out", Usage: "the file to write; without it, the bytes go to the output"}}, Action: runAppFileGet},
				},
			},
			{
				Name:      "export",
				ArgsUsage: "<app> <type>",
				Usage:     "write all records of one type as CSV, JSON, or NDJSON",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "format", Value: string(apps.ExportCSV), Usage: "csv, json, or ndjson"},
					&cli.BoolFlag{Name: "labels", Usage: "name the CSV columns with the field labels"},
					&cli.StringFlag{Name: "out", Usage: "the file to write; without it, the records go to the output"},
					asFlag(),
				},
				Action: runAppExport,
			},
			{
				Name:      "design",
				ArgsUsage: "<app>",
				Usage:     "show the look of an app and where each part comes from; a flag changes that part, with no new version; an empty value goes back to the look of the app",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "color", Usage: "a color name, or #rrggbb"},
					&cli.StringFlag{Name: "icon", Usage: "an icon name"},
					&cli.StringFlag{Name: "name", Usage: "the short name, at most 12 characters"},
					&cli.StringFlag{Name: "theme", Usage: "auto, light, or dark"},
					&cli.BoolFlag{Name: "reset", Usage: "go back to the look of the app"},
					jsonFlag(),
				},
				Action: runAppDesign,
			},
			{
				Name:   "design-options",
				Usage:  "list the colors and the icons that a look can use",
				Flags:  []cli.Flag{jsonFlag()},
				Action: runAppDesignOptions,
			},
			{
				Name:      "shots",
				ArgsUsage: "<app>",
				Usage:     "write the screenshots of the render check of an app, and show its findings",
				Flags: []cli.Flag{
					ws(),
					&cli.IntFlag{Name: "version", Usage: "the version; the default is the current version"},
					&cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "the folder for the screenshots; the default is a new temporary folder"},
					jsonFlag(),
				},
				Action: runAppShots,
			},
			{
				Name:      "data",
				ArgsUsage: "<app> [path]",
				Usage:     "list the data folder of an app, or write one of its files to the output or to --out",
				Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "write the file to this path"}, jsonFlag()},
				Action:    runAppData,
			},
			{
				Name:  "network",
				Usage: "show the private network for the apps; --on puts the apps on it and --off takes them off; a run cannot",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "on", Usage: "put the apps on the private network"},
					&cli.BoolFlag{Name: "off", Usage: "take the apps off the private network"},
					jsonFlag(),
				},
				Action: runAppNetwork,
			},
			{
				Name:      "restore",
				ArgsUsage: "<app> <version>",
				Usage:     "go back to a version: its files become a new version, and the data of the app does not change; the owner agent can, another run cannot",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "force", Usage: "go back although the version fails its check on the current data"}, jsonFlag()},
				Action:    runAppRestore,
			},
			{
				Name:      "points",
				ArgsUsage: "<app>",
				Usage:     "list the restore points of the data of an app, newest first",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppPoints,
				Commands: []*cli.Command{
					{Name: "take", ArgsUsage: "<app>", Usage: "make a restore point now; a run cannot", Flags: []cli.Flag{ws(), jsonFlag()}, Action: runAppPointTake},
					{
						Name:      "restore",
						ArgsUsage: "<app> <point>",
						Usage:     "put the data of a restore point back; the data of now stays as a new point; a run cannot",
						Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the restore"}, jsonFlag()},
						Action:    runAppPointRestore,
					},
				},
			},
			{
				Name:      "rename",
				ArgsUsage: "<app> <new-name>",
				Usage:     "change the name of an app: its address /apps/<name>/, its skill, and its tool command change; the data stays; a person and the assistant can, a run cannot",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppRename,
			},
			{
				Name:      "activity",
				ArgsUsage: "<app>",
				Usage:     "list what happened to an app, newest first",
				Flags: []cli.Flag{
					ws(),
					limitFlag(),
					&cli.StringFlag{Name: "before", Usage: "the time of the last row of the page before, in RFC 3339"},
					jsonFlag(),
				},
				Action: runAppActivity,
			},
			{
				Name:      "chats",
				ArgsUsage: "<app>",
				Usage:     "list the chat threads of an app, newest first; a run cannot",
				Flags: []cli.Flag{ws(), &cli.StringFlag{Name: "viewer", Usage: "only the threads of this person, of guest, or of owner"},
					limitFlag(), &cli.StringFlag{Name: "cursor", Usage: "the cursor of the next page"}, jsonFlag()},
				Action: runAppChats,
				Commands: []*cli.Command{{
					Name:      "delete",
					ArgsUsage: "<app> <thread>",
					Usage:     "delete one chat thread with its messages; a run cannot",
					Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the delete"}},
					Action:    runAppChatDelete,
				}},
			},
		},
	}
}

func runAppOps(_ context.Context, c *cli.Command) error {
	usage := "ops <app> [query]"
	if c.Args().Len() < 1 {
		return errors.New("usage: trebi app " + usage)
	}
	all := c.Bool("all")
	if all && (c.Args().Len() > 1 || c.IsSet("kind") || c.IsSet("cursor")) {
		return errors.New("usage: trebi app ops <app> --all, with no query, --kind, or --cursor")
	}
	a, err := appRef(c, usage)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	req := getRequest(a.OperationsPath(strings.Join(c.Args().Tail(), " "), c.String("kind"), c.String("cursor")))
	if all {
		req = getRequest(a.EndpointsPath())
	}
	type page struct {
		Items []apps.Operation `json:"items"`
		Next  string           `json:"next_cursor"`
	}
	return recordReply(c, client, req, func(out page) {
		w := outWriter(c)
		tbl := newTable(w, []string{"ID", "Effect", "Title", "Note"})
		for _, op := range out.Items {
			note := ""
			switch {
			case op.Hidden != "":
				note = "only the page: " + op.Hidden
			case len(op.Missing) > 0:
				note = "missing: " + strings.Join(op.Missing, ", ")
			}
			tbl.AppendRow(table.Row{op.ID, op.Effect, op.Title, note})
		}
		renderTable(tbl)
		if out.Next != "" {
			fmt.Fprintf(w, "next: --cursor %s\n", out.Next)
		}
	})
}

func runAppCall(_ context.Context, c *cli.Command) error {
	usage := "call <app> <op>"
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi app " + usage)
	}
	a, err := appRef(c, usage)
	if err != nil {
		return err
	}
	input := map[string]json.RawMessage{}
	if s := c.String("input"); s != "" {
		if err := json.Unmarshal([]byte(s), &input); err != nil || input == nil {
			return errors.New("--input takes one JSON object")
		}
	}
	for _, kv := range c.StringSlice("set") {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return fmt.Errorf("--set %q is not k=v", kv)
		}
		raw := json.RawMessage(value)
		if !json.Valid(raw) {
			raw, _ = json.Marshal(value) // a string marshals
		}
		input[name] = raw
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	type reply struct {
		Output json.RawMessage `json:"output"`
	}
	err = recordReply(c, client, a.OperationCall(c.Args().Get(1), body, c.Bool("yes")), func(out reply) {
		var b bytes.Buffer
		_ = json.Indent(&b, out.Output, "", "  ") // the reply parsed
		fmt.Fprintln(outWriter(c), b.String())
	})
	var se *StatusError
	if errors.As(err, &se) && bytes.Contains(se.Body, []byte(`"confirm_required":true`)) {
		return fmt.Errorf("%w; give --yes once the user agrees", err)
	}
	return err
}

// appRecordsCommand is the `trebi app records` group.
func appRecordsCommand(ws func() cli.Flag) *cli.Command {
	sub := func(name, args, usage string, action cli.ActionFunc, flags ...cli.Flag) *cli.Command {
		return &cli.Command{Name: name, ArgsUsage: args, Usage: usage, Action: action, DisableSliceFlagSeparator: true,
			Flags: append(flags, ws(), asFlag(), &cli.BoolFlag{Name: "json", Usage: "emit JSON"})}
	}
	where := func() cli.Flag {
		return &cli.StringSliceFlag{Name: "where", Usage: "a filter, field:op:value; give it again to add one"}
	}
	set := func() cli.Flag {
		return &cli.StringSliceFlag{Name: "set", Usage: "a value, field=value"}
	}
	fields := func() cli.Flag { return &cli.StringFlag{Name: "fields", Usage: "the values as one JSON object"} }
	rev := func() cli.Flag {
		return &cli.Int64Flag{Name: "if-revision", Usage: "fail when the record is not at this revision"}
	}
	return &cli.Command{
		Name:  "records",
		Usage: "read and write the records of an app",
		Commands: []*cli.Command{
			sub("types", "<app>", "list the record types of an app with their fields", runAppRecordTypes),
			sub("list", "<app> <type>", "list records", runAppRecordList, where(),
				&cli.StringFlag{Name: "q", Aliases: []string{"query"}, Usage: "a text in the text fields"},
				&cli.StringFlag{Name: "sort", Usage: "fields split by commas; -field sorts from high to low"},
				limitFlag(), &cli.StringFlag{Name: "cursor", Usage: "the cursor of the next page"},
				&cli.BoolFlag{Name: "count", Usage: "also count all records that match"}),
			sub("get", "<app> <type> <id>", "show one record", runAppRecordGet),
			sub("add", "<app> <type>", "add a record", runAppRecordAdd, set(), fields(), &cli.StringFlag{Name: "id", Usage: "your own id for the record"}),
			sub("change", "<app> <type> <id>", "change a record; a field that you do not give stays", runAppRecordChange,
				set(), &cli.StringSliceFlag{Name: "clear", Usage: "remove the value of a field"}, fields(), rev()),
			sub("remove", "<app> <type> <id>", "remove a record", runAppRecordRemove, rev()),
			sub("aggregate", "<app> <type>", "show totals of records in groups", runAppRecordAggregate, where(),
				&cli.StringSliceFlag{Name: "group", Usage: "a field, or field:day|week|month|year; at most 2"},
				&cli.StringSliceFlag{Name: "measure", Usage: "count, sum(f), avg(f), min(f), or max(f)"},
				&cli.StringFlag{Name: "q", Usage: "a text in the text fields"}, limitFlag()),
		},
	}
}

func asFlag() cli.Flag {
	return &cli.StringFlag{Name: "as", Usage: "the person for whom you act, when each person has their own records"}
}

// recordArgs reads <app> <type>, and <id> when n is 3, and gives the client.
func recordArgs(c *cli.Command, n int) (request.AppRef, *APIClient, error) {
	usage := "records " + c.Name + " <app> <type>"
	if n == 3 {
		usage += " <id>"
	}
	if c.Args().Len() != n {
		return request.AppRef{}, nil, fmt.Errorf("usage: trebi app %s", usage)
	}
	a, err := appRef(c, usage)
	if err != nil {
		return a, nil, err
	}
	a.As = c.String("as")
	client, err := clientFor(c)
	return a, client, err
}

// recordReply sends req, then prints the reply as JSON, or else with show.
func recordReply[T any](c *cli.Command, client *APIClient, req request.HTTPRequest, show func(T)) error {
	var raw json.RawMessage
	if err := client.DoHTTP(req, &raw); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, raw)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	show(out)
	return nil
}

func getRequest(path string) request.HTTPRequest {
	return request.HTTPRequest{Method: "GET", Path: path}
}

func runAppRecordTypes(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return errors.New("usage: trebi app records types <app>")
	}
	a, err := appRef(c, "records types <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return recordReply(c, client, getRequest(a.RecordTypesPath()), func(out core.RecordTypes) {
		tbl := newTable(outWriter(c), []string{"Type", "Records", "Fields"})
		for _, t := range out.Types {
			names := make([]string, len(t.Fields))
			for i, f := range t.Fields {
				names[i] = f.Name + " (" + f.Type + ")"
			}
			tbl.AppendRow(table.Row{t.Name, t.Count, strings.Join(names, ", ")})
		}
		renderTable(tbl)
	})
}

func runAppRecordList(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 2)
	if err != nil {
		return err
	}
	typ := c.Args().Get(1)
	req := getRequest(a.RecordListPath(typ, request.RecordQuery{Where: c.StringSlice("where"), Q: c.String("q"), Sort: c.String("sort"),
		Cursor: c.String("cursor"), Limit: c.Int("limit"), Count: c.Bool("count")}))
	// A record holds its fields by name, so the columns follow the order of the type.
	var columns []string
	if !c.Bool("json") {
		var types core.RecordTypes
		if err := client.GetJSON(a.RecordTypesPath(), &types); err != nil {
			return err
		}
		for _, t := range types.Types {
			if t.Name != typ {
				continue
			}
			for _, f := range t.Fields[:min(len(t.Fields), 5)] {
				columns = append(columns, f.Name)
			}
		}
	}
	return recordReply(c, client, req, func(page core.RecordPage) {
		w := outWriter(c)
		tbl := newTable(w, append([]string{"ID", "Title"}, columns...))
		for _, item := range page.Items {
			row := table.Row{item.ID, item.Title}
			for _, name := range columns {
				row = append(row, recordText(item.Fields[name]))
			}
			tbl.AppendRow(row)
		}
		renderTable(tbl)
		if page.Total != nil {
			fmt.Fprintf(w, "total: %d\n", *page.Total)
		}
		if page.NextCursor != "" {
			fmt.Fprintf(w, "next: --cursor %s\n", page.NextCursor)
		}
	})
}

// recordText is a value of a record as a table shows it: a text without quotes, and nothing for no value.
func recordText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func printRecord(c *cli.Command) func(core.RecordItem) {
	return func(item core.RecordItem) {
		tbl := newTable(outWriter(c), []string{"Field", "Value"})
		tbl.AppendRow(table.Row{"id", item.ID})
		tbl.AppendRow(table.Row{"revision", item.Revision})
		for _, name := range slices.Sorted(maps.Keys(item.Fields)) {
			tbl.AppendRow(table.Row{name, recordText(item.Fields[name])})
		}
		renderTable(tbl)
	}
}

func runAppRecordGet(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 3)
	if err != nil {
		return err
	}
	return recordReply(c, client, getRequest(a.RecordGetPath(c.Args().Get(1), c.Args().Get(2))), printRecord(c))
}

// recordFields joins --fields, --set, and --clear. A --set sends the text form, which the daemon reads.
func recordFields(c *cli.Command) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if s := c.String("fields"); s != "" {
		if err := json.Unmarshal([]byte(s), &out); err != nil || out == nil {
			return nil, errors.New("--fields takes one JSON object")
		}
	}
	for _, kv := range c.StringSlice("set") {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf("--set %q is not field=value", kv)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		out[name] = raw
	}
	for _, name := range c.StringSlice("clear") {
		out[name] = json.RawMessage("null")
	}
	return out, nil
}

// ifRevision is --if-revision, or nil when it is not set.
func ifRevision(c *cli.Command) *int64 {
	if !c.IsSet("if-revision") {
		return nil
	}
	n := c.Int64("if-revision")
	return &n
}

func runAppRecordAdd(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 2)
	if err != nil {
		return err
	}
	fields, err := recordFields(c)
	if err != nil {
		return err
	}
	return recordReply(c, client, a.RecordAdd(c.Args().Get(1), core.RecordWrite{Fields: fields, ID: c.String("id")}), printRecord(c))
}

func runAppRecordChange(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 3)
	if err != nil {
		return err
	}
	fields, err := recordFields(c)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return errors.New("give a value with --set, --clear, or --fields")
	}
	return recordReply(c, client, a.RecordChange(c.Args().Get(1), c.Args().Get(2), core.RecordWrite{Fields: fields, IfRevision: ifRevision(c)}), printRecord(c))
}

func runAppRecordRemove(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 3)
	if err != nil {
		return err
	}
	return recordReply(c, client, a.RecordRemove(c.Args().Get(1), c.Args().Get(2), ifRevision(c)), func(out core.RecordRemoved) {
		fmt.Fprintf(outWriter(c), "removed %s\n", out.ID)
	})
}

func runAppRecordAggregate(_ context.Context, c *cli.Command) error {
	a, client, err := recordArgs(c, 2)
	if err != nil {
		return err
	}
	q := request.RecordAggQuery{Where: c.StringSlice("where"), Group: c.StringSlice("group"), Measure: c.StringSlice("measure"),
		Q: c.String("q"), Limit: c.Int("limit")}
	return recordReply(c, client, getRequest(a.RecordAggregatePath(c.Args().Get(1), q)), func(out core.RecordAggregate) {
		var keys []string
		for _, g := range q.Group {
			field, _, _ := strings.Cut(g, ":")
			keys = append(keys, field)
		}
		tbl := newTable(outWriter(c), append(slices.Clone(keys), q.Measure...))
		for _, g := range out.Groups {
			row := table.Row{}
			for _, k := range keys {
				row = append(row, recordText(g.Key[k]))
			}
			for _, m := range q.Measure {
				row = append(row, recordText(g.Values[m]))
			}
			tbl.AppendRow(row)
		}
		renderTable(tbl)
		if out.Truncated {
			fmt.Fprintln(outWriter(c), "more groups: raise --limit")
		}
	})
}

// appControls maps a control of the service to the request of its route.
var appControls = map[string]func(request.AppRef) request.HTTPRequest{ //nolint:gochecknoglobals // static table, never mutated
	"start":   request.AppRef.Start,
	"stop":    request.AppRef.Stop,
	"restart": request.AppRef.Restart,
}

// runAppCheck is `trebi app check`. It reads the app description of a folder and runs the checks of a save there, in place. The command needs no daemon. The exit code is 1 when a step fails.
func runAppCheck(ctx context.Context, c *cli.Command, tools exactTools, browser func() (apps.Inspector, error)) error {
	if c.Args().Len() > 1 {
		return fmt.Errorf("usage: trebi app check [dir] [--name NAME] [--fix] [--no-render] [--shots DIR] [--json]")
	}
	dir, name, m, err := appCheckTarget(c)
	if err != nil {
		return err
	}
	// The probe of a check reads no store, no secret, and no token.
	opts, run, err := appRender(c, browser)
	if err != nil {
		return err
	}
	if run.Out != "" && c.String("shots") == "" {
		defer func() { _ = os.Remove(run.Out) }() // only an empty folder goes
	}
	checker := appChecker(tools, opts)
	if c.Bool("fix") {
		fixed, err := checker.Fix(ctx, dir, m)
		if err != nil {
			return err
		}
		// The JSON form holds the report only.
		if !c.Bool("json") {
			printAppFix(outWriter(c), fixed)
		}
	}
	report, err := checker.Check(ctx, dir, name, m, run)
	var chk *apps.CheckError
	if err != nil && !errors.As(err, &chk) {
		return err
	}
	if err := writeAppCheck(c, report, chk, run.Out); err != nil {
		return err
	}
	if chk != nil {
		return cli.Exit("", 1)
	}
	return nil
}

// appChecker is the checker of a command that needs no daemon. Its probe reads no store, no secret, and no token.
func appChecker(tools exactTools, o apps.CheckOptions) *apps.Checker {
	bun := appBun(tools)
	return apps.NewChecker(bun, apps.NewSupervisor(nil, nil, bun, nil, nil, apps.SupervisorOptions{}), o)
}

// appSpecReply is the JSON of `trebi app spec`. Operations counts the routes that agents can use, by effect, and Hidden the routes that only the page uses.
type appSpecReply struct {
	Name       string         `json:"name"`
	Dir        string         `json:"dir"`
	Operations map[string]int `json:"operations"`
	Hidden     int            `json:"hidden"`
	Changed    []string       `json:"changed"`
}

func runAppSpec(ctx context.Context, c *cli.Command, tools exactTools) error {
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi app spec [dir] [--json]")
	}
	dir, m, errs, err := appFolder(c)
	if err != nil {
		return err
	}
	if len(errs) > 0 {
		return invalidApp(dir, errs)
	}
	if m.Service == nil {
		return errors.New("this app has no service")
	}
	name := filepath.Base(dir)
	doc, err := appChecker(tools, apps.CheckOptions{}).Spec(ctx, dir, name, m)
	var invalid *artifacts.InvalidError
	if errors.As(err, &invalid) {
		return invalidApp(dir, invalid.Fields)
	}
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "api.json")
	was, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(file, doc, 0o644); err != nil {
		return err
	}
	ops, _ := apps.ParseAPI(doc) // Spec gives a document that parses
	reply := appSpecReply{Name: name, Dir: dir, Operations: map[string]int{}, Changed: apps.ChangedOperations(was, doc)}
	for _, op := range ops {
		if op.Hidden != "" {
			reply.Hidden++
		} else {
			reply.Operations[op.Effect]++
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, reply)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "api.json: %d read, %d write, %d destructive, %d only for the page\n", reply.Operations[apps.EffectRead], reply.Operations[apps.EffectWrite],
		reply.Operations[apps.EffectDestructive], reply.Hidden)
	if len(reply.Changed) > 0 {
		fmt.Fprintf(w, "changed: %s\n", strings.Join(reply.Changed, ", "))
	}
	return nil
}

// writeAppCheck writes the report of a check. shots is the folder of its screenshots.
func writeAppCheck(c *cli.Command, report apps.CheckReport, chk *apps.CheckError, shots string) error {
	if report.Render != nil {
		for i, s := range report.Render.Shots {
			report.Render.Shots[i].File = filepath.Join(shots, s.File) // the caller opens the file
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, report)
	}
	printAppCheck(outWriter(c), report, chk)
	if report.Render != nil {
		printRender(outWriter(c), *report.Render, chk == nil)
	}
	return nil
}

// appRender gives the render step of `trebi app check`, and its folder of screenshots. With --no-render, it gives neither.
func appRender(c *cli.Command, browser func() (apps.Inspector, error)) (opts apps.CheckOptions, run apps.CheckRun, err error) {
	if c.Bool("no-render") {
		return opts, run, nil
	}
	lib, err := elements.New(elements.FS())
	if err != nil {
		return opts, run, err
	}
	opts.Render = apps.NewRenderer(apps.RenderOptions{Browser: browser, Elements: lib})
	if run.Out = c.String("shots"); run.Out == "" {
		run.Out, err = os.MkdirTemp("", "trebi-shots-")
	}
	return opts, run, err
}

// appBun is the Bun of a command that needs no daemon.
func appBun(tools exactTools) *apps.Bun {
	if tools == nil {
		tools = toolbed.New(nil, toolbed.Options{})
	}
	return apps.NewBun(tools, home.BunDir())
}

// appCheckTarget gives the folder of the bundle, the name of the app, and its description. The folder is the argument, or the current folder.
func appCheckTarget(c *cli.Command) (dir, name string, m apps.Manifest, err error) {
	dir, m, errs, err := appFolder(c)
	if err != nil {
		return "", "", apps.Manifest{}, err
	}
	if len(errs) == 0 {
		errs = m.CheckBundle(os.DirFS(dir)) // the rules of a save
	}
	if len(errs) == 0 {
		errs = m.CheckEndpoints(os.DirFS(dir))
	}
	if len(errs) == 0 {
		lib, err := elements.New(elements.FS())
		if err != nil {
			return "", "", apps.Manifest{}, err
		}
		cat, err := apps.LoadViewCatalog(lib)
		if err != nil {
			return "", "", apps.Manifest{}, err
		}
		errs = append(cat.CheckViews(m.Views, m.Records, os.DirFS(dir)), cat.CheckPages(os.DirFS(dir), m.WebRoot())...)
	}
	if len(errs) > 0 {
		return "", "", apps.Manifest{}, invalidApp(dir, errs)
	}
	return dir, cmp.Or(c.String("name"), filepath.Base(dir)), m, nil
}

// printAppFix shows each command of a fix, with the output of one that failed.
func printAppFix(w io.Writer, fixed []apps.CheckResult) {
	for _, r := range fixed {
		fmt.Fprintf(w, "$ %s: %s\n", r.Command, r.Status)
		if r.Status != apps.CheckPass && r.Output != "" {
			fmt.Fprintln(w, r.Output)
		}
	}
}

// appFolder reads the app description of the folder of the argument, or of the current folder.
func appFolder(c *cli.Command) (dir string, m apps.Manifest, errs []core.FieldError, err error) {
	dir, err = filepath.Abs(cmp.Or(c.Args().First(), "."))
	if err != nil {
		return "", m, nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "trebi.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", m, nil, fmt.Errorf("%s is not an app bundle: it has no trebi.json", dir)
	}
	if err != nil {
		return "", m, nil, err
	}
	m, errs = apps.ParseManifest(raw)
	return dir, m, errs, nil
}

func invalidApp(dir string, errs []core.FieldError) error {
	lines := make([]string, len(errs))
	for i, e := range errs {
		lines[i] = e.Field + ": " + e.Message
	}
	return fmt.Errorf("the app description in %s is not valid:\n%s", dir, strings.Join(lines, "\n"))
}

// appUpgradeReply is the JSON of `trebi app upgrade`.
type appUpgradeReply struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
	Dir  string `json:"dir"`
}

// runAppUpgrade is `trebi app upgrade`. It writes the package of this Trebi into the folder of an app, then updates the lock file. It needs no daemon.
func runAppUpgrade(ctx context.Context, c *cli.Command, tools exactTools) error {
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi app upgrade [dir] [--json]")
	}
	dir, m, errs, err := appFolder(c)
	if err != nil {
		return err
	}
	if len(errs) > 0 {
		return invalidApp(dir, errs)
	}
	if !m.HasCode() {
		return errors.New("this app has no code")
	}
	reply := appUpgradeReply{Name: filepath.Base(dir), From: apps.PackageVersion(os.DirFS(dir)), Dir: dir}
	pkg, err := apps.WritePackage(dir)
	if err != nil {
		return err
	}
	reply.To = pkg.Version
	bun := appBun(tools)
	if _, err := bun.Bin(ctx, true); err != nil {
		return err
	}
	out, err := bun.Relock(ctx, dir, m)
	if err != nil {
		return fmt.Errorf("update the lock file: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	if c.Bool("json") {
		return encodeJSON(c, reply)
	}
	fmt.Fprintf(outWriter(c), "%s: trebi-app/ changed from version %s to version %s.\n", reply.Name, cmp.Or(reply.From, "none"), reply.To)
	return nil
}

// printAppCheck shows each step with its status and its time. After the table, it shows the command and the output of the step that failed.
func printAppCheck(w io.Writer, report apps.CheckReport, chk *apps.CheckError) {
	tbl := newTable(w, []string{"Step", "Status", "Took"})
	for _, s := range report.Steps {
		tbl.AppendRow(table.Row{string(s.Step), string(s.Status), fmt.Sprintf("%.1fs", float64(s.TookMS)/1000)})
	}
	renderTable(tbl)
	if chk == nil {
		for _, s := range report.Steps {
			if s.Step == apps.StepBundle && s.Output != "" {
				fmt.Fprintln(w, s.Output) // a note of a pass
			}
		}
		return
	}
	if failed, ok := report.Failed(); ok && failed.Command != "" {
		fmt.Fprintf(w, "\n$ %s\n", failed.Command)
	} else {
		fmt.Fprintln(w)
	}
	for _, f := range chk.Fields() {
		fmt.Fprintln(w, f.Message)
	}
}

// printRender shows the warnings of a render check, its findings when the caller did not show them, and the file of each screenshot.
func printRender(w io.Writer, r apps.RenderReport, findings bool) {
	if findings {
		for _, line := range r.Lines() {
			fmt.Fprintln(w, line)
		}
	}
	for _, f := range r.Warnings {
		fmt.Fprintln(w, "warning: "+f.String())
	}
	for _, s := range r.Shots {
		fmt.Fprintln(w, s.File)
	}
}

// runAppShots is `trebi app shots`.
func runAppShots(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "shots <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	n := c.Int("version")
	_, raw, err := client.GetDownload(a.RenderPath(n))
	if err != nil {
		return err
	}
	var report apps.RenderReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return fmt.Errorf("decode the render check: %w", err)
	}
	dir := c.String("out")
	if dir == "" {
		dir, err = os.MkdirTemp("", "trebi-shots-")
	} else {
		err = os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	for i, s := range report.Shots {
		_, png, err := client.GetDownload(a.RenderShotPath(n, s.Size))
		if err != nil {
			return err
		}
		report.Shots[i].File = filepath.Join(dir, s.Size+".png")
		if err := os.WriteFile(report.Shots[i].File, png, 0o600); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, report)
	}
	printRender(outWriter(c), report, true)
	return nil
}

// appNewReply is the JSON of `trebi app new`.
type appNewReply struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Level       string   `json:"level"`
	Dir         string   `json:"dir"`
	Files       []string `json:"files"`
}

// runAppNew is `trebi app new`. The command needs no daemon. It writes the files of a new app into a folder, and Bun makes the lock file of an app with code there. With no --title, the title comes from the name. The command prints the files and the next steps. --json prints the files as JSON.
func runAppNew(ctx context.Context, c *cli.Command, tools exactTools) error {
	if c.Args().Len() != 1 {
		return errors.New("usage: trebi app new <name> [--dir DIR] [--title TITLE] [--description TEXT] [--level records|code|service] [--service] [--chat] [--color COLOR] [--icon ICON] [--short-name NAME] [--json]")
	}
	level := apps.ScaffoldLevel(c.String("level"))
	if c.Bool("service") {
		if c.IsSet("level") && level != apps.ScaffoldService {
			return errors.New("--service is the same as --level service; give one level")
		}
		level = apps.ScaffoldService
	}
	o := apps.ScaffoldOpts{Name: c.Args().First(), Description: c.String("description"), Level: level,
		Chat: c.Bool("chat"), Color: c.String("color"), Icon: c.String("icon"), ShortName: c.String("short-name")}
	o.Title = cmp.Or(c.String("title"), appTitle(o.Name))
	dir, err := filepath.Abs(cmp.Or(c.String("dir"), o.Name))
	if err != nil {
		return err
	}
	paths, err := apps.NewScaffold(appBun(tools)).Write(ctx, dir, o)
	var inv *artifacts.InvalidError
	if errors.As(err, &inv) {
		lines := make([]string, len(inv.Fields))
		for i, f := range inv.Fields {
			lines[i] = f.Field + ": " + f.Message
		}
		return errors.New("the new app is not valid:\n" + strings.Join(lines, "\n"))
	}
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, appNewReply{Name: o.Name, Title: o.Title, Description: o.Description, Level: string(o.Level), Dir: dir, Files: paths})
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Wrote the app %s in %s.", o.Name, dir)
	change, check := "the records in trebi.json and the page", ""
	if o.Level != apps.ScaffoldRecords {
		fmt.Fprint(w, " Trebi made its lock file there.")
		change, check = "the code", " (the save runs the check)"
	}
	fmt.Fprint(w, "\n\n")
	for _, p := range paths {
		fmt.Fprintf(w, "  %s\n", p)
	}
	fmt.Fprintf(w, "\nNext steps:\n")
	fmt.Fprintf(w, "  1. Change %s in that folder. The skill trebi-apps has the rules of an app.\n", change)
	fmt.Fprintf(w, "  2. Save it as one version%s: `trebi artifact put %s --dir %s --mode replace --note \"<what changed>\"`.\n", check, o.Name, dir)
	fmt.Fprintf(w, "  3. Read and write its records: `trebi app records list %s item`.\n", o.Name)
	return nil
}

// appTitle is the title of a new app when --title is absent: the name with a space in place of each hyphen, and a capital first letter. my-shop gives "My shop".
func appTitle(name string) string {
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + strings.ReplaceAll(name[1:], "-", " ")
}

// appArg reads <app> into a ref: the id of its artifact, or its name in the workspace.
func appArg(c *cli.Command, usage string) (request.AppRef, error) {
	if c.Args().Len() < 1 {
		return request.AppRef{}, fmt.Errorf("usage: trebi app %s", usage)
	}
	return request.AppRef{Ref: c.Args().First(), Workspace: workspaceArg(c)}, nil
}

// appRef is appArg for the commands that reach one app by a route of its own: the name of another view of the apps reaches no app there, so they refuse it.
func appRef(c *cli.Command, usage string) (request.AppRef, error) {
	a, err := appArg(c, usage)
	if err != nil {
		return a, err
	}
	if a.Reserved() {
		return a, fmt.Errorf("%q is the name of another view of the apps. An app with that name is reachable only by the id of its artifact: trebi app show <id>, or trebi app ls", a.Ref)
	}
	return a, nil
}

// runAppScheduleRun is `trebi app schedule run`.
func runAppScheduleRun(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "schedule run <app> <name>")
	if err != nil {
		return err
	}
	name := c.Args().Get(1)
	if name == "" {
		return errors.New("usage: trebi app schedule run <app> <name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.ScheduleRun(name), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Started %s\n", name)
	return nil
}

// runAppReminders is `trebi app reminders`.
func runAppReminders(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "reminders <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []apps.ReminderDue `json:"items"`
	}
	if err := client.DoHTTP(a.Reminders(c.Int("limit")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Time", "Reminder", "Record"})
	for _, it := range body.Items {
		tbl.AppendRow(table.Row{it.DueAt.Local().Format("2006-01-02 15:04"), it.Reminder, cmp.Or(it.Title, it.RecordID)})
	}
	renderTable(tbl)
	return nil
}

// runAppNotify is `trebi app notify`: a person tests the notices of an app.
func runAppNotify(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "notify <app> --to <person> --title <text>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		Items []string `json:"items"`
	}
	if err := client.DoHTTP(a.Notify(c.StringSlice("to"), c.String("title"), c.String("body")), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Inbox items sent: %d\n", len(out.Items))
	return nil
}

// runAppList is `trebi app ls`.
func runAppList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items      []apps.View `json:"items"`
		NextCursor string      `json:"next_cursor,omitempty"`
	}
	if err := client.GetJSON(request.BuildAppListPath(workspaceArg(c), c.String("cursor"), c.Int("limit")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	tbl := newTable(w, []string{"Name", "Title", "Level", "State", "Address"})
	for _, v := range body.Items {
		tbl.AppendRow(table.Row{v.Name, v.Title, v.Level, appStateText(v.State, v.Reason), v.URL})
	}
	renderTable(tbl)
	if body.NextCursor != "" {
		fmt.Fprintf(w, "Next page: --cursor %s\n", body.NextCursor)
	}
	return nil
}

// runAppShow is `trebi app show`.
func runAppShow(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "show <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.GetJSON(a.GetPath(), &view); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	printApp(outWriter(c), view)
	return nil
}

// maxToolNotes is the count of notes of one tool run that the CLI reports to the daemon.
const maxToolNotes = 20

// runAppTool is `trebi app tool`. It asks the daemon for the launch of the tool, then runs the tool in the folder of the command. The output of the tool is the output of the command, and its exit code is the exit code of the command. The tool gets ToolLaunch.Environ: no secret and no token of the run. After the end, the command reports the run to the daemon. A report that fails changes nothing.
func runAppTool(ctx context.Context, c *cli.Command, run toolRunner) error {
	if c.Args().Len() < 2 {
		return errors.New("usage: trebi app tool <app> <tool> [args...]")
	}
	tool := c.Args().Get(1)
	a, err := appRef(c, "tool <app> <tool> [args...]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var launch apps.ToolLaunch
	if err := client.DoHTTP(a.ToolLaunch(tool), &launch); err != nil {
		return appToolRefusal(err)
	}
	if run == nil {
		run = startTool
	}
	argv := append(slices.Clone(launch.Argv), c.Args().Slice()[2:]...)
	var notes []string
	out := &toolOutput{out: outWriter(c), notes: &notes}
	started := time.Now()
	code, err := run(ctx, argv, launch.Environ(os.Environ()), out)
	out.end()
	if err != nil {
		return fmt.Errorf("run the tool %s of %s: %w", tool, a.Ref, err)
	}
	end := request.ToolEndBody{LaunchID: launch.LaunchID, ExitCode: code, DurationMS: time.Since(started).Milliseconds(), Activities: notes}
	if err := client.DoHTTP(a.ToolEnd(tool, end), nil); err != nil {
		fmt.Fprintf(errWriter(c), "trebi: the run of the tool is not recorded in the activity of the app: %v\n", err)
	}
	if code != 0 {
		return cli.Exit("", code)
	}
	return nil
}

// appToolRefusal turns the refusal of a tool launch into a line that tells the run what to do next. Any other error stays as it is.
func appToolRefusal(err error) error {
	var se *StatusError
	if !errors.As(err, &se) {
		return err
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(se.Body, &env) != nil || env.Error.Message == "" {
		return err
	}
	switch env.Error.Code {
	case "not_allowed":
		return errors.New(env.Error.Message + " in Settings, under Agents that use it")
	case "needs_approval":
		return errors.New("the app waits for a person in the Inbox. Tell the user, and do not try again until the person allows it")
	}
	return errors.New(env.Error.Message)
}

// maxNoteLine is the length of a line of the output of a tool that can be a note. A longer line is output only.
const maxNoteLine = 64 << 10

// toolOutput is the stdout of a tool as the command passes it on: each byte goes to the output of the command unchanged, and each whole line that is a note of the app joins the report of the run.
type toolOutput struct {
	out     io.Writer
	notes   *[]string
	pending []byte // the line that has no end of line yet
	tooLong bool   // that line is too long to be a note
}

// Write passes the bytes of the stdout of the tool on, and reads the notes of the lines that end in them.
func (t *toolOutput) Write(all []byte) (int, error) {
	for p := all; ; {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			t.hold(p)
			break
		}
		t.hold(p[:i])
		if !t.tooLong {
			t.note(t.pending)
		}
		t.pending, t.tooLong = nil, false
		p = p[i+1:]
	}
	return t.out.Write(all)
}

// hold keeps the bytes of the line that has no end of line yet, while the line is short enough to be a note.
func (t *toolOutput) hold(p []byte) {
	if t.tooLong {
		return
	}
	if t.pending = append(t.pending, p...); len(t.pending) > maxNoteLine {
		t.pending, t.tooLong = nil, true
	}
}

// end reads the last line of the output when it has no end of line.
func (t *toolOutput) end() {
	if !t.tooLong {
		t.note(t.pending)
	}
	t.pending, t.tooLong = nil, false
}

// note keeps the note of one line of the output. The report of a run holds at most 20.
func (t *toolOutput) note(line []byte) {
	if len(*t.notes) >= maxToolNotes {
		return
	}
	if note := apps.NoteLine(strings.TrimSpace(string(line))); note != "" {
		*t.notes = append(*t.notes, note)
	}
}

// startTool is the runner of `trebi app tool` when nothing replaces it. The tool is a child process with the stdin and the stderr of the command. An interrupt or a termination signal that the command gets reaches the tool, and the command waits for its end.
func startTool(ctx context.Context, argv, env []string, out io.Writer) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stderr = env, os.Stdin, os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start the tool: %w", err)
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	waited := make(chan error, 1)
	go func() { // ends when the tool ends and its stdout closes
		_, _ = io.Copy(out, stdout) // the pipe closes when the tool ends
		waited <- cmd.Wait()
	}()
	for {
		select {
		case sig := <-signals:
			_ = cmd.Process.Signal(sig) //nolint:errcheck // the tool can be gone already
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM) //nolint:errcheck // the tool can be gone already
			ctx = context.Background()              // the end of the tool must still reach the daemon
		case err := <-waited:
			return toolExitCode(err), nil
		}
	}
}

// toolExitCode is the exit code of a tool from the error of its Wait: its status, or 128 and the number of a signal that ended it.
func toolExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ProcessState != nil {
		if code := exit.ExitCode(); code >= 0 {
			return code
		}
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
	}
	return 1
}

// runAppAgents is `trebi app agents`. With no --add and no --remove, it shows the agents that use an app. With one of them, it reads the list, applies the change, and sends the new list. The owner agent always stays.
func runAppAgents(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "agents <app>")
	if err != nil {
		return err
	}
	change := c.IsSet("add") || c.IsSet("remove")
	if change && os.Getenv("TREBI_RUN_TOKEN") != "" {
		return errors.New("a run cannot choose the agents of an app; ask the user to do it in Settings, under Agents that use it")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.GetJSON(a.GetPath(), &view); err != nil {
		return err
	}
	if change {
		var names []string
		for _, agent := range view.Agents {
			if !agent.Owner {
				names = append(names, agent.Name)
			}
		}
		for _, name := range c.StringSlice("remove") {
			names = slices.DeleteFunc(names, func(n string) bool { return n == name })
		}
		for _, name := range c.StringSlice("add") {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		if err := client.DoHTTP(a.SetAgents(names), &view); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	printAgents(outWriter(c), view)
	return nil
}

func runAppPeople(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "people <app>")
	if err != nil {
		return err
	}
	change := c.IsSet("add") || c.IsSet("remove")
	if change && c.Bool("everyone") {
		return errors.New("use --everyone, or --add and --remove, not both")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.GetJSON(a.GetPath(), &view); err != nil {
		return err
	}
	if change || c.Bool("everyone") {
		to, err := openToChange(c, view.OpenTo)
		if err != nil {
			return err
		}
		var after apps.View
		if err := client.DoHTTP(a.PeopleSet(to.Everyone, to.People), &after); err != nil {
			return err
		}
		view = after
	}
	switch {
	case c.Bool("json"):
		return encodeJSON(c, view)
	case view.OpenTo.Everyone:
		fmt.Fprintf(outWriter(c), "everyone in the workspace can open %s\n", view.Name)
	case len(view.OpenTo.People) == 0:
		fmt.Fprintf(outWriter(c), "only admins can open %s\n", view.Name)
	default:
		fmt.Fprintf(outWriter(c), "admins and these people can open %s: %s\n", view.Name, strings.Join(view.OpenTo.People, ", "))
	}
	return nil
}

// openToChange applies --everyone, or --add and --remove, to who can open an app. The selected people stay in the list while everyone can open it.
func openToChange(c *cli.Command, to apps.OpenTo) (apps.OpenTo, error) {
	if c.Bool("everyone") {
		to.Everyone = true
		return to, nil
	}
	if to.Everyone && c.IsSet("remove") {
		return to, errors.New("everyone can open this app; select the people with --add first")
	}
	to.Everyone = false
	for _, name := range c.StringSlice("remove") {
		to.People = slices.DeleteFunc(to.People, func(n string) bool { return strings.EqualFold(n, name) })
	}
	for _, name := range c.StringSlice("add") {
		if !slices.ContainsFunc(to.People, func(n string) bool { return strings.EqualFold(n, name) }) {
			to.People = append(to.People, name)
		}
	}
	return to, nil
}

func runAppGuestPassword(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "guest-password <app> --new|--stdin|--remove")
	if err != nil {
		return err
	}
	password, remove, err := passwordChange(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	req := a.GuestPasswordSet(password)
	if remove {
		req = a.GuestPasswordRemove(c.Bool("yes"))
	}
	var out struct {
		GuestPassword apps.GuestPasswordView `json:"guest_password"`
		Generated     string                 `json:"generated,omitempty"`
	}
	if err := client.DoHTTP(req, &out); err != nil {
		return err
	}
	switch {
	case c.Bool("json"):
		return encodeJSON(c, out)
	case remove:
		fmt.Fprintf(outWriter(c), "removed the guest password of %s\n", a.Ref)
	case out.Generated != "":
		fmt.Fprintf(outWriter(c), "guest password of %s: %s\nTrebi shows it this one time.\n", a.Ref, out.Generated)
	default:
		fmt.Fprintf(outWriter(c), "set the guest password of %s\n", a.Ref)
	}
	return nil
}

// printAgents shows the agents that use an app, with the role of each.
func printAgents(w io.Writer, v apps.View) {
	tbl := newTable(w, []string{"Agent", "Role"})
	for _, a := range v.Agents {
		role := "uses the app"
		if a.Owner {
			role = "owner"
		}
		tbl.AppendRow(table.Row{cmp.Or(a.Name, a.ID), role})
	}
	renderTable(tbl)
	if len(v.Agents) == 0 {
		fmt.Fprintf(w, "No agent uses %s. Add one with --add <agent>.\n", v.Name)
	}
}

// runAppPull is `trebi app pull`. It writes the files of a version of an app into a folder. An agent changes them there, then saves a new version with `trebi artifact put`. The folder must be empty, unless --force is set.
func runAppPull(_ context.Context, c *cli.Command) error {
	if c.Args().Len() > 1 {
		return errors.New("usage: trebi app pull <app>[@version]")
	}
	a, err := appRef(c, "pull <app>[@version]")
	if err != nil {
		return err
	}
	// The version leaves the ref before the name reaches the route of the app.
	var version string
	a.Ref, version = request.SplitArtifactRef(a.Ref)
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.GetJSON(a.GetPath(), &view); err != nil {
		return err
	}
	if version == "latest" {
		version = strconv.Itoa(view.Version)
	}
	dir, err := filepath.Abs(cmp.Or(c.String("dir"), view.Name))
	if err != nil {
		return err
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 && !c.Bool("force") {
		return fmt.Errorf("%s is not empty. Give --force to write the files over the ones that are there", dir)
	}
	n, err := pullFiles(client, request.ArtifactRef{Ref: view.ID}, version, dir)
	if err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "%s: %d files of version %s are in %s\n", view.Name, n, version, dir)
	return nil
}

// pullFiles writes each file of version n of an artifact into dir, and gives their count. A path of the bundle cannot leave the folder.
func pullFiles(client *APIClient, ref request.ArtifactRef, version, dir string) (int, error) {
	var body struct {
		Items []artifacts.File `json:"items"`
	}
	if err := client.GetJSON(ref.FilesPath(version), &body); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	for _, f := range body.Items {
		raw, err := client.GetRaw(ref.FilePath(version, f.Path))
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", f.Path, err)
		}
		if err := writeFile(root, filepath.FromSlash(f.Path), raw); err != nil {
			return 0, err
		}
	}
	return len(body.Items), nil
}

// writeFile writes one file of a bundle into the folder of a root, and makes the folders on its way.
func writeFile(root *os.Root, name string, raw []byte) error {
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	_, err = f.Write(raw)
	return errors.Join(err, f.Close())
}

// runAppControl is `trebi app start`, `stop`, or `restart`.
func runAppControl(verb string) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		a, err := appArg(c, verb+" <app>")
		if err != nil {
			return err
		}
		client, err := clientFor(c)
		if err != nil {
			return err
		}
		var view apps.View
		if err := client.DoHTTP(appControls[verb](a), &view); err != nil {
			return err
		}
		if c.Bool("json") {
			return encodeJSON(c, view)
		}
		fmt.Fprintf(outWriter(c), "%s %s: %s\n", verb, view.Name, appStateText(view.State, view.Reason))
		return nil
	}
}

// runAppDecide is `trebi app allow` and `trebi app deny`. The command prints the lines of what the decision allows or denies. Only a person can decide: in a run, the command fails before it sends.
func runAppDecide(allow bool) cli.ActionFunc {
	verb := "deny"
	if allow {
		verb = "allow"
	}
	return func(_ context.Context, c *cli.Command) error {
		if os.Getenv("TREBI_RUN_TOKEN") != "" {
			return errors.New("only a person can " + verb + " an app; ask the user to do it")
		}
		a, err := appArg(c, verb+" <app>")
		if err != nil {
			return err
		}
		client, err := clientFor(c)
		if err != nil {
			return err
		}
		var ap apps.Approval
		if err := client.DoHTTP(a.ApprovalDecide(allow), &ap); err != nil {
			return err
		}
		if c.Bool("json") {
			return encodeJSON(c, ap)
		}
		w := outWriter(c)
		fmt.Fprintf(w, "%s: %s\n", a.Ref, ap.State)
		// An allow leaves nothing that waits, so it prints what the version asked for. A deny prints what it refused.
		lines := ap.Lines
		if allow {
			lines = ap.Requested.Lines()
		}
		for _, line := range lines {
			fmt.Fprintf(w, "  %s\n", line)
		}
		return nil
	}
}

// runAppReview is `trebi app review`. In a run, the command fails before it sends.
func runAppReview(ctx context.Context, c *cli.Command) error {
	if os.Getenv("TREBI_RUN_TOKEN") != "" {
		return errors.New("a run cannot start the security review of an app; ask the user to do it")
	}
	a, err := appArg(c, "review <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	level := apps.ReviewShort
	if c.Bool("full") {
		level = apps.ReviewFull
	}
	var r apps.Review
	if err := client.DoHTTP(a.Review(string(level), c.Int("version")), &r); err != nil {
		return err
	}
	if c.Bool("wait") {
		if r, err = waitReview(ctx, client, a, r); err != nil {
			return err
		}
	}
	if c.Bool("json") {
		err = encodeJSON(c, r)
	} else {
		printReview(outWriter(c), r)
	}
	if err == nil && c.Bool("wait") && !r.Passed {
		return cli.Exit("", 1)
	}
	return err
}

// waitReview reads the reviews of an app until the review r ends.
func waitReview(ctx context.Context, client *APIClient, a request.AppRef, r apps.Review) (apps.Review, error) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for r.State == apps.ReviewQueued || r.State == apps.ReviewRunning {
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-tick.C:
		}
		var body struct {
			Items []apps.Review `json:"items"`
		}
		if err := client.DoHTTP(a.Reviews(), &body); err != nil {
			return r, err
		}
		i := slices.IndexFunc(body.Items, func(x apps.Review) bool { return x.ID == r.ID })
		if i < 0 {
			return r, errors.New("the review is gone")
		}
		r = body.Items[i]
	}
	return r, nil
}

// printReview shows a review with its findings.
func printReview(w io.Writer, r apps.Review) {
	fmt.Fprintf(w, "Version %d: %s\n", r.Version, apps.ReviewText(&r))
	if r.Error != "" {
		fmt.Fprintf(w, "  %s\n", r.Error)
	}
	for _, f := range r.Findings {
		fmt.Fprintf(w, "\n%s: %s\n", f.Severity, f.Title)
		if f.File != "" {
			fmt.Fprintf(w, "  %s:%d\n", f.File, f.Line)
		}
		for _, text := range []string{f.Detail, f.Fix} {
			if text != "" {
				fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(text, "\n", "\n  "))
			}
		}
	}
	if len(r.Unread) > 0 {
		fmt.Fprintf(w, "\nThe review did not read: %s\n", strings.Join(r.Unread, ", "))
	}
}

// runAppReviews is `trebi app reviews`.
func runAppReviews(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "reviews <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []apps.Review `json:"items"`
	}
	if err := client.DoHTTP(a.Reviews(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Time", "Version", "Level", "Result"})
	for _, r := range body.Items {
		tbl.AppendRow(table.Row{r.CreatedAt.Local().Format("2006-01-02 15:04"), r.Version, r.Level, apps.ReviewText(&r)})
	}
	renderTable(tbl)
	return nil
}

// runAppData is `trebi app data`. With no path, or with a folder, it lists the entries of one level. With a file, it writes the file.
func runAppData(_ context.Context, c *cli.Command) error {
	if c.Args().Len() > 2 {
		return errors.New("usage: trebi app data <app> [path]")
	}
	a, err := appArg(c, "data <app> [path]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	h, raw, err := client.GetDownload(a.DataPath(c.Args().Get(1)))
	if err != nil {
		return err
	}
	if !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
		if out := c.String("out"); out != "" {
			return os.WriteFile(out, raw, 0o600)
		}
		_, err = outWriter(c).Write(raw)
		return err
	}
	var body struct {
		Items []apps.DataEntry `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("decode the data folder: %w", err)
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Path", "Kind", "Size", "Modified"})
	for _, e := range body.Items {
		kind, size := "file", strconv.FormatInt(e.SizeBytes, 10)
		if e.Dir {
			kind, size = "folder", ""
		}
		tbl.AppendRow(table.Row{e.Path, kind, size, e.ModifiedAt.Local().Format("2006-01-02 15:04")})
	}
	renderTable(tbl)
	return nil
}

// runAppFilePut is `trebi app file put`.
func runAppFilePut(_ context.Context, c *cli.Command) error {
	const usage = "file put <app> <type> <field> <path>"
	if c.Args().Len() != 4 {
		return errors.New("usage: trebi app " + usage)
	}
	a, err := appRef(c, usage)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(c.Args().Get(3))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var ref apps.FileRef
	if err := client.DoHTTP(a.FilePut(c.Args().Get(1), c.Args().Get(2), filepath.Base(c.Args().Get(3)), data), &ref); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, ref)
	}
	_, err = fmt.Fprintln(outWriter(c), ref.Path)
	return err
}

// runAppFileGet is `trebi app file get`.
func runAppFileGet(ctx context.Context, c *cli.Command) error {
	const usage = "file get <app> <path>"
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi app " + usage)
	}
	a, err := appRef(c, usage)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	resp, err := client.openStream(ctx, a.FileGet(c.Args().Get(1), 0, false).Path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return saveDownload(c, resp.Body)
}

// runAppExport is `trebi app export`. A file of --out appears only when the export is complete.
func runAppExport(ctx context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi app export <app> <type>")
	}
	a, err := appRef(c, "export <app> <type>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	a.As = c.String("as")
	resp, err := client.openStream(ctx, a.ExportPath(c.Args().Get(1), c.String("format"), c.Bool("labels")))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return saveDownload(c, resp.Body)
}

// saveDownload copies body to --out, or to the output. A file of --out appears only when the copy is complete.
func saveDownload(c *cli.Command, body io.Reader) (err error) {
	out := c.String("out")
	if out == "" {
		_, err = io.Copy(outWriter(c), body)
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(out), ".download-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = io.Copy(f, body)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), out)
}

// runAppNetwork is `trebi app network`. With no flag it shows the state of the private network.
func runAppNetwork(_ context.Context, c *cli.Command) error {
	on, off := c.Bool("on"), c.Bool("off")
	if on && off {
		return errors.New("give --on or --off, not both")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.NetworkView
	if on || off {
		mode := config.AppsNetworkOff
		if on {
			mode = config.AppsNetworkTailnet
		}
		err = client.DoHTTP(request.BuildAppNetworkSet(mode), &view)
	} else {
		err = client.GetJSON(request.BuildAppNetworkGetPath(), &view)
	}
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "private network: %s (mode %s)\n", view.State, view.Mode)
	if view.Address != "" {
		fmt.Fprintf(w, "apps on the network: %s\n", view.Address)
	}
	if view.Error != "" {
		fmt.Fprintf(w, "error: %s\n", view.Error)
	}
	if view.Listen != "" {
		fmt.Fprintf(w, "apps on this machine: http://%s/apps/\n", view.Listen)
	}
	return nil
}

// runAppRestore is `trebi app restore`. A save that the daemon refuses with a stale head names the version that landed. A refused check shows the step that failed and its output.
func runAppRestore(_ context.Context, c *cli.Command) error {
	if c.Args().Len() < 2 {
		return errors.New("usage: trebi app restore <app> <version>")
	}
	a, err := appArg(c, "restore <app> <version>")
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(c.Args().Get(1))
	if err != nil || n < 1 {
		return fmt.Errorf("version %q must be a number from 1", c.Args().Get(1))
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.DoHTTP(a.Restore(n, c.Bool("force"), false), &view); err != nil {
		if lines, ok := refusedRestore(err); ok {
			return errors.New(strings.Join(append(lines, "Restore another version, or repeat with --force."), "\n"))
		}
		if latest, _, ok := staleDetails(err); ok {
			return fmt.Errorf("version %d of %s landed during the restore. Run the restore again", latest, a.Ref)
		}
		// The advice of a save does not fit here: a person cannot change an old version.
		if lines, ok := refusedCheck(err); ok {
			return errors.New(strings.Join(append(lines, "This old version does not pass the check now. Restore another version, or fix the app in its folder and save a new version."), "\n"))
		}
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	fmt.Fprintf(outWriter(c), "%s: version %d has the files of version %d\n", view.Name, view.Version, n)
	return nil
}

// refusedRestore reads the failed step of a 409 restore_check_failed reply.
func refusedRestore(err error) ([]string, bool) {
	msg := err.Error()
	i := strings.Index(msg, "{")
	if i < 0 {
		return nil, false
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Report apps.CheckReport `json:"report"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(msg[i:]), &env) != nil || env.Error.Code != "restore_check_failed" {
		return nil, false
	}
	failed, _ := env.Error.Details.Report.Failed()
	return []string{env.Error.Message, failed.Output}, true
}

// runAppPoints is `trebi app points`.
func runAppPoints(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "points <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		Items []apps.Point `json:"items"`
	}
	if err := client.GetJSON(a.PointsPath(), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	w := outWriter(c)
	for _, pt := range out.Items {
		fmt.Fprintf(w, "%s  %s  %s  version %d  %d bytes\n", pt.ID, pt.At.Local().Format("2006-01-02 15:04"), pt.Reason, pt.Version, pt.Bytes)
	}
	return nil
}

// runAppPointTake is `trebi app points take`.
func runAppPointTake(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "points take <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var pt apps.Point
	if err := client.DoHTTP(a.PointTake(), &pt); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, pt)
	}
	fmt.Fprintf(outWriter(c), "restore point %s of %s\n", pt.ID, a.Ref)
	return nil
}

// runAppPointRestore is `trebi app points restore`.
func runAppPointRestore(_ context.Context, c *cli.Command) error {
	if c.Args().Len() < 2 {
		return errors.New("usage: trebi app points restore <app> <point>")
	}
	a, err := appRef(c, "points restore <app> <point>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		Before apps.Point `json:"before"`
	}
	if err := client.DoHTTP(a.PointRestore(c.Args().Get(1), c.Bool("yes")), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "the data of %s is back; the data of before is restore point %s\n", a.Ref, out.Before.ID)
	return nil
}

// runAppRename is `trebi app rename`. A save that the daemon refuses with a stale head names the version that landed. A refused check shows the step that failed, its output, and the next step.
func runAppRename(_ context.Context, c *cli.Command) error {
	if c.Args().Len() < 2 {
		return errors.New("usage: trebi app rename <app> <new-name>")
	}
	a, err := appArg(c, "rename <app> <new-name>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	if err := client.DoHTTP(a.Rename(c.Args().Get(1)), &view); err != nil {
		if _, _, ok := staleDetails(err); ok {
			return fmt.Errorf("a version of %s landed during the rename. Run the rename again", a.Ref)
		}
		if lines, ok := refusedCheck(err); ok {
			return errors.New(strings.Join(append(lines, "The newest version does not pass the check now. Fix the app in its folder, run `trebi app check <dir>`, save it, and rename again."), "\n"))
		}
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	fmt.Fprintf(outWriter(c), "%s is now %s: %s (version %d)\n", a.Ref, view.Name, view.URL, view.Version)
	return nil
}

// runAppDesign is `trebi app design`. With no flag it shows the look.
func runAppDesign(_ context.Context, c *cli.Command) error {
	a, err := appRef(c, "design <app>")
	if err != nil {
		return err
	}
	var body request.DesignBody
	change := false
	for flag, to := range map[string]**string{"color": &body.Color, "icon": &body.Icon, "name": &body.ShortName, "theme": &body.Theme} {
		if c.IsSet(flag) {
			v := c.String(flag)
			*to, change = &v, true
		}
	}
	if change && c.Bool("reset") {
		return errors.New("use --reset, or the flags of the look, not both")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var view apps.View
	switch {
	case c.Bool("reset"):
		err = client.DoHTTP(a.DesignReset(), &view)
	case change:
		err = client.DoHTTP(a.DesignSet(body), &view)
	default:
		err = client.GetJSON(a.GetPath(), &view)
	}
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	d := view.Design
	tbl := newTable(outWriter(c), []string{"Part", "Value", "From"})
	tbl.AppendRows([]table.Row{
		{"color", d.Color, d.Source.Color},
		{"icon", d.Icon, d.Source.Icon},
		{"name", d.ShortName, d.Source.ShortName},
		{"theme", d.Theme, d.Source.Theme},
	})
	renderTable(tbl)
	return nil
}

// runAppDesignOptions is `trebi app design-options`.
func runAppDesignOptions(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body apps.DesignOptions
	if err := client.DoHTTP(request.DesignKit(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Kind", "Name", "Label"})
	for _, a := range body.Colors {
		tbl.AppendRow(table.Row{"color", a.Name, a.Label})
	}
	for _, g := range body.Icons {
		tbl.AppendRow(table.Row{"icon", g.Name, g.Label})
	}
	renderTable(tbl)
	return nil
}

// runAppActivity is `trebi app activity`.
func runAppActivity(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "activity <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []apps.Activity `json:"items"`
	}
	if err := client.GetJSON(a.ActivityPath(c.Int("limit"), c.String("before")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Time", "Kind", "Actor", "Text"})
	for _, it := range body.Items {
		tbl.AppendRow(table.Row{it.At.Local().Format("2006-01-02 15:04"), strings.TrimPrefix(string(it.Kind), "app."), it.Actor, it.Text})
	}
	renderTable(tbl)
	return nil
}

func runAppChats(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "chats <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	type page struct {
		Items []apps.Thread `json:"items"`
		Next  string        `json:"next_cursor"`
	}
	return recordReply(c, client, a.Chats(c.String("viewer"), c.Int("limit"), c.String("cursor")), func(out page) {
		w := outWriter(c)
		tbl := newTable(w, []string{"Thread", "Viewer", "Title", "Updated", "Conversation"})
		for _, t := range out.Items {
			tbl.AppendRow(table.Row{t.ID, cmp.Or(t.ViewerName, t.Viewer), t.Title, t.UpdatedAt.Local().Format("2006-01-02 15:04"), t.ConversationID})
		}
		renderTable(tbl)
		if out.Next != "" {
			fmt.Fprintf(w, "next: --cursor %s\n", out.Next)
		}
	})
}

func runAppChatDelete(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi app chats delete <app> <thread>")
	}
	a, err := appRef(c, "chats delete <app> <thread>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.ChatDelete(c.Args().Get(1), c.Bool("yes")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted %s\n", c.Args().Get(1))
	return nil
}

// appStateText is the state of a service with its reason, as "stopped (user)".
func appStateText(state apps.State, reason apps.Reason) string {
	if reason == "" {
		return string(state)
	}
	return string(state) + " (" + string(reason) + ")"
}

// appOwnerText is the owner of an app: the kind, and the name or the id.
func appOwnerText(v apps.View) string {
	return v.OwnerKind + ":" + cmp.Or(v.OwnerName, v.OwnerID)
}

// printApp shows one app and each of its parts.
func printApp(w io.Writer, v apps.View) {
	fmt.Fprintf(w, "%s  %s  %s  %s\n", v.Name, v.Title, v.Level, appStateText(v.State, v.Reason))
	fmt.Fprintf(w, "id: %s  workspace: %s  version: %d  owner: %s\n", v.ID, v.Workspace, v.Version, appOwnerText(v))
	fmt.Fprintf(w, "address: %s\n", cmp.Or(v.NetworkURL, v.URL))
	if v.NetworkURL != "" {
		fmt.Fprintf(w, "address on this machine: %s\n", v.URL)
	}
	if v.Runtime != "" {
		fmt.Fprintf(w, "runtime: %s\n", v.Runtime)
	}
	for _, t := range v.Tools {
		fmt.Fprintf(w, "tool: %s: %s\n", t.Name, t.Description)
	}
	if s := v.Service; s != nil {
		start := s.Start
		if s.Start == "on_demand" {
			start = "starts when opened"
		}
		fmt.Fprintf(w, "service: %s, restart %s, health %s", start, s.Restart, s.Health)
		if s.IdleStop != "" {
			fmt.Fprintf(w, ", stops after %s with no request", s.IdleStop)
		}
		if s.Port != 0 {
			fmt.Fprintf(w, ", port %d", s.Port)
		}
		fmt.Fprintf(w, ", restarts %d\n", s.Restarts)
	}
	for _, r := range v.Reminders {
		fmt.Fprintf(w, "reminder: %s: %s of %s, to %s", r.Name, r.Date, r.Record, r.To)
		if len(r.Next) > 0 {
			fmt.Fprintf(w, ", next %s", r.Next[0].DueAt.Local().Format("2006-01-02 15:04"))
		}
		fmt.Fprintln(w)
	}
	for _, s := range v.Schedules {
		fmt.Fprintf(w, "schedule: %s: %s", s.Name, s.When)
		if s.NextDueAt != "" {
			fmt.Fprintf(w, ", next %s", s.NextDueAt)
		}
		if s.LastResult != "" {
			fmt.Fprintf(w, ", last %s", s.LastResult)
		}
		fmt.Fprintln(w)
	}
	if v.Skill != "" {
		fmt.Fprintf(w, "skill: %s\n", v.Skill)
	}
	if v.Icon != "" {
		fmt.Fprintf(w, "icon: %s\n", v.Icon)
	}
	if len(v.Agents) > 0 {
		names := make([]string, len(v.Agents))
		for i, a := range v.Agents {
			names[i] = cmp.Or(a.Name, a.ID)
			if a.Owner {
				names[i] += " (owner)"
			}
		}
		fmt.Fprintf(w, "agents: %s\n", strings.Join(names, ", "))
	}
	if v.InstallError != "" {
		fmt.Fprintf(w, "install error: %s\n", v.InstallError)
	}
}
