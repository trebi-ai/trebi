package cli

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	core "github.com/trebi-ai/trebi-artifacts"
	artcli "github.com/trebi-ai/trebi-artifacts/cli"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
)

func artifactCommand() *cli.Command { //nolint:funlen // static command table
	ws := func() cli.Flag {
		return &cli.StringFlag{Name: "workspace", Aliases: []string{"w"}, Sources: cli.EnvVars("TREBI_WORKSPACE"), Usage: "workspace id or name"}
	}
	jsonFlag := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "emit JSON"} }
	return &cli.Command{
		Name:  "artifact",
		Usage: "save, read, and send the documents that agents and jobs make",
		Commands: append([]*cli.Command{
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Usage:   "list artifacts, newest first",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "owner", Usage: "assistant | job:<name> | agent:<name>"},
					&cli.StringFlag{Name: "kind", Usage: "markdown | email | html | table | json | code | svg | image | pdf | file"},
					&cli.StringFlag{Name: "q", Usage: "text to find in the name or the title"},
					&cli.BoolFlag{Name: "data", Usage: "only artifacts that have datasets"},
					&cli.StringFlag{Name: "run", Usage: "only the versions that this run saved"},
					&cli.StringFlag{Name: "conversation", Usage: "only the artifacts of this conversation"},
					&cli.IntFlag{Name: "limit", Usage: "page size"},
					jsonFlag(),
				},
				Action: runArtifactList,
			},
			{
				Name:      "show",
				ArgsUsage: "<artifact>",
				Usage:     "show one artifact and its versions",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactShow,
			},
			{
				Name:      "get",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "print the content of a version (the latest by default)",
				Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "write the content to this file"}},
				Action:    runArtifactGet,
			},
			{
				Name:      "put",
				ArgsUsage: "<name>",
				Usage:     "save a new version from a file, a folder, or stdin",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "from", Aliases: []string{"f", "template"}, Usage: "file to save; - or no flag reads stdin"},
					&cli.StringFlag{Name: "title", Usage: "the title that the user sees"},
					&cli.StringFlag{Name: "kind", Usage: "the kind; the default comes from the file name"},
					&cli.StringFlag{Name: "note", Usage: "what changed in this version"},
					&cli.StringFlag{Name: "dir", Usage: "folder to save as the files of the artifact"},
					&cli.StringFlag{Name: "path", Usage: "path of the file in the artifact; with --from or stdin, saves that one file"},
					&cli.StringFlag{Name: "mode", Usage: "patch keeps the files that you do not name (default); replace drops them"},
					&cli.StringSliceFlag{Name: "remove", Usage: "path of a file to remove from the artifact; repeat it"},
					&cli.IntFlag{Name: "base", Usage: "the version that this save starts from"},
					&cli.IntFlag{Name: "base-rev", Usage: "the revision of that version that this save starts from"},
					&cli.StringFlag{Name: "artifact", Usage: "save to this artifact id instead of a name"},
					&cli.StringFlag{Name: "owner", Usage: "assistant | job:<name> | agent:<name>, for a new artifact outside a run"},
					&cli.StringFlag{Name: "data", Usage: "the data file of a report"},
					jsonFlag(),
				},
				Action: runArtifactPut,
			},
			{
				Name:      "edit",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "change the text of one file: each --old text must occur once",
				Flags: []cli.Flag{
					ws(),
					&cli.StringFlag{Name: "path", Usage: "path of the file in the artifact; the default is the entry file"},
					&cli.IntFlag{Name: "base", Usage: "the version that this edit starts from; the default is the n of <artifact>@n"},
					&cli.IntFlag{Name: "base-rev", Usage: "the revision of that version that this edit starts from"},
					&cli.StringSliceFlag{Name: "old", Usage: "the text to replace; pair each --old with a --new"},
					&cli.StringSliceFlag{Name: "new", Usage: "the new text"},
					&cli.StringFlag{Name: "edits", Usage: "JSON file with a list of {old, new} edits"},
					&cli.StringFlag{Name: "note", Usage: "what changed in this version"},
					jsonFlag(),
				},
				Action: runArtifactEdit,
			},
			{
				Name:      "files",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "list the files of a version",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactFiles,
			},
			{
				Name:      "cat",
				ArgsUsage: "<artifact>[@n] <path>",
				Usage:     "print one file of a version",
				Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "write the file to this path"}},
				Action:    runArtifactCat,
			},
			{
				Name:      "link",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "print a link that opens a version in a browser",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactLink,
			},
			{
				Name:      "versions",
				ArgsUsage: "<artifact>",
				Usage:     "list the versions of an artifact",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactVersions,
			},
			{
				Name:      "pin",
				ArgsUsage: "<artifact>@<n>",
				Usage:     "keep a version from the version limit",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "off", Usage: "remove the pin"}},
				Action:    runArtifactPin,
			},
			{
				Name:      "send",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "send an email draft from its from: line",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "draft", Usage: "save it to the drafts of the mailbox; do not send"}, jsonFlag()},
				Action:    runArtifactSend,
			},
			{
				Name:      "refresh",
				ArgsUsage: "<artifact>",
				Usage:     "run the sources of the datasets of an artifact",
				Flags: []cli.Flag{ws(), &cli.StringFlag{Name: "dataset", Usage: "refresh this dataset only; the default is all datasets with a source"},
					&cli.StringSliceFlag{Name: "input", Usage: "parameter value as name=value; repeat it"}, jsonFlag()},
				Action: runArtifactRefresh,
			},
			{
				Name:      "data",
				ArgsUsage: "<artifact>",
				Usage:     "list the datasets of an artifact, or read and write one",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactData,
				Commands: []*cli.Command{
					{
						Name:      "show",
						ArgsUsage: "<artifact> <dataset>",
						Usage:     "show the index of a dataset: the columns, the files, and the first rows",
						Flags:     []cli.Flag{ws(), &cli.IntFlag{Name: "version", Usage: "a data version; the default is the newest"}, jsonFlag()},
						Action:    runArtifactDataShow,
					},
					{
						Name:      "rows",
						ArgsUsage: "<artifact> <dataset>",
						Usage:     "read rows of a dataset",
						Flags: []cli.Flag{ws(), &cli.StringFlag{Name: "columns", Usage: "column names, separated by commas"},
							&cli.IntFlag{Name: "offset", Usage: "rows to skip"}, &cli.IntFlag{Name: "limit", Usage: "rows to read; 1000 at most"},
							&cli.IntFlag{Name: "version", Usage: "a data version; the default is the newest"}, jsonFlag()},
						Action: runArtifactDataRows,
					},
					{
						Name:      "history",
						ArgsUsage: "<artifact> <dataset>",
						Usage:     "list the kept data versions of a dataset",
						Flags:     []cli.Flag{ws(), &cli.IntFlag{Name: "limit", Usage: "page size"}, jsonFlag()},
						Action:    runArtifactDataHistory,
					},
					{
						Name:      "append",
						ArgsUsage: "<artifact> <dataset>",
						Usage:     "add rows from a CSV file with a header line to a dataset that trebi.json marks as writable",
						Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "file", Usage: "the CSV file; the default is stdin"}, jsonFlag()},
						Action:    runArtifactDataAppend,
					},
				},
			},
			{
				Name:      "access",
				ArgsUsage: "<artifact>",
				Usage:     "list the connection operations that an artifact uses, or change the access",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactAccess,
				Commands: []*cli.Command{
					{
						Name:      "allow",
						ArgsUsage: "<artifact>",
						Usage:     "allow the pending operations of an artifact, or only the ones that --op names",
						Flags:     []cli.Flag{ws(), &cli.StringSliceFlag{Name: "op", Usage: "an operation as connection.operation; repeat it"}},
						Action:    runArtifactAccessDecide("allow"),
					},
					{
						Name:      "deny",
						ArgsUsage: "<artifact>",
						Usage:     "deny the pending operations of an artifact, or only the ones that --op names",
						Flags:     []cli.Flag{ws(), &cli.StringSliceFlag{Name: "op", Usage: "an operation as connection.operation; repeat it"}},
						Action:    runArtifactAccessDecide("deny"),
					},
					{
						Name:      "set",
						ArgsUsage: "<artifact> <connection.operation>",
						Usage:     "change the mode or the state of one operation",
						Flags: []cli.Flag{ws(),
							&cli.StringFlag{Name: "mode", Usage: "allow (a page changes data with no dialog) | ask; a write operation only"},
							&cli.StringFlag{Name: "state", Usage: "allowed | denied"}},
						Action: runArtifactAccessSet,
					},
				},
			},
			{
				Name:      "records",
				ArgsUsage: "<artifact>",
				Usage:     "list the documents that the page of an artifact keeps with its db capability",
				Flags: []cli.Flag{ws(),
					&cli.StringFlag{Name: "collection", Usage: "show one collection; the default is all"},
					&cli.StringFlag{Name: "viewer", Usage: "show the documents of one viewer, for example owner"},
					&cli.StringFlag{Name: "after", Usage: "start after this key or cursor"},
					&cli.IntFlag{Name: "limit", Usage: "page size"}, jsonFlag()},
				Action: runArtifactRecords,
			},
			{
				Name:      "schedule",
				ArgsUsage: "<artifact>",
				Usage:     "send an artifact by email on a schedule; each send refreshes its datasets first",
				Flags: []cli.Flag{ws(),
					&cli.StringFlag{Name: "every", Usage: "interval, for example 24h"},
					&cli.StringFlag{Name: "cron", Usage: "5-field cron line, for example '0 9 * * 1'"},
					&cli.StringFlag{Name: "timezone", Usage: "time zone of the cron line"},
					&cli.StringSliceFlag{Name: "email", Usage: "send the artifact to this address; repeat it"},
					&cli.StringFlag{Name: "subject", Usage: "subject of the mail; the default is the title"},
					&cli.BoolFlag{Name: "off", Usage: "remove the schedule"}, jsonFlag()},
				Action: runArtifactSchedule,
			},
			artifactShareCommand(ws, jsonFlag),
			{
				Name:      "deliveries",
				ArgsUsage: "<artifact>",
				Usage:     "list the mails that sent this artifact",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactDeliveries,
			},
			{
				Name:      "ask",
				ArgsUsage: "<artifact>[@n] <text>",
				Usage:     "ask the owner of an artifact for a change, in the chat of the artifact",
				Flags:     []cli.Flag{ws(), &cli.StringFlag{Name: "selection", Usage: "the part of the content that the request is about"}, jsonFlag()},
				Action:    runArtifactAsk,
			},
			{
				Name:      "chat",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "open the chat with the owner of an artifact",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactChat,
			},
			artifactCommentCommand(ws, jsonFlag),
			{
				Name:      "export",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "write a doc as a Markdown, HTML, or Word file; --dir reads a folder",
				Flags: []cli.Flag{ws(),
					&cli.StringFlag{Name: "format", Aliases: []string{"f"}, Value: "md", Usage: "md | html | docx; pdf with --dir"},
					&cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "write the file to this path; docx and zip need it"},
					&cli.StringFlag{Name: "dir", Usage: "export the doc of this folder instead of a saved artifact; works with no daemon"}},
				Action: runArtifactExport,
			},
			{
				Name:      "render",
				ArgsUsage: "<artifact>[@n]",
				Usage:     "fill a report with other data and print it; saves nothing; --dir reads a folder",
				Flags: []cli.Flag{ws(),
					&cli.StringFlag{Name: "data", Usage: "the data file to fill; the default is the data of the version, else its example"},
					&cli.StringFlag{Name: "format", Aliases: []string{"f"}, Value: "md", Usage: "md | html | email (the whole mail, as a send would make it)"},
					&cli.StringFlag{Name: "out", Aliases: []string{"o"}, Usage: "write the content to this file"},
					&cli.StringFlag{Name: "dir", Usage: "fill the report of this folder instead of a saved artifact; works with no daemon"}, jsonFlag()},
				Action: runArtifactRender,
			},
			{
				Name:      "rm",
				Aliases:   []string{"delete"},
				ArgsUsage: "<artifact>",
				Usage:     "delete an artifact and every version of it",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the delete"}},
				Action:    runArtifactRemove,
			},
		}, artifactFolderCommands()...),
	}
}

