package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
)

const shareUsage = "share <artifact> --public|--password-stdin|--generate|--saved-password <name> [--version N] [--data copy|live] [--actions a,b] [--expires 7d|30d|never]"

// artifactShareCommand is `trebi artifact share`. ws and jsonFlag make the
// flags that every artifact command has.
func artifactShareCommand(ws, jsonFlag func() cli.Flag) *cli.Command {
	yes := func() cli.Flag {
		return &cli.BoolFlag{Name: "yes", Aliases: []string{"y", "confirm"}, Usage: "the user agreed; an assistant or an agent needs it"}
	}
	return &cli.Command{
		Name:      "share",
		ArgsUsage: "<artifact>",
		Usage:     "share an artifact on a link, or change its share",
		Flags: []cli.Flag{
			ws(),
			&cli.BoolFlag{Name: "public", Usage: "anyone with the link can read it; the link takes no actions"},
			&cli.BoolFlag{Name: "password-stdin", Usage: "read a one-time password from stdin; Trebi keeps no copy"},
			&cli.BoolFlag{Name: "generate", Usage: "generate a one-time password and print it once"},
			&cli.StringFlag{Name: "saved-password", Usage: "use this saved password (see share password list)"},
			&cli.BoolFlag{Name: "newest", Usage: "show the newest version, and follow new versions"},
			&cli.IntFlag{Name: "version", Usage: "show only this version"},
			&cli.StringFlag{Name: "data", Usage: "copy (a copy of the data) | live (read this machine while it is online)"},
			&cli.StringFlag{Name: "actions", Usage: "the changes that a viewer can make, separated by commas: data:<dataset>, db:<collection>, <connection>.<operation>"},
			&cli.StringFlag{Name: "expires", Usage: "7d, 30d, or never; also a time such as 2027-01-05T12:00:00Z"},
			yes(), jsonFlag(),
		},
		Action: runArtifactShare,
		Commands: []*cli.Command{
			{
				Name:      "show",
				ArgsUsage: "<artifact>",
				Usage:     "show the share of an artifact",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactShareShow,
			},
			{
				Name:      "sync",
				ArgsUsage: "<artifact>",
				Usage:     "send the newest files and data to the cloud now",
				Flags:     []cli.Flag{ws(), jsonFlag()},
				Action:    runArtifactShareSync,
			},
			{
				Name:      "stop",
				ArgsUsage: "<artifact>",
				Usage:     "end the share; the link stops working",
				Flags:     []cli.Flag{ws(), yes()},
				Action:    runArtifactShareStop,
			},
			{
				Name:      "message",
				ArgsUsage: "<artifact>",
				Usage:     "print a message with the title, the link, and the password of a share",
				Flags:     []cli.Flag{ws(), &cli.BoolFlag{Name: "password-stdin", Usage: "read the one-time password of the share from stdin"}},
				Action:    runArtifactShareMessage,
			},
			sharePasswordCommand(yes, jsonFlag),
		},
	}
}

// sharePasswordCommand is `trebi artifact share password`: the saved passwords of this machine.
func sharePasswordCommand(yes, jsonFlag func() cli.Flag) *cli.Command {
	value := func() []cli.Flag {
		return []cli.Flag{
			&cli.BoolFlag{Name: "password-stdin", Usage: "read the password from stdin"},
			&cli.BoolFlag{Name: "generate", Usage: "generate a password and print it once"},
		}
	}
	return &cli.Command{
		Name:  "password",
		Usage: "keep the saved passwords that many shares can use",
		Commands: []*cli.Command{
			{Name: "list", Usage: "list the saved passwords", Flags: []cli.Flag{jsonFlag()}, Action: runSharePasswordList},
			{
				Name: "add", ArgsUsage: "<name>", Usage: "save a password; with no flag, Trebi generates one and does not show it",
				Flags: append(value(), jsonFlag()), Action: runSharePasswordAdd,
			},
			{
				Name: "change", ArgsUsage: "<name>", Usage: "set a new password; the viewers of its shares must type the new password",
				Flags: append(value(), yes(), jsonFlag()), Action: runSharePasswordChange,
			},
			{Name: "rename", ArgsUsage: "<name> <new name>", Usage: "rename a saved password", Flags: []cli.Flag{jsonFlag()}, Action: runSharePasswordRename},
			{Name: "delete", ArgsUsage: "<name>", Usage: "delete a saved password that no share uses", Flags: []cli.Flag{yes()}, Action: runSharePasswordDelete},
			{Name: "reveal", ArgsUsage: "<name>", Usage: "print the value of a saved password", Flags: []cli.Flag{jsonFlag()}, Action: runSharePasswordReveal},
			{Name: "generate", Usage: "print a new password; Trebi does not save it", Flags: []cli.Flag{jsonFlag()}, Action: runSharePasswordGenerate},
		},
	}
}

