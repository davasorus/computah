package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/davasorus/computah/internal/agent"
	"github.com/davasorus/computah/internal/config"
)

type doctorCheck struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Detail   string `json:"detail"`
	Optional bool   `json:"optional,omitempty"`
}

var doctorJSON bool

var doctorCmd = &cobra.Command{
	Use:   "doctor [workdir]",
	Short: "Check configuration, model server, and local tools",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root := sessionWorkdir(args)
		abs, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		var checks []doctorCheck

		cfg, found, cfgErr := config.Load()
		switch {
		case cfgErr != nil:
			checks = append(checks, doctorCheck{Name: "config", Detail: cfgErr.Error()})
		case !found:
			checks = append(checks, doctorCheck{Name: "config", OK: true, Detail: "defaults (no config file)"})
		default:
			if err := config.Validate(cfg); err != nil {
				checks = append(checks, doctorCheck{Name: "config", Detail: err.Error()})
			} else {
				checks = append(checks, doctorCheck{Name: "config", OK: true, Detail: "config loaded"})
			}
		}

		info, statErr := os.Stat(abs)
		checks = append(checks, doctorCheck{
			Name:   "workdir",
			OK:     statErr == nil && info.IsDir(),
			Detail: abs,
		})

		baseURL := strings.TrimRight(resolvedURL(), "/")
		if baseURL == "" {
			baseURL = strings.TrimRight(cfg.URL, "/")
		}
		if baseURL == "" {
			baseURL = "http://localhost:1234"
		}
		baseURL = strings.TrimSuffix(baseURL, "/v1")
		model, modelErr := agent.DiscoverModel(baseURL, cfg.Model, doctorAPIKey(cfg.APIKey))
		checks = append(checks, doctorCheck{
			Name:   "model server",
			OK:     modelErr == nil,
			Detail: doctorModelDetail(baseURL, model, modelErr),
		})

		checks = append(checks,
			doctorToolCheckIn(abs, "git", "git", "--version"),
			doctorToolCheckIn(abs, "shell", "bash", "-c", "exit 0"),
			doctorToolCheckIn(abs, "gopls", "gopls", "version").optional(),
		)
		checks = append(checks, doctorGitRepoCheck(abs))

		names := make([]string, 0, len(cfg.MCPServers))
		for name := range cfg.MCPServers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			ok, detail := doctorMCPServer(name, cfg.MCPServers[name])
			checks = append(checks, doctorCheck{Name: "mcp: " + name, OK: ok, Detail: detail})
		}

		allOK := true
		for _, check := range checks {
			if !check.Optional {
				allOK = allOK && check.OK
			}
		}
		if doctorJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetEscapeHTML(false)
			_ = enc.Encode(checks)
		} else {
			for _, check := range checks {
				mark := "ok"
				if !check.OK {
					mark = "FAIL"
					if check.Optional {
						mark = "warn"
					}
				}
				if err := writeConfigOut(cmd, "%-5s %-16s %s\n", mark, check.Name, check.Detail); err != nil {
					return err
				}
			}
		}
		if !allOK {
			return fmt.Errorf("doctor found problems")
		}
		return nil
	},
}

func (c doctorCheck) optional() doctorCheck {
	c.Optional = true
	return c
}

func doctorAPIKey(configured string) string {
	if key := os.Getenv("COMPUTAH_API_KEY"); key != "" {
		return key
	}
	return configured
}

func doctorModelDetail(baseURL, model string, err error) string {
	if err != nil {
		return baseURL + ": " + err.Error()
	}
	return baseURL + " model=" + model
}

func doctorGitRepoCheck(dir string) doctorCheck {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return doctorCheck{Name: "git repo", OK: true, Optional: true, Detail: "not a git repository"}
	}
	return doctorCheck{Name: "git repo", OK: true, Detail: strings.TrimSpace(string(out))}
}
func doctorToolCheckIn(dir, name, command string, args ...string) doctorCheck {
	path, err := exec.LookPath(command)
	if err != nil {
		return doctorCheck{Name: name, Detail: command + " not found"}
	}
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		return doctorCheck{Name: name, Detail: strings.TrimSpace(string(out))}
	}
	return doctorCheck{Name: name, OK: true, Detail: path}
}

func doctorMCPServer(name string, cfg config.MCPServerConfig) (bool, string) {
	if cfg.URL != "" {
		switch cfg.EffectiveAuthMode() {
		case "none":
			return true, cfg.URL + " (no authentication)"
		case "api_key":
			if cfg.TokenEnv != "" && os.Getenv(cfg.TokenEnv) == "" {
				return false, "environment variable " + cfg.TokenEnv + " is not set"
			}
			return true, cfg.URL + " (API key)"
		default:
			status := agent.MCPOAuthStatusFor(name, cfg)
			if status.NeedsLogin {
				return false, status.Detail + "; run `computah mcp login " + name + "`"
			}
			return true, cfg.URL + " (" + status.Detail + ")"
		}
	}
	if cfg.Command == "" {
		return false, "neither command nor url is set"
	}
	path, err := exec.LookPath(cfg.Command)
	if err != nil {
		return false, cfg.Command + " not found"
	}
	return true, path
}

func init() {
	doctorCmd.Flags().BoolVar(&doctorJSON, "json", false, "print JSON")
}
