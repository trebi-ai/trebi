// Paired phones (plan 2026-10-09 B8): pair a phone with a QR code, then
// list, rename, set who uses it, change access, read its log, or remove it. A
// device on the same network asks to pair, and an admin approves or denies it.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/mdp/qrterminal/v3"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/urfave/cli/v3"
)

var errPaired = errors.New("paired")

func mobileCommand() *cli.Command {
	return &cli.Command{
		Name:  "mobile",
		Usage: "paired phones and tablets (the Trebi app)",
		Commands: []*cli.Command{
			{
				Name:  "pair",
				Usage: "show a pairing link and QR code for the Trebi app",
				Description: "A link for a phone or a tablet needs --person: the phone belongs to that person.\n" +
					"A link for another machine has no person: leave --person off.\n" +
					"This command cannot know the platform. The daemon checks the person when the client pairs.",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "name", Usage: "name for the phone"},
					&cli.StringFlag{Name: "person", Usage: "who uses the phone: the name of a person of a workspace"},
					&cli.StringFlag{Name: "ttl", Usage: "how long the link works, 1m to 720h (default 10m)"},
					&cli.IntFlag{Name: "uses", Usage: "how many phones can use the link, 1 to 10 (default 1)"},
					&cli.BoolFlag{Name: "no-wait", Usage: "return at once; do not wait for the phone"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON (implies --no-wait)"},
				},
				Action: runMobilePair,
			},
			{
				Name:   "pending",
				Usage:  "list the devices on the same network that ask to pair",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: runMobilePending,
			},
			{
				Name:      "approve",
				Usage:     "pair a waiting device, after you compare its three words",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "person", Usage: "who uses the device: the name of a person of a workspace"},
					&cli.StringFlag{Name: "scope", Usage: "full (default) or read"},
				},
				Action: runMobileApprove,
			},
			{
				Name:      "deny",
				Usage:     "refuse a waiting device",
				ArgsUsage: "<id>",
				Action:    runMobileDeny,
			},
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Usage:   "list the paired phones",
				Flags:   []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action:  runMobileList,
			},
			{
				Name:      "rename",
				Usage:     "rename a paired phone",
				ArgsUsage: "<id> <name>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					name := c.Args().Get(1)
					return runMobileUpdate(c, "usage: trebi mobile rename <id> <name>", &name, nil, nil)
				},
			},
			{
				Name:      "person",
				Usage:     "set who uses a paired phone",
				ArgsUsage: "<id> <name>",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					name := c.Args().Get(1)
					return runMobileUpdate(c, "usage: trebi mobile person <id> <name>", nil, nil, &name)
				},
			},
			{
				Name:      "scope",
				Usage:     "give a phone full control or view only access",
				ArgsUsage: "<id> full|read",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "json", Usage: "emit JSON"}},
				Action: func(_ context.Context, c *cli.Command) error {
					scope := c.Args().Get(1)
					return runMobileUpdate(c, "usage: trebi mobile scope <id> full|read", nil, &scope, nil)
				},
			},
			{
				Name:      "log",
				Usage:     "show the health log that the app of a phone sent",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 200, Usage: "the number of lines; 1000 at most"},
					&cli.BoolFlag{Name: "json", Usage: "emit JSON"},
				},
				Action: runMobileLog,
			},
			{
				Name:      "rm",
				Aliases:   []string{"remove"},
				Usage:     "remove a paired phone",
				ArgsUsage: "<id>",
				Flags:     []cli.Flag{forceFlag("required; the phone loses access and must pair again")},
				Action:    runMobileRemove,
			},
			{
				Name:      "cancel",
				Usage:     "close an open pairing link",
				ArgsUsage: "<pairing-id>",
				Action:    runMobileCancel,
			},
		},
	}
}

func runMobilePair(ctx context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var offer struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Link      string `json:"link"`
		ExpiresAt string `json:"expires_at"`
		Uses      int    `json:"uses"`
	}
	req := request.BuildMobilePair(request.MobilePair{Name: c.String("name"), Person: c.String("person"), TTL: c.String("ttl"), Uses: c.Int("uses")})
	if err := client.DoHTTP(req, &offer); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, offer)
	}
	w := outWriter(c)
	fmt.Fprintln(w, "Scan this code with the camera of the phone, or open the link on the phone.")
	qrterminal.GenerateWithConfig(offer.Link, qrterminal.Config{Level: qrterminal.L, Writer: w, HalfBlocks: true,
		BlackChar: qrterminal.BLACK_BLACK, WhiteBlackChar: qrterminal.WHITE_BLACK, WhiteChar: qrterminal.WHITE_WHITE, BlackWhiteChar: qrterminal.BLACK_WHITE, QuietZone: 1})
	fmt.Fprintf(w, "Link: %s\n", offer.Link)
	fmt.Fprintf(w, "The link works until %s. Do not share it.\n", offer.ExpiresAt)
	if c.Bool("no-wait") {
		return nil
	}
	fmt.Fprintln(w, "Waiting for the phone. Press Ctrl-C to stop.")
	err = client.StreamEvents(ctx, request.BuildStreamPath("mobile.paired", "latest"), func(ev store.StreamEvent) error {
		var a struct {
			Name    string `json:"name"`
			OfferID string `json:"offer_id"`
		}
		if json.Unmarshal(ev.Attrs, &a) != nil || a.OfferID != offer.ID {
			return nil
		}
		fmt.Fprintf(w, "Paired: %s\n", a.Name)
		return errPaired
	})
	if errors.Is(err, errPaired) {
		return nil
	}
	return err
}