// artifactFolderCommands mounts the stateless check and build of the
// trebi-artifacts CLI under trebi artifact. They read a folder and write a
// folder, so they run with the daemon down and have no route.
func artifactFolderCommands() []*cli.Command {
	lib, err := elements.New(elements.FS())
	if err != nil {
		return nil
	}
	var out []*cli.Command
	for _, c := range artcli.Commands(artcli.Options{Name: "artifact", Elements: lib}) {
		if c.Name == "check" || c.Name == "build" {
			out = append(out, c)
		}
	}
	return out
}

// artifactArg reads <artifact>[@n] into a ref and a version.
func artifactArg(c *cli.Command, usage string) (request.ArtifactRef, string, error) {
	if c.Args().Len() < 1 {
		return request.ArtifactRef{}, "", fmt.Errorf("usage: trebi artifact %s", usage)
	}
	name, n := request.SplitArtifactRef(c.Args().First())
	return request.ArtifactRef{Ref: name, Workspace: workspaceArg(c)}, n, nil
}

func runArtifactList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if run := c.String("run"); run != "" {
		var body map[string]any
		if err := client.GetJSON(request.BuildRunArtifactsPath(run), &body); err != nil {
			return err
		}
		return encodeJSON(c, body)
	}
	f := request.ArtifactFilter{Workspace: workspaceArg(c), Owner: c.String("owner"), Kind: c.String("kind"),
		Query: c.String("q"), Conversation: c.String("conversation"), Limit: c.Int("limit")}
	if c.IsSet("data") {
		data := c.Bool("data")
		f.Data = &data
	}
	var body struct {
		Items      []artifacts.Artifact `json:"items"`
		NextCursor string               `json:"next_cursor,omitempty"`
	}
	if err := client.GetJSON(request.BuildArtifactListPath(f), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Name", "Title", "Kind", "Owner", "Version", "Updated"})
	for _, a := range body.Items {
		owner := a.OwnerKind
		if a.OwnerID != "" {
			owner += ":" + a.OwnerID
		}
		tbl.AppendRow(table.Row{a.Name, a.Title, a.Kind, owner, a.LatestVersion, a.UpdatedAt.Local().Format("2006-01-02 15:04")})
	}
	renderTable(tbl)
	return nil
}

