package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	osexec "os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"
)

func skillCommand() *cli.Command {
	return &cli.Command{
		Name:  "skill",
		Usage: "manage skills",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "scope", Usage: "global, workspace, template, agent, or job; picks the skill when a name is in more than one scope; a template skill is read-only"},
			&cli.StringFlag{Name: "owner", Usage: "workspace, template, agent, or job that holds the skill (name or ID)"},
		},
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "list skills",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "limit", Aliases: []string{"l"}, Value: 50, Usage: "max rows"},
					&cli.StringFlag{Name: "effective-for", Usage: "job or agent; list the skills its runs get, narrow first"},
					&cli.BoolFlag{Name: "archived", Usage: "list only archived skills"},
					&cli.BoolFlag{Name: "include-archived", Usage: "list archived skills with the others"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runSkillList,
			},
			{
				Name:      "show",
				Usage:     "show skill",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON (always on)"}},
				Action: func(_ context.Context, c *cli.Command) error {
					return skillDo(c, func(r request.SkillRef) request.HTTPRequest {
						return request.HTTPRequest{Method: "GET", Path: request.BuildSkillGetPath(r)}
					})
				},
			},
			{
				Name:      "create",
				Usage:     "create skill from SKILL.md content, a git remote, or a folder",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "file", Usage: "path to SKILL.md"},
					&cli.StringFlag{Name: "source-git", Usage: "git remote to clone the skill bundle from"},
					&cli.StringFlag{Name: "source-folder", Usage: "local folder to copy the skill bundle from"},
					&cli.StringFlag{Name: "note", Usage: "short note for the person who reviews the skill (max 500 characters)"},
				},
				Action: runSkillCreate,
			},
			{
				Name:      "set",
				Aliases:   []string{"update"},
				Usage:     "replace SKILL.md content from --file or stdin",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "file", Usage: "path to SKILL.md"},
					&cli.StringSliceFlag{Name: "harness", Usage: "HARNESS=path override (repeatable)"},
					ifMatchFlag(),
				},
				Action: runSkillUpdate,
			},
			{
				Name:      "refresh",
				Usage:     "pull the skill source again",
				ArgsUsage: "<name>",
				Action: func(_ context.Context, c *cli.Command) error {
					return skillDo(c, request.BuildSkillRefresh)
				},
			},
			{
				Name:      "move",
				Usage:     "move a skill to another scope or owner",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "to-scope", Required: true, Usage: "global, workspace, agent, or job"},
					&cli.StringFlag{Name: "to-owner", Usage: "workspace, agent, or job that gets the skill"},
					&cli.StringFlag{Name: "to-workspace", Usage: "workspace of a --to-owner agent or job name"},
					&cli.BoolFlag{Name: "replace", Usage: "delete the skill of the same name at the target"},
					&cli.StringFlag{Name: "rename", Usage: "new name at the target"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					m := request.SkillMove{
						ToScope: c.String("to-scope"), ToOwner: c.String("to-owner"), ToWorkspace: c.String("to-workspace"),
						Replace: c.Bool("replace"), Rename: c.String("rename"),
					}
					return skillDo(c, func(r request.SkillRef) request.HTTPRequest { return request.BuildSkillMove(r, m) })
				},
			},
			{
				Name:      "approve",
				Usage:     "approve a pending skill so that runs get it",
				ArgsUsage: "<name>",
				Action: func(_ context.Context, c *cli.Command) error {
					return skillDo(c, request.BuildSkillApprove)
				},
			},
			{
				Name:      "archive",
				Usage:     "archive a skill; it keeps its files but leaves every run",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{ifMatchFlag()},
				Action: func(_ context.Context, c *cli.Command) error {
					return skillDo(c, func(r request.SkillRef) request.HTTPRequest {
						return request.BuildSkillArchive(r, c.String("if-match"), true)
					})
				},
			},
			{
				Name:      "unarchive",
				Usage:     "restore an archived skill",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{ifMatchFlag()},
				Action: func(_ context.Context, c *cli.Command) error {
					return skillDo(c, func(r request.SkillRef) request.HTTPRequest {
						return request.BuildSkillArchive(r, c.String("if-match"), false)
					})
				},
			},
			{
				Name:      "delete",
				Usage:     "delete skill",
				ArgsUsage: "<name>",
				Flags:     []cli.Flag{forceFlag("required; deletes the skill folder")},
				Action: func(_ context.Context, c *cli.Command) error {
					confirm, err := confirmed(c, "deletes skill "+c.Args().Get(0)+" and its folder")
					if err != nil {
						return err
					}
					return skillDo(c, func(r request.SkillRef) request.HTTPRequest { return request.BuildSkillDelete(r, confirm) })
				},
			},
			skillFileSubcommand(),
		},
	}
}

