package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"
)

func backupCommand() *cli.Command {
	jsonFlag := []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}}
	inWorkspace := append([]cli.Flag{&cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}}, jsonFlag...)
	restoreFlags := append([]cli.Flag{
		&cli.StringSliceFlag{Name: "part", Usage: "only this agent, or shared for the other files (repeatable)"},
		&cli.BoolFlag{Name: "stop-runs", Usage: "stop the runs and chats that work now"},
		&cli.BoolFlag{Name: "take-over", Usage: "take the workspace from the machine that has it; that machine stops it"},
		&cli.BoolFlag{Name: "start", Usage: "start the jobs at the end; without it they wait for trebi backup start"},
		forceFlag("required; replaces the present state of the workspace"),
	}, jsonFlag...)
	return &cli.Command{
		Name:  "backup",
		Usage: "nightly backups of the workspaces in Trebi Cloud, locked with a recovery key",
		Commands: []*cli.Command{
			{Name: "status", Usage: "show the state of the backups", Flags: jsonFlag, Action: runBackupStatus},
			{Name: "on", Usage: "turn on the backups of this machine, or of one workspace", ArgsUsage: "[workspace|machine]", Flags: jsonFlag, Action: runBackupSwitch(true)},
			{Name: "off", Usage: "turn off the backups of this machine, or of one workspace", ArgsUsage: "[workspace|machine]", Flags: jsonFlag, Action: runBackupSwitch(false)},
			{Name: "now", Usage: "start a backup now", ArgsUsage: "[workspace|machine]", Flags: jsonFlag, Action: runBackupNow},
			{Name: "storage", Usage: "show what uses the room", Flags: jsonFlag, Action: runBackupStorage},
			{Name: "leave-out", Usage: "leave a folder or a file of the workspace (-w) out of the next backups", ArgsUsage: "<path>",
				Flags: append([]cli.Flag{&cli.BoolFlag{Name: "put-back", Usage: "back it up again"}}, inWorkspace...), Action: runBackupLeaveOut},
			{Name: "sets", Usage: "list all backup sets of the account", Flags: jsonFlag, Action: runBackupSets},
			{Name: "days", Usage: "list the backups of one set", ArgsUsage: "<set>", Flags: jsonFlag, Action: runBackupDays},
			{Name: "delete-set", Usage: "delete all backups of one set", ArgsUsage: "<set>",
				Flags: []cli.Flag{forceFlag("required; deletes the backups in Trebi Cloud")}, Action: runBackupDeleteSet},
			{Name: "reset", Usage: "delete all backups of the account, so that a new recovery key can start",
				Flags: []cli.Flag{forceFlag("required; deletes the backups of each machine of the account")}, Action: runBackupReset},
			{Name: "op", Usage: "show one backup operation", ArgsUsage: "<id>", Flags: jsonFlag, Action: backupOpAction(request.BuildBackupOp)},
			{Name: "cancel", Usage: "stop a backup operation", ArgsUsage: "<id>", Flags: jsonFlag, Action: backupOpAction(request.BuildBackupCancel)},
			{Name: "save-file", Usage: "write the workspace (-w) to one locked file", ArgsUsage: "<path>", Flags: inWorkspace, Action: runBackupSaveFile},
			{Name: "day", Usage: "show what changed since one backup, for each agent", ArgsUsage: "<set> <day>", Flags: jsonFlag, Action: runBackupDay},
			{Name: "files", Usage: "list the files that one backup holds of an agent, or of the shared files", ArgsUsage: "<set> <day> <agent|shared>",
				Flags: append([]cli.Flag{&cli.StringFlag{Name: "after", Usage: "start after this path"}}, jsonFlag...), Action: runBackupFiles},
			{Name: "restore", Usage: "put back workspaces, or agents of one workspace", ArgsUsage: "<set>...",
				Flags: append([]cli.Flag{&cli.StringFlag{Name: "day", Usage: "a backup id or a date; the default is the newest backup"}}, restoreFlags...), Action: runBackupRestore},
			{Name: "restore-file", Usage: "put back the workspace of a locked file", ArgsUsage: "<path>", Flags: restoreFlags, Action: runBackupRestoreFile},
			{Name: "needs", Usage: "list what the restored workspaces need on this machine", Flags: jsonFlag, Action: runBackupNeeds},
			{Name: "start", Usage: "start the jobs of the restored workspaces", Flags: jsonFlag, Action: runBackupStart},
			{Name: "key", Usage: "the recovery key; only for a person in a terminal", Commands: []*cli.Command{
				{Name: "show", Usage: "show the recovery key, and make it when there is none", Action: runBackupKeyShow},
				{Name: "enter", Usage: "enter the recovery key of the account; it asks for the key", Action: runBackupKeyEnter},
				{Name: "fetch", Usage: "get the recovery key from a connected machine", ArgsUsage: "<machine>", Action: runBackupKeyFetch},
			}},
		},
	}
}

