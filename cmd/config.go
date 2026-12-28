// config.go adds `computah config ...` — inspect and edit ~/.agent/config.json
// without hand-editing JSON. All persistence goes through the agent's
// ConfigPath / LoadConfigFrom / SaveConfig helpers so this file stays a thin
// Cobra wiring layer (no config logic lives here). SaveConfig backs up the
// current file before every rewrite.
package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
)

func writeConfigOut(cmd *cobra.Command, format string, args ...any) error {
	_, err := fmt.Fprintf(cmd.OutOrStdout(), format, args...)
	return err
}

func writeConfigLine(cmd *cobra.Command, args ...any) error {
	_, err := fmt.Fprintln(cmd.OutOrStdout(), args...)
	return err
}

func configBackupNotice(cmd *cobra.Command, backup string) error {
	if backup == "" {
		return nil
	}
	return writeConfigOut(cmd, "backed up previous config to %s\n", backup)
}

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Inspect and edit ~/.agent/config.json",
	Long: "Inspect and edit the agent config (~/.agent/config.json).\n\n" +
		"Writes go through a typed round-trip: the file is rewritten as clean,\n" +
		"indented JSON. Every existing file is copied to <path>.bak first, so\n" +
		"an overwrite never silently discards secrets or unmodeled keys.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

var configPathCmd = &cobra.Command{
	Use:   "path",
	Short: "Print the config file path",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := agent.ConfigPath()
		if err != nil {
			return err
		}
		return writeConfigLine(cmd, p)
	},
}

var configShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Print the current effective config as JSON",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, found, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if !found {
			p, _ := agent.ConfigPath()
			fmt.Fprintf(os.Stderr, "no config at %s (using defaults); run `computah config init`\n", p)
		}
		out, err := json.MarshalIndent(agent.RedactedConfig(cfg), "", "  ")
		if err != nil {
			return err
		}
		return writeConfigLine(cmd, string(out))
	},
}

var configInitForce bool

var configInitCmd = &cobra.Command{
	Use:   "init",
	Short: "Create a starter config file",
	Long:  "Create ~/.agent/config.json with a minimal starter. Refuses to overwrite an existing file unless --force.",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := agent.ConfigPath()
		if err != nil {
			return err
		}
		if _, found, _ := agent.LoadConfigFrom(); found && !configInitForce {
			return fmt.Errorf("%s already exists; use --force to overwrite (a .bak is kept)", p)
		}
		// Minimal, sensible starter: point at a common local server port.
		starter := agent.Config{
			URL: "http://localhost:1234/v1",
		}
		backup, err := agent.SaveConfig(starter)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "wrote %s\n", p); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

var configGetCmd = &cobra.Command{
	Use:   "get <key>",
	Short: "Print a single config value",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		// Round-trip through JSON so the key names match the file exactly. Redact
		// secret fields just as config show does; diagnostics must not expose them.
		out, err := json.Marshal(agent.RedactedConfig(cfg))
		if err != nil {
			return err
		}
		var m map[string]any
		_ = json.Unmarshal(out, &m)
		v, ok := m[args[0]]
		if !ok {
			return fmt.Errorf("key %q is unset (using its default)", args[0])
		}
		b, _ := json.Marshal(v)
		return writeConfigLine(cmd, string(b))
	},
}

var configSetCmd = &cobra.Command{
	Use:   "set <key> <value>",
	Short: "Set a scalar config value",
	Long: "Set a scalar config field by its JSON key. The value is decoded as the\n" +
		"type of the target field, so string fields keep numeric text and numbers\n" +
		"reject non-numeric input.\n\n" +
		"  computah config set model my-model\n" +
		"  computah config set max_tokens 16384\n" +
		"  computah config set protected '[\".env\", \"secrets/*\"]'\n\n" +
		"Structured fields (hooks, mcp_servers) have their own subcommands.",
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		key, val := args[0], args[1]
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		updated, err := agent.SetConfigValue(cfg, key, val)
		if err != nil {
			return err
		}
		backup, err := agent.SaveConfig(updated)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "set %s = %s\n", key, displayConfigValue(key, val)); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

var configUnsetCmd = &cobra.Command{
	Use:   "unset <key>",
	Short: "Reset a config value to its default",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		updated, err := agent.UnsetConfigValue(cfg, args[0])
		if err != nil {
			return err
		}
		backup, err := agent.SaveConfig(updated)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "unset %s\n", args[0]); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

var configValidateCmd = &cobra.Command{
	Use:   "validate",
	Short: "Validate the config file",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, found, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if !found {
			return writeConfigLine(cmd, "no config file; defaults are valid")
		}
		if err := agent.ValidateConfig(cfg); err != nil {
			return err
		}
		return writeConfigLine(cmd, "config is valid")
	},
}