// skillRefFor reads the skill name argument and the --scope, --owner, and
// --workspace flags. Only an explicit --workspace is sent.
func skillRefFor(c *cli.Command) (request.SkillRef, error) {
	name := c.Args().Get(0)
	if name == "" {
		return request.SkillRef{}, fmt.Errorf("skill name required")
	}
	return request.SkillRef{Name: name, Scope: c.String("scope"), Owner: c.String("owner"), Workspace: workspaceArg(c)}, nil
}

// skillDo sends one skill request and prints the JSON reply.
func skillDo(c *cli.Command, build func(request.SkillRef) request.HTTPRequest) error {
	r, err := skillRefFor(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := client.DoHTTP(build(r), &out); err != nil {
		return err
	}
	return encodeJSON(c, out)
}

func runSkillList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	archived, err := archivedFilter(c)
	if err != nil {
		return err
	}
	var body struct {
		Skills []map[string]any `json:"skills"`
	}
	l := request.SkillList{
		Scope: c.String("scope"), Owner: c.String("owner"), Workspace: workspaceArg(c),
		EffectiveFor: c.String("effective-for"), Archived: archived, Limit: c.Int("limit"),
	}
	if err := client.GetJSON(l.Path(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	w := outWriter(c)
	headers := []string{"Name", "Scope", "Owner", "Status", "Provenance", "Overwritten by", "Used 30d"}
	if archived != "" {
		headers = append(headers, "Archived")
	}
	tbl := newTable(w, headers)
	for _, sk := range body.Skills {
		owner := ""
		if o, ok := sk["owner"].(map[string]any); ok {
			owner = mapStr(o, "name")
		}
		by := mapStr(sk, "overwritten_by")
		if list, ok := sk["overridden_by"].([]any); ok && by == "" {
			parts := make([]string, len(list))
			for i, v := range list {
				parts[i] = fmt.Sprint(v)
			}
			by = strings.Join(parts, ", ")
		}
		row := table.Row{
			mapStr(sk, "name"), mapStr(sk, "scope"), owner, mapStr(sk, "status"),
			mapStr(sk, "provenance"), by, mapStr(sk, "used_30d"),
		}
		if archived != "" {
			row = append(row, dash(archivedDate(sk)))
		}
		tbl.AppendRow(row)
	}
	renderTable(tbl)
	return nil
}

func runSkillCreate(_ context.Context, c *cli.Command) error {
	name := c.Args().Get(0)
	if name == "" {
		return fmt.Errorf("name required")
	}
	spec := request.SkillSpec{
		Name:         name,
		SourceGit:    c.String("source-git"),
		SourceFolder: c.String("source-folder"),
		Scope:        c.String("scope"),
		Owner:        c.String("owner"),
		Workspace:    workspaceArg(c),
		Note:         c.String("note"),
	}
	if spec.SourceGit == "" && spec.SourceFolder == "" {
		md, err := readFileOrStdin(c.String("file"))
		if err != nil {
			return err
		}
		spec.SkillMD = md
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var out map[string]any
	return client.DoHTTP(spec.Build(), &out)
}

func runSkillUpdate(_ context.Context, c *cli.Command) error {
	r, err := skillRefFor(c)
	if err != nil {
		return err
	}
	md, err := readFileOrStdin(c.String("file"))
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	harnesses, err := parseKeyValues(c.StringSlice("harness"))
	if err != nil {
		return err
	}
	return client.DoHTTP(request.BuildSkillPut(r, md, harnesses, c.String("if-match")), nil)
}

func secretFilterFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "query", Usage: "match part of a name"},
		&cli.StringFlag{Name: "folder", Usage: "only items in this folder"},
		&cli.IntFlag{Name: "limit", Usage: "maximum rows to return"},
		&cli.StringFlag{Name: "cursor", Usage: "continue after the cursor of the last page"},
		&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
	}
}