func runBackupStatus(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildBackupStatus(), printBackupStatus)
}

func runBackupSwitch(on bool) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		ref := c.Args().First()
		if ref == "" {
			return show(c, request.BuildBackupSet(&on, nil), printBackupStatus)
		}
		set, err := backupSet(c, ref)
		if err != nil {
			return err
		}
		return show(c, request.BuildBackupSet(nil, map[string]any{set: on}), printBackupStatus)
	}
}

func runBackupNow(_ context.Context, c *cli.Command) error {
	set := c.Args().First()
	if set != "" {
		var err error
		if set, err = backupSet(c, set); err != nil {
			return err
		}
	}
	return show(c, request.BuildBackupRun(set), printBackupOp)
}

func runBackupStorage(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildBackupStorage(), printBackupStorage)
}

func runBackupLeaveOut(_ context.Context, c *cli.Command) error {
	path := c.Args().First()
	if path == "" {
		return errors.New("usage: trebi backup leave-out <path> [--put-back] -w <workspace>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws, err := resolveWorkspaceID(c, client)
	if err != nil {
		return err
	}
	return show(c, request.BuildBackupLeaveOut(ws, path, !c.Bool("put-back")), printBackupStorage)
}

func runBackupSets(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildBackupSets(), func(w io.Writer, a backup.AccountSets) error {
		if !a.KeyOK && len(a.Sets) > 0 {
			fmt.Fprintln(w, "This machine does not have the recovery key of these backups.")
		}
		return printBackupSets(w, a.Sets)
	})
}

func runBackupDays(_ context.Context, c *cli.Command) error {
	set := c.Args().First()
	if set == "" {
		return errors.New("usage: trebi backup days <set>")
	}
	return show(c, request.BuildBackupDays(set), func(w io.Writer, body struct {
		Days []backup.Day `json:"days"`
	}) error {
		tbl := newTable(w, []string{"ID", "Taken", "New", "Kept as"})
		for _, d := range body.Days {
			tbl.AppendRow(table.Row{d.ID, backupTime(&d.TakenAt), backupSize(d.NewBytes), d.Group})
		}
		renderTable(tbl)
		return nil
	})
}

func runBackupDeleteSet(_ context.Context, c *cli.Command) error {
	set := c.Args().First()
	if set == "" {
		return errors.New("usage: trebi backup delete-set <set> --force")
	}
	return backupDelete(c, "deletes all backups of "+set+" in Trebi Cloud", func(confirm bool) request.HTTPRequest {
		return request.BuildBackupSetDelete(set, confirm)
	})
}

func runBackupReset(_ context.Context, c *cli.Command) error {
	return backupDelete(c, "deletes all backups of the account, also those of other machines", request.BuildBackupReset)
}

func backupDelete(c *cli.Command, what string, build func(confirm bool) request.HTTPRequest) error {
	confirm, err := confirmed(c, what)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(build(confirm), nil); err != nil {
		return err
	}
	fmt.Fprintln(outWriter(c), "Deleted.")
	return nil
}

func backupOpAction(build func(id string) request.HTTPRequest) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		id := c.Args().First()
		if id == "" {
			return errors.New("operation id required")
		}
		return show(c, build(id), printBackupOp)
	}
}

func runBackupSaveFile(_ context.Context, c *cli.Command) error {
	path := c.Args().First()
	if path == "" {
		return errors.New("usage: trebi backup save-file <path> -w <workspace>")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws, err := resolveWorkspaceID(c, client)
	if err != nil {
		return err
	}
	return show(c, request.BuildBackupSaveFile(ws, path), printBackupOp)
}

func runBackupDay(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi backup day <set> <day>")
	}
	return show(c, request.BuildBackupDay(c.Args().Get(0), c.Args().Get(1)), func(w io.Writer, d backup.DayDetail) error {
		fmt.Fprintf(w, "Backup %s of %s\nSince then: %d runs, %d files changed. %d runs or chats work now.\n",
			d.ID, backupTime(&d.TakenAt), d.Compare.RunsSince, d.Compare.FilesChanged, d.Compare.RunningNow)
		tbl := newTable(w, []string{"Part", "Files changed"})
		for _, p := range d.Parts {
			n := "-"
			if p.FilesChanged != nil {
				n = strconv.Itoa(*p.FilesChanged)
			}
			tbl.AppendRow(table.Row{p.Name, n})
		}
		renderTable(tbl)
		return nil
	})
}