func runArtifactShow(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "show <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var art artifacts.Artifact
	if err := client.GetJSON(a.GetPath(), &art); err != nil {
		return err
	}
	var vs struct {
		Items []artifacts.Version `json:"items"`
	}
	if err := client.GetJSON(a.VersionsPath(), &vs); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, map[string]any{"artifact": art, "versions": vs.Items})
	}
	out := outWriter(c)
	fmt.Fprintf(out, "%s  %s  %s  %s\n", art.ID, art.Name, art.Kind, art.Title)
	fmt.Fprintf(out, "owner: %s %s  versions: %d  sent: %d\n", art.OwnerKind, art.OwnerID, art.VersionCount, art.DeliveryCount)
	printArtifactVersions(c, vs.Items)
	return nil
}

func printArtifactVersions(c *cli.Command, vs []artifacts.Version) {
	tbl := newTable(outWriter(c), []string{"N", "Size", "File", "Origin", "Pinned", "Sent", "Note", "Created"})
	for _, v := range vs {
		tbl.AppendRow(table.Row{v.N, v.SizeBytes, v.FileName, cmp.Or(v.RunID, v.OriginKind), v.Pinned, v.Delivered, v.Note,
			v.CreatedAt.Local().Format("2006-01-02 15:04")})
	}
	renderTable(tbl)
}