func secretFilter(c *cli.Command) request.SecretsFilter {
	return request.SecretsFilter{
		Query: c.String("query"), Source: c.String("source"), Folder: c.String("folder"),
		Page: c.String("cursor"), Limit: c.Int("limit"), Managed: c.Bool("managed"),
	}
}

func secretCommand() *cli.Command {
	return &cli.Command{
		Name:  "secret",
		Usage: "manage secrets",
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "list secret names",
				Flags: append([]cli.Flag{
					&cli.StringFlag{Name: "source", Usage: "only names from this source"},
					&cli.BoolFlag{Name: "managed", Usage: "list the names that Trebi writes"},
				}, secretFilterFlags()...),
				Action: func(_ context.Context, c *cli.Command) error {
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					var raw json.RawMessage
					if err := client.GetJSON(request.BuildSecretsListPath(secretFilter(c)), &raw); err != nil {
						return err
					}
					if c.Bool("json") {
						return encodeJSON(c, raw)
					}
					var body struct {
						Items []struct {
							Name        string `json:"name"`
							SourceTitle string `json:"source_title"`
							Where       string `json:"where"`
							UsedBy      int    `json:"used_by"`
							LastUsed    string `json:"last_used"`
							Owner       *struct {
								Label string `json:"label"`
							} `json:"owner"`
						} `json:"items"`
						Next string `json:"next_cursor"`
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						return err
					}
					w := outWriter(c)
					headers := []string{"Name", "Comes from", "Used by", "Last used"}
					if c.Bool("managed") {
						headers = append(headers, "Managed by")
					}
					tbl := newTable(w, headers)
					for _, it := range body.Items {
						from := it.SourceTitle
						if it.Where != "" && it.Where != "this machine" {
							from += ": " + it.Where
						}
						row := table.Row{it.Name, from, it.UsedBy, cmp.Or(it.LastUsed, "-")}
						if c.Bool("managed") && it.Owner != nil {
							row = append(row, it.Owner.Label)
						}
						tbl.AppendRow(row)
					}
					renderTable(tbl)
					if body.Next != "" {
						fmt.Fprintf(w, "next: %s\n", body.Next)
					}
					return nil
				},
			},
			{
				Name:      "set",
				Usage:     "set a secret value, or bind a name to an item of a source",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "from-file", Usage: "read the value from a file (`-` for stdin)"},
					&cli.StringFlag{Name: "source", Usage: "source that holds the value (default: Trebi)"},
					&cli.StringFlag{Name: "ref", Usage: "item in the source, as SOURCE:REF or REF; with no value it binds the name to the item"},
					&cli.StringFlag{Name: "folder", Usage: "folder for a new item"},
					&cli.StringFlag{Name: "field", Usage: "field of the item"},
				},
				Action: runSecretSet,
			},
			{
				Name:      "delete",
				Usage:     "delete secret",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					forceFlag("required; jobs that read the secret will fail"),
					&cli.BoolFlag{Name: "remove-value", Usage: "also delete the item in the source"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					confirm, err := confirmed(c, "deletes secret "+c.Args().Get(0))
					if err != nil {
						return err
					}
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					req := request.BuildSecretDelete(c.Args().Get(0), confirm)
					if c.Bool("remove-value") {
						req = request.BuildSecretDeleteValue(c.Args().Get(0), confirm)
					}
					var res secretWrite
					if err := client.DoHTTP(req, &res); err != nil {
						return err
					}
					res.print(c, c.Args().Get(0))
					return nil
				},
			},
			{
				Name:      "request",
				Usage:     "ask the user to type the value of a secret in the Inbox",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "reason", Usage: "why you need the secret (required)"},
					&cli.StringFlag{Name: "source", Usage: "source where the value goes (default: Trebi)"},
				},
				Action: runSecretRequest,
			},
			{
				Name:      "actions",
				Usage:     "show what agents can do with the secrets of a source",
				ArgsUsage: "<source>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:    runSecretActions,
			},
			{
				Name:      "action",
				Usage:     "set what agents can do with the secrets of a source: on, ask (they need your approval), or off",
				ArgsUsage: "<source> <action> <on|ask|off>",
				Action:    runSecretActionState,
			},
			{
				Name:      "folders",
				Usage:     "set the folders of a source that Trebi can use; with no folder it shares none",
				ArgsUsage: "<source> [folder...]",
				Action:    runSecretFolders,
			},
			{
				Name:  "sources",
				Usage: "list the places that hold secrets",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					var raw json.RawMessage
					if err := client.GetJSON(request.BuildSecretSourcesPath(), &raw); err != nil {
						return err
					}
					if c.Bool("json") {
						return encodeJSON(c, raw)
					}
					var body struct {
						Sources []struct {
							ID, Title, State string
						} `json:"sources"`
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						return err
					}
					tbl := newTable(outWriter(c), []string{"Source", "Name", "State"})
					for _, src := range body.Sources {
						tbl.AppendRow(table.Row{src.ID, src.Title, src.State})
					}
					renderTable(tbl)
					return nil
				},
			},
			{
				Name:      "items",
				Usage:     "list the items of one source",
				ArgsUsage: "<source>",
				Flags:     secretFilterFlags(),
				Action: func(_ context.Context, c *cli.Command) error {
					if c.NArg() != 1 {
						return fmt.Errorf("source required")
					}
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					var raw json.RawMessage
					if err := client.GetJSON(request.BuildSecretItemsPath(c.Args().First(), secretFilter(c)), &raw); err != nil {
						return err
					}
					if c.Bool("json") {
						return encodeJSON(c, raw)
					}
					var body struct {
						Items []struct {
							Ref    string   `json:"ref"`
							Fields []string `json:"fields"`
						} `json:"items"`
						Next string `json:"next_cursor"`
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						return err
					}
					w := outWriter(c)
					tbl := newTable(w, []string{"Item", "Fields"})
					for _, it := range body.Items {
						tbl.AppendRow(table.Row{it.Ref, strings.Join(it.Fields, ", ")})
					}
					renderTable(tbl)
					if body.Next != "" {
						fmt.Fprintf(w, "next: %s\n", body.Next)
					}
					return nil
				},
			},
			{
				Name:  "activity",
				Usage: "show who read or changed secrets",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "source", Usage: "only this source"},
					&cli.StringFlag{Name: "name", Usage: "only this secret name"},
					&cli.IntFlag{Name: "limit", Usage: "maximum rows to return"},
					&cli.StringFlag{Name: "cursor", Usage: "continue after the cursor of the last page"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: func(_ context.Context, c *cli.Command) error {
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					var raw json.RawMessage
					path := request.BuildSecretActivityPath(c.String("source"), c.String("name"), c.Int("limit"), c.String("cursor"))
					if err := client.GetJSON(path, &raw); err != nil {
						return err
					}
					if c.Bool("json") {
						return encodeJSON(c, raw)
					}
					var body struct {
						Items []struct {
							Name, Source, Kind, Actor, At string
							RunID                         string `json:"run_id"`
						} `json:"items"`
						Next string `json:"next_cursor"`
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						return err
					}
					w := outWriter(c)
					tbl := newTable(w, []string{"When", "Name", "Source", "Kind", "By"})
					for _, a := range body.Items {
						tbl.AppendRow(table.Row{a.At, a.Name, a.Source, a.Kind, cmp.Or(a.RunID, a.Actor)})
					}
					renderTable(tbl)
					if body.Next != "" {
						fmt.Fprintf(w, "next: %s\n", body.Next)
					}
					return nil
				},
			},
			{
				Name:      "refresh",
				Usage:     "drop the cached values of a source and read its state again",
				ArgsUsage: "<source>",
				Action: func(_ context.Context, c *cli.Command) error {
					if c.NArg() != 1 {
						return fmt.Errorf("source required")
					}
					client, err := clientFor(c)
					if err != nil {
						return err
					}
					return client.DoHTTP(request.BuildSecretSourceRefresh(c.Args().First()), nil)
				},
			},
		},
	}
}