func runArtifactShare(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, shareUsage)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	spec, shown, err := shareSpec(c, client)
	if err != nil {
		return err
	}
	var sh artifacts.Share
	switch err := client.GetJSON(a.SharePath(), &sh); {
	case isNotFound(err):
		if spec.Access == nil {
			return errors.New("usage: trebi artifact " + shareUsage + "; a new share needs --public, --password-stdin, --generate, or --saved-password")
		}
		if err := client.DoHTTP(a.SharePut(spec, c.Bool("yes")), &sh); err != nil {
			return shareErr(a, err)
		}
	case err != nil:
		return err
	default:
		sh = artifacts.Share{} // the answer leaves out empty fields
		if err := client.DoHTTP(a.SharePatch(spec, 0, c.Bool("yes")), &sh); err != nil {
			return shareErr(a, err)
		}
	}
	if err := printShare(c, sh); err != nil {
		return err
	}
	if shown != "" && !c.Bool("json") {
		fmt.Fprintf(outWriter(c), "password: %s\nlink with password: %s\n", shown, linkWithPassword(sh.URL, shown))
	}
	return nil
}

// shareErr reads a 409 review_required reply. When nothing checks the app now, it names the command that starts the review.
func shareErr(a request.ArtifactRef, err error) error {
	var status *StatusError
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				State string `json:"state"`
			} `json:"details"`
		} `json:"error"`
	}
	if !errors.As(err, &status) || json.Unmarshal(status.Body, &env) != nil || env.Error.Code != "review_required" {
		return err
	}
	msg := env.Error.Message
	if s := env.Error.Details.State; s == artifacts.ReviewNone || s == artifacts.ReviewFailed {
		msg += "\nStart it: trebi app review " + a.Ref + " --full --wait"
		if a.Workspace != "" {
			msg += " -w " + a.Workspace
		}
	}
	return errors.New(msg)
}

// shareSpec reads the flags of share. A flag that the user does not set stays
// out, so a change keeps the access. The second result is a generated
// password to print once.
func shareSpec(c *cli.Command, client *APIClient) (request.ArtifactShare, string, error) {
	var spec request.ArtifactShare
	if c.Bool("newest") && c.IsSet("version") {
		return spec, "", errors.New("use --newest or --version, not both")
	}
	shown, err := shareAccessSpec(c, client, &spec)
	if err != nil {
		return spec, "", err
	}
	switch {
	case c.Bool("newest"):
		follow := string(artifacts.FollowNewest)
		spec.Follow = &follow
	case c.IsSet("version"):
		follow, n := string(artifacts.FollowVersion), c.Int("version")
		spec.Follow, spec.Version = &follow, &n
	}
	if c.IsSet("data") {
		data := c.String("data")
		spec.Data = &data
	}
	if c.IsSet("actions") {
		list := []string{}
		for _, name := range strings.Split(c.String("actions"), ",") {
			if name = strings.TrimSpace(name); name != "" {
				list = append(list, name)
			}
		}
		spec.Actions = &list
	}
	if c.IsSet("expires") {
		at, err := parseShareExpiry(c.String("expires"), time.Now())
		if err != nil {
			return spec, "", err
		}
		spec.ExpiresAt = &at
	}
	return spec, shown, nil
}

// shareAccessSpec reads the access flags into spec. It returns a generated
// password to print once.
func shareAccessSpec(c *cli.Command, client *APIClient, spec *request.ArtifactShare) (string, error) {
	n := 0
	for _, f := range []string{"public", "password-stdin", "generate", "saved-password"} {
		if c.IsSet(f) {
			n++
		}
	}
	if n > 1 {
		return "", errors.New("use one of --public, --password-stdin, --generate, and --saved-password")
	}
	var shown string
	access := func(v artifacts.ShareAccess) { s := string(v); spec.Access = &s }
	switch {
	case c.Bool("public"):
		access(artifacts.AccessPublic)
		if !c.IsSet("actions") {
			none := []string{}
			spec.Actions = &none
		}
	case c.Bool("password-stdin"):
		pw, err := readSharePassword(c)
		if err != nil {
			return "", err
		}
		access(artifacts.AccessPassword)
		spec.Password = &pw
	case c.Bool("generate"):
		pw, err := generateSharePassword(client)
		if err != nil {
			return "", err
		}
		access(artifacts.AccessPassword)
		spec.Password, shown = &pw, pw
	case c.IsSet("saved-password"):
		ref := c.String("saved-password")
		access(artifacts.AccessSaved)
		spec.SavedPassword = &ref
	}
	return shown, nil
}