func runArtifactGet(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "get <artifact>[@n]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	raw, err := client.GetRaw(a.ContentPath(n, request.ContentOpts{}))
	if err != nil {
		return err
	}
	if out := c.String("out"); out != "" {
		return os.WriteFile(out, raw, 0o600)
	}
	_, err = outWriter(c).Write(raw)
	return err
}

func runArtifactPut(_ context.Context, c *cli.Command) error {
	name := c.Args().First()
	spec := request.ArtifactPutSpec{Workspace: workspaceArg(c), Name: name, ArtifactID: c.String("artifact"),
		Title: c.String("title"), Kind: c.String("kind"), Note: c.String("note"), Owner: c.String("owner"),
		Mode: c.String("mode"), Remove: c.StringSlice("remove")}
	if spec.Name == "" && spec.ArtifactID == "" {
		return errors.New("usage: trebi artifact put <name> --from <file> | --dir <folder>")
	}
	if c.IsSet("data") {
		return runArtifactFill(c, cmp.Or(spec.ArtifactID, name))
	}
	if c.IsSet("base") {
		b := c.Int("base")
		spec.Base = &b
	}
	if c.IsSet("base-rev") {
		b := c.Int("base-rev")
		spec.BaseRev = &b
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	batches, err := putBatches(c, &spec)
	if err != nil {
		return err
	}
	var res artifactSaved
	for i, b := range batches {
		if i > 0 {
			// Later batches add to the version that the first one made.
			n := res.Version.N
			b.Base, b.BaseRev, b.Mode, b.Remove = &n, nil, string(artifacts.SavePatch), nil
		}
		res = artifactSaved{}
		if err := client.DoHTTP(b.Build(), &res); err != nil {
			return staleHint(err, cmp.Or(name, spec.ArtifactID))
		}
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintln(outWriter(c), res.line())
	if res.Artifact.PendingAccess > 0 {
		fmt.Fprintf(outWriter(c), "%d operations wait for the user to allow them: trebi artifact access allow %s\n", res.Artifact.PendingAccess, res.Artifact.Name)
	}
	return nil
}

// artifactSaved is the reply of a save or an edit.
type artifactSaved struct {
	Artifact artifacts.Artifact `json:"artifact"`
	Version  artifacts.Version  `json:"version"`
}

// line is the output of a save. A save in the open edit session changes the
// version in place, so the line names its revision too.
func (s artifactSaved) line() string {
	out := fmt.Sprintf("saved %s@%d (%s)", s.Artifact.Name, s.Version.N, s.Artifact.ID)
	if s.Version.Rev > 1 {
		out += fmt.Sprintf(", revision %d: this edit session updates version %d", s.Version.Rev, s.Version.N)
	}
	return out
}

// appBundleMaxBytes is the raw size of an app bundle that goes in one save request. The base64 of it stays under the request cap of the daemon (64 MiB).
const appBundleMaxBytes = 46 << 20

// artifactBatchBytes is the size of the bytes in one save request. A folder
// that is larger goes in several saves of one session version.
var artifactBatchBytes = 32 << 20 //nolint:gochecknoglobals // a test sets a small value

// putBatches fills spec from the flags and returns the save requests. Most
// saves are one request. Outside a run, a folder is read here and split into
// requests of at most artifactBatchBytes.
func putBatches(c *cli.Command, spec *request.ArtifactPutSpec) ([]request.ArtifactPutSpec, error) {
	inRun := daemonReadsPaths()
	dir, from, to := c.String("dir"), c.String("from"), c.String("path")
	bundle := spec.Mode != "" || len(spec.Remove) > 0
	if to == "" && dir == "" && bundle && from != "" && from != "-" {
		to = filepath.Base(from)
	}
	switch {
	case dir != "":
		return dirBatches(spec, dir, from != "" || to != "", inRun)
	case to != "":
		f, err := putFileSpec(from, to, inRun)
		if err != nil {
			return nil, err
		}
		spec.Files = []request.ArtifactFileSpec{f}
	case from == "" && len(spec.Remove) > 0:
		// A save that only removes files reads no content.
	case spec.Mode != "":
		return nil, errors.New("--mode needs --dir, or --path with --from")
	default:
		if err := putContent(spec, from); err != nil {
			return nil, err
		}
	}
	return []request.ArtifactPutSpec{*spec}, nil
}

// dirBatches returns the save requests of a folder. In a run, the daemon
// reads the folder, so the result is one request. An app bundle is one
// request too: each save runs the check of the app on the whole bundle, so
// a part of a split would fail it. A bundle over appBundleMaxBytes fails.
func dirBatches(spec *request.ArtifactPutSpec, dir string, withFile, inRun bool) ([]request.ArtifactPutSpec, error) {
	if withFile {
		return nil, errors.New("use --dir, or --from with --path, not both")
	}
	if inRun {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		spec.FromDir = abs
		return []request.ArtifactPutSpec{*spec}, nil
	}
	files, err := readDirFiles(dir)
	if err != nil {
		return nil, err
	}
	if isAppBundle(dir) {
		size := 0
		for _, f := range files {
			size += base64.StdEncoding.DecodedLen(len(f.ContentBase64))
		}
		if size > appBundleMaxBytes {
			return nil, fmt.Errorf("an app bundle must be one save of at most %d MiB; remove large files or put them in the data folder", appBundleMaxBytes>>20)
		}
		spec.Files = files
		return []request.ArtifactPutSpec{*spec}, nil
	}
	return splitBatches(*spec, files, artifactBatchBytes), nil
}

// isAppBundle reports whether dir holds an app bundle: a trebi.json with the
// schema trebi-app/1. A file that is missing or does not parse gives false.
// The daemon checks the description.
func isAppBundle(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "trebi.json"))
	if err != nil {
		return false
	}
	var m struct {
		Schema string `json:"schema"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Schema == artifacts.AppSchema
}

// putFileSpec makes the file entry of one --path. In a run, a named source
// file goes by path; otherwise the bytes go in the request.
func putFileSpec(from, to string, inRun bool) (request.ArtifactFileSpec, error) {
	f := request.ArtifactFileSpec{Path: to}
	if from != "" && from != "-" && inRun {
		abs, err := filepath.Abs(from)
		if err != nil {
			return f, err
		}
		f.FromPath = abs
		return f, nil
	}
	if from == "-" {
		from = ""
	}
	raw, err := readBytesOrStdin(from)
	if err != nil {
		return f, err
	}
	f.ContentBase64 = base64.StdEncoding.EncodeToString(raw)
	return f, nil
}

// readDirFiles reads the regular files of a folder, small files first. The
// paths are relative and use "/".
func readDirFiles(dir string) ([]request.ArtifactFileSpec, error) {
	var out []request.ArtifactFileSpec
	sizes := map[string]int{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if core.Skip(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sizes[rel] = len(raw)
		out = append(out, request.ArtifactFileSpec{Path: rel, ContentBase64: base64.StdEncoding.EncodeToString(raw)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s has no files to save", dir)
	}
	slices.SortFunc(out, func(a, b request.ArtifactFileSpec) int {
		return cmp.Or(cmp.Compare(sizes[a.Path], sizes[b.Path]), strings.Compare(a.Path, b.Path))
	})
	return out, nil
}

// splitBatches cuts files into saves of at most limit bytes of content. A
// file over the limit goes alone. The first save keeps the mode, the remove
// list, and the live sources of spec.
func splitBatches(spec request.ArtifactPutSpec, files []request.ArtifactFileSpec, limit int) []request.ArtifactPutSpec {
	var out []request.ArtifactPutSpec
	cur := spec
	size := 0
	for _, f := range files {
		n := base64.StdEncoding.DecodedLen(len(f.ContentBase64))
		if len(cur.Files) > 0 && size+n > limit {
			out = append(out, cur)
			cur, size = spec, 0
			cur.Files = nil
		}
		cur.Files = append(cur.Files, f)
		size += n
	}
	return append(out, cur)
}

func runArtifactEdit(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "edit <artifact>[@n] --path <file> --base <n> --old <text> --new <text>")
	if err != nil {
		return err
	}
	e := request.ArtifactEdit{Path: c.String("path"), Note: c.String("note")}
	switch {
	case c.IsSet("base"):
		e.Base = c.Int("base")
	case n != "latest":
		if e.Base, err = strconv.Atoi(n); err != nil {
			return fmt.Errorf("version %q must be a number", n)
		}
	default:
		return errors.New("give --base: the version that the edit starts from")
	}
	if c.IsSet("base-rev") {
		r := c.Int("base-rev")
		e.BaseRev = &r
	}
	if e.Edits, err = editPairs(c.String("edits"), c.StringSlice("old"), c.StringSlice("new")); err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res artifactSaved
	if err := client.DoHTTP(a.Edit(e), &res); err != nil {
		return staleHint(err, a.Ref)
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintln(outWriter(c), res.line())
	return nil
}

// editPairs joins the edits of a JSON file and the --old and --new pairs, in
// that order.
func editPairs(file string, olds, news []string) ([]map[string]string, error) {
	var out []map[string]string
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("read %s: %w", file, err)
		}
	}
	if len(olds) != len(news) {
		return nil, errors.New("give one --new for each --old")
	}
	for i := range olds {
		out = append(out, map[string]string{"old": olds[i], "new": news[i]})
	}
	if len(out) == 0 {
		return nil, errors.New("give --old and --new, or --edits <file>")
	}
	return out, nil
}

func runArtifactFiles(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "files <artifact>[@n]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items    []artifacts.File    `json:"items"`
		Entry    string              `json:"entry"`
		Manifest *artifacts.Manifest `json:"manifest,omitempty"`
	}
	if err := client.GetJSON(a.FilesPath(n), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Path", "Size", "Type", "Entry"})
	for _, f := range body.Items {
		entry := ""
		if f.Path == body.Entry {
			entry = "yes"
		}
		tbl.AppendRow(table.Row{f.Path, f.SizeBytes, f.MIME, entry})
	}
	renderTable(tbl)
	return nil
}

func runArtifactLink(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "link <artifact>[@n]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var l artifacts.Link
	if err := client.DoHTTP(a.Link(n), &l); err != nil {
		return err
	}
	l.URL = client.URL(l.URL)
	if c.Bool("json") {
		return encodeJSON(c, l)
	}
	fmt.Fprintln(outWriter(c), l.URL)
	if l.HostURL != "" {
		fmt.Fprintln(outWriter(c), client.URL(l.HostURL))
	}
	return nil
}

func runArtifactCat(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi artifact cat <artifact>[@n] <path>")
	}
	a, n, err := artifactArg(c, "cat <artifact>[@n] <path>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	raw, err := client.GetRaw(a.FilePath(n, c.Args().Get(1)))
	if err != nil {
		return err
	}
	if out := c.String("out"); out != "" {
		return os.WriteFile(out, raw, 0o600)
	}
	_, err = outWriter(c).Write(raw)
	return err
}

// daemonReadsPaths reports whether a save can send a path in place of the
// bytes. Only a run has a working folder that the daemon reads. The assistant
// has a run token but no run, so it sends the bytes.
func daemonReadsPaths() bool {
	return os.Getenv("TREBI_RUN_ID") != ""
}

// putContent sets the content of spec from a file or stdin. Inside a run,
// the daemon reads the file from the working folder of the run.
func putContent(spec *request.ArtifactPutSpec, from string) error {
	if from != "" && from != "-" && daemonReadsPaths() {
		abs, err := filepath.Abs(from)
		if err != nil {
			return err
		}
		spec.FromPath = abs
		return nil
	}
	if from == "-" {
		from = ""
	}
	raw, err := readBytesOrStdin(from)
	if err != nil {
		return err
	}
	spec.ContentBase64 = base64.StdEncoding.EncodeToString(raw)
	if from != "" {
		spec.FileName = filepath.Base(from)
	}
	return nil
}

// staleHint turns a stale reply into the line that tells what to do, and the
// reply of a refused app check into the output of the step that failed. Any
// other error stays as it is.
func staleHint(err error, ref string) error {
	if lines, ok := refusedCheck(err); ok {
		return errors.New(strings.Join(append(lines, "Fix it, run `trebi app check <dir>`, and save again."), "\n"))
	}
	latest, rev, ok := staleDetails(err)
	if !ok {
		return err
	}
	if rev > 0 {
		return fmt.Errorf("version %d changed to revision %d. Read it with `trebi artifact get %s`, then save with `--base %d --base-rev %d`",
			latest, rev, ref, latest, rev)
	}
	return fmt.Errorf("version %d is newer. Read it with `trebi artifact get %s`, then save with `--base %d`", latest, ref, latest)
}

// refusedCheck reads the report of a refused app check from a 422 invalid
// reply: details.checks. The lines name the step that failed and show its
// output. The caller adds what to do. ok is false for any other error.
func refusedCheck(err error) ([]string, bool) {
	msg := err.Error()
	i := strings.Index(msg, "{")
	if i < 0 {
		return nil, false
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Fields []artifacts.FieldError `json:"fields"`
				Checks *apps.CheckReport      `json:"checks"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(msg[i:]), &env) != nil || env.Error.Code != "invalid" || env.Error.Details.Checks == nil {
		return nil, false
	}
	failed, ok := env.Error.Details.Checks.Failed()
	if !ok {
		return nil, false
	}
	lines := []string{fmt.Sprintf("the app check refused this version: %s failed", failed.Step)}
	for _, f := range env.Error.Details.Fields {
		lines = append(lines, f.Message)
	}
	return lines, true
}