func runBackupFiles(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 3 {
		return errors.New("usage: trebi backup files <set> <day> <agent|shared>")
	}
	return show(c, request.BuildBackupFiles(c.Args().Get(0), c.Args().Get(1), c.Args().Get(2), c.String("after")), func(w io.Writer, f backup.Files) error {
		tbl := newTable(w, []string{"File", "Size", "Changed"})
		for _, x := range f.Files {
			tbl.AppendRow(table.Row{x.Path, backupSize(x.Size), backupTime(&x.ModifiedAt)})
		}
		renderTable(tbl)
		if f.Next != "" {
			fmt.Fprintf(w, "More files: --after %q\n", f.Next)
		}
		return nil
	})
}

func runBackupRestore(_ context.Context, c *cli.Command) error {
	if !c.Args().Present() {
		return errors.New("usage: trebi backup restore <set>... [--day <day>] --force")
	}
	items := []map[string]any{}
	for _, set := range c.Args().Slice() {
		items = append(items, map[string]any{"set": set, "day": c.String("day")})
	}
	return backupRestore(c, "puts back "+strings.Join(c.Args().Slice(), ", "), map[string]any{"items": items})
}

// runBackupRestoreFile reads the file first, so that the question names the workspace.
func runBackupRestoreFile(_ context.Context, c *cli.Command) error {
	path := c.Args().First()
	if path == "" {
		return errors.New("usage: trebi backup restore-file <path> --force")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var file backup.OpenedFile
	if err := client.DoHTTP(request.BuildBackupFileOpen(path), &file); err != nil {
		return err
	}
	if !file.KeyOK {
		return errors.New("the recovery key of this machine does not open this file: a person enters the key in Settings, Backups")
	}
	return backupRestore(c, "puts back "+file.Sets[0].Name+" from "+backupTime(file.Sets[0].LastAt), map[string]any{"file": path})
}

func backupRestore(c *cli.Command, what string, body map[string]any) error {
	confirm, err := confirmed(c, what+"; the later changes of a workspace on this machine go away")
	if err != nil {
		return err
	}
	if parts := c.StringSlice("part"); len(parts) > 0 {
		body["parts"] = parts
	}
	body["keep_paused"], body["stop_runs"], body["take_over"] = !c.Bool("start"), c.Bool("stop-runs"), c.Bool("take-over")
	return show(c, request.BuildBackupRestore(body, confirm), printBackupOp)
}

func runBackupNeeds(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildBackupNeeds(), func(w io.Writer, n backup.Needs) error {
		tbl := newTable(w, []string{"Need", "Detail", "Done"})
		for _, x := range n.Needs {
			done := "no"
			if x.Done {
				done = "yes"
			}
			tbl.AppendRow(table.Row{x.Title, x.Detail, done})
		}
		renderTable(tbl)
		if len(n.Paused) > 0 {
			fmt.Fprintf(w, "%d workspaces wait. Start them with: trebi backup start\n", len(n.Paused))
		}
		return nil
	})
}

func runBackupStart(_ context.Context, c *cli.Command) error {
	return show(c, request.BuildBackupStart(), func(w io.Writer, body struct {
		Started []string `json:"started"`
	}) error {
		fmt.Fprintf(w, "Started %d workspaces.\n", len(body.Started))
		return nil
	})
}

func runBackupKeyShow(_ context.Context, c *cli.Command) error {
	client, err := backupKeyClient(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildBackupKey(""), nil); err != nil {
		return err
	}
	var body struct {
		Key string `json:"key"`
	}
	if err := client.DoHTTP(request.BuildBackupKey("reveal"), &body); err != nil {
		return err
	}
	fmt.Printf("%s\n\nWithout this key, no person can open your backups. Keep it in a password manager.\nDid you save it? [y/N] ", body.Key)
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") {
		return nil
	}
	return client.DoHTTP(request.BuildBackupKey("saved"), nil)
}

func runBackupKeyEnter(_ context.Context, c *cli.Command) error {
	if c.Args().Present() {
		return errors.New("trebi backup key enter takes no key: it asks for it")
	}
	client, err := backupKeyClient(c)
	if err != nil {
		return err
	}
	fmt.Print("Recovery key (hidden): ")
	key, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildBackupKeyEnter(string(key)), nil); err != nil {
		return err
	}
	fmt.Println("This machine has the recovery key.")
	return nil
}