// readSharePassword reads one password from stdin, with no line end.
func readSharePassword(c *cli.Command) (string, error) {
	var in io.Reader = os.Stdin
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	raw, err := io.ReadAll(in)
	return strings.TrimRight(string(raw), "\r\n"), err
}

func generateSharePassword(client *APIClient) (string, error) {
	var out struct {
		Password string `json:"password"`
	}
	if err := client.GetJSON(request.SharePasswordGeneratePath(), &out); err != nil {
		return "", err
	}
	return out.Password, nil
}

// linkWithPassword puts the password in the fragment of the link. The share
// page fills the password field from it, and the fragment never reaches a server.
func linkWithPassword(link, password string) string {
	return link + "#pw=" + strings.ReplaceAll(url.QueryEscape(password), "+", "%20")
}

// shareMessage is the text that a person sends to a viewer: the title, the
// link, and the password. A public share has no password line.
func shareMessage(title, link, password string) string {
	msg := title + "\n" + link + "\n"
	if password != "" {
		msg += "Password: " + password + "\n"
	}
	return msg
}

// parseShareExpiry turns 7d, 30d, a Go duration, or an RFC 3339 time into
// an RFC 3339 time. never gives "", which means that the link has no end.
func parseShareExpiry(v string, now time.Time) (string, error) {
	v = strings.TrimSpace(v)
	if v == "never" {
		return "", nil
	}
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return now.UTC().AddDate(0, 0, n).Format(time.RFC3339), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.UTC().Add(d).Format(time.RFC3339), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	return "", fmt.Errorf("--expires %q: use 7d, 30d, never, or a time such as 2027-01-05T12:00:00Z", v)
}

func runArtifactShareShow(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "share show <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var sh artifacts.Share
	if err := client.GetJSON(a.SharePath(), &sh); err != nil {
		return err
	}
	return printShare(c, sh)
}

func runArtifactShareSync(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "share sync <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var sh artifacts.Share
	if err := client.DoHTTP(a.ShareSync(), &sh); err != nil {
		return err
	}
	return printShare(c, sh)
}

func runArtifactShareStop(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "share stop <artifact>")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(a.ShareStop(c.Bool("yes")), nil); err != nil {
		return err
	}
	var sh artifacts.Share
	if err := client.GetJSON(a.SharePath(), &sh); isNotFound(err) {
		fmt.Fprintf(outWriter(c), "stopped sharing %s\n", a.Ref)
		return nil
	} else if err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "the link of %s is off. The cloud did not answer, so Trebi tries again\n", a.Ref)
	return nil
}

func runArtifactShareMessage(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, "share message <artifact> [--password-stdin]")
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var sh artifacts.Share
	if err := client.GetJSON(a.SharePath(), &sh); err != nil {
		return err
	}
	if sh.URL == "" {
		return fmt.Errorf("the share of %s is ending; it has no link", a.Ref)
	}
	var art artifacts.Artifact
	if err := client.GetJSON(a.GetPath(), &art); err != nil {
		return err
	}
	var password string
	switch sh.Access {
	case artifacts.AccessPublic:
	case artifacts.AccessSaved:
		if password, err = revealSharePassword(client, sh.PasswordID); err != nil {
			return err
		}
	default:
		if !c.Bool("password-stdin") {
			return errors.New("trebi keeps no one-time password. Give it with --password-stdin")
		}
		if password, err = readSharePassword(c); err != nil {
			return err
		}
	}
	_, err = io.WriteString(outWriter(c), shareMessage(cmpStr(art.Title, art.Name), sh.URL, password))
	return err
}

func revealSharePassword(client *APIClient, ref string) (string, error) {
	var out struct {
		Password string `json:"password"`
	}
	if err := client.DoHTTP(request.SharePasswordReveal(ref), &out); err != nil {
		return "", err
	}
	return out.Password, nil
}

func cmpStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func runSharePasswordList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []artifacts.SharePassword `json:"items"`
	}
	if err := client.GetJSON(request.SharePasswordsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"Name", "Used by", "Changed"})
	for _, pw := range body.Items {
		tbl.AppendRow(table.Row{pw.Name, fmt.Sprintf("%d shares", pw.UsedBy), pw.ChangedAt.Local().Format("2006-01-02 15:04")})
	}
	renderTable(tbl)
	return nil
}

// sharePasswordValue reads the value flags of add and change. A nil value
// means that the user gave no flag. shown is a generated value to print once.
func sharePasswordValue(c *cli.Command, client *APIClient) (value *string, shown string, err error) {
	switch {
	case c.Bool("password-stdin") && c.Bool("generate"):
		return nil, "", errors.New("use --password-stdin or --generate, not both")
	case c.Bool("password-stdin"):
		pw, err := readSharePassword(c)
		return &pw, "", err
	case c.Bool("generate"):
		pw, err := generateSharePassword(client)
		return &pw, pw, err
	}
	return nil, "", nil
}

