package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
)

const shareUsage = "share <artifact> --password-stdin [--version N] [--data copy|live] [--actions a,b] [--expires 7d|30d|never]"

// artifactShareCommand is `trebi artifact share`. ws and jsonFlag make the
// flags that every artifact command has.
func artifactShareCommand(ws, jsonFlag func() cli.Flag) *cli.Command {
	yes := func() cli.Flag {
		return &cli.BoolFlag{Name: "yes", Aliases: []string{"y", "confirm"}, Usage: "the user agreed; an assistant or an agent needs it"}
	}
	return &cli.Command{
		Name:      "share",
		ArgsUsage: "<artifact>",
		Usage:     "share an artifact on a link with a password, or change its share",
		Flags: []cli.Flag{
			ws(),
			&cli.BoolFlag{Name: "password-stdin", Usage: "read the password from stdin; a new share needs it"},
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
		},
	}
}

func runArtifactShare(_ context.Context, c *cli.Command) error {
	a, _, err := artifactArg(c, shareUsage)
	if err != nil {
		return err
	}
	spec, err := shareSpec(c)
	if err != nil {
		return err
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var sh artifacts.Share
	switch err := client.GetJSON(a.SharePath(), &sh); {
	case isNotFound(err):
		if spec.Password == nil {
			return errors.New("usage: trebi artifact " + shareUsage + "; a new share needs a password")
		}
		err = client.DoHTTP(a.SharePut(spec, c.Bool("yes")), &sh)
		if err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if err := client.DoHTTP(a.SharePatch(spec, 0, c.Bool("yes")), &sh); err != nil {
			return err
		}
	}
	return printShare(c, sh)
}

// shareSpec reads the flags of share. A flag that the user does not set stays out.
func shareSpec(c *cli.Command) (request.ArtifactShare, error) {
	var spec request.ArtifactShare
	if c.Bool("newest") && c.IsSet("version") {
		return spec, errors.New("use --newest or --version, not both")
	}
	if c.Bool("password-stdin") {
		raw, err := readShareStdin(c)
		if err != nil {
			return spec, err
		}
		pw := strings.TrimRight(raw, "\r\n")
		spec.Password = &pw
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
			return spec, err
		}
		spec.ExpiresAt = &at
	}
	return spec, nil
}

func readShareStdin(c *cli.Command) (string, error) {
	var in io.Reader = os.Stdin
	if c.Root().Reader != nil {
		in = c.Root().Reader
	}
	raw, err := io.ReadAll(in)
	return string(raw), err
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

func printShare(c *cli.Command, sh artifacts.Share) error {
	if c.Bool("json") {
		return encodeJSON(c, sh)
	}
	w := outWriter(c)
	if sh.URL != "" {
		fmt.Fprintf(w, "link:     %s\n", sh.URL)
	}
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
	if sh.Error != "" {
		fmt.Fprintf(w, "error:    %s\n", sh.Error)
	}
	return nil
}