func runMobileList(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []map[string]any `json:"items"`
	}
	if err := client.GetJSON(request.BuildMobileClientsPath(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"ID", "Name", "Person", "Platform", "Access", "Connected", "Last seen"})
	for _, m := range body.Items {
		connected := "no"
		if v, _ := m["connected"].(bool); v {
			connected = "yes"
		}
		tbl.AppendRow(table.Row{mapStr(m, "id"), mapStr(m, "name"), dash(mapStr(m, "person")), mapStr(m, "platform"), mapStr(m, "scope"), connected, dash(mapStr(m, "last_seen_at"))})
	}
	renderTable(tbl)
	return nil
}

func runMobileLog(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi mobile log <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []map[string]any `json:"items"`
	}
	if err := client.GetJSON(request.BuildMobileLogPath(id, c.Int("lines")), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	// No table: a text can have many lines, as the frames of an error.
	for _, e := range body.Items {
		fmt.Fprintf(outWriter(c), "%s  %-8s  %s\n", mapStr(e, "at"), mapStr(e, "kind"), mapStr(e, "text"))
	}
	return nil
}

func runMobilePending(_ context.Context, c *cli.Command) error {
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body struct {
		Items []map[string]any `json:"items"`
	}
	if err := client.DoHTTP(request.BuildMobilePending(), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	tbl := newTable(outWriter(c), []string{"ID", "Name", "Platform", "Words", "Ends"})
	for _, m := range body.Items {
		words, _ := m["words"].([]any)
		tbl.AppendRow(table.Row{mapStr(m, "id"), mapStr(m, "name"), mapStr(m, "platform"), strings.Trim(fmt.Sprint(words), "[]"), mapStr(m, "expires_at")})
	}
	renderTable(tbl)
	return nil
}

func runMobileApprove(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi mobile approve <id> --person <name>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	req := request.BuildMobileApprove(id, request.MobileApprove{Person: c.String("person"), Scope: c.String("scope")})
	if err := client.DoHTTP(req, &body); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Paired: %s, phone %s.\n", mapStr(body, "name"), mapStr(body, "id"))
	return nil
}

func runMobileDeny(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi mobile deny <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildMobileDeny(id), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Pairing %s refused.\n", id)
	return nil
}

// runMobileUpdate sends one change of a phone: its name, its scope, or the
// person who uses it.
func runMobileUpdate(c *cli.Command, usage string, name, scope, person *string) error {
	id := c.Args().Get(0)
	if id == "" || c.Args().Get(1) == "" {
		return errors.New(usage)
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := client.DoHTTP(request.BuildMobileUpdate(id, name, scope, person, false), &body); err != nil {
		return err
	}
	if c.Bool("json") {
		return encodeJSON(c, body)
	}
	who := ""
	if p := mapStr(body, "person"); p != "" {
		who = ", person " + p
	}
	fmt.Fprintf(outWriter(c), "Phone %s: %s%s, access %s.\n", id, mapStr(body, "name"), who, mapStr(body, "scope"))
	return nil
}

func runMobileRemove(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi mobile rm <id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	confirm, err := confirmed(c, "removes phone "+id+"; it loses access to this machine and must pair again")
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildMobileRemove(id, confirm), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Phone %s removed.\n", id)
	return nil
}

func runMobileCancel(_ context.Context, c *cli.Command) error {
	id := c.Args().Get(0)
	if id == "" {
		return errors.New("usage: trebi mobile cancel <pairing-id>")
	}
	client, err := clientFor(c)
	if err != nil {
		return err
	}
	if err := client.DoHTTP(request.BuildMobilePairCancel(id), nil); err != nil {
		return err
	}
	fmt.Fprintf(outWriter(c), "Pairing %s closed.\n", id)
	return nil
}
