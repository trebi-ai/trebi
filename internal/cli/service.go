package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/apps"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tray"
	"github.com/trebi-ai/trebi/internal/update"
	"github.com/urfave/cli/v3"
)

// errIfRemoteSticky blocks local-only service commands when sticky context is remote.
func (a *appState) errIfRemoteSticky() error {
	if a.stickyErr != nil {
		return a.stickyErr
	}
	if a.sticky != nil && a.sticky.IsRemote() {
		return fmt.Errorf("service commands are local-only (sticky workspace is remote %s); trebi workspace use <local-id>", a.sticky.URL)
	}
	return nil
}

func serviceCommand() *cli.Command {
	return &cli.Command{
		Name:  "service",
		Usage: "daemon lifecycle",
		Commands: slices.Concat(
			serviceLifecycleSubcommands(),
			serviceDiagnosticsSubcommands(),
			serviceDaemonSubcommands(),
			serviceShellSubcommands(),
		),
	}
}

// statusCommand is the one-call operator view: "is trebi ready, and what needs
// me?". It degrades to the OS service status when the daemon is down.
func statusCommand() *cli.Command {
	return &cli.Command{
		Name:  "status",
		Usage: "one-screen overview: health, runs, inbox, next due",
		Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
		Action: func(_ context.Context, c *cli.Command) error {
			client, err := clientFor(c)
			if err != nil {
				return runServiceStatus(context.Background(), c)
			}
			var body map[string]any
			if err := client.GetJSON(request.BuildSystemOverviewPath(""), &body); err != nil {
				return runServiceStatus(context.Background(), c)
			}
			if c.Bool("json") {
				return encodeJSON(c, body)
			}
			return printOverview(outWriter(c), body)
		},
	}
}

func printOverview(w io.Writer, body map[string]any) error {
	runs, _ := body["runs"].(map[string]any)
	inbox, _ := body["inbox"].(map[string]any)
	doctor, _ := body["doctor"].(map[string]any)
	tbl := newTable(w, []string{"Field", "Value"})
	for _, row := range [][2]any{
		{"version", body["version"]},
		{"workspaces", body["workspaces"]},
		{"running", runs["running"]},
		{"waiting", runs["waiting"]},
		{"inbox unread", inbox["unread"]},
		{"approvals", inbox["approvals"]},
		{"doctor warn", doctor["warn"]},
		{"doctor error", doctor["error"]},
		{"next due", dash(fmt.Sprint(body["next_due_at"]))},
	} {
		tbl.AppendRow(table.Row{row[0], row[1]})
	}
	renderTable(tbl)
	return nil
}

// serviceLifecycleSubcommands returns the OS-supervisor commands: install, uninstall, start, stop, restart.
func serviceLifecycleSubcommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:  "install",
			Usage: "Install launchd LaunchAgent (macOS) for trebid",
			Flags: []cli.Flag{
				&cli.BoolFlag{
					Name:  "no-tray",
					Usage: "Install the daemon only: launchd starts it at login and keeps it alive (no menu-bar tray)",
				},
				&cli.StringFlag{
					Name:  "bin",
					Usage: "Absolute path to trebi/trebid (default: resolve TREBI_BIN, sibling trebid, or PATH)",
				},
			},
			Action: runServiceInstall,
		},
		{
			Name:  "uninstall",
			Usage: "Remove launchd LaunchAgent",
			Action: func(_ context.Context, c *cli.Command) error {
				if err := appStateFor(c).errIfRemoteSticky(); err != nil {
					return err
				}
				return appStateFor(c).platform.Uninstall()
			},
		},
		{
			Name:  "start",
			Usage: "Start the OS-supervised daemon",
			Action: func(_ context.Context, c *cli.Command) error {
				if err := appStateFor(c).errIfRemoteSticky(); err != nil {
					return err
				}
				if err := appStateFor(c).platform.Start(); err != nil {
					return err
				}
				fmt.Println("Service started.")
				return nil
			},
		},
		{
			Name:  "stop",
			Usage: "Stop the OS-supervised daemon",
			Action: func(_ context.Context, c *cli.Command) error {
				if err := appStateFor(c).errIfRemoteSticky(); err != nil {
					return err
				}
				if err := appStateFor(c).platform.Stop(); err != nil {
					return err
				}
				fmt.Println("Service stopped.")
				return nil
			},
		},
		{
			Name:  "restart",
			Usage: "Restart the OS-supervised daemon",
			Action: func(_ context.Context, c *cli.Command) error {
				if err := appStateFor(c).platform.Restart(); err != nil {
					return err
				}
				fmt.Println("Service restarted.")
				return nil
			},
		},
	}
}

