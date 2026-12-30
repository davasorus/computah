package agent

import "github.com/davasorus/computah/internal/config"

func SetConfigValue(cfg Config, key, value string) (Config, error) {
	return config.SetValue(cfg, key, value)
}

func MergeMCPServerConfig(existing MCPServerConfig, update MCPServerConfig, replace bool) MCPServerConfig {
	return config.MergeMCPServerConfig(existing, update, replace)
}

func ValidateConfig(cfg Config) error { return config.Validate(cfg) }

func UnsetConfigValue(cfg Config, key string) (Config, error) {
	return config.UnsetValue(cfg, key)
}

func WriteConfigFile(path string, data []byte) error { return config.WriteFile(path, data) }
