package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/apps"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/request"
)

// appCommand is the `trebi app` group. exec replaces the process of a subcommand that runs a tool of an app, and nil is syscall.Exec. No subcommand uses it now.
func appCommand(exec func(path string, argv, env []string) error) *cli.Command { //nolint:funlen // static command table
	ws := func() cli.Flag {
		return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Sources: cli.EnvVars("TREBI_WORKSPACE"), Usage: "workspace id or name, to find an app by its name"}
	}
	jsonFlag := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "emit JSON"} }
	return &cli.Command{
		Name:  "app",
		Usage: "check an app before its save, and list, read, and control the apps of this machine",
		Commands: []*cli.Command{
			{
				Name:      "check",
				ArgsUsage: "[dir]",
				Usage:     "run the checks of a save on the bundle in a folder, in place; needs no daemon; the exit code is 1 when a step fails",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "the name of the app; the default is the name of the folder"},
					&cli.BoolFlag{Name: "json", Usage: "emit the report as JSON"},
				},
				Action: runAppCheck,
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
				Name:      "logs",
				ArgsUsage: "<app>",
				Usage:     "show the end of the log of the service of an app; each line is one row of the log",
				Flags: []cli.Flag{
					ws(),
					&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 200, Usage: "the number of lines at the end of the log; 5000 at most"},
					jsonFlag(),
				},
				Action: runAppLogs,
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
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runAppRestore,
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
		},
	}
}

// appControls maps a control of the service to the request of its route.
var appControls = map[string]func(request.AppRef) request.HTTPRequest{ //nolint:gochecknoglobals // static table, never mutated
	"start":   request.AppRef.Start,
	"stop":    request.AppRef.Stop,
	"restart": request.AppRef.Restart,
}

// runAppCheck is `trebi app check`. It reads the app description of a folder and runs the checks of a save there, in place. The command needs no daemon. The exit code is 1 when a step fails.
func runAppCheck(ctx context.Context, c *cli.Command) error {
	if c.Args().Len() > 1 {
		return fmt.Errorf("usage: trebi app check [dir] [--name NAME] [--json]")
	}
	dir, name, m, err := appCheckTarget(c)
	if err != nil {
		return err
	}
	uv := apps.ToolbedUV()
	// The probe of a check reads no store, no secret, and no token.
	checker := apps.NewChecker(uv, apps.NewSupervisor(nil, nil, uv, nil, nil, apps.SupervisorOptions{}), apps.CheckOptions{})
	report, err := checker.Check(ctx, dir, name, m)
	var chk *apps.CheckError
	if err != nil && !errors.As(err, &chk) {
		return err
	}
	if c.Bool("json") {
		if err := encodeJSON(c, report); err != nil {
			return err
		}
	} else {
		printAppCheck(outWriter(c), report, chk)
	}
	if chk != nil {
		return cli.Exit("", 1)
	}
	return nil
}

// appCheckTarget gives the folder of the bundle, the name of the app, and its description. The folder is the argument, or the current folder.
func appCheckTarget(c *cli.Command) (dir, name string, m apps.Manifest, err error) {
	dir, err = filepath.Abs(cmp.Or(c.Args().First(), "."))
	if err != nil {
		return "", "", apps.Manifest{}, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "trebi.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", apps.Manifest{}, fmt.Errorf("%s is not an app bundle: it has no trebi.json", dir)
	}
	if err != nil {
		return "", "", apps.Manifest{}, err
	}
	m, errs := apps.ParseManifest(raw)
	if len(errs) == 0 {
		errs = m.CheckBundle(os.DirFS(dir)) // the rules of a save
	}
	if len(errs) > 0 {
		lines := make([]string, len(errs))
		for i, e := range errs {
			lines[i] = e.Field + ": " + e.Message
		}
		return "", "", apps.Manifest{}, fmt.Errorf("the app description in %s is not valid:\n%s", dir, strings.Join(lines, "\n"))
	}
	return dir, cmp.Or(c.String("name"), filepath.Base(dir)), m, nil
}

// printAppCheck shows each step with its status and its time. After the table, it shows the command and the output of the step that failed.
func printAppCheck(w io.Writer, report apps.CheckReport, chk *apps.CheckError) {
	tbl := newTable(w, []string{"Step", "Status", "Took"})
	for _, s := range report.Steps {
		tbl.AppendRow(table.Row{string(s.Step), string(s.Status), fmt.Sprintf("%.1fs", float64(s.TookMS)/1000)})
	}
	renderTable(tbl)
	if chk == nil {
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

// appArg reads <app> into a ref: the id of its artifact, or its name in the workspace.
func appArg(c *cli.Command, usage string) (request.AppRef, error) {
	if c.Args().Len() < 1 {
		return request.AppRef{}, fmt.Errorf("usage: trebi app %s", usage)
	}
	return request.AppRef{Ref: c.Args().First(), Workspace: workspaceArg(c)}, nil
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
	a, err := appArg(c, "show <app>")
	if err != nil {
		return err
	}
	// The name is the path of the view of the private network. Only the id reaches an app with that name.
	if a.Reserved() {
		return fmt.Errorf("%q is the view of the private network. An app with that name is reachable only by the id of its artifact: trebi app show <id>, or trebi app ls", a.Ref)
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

// runAppLogs is `trebi app logs`.
func runAppLogs(_ context.Context, c *cli.Command) error {
	a, err := appArg(c, "logs <app>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Lines []string `json:"lines"`
	}
	if err := client.GetJSON(a.LogsPath(c.Int("lines")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	for _, line := range body.Lines {
		fmt.Fprintln(w, line)
	}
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
	if err := client.DoHTTP(a.Restore(n), &view); err != nil {
		if latest, _, ok := staleDetails(err); ok {
			return fmt.Errorf("version %d of %s landed during the restore. Run the restore again", latest, a.Ref)
		}
		// The advice of a save does not fit here: a person cannot change an old version.
		if lines, ok := refusedCheck(err); ok {
			return errors.New(strings.Join(append(lines, "This old version does not pass the check now. Restore another version, or fix the app in its folder, run `trebi app check <dir>`, and save a new version."), "\n"))
		}
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, view)
	}
	fmt.Fprintf(outWriter(c), "%s: version %d has the files of version %d\n", view.Name, view.Version, n)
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
	if v.Skill != "" {
		fmt.Fprintf(w, "skill: %s\n", v.Skill)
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
