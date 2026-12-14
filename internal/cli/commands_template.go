package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"
)

func yesFlag(usage string) cli.Flag {
	return &cli.BoolFlag{Name: "yes", Aliases: []string{"y", "force", "f"}, Usage: usage}
}

func templateWorkspaceFlag() cli.Flag {
	return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}
}

// templateCommand is the CLI surface of the agent templates.
func templateCommand() *cli.Command {
	return &cli.Command{
		Name:  "template",
		Usage: "agent templates: folders that linked agents and jobs follow",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "scope", Usage: "workspace, global, installed, or official; picks the template when a name is in more than one source"},
		},
		Commands: slices.Concat(
			templateReadCommands(),
			templateShareCommands(),
			templateEditCommands(),
			[]*cli.Command{
				templateJobCommand(),
				{
					Name:     "file",
					Usage:    "files in a template folder (skills, MEMORY.md, scripts)",
					Commands: fileActionCommands("template", runTemplateFileList, runTemplateFileGet, runTemplateFilePut, runTemplateFileRemove),
				},
			},
		),
	}
}

// templateReadCommands are the commands that list, show, make, and copy.
func templateReadCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name: "list", Usage: "list templates",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "source", Usage: "keep one source: workspace, global, or official"},
				&cli.StringFlag{Name: "q", Usage: "words to search for"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateList,
		},
		{
			Name: "show", ArgsUsage: "<name>", Usage: "show one template",
			Flags:  []cli.Flag{templateWorkspaceFlag(), &cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
			Action: runTemplateShow,
		},
		{
			Name: "create", ArgsUsage: "<name>", Usage: "make a template (TEMPLATE.md from --file, or a stub)",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.BoolFlag{Name: "global", Usage: "make a global template, not one of the workspace"},
				&cli.StringFlag{Name: "title", Usage: "display title"},
				&cli.StringFlag{Name: "description", Usage: "one line about the template"},
				&cli.StringFlag{Name: "file", Usage: "TEMPLATE.md path"},
			},
			Action: runTemplateCreate,
		},
		{
			Name: "copy", ArgsUsage: "<name>", Usage: "copy a template into the workspace or into the global folder",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "to", Value: "workspace", Usage: "workspace or global"},
				&cli.StringFlag{Name: "as", Usage: "name of the copy (default: the same name)"},
			},
			Action: runTemplateCopy,
		},
	}
}

// templateShareCommands are the commands that move templates in and out.
func templateShareCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name: "export", ArgsUsage: "<name>", Usage: "pack a template into a bundle file to share",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "file to write (default: <name>-<version>.trebi-template here)"},
				&cli.StringFlag{Name: "to", Usage: "write the file into the workspace at this path, on the machine of the daemon"},
				&cli.StringFlag{Name: "version", Usage: "semantic version of the bundle (default: the publish file, then 0.0.<revision>)"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateExport,
		},
		{
			Name: "search", ArgsUsage: "[words]", Usage: "search the public template catalog",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringSliceFlag{Name: "tag", Usage: "keep templates with this tag: home, work, developer, or marketing (repeatable)"},
				&cli.StringFlag{Name: "publisher", Usage: "keep one publisher; trebi is the official templates"},
				&cli.BoolFlag{Name: "featured", Usage: "keep the featured templates"},
				&cli.BoolFlag{Name: "works-with", Usage: "keep the templates that work with the connections of the workspace"},
				&cli.IntFlag{Name: "limit", Usage: "most templates to show (default 50)"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateSearch,
		},
		{
			Name: "install", ArgsUsage: "<name>[@version]", Usage: "install a template from the public catalog; it stays read-only",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.BoolFlag{Name: "global", Usage: "install for all workspaces"},
				&cli.StringFlag{Name: "as", Usage: "install under another name"},
				yesFlag("install with no question"),
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateInstall,
		},
		{
			Name: "check", ArgsUsage: "<file|link>", Usage: "check a bundle file or a GitHub link before you import it; nothing is installed",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "id", Usage: "show the stored check with this id"},
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateCheck,
		},
		{
			Name: "import", ArgsUsage: "<file|link>", Usage: "install a template from a bundle file or a GitHub link; it stays read-only",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.BoolFlag{Name: "global", Usage: "install for all workspaces"},
				&cli.StringFlag{Name: "as", Usage: "install under another name"},
				yesFlag("install with no question"),
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateImport,
		},
		{
			Name: "update", ArgsUsage: "[<name>]", Usage: "look for new versions of installed templates; with a name, show the changes and install the update",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.BoolFlag{Name: "global", Usage: "use the install for all workspaces"},
				&cli.StringSliceFlag{Name: "value", Usage: "<agent>:<key>=<value> input value for an agent; the agent is <workspace id>/<agent> or a name (repeatable)"},
				yesFlag("install with no question"),
				&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
			},
			Action: runTemplateUpdate,
		},
		{
			Name: "lint", ArgsUsage: "<folder|file>", Usage: "check a template folder or a bundle file; works with no daemon",
			Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
			Action: runTemplateLint,
		},
	}
}

// templateEditCommands are the commands that change or delete a template.
func templateEditCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name: "set", ArgsUsage: "<name>", Usage: "replace TEMPLATE.md and job files in one write",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "file", Usage: "TEMPLATE.md path"},
				&cli.StringSliceFlag{Name: "job", Usage: "<job>=<JOB.md path> to add or replace a job (repeatable)"},
				&cli.StringSliceFlag{Name: "remove-job", Usage: "job to remove; linked jobs become own copies (repeatable)"},
				yesFlag("required with --remove-job"),
				ifMatchFlag(),
			},
			Action: runTemplateSet,
		},
		{
			Name: "patch", ArgsUsage: "<name>", Usage: "change fields of TEMPLATE.md",
			Flags: []cli.Flag{
				templateWorkspaceFlag(),
				&cli.StringFlag{Name: "title", Usage: "display title"},
				&cli.StringFlag{Name: "description", Usage: "one line about the template"},
				&cli.StringSliceFlag{Name: "input", Usage: "key:label[:type][!] input of the template; ! marks it required (repeatable; the list replaces the old one)"},
				&cli.StringFlag{Name: "harness", Usage: "default harness; a new harness clears the model and the effort"},
				&cli.StringFlag{Name: "model", Usage: "default model of the harness"},
				&cli.StringFlag{Name: "effort", Usage: "default effort of the harness"},
				&cli.StringFlag{Name: "memory", Usage: "on or off: memory of each new linked agent"},
				&cli.StringSliceFlag{Name: "connector", Usage: "default connector (repeatable; the list replaces the old one)"},
				&cli.StringSliceFlag{Name: "skill", Usage: "default skill (repeatable; the list replaces the old one)"},
				ifMatchFlag(),
			},
			Action: runTemplatePatch,
		},
		{
			Name: "delete", ArgsUsage: "<name>", Usage: "delete a template, or uninstall one with --scope installed; agents and jobs that follow it become own copies",
			Flags:  []cli.Flag{templateWorkspaceFlag(), yesFlag("required; deletes the template folder")},
			Action: runTemplateDelete,
		},
	}
}

