// Package cmd defines computah's Cobra command tree. Commands are thin: they
// parse flags (via Cobra) and configuration (via Viper), assemble an
// agent.Options, and hand off to internal/agent. No agent logic lives here.
package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/davasorus/computah/internal/agent"
	toolsext "github.com/davasorus/computah/internal/tools_ext"
	"github.com/davasorus/computah/internal/tui"
	"github.com/davasorus/computah/internal/web"
)

// persistent flags shared by all commands
var (
	flagURL       string
	flagModel     string
	flagTUI       bool
	flagDashToken string
	rootResume    string
)

var rootCmd = &cobra.Command{
	Use:   "computah",
	Short: "A self-hosted terminal AI coding agent (local LM Studio / OpenAI-compatible)",
	Long: `computah is a terminal-based AI coding agent that runs against a local
OpenAI-compatible model server such as LM Studio. It reads and edits code in a
working directory, runs commands with approval, keeps resumable sessions, and
can extend itself with MCP tool servers.

Run with no subcommand to start the interactive agent in the current directory.`,
	// Bare `computah` == `computah run`. A root-local --resume makes
	// `computah --resume latest [workdir]` equivalent to the explicit command.
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := baseOptions()
		opts.Resume = rootResume
		if len(args) == 1 {
			opts.PositionalRoot = args[0]
		}
		if code := agent.Run(opts); code != 0 {
			return exitError(code)
		}
		return nil
	},
	SilenceUsage:  true,
	SilenceErrors: true,
}

// Execute is the process entry point, called by main.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		if handleExit(err) {
			return // handleExit called os.Exit with the agent's code
		}
		fmt.Fprintln(os.Stderr, "computah:", err)
		os.Exit(1)
	}
}

func init() {
	cobra.OnInitialize(initConfig)

	// Wire the out-of-engine tool packages into the engine's registration
	// hook so they load at startup without the engine importing them.
	agent.ToolRegistrations = append(agent.ToolRegistrations,
		toolsext.RegisterEmbedTools,
		toolsext.RegisterStructuredTools,
		toolsext.RegisterGitTools,
	)

	// Persistent flags available to every subcommand. Bound to Viper so a
	// config file or COMPUTAH_* env var can supply them too.
	rootCmd.PersistentFlags().StringVar(&flagURL, "url", "",
		"base URL of the OpenAI-compatible server (default: auto-detect / config)")
	rootCmd.PersistentFlags().StringVar(&flagModel, "model", "",
		"model id (default: first chat model on the server / config)")
	rootCmd.PersistentFlags().BoolVar(&flagTUI, "tui", false,
		"run the full-screen TUI as the terminal interface (composes with any command)")
	rootCmd.PersistentFlags().StringVar(&flagDashToken, "dash-token", "",
		"shared-secret token for the web dashboard (required for non-loopback binding)")
	rootCmd.Flags().StringVar(&rootResume, "resume", "",
		"resume a session: 'latest', 'pick', or a name from /sessions")
	_ = viper.BindPFlag("url", rootCmd.PersistentFlags().Lookup("url"))
	_ = viper.BindPFlag("model", rootCmd.PersistentFlags().Lookup("model"))
	_ = viper.BindPFlag("dash-token", rootCmd.PersistentFlags().Lookup("dash-token"))

	rootCmd.AddCommand(runCmd, execCmd, evalCmd, dashboardCmd, versionCmd, configCmd, trustToolsCmd, sessionsCmd, doctorCmd, mcpCmd)
}

// initConfig wires Viper: it reads an optional config file and COMPUTAH_* env
// vars. This supplements (does not replace) the agent's own ~/.agent/config.json
// loading — Viper covers the CLI-surface settings (url, model) so they can come
// from flag, env, or a computah config file, with flags taking precedence.
func initConfig() {
	viper.SetEnvPrefix("COMPUTAH")
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_")) // dash-token -> COMPUTAH_DASH_TOKEN
	viper.AutomaticEnv()

	if home, err := os.UserHomeDir(); err == nil {
		viper.AddConfigPath(home + "/.agent")
		viper.SetConfigName("computah") // ~/.agent/computah.yaml|json|toml (optional)
		viper.SetConfigType("yaml")
		_ = viper.ReadInConfig() // absent config is fine
	}
}

// resolvedURL / resolvedModel return the CLI-surface values, letting Viper
// merge flag > env > config-file. Empty means "let the agent auto-detect",
// preserving the agent's existing resolution chain.
func resolvedURL() string   { return viper.GetString("url") }
func resolvedModel() string { return viper.GetString("model") }

// baseOptions seeds an agent.Options from the persistent (root) flags, and
// wires the presentation hooks (tui/web) so the engine can launch them without
// importing those packages itself.
func baseOptions() agent.Options {
	return agent.Options{
		URL:               resolvedURL(),
		Model:             resolvedModel(),
		Runs:              1,
		Tui:               flagTUI, // global --tui: standalone terminal-interface toggle
		StartDashboard:    web.StartDashboard,
		RunHeadless:       web.RunHeadless,
		SetDashWrite:      web.SetDashWrite,
		SetDashToken:      web.SetDashToken,
		SetOpenBrowser:    web.SetOpenBrowser,
		SetAllowedHosts:   web.SetAllowedHosts,
		ShutdownDashboard: web.ShutdownDashboard,
		DashToken:         resolvedDashToken(),
		RunTUI:            tui.RunTUI,
	}
}

// resolvedDashToken lets --dash-token, COMPUTAH_DASH_TOKEN, or the config file
// supply the dashboard token. Empty means no token is configured.
func resolvedDashToken() string { return viper.GetString("dash-token") }
