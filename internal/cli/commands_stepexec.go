package cli

import (
	"context"
	"os"

	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/urfave/cli/v3"
)

// stepExecCommand is the hidden `step-exec` command. The daemon starts it in
// a session for each try of a step. It reads no config and dials no daemon.
func stepExecCommand() *cli.Command {
	return &cli.Command{
		Name:   "step-exec",
		Usage:  "run one try of a step (Trebi starts it)",
		Hidden: true,
		Action: func(context.Context, *cli.Command) error {
			code, ok := stepexec.Main(os.Args)
			if !ok {
				return nil
			}
			if code == 0 {
				return nil
			}
			return cli.Exit("", code)
		},
	}
}