// templateJobCommand is the "template job" group.
func templateJobCommand() *cli.Command {
	return &cli.Command{
		Name:  "job",
		Usage: "jobs of a template",
		Commands: []*cli.Command{
			{
				Name: "add", ArgsUsage: "<name> <job>", Usage: "add a job from --file (JOB.md) or --prompt",
				Flags: []cli.Flag{
					templateWorkspaceFlag(),
					&cli.StringFlag{Name: "file", Usage: "JOB.md path"},
					&cli.StringFlag{Name: "prompt", Usage: "job prompt"},
					&cli.StringFlag{Name: "title", Usage: "display title"},
					&cli.StringFlag{Name: "description", Usage: "one line about the job"},
					&cli.BoolFlag{Name: "memory", Usage: "turn on memory in each new linked job"},
					ifMatchFlag(),
				},
				Action: runTemplateJobAdd,
			},
			{
				Name: "patch", ArgsUsage: "<name> <job>", Usage: "change settings of a job and keep the rest of its JOB.md",
				Flags: []cli.Flag{
					templateWorkspaceFlag(),
					&cli.StringFlag{Name: "title", Usage: "display title"},
					&cli.StringFlag{Name: "description", Usage: "one line about the job"},
					&cli.StringFlag{Name: "harness", Usage: "harness of the job; a new harness clears the model and the effort"},
					&cli.StringFlag{Name: "model", Usage: "model of the harness"},
					&cli.StringFlag{Name: "effort", Usage: "effort of the harness"},
					&cli.StringFlag{Name: "memory", Usage: "on or off: memory of each new linked job"},
					&cli.StringSliceFlag{Name: "skill", Usage: "skill (repeatable; the list replaces the old one)"},
					&cli.StringSliceFlag{Name: "connector", Usage: "connector (repeatable; the list replaces the old one)"},
					ifMatchFlag(),
				},
				Action: runTemplateJobPatch,
			},
			{
				Name: "set", ArgsUsage: "<name> <job>", Usage: "replace JOB.md of a job",
				Flags:  []cli.Flag{templateWorkspaceFlag(), &cli.StringFlag{Name: "file", Usage: "JOB.md path"}, ifMatchFlag()},
				Action: runTemplateJobSet,
			},
			{
				Name: "delete", ArgsUsage: "<name> <job>", Usage: "remove a job; linked jobs become own copies",
				Flags:  []cli.Flag{templateWorkspaceFlag(), yesFlag("required; removes the job folder"), ifMatchFlag()},
				Action: runTemplateJobDelete,
			},
		},
	}
}

// templateRefOf reads the --scope and workspace flags for one template name.
func templateRefOf(c *cli.Command, name string) request.TemplateRef {
	return request.TemplateRef{Name: name, Scope: c.String("scope"), Workspace: workspaceFlag(c)}
}

// templateArgs reads the template name and the arguments after it.
func templateArgs(c *cli.Command, want int, usage string) (request.TemplateRef, []string, error) {
	args := c.Args().Slice()
	if len(args) < want || args[0] == "" {
		return request.TemplateRef{}, nil, fmt.Errorf("usage: trebi template %s", usage)
	}
	return templateRefOf(c, args[0]), args[1:], nil
}

// confirmYes reports --yes, and otherwise names what the call destroys.
func confirmYes(c *cli.Command, what string) (bool, error) {
	if c.Bool("yes") {
		return true, nil
	}
	return false, fmt.Errorf("this %s. Confirm with the user first, then re-run with --yes", what)
}

func runTemplateList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out struct {
		Templates []map[string]any `json:"templates"`
	}
	if err := client.DoHTTP(request.TemplateList(workspaceFlag(c), c.String("source"), c.String("q")), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	tbl := newTable(outWriter(c), []string{"Name", "Source", "Title", "Revision", "Agents", "Jobs"})
	for _, t := range out.Templates {
		agents, jobs := usedBy(t)
		tbl.AppendRow(table.Row{mapStr(t, "name"), mapStr(t, "source"), mapStr(t, "title"), mapStr(t, "revision"), agents, jobs})
	}
	renderTable(tbl)
	return nil
}

// usedBy counts the agents and the jobs that follow a template.
func usedBy(t map[string]any) (agents, jobs int) {
	u, _ := t["used_by"].(map[string]any)
	a, _ := u["agents"].([]any)
	j, _ := u["jobs"].([]any)
	return len(a), len(j)
}

func runTemplateShow(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "show <name>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateGet(ref), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	w := outWriter(c)
	agents, jobs := usedBy(out)
	fmt.Fprintf(w, "%s (%s, revision %s)\n%s\n", mapStr(out, "name"), mapStr(out, "source"), mapStr(out, "revision"), mapStr(out, "title"))
	if d := mapStr(out, "description"); d != "" {
		fmt.Fprintln(w, d)
	}
	if list, ok := out["inputs"].([]any); ok && len(list) > 0 {
		fmt.Fprintln(w, "\nInputs:")
		for _, raw := range list {
			in, _ := raw.(map[string]any)
			fmt.Fprintf(w, "  %s  %s  default=%q\n", mapStr(in, "key"), mapStr(in, "label"), mapStr(in, "default"))
		}
	}
	if list, ok := out["jobs"].([]any); ok && len(list) > 0 {
		fmt.Fprintln(w, "\nJobs:")
		for _, raw := range list {
			j, _ := raw.(map[string]any)
			fmt.Fprintf(w, "  %s  %s\n", mapStr(j, "name"), mapStr(j, "title"))
		}
	}
	fmt.Fprintf(w, "\nUsed by %d agents and %d jobs.\n", agents, jobs)
	return nil
}