func runBackupKeyFetch(_ context.Context, c *cli.Command) error {
	machine := c.Args().First()
	if machine == "" {
		return errors.New("usage: trebi backup key fetch <machine>")
	}
	client, err := backupKeyClient(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildBackupKeyFetch(machine), nil); err != nil {
		return err
	}
	fmt.Println("This machine has the recovery key.")
	return nil
}

// backupKeyClient refuses a run and a pipe: an assistant session can have no
// run token, but it has no terminal.
func backupKeyClient(c *cli.Command) (*APIClient, error) {
	if os.Getenv("TREBI_RUN_TOKEN") != "" || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return nil, errors.New("the recovery key is for a person: use Settings, Backups, or run this command in a terminal")
	}
	return clientFor(c)
}

// backupSet finds a set of this machine by its id, by the name of the
// workspace, or by the word machine.
func backupSet(c *cli.Command, ref string) (string, error) {
	client, err := clientFor(c)
	if err != nil {
		return "", err
	}
	var st backup.Status
	if err := client.DoHTTP(request.BuildBackupStatus(), &st); err != nil {
		return "", err
	}
	for _, s := range st.Sets {
		if s.Set == ref || s.Kind == ref || s.Kind == "workspace" && strings.EqualFold(s.Name, ref) {
			return s.Set, nil
		}
	}
	return "", fmt.Errorf("no backup set %q on this machine; see trebi backup status", ref)
}

func printBackupStatus(w io.Writer, st backup.Status) error {
	fmt.Fprintf(w, "Backups: %s\n", st.State)
	switch {
	case !st.Allowed:
		fmt.Fprintln(w, "Backups need Trebi Pro Cloud.")
	case !st.Linked:
		fmt.Fprintln(w, "This machine is not linked to Trebi Cloud.")
	case !st.Key.Present, st.Key.SavedAt == nil:
		fmt.Fprintln(w, "Save the recovery key first: Settings, Backups.")
	}
	if st.Last != nil {
		fmt.Fprintf(w, "Last: %s, %s sent\n", backupTime(&st.Last.At), backupSize(st.Last.SentBytes))
	}
	if st.NextAt != nil {
		fmt.Fprintf(w, "Next: %s\n", backupTime(st.NextAt))
	}
	if st.Usage != nil {
		fmt.Fprintf(w, "Room: %s of %s\n", backupSize(st.Usage.Bytes), backupSize(st.Usage.QuotaBytes))
	}
	return printBackupSets(w, st.Sets)
}

func printBackupSets(w io.Writer, sets []backup.Set) error {
	tbl := newTable(w, []string{"Set", "Name", "On", "Size", "Machine", "Last backup", "Problem"})
	for _, s := range sets {
		on, problem := "yes", ""
		if !s.On {
			on = "no"
		}
		if s.Error != nil {
			problem = s.Error.Message
		}
		tbl.AppendRow(table.Row{s.Set, s.Name, on, backupSize(s.Bytes), s.Machine, backupTime(s.LastAt), dash(problem)})
	}
	renderTable(tbl)
	return nil
}

func printBackupStorage(w io.Writer, st backup.Storage) error {
	fmt.Fprintf(w, "%s of %s\n", backupSize(st.Bytes), backupSize(st.QuotaBytes))
	tbl := newTable(w, []string{"Workspace", "Folder", "In the backup", "On the disk", "Files", "Left out"})
	for _, f := range st.Folders {
		out := ""
		if f.Out {
			out = "yes"
		}
		tbl.AppendRow(table.Row{f.Workspace, f.Path, backupSize(f.Bytes), backupSize(f.DiskBytes), f.Files, out})
	}
	renderTable(tbl)
	fmt.Fprintf(w, "Other files: %s\nHistory: %s\nOther: %s\nThis machine: %s\n", backupSize(st.Rest.FilesBytes),
		backupSize(st.Rest.HistoryBytes), backupSize(st.Rest.OtherBytes), backupSize(st.Rest.SharedBytes))
	return nil
}

func printBackupOp(w io.Writer, op backup.Op) error {
	fmt.Fprintf(w, "Operation %s: %s (%s), %s of %s\n", op.ID, op.State, op.Phase, backupSize(op.DoneBytes), backupSize(op.TotalBytes))
	if op.Error != nil {
		fmt.Fprintln(w, op.Error.Message)
	}
	for _, it := range op.Items {
		line := "  " + it.Name + ": " + it.State
		if it.Error != nil {
			line += " (" + it.Error.Message + ")"
		}
		fmt.Fprintln(w, line)
	}
	return nil
}

func backupTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func backupSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d KB", (n+1023)>>10)
	}
}
