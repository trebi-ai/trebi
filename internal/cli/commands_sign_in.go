package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/signin"
)

// personCommand is the `trebi person` group: the sign-in of a person in a browser.
func personCommand() *cli.Command {
	jsonFlag := func() cli.Flag { return &cli.BoolFlag{Name: "json", Usage: "emit JSON"} }
	yes := func() cli.Flag {
		return &cli.BoolFlag{Name: "yes", Aliases: []string{"y"}, Usage: "confirm the removal"}
	}
	return &cli.Command{
		Name:  "person",
		Usage: "set the password of a person for the apps in a browser, and sign out browsers",
		Commands: []*cli.Command{
			{
				Name:      "sign-in",
				ArgsUsage: "<name>",
				Usage:     "show whether a person has a password, and the signed-in browsers; a run cannot",
				Flags:     []cli.Flag{jsonFlag()},
				Action:    runPersonSignIn,
			},
			{
				Name:      "password",
				ArgsUsage: "<name>",
				Usage:     "set or remove the password of a person; each browser of the person is then signed out; the assistant cannot set one",
				Flags:     append(passwordFlags(), yes(), jsonFlag()),
				Action:    runPersonPassword,
			},
			{
				Name:      "sign-out",
				ArgsUsage: "<name> [<browser id>]",
				Usage:     "sign out one browser of a person, or all of them",
				Flags:     []cli.Flag{yes(), jsonFlag()},
				Action:    runPersonSignOut,
			},
		},
	}
}

// passwordFlags are the flags of a command that sets or removes a password. A password is never an argument.
func passwordFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{Name: "new", Usage: "Trebi makes a password and shows it one time"},
		&cli.BoolFlag{Name: "stdin", Usage: "read the password from stdin"},
		&cli.BoolFlag{Name: "remove", Usage: "remove the password"},
	}
}

// passwordChange reads the change that passwordFlags ask for. An empty password with no removal asks Trebi to make one.
func passwordChange(c *cli.Command) (password string, remove bool, err error) {
	n := 0
	for _, flag := range []string{"new", "stdin", "remove"} {
		if c.Bool(flag) {
			n++
		}
	}
	if n != 1 {
		return "", false, errors.New("use one of --new, --stdin, and --remove")
	}
	if c.Bool("stdin") {
		if password, err = readSharePassword(c); err == nil && password == "" {
			err = errors.New("stdin gave no password")
		}
	}
	return password, c.Bool("remove"), err
}

func runPersonSignIn(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return errors.New("usage: trebi person sign-in <name>")
	}
	return personDo(c, request.BuildPersonSignIn(c.Args().First()), func(s signin.State, _ string) {
		w := outWriter(c)
		if !s.Password.Set {
			fmt.Fprintf(w, "%s has no password.\n", s.Person)
		} else {
			fmt.Fprintf(w, "%s has a password, set by %s at %s.\n", s.Person, s.Password.ChangedBy, s.Password.ChangedAt)
		}
		if len(s.Browsers) == 0 {
			fmt.Fprintln(w, "No browser is signed in.")
			return
		}
		tbl := newTable(w, []string{"ID", "Browser", "Kept", "Last seen"})
		for _, b := range s.Browsers {
			tbl.AppendRow(table.Row{b.ID, b.Browser, b.Kept, b.LastSeenAt.Local().Format("2006-01-02 15:04")})
		}
		renderTable(tbl)
	})
}

func runPersonPassword(_ context.Context, c *cli.Command) error {
	if c.Args().Len() != 1 {
		return errors.New("usage: trebi person password <name> --new|--stdin|--remove")
	}
	name := c.Args().First()
	password, remove, err := passwordChange(c)
	if err != nil {
		return err
	}
	req := request.BuildPersonPasswordSet(name, password)
	if remove {
		req = request.BuildPersonPasswordRemove(name, c.Bool("yes"))
	}
	return personDo(c, req, func(_ signin.State, generated string) {
		switch {
		case remove:
			fmt.Fprintf(outWriter(c), "removed the password of %s\n", name)
		case generated != "":
			fmt.Fprintf(outWriter(c), "password of %s: %s\nTrebi shows it this one time.\n", name, generated)
		default:
			fmt.Fprintf(outWriter(c), "set the password of %s\n", name)
		}
	})
}

func runPersonSignOut(_ context.Context, c *cli.Command) error {
	if n := c.Args().Len(); n < 1 || n > 2 {
		return errors.New("usage: trebi person sign-out <name> [<browser id>]")
	}
	name, id := c.Args().Get(0), c.Args().Get(1)
	return personDo(c, request.BuildPersonSignOut(name, id, c.Bool("yes")), func(s signin.State, _ string) {
		fmt.Fprintf(outWriter(c), "signed out; %d browsers of %s stay signed in\n", len(s.Browsers), name)
	})
}

// personDo sends a request of the sign-in of a person, and prints the answer with show, or as JSON.
func personDo(c *cli.Command, req request.HTTPRequest, show func(s signin.State, generated string)) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := client.DoHTTP(req, &raw); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, raw)
	}
	var out struct {
		signin.State
		Generated string `json:"generated"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	show(out.State, out.Generated)
	return nil
}