func runTemplateCreate(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi template create <name> --title <title> [--global] [--file TEMPLATE.md]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	n := request.TemplateNew{Scope: "workspace", Workspace: workspaceFlag(c), Name: name, Title: c.String("title"), Description: c.String("description")}
	if c.Bool("global") {
		n.Scope, n.Workspace = "global", ""
	} else if n.Workspace == "" {
		return fmt.Errorf("workspace required: give --workspace or --global")
	}
	if path := c.String("file"); path != "" {
		if n.Content, err = readFileOrStdin(path); err != nil {
			return err
		}
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateCreate(n), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "made template %s (%s)\n", mapStr(out, "name"), mapStr(out, "source"))
	return nil
}

func runTemplateCopy(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "copy <name> [--to workspace|global] [--as <new>]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateCopy(ref, c.String("to"), c.String("as")), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "copied to %s (%s)\n", mapStr(out, "name"), mapStr(out, "source"))
	return nil
}

// checkView is the part of a template check that the CLI prints.
type checkView struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	URL     string `json:"url"`
	Trust   string `json:"trust"`
	Catalog *struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"catalog"`
	Updates   string `json:"updates"`
	CanImport bool   `json:"can_import"`
	Manifest  *struct {
		Name      string `json:"name"`
		Title     string `json:"title"`
		Version   string `json:"version"`
		Publisher string `json:"publisher"`
	} `json:"manifest"`
	Needs []struct {
		Name      string `json:"name"`
		Installed bool   `json:"installed"`
		InCatalog bool   `json:"in_catalog"`
	} `json:"needs"`
	Conflicts []struct {
		Scope       string `json:"scope"`
		WorkspaceID string `json:"workspace_id"`
	} `json:"conflicts"`
	Results []templates.CheckResult `json:"results"`
	Found   []string                `json:"found"`
}

// checkSource sends a bundle file or a link to the check route.
func checkSource(c *cli.Command, client *APIClient, arg string) (checkView, map[string]any, error) {
	req := request.TemplateCheckURL(arg)
	if info, err := os.Stat(arg); err == nil && info.Mode().IsRegular() {
		data, err := os.ReadFile(arg)
		if err != nil {
			return checkView{}, nil, err
		}
		req = request.TemplateCheckFile(workspaceFlag(c), filepath.Base(arg), data)
	}
	return fetchCheck(client, req)
}

func fetchCheck(client *APIClient, req request.HTTPRequest) (checkView, map[string]any, error) {
	var raw map[string]any
	if err := client.DoHTTP(req, &raw); err != nil {
		return checkView{}, nil, checkFailedErr(err)
	}
	b, _ := json.Marshal(raw)
	var v checkView
	if err := json.Unmarshal(b, &v); err != nil {
		return checkView{}, nil, err
	}
	return v, raw, nil
}

// checkFailedErr turns the results of a refused bundle into one line each.
func checkFailedErr(err error) error {
	msg := err.Error()
	i := strings.Index(msg, `{"error"`)
	if i < 0 {
		return err
	}
	var env struct {
		Error struct {
			Message string `json:"message"`
			Details struct {
				Results []templates.CheckResult `json:"results"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(msg[i:]), &env) != nil || len(env.Error.Details.Results) == 0 {
		return err
	}
	var b strings.Builder
	b.WriteString(env.Error.Message)
	for _, r := range env.Error.Details.Results {
		fmt.Fprintf(&b, "\n%s: %s: %s", r.Status, r.Check, r.Message)
	}
	return errors.New(b.String())
}

func (v checkView) print(w io.Writer) {
	if v.Manifest != nil {
		fmt.Fprintf(w, "%s %s (%s)\n", v.Manifest.Name, v.Manifest.Version, cmp.Or(v.Manifest.Publisher, "unknown publisher"))
	}
	if v.Trust == string(templates.TrustCommunity) || v.Trust == "" {
		fmt.Fprintf(w, "Trust: %s. Not reviewed by Trebi. Updates: %s.\n", v.Trust, v.Updates)
	} else {
		fmt.Fprintf(w, "Trust: %s. Trebi reviewed this template. Updates: %s.\n", v.Trust, v.Updates)
	}
	for _, n := range v.Needs {
		state := "missing"
		switch {
		case n.Installed:
			state = "installed"
		case n.InCatalog:
			state = "in the catalog"
		}
		fmt.Fprintf(w, "Needs connector %s: %s\n", n.Name, state)
	}
	for _, r := range v.Results {
		if r.Status != templates.ResultPass {
			fmt.Fprintf(w, "%s: %s: %s\n", r.Status, r.Check, r.Message)
		}
	}
	for _, f := range v.Found {
		fmt.Fprintf(w, "Found a template in %s\n", f)
	}
}

func runTemplateCheck(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var v checkView
	var raw map[string]any
	if id := c.String("id"); id != "" {
		v, raw, err = fetchCheck(client, request.TemplateCheckGet(id))
	} else if c.Args().Len() == 1 {
		v, raw, err = checkSource(c, client, c.Args().First())
	} else {
		return fmt.Errorf("usage: trebi template check <file|link> | --id <check id>")
	}
	if err != nil {
		return err
	}
	if c.Bool("json") {
		if err := encodeJSON(c, raw); err != nil {
			return err
		}
	} else {
		v.print(outWriter(c))
		fmt.Fprintf(outWriter(c), "Check %s: %s\n", v.ID, map[bool]string{true: "can import", false: "cannot import"}[v.CanImport])
	}
	if !v.CanImport {
		return cli.Exit("", 1)
	}
	return nil
}