var configEditCmd = &cobra.Command{
	Use:   "edit",
	Short: "Open the config in $EDITOR",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p, err := agent.ConfigPath()
		if err != nil {
			return err
		}
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if _, err := agent.SaveConfig(agent.Config{}); err != nil {
				return err
			}
		}
		editor := os.Getenv("VISUAL")
		if editor == "" {
			editor = os.Getenv("EDITOR")
		}
		if editor == "" {
			return fmt.Errorf("set $EDITOR or $VISUAL to edit the config")
		}
		parts := strings.Fields(editor)
		edit := exec.Command(parts[0], append(parts[1:], p)...)
		edit.Stdin, edit.Stdout, edit.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := edit.Run(); err != nil {
			return err
		}
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		return agent.ValidateConfig(cfg)
	},
}

func displayConfigValue(key, value string) string {
	switch key {
	case "api_key":
		return "[redacted]"
	default:
		return value
	}
}

// ── MCP subcommands ─────────────────────────────────────────────────────────

var (
	mcpCommand      string
	mcpArgs         []string
	mcpURL          string
	mcpAuth         string
	mcpToken        string
	mcpTokenEnvName string
	mcpPrefer       bool
	mcpHint         string
	mcpNoPfx        bool
	mcpReplace      bool
)

var configAddMCPCmd = &cobra.Command{
	Use:   "add-mcp <name>",
	Short: "Add or replace an MCP server",
	Long: "Add an MCP tool server. Use --command/--arg for a stdio server or\n" +
		"--url with --auth for an HTTP server.\n\n" +
		"Auth modes: api_key (bearer token or custom headers), oauth (browser sign-in), none.\n\n" +
		"  computah config add-mcp sandbox --command sandbox --arg mcp --arg -image --arg python:3-alpine --prefer \\\n" +
		"    --prefer-hint \"Run untrusted code here, not run_command.\"\n\n" +
		"  computah config add-mcp remote --url https://mcp.example.com/sse --auth api_key --token-env MCP_TOKEN\n\n" +
		"  computah config add-mcp engram --url http://localhost:8088/mcp/ --auth none",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if mcpCommand == "" && mcpURL == "" {
			return fmt.Errorf("provide --command (stdio) or --url (http)")
		}
		if mcpCommand != "" && mcpURL != "" {
			return fmt.Errorf("--command and --url are mutually exclusive")
		}
		if mcpToken != "" && mcpTokenEnvName != "" {
			return fmt.Errorf("--token and --token-env are mutually exclusive")
		}
		switch mcpAuth {
		case "", "api_key", "oauth", "none":
		default:
			return fmt.Errorf("--auth must be api_key, oauth, or none")
		}
		if mcpAuth == "none" && (mcpToken != "" || mcpTokenEnvName != "") {
			return fmt.Errorf("--auth none cannot be combined with --token or --token-env")
		}
		if mcpAuth == "oauth" && (mcpToken != "" || mcpTokenEnvName != "") {
			return fmt.Errorf("--auth oauth cannot be combined with --token or --token-env")
		}
		if mcpTokenEnvName != "" && os.Getenv(mcpTokenEnvName) == "" {
			return fmt.Errorf("environment variable %q is not set", mcpTokenEnvName)
		}
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if cfg.MCPServers == nil {
			cfg.MCPServers = map[string]agent.MCPServerConfig{}
		}
		srv := agent.MCPServerConfig{
			Command:    mcpCommand,
			Args:       mcpArgs,
			URL:        mcpURL,
			Auth:       mcpAuth,
			Token:      mcpToken,
			TokenEnv:   mcpTokenEnvName,
			Prefer:     mcpPrefer,
			PreferHint: mcpHint,
			NoPrefix:   mcpNoPfx,
		}
		existing, replacing := cfg.MCPServers[name]
		if replacing && !mcpReplace {
			// Keep flag-controlled fields when the caller did not specify them.
			// Transport-specific credentials are kept as a pair so a switch from
			// token-env to a literal token cannot leave stale auth behind.
			if !cmd.Flags().Changed("auth") {
				srv.Auth = existing.Auth
			}
			if srv.Auth == "none" || srv.Auth == "oauth" {
				// Explicit non-api_key modes must not inherit credentials.
				srv.Token = ""
				srv.TokenEnv = ""
			} else if !cmd.Flags().Changed("token") && !cmd.Flags().Changed("token-env") {
				srv.Token = existing.Token
				srv.TokenEnv = existing.TokenEnv
			}
			if !cmd.Flags().Changed("prefer") {
				srv.Prefer = existing.Prefer
			}
			if !cmd.Flags().Changed("prefer-hint") {
				srv.PreferHint = existing.PreferHint
			}
			if !cmd.Flags().Changed("no-prefix") {
				srv.NoPrefix = existing.NoPrefix
			}
		}
		cfg.MCPServers[name] = agent.MergeMCPServerConfig(existing, srv, mcpReplace)
		backup, err := agent.SaveConfig(cfg)
		if err != nil {
			return err
		}
		verb := "added"
		if replacing {
			verb = "replaced"
		}
		if err := writeConfigOut(cmd, "%s MCP server %q\n", verb, name); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

var configRemoveMCPCmd = &cobra.Command{
	Use:   "remove-mcp <name>",
	Short: "Remove an MCP server",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if _, ok := cfg.MCPServers[name]; !ok {
			return fmt.Errorf("no MCP server named %q", name)
		}
		delete(cfg.MCPServers, name)
		backup, err := agent.SaveConfig(cfg)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "removed MCP server %q\n", name); err != nil {
			return err
		}
		if removed, err := agent.RemoveMCPOAuthCredentials(name); err != nil {
			return fmt.Errorf("remove saved OAuth credentials: %w", err)
		} else if removed {
			if err := writeConfigOut(cmd, "removed saved OAuth credentials for %q\n", name); err != nil {
				return err
			}
		}
		return configBackupNotice(cmd, backup)
	},
}