// serviceDiagnosticsSubcommands returns status, logs, and migrate-db.
func serviceDiagnosticsSubcommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:  "status",
			Usage: "Show OS service status and API health when available",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runServiceStatus,
		},
		{
			Name:  "version",
			Usage: "Show the running version and whether an upgrade is available",
			Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
			Action: func(_ context.Context, c *cli.Command) error {
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				var body map[string]any
				if err := client.GetJSON(request.BuildSystemUpdatePath(), &body); err != nil {
					return err
				}
				return encodeJSON(c, body)
			},
		},
		{
			Name:    "logs",
			Aliases: []string{"log"},
			Usage:   "View the daemon log (launchd stdout/stderr → trebid.log)",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "follow", Aliases: []string{"f"}, Usage: "Follow log output"},
				&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 50, Usage: "Number of recent lines"},
				&cli.StringFlag{Name: "level", Usage: "Only lines containing this level (debug|info|warn|error)"},
				&cli.StringFlag{Name: "grep", Usage: "Only lines containing this substring (case-insensitive)"},
				&cli.BoolFlag{Name: "json", Usage: "Print raw lines without filtering notes"},
			},
			Action: runServiceLogs,
		},
		{
			Name:   "migrate-db",
			Usage:  "create/migrate trebi.db schema and exit",
			Action: runServiceMigrateDB,
		},
	}
}

// serviceDaemonSubcommands returns daemon, drain, and undrain.
func serviceDaemonSubcommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:  "daemon",
			Usage: "run trebid (HTTP API + workers)",
			Flags: append([]cli.Flag{
				&cli.StringFlag{Name: "listen", Usage: "HTTP listen address (overrides api.host:api.port)"},
				&cli.BoolFlag{Name: "shadow", Usage: "shadow mode: drain + no connectors/schedules"},
				&cli.IntFlag{
					Name:    "parent-pid",
					Sources: cli.EnvVars("TREBI_PARENT_PID"),
					Usage:   "exit when this pid dies (eval harness; also TREBI_PARENT_FD pipe)",
				},
				&cli.StringFlag{
					Name:    "log-level",
					Sources: cli.EnvVars("TREBI_LOG_LEVEL"),
					Value:   "info",
					Usage:   "debug|info|warn|error",
				},
			}, phoneFlags()...),
			Action: runDaemonProcess,
		},
		{
			Name:  "tray",
			Usage: "run the menu-bar tray (macOS): it starts the daemon and keeps it running",
			Action: func(ctx context.Context, c *cli.Command) error {
				if !tray.Available {
					return fmt.Errorf("the tray needs macOS and a cgo build")
				}
				exe, err := os.Executable()
				if err != nil {
					return err
				}
				state := appStateFor(c)
				t := tray.New(state.platform, tray.NewShell(exe))
				t.SetUpdater(newUpdater(exe, state.platform))
				return t.Run(ctx)
			},
		},
		{
			Name:  "drain",
			Usage: "enter drain mode",
			Action: func(_ context.Context, c *cli.Command) error {
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				return client.DoHTTP(request.BuildSystemDrain(), nil)
			},
		},
		{
			Name:  "undrain",
			Usage: "leave drain mode",
			Action: func(_ context.Context, c *cli.Command) error {
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				return client.DoHTTP(request.BuildSystemUndrain(), nil)
			},
		},
		{
			Name:  "notifications",
			Usage: "show the notification permission of the app, or ask for it",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "request", Usage: "ask the app to show the permission prompt"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runNotifications,
		},
		{
			Name:  "shutdown",
			Usage: "ask the daemon to shut down",
			Flags: []cli.Flag{forceFlag("required; scheduled jobs stop firing")},
			Action: func(_ context.Context, c *cli.Command) error {
				confirm, err := confirmed(c, "stops the daemon; scheduled jobs stop firing until it starts again")
				if err != nil {
					return err
				}
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				return client.DoHTTP(request.BuildServiceShutdown(confirm), nil)
			},
		},
		{
			Name:  "restart-daemon",
			Usage: "ask the daemon to restart itself through launchd",
			Flags: []cli.Flag{forceFlag("required; live runs and assistant sessions stop")},
			Action: func(_ context.Context, c *cli.Command) error {
				confirm, err := confirmed(c, "restarts the daemon; live runs and assistant sessions stop")
				if err != nil {
					return err
				}
				client, err := clientFor(c)
				if err != nil {
					return err
				}
				if err := client.DoHTTP(request.BuildSystemRestart(confirm), nil); err != nil {
					return err
				}
				fmt.Fprintln(outWriter(c), "Restart requested.")
				return nil
			},
		},
	}
}