func runTemplateImport(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return fmt.Errorf("usage: trebi template import <file|link> [--workspace <ws> | --global] [--as <name>] [--yes]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	v, _, err := checkSource(c, client, c.Args().First())
	if err != nil {
		return err
	}
	w := outWriter(c)
	if !c.Bool("json") {
		v.print(w)
	}
	if !v.CanImport {
		return cli.Exit("template cannot import", 1)
	}
	opts := request.TemplateImportOpts{CheckID: v.ID, Scope: "workspace", Workspace: workspaceFlag(c), Name: c.String("as")}
	switch {
	case c.Bool("global"):
		opts.Scope, opts.Workspace = "global", ""
	case opts.Workspace == "":
		return fmt.Errorf("workspace required: give --workspace or --global")
	}
	if !c.Bool("yes") && !askTemplateImport(c, opts.Scope, v.reviewedName()) {
		return cli.Exit("import cancelled", 1)
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateImport(opts), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(w, "installed template %s (%s)\n", mapStr(out, "name"), opts.Scope)
	return nil
}

// reviewedName is the name of the template when Trebi reviewed it, else empty.
func (v checkView) builtIn() bool {
	return slices.ContainsFunc(v.Results, func(r templates.CheckResult) bool { return r.Check == "built_in" })
}

func (v checkView) reviewedName() string {
	if v.Manifest == nil || v.Trust == "" || v.Trust == string(templates.TrustCommunity) {
		return ""
	}
	return v.Manifest.Name
}

// askTemplateImport asks once before a template from outside is installed. A
// template that Trebi reviewed has its own question.
func askTemplateImport(c *cli.Command, scope, reviewed string) bool {
	var in io.Reader = os.Stdin
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	var ew io.Writer = os.Stderr
	if c.Root().ErrWriter != nil {
		ew = c.Root().ErrWriter
	}
	if reviewed != "" {
		fmt.Fprintf(ew, "Install the template %s as %s? [y/N] ", reviewed, scope)
	} else {
		fmt.Fprintf(ew, "Trebi did not review this template. Install it as %s? [y/N] ", scope)
	}
	line, _ := bufio.NewReader(in).ReadString('\n') // EOF reads as no
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

func runTemplateExport(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "export <name> [-o file] [--to <path>] [--version v]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if to := c.String("to"); to != "" {
		var out map[string]any
		ws := workspaceFlag(c)
		if err := client.DoHTTP(request.TemplateExportTo(ref, c.String("version"), ws, to), &out); err != nil {
			return err
		}
		if c.Bool("json") {
			return encodeJSON(c, out)
		}
		fmt.Fprintf(outWriter(c), "wrote %s (%s)\n", mapStr(out, "path"), mapStr(out, "digest"))
		return nil
	}
	data, err := client.DoBytes(request.TemplateExport(ref, c.String("version")))
	if err != nil {
		return err
	}
	file := c.String("output")
	if file == "" {
		b, err := templates.ReadBundle(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("read the bundle: %w", err)
		}
		file = b.Manifest.Name + "-" + b.Manifest.Version + ".trebi-template"
	}
	if err := os.WriteFile(file, data, 0o644); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, map[string]any{"path": file, "size": len(data)})
	}
	fmt.Fprintf(outWriter(c), "wrote %s (%d bytes)\n", file, len(data))
	return nil
}

// updateView is the part of the update preview that the CLI prints.
type updateView struct {
	templates.Update
	Agents []struct {
		WorkspaceID  string   `json:"workspace_id"`
		Agent        string   `json:"agent"`
		Jobs         int      `json:"jobs"`
		UnlinkedJobs int      `json:"unlinked_jobs"`
		Missing      []string `json:"missing"`
	} `json:"agents"`
}

// installScope is the install that an update call names: the workspace
// install, or the install for all workspaces with --global.
func installScope(c *cli.Command) string {
	if c.Bool("global") || c.String("scope") == "global" {
		return ""
	}
	return workspaceFlag(c)
}

