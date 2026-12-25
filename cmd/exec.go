package cmd

import (
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
)

var (
	execYes    bool
	execQuiet  bool
	execOutput string
	execResume string
	execTurns  int
)

var execCmd = &cobra.Command{
	Use:   "exec <prompt|-> [workdir]",
	Short: "Run one prompt non-interactively and exit",
	Long: `Run a single prompt without the interactive REPL and exit with the
agent's status code. Intended for scripting. Use --yes to auto-approve mutating
commands and fetches (otherwise they still prompt).

Use '-' as the prompt to read it from standard input. stdout carries only the
final answer, or a JSON object with --output json. Progress and errors go to
stderr.`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := baseOptions()
		opts.Prompt = args[0]
		opts.Yes = execYes
		opts.Resume = execResume
		opts.ExecOutput = execOutput
		opts.ExecQuiet = execQuiet
		opts.MaxTurns = execTurns
		opts.Output = cmd.OutOrStdout()
		if len(args) == 2 {
			opts.PositionalRoot = args[1]
		}
		if opts.Prompt == "-" {
			data, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 4<<20))
			if err != nil {
				return err
			}
			opts.Prompt = strings.TrimSpace(string(data))
		}
		if opts.Prompt == "" {
			return errors.New("exec requires a non-empty prompt")
		}
		switch strings.ToLower(strings.TrimSpace(opts.ExecOutput)) {
		case "", "text", "json":
		default:
			return errors.New("--output must be text or json")
		}
		if code := agent.Run(opts); code != 0 {
			return exitError(code)
		}
		return nil
	},
}

func init() {
	execCmd.Flags().BoolVar(&execYes, "yes", false,
		"auto-approve mutating commands and fetches (for scripting)")
	execCmd.Flags().BoolVarP(&execQuiet, "quiet", "q", false,
		"suppress progress and status on stderr")
	execCmd.Flags().StringVar(&execOutput, "output", "text",
		"stdout format: text or json")
	execCmd.Flags().StringVar(&execResume, "resume", "",
		"resume a session: 'latest' or a name from /sessions")
	execCmd.Flags().IntVar(&execTurns, "max-turns", 0,
		"maximum model turns before stopping (0 = no additional limit)")
}