// ── Hook subcommands ────────────────────────────────────────────────────────

var configSetHookCmd = &cobra.Command{
	Use:   "set-hook <post_edit|pre_command|post_turn> <command>",
	Short: "Set a lifecycle hook",
	Long: "Set a shell hook. post_edit receives COMPUTAH_HOOK_FILE.\n" +
		"pre_command receives COMPUTAH_HOOK_CMD. Quote the variables.\n" +
		"A nonzero pre_command exit BLOCKS the command.\n\n" +
		"  computah config set-hook post_edit 'gofmt -w \"$COMPUTAH_HOOK_FILE\"'",
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		name, command := args[0], args[1]
		switch name {
		case "post_edit", "pre_command", "post_turn":
		default:
			return fmt.Errorf("unknown hook %q (want post_edit, pre_command, or post_turn)", name)
		}
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if cfg.Hooks == nil {
			cfg.Hooks = map[string]string{}
		}
		cfg.Hooks[name] = command
		backup, err := agent.SaveConfig(cfg)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "set hook %s = %q\n", name, command); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

var configRemoveHookCmd = &cobra.Command{
	Use:   "remove-hook <name>",
	Short: "Remove a lifecycle hook",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		cfg, _, err := agent.LoadConfigFrom()
		if err != nil {
			return err
		}
		if _, ok := cfg.Hooks[name]; !ok {
			return fmt.Errorf("no hook named %q", name)
		}
		delete(cfg.Hooks, name)
		backup, err := agent.SaveConfig(cfg)
		if err != nil {
			return err
		}
		if err := writeConfigOut(cmd, "removed hook %q\n", name); err != nil {
			return err
		}
		return configBackupNotice(cmd, backup)
	},
}

func init() {
	configInitCmd.Flags().BoolVar(&configInitForce, "force", false, "overwrite an existing config")
	// Values after the key are positional, including negative numbers.
	configSetCmd.Flags().SetInterspersed(false)

	configAddMCPCmd.Flags().StringVar(&mcpCommand, "command", "", "stdio: executable to run")
	configAddMCPCmd.Flags().StringArrayVar(&mcpArgs, "arg", nil, "stdio: an argument (repeatable)")
	configAddMCPCmd.Flags().StringVar(&mcpURL, "url", "", "http: server URL")
	configAddMCPCmd.Flags().StringVar(&mcpAuth, "auth", "", "http: auth mode (api_key, oauth, none)")
	configAddMCPCmd.Flags().StringVar(&mcpToken, "token", "", "http: bearer token")
	configAddMCPCmd.Flags().StringVar(&mcpTokenEnvName, "token-env", "", "http: environment variable that supplies the bearer token")
	configAddMCPCmd.Flags().BoolVar(&mcpPrefer, "prefer", false, "steer the model toward this server")
	configAddMCPCmd.Flags().StringVar(&mcpHint, "prefer-hint", "", "custom steering text (implies a non-notes server)")
	configAddMCPCmd.Flags().BoolVar(&mcpNoPfx, "no-prefix", false, "register tools under their own names")
	configAddMCPCmd.Flags().BoolVar(&mcpReplace, "replace", false, "discard settings that are not set by these flags")

	configCmd.AddCommand(
		configPathCmd,
		configShowCmd,
		configInitCmd,
		configGetCmd,
		configSetCmd,
		configUnsetCmd,
		configValidateCmd,
		configEditCmd,
		configAddMCPCmd,
		configRemoveMCPCmd,
		configSetHookCmd,
		configRemoveHookCmd,
	)
}