func runTemplateUpdate(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws := installScope(c)
	if c.Args().Len() == 0 {
		return runTemplateCheckUpdates(c, client)
	}
	name := c.Args().First()
	var raw map[string]any
	if err := client.DoHTTP(request.TemplateUpdatePreview(name, ws), &raw); err != nil {
		return err
	}
	var v updateView
	if err := decodeInto(raw, &v); err != nil {
		return err
	}
	w := outWriter(c)
	if !c.Bool("json") {
		v.print(w)
	}
	if v.Check != nil && !v.Check.CanImport {
		return cli.Exit("the new version cannot be installed", 1)
	}
	values, err := v.values(c.StringSlice("value"))
	if err != nil {
		return err
	}
	if !c.Bool("yes") && !askTemplateUpdate(c, v) {
		return cli.Exit("update cancelled", 1)
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateUpdateApply(name, ws, v.CheckID, values), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(w, "updated template %s to version %s\n", name, v.To)
	if errs, _ := out["value_errors"].([]any); len(errs) > 0 {
		for _, e := range errs {
			m, _ := e.(map[string]any)
			fmt.Fprintf(w, "value not saved for %s %s: %s\n", mapStr(m, "agent"), mapStr(m, "key"), mapStr(m, "message"))
		}
		return cli.Exit("", 1)
	}
	return nil
}

func decodeInto(raw map[string]any, v any) error {
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// runTemplateCheckUpdates asks the daemon to look for new versions now.
func runTemplateCheckUpdates(c *cli.Command, client *APIClient) error {
	var out struct {
		Updates []templates.UpdateResult `json:"updates"`
	}
	if err := client.DoHTTP(request.TemplateCheckUpdates("", ""), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	if len(out.Updates) == 0 {
		fmt.Fprintln(outWriter(c), "all installed templates are current")
		return nil
	}
	tbl := newTable(outWriter(c), []string{"Name", "Level", "Installed", "Available"})
	for _, u := range out.Updates {
		tbl.AppendRow(table.Row{u.Name, cmp.Or(u.WorkspaceID, "all workspaces"), u.From, u.To})
	}
	renderTable(tbl)
	return nil
}

// values reads the --value flags into the update body. An agent given by
// name needs exactly one match among the agents of the preview.
func (v updateView) values(flags []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, f := range flags {
		agent, kv, ok := strings.Cut(f, ":")
		key, val, ok2 := strings.Cut(kv, "=")
		if !ok || !ok2 || agent == "" || key == "" {
			return nil, fmt.Errorf("bad --value %q: use <agent>:<key>=<value>", f)
		}
		full := ""
		for _, a := range v.Agents {
			if id := a.WorkspaceID + "/" + a.Agent; id == agent || a.Agent == agent {
				if full != "" {
					return nil, fmt.Errorf("the agent %q is in more than one workspace: use <workspace id>/<agent>", agent)
				}
				full = id
			}
		}
		if full == "" {
			return nil, fmt.Errorf("the agent %q does not use this template", agent)
		}
		if out[full] == nil {
			out[full] = map[string]string{}
		}
		out[full][key] = val
	}
	return out, nil
}

func (v updateView) print(w io.Writer) {
	fmt.Fprintf(w, "%s: version %s -> %s\n", v.Name, v.From, v.To)
	ch := v.Changes
	if ch.Instructions.Changed {
		fmt.Fprintln(w, "The instructions change.")
	}
	for _, j := range ch.Jobs.Added {
		fmt.Fprintf(w, "New job %s. Each linked agent gets it turned off.\n", j.Name)
	}
	for _, j := range ch.Jobs.Removed {
		fmt.Fprintf(w, "Removed job %s. Linked jobs stay as own copies.\n", j)
	}
	for _, j := range ch.Jobs.PromptChanged {
		fmt.Fprintf(w, "The text of job %s changes.\n", j)
	}
	for _, j := range ch.Jobs.ReportChanged {
		fmt.Fprintf(w, "The report layout of job %s changes.\n", j)
	}
	for _, j := range ch.Jobs.TriggersChanged {
		fmt.Fprintf(w, "The suggested schedule of job %s changes.\n", j)
	}
	for _, in := range ch.Inputs.Added {
		fmt.Fprintf(w, "New input %s%s.\n", in.Key, map[bool]string{true: " (needs a value)", false: ""}[in.Required])
	}
	for _, k := range ch.Inputs.Removed {
		fmt.Fprintf(w, "Removed input %s.\n", k)
	}
	for _, a := range v.Agents {
		fmt.Fprintf(w, "Agent %s/%s follows this template (%d jobs).\n", a.WorkspaceID, a.Agent, a.Jobs)
		for _, k := range a.Missing {
			fmt.Fprintf(w, "  needs a value for %s: --value %s:%s=<value>\n", k, a.Agent, k)
		}
	}
	if v.Check != nil {
		for _, r := range v.Check.Results {
			if r.Status != templates.ResultPass {
				fmt.Fprintf(w, "%s: %s: %s\n", r.Status, r.Check, r.Message)
			}
		}
	}
}

// askTemplateUpdate asks once before an update installs.
func askTemplateUpdate(c *cli.Command, v updateView) bool {
	var in io.Reader = os.Stdin
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	var ew io.Writer = os.Stderr
	if c.Root().ErrWriter != nil {
		ew = c.Root().ErrWriter
	}
	if v.Check != nil && v.Check.Trust != templates.TrustCommunity {
		fmt.Fprintf(ew, "Update %s to %s? [y/N] ", v.Name, v.To)
	} else {
		fmt.Fprintf(ew, "Trebi did not review this version. Update %s to %s? [y/N] ", v.Name, v.To)
	}
	line, _ := bufio.NewReader(in).ReadString('\n') // EOF reads as no
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// runTemplateLint checks a template folder or a bundle file with no daemon.
func runTemplateLint(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return fmt.Errorf("usage: trebi template lint <folder|file>")
	}
	target := c.Args().First()
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	var rows []templates.CheckResult
	if info.IsDir() {
		abs, err := filepath.Abs(target)
		if err != nil {
			return err
		}
		_, rows = templates.Lint(os.DirFS(abs), filepath.Base(abs))
	} else if rows, err = lintBundleFile(target); err != nil {
		return err
	}
	failed := slices.ContainsFunc(rows, func(r templates.CheckResult) bool { return r.Status == templates.ResultFail })
	if c.Bool("json") {
		if err := encodeJSON(c, map[string]any{"ok": !failed, "checks": rows}); err != nil {
			return err
		}
	} else {
		tbl := newTable(outWriter(c), []string{"Group", "Check", "Status", "Message"})
		for _, r := range rows {
			tbl.AppendRow(table.Row{r.Group, r.Check, r.Status, r.Message})
		}
		tbl.Render()
	}
	if failed {
		return cli.Exit("", 1)
	}
	return nil
}

func lintBundleFile(file string) ([]templates.CheckResult, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := templates.ReadBundle(f)
	var be *templates.BundleError
	if errors.As(err, &be) {
		return []templates.CheckResult{be.Result()}, nil
	}
	if err != nil {
		return nil, err
	}
	rows := []templates.CheckResult{{Group: "bundle", Check: "bundle", Status: templates.ResultPass, Message: "the bundle is valid"}}
	t, lint := templates.Lint(b.Tree, b.Manifest.Name)
	rows = append(rows, lint...)
	types := map[string]string{}
	for _, c := range b.Manifest.Connectors {
		types[c.Name] = c.Type
	}
	return append(rows, templates.CompareManifest(b.Manifest, t, types)...), nil
}

func runTemplateSet(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "set <name> [--file TEMPLATE.md] [--job <job>=<file>]... [--remove-job <job>]...")
	if err != nil {
		return err
	}
	save, err := templateSaveOf(c)
	if err != nil {
		return err
	}
	if removed := c.StringSlice("remove-job"); len(removed) > 0 {
		if save.Confirm, err = confirmYes(c, "removes the jobs "+strings.Join(removed, ", ")+" from template "+ref.Name); err != nil {
			return err
		}
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplatePut(ref, save), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "saved template %s at revision %s\n", mapStr(out, "name"), mapStr(out, "revision"))
	return nil
}

// templateSaveOf reads --file, --job, and --remove-job into one save.
func templateSaveOf(c *cli.Command) (request.TemplateSave, error) {
	save := request.TemplateSave{IfMatch: c.String("if-match")}
	if path := c.String("file"); path != "" {
		text, err := readFileOrStdin(path)
		if err != nil {
			return save, err
		}
		save.Content = &text
	}
	for _, pair := range c.StringSlice("job") {
		job, path, ok := strings.Cut(pair, "=")
		if !ok || job == "" || path == "" {
			return save, fmt.Errorf("--job %q: want <job>=<file>", pair)
		}
		text, err := readFileOrStdin(path)
		if err != nil {
			return save, err
		}
		if save.Jobs == nil {
			save.Jobs = map[string]*string{}
		}
		save.Jobs[job] = &text
	}
	for _, job := range c.StringSlice("remove-job") {
		if save.Jobs == nil {
			save.Jobs = map[string]*string{}
		}
		if save.Jobs[job] != nil {
			return save, fmt.Errorf("job %q is in --job and in --remove-job", job)
		}
		save.Jobs[job] = nil
	}
	if save.Content == nil && save.Jobs == nil {
		return save, fmt.Errorf("give --file, --job, or --remove-job")
	}
	return save, nil
}

func runTemplatePatch(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "patch <name> [--title t] [--input key:label[:type][!]] [--harness h] [--connector c]")
	if err != nil {
		return err
	}
	fields := map[string]any{}
	for _, f := range []string{"title", "description"} {
		if c.IsSet(f) {
			fields[f] = c.String(f)
		}
	}
	if c.IsSet("input") {
		inputs := []map[string]any{}
		for _, spec := range c.StringSlice("input") {
			in, err := parseTemplateInput(spec)
			if err != nil {
				return err
			}
			inputs = append(inputs, in)
		}
		fields["inputs"] = inputs
	}
	defaults := map[string]any{}
	if h := harnessPatch(c); h != nil {
		defaults["harness"] = h
	}
	kit := map[string]any{}
	if c.IsSet("connector") {
		kit["connectors"] = c.StringSlice("connector")
	}
	if c.IsSet("skill") {
		kit["skills"] = c.StringSlice("skill")
	}
	if len(kit) > 0 {
		defaults["kit"] = kit
	}
	if len(defaults) > 0 {
		fields["defaults"] = defaults
	}
	if c.IsSet("memory") {
		on, err := onOff(c.String("memory"))
		if err != nil {
			return err
		}
		fields["memory"] = on
	}
	if len(fields) == 0 {
		return fmt.Errorf("give at least one of --title, --description, --input, --harness, --model, --effort, --memory, --connector, --skill")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplatePatch(ref, fields, c.String("if-match")), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "saved template %s at revision %s\n", mapStr(out, "name"), mapStr(out, "revision"))
	return nil
}

// harnessPatch reads --harness, --model, and --effort as a harness map that
// joins the saved one. A new harness clears the old model and effort, unless
// the same call sets them.
func harnessPatch(c *cli.Command) map[string]any {
	h := map[string]any{}
	if c.IsSet("harness") {
		h["name"], h["model"], h["effort"] = c.String("harness"), nil, nil
	}
	for _, f := range []string{"model", "effort"} {
		if c.IsSet(f) {
			h[f] = c.String(f)
		}
	}
	if len(h) == 0 {
		return nil
	}
	return h
}

// onOff reads an on or off flag value.
func onOff(v string) (bool, error) {
	switch v {
	case "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, fmt.Errorf("want on or off, got %q", v)
}

func runTemplateJobPatch(_ context.Context, c *cli.Command) error {
	ref, rest, err := templateArgs(c, 2, "job patch <name> <job> [--harness h] [--model m] [--effort e] [--memory on|off] [--skill s]... [--connector c]...")
	if err != nil {
		return err
	}
	fields := map[string]any{}
	for _, f := range []string{"title", "description"} {
		if c.IsSet(f) {
			fields[f] = c.String(f)
		}
	}
	if h := harnessPatch(c); h != nil {
		fields["harness"] = h
	}
	if c.IsSet("skill") {
		fields["skills"] = c.StringSlice("skill")
	}
	if c.IsSet("connector") {
		fields["connectors"] = c.StringSlice("connector")
	}
	if c.IsSet("memory") {
		on, err := onOff(c.String("memory"))
		if err != nil {
			return err
		}
		fields["memory"] = nil
		if on {
			fields["memory"] = true
		}
	}
	if len(fields) == 0 {
		return fmt.Errorf("give at least one of --title, --description, --harness, --model, --effort, --memory, --skill, --connector")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateJobPatch(ref, rest[0], fields, c.String("if-match")), &out); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "saved job %s of template %s at revision %s\n", rest[0], mapStr(out, "name"), mapStr(out, "revision"))
	return nil
}

// parseTemplateInput reads key:label[:type][!]. The type is string, text,
// folder, or file; the default is string.
func parseTemplateInput(spec string) (map[string]any, error) {
	required := strings.HasSuffix(spec, "!")
	parts := strings.Split(strings.TrimSuffix(spec, "!"), ":")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("--input %q: want key:label[:type][!]", spec)
	}
	typ := "string"
	if len(parts) == 3 {
		typ = parts[2]
	}
	if !slices.Contains([]string{"string", "text", "folder", "file"}, typ) {
		return nil, fmt.Errorf("--input %q: type must be string, text, folder, or file", spec)
	}
	return map[string]any{"key": parts[0], "label": parts[1], "type": typ, "required": required}, nil
}

