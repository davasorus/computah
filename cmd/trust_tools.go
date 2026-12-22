package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
)

var trustToolsCmd = &cobra.Command{
	Use:   "trust-tools [workdir]",
	Short: "Trust repository command-tool manifests",
	Long: `Trust the current command-tool manifests in a repository. Repository tools
are executable code. Computah loads them only after this explicit decision.

Trust binds to the canonical repository path and exact manifest contents.
Run this command again after a manifest change.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root := "."
		if len(args) == 1 {
			root = args[0]
		}
		count, err := agent.TrustCommandTools(root)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "trusted %d command-tool manifest(s) in %s\n", count, root)
		return nil
	},
}
