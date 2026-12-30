// mcp.go adds `computah mcp ...` for OAuth-enabled HTTP MCP servers.
// Interactive sign-in is deliberately a foreground command. Agent startup
// reads saved credentials and never opens a browser in the background.
package cmd

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/config"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Manage remote MCP server authentication",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var mcpLoginCmd = &cobra.Command{
	Use:   "login <name>",
	Short: "Sign in to an OAuth HTTP MCP server in your browser",
	Long: "Start the OAuth 2.1 authorization-code flow for an MCP server configured\n" +
		"in ~/.agent/config.json. A loopback callback and PKCE protect the exchange.\n" +
		"Sign-in is verified with a tools/list request before the session is saved.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		cfg, _, err := config.Load()
		if err != nil {
			return err
		}
		server, ok := cfg.MCPServers[name]
		if !ok {
			return fmt.Errorf("no MCP server named %q", name)
		}
		if server.URL == "" {
			return fmt.Errorf("MCP server %q uses stdio; OAuth applies only to url servers", name)
		}
		switch server.EffectiveAuthMode() {
		case "api_key":
			return fmt.Errorf("MCP server %q uses an API key; OAuth login is not needed", name)
		case "none":
			return fmt.Errorf("MCP server %q has authentication disabled", name)
		}
		return agent.MCPLogin(name, server, agent.MCPLoginOptions{
			In:      cmd.InOrStdin(),
			Out:     cmd.OutOrStdout(),
			Version: resolveVersion(),
		})
	},
}

var mcpLogoutCmd = &cobra.Command{
	Use:   "logout <name>",
	Short: "Delete saved OAuth credentials for an MCP server",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		removed, err := agent.RemoveMCPOAuthCredentials(args[0])
		if err != nil {
			return err
		}
		if !removed {
			return writeConfigLine(cmd, "no saved OAuth credentials for", args[0])
		}
		return writeConfigLine(cmd, "removed saved OAuth credentials for", args[0])
	},
}

var mcpStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show OAuth credential status for configured HTTP MCP servers",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, _, err := config.Load()
		if err != nil {
			return err
		}
		if len(cfg.MCPServers) == 0 {
			return writeConfigLine(cmd, "no MCP servers configured")
		}
		names := sortedMCPNames(cfg.MCPServers)
		for _, name := range names {
			server := cfg.MCPServers[name]
			if server.URL == "" {
				continue
			}
			status := agent.MCPOAuthStatusFor(name, server)
			if err := writeConfigOut(cmd, "%-20s %s\n", name, status.Detail); err != nil {
				return err
			}
		}
		return nil
	},
}

func sortedMCPNames(servers map[string]config.MCPServerConfig) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func init() {
	mcpCmd.AddCommand(mcpLoginCmd, mcpLogoutCmd, mcpStatusCmd)
}