func runTemplateDelete(_ context.Context, c *cli.Command) error {
	ref, _, err := templateArgs(c, 1, "delete <name> --yes")
	if err != nil {
		return err
	}
	confirm, err := confirmYes(c, "deletes template "+ref.Name+" and its folder; agents and jobs that follow it become own copies")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.TemplateDelete(ref, confirm), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted template %s\n", ref.Name)
	return nil
}

func runTemplateJobAdd(_ context.Context, c *cli.Command) error {
	ref, rest, err := templateArgs(c, 2, "job add <name> <job> --file JOB.md | --prompt <text>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	job, ifMatch := rest[0], c.String("if-match")
	switch path, prompt := c.String("file"), c.String("prompt"); {
	case path != "" && prompt != "":
		return fmt.Errorf("give --file or --prompt, not both")
	case path != "":
		text, err := readFileOrStdin(path)
		if err != nil {
			return err
		}
		return client.DoHTTP(request.TemplateJobPut(ref, job, text, ifMatch), nil)
	case prompt != "":
		spec := request.TemplateJobSpec{Name: job, Prompt: prompt, Title: c.String("title"), Description: c.String("description")}
		if c.Bool("memory") {
			spec.Memory = true
		}
		return client.DoHTTP(request.TemplateJobAdd(ref, spec, ifMatch), nil)
	}
	return fmt.Errorf("give --file or --prompt")
}

func runTemplateJobSet(_ context.Context, c *cli.Command) error {
	ref, rest, err := templateArgs(c, 2, "job set <name> <job> --file JOB.md")
	if err != nil {
		return err
	}
	text, err := readFileOrStdin(c.String("file"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.TemplateJobPut(ref, rest[0], text, c.String("if-match")), nil)
}

func runTemplateJobDelete(_ context.Context, c *cli.Command) error {
	ref, rest, err := templateArgs(c, 2, "job delete <name> <job> --yes")
	if err != nil {
		return err
	}
	confirm, err := confirmYes(c, "removes job "+rest[0]+" from template "+ref.Name+"; linked jobs become own copies")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	return client.DoHTTP(request.TemplateJobDelete(ref, rest[0], confirm, c.String("if-match")), nil)
}

// templateFileRoot is the file root of the template that the first argument
// names.
func templateFileRoot(c *cli.Command) (*APIClient, request.FileRoot, []string, error) {
	return fileOwnerArgs(c, "template")
}

func runTemplateFileList(_ context.Context, c *cli.Command) error {
	client, root, args, err := templateFileRoot(c)
	if err != nil {
		return err
	}
	prefix := ""
	if len(args) > 0 {
		prefix = args[0]
	}
	return fileListAction(c, client, root.ListPath(fileListQuery(c, prefix)))
}

func runTemplateFileGet(_ context.Context, c *cli.Command) error {
	client, root, args, err := templateFileRoot(c)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("path required")
	}
	return fileGetAction(c, client, root.GetPath(args[0], c.Bool("stat")))
}

func runTemplateFilePut(_ context.Context, c *cli.Command) error {
	client, root, args, err := templateFileRoot(c)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("path required")
	}
	return filePutAction(c, client, root.Put(args[0], nil, "", c.String("if-match")))
}