// runSecretSet sets a value, or binds the name to an item of a source when it
// gets a ref and no value.
func runSecretSet(_ context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		if c.NArg() > 1 {
			return errSecretValueArg
		}
		return fmt.Errorf("name required")
	}
	name := c.Args().First()
	put := request.SecretPut{Source: c.String("source"), Ref: c.String("ref"), Folder: c.String("folder"), Field: c.String("field")}
	if src, ref, ok := strings.Cut(put.Ref, ":"); ok && put.Source == "" {
		put.Source, put.Ref = src, ref
	}
	if put.Ref != "" && put.Source == "" {
		return fmt.Errorf("--ref needs a source: use --source or SOURCE:REF")
	}
	// A ref with no value binds. Any other set needs a value.
	if put.Ref == "" || c.String("from-file") != "" {
		value, err := secretSetValue(c)
		if err != nil {
			return err
		}
		put.Value = value
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res secretWrite
	if err := client.DoHTTP(request.BuildSecretPut(name, put), &res); err != nil {
		return err
	}
	res.print(c, name)
	return nil
}

// secretWrite is the reply of a set or a delete. A pending state means that
// the user must approve in the Inbox.
type secretWrite struct {
	State string `json:"state"`
}

func (r secretWrite) print(c *cli.Command, name string) {
	if r.State == "pending" {
		fmt.Fprintf(outWriter(c), "Waiting for the user to approve %s in the Inbox.\n", name)
	}
}

