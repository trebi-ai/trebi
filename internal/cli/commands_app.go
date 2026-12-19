package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/home"
)

// appCommand is the `trebi app` group. exec replaces the process of a subcommand that runs a tool of an app, and nil is syscall.Exec. No subcommand uses it now.
func appCommand(exec func(path string, argv, env []string) error) *cli.Command {
	return &cli.Command{
		Name:  "app",
		Usage: "check the bundle of an app before its save",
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
		},
	}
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
	uv := apps.NewUV(filepath.Join(home.ToolbedDir(), "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), home.UVCacheDir(), home.UVPythonDir())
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