func runTemplateFileRemove(_ context.Context, c *cli.Command) error {
	client, root, args, err := templateFileRoot(c)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("path required")
	}
	return fileRemoveAction(c, client, root.Delete(args[0], c.String("if-match"), false))
}

// askInput asks for one template input on a terminal. An empty answer keeps
// the default.
func askInput(in map[string]any, def string) string {
	label := cmp.Or(mapStr(in, "label"), mapStr(in, "key"))
	fmt.Fprintf(os.Stderr, "%s [%s]: ", label, def)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if line = strings.TrimSpace(line); line != "" {
		return line
	}
	return def
}

// linkInputs gives the input values of one agent link: --input wins, then
// the answer on a terminal, then the default of the template.
func linkInputs(c *cli.Command, client *APIClient, ref, wsID string) (map[string]string, error) {
	given, err := parseKeyValues(c.StringSlice("input"))
	if err != nil {
		return nil, err
	}
	var t struct {
		Inputs []map[string]any `json:"inputs"`
	}
	if err := client.DoHTTP(request.TemplateGet(request.TemplateRef{Name: ref, Scope: c.String("scope"), Workspace: wsID}), &t); err != nil {
		return nil, err
	}
	interactive := c.Root().Reader == nil && term.IsTerminal(int(os.Stdin.Fd()))
	out := map[string]string{}
	for k, v := range given {
		out[k] = v
	}
	for _, in := range t.Inputs {
		key := mapStr(in, "key")
		if _, ok := out[key]; ok {
			continue
		}
		def := mapStr(in, "default")
		if interactive {
			out[key] = askInput(in, def)
		} else if def != "" {
			out[key] = def
		}
	}
	return out, nil
}

// agentLinkTarget reads the client, the workspace, and the agent name of an
// agent link command.
func agentLinkTarget(c *cli.Command, usage string) (*APIClient, string, string, error) {
	name := c.Args().Get(0)
	if name == "" {
		return nil, "", "", fmt.Errorf("usage: trebi agent %s", usage)
	}
	client, err := clientFor(c)
	if err != nil {
		return nil, "", "", err
	}
	wsID, err := resolveWorkspaceID(c, client)
	return client, wsID, name, err
}

func runAgentLink(_ context.Context, c *cli.Command) error {
	client, wsID, name, err := agentLinkTarget(c, "link <agent> <template> [--input KEY=VALUE]...")
	if err != nil {
		return err
	}
	ref := c.Args().Get(1)
	if ref == "" {
		return fmt.Errorf("usage: trebi agent link <agent> <template>")
	}
	inputs, err := linkInputs(c, client, ref, wsID)
	if err != nil {
		return err
	}
	var out map[string]any
	spec := request.AgentLinkSpec{Ref: ref, Inputs: inputs, Title: c.String("title"), MoveToNotes: c.Bool("move-to-notes")}
	if err := client.DoHTTP(request.AgentLink(wsID, name, spec), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "linked %s to template %s\n", name, ref)
	for _, k := range slices.Sorted(maps.Keys(inputs)) {
		fmt.Fprintf(w, "  input %s=%s\n", k, inputs[k])
	}
	if conflicts, _ := out["conflicts"].([]any); len(conflicts) > 0 {
		fmt.Fprintf(w, "jobs not linked (the name is taken): %v\n", conflicts)
	}
	return nil
}

func runAgentUnlink(_ context.Context, c *cli.Command) error {
	client, wsID, name, err := agentLinkTarget(c, "unlink <agent>")
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.AgentUnlink(wsID, name), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "unlinked %s\n", name)
	return nil
}

func runAgentRelink(_ context.Context, c *cli.Command) error {
	client, wsID, name, err := agentLinkTarget(c, "relink <agent>")
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.AgentRelink(wsID, name, c.String("ref"), c.Bool("move-to-notes"), !c.Bool("no-jobs")), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(outWriter(c), "relinked %s\n", name)
	return nil
}

func runAgentTemplateShow(_ context.Context, c *cli.Command) error {
	client, wsID, name, err := agentLinkTarget(c, "template <agent>")
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(request.AgentTemplateGet(wsID, name), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "%s: %s\n", name, mapStr(out, "link"))
	if t, ok := out["template"].(map[string]any); ok {
		fmt.Fprintf(w, "template %s (%s, revision %s)\n", mapStr(t, "ref"), mapStr(t, "source"), mapStr(t, "revision"))
		if in, ok := t["inputs"].(map[string]any); ok {
			for _, k := range slices.Sorted(maps.Keys(in)) {
				fmt.Fprintf(w, "  input %s=%v\n", k, in[k])
			}
		}
		if missing, _ := t["missing_inputs"].([]any); len(missing) > 0 {
			fmt.Fprintf(w, "missing inputs: %v\n", missing)
		}
	}
	if u, ok := out["unlinked_from"].(map[string]any); ok {
		fmt.Fprintf(w, "unlinked from %s at revision %s\n", mapStr(u, "ref"), mapStr(u, "revision"))
	}
	return nil
}