// serviceShellSubcommands returns the commands that only the window shell runs.
func serviceShellSubcommands() []*cli.Command {
	return []*cli.Command{
		{Name: "mode", ArgsUsage: "server|app", Hidden: true, Action: runServiceMode},
		{
			Name: "app-update", Hidden: true, Action: runServiceAppUpdate,
			Flags: []cli.Flag{&cli.BoolFlag{Name: "install", Usage: "install a new version, also when automatic updates are off"}},
		},
		{Name: "auto-update", ArgsUsage: "[on|off]", Hidden: true, Action: runServiceAutoUpdate},
	}
}

func runServiceMode(_ context.Context, c *cli.Command) error {
	state := appStateFor(c)
	if err := state.errIfRemoteSticky(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return newAppStart(exe, state).mode(c.Args().First())
}

// runServiceAppUpdate checks for a new version and installs it. The window
// reads the state file. An older window reads stdout: empty, "updated
// <version>", or "download <url>".
func runServiceAppUpdate(ctx context.Context, c *cli.Command) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	state := appStateFor(c)
	// A config that does not load counts as on.
	download := c.Bool("install") || state.configErr != nil || state.config.Update.AutoOn()
	u := newUpdater(exe, state.platform)
	plan, err := u.Prepare(ctx, download)
	if errors.Is(err, update.ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	switch plan.Kind {
	case update.PlanNone, update.PlanAvailable:
	case update.PlanManual:
		fmt.Fprintln(outWriter(c), "download", plan.Release.DMGURL)
	case update.PlanReady:
		// A stopped service has no run to wait for, and it stays stopped.
		if loaded, _ := state.platform.DaemonState(); loaded {
			err = u.ApplyWhenIdle(ctx, plan.Staged)
		} else {
			err = u.Replace(plan.Staged)
		}
		if err != nil {
			return err
		}
		fmt.Fprintln(outWriter(c), "updated", plan.Staged.Version)
	}
	return nil
}

// runServiceAutoUpdate prints whether automatic updates are on. With a value,
// it sets them first.
func runServiceAutoUpdate(_ context.Context, c *cli.Command) error {
	state := appStateFor(c)
	if state.configErr != nil {
		return state.configErr
	}
	value := c.Args().First()
	switch value {
	case "":
		value = "off"
		if state.config.Update.AutoOn() {
			value = "on"
		}
	case "on", "off":
		if err := state.setAutoUpdate(value); err != nil {
			return err
		}
	default:
		return fmt.Errorf("want on or off, got %q", value)
	}
	_, err := fmt.Fprintln(outWriter(c), value)
	return err
}

// setAutoUpdate sends the value to the daemon of this machine: the client of
// the sticky context can point at another machine. With no service here, it
// saves the config file.
func (a *appState) setAutoUpdate(value string) error {
	const key = "update.auto"
	if a.platform.Installed() {
		client := &APIClient{base: strings.TrimRight(tray.DaemonURL(), "/"), httpClient: &http.Client{Timeout: defaultHTTPTimeout}}
		return client.DoHTTP(request.BuildConfigSet(key, value), nil)
	}
	if err := a.config.SetPath(key, value); err != nil {
		return err
	}
	return a.config.Save()
}

// serviceCloudSubcommands returns the hosted link command group.
func cloudCommand() *cli.Command {
	return &cli.Command{
		Name:  "cloud",
		Usage: "hosted account link, addresses, and status",
		Commands: []*cli.Command{
			{
				Name:   "status",
				Usage:  "show the cloud link state, plan, and socket",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runCloudStatus,
			},
			{
				Name:  "link",
				Usage: "link this daemon to a Trebi cloud account",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "email", Usage: "email address; the cloud mails a link that confirms the account"},
					&cli.StringFlag{Name: "code", Usage: "enrollment code from the account page"},
					&cli.StringFlag{Name: "name", Usage: "device name (default: computer name)"},
					&cli.BoolFlag{Name: "no-wait", Usage: "with --email: return at once; do not wait for the link"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON (with --email, implies --no-wait)"},
				},
				Action: runCloudLink,
			},
			{
				Name:   "unlink",
				Usage:  "unlink this daemon from the cloud service",
				Flags:  []cli.Flag{forceFlag("required; remote clients lose access")},
				Action: runCloudUnlink,
			},
			{
				Name:  "addresses",
				Usage: "list the hosted mail addresses (masked)",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "reveal", Usage: "show full addresses and write an audit entry"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runCloudAddresses,
			},
		},
	}
}

