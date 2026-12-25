package cmd

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
)

var (
	sessionsJSON bool
	sessionsYes  bool
)

var sessionsCmd = &cobra.Command{
	Use:   "sessions",
	Short: "List, inspect, and remove saved sessions",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var sessionsListCmd = &cobra.Command{
	Use:   "list [workdir]",
	Short: "List saved sessions for a working directory",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root := sessionWorkdir(args)
		sessions, err := agent.ListSessions(root)
		if err != nil {
			return err
		}
		if sessionsJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetEscapeHTML(false)
			return enc.Encode(sessions)
		}
		if len(sessions) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no sessions for this directory")
			return nil
		}
		for _, s := range sessions {
			marker := ""
			if s.Latest {
				marker = "  latest"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%-24s %4d msgs  %q%s\n", s.Name, s.Messages, s.Title, marker)
		}
		return nil
	},
}

var sessionsShowCmd = &cobra.Command{
	Use:   "show <name> [workdir]",
	Short: "Print a saved session transcript",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		root := sessionWorkdir(args[1:])
		messages, err := agent.ReadSession(root, args[0])
		if err != nil {
			return err
		}
		if sessionsJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetEscapeHTML(false)
			return enc.Encode(messages)
		}
		for _, m := range messages {
			text := strings.TrimSpace(m.Content)
			if text == "" && len(m.ToolCalls) > 0 {
				text = "[tool calls]"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", m.Role, text)
		}
		return nil
	},
}

var sessionsRemoveCmd = &cobra.Command{
	Use:   "rm <name> [workdir]",
	Short: "Remove a saved session",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !sessionsYes {
			return fmt.Errorf("refusing to remove a session without --yes")
		}
		root := sessionWorkdir(args[1:])
		if err := agent.DeleteSession(root, args[0]); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "removed session %s\n", strings.TrimSuffix(args[0], ".jsonl"))
		return nil
	},
}

func sessionWorkdir(args []string) string {
	root := "."
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		root = args[0]
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	return abs
}

func init() {
	sessionsListCmd.Flags().BoolVar(&sessionsJSON, "json", false, "print JSON")
	sessionsShowCmd.Flags().BoolVar(&sessionsJSON, "json", false, "print JSON")
	sessionsRemoveCmd.Flags().BoolVar(&sessionsYes, "yes", false, "confirm deletion")
	sessionsCmd.AddCommand(sessionsListCmd, sessionsShowCmd, sessionsRemoveCmd)
}