func runAgentInputs(_ context.Context, c *cli.Command) error {
	client, wsID, name, err := agentLinkTarget(c, "inputs <agent> [KEY=VALUE ...] [--unset KEY]")
	if err != nil {
		return err
	}
	set, err := parseKeyValues(c.Args().Slice()[1:])
	if err != nil {
		return err
	}
	inputs := map[string]*string{}
	for k, v := range set {
		inputs[k] = &v
	}
	for _, k := range c.StringSlice("unset") {
		inputs[k] = nil
	}
	if len(inputs) == 0 {
		return fmt.Errorf("give KEY=VALUE or --unset KEY")
	}
	if err := client.DoHTTP(request.AgentTemplateInputs(wsID, name, inputs, c.String("if-match")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "saved inputs of %s\n", name)
	return nil
}

// jobLinkSubcommands are the job commands for linked jobs.
func jobLinkSubcommands() []*cli.Command {
	wsFlag := &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Usage: "workspace id/name"}
	return []*cli.Command{
		{
			Name: "unlink", ArgsUsage: "<job>", Usage: "make a linked job an own copy of its template job",
			Flags:  []cli.Flag{wsFlag},
			Action: func(_ context.Context, c *cli.Command) error { return runJobLinkVerb(c, "unlink") },
		},
		{
			Name: "relink", ArgsUsage: "<job>", Usage: "make an unlinked job follow its template job again",
			Flags: []cli.Flag{
				wsFlag,
				&cli.BoolFlag{Name: "move-to-notes", Usage: "keep the current prompt as the notes of the job"},
				&cli.StringFlag{Name: "ref", Usage: "<template>/<job> to follow instead of the remembered one"},
			},
			Action: func(_ context.Context, c *cli.Command) error { return runJobLinkVerb(c, "relink") },
		},
		{
			Name: "template", ArgsUsage: "<job>", Usage: "compare the job with its template job",
			Flags:  []cli.Flag{wsFlag},
			Action: func(_ context.Context, c *cli.Command) error { return runJobLinkVerb(c, "template") },
		},
	}
}

func runJobLinkVerb(c *cli.Command, verb string) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("usage: trebi job %s <job>", verb)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	ws := workspaceFlag(c)
	var req request.HTTPRequest
	switch verb {
	case "unlink":
		req = request.JobUnlink(name, ws)
	case "relink":
		req = request.JobRelink(name, ws, c.Bool("move-to-notes"), c.String("ref"))
	default:
		req = request.JobTemplate(name, ws)
	}
	var out map[string]any
	if err := client.DoHTTP(req, &out); err != nil {
		return err
	}
	return encodeJSON(c, out)
}

// catalogRow is the part of a catalog entry that the table shows.
type catalogRow struct {
	Name      string   `json:"name"`
	Title     string   `json:"title"`
	Trust     string   `json:"trust"`
	Latest    string   `json:"latest"`
	Tags      []string `json:"tags"`
	WorksWith bool     `json:"works_with"`
	Featured  bool     `json:"featured"`
}

func runTemplateSearch(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	o := request.TemplateSearchOpts{
		Q: strings.Join(c.Args().Slice(), " "), Tags: c.StringSlice("tag"), Publisher: c.String("publisher"), Workspace: workspaceFlag(c),
		Featured: c.Bool("featured"), WorksWith: c.Bool("works-with"), Limit: c.Int("limit"),
	}
	var raw map[string]any
	if err := client.DoHTTP(request.TemplateSearch(o), &raw); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, raw)
	}
	var out struct {
		Entries []catalogRow `json:"entries"`
		Next    string       `json:"next_cursor"`
		Stale   bool         `json:"stale"`
		Offline bool         `json:"offline"`
	}
	if err := decodeInto(raw, &out); err != nil {
		return err
	}
	w := outWriter(c)
	switch {
	case out.Offline:
		fmt.Fprintln(w, "Trebi cannot reach the catalog. This list has only the official templates that come with Trebi.")
	case out.Stale:
		fmt.Fprintln(w, "Trebi cannot reach the catalog. This list is from the last good read.")
	}
	tbl := newTable(w, []string{"Name", "Title", "Trust", "Version", "Tags", "Works with"})
	for _, e := range out.Entries {
		tbl.AppendRow(table.Row{e.Name, e.Title, e.Trust, e.Latest, strings.Join(e.Tags, ","), map[bool]string{true: "yes", false: "no"}[e.WorksWith]})
	}
	renderTable(tbl)
	if out.Next != "" {
		fmt.Fprintf(w, "More templates: use a narrower search or a larger --limit.\n")
	}
	return nil
}

// splitVersion reads <name>[@version].
func splitVersion(arg string) (name, version string) {
	name, version, _ = strings.Cut(arg, "@")
	return strings.TrimSpace(name), strings.TrimSpace(version)
}

func runTemplateInstall(_ context.Context, c *cli.Command) error {
	const usage = "usage: trebi template install <name>[@version] [--workspace <ws> | --global] [--as <name>] [--yes]"
	if c.Args().Len() != 1 {
		return errors.New(usage)
	}
	name, version := splitVersion(c.Args().First())
	if name == "" {
		return errors.New(usage)
	}
	scope, ws, err := catalogScope(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	v, raw, err := fetchCheck(client, request.TemplateCheckCatalog(name, version, ws))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if v.builtIn() {
		if c.Bool("json") {
			if err := encodeJSON(c, raw); err != nil {
				return err
			}
		}
		return cli.Exit(fmt.Sprintf("This template comes with Trebi. Use it directly: trebi agent link <agent> %s", name), 1)
	}
	if !c.Bool("json") {
		v.print(w)
	}
	if !v.CanImport {
		return cli.Exit("template cannot import", 1)
	}
	if !c.Bool("yes") && !askTemplateImport(c, scope, cmp.Or(v.reviewedName(), name)) {
		return cli.Exit("install cancelled", 1)
	}
	opts := request.TemplateImportOpts{CheckID: v.ID, Scope: scope, Workspace: ws, Name: c.String("as")}
	var out map[string]any
	if err := client.DoHTTP(request.TemplateImport(opts), &out); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, out)
	}
	fmt.Fprintf(w, "installed template %s (%s)\n", mapStr(out, "name"), scope)
	return nil
}

func catalogScope(c *cli.Command) (scope, ws string, err error) {
	if c.Bool("global") {
		return "global", "", nil
	}
	if ws = workspaceFlag(c); ws == "" {
		return "", "", fmt.Errorf("workspace required: give --workspace or --global")
	}
	return "workspace", ws, nil
}