func runSecretRequest(_ context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: trebi secret request <name> --reason TEXT [--source S]")
	}
	if strings.TrimSpace(c.String("reason")) == "" {
		return fmt.Errorf("--reason is required")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	name := c.Args().First()
	if err := client.DoHTTP(request.BuildSecretRequest(name, c.String("reason"), c.String("source")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Waiting for the user to type %s in the Inbox.\n", name)
	return nil
}

// secretExecCommand is the `secret exec` subcommand. exec replaces the
// process; nil means syscall.Exec.
func secretExecCommand(exec func(path string, argv, env []string) error) *cli.Command {
	return &cli.Command{
		Name:      "exec",
		Usage:     "run one command with secrets in its env; Trebi never prints a value",
		ArgsUsage: "[VAR=]NAME... -- CMD [ARGS...]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "reason", Usage: "why the command needs the secrets; the user reads it"},
			&cli.DurationFlag{Name: "wait", Value: execWait, Usage: "how long to wait for the user to allow the secrets"},
		},
		Action: func(ctx context.Context, c *cli.Command) error { return runSecretExec(ctx, c, exec) },
	}
}

const (
	execWait      = 10 * time.Minute
	execPollChunk = 30 * time.Second
	execRounds    = 3
	// exitTempFail is EX_TEMPFAIL: the user did not answer yet.
	exitTempFail = 75
)

// execReply is the reply of POST /v1/secrets/exec. It holds the values only
// on a 200.
type execReply struct {
	Env       map[string]string `json:"env"`
	State     string            `json:"state"`
	RequestID string            `json:"request_id"`
}

// runSecretExec asks for the values of the secrets and replaces this process
// with the command. The CLI keeps no copy after the exec, and it never writes
// a value. An error names the secrets only.
func runSecretExec(ctx context.Context, c *cli.Command, exec func(string, []string, []string) error) error {
	names, cmd, err := parseSecretExec(c.Root().Args().Slice(), c.Args().Slice())
	if err != nil {
		return err
	}
	if exec == nil {
		exec = syscall.Exec
	}
	path, err := osexec.LookPath(cmd[0])
	if err != nil {
		return fmt.Errorf("command not found: %s", cmd[0])
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	stderr := io.Writer(os.Stderr)
	if w := c.Root().ErrWriter; w != nil {
		stderr = w
	}
	list := slices.Sorted(maps.Values(names))
	deadline := time.Now().Add(c.Duration("wait"))
	for round := 0; round < execRounds; round++ {
		var res execReply
		if err := client.DoHTTP(request.BuildSecretExec(names, c.String("reason")), &res); err != nil {
			return err
		}
		if res.State != "pending" {
			return exec(path, cmd, mergeEnv(os.Environ(), res.Env))
		}
		if round == 0 {
			fmt.Fprintf(stderr, "Waiting for the user to allow %s in the Inbox.\n", strings.Join(list, ", "))
		}
		state, err := waitSecretExec(ctx, client, res.RequestID, deadline)
		if err != nil {
			return err
		}
		switch state {
		case "allowed":
			continue
		case "declined":
			return fmt.Errorf("the user declined %s: do not try again, and tell the user what you need", strings.Join(list, ", "))
		}
		return cli.Exit("The user has not answered yet. Run the same command again later.", exitTempFail)
	}
	return fmt.Errorf("the user allowed %s, but the daemon asks again: run the same command again later", strings.Join(list, ", "))
}

// parseSecretExec splits the positional args into the secrets and the
// command. The parser drops "--" from args, so raw shows where the command
// starts: the command is the same number of last args as the raw args after
// the first "--".
func parseSecretExec(raw, args []string) (names map[string]string, cmd []string, err error) {
	errNeedCmd := errors.New("trebi secret exec needs a command after --; it never prints a value")
	d := slices.Index(raw, "--")
	if d < 0 || d == len(raw)-1 {
		return nil, nil, errNeedCmd
	}
	i := len(args) - (len(raw) - d - 1)
	if i < 0 || i > len(args) {
		return nil, nil, errNeedCmd
	}
	if i == 0 {
		return nil, nil, errors.New("usage: trebi secret exec [VAR=]NAME... -- CMD [ARGS...]")
	}
	names = map[string]string{}
	for _, a := range args[:i] {
		v, n, ok := strings.Cut(a, "=")
		if !ok {
			v, n = a, a
		}
		if v == "" || n == "" {
			return nil, nil, fmt.Errorf("%q is not VAR=NAME or NAME", a)
		}
		if _, dup := names[v]; dup {
			return nil, nil, fmt.Errorf("the variable %s is set twice", v)
		}
		names[v] = n
	}
	return names, args[i:], nil
}

// waitSecretExec polls until the user answers, or until deadline.
func waitSecretExec(ctx context.Context, client *APIClient, id string, deadline time.Time) (string, error) {
	for {
		left := time.Until(deadline)
		if left <= 0 || ctx.Err() != nil {
			return "pending", nil
		}
		var res execReply
		if err := client.DoHTTP(request.HTTPRequest{Method: "GET", Path: request.BuildSecretExecWaitPath(id, int(min(left, execPollChunk).Milliseconds()))}, &res); err != nil {
			return "", err
		}
		if res.State != "pending" {
			return res.State, nil
		}
	}
}

// mergeEnv sets the secret variables over the current env.
func mergeEnv(env []string, secret map[string]string) []string {
	out := make([]string, 0, len(env)+len(secret))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if _, set := secret[k]; !set {
			out = append(out, kv)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(secret)) {
		out = append(out, k+"="+secret[k])
	}
	return out
}

func printSecretActions(c *cli.Command, actions []secrets.ActionView) {
	tbl := newTable(outWriter(c), []string{"Action", "State", "Default"})
	for _, a := range actions {
		state := string(a.State)
		if a.Fixed {
			state += " (fixed)"
		}
		tbl.AppendRow(table.Row{a.Action, state, a.Default})
	}
	renderTable(tbl)
}

func runSecretActions(_ context.Context, c *cli.Command) error {
	if c.NArg() != 1 {
		return fmt.Errorf("usage: trebi secret actions <source>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Actions []secrets.ActionView `json:"actions"`
	}
	if err := client.GetJSON(request.BuildSecretActionsPath(c.Args().First()), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	printSecretActions(c, body.Actions)
	return nil
}

func runSecretActionState(_ context.Context, c *cli.Command) error {
	if c.NArg() != 3 {
		return fmt.Errorf("usage: trebi secret action <source> <action> <on|ask|off>")
	}
	if os.Getenv("TREBI_RUN_TOKEN") != "" {
		return fmt.Errorf("only the user can change what agents can do")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Actions []secrets.ActionView `json:"actions"`
	}
	if err := client.DoHTTP(request.BuildSecretActionState(c.Args().Get(0), c.Args().Get(1), c.Args().Get(2)), &body); err != nil {
		return err
	}
	printSecretActions(c, body.Actions)
	return nil
}

func runSecretFolders(_ context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: trebi secret folders <source> [folder...]")
	}
	if os.Getenv("TREBI_RUN_TOKEN") != "" {
		return fmt.Errorf("only the user can change what agents can do")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	args := c.Args().Slice()
	return client.DoHTTP(request.BuildSecretFolders(args[0], args[1:]), nil)
}

var errSecretValueArg = errors.New("trebi secret set takes no value: pipe it with --from-file -")

// secretSetValue reads the value from --from-file, or from a hidden prompt on
// a terminal. A value on the command line or on a pipe with no --from-file is
// an error, because the value would reach the shell history or a transcript.
func secretSetValue(c *cli.Command) (string, error) {
	in := io.Reader(os.Stdin)
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	if f := c.String("from-file"); f != "" {
		var b []byte
		var err error
		if f == "-" {
			b, err = io.ReadAll(in)
		} else {
			b, err = os.ReadFile(f)
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\n"), nil
	}
	if c.Root().Reader == nil && term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Value (hidden): ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return "", errSecretValueArg
}