// staleDetails reads details.latest and details.rev from a 409 stale reply.
func staleDetails(err error) (latest, rev int, ok bool) {
	msg := err.Error()
	i := strings.Index(msg, "{")
	if i < 0 {
		return 0, 0, false
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Latest int `json:"latest"`
				Rev    int `json:"rev"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(msg[i:]), &env) != nil || env.Error.Code != "stale" {
		return 0, 0, false
	}
	return env.Error.Details.Latest, env.Error.Details.Rev, true
}

func runArtifactVersions(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "versions <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []artifacts.Version `json:"items"`
	}
	if err := client.GetJSON(a.VersionsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	printArtifactVersions(c, body.Items)
	return nil
}

func runArtifactPin(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "pin <artifact>@<n>")
	if err != nil {
		return err
	}
	if _, err := strconv.Atoi(n); err != nil {
		return errors.New("usage: trebi artifact pin <artifact>@<n>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.Pin(n, !c.Bool("off")), nil); err != nil {
		return err
	}
	verb := "pinned"
	if c.Bool("off") {
		verb = "unpinned"
	}
	fmt.Fprintf(outWriter(c), "%s %s@%s\n", verb, a.Ref, n)
	return nil
}

func runArtifactSend(_ context.Context, c *cli.Command) error {
	a, n, err := artifactArg(c, "send <artifact>[@n]")
	if err != nil {
		return err
	}
	mode := "send"
	if c.Bool("draft") {
		mode = "draft"
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res map[string]any
	if err := client.DoHTTP(a.Send(n, mode), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	if mode == "draft" {
		fmt.Fprintf(outWriter(c), "saved to the drafts of %s\n", mapStr(res, "connection"))
		return nil
	}
	fmt.Fprintf(outWriter(c), "sent %s\n", cmp.Or(mapStr(res, "message_id"), mapStr(res, "email_id")))
	return nil
}

func runArtifactDeliveries(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "deliveries <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.GetJSON(a.DeliveriesPath(), &body); err != nil {
		return err
	}
	return encodeJSON(c, body)
}

func runArtifactAsk(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: trebi artifact ask <artifact>[@n] <text>")
	}
	if os.Getenv("TREBI_RUN_TOKEN") != "" {
		return errors.New("a run cannot ask about an artifact; save a new version instead")
	}
	a, n, err := artifactArg(c, "ask <artifact>[@n] <text>")
	if err != nil {
		return err
	}
	v, _ := strconv.Atoi(n) // latest gives 0, the default
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res map[string]any
	if err := client.DoHTTP(a.Ask(c.Args().Get(1), c.String("selection"), v), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	fmt.Fprintf(outWriter(c), "asked in conversation %s\n", mapStr(res, "conversation_id"))
	return nil
}

func runArtifactChat(_ context.Context, c *cli.Command) error {
	if os.Getenv("TREBI_RUN_TOKEN") != "" {
		return errors.New("a run cannot open the chat of an artifact")
	}
	a, n, err := artifactArg(c, "chat <artifact>[@n]")
	if err != nil {
		return err
	}
	v, _ := strconv.Atoi(n) // latest gives 0, the default
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var res artifacts.ChatResult
	if err := client.DoHTTP(a.Chat(v), &res); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, res)
	}
	state := "existing"
	if res.Created {
		state = "new"
	}
	fmt.Fprintf(outWriter(c), "%s (%s)\n", res.ConversationID, state)
	return nil
}

func runArtifactRemove(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "rm <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.Delete(c.Bool("yes")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted %s\n", a.Ref)
	return nil
}

func runArtifactRefresh(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "refresh <artifact>")
	if err != nil {
		return err
	}
	inputs := map[string]string{}
	for _, kv := range c.StringSlice("input") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("--input %q: use name=value", kv)
		}
		inputs[k] = v
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var data struct {
		Items []artifacts.DatasetVersion `json:"items"`
	}
	if err := client.DoHTTP(a.Refresh(c.String("dataset"), inputs), &data); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, data)
	}
	for _, dv := range data.Items {
		if dv.Error != "" {
			fmt.Fprintf(outWriter(c), "%s: failed, the data stays at version %d: %s\n", dv.Name, dv.Version, dv.Error)
			continue
		}
		fmt.Fprintf(outWriter(c), "%s: version %d, %d rows (%d ms)\n", dv.Name, dv.Version, dv.Rows, dv.TookMS)
		for _, w := range dv.Warnings {
			fmt.Fprintf(outWriter(c), "  %s\n", w)
		}
	}
	return nil
}

func runArtifactAccess(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "access <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []artifacts.Grant `json:"items"`
	}
	if err := client.GetJSON(a.AccessPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Connection", "Operation", "Use", "State", "Mode", "Gate"})
	for _, g := range body.Items {
		use, mode := "read", "-"
		if g.Write {
			use, mode = "change", g.Mode
		}
		tbl.AppendRow(table.Row{g.ConnectionLabel, g.OperationLabel, use, g.State, mode, cmp.Or(string(g.Gate), "-")})
	}
	renderTable(tbl)
	return nil
}

func runArtifactRecords(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "records <artifact> [--collection <name>]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items     []artifacts.Record `json:"items"`
		NextAfter string             `json:"next_after"`
	}
	if err := client.GetJSON(a.RecordsPath(c.String("collection"), c.String("viewer"), c.String("after"), c.Int("limit")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Collection", "Viewer", "Key", "Revision", "Updated", "Document"})
	for _, r := range body.Items {
		tbl.AppendRow(table.Row{r.Collection, cmp.Or(r.Viewer, "-"), r.Key, r.Revision, r.UpdatedAt.Local().Format("2006-01-02 15:04"), truncateDisplay(string(r.Doc), 60)})
	}
	renderTable(tbl)
	if body.NextAfter != "" {
		fmt.Fprintf(outWriter(c), "more: --after %s\n", body.NextAfter)
	}
	return nil
}

func runArtifactAccessDecide(decision string) cli.ActionFunc {
	return func(_ context.Context, c *cli.Command) error {
		a, _, err := artifactArg(c, "access "+decision+" <artifact> [--op connection.operation]")
		if err != nil {
			return err
		}
		client, err := clientFor(c)
		if err != nil {
			return err
		}
		if err := client.DoHTTP(a.AccessDecide(decision, c.StringSlice("op")), nil); err != nil {
			return err
		}
		verb := "allowed"
		if decision == "deny" {
			verb = "denied"
		}
		fmt.Fprintf(outWriter(c), "%s the operations of %s\n", verb, a.Ref)
		return nil
	}
}

func runArtifactAccessSet(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "access set <artifact> <connection.operation> --mode allow|ask [--state allowed|denied]")
	op := c.Args().Get(1)
	if err != nil || op == "" || (c.String("mode") == "" && c.String("state") == "") {
		return errors.New("usage: trebi artifact access set <artifact> <connection.operation> --mode allow|ask [--state allowed|denied]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.AccessSet(op, c.String("state"), c.String("mode")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "changed %s of %s\n", op, a.Ref)
	return nil
}

func runArtifactSchedule(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "schedule <artifact> --every <d> | --cron <line> | --off")
	if err != nil {
		return err
	}
	s := request.ArtifactSchedule{Timezone: c.String("timezone"), EmailTo: c.StringSlice("email"), Subject: c.String("subject")}
	switch {
	case c.Bool("off"):
	case c.String("every") != "" && c.String("cron") == "":
		s.Schedule = "@every " + c.String("every")
	case c.String("cron") != "" && c.String("every") == "":
		s.Schedule = c.String("cron")
	default:
		return errors.New("usage: trebi artifact schedule <artifact> --every <d> | --cron <line> | --off")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var art artifacts.Artifact
	if err := client.DoHTTP(a.Schedule(s), &art); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, art)
	}
	if art.Schedule == "" {
		fmt.Fprintf(outWriter(c), "removed the schedule of %s\n", a.Ref)
		return nil
	}
	fmt.Fprintf(outWriter(c), "%s sends on %s\n", a.Ref, art.Schedule)
	return nil
}

func runArtifactData(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "data <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []artifacts.Dataset `json:"items"`
	}
	if err := client.GetJSON(a.DatasetsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Dataset", "Version", "Rows", "Bytes", "Files", "As of", "Source", "Refresh", "Write", "Error"})
	for _, d := range body.Items {
		asOf := "-"
		if d.AsOf != nil {
			asOf = d.AsOf.Local().Format("2006-01-02 15:04")
		}
		tbl.AppendRow(table.Row{d.Name, d.Version, d.Rows, d.Bytes, d.Files, asOf, cmp.Or(d.Source, "-"), cmp.Or(d.Refresh, "-"),
			d.Writable, truncateDisplay(d.Error, 60)})
	}
	renderTable(tbl)
	return nil
}

func datasetArg(c *cli.Command, usage string) (request.ArtifactRef, string, error) {
	if c.Args().Len() < 2 {
		return request.ArtifactRef{}, "", fmt.Errorf("usage: trebi artifact data %s", usage)
	}
	name, _ := request.SplitArtifactRef(c.Args().First())
	return request.ArtifactRef{Ref: name, Workspace: workspaceArg(c)}, c.Args().Get(1), nil
}

func runArtifactDataShow(_ context.Context, c *cli.Command) error {
	a, name, err := datasetArg(c, "show <artifact> <dataset>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var idx artifacts.DatasetIndex
	if err := client.GetJSON(a.DatasetPath(name, c.Int("version")), &idx); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, idx)
	}
	out := outWriter(c)
	fmt.Fprintf(out, "version %d, %d rows, as of %s\n", idx.Version, idx.Rows, idx.AsOf.Local().Format("2006-01-02 15:04"))
	cols := make([]string, len(idx.Schema))
	for i, col := range idx.Schema {
		cols[i] = col.Name + " (" + string(col.Type) + ")"
	}
	fmt.Fprintf(out, "columns: %s\n", strings.Join(cols, ", "))
	files := newTable(out, []string{"File", "Rows", "Bytes"})
	for _, f := range idx.Files {
		files.AppendRow(table.Row{f.Path, f.Rows, f.Bytes})
	}
	renderTable(files)
	return nil
}

func runArtifactDataRows(_ context.Context, c *cli.Command) error {
	a, name, err := datasetArg(c, "rows <artifact> <dataset>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	o := request.DatasetRowsOpts{Version: c.Int("version"), Offset: c.Int("offset"), Limit: c.Int("limit")}
	if cols := c.String("columns"); cols != "" {
		o.Columns = strings.Split(cols, ",")
	}
	var page artifacts.RowsPage
	if err := client.GetJSON(a.DatasetRowsPath(name, o), &page); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, page)
	}
	heads := make([]string, len(page.Schema))
	for i, col := range page.Schema {
		heads[i] = col.Name
	}
	tbl := newTable(outWriter(c), heads)
	for _, r := range page.Rows {
		row := make(table.Row, len(r))
		for i, v := range r {
			row[i] = truncateDisplay(fmt.Sprint(cmp.Or(v, "")), 40)
		}
		tbl.AppendRow(row)
	}
	renderTable(tbl)
	fmt.Fprintf(outWriter(c), "%d of %d rows, version %d\n", len(page.Rows), page.Total, page.Version)
	return nil
}

func runArtifactDataHistory(_ context.Context, c *cli.Command) error {
	a, name, err := datasetArg(c, "history <artifact> <dataset>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []artifacts.DatasetVersion `json:"items"`
	}
	if err := client.GetJSON(a.DatasetVersionsPath(name, c.Int("limit")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Version", "Reason", "Actor", "Rows", "Bytes", "Took (ms)", "When", "Warnings"})
	for _, v := range body.Items {
		tbl.AppendRow(table.Row{v.Version, v.Reason, cmp.Or(v.Actor, "-"), v.Rows, v.Bytes, v.TookMS,
			v.CreatedAt.Local().Format("2006-01-02 15:04"), len(v.Warnings)})
	}
	renderTable(tbl)
	return nil
}

func runArtifactDataAppend(_ context.Context, c *cli.Command) error {
	a, name, err := datasetArg(c, "append <artifact> <dataset> [--file <csv>]")
	if err != nil {
		return err
	}
	text, err := readFileOrStdin(c.String("file"))
	if err != nil {
		return err
	}
	recs, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil {
		return fmt.Errorf("read CSV: %w", err)
	}
	if len(recs) < 2 {
		return errors.New("the CSV needs a header line and at least one row")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var dv artifacts.DatasetVersion
	if err := client.DoHTTP(a.DatasetAppend(name, recs[0], recs[1:]), &dv); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, dv)
	}
	fmt.Fprintf(outWriter(c), "%s: version %d, %d rows\n", name, dv.Version, dv.Rows)
	return nil
}