func runNotifications(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if c.Bool("request") {
		return client.DoHTTP(request.BuildNotificationsRequest(), nil)
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildNotificationsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	_, err = fmt.Fprintf(outWriter(c), "Notifications: %s\n", mapStr(body, "status"))
	return err
}

func runCloudStatus(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(request.BuildCloudStatusPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	linked, _ := body["linked"].(bool)
	connected, _ := body["connected"].(bool)
	linkState, socket := "not linked", "down"
	if linked {
		linkState = "linked"
	}
	if connected {
		socket = "up"
	} else if since := mapStr(body, "down_since"); since != "" {
		socket = "down since " + since
	}
	fmt.Fprintf(w, "Link:      %s\n", linkState)
	fmt.Fprintf(w, "Status:    %s\n", dash(mapStr(body, "status")))
	fmt.Fprintf(w, "Account:   %s\n", dash(mapStr(body, "account_email")))
	fmt.Fprintf(w, "Device:    %s\n", dash(mapStr(body, "device_name")))
	fmt.Fprintf(w, "Plan:      %s\n", dash(mapStr(body, "plan")))
	fmt.Fprintf(w, "Features:  %s\n", featureList(body))
	fmt.Fprintf(w, "Socket:    %s\n", socket)
	if endpoint := mapStr(body, "endpoint"); endpoint != "" {
		if fallback, _ := body["fallback"].(bool); fallback {
			endpoint += " (backup)"
		}
		fmt.Fprintf(w, "Address:   %s\n", endpoint)
	}
	fmt.Fprintf(w, "Refreshed: %s\n", dash(mapStr(body, "refreshed_at")))
	if remote, _ := body["remote_mcp"].(bool); remote && connected {
		num := func(m map[string]any, key string) int { n, _ := m[key].(float64); return int(n) }
		line := fmt.Sprintf("Remote:    %d of %d in use", num(body, "mcp_in_use"), num(body, "mcp_slots"))
		if held, _ := body["mcp_held"].([]any); len(held) > 0 {
			oldest, _ := held[0].(map[string]any)
			line += fmt.Sprintf(" (oldest: %s, %ds)", mapStr(oldest, "method"), num(oldest, "age_ms")/1000)
		}
		fmt.Fprintln(w, line)
	}
	if p, ok := body["pending"].(map[string]any); ok {
		fmt.Fprintf(w, "Pending:   link to %s (%s)\n", mapStr(p, "email"), mapStr(p, "status"))
	}
	return nil
}

func runCloudLink(ctx context.Context, c *cli.Command) error {
	email, code := strings.TrimSpace(c.String("email")), c.String("code")
	switch {
	case email != "" && code != "":
		return errors.New("give --email or --code, not both")
	case email == "" && code == "":
		return errors.New("give --email (a confirm link is mailed) or --code")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if email != "" {
		return runCloudLinkByEmail(ctx, c, client, email)
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildCloudLink(code, c.String("name")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Linked device %s.\n", dash(mapStr(body, "device_name")))
	fmt.Fprintf(w, "Plan:      %s\n", dash(mapStr(body, "plan")))
	fmt.Fprintf(w, "Features:  %s\n", featureList(body))
	return nil
}

// runCloudLinkByEmail asks for the confirm mail, then polls the status
// until the user opens the link or the cloud ends the request.
func runCloudLinkByEmail(ctx context.Context, c *cli.Command, client *APIClient, email string) error {
	var body map[string]any
	if err := client.DoHTTP(request.BuildCloudLinkRequest(email, c.String("name")), &body); err != nil {
		return err
	}
	pending, _ := body["pending"].(map[string]any)
	if c.Bool("json") || c.Bool("no-wait") {
		if c.Bool("json") {
			body["request_id"] = mapStr(pending, "request_id")
			return encodeJSON(c, body)
		}
		fmt.Fprintf(outWriter(c), "Sent a link to %s. Open it to link this machine.\n", email)
		return nil
	}
	w := outWriter(c)
	fmt.Fprintf(w, "Sent a link to %s. Open it to link this machine. Press Ctrl-C to stop waiting.\n", email)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
		var st map[string]any
		if err := client.GetJSON(request.BuildCloudStatusPath(), &st); err != nil {
			return err
		}
		if linked, _ := st["linked"].(bool); linked {
			fmt.Fprintf(w, "Linked device %s.\n", dash(mapStr(st, "device_name")))
			fmt.Fprintf(w, "Plan:      %s\n", dash(mapStr(st, "plan")))
			return nil
		}
		p, _ := st["pending"].(map[string]any)
		switch mapStr(p, "status") {
		case "pending":
		case "machine_limit":
			return errors.New(dash(mapStr(p, "message")))
		default:
			return errors.New("the link request ended; run the command again")
		}
	}
}

func runCloudUnlink(_ context.Context, c *cli.Command) error {
	confirm, err := confirmed(c, "unlinks this daemon from the cloud; remote clients lose access")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildCloudUnlink(confirm), nil); err != nil {
		return err
	}
	fmt.Fprintln(outWriter(c), "Unlinked from the cloud.")
	return nil
}

func runCloudAddresses(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Addresses []map[string]any `json:"addresses"`
	}
	if err := client.GetJSON(request.BuildCloudAddressesPath(c.Bool("reveal")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"ID", "Workspace", "Address", "Created"})
	for _, a := range body.Addresses {
		tbl.AppendRow(table.Row{
			mapStr(a, "id"), mapStr(a, "workspace_id"), mapStr(a, "address"), mapStr(a, "created_at"),
		})
	}
	renderTable(tbl)
	return nil
}

// featureList renders the granted feature names of one status body.
func featureList(body map[string]any) string {
	items, _ := body["features"].([]any)
	if len(items) == 0 {
		return "-"
	}
	parts := make([]string, len(items))
	for i, f := range items {
		parts[i] = fmt.Sprint(f)
	}
	return strings.Join(parts, ", ")
}

func runServiceInstall(_ context.Context, c *cli.Command) error {
	if err := appStateFor(c).errIfRemoteSticky(); err != nil {
		return err
	}
	return appStateFor(c).platform.Install(platform.InstallOpts{
		NoTray: c.Bool("no-tray"),
		Bin:    c.String("bin"),
	})
}

func runServiceStatus(_ context.Context, c *cli.Command) error {
	osStatus := ""
	osErr := ""
	st, err := appStateFor(c).platform.Status()
	if err != nil {
		osErr = err.Error()
	} else {
		osStatus = st
	}
	var apiBody map[string]any
	apiErr := ""
	client, err := clientFor(c)
	if err != nil {
		apiErr = err.Error()
	} else if err := client.GetJSON(request.BuildSystemHealthPath(), &apiBody); err != nil {
		apiErr = err.Error()
	}
	if c.Bool("json") {
		out := map[string]any{}
		if osStatus != "" {
			out["os"] = osStatus
		}
		if osErr != "" {
			out["os_error"] = osErr
		}
		if apiErr != "" {
			out["api_error"] = apiErr
		} else {
			out["api"] = apiBody
		}
		return encodeJSON(c, out)
	}
	if osErr != "" {
		fmt.Fprintf(c.Root().ErrWriter, "os: %v\n", osErr)
	} else {
		fmt.Println(osStatus)
	}
	if apiErr != "" {
		fmt.Printf("api: unreachable (%v)\n", apiErr)
		return nil
	}
	fmt.Printf("api: status=%v version=%v drain=%v\n", apiBody["status"], apiBody["version"], apiBody["drain_state"])
	return nil
}

func runServiceLogs(_ context.Context, c *cli.Command) error {
	logFile := home.DaemonLogPath()
	if _, err := os.Stat(logFile); os.IsNotExist(err) {
		return fmt.Errorf("log file not found: %s (start the service once)", logFile)
	}
	args := []string{"-n", fmt.Sprintf("%d", c.Int("lines"))}
	if c.Bool("follow") {
		args = append(args, "-f")
	}
	args = append(args, logFile)
	cmd := exec.Command("tail", args...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	streamServiceLog(c.Root().Writer, stdout, c.String("level"), c.String("grep"), c.Bool("json"))
	return cmd.Wait()
}

func runServiceMigrateDB(_ context.Context, _ *cli.Command) error {
	if err := home.EnsureDirs(); err != nil {
		return err
	}
	st, err := store.Open()
	if err != nil {
		return err
	}
	defer st.Close()
	v, err := st.SchemaVersion()
	if err != nil {
		return err
	}
	fmt.Printf("schema_version=%d path=%s\n", v, st.Path())
	return nil
}

// streamServiceLog filters daemon log lines (plain or slog JSON).
func streamServiceLog(w io.Writer, r io.Reader, level, grep string, raw bool) {
	level = strings.ToUpper(strings.TrimSpace(level))
	grep = strings.ToLower(grep)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if level != "" {
			if !lineHasLevel(line, level) {
				continue
			}
		}
		if grep != "" && !strings.Contains(strings.ToLower(line), grep) {
			continue
		}
		_ = raw // raw kept for flag parity; lines are already plain/JSON as written
		fmt.Fprintln(w, line)
	}
}

func lineHasLevel(line, want string) bool {
	// slog JSON: "level":"INFO" or plain text containing INFO
	if strings.Contains(strings.ToUpper(line), `"LEVEL":"`+want+`"`) {
		return true
	}
	if strings.Contains(strings.ToUpper(line), want) {
		return true
	}
	var raw map[string]any
	if json.Unmarshal([]byte(line), &raw) == nil {
		if lv, ok := raw["level"].(string); ok && strings.EqualFold(lv, want) {
			return true
		}
	}
	return false
}

// runDaemonProcess runs the daemon. Under launchd it also starts the tray,
// so that the tray shows whenever the service runs.
func runDaemonProcess(ctx context.Context, c *cli.Command) error {
	st := appStateFor(c)
	if err := st.errIfRemoteSticky(); err != nil {
		return err
	}
	if os.Getenv("XPC_SERVICE_NAME") == platform.DaemonLabel {
		if err := st.platform.StartTray(); err != nil {
			st.log.Warn("tray start failed", "err", err)
		}
	}
	return runDaemon(ctx, c)
}

// setLogLevel installs the default slog handler at the requested level.
// Routine tray polls log at debug, so "debug" is what surfaces them.
func setLogLevel(name string) error {
	var level slog.Level
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "info":
		level = slog.LevelInfo
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return fmt.Errorf("log-level %q: want debug|info|warn|error", name)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	return nil
}

func runDaemon(parent context.Context, c *cli.Command) error {
	if err := home.EnsureDirs(); err != nil {
		return err
	}
	lock, err := home.AcquireDaemonLock()
	if err != nil {
		return err
	}
	defer lock.Release()
	if err := setLogLevel(c.String("log-level")); err != nil {
		return err
	}
	// Go raises the open-file limit for this process only. A child process
	// keeps the old limit, 256 under launchd, until the limit is set again.
	if lim, err := platform.RaiseFileLimit(); err != nil {
		slog.Default().Warn("system.file_limit", "source", "cli", "err", err)
	} else {
		slog.Default().Info("system.file_limit", "source", "cli", "soft", lim.Cur, "hard", lim.Max)
	}
	// First run seeds config.yaml so there is a real file to edit. Defaults
	// still apply when it is absent; this only removes the "missing" state.
	if created, err := config.Seed(); err != nil {
		appStateFor(c).log.Warn("config seed", "error", err)
	} else if created {
		fmt.Fprintf(os.Stderr, "wrote default config → %s\n", config.ConfigPath())
	}
	st, err := store.Open()
	if err != nil {
		return err
	}
	defer st.Close()

	drainFlag, _, _ := st.GetFlag("drain")
	shadow := c.Bool("shadow")
	drain := drainFlag == "1" || shadow
	extSet := appStateFor(c).ext
	lib, err := elements.New(elements.FS())
	if err != nil {
		return err
	}
	cp := daemon.New(st, daemon.Options{Shadow: shadow, Drain: drain, Ext: extSet, Version: api.Version, Elements: lib})
	if cat, err := apps.LoadViewCatalog(lib); err != nil {
		slog.Warn("app views are not checked", "source", "apps", "err", err)
	} else {
		cp.Apps.WithCatalog(cat)
	}
	opts := api.Options{Shadow: shadow, Drain: drain, Ext: extSet, Elements: lib}
	// Only a daemon that launchd runs can restart itself.
	if os.Getenv("XPC_SERVICE_NAME") == platform.DaemonLabel {
		opts.Restarter = appStateFor(c).platform
	}
	srv := api.New(st, opts)
	// Share control-plane services so API and workers see the same state.
	srv.BindControlPlane(cp.Runs, cp.Workspaces, cp.Connectors, cp.Schedule, cp.Alerts, cp.Files, cp.Skills, cp.Conversations, cp.Audience, cp.Harness, cp.Email, cp.Cloud, cp.Webhooks, cp.Launcher, cp.Requests, cp.ArtifactModel, cp.Journal, cp.Questions)
	srv.BindFollowUps(cp.FollowUps)
	srv.BindDrafts(cp.Drafts)
	srv.BindSecrets(cp.Secrets)
	srv.BindChains(cp.Chains)
	srv.BindArtifacts(cp.Artifacts)
	srv.BindApps(cp.Apps)
	srv.BindSignIn(cp.SignIn)
	// A nil renderer is safe: it then draws no PNG.
	icons := apps.NewIcons(apps.DefaultDesignKit(), srv.Charts())
	cp.Apps.WithIcons(icons)
	srv.BindAppSupervisor(cp.AppSupervisor)
	srv.BindAppApprovals(cp.AppApprovals)
	srv.BindAppReviews(cp.AppReviews)
	srv.BindAppRecords(cp.AppRecords)
	srv.BindAppFiles(cp.AppFiles)
	srv.BindAppSchedules(cp.AppSchedules)
	srv.BindAppNotices(cp.AppNotifier, cp.AppTokens)
	srv.BindAppChats(cp.AppChats)
	srv.BindShares(cp.Shares.WithRuntime(lib))
	srv.BindSharePasswords(cp.SharePasswords)
	srv.BindDecisions(cp.Decisions)
	srv.BindCatalog(cp.Catalog)
	srv.BindState(cp.State)
	srv.BindUsage(cp.Usage)
	srv.BindOnboarding(cp.Onboarding)
	srv.BindPauses(cp.Pauses)
	srv.BindToolbed(cp.Toolbed)
	srv.BindSpeech(cp.Speech)
	srv.BindRunItems(cp.RunItems)
	srv.BindFolders(cp.Folders)
	srv.BindLinks(cp.Links)
	srv.BindOutbox(cp.Outbox)
	srv.BindChannels(cp.Channels)
	srv.BindRouter(cp.Router)
	srv.BindAssistant(cp)
	pc, err := phoneCloud(c)
	if err != nil {
		return err
	}
	if err := cp.StartPhones(srv.Root(), pc); err != nil {
		appStateFor(c).log.Warn("phones", "error", err)
	}
	srv.BindMobile(cp.Mobile)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	startParentWatch(cancel, c.Int("parent-pid"))
	// The cli sessions live in the visor service, so they survive a restart
	// of the daemon.
	if vc, err := ensureVisor(ctx); err == nil {
		cp.Runs.SetSessionHost(vc)
		defer vc.Close(context.Background()) //nolint:errcheck // Close of a client always gives nil
	} else if !errors.Is(err, errNoVisorService) {
		appStateFor(c).log.Warn("visor service", "error", err)
	}
	cp.Start(ctx)

	bind, err := resolveDaemonBind(c.String("listen"))
	if err != nil {
		cp.Stop()
		return err
	}
	var addr string
	if bind.Cert != "" {
		addr, err = srv.ListenAndServeTLS(bind.Addr, bind.Cert, bind.Key)
	} else {
		addr, err = srv.ListenAndServe(bind.Addr)
	}
	if err != nil {
		cp.Stop()
		return err
	}
	if err := srv.WriteAPIJSON(addr); err != nil {
		cp.Stop()
		return err
	}
	// The app address is a second listener. A bind failure does not stop the
	// daemon: the apps are then not reachable.
	// The PATH comes first: a person, a package manager, or a test puts the program there. A
	// program of another version than the server warns before its JSON, and Tailnet reads past
	// that line.
	search := os.Getenv("PATH") + string(os.PathListSeparator) + tailscaleAppDir
	apl := apps.NewListener(cp.Apps, cp.Artifacts, apps.ListenerOptions{Elements: lib, Icons: icons, Records: cp.AppRecords, Files: cp.AppFiles, Snapshots: cp.AppSnapshots, Viewers: apps.NewViewers(cp.Audience), SignIn: cp.SignIn, Tailnet: apps.NewTailnet(search),
		UIOrigins: func(node string) []string {
			return slices.Concat(apps.UIOrigins(bind.Scheme, addr, node), bind.Cfg.Apps.UIOriginList())
		}, Approvals: cp.AppApprovals})
	// The listener answers writes of apps.network, also when its bind failed.
	srv.BindAppsListener(apl)
	// The server answers the page bridge of the apps on the app address.
	apl.SetBridge(srv)
	apl.SetChat(cp.AppChats)
	if _, err := apl.ListenAndServe(bind.Cfg.Apps.ListenAddr()); err != nil {
		slog.Default().Error("apps.listen_failed", "source", "apps", "addr", bind.Cfg.Apps.ListenAddr(), "err", err)
	} else if shadow {
		// A shadow daemon changes no rule of the node. The mode stays in the config.
	} else if err := apl.ApplyNetwork(ctx, bind.Cfg.Apps.NetworkMode()); err != nil {
		// The mode stays in the config. The next start, or a write of apps.network, applies it again.
		slog.Default().Error("apps.network_failed", "source", "apps", "mode", bind.Cfg.Apps.NetworkMode(), "err", err)
	} else {
		// The first page of the apps does not wait for a read of the node.
		apl.WarmNetwork(ctx)
	}
	// A route of a service asks the supervisor for the service of its app.
	apl.SetBackends(cp.AppSupervisor)
	// A service gets the address of its app on the private network.
	cp.AppSupervisor.SetAddresses(apl)
	appStateFor(c).appendBusEvent(st, "system.started")
	fmt.Fprintf(os.Stderr, "trebid listening on %s://%s (home=%s shadow=%v)\n",
		bind.Scheme, addr, home.Base(), shadow)
	fmt.Fprintf(os.Stderr, "api.json → %s\n", home.APIJSONPath())

	_ = os.WriteFile(filepath.Join(home.Base(), "trebid.pid"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-ch:
	case <-ctx.Done():
	}
	appStateFor(c).appendBusEvent(st, "system.stopping")
	// Stop the app address first, so that no request reaches a service of an
	// app while the supervisor of the apps stops.
	appsCtx, appsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer appsCancel()
	_ = apl.Shutdown(appsCtx) // the daemon stops now; a request that is still open ends with it
	cp.Stop()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	return srv.Shutdown(shutCtx)
}

type daemonBind struct {
	Addr   string
	Cert   string
	Key    string
	Scheme string
	Cfg    *config.Config // the loaded config
}

// resolveDaemonBind prefers --listen; otherwise api.host:api.port. Non-loopback
// requires TLS files or api.tls.insecure (B28). Cfg is the loaded config.
func resolveDaemonBind(flag string) (daemonBind, error) {
	cfg, err := config.Load()
	if err != nil {
		return daemonBind{}, err
	}
	addr := strings.TrimSpace(flag)
	if addr == "" {
		addr = cfg.API.ListenAddr()
	}
	if err := config.BindGuard(addr, cfg.API); err != nil {
		return daemonBind{}, err
	}
	cert, key, err := cfg.API.TLSFiles()
	if err != nil {
		return daemonBind{}, err
	}
	if cert != "" {
		if _, err := os.Stat(cert); err != nil {
			return daemonBind{}, fmt.Errorf("api.tls.cert: %w", err)
		}
		if _, err := os.Stat(key); err != nil {
			return daemonBind{}, fmt.Errorf("api.tls.key: %w", err)
		}
	}
	scheme := "http"
	if cert != "" {
		scheme = "https"
	}
	return daemonBind{Addr: addr, Cert: cert, Key: key, Scheme: scheme, Cfg: cfg}, nil
}

func (s *appState) appendBusEvent(st *store.Store, topic string) {
	if _, err := st.Append(context.Background(), store.BusEvent{Topic: topic}); err != nil {
		s.log.Warn("bus append", "error", err)
	}
}

const parentFDEnv = "TREBI_PARENT_FD"

// tailscaleAppDir is the folder of the program of the macOS app of
// Tailscale. Only a manual step in the app puts the program on the PATH, so
// the daemon looks there after the PATH.
const tailscaleAppDir = "/Applications/Tailscale.app/Contents/MacOS"

// startParentWatch cancels when the eval (or other) parent dies, including
// SIGKILL: the parent holds the write end of a pipe passed as ExtraFiles.
func startParentWatch(cancel context.CancelFunc, parentPID int) {
	if parentPID <= 0 {
		parentPID, _ = strconv.Atoi(os.Getenv("TREBI_PARENT_PID"))
	}
	var fd *os.File
	if v := os.Getenv(parentFDEnv); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 3 {
			fd = os.NewFile(uintptr(n), "parent-watch")
		}
	}
	if parentPID <= 0 && fd == nil {
		return
	}
	go watchParent(cancel, parentPID, fd)
}

func watchParent(cancel context.CancelFunc, pid int, fd *os.File) {
	if fd != nil {
		buf := make([]byte, 1)
		_, _ = fd.Read(buf)
		cancel()
		return
	}
	if pid <= 0 {
		return
	}
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		if !processAlive(pid) {
			cancel()
			return
		}
	}
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

const githubLatestURL = "https://api.github.com/repos/trebi-ai/trebi/releases/latest"

// newUpdater builds the updater for the app that holds exe.
func newUpdater(exe string, agents update.Agents) *update.Updater {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	client := &http.Client{}
	return update.New(api.Version, update.NewGitHub(client, githubLatestURL).Latest,
		update.WithBundle(platform.AppBundle(exe)),
		update.WithHTTP(client),
		update.WithDaemon(update.NewDaemonAPI(tray.DaemonURL, client)),
		update.WithAgents(agents))
}
