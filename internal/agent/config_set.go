package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
)

// SetConfigValue decodes a CLI value according to the target Config field's
// declared type. It never guesses that a number-looking string is a number:
// string fields such as model and api_key keep their exact text.
func SetConfigValue(cfg Config, key, value string) (Config, error) {
	t := reflect.TypeOf(Config{})
	field, ok := configFieldByJSONName(t, key)
	if !ok {
		return cfg, fmt.Errorf("unknown config key %q", key)
	}
	v := reflect.ValueOf(&cfg).Elem().FieldByIndex(field.Index)
	if !v.CanSet() {
		return cfg, fmt.Errorf("config key %q cannot be set", key)
	}
	parsed, err := parseConfigValue(field.Type, value)
	if err != nil {
		return cfg, fmt.Errorf("invalid value for %q: %w", key, err)
	}
	v.Set(parsed)
	if err := validateConfig(cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// MergeMCPServerConfig updates one MCP server without discarding fields that
// the add-mcp flags do not represent. Replacing starts from a zero value.
func MergeMCPServerConfig(existing MCPServerConfig, update MCPServerConfig, replace bool) MCPServerConfig {
	if replace {
		return update
	}
	merged := existing
	merged.Command = update.Command
	merged.Args = append([]string(nil), update.Args...)
	merged.URL = update.URL
	if update.Auth != "" {
		merged.Auth = update.Auth
	}
	merged.Token = update.Token
	merged.TokenEnv = update.TokenEnv
	merged.Prefer = update.Prefer
	merged.PreferHint = update.PreferHint
	merged.NoPrefix = update.NoPrefix
	if update.Command != "" {
		merged.URL = ""
		merged.Env = existing.Env
		merged.Headers = existing.Headers
	}
	if update.URL != "" {
		merged.Command = ""
		merged.Args = nil
		merged.Env = existing.Env
		merged.Headers = existing.Headers
	}
	if update.Token == "" && update.TokenEnv == "" {
		if merged.EffectiveAuthMode() == "none" || merged.EffectiveAuthMode() == "oauth" {
			// An explicit non-api_key mode must not inherit old credentials.
			merged.Token = ""
			merged.TokenEnv = ""
		} else {
			merged.Token = existing.Token
			merged.TokenEnv = existing.TokenEnv
		}
	}
	return merged
}

// ValidateConfig checks semantic constraints that JSON types cannot express.
func ValidateConfig(cfg Config) error { return validateConfig(cfg) }

func configFieldByJSONName(t reflect.Type, key string) (reflect.StructField, bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
		if name == key {
			return f, true
		}
	}
	return reflect.StructField{}, false
}

func parseConfigValue(t reflect.Type, value string) (reflect.Value, error) {
	switch t.Kind() {
	case reflect.String:
		return reflect.ValueOf(value).Convert(t), nil
	case reflect.Bool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("want true or false")
		}
		return reflect.ValueOf(b), nil
	case reflect.Int:
		n, err := strconv.Atoi(value)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("want a whole number")
		}
		return reflect.ValueOf(n).Convert(t), nil
	case reflect.Float64:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return reflect.Value{}, fmt.Errorf("want a finite number")
		}
		return reflect.ValueOf(f), nil
	case reflect.Pointer:
		if t.Elem().Kind() != reflect.Bool {
			return reflect.Value{}, fmt.Errorf("unsupported config type %s", t)
		}
		b, err := strconv.ParseBool(value)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("want true or false")
		}
		return reflect.ValueOf(&b), nil
	case reflect.Slice:
		if t.Elem().Kind() != reflect.String {
			return reflect.Value{}, fmt.Errorf("unsupported config type %s", t)
		}
		if strings.TrimSpace(value) == "" {
			return reflect.MakeSlice(t, 0, 0), nil
		}
		var items []string
		if err := json.Unmarshal([]byte(value), &items); err != nil {
			return reflect.Value{}, fmt.Errorf("want a JSON string array")
		}
		return reflect.ValueOf(items).Convert(t), nil
	default:
		return reflect.Value{}, fmt.Errorf("use a structured subcommand for %s", t)
	}
}

func validateConfig(cfg Config) error {
	for name, server := range cfg.MCPServers {
		if !validMCPAuthMode(server.Auth) {
			return fmt.Errorf("mcp_servers.%s.auth must be api_key, oauth, or none", name)
		}
		switch server.EffectiveAuthMode() {
		case "oauth":
			if server.Token != "" || server.TokenEnv != "" {
				return fmt.Errorf("mcp_servers.%s: auth oauth cannot be combined with token or token_env", name)
			}
		case "none":
			if server.Token != "" || server.TokenEnv != "" {
				return fmt.Errorf("mcp_servers.%s: auth none cannot be combined with token or token_env", name)
			}
		}
	}
	if cfg.CompactTokens < 0 {
		return fmt.Errorf("compact_tokens must be at least 0")
	}
	if cfg.CommandTimeoutSec < 0 {
		return fmt.Errorf("command_timeout_sec must be at least 0")
	}
	if cfg.MaxTokens < 0 {
		return fmt.Errorf("max_tokens must be at least 0")
	}
	if cfg.MaxTurnIters < 0 {
		return fmt.Errorf("max_turn_iters must be at least 0")
	}
	if cfg.BudgetMinutes < 0 || cfg.BudgetKTokens < 0 {
		return fmt.Errorf("budget values must be at least 0")
	}
	if cfg.PriceInPerM < 0 || cfg.PriceOutPerM < 0 {
		return fmt.Errorf("price values must be at least 0")
	}
	if cfg.MaxFixAttempts < 0 || cfg.ChatRetryAttempts < 0 || cfg.CapNudgeLimit < 0 {
		return fmt.Errorf("retry values must be at least 0")
	}
	if cfg.ResumeTail < 0 || cfg.SubtaskMaxDepth < 0 || cfg.ContextV2Budget < 0 || cfg.ContextV2Window < 0 {
		return fmt.Errorf("context values must be at least 0")
	}
	if cfg.NotifySec != nil && *cfg.NotifySec < 0 {
		return fmt.Errorf("notify_sec must be at least 0")
	}
	return nil
}

// UnsetConfigValue removes a value by resetting the field to its zero value.
// Map entries such as mcp_servers.<name> are not config keys; use their own
// subcommands.
func UnsetConfigValue(cfg Config, key string) (Config, error) {
	t := reflect.TypeOf(Config{})
	field, ok := configFieldByJSONName(t, key)
	if !ok {
		return cfg, fmt.Errorf("unknown config key %q", key)
	}
	v := reflect.ValueOf(&cfg).Elem().FieldByIndex(field.Index)
	v.Set(reflect.Zero(v.Type()))
	return cfg, nil
}

// WriteConfigFile writes rendered config JSON to path with an atomic rename.
// The caller owns encoding; this function never partially replaces the file.
func WriteConfigFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepathDir(path), ".config-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return os.Rename(tmpName, path)
}

func filepathDir(path string) string {
	return filepath.Dir(path)
}