func printSharePassword(c *cli.Command, pw artifacts.SharePassword, what, shown string) error {
	if c.Bool("json") {
		return encodeJSON(c, pw)
	}
	w := outWriter(c)
	fmt.Fprintf(w, "%s saved password %s (used by %d shares)\n", what, pw.Name, pw.UsedBy)
	if shown != "" {
		fmt.Fprintf(w, "password: %s\n", shown)
	}
	return nil
}

func runSharePasswordAdd(_ context.Context, c *cli.Command) error {
	name := c.Args().First()
	if name == "" {
		return errors.New("usage: trebi artifact share password add <name> [--password-stdin|--generate]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	value, shown, err := sharePasswordValue(c, client)
	if err != nil {
		return err
	}
	var pw artifacts.SharePassword
	if err := client.DoHTTP(request.SharePasswordAdd(name, value), &pw); err != nil {
		return err
	}
	return printSharePassword(c, pw, "added", shown)
}

func runSharePasswordChange(_ context.Context, c *cli.Command) error {
	name := c.Args().First()
	if name == "" || !c.Bool("password-stdin") && !c.Bool("generate") {
		return errors.New("usage: trebi artifact share password change <name> --password-stdin|--generate [--yes]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	value, shown, err := sharePasswordValue(c, client)
	if err != nil {
		return err
	}
	var pw artifacts.SharePassword
	if err := client.DoHTTP(request.SharePasswordPatch(name, nil, value, 0, c.Bool("yes")), &pw); err != nil {
		return err
	}
	return printSharePassword(c, pw, "changed", shown)
}

func runSharePasswordRename(_ context.Context, c *cli.Command) error {
	name, next := c.Args().Get(0), c.Args().Get(1)
	if name == "" || next == "" {
		return errors.New("usage: trebi artifact share password rename <name> <new name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var pw artifacts.SharePassword
	if err := client.DoHTTP(request.SharePasswordPatch(name, &next, nil, 0, false), &pw); err != nil {
		return err
	}
	return printSharePassword(c, pw, "renamed", "")
}

func runSharePasswordDelete(_ context.Context, c *cli.Command) error {
	name := c.Args().First()
	if name == "" {
		return errors.New("usage: trebi artifact share password delete <name> [--yes]")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.SharePasswordDelete(name, c.Bool("yes")), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "deleted saved password %s\n", name)
	return nil
}

func runSharePasswordReveal(_ context.Context, c *cli.Command) error {
	name := c.Args().First()
	if name == "" {
		return errors.New("usage: trebi artifact share password reveal <name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	pw, err := revealSharePassword(client, name)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, map[string]string{"password": pw})
	}
	fmt.Fprintln(outWriter(c), pw)
	return nil
}

func runSharePasswordGenerate(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	pw, err := generateSharePassword(client)
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, map[string]string{"password": pw})
	}
	fmt.Fprintln(outWriter(c), pw)
	return nil
}

// shareAccessText says who can open a share.
func shareAccessText(sh artifacts.Share) string {
	switch sh.Access {
	case artifacts.AccessPublic:
		return "anyone with the link"
	case artifacts.AccessSaved:
		return "saved password " + cmpStr(sh.PasswordName, sh.PasswordID)
	}
	return "password"
}

func printShare(c *cli.Command, sh artifacts.Share) error {
	if c.Bool("json") {
		return encodeJSON(c, sh)
	}
	w := outWriter(c)
	if sh.URL != "" {
		fmt.Fprintf(w, "link:     %s\n", sh.URL)
	}
	fmt.Fprintf(w, "access:   %s\n", shareAccessText(sh))
	shows := "the newest version"
	if sh.Follow == artifacts.FollowVersion {
		shows = "version " + strconv.Itoa(sh.Version)
	}
	ends := "never"
	if sh.ExpiresAt != nil {
		ends = sh.ExpiresAt.Local().Format("2006-01-02 15:04")
	}
	actions := "none"
	if len(sh.Actions) > 0 {
		actions = strings.Join(sh.Actions, ", ")
	}
	fmt.Fprintf(w, "state:    %s\nshows:    %s (sent: version %d)\ndata:     %s\nactions:  %s\nends:     %s\n",
		sh.State, shows, sh.UploadedVersion, sh.Data, actions, ends)
	if sh.HeldVersion != 0 {
		fmt.Fprintf(w, "Version %d waits for its security review.\n", sh.HeldVersion)
	}
	if sh.Error != "" {
		fmt.Fprintf(w, "error:    %s\n", sh.Error)
	}
	return nil
}
