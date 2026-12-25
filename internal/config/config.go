package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	App        AppConfig         `yaml:"app"`
	Ollama     OllamaConfig      `yaml:"ollama"`
	Logging    LoggingConfig     `yaml:"logging"`
	MCPServers []MCPServerConfig `yaml:"mcp_servers"`
}

type LoggingConfig struct {
	AuditFile string `yaml:"audit_file"`
}

type AppConfig struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type OllamaConfig struct {
	BaseURL        string `yaml:"base_url"`
	DefaultModel   string `yaml:"default_model"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

type MCPServerConfig struct {
	Name      string            `yaml:"name"`
	Transport string            `yaml:"transport"`
	Command   string            `yaml:"command"`
	Args      []string          `yaml:"args"`
	Env       map[string]string `yaml:"env"`
	Enabled   bool              `yaml:"enabled"`
}

const (
	DefaultConfigFile      = "config.yaml"
	DefaultLocalConfigFile = "config.local.yaml"
)

func defaultConfig() *Config {
	return &Config{
		App: AppConfig{
			Name:    "mcp-hub",
			Version: "0.1.0-dev",
		},
		Ollama: OllamaConfig{
			BaseURL:        "http://localhost:11434",
			DefaultModel:   "qwen3:1.7b",
			TimeoutSeconds: 180,
		},
	}
}

func applyYAMLFile(cfg *Config, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file %q: %w", path, err)
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("parse config YAML in %q: %w", path, err)
	}
	return nil
}

func applyEnvOverrides(cfg *Config) error {
	if val, ok := os.LookupEnv("MCP_HUB_OLLAMA_HOST"); ok {
		cfg.Ollama.BaseURL = strings.TrimSpace(val)
	}
	if val, ok := os.LookupEnv("MCP_HUB_MODEL"); ok {
		cfg.Ollama.DefaultModel = strings.TrimSpace(val)
	}
	if val, ok := os.LookupEnv("MCP_HUB_TIMEOUT"); ok {
		timeout, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			return fmt.Errorf("invalid MCP_HUB_TIMEOUT %q: must be an integer: %w", val, err)
		}
		cfg.Ollama.TimeoutSeconds = timeout
	}
	if val, ok := os.LookupEnv("MCP_HUB_AUDIT_LOG"); ok {
		cfg.Logging.AuditFile = strings.TrimSpace(val)
	}
	return nil
}

func Load(path string) (*Config, error) {
	cfg := defaultConfig()
	if err := applyYAMLFile(cfg, path); err != nil {
		return nil, err
	}
	if err := applyEnvOverrides(cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

// LoadWithLocal loads basePath and overlays localPath on top when localPath exists.
// If basePath does not exist but localPath does, localPath alone is loaded.
func LoadWithLocal(basePath, localPath string) (*Config, error) {
	cfg := defaultConfig()

	baseErr := applyYAMLFile(cfg, basePath)
	if baseErr != nil && !errors.Is(baseErr, os.ErrNotExist) {
		return nil, baseErr
	}

	localLoaded := false
	if strings.TrimSpace(localPath) != "" {
		localErr := applyYAMLFile(cfg, localPath)
		if localErr == nil {
			localLoaded = true
		} else if !errors.Is(localErr, os.ErrNotExist) {
			return nil, localErr
		}
	}

	if baseErr != nil && !localLoaded {
		return nil, baseErr
	}

	if err := applyEnvOverrides(cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

// ResolveAndLoad loads an explicit config file if provided, or falls back to
// config.yaml overlaid with config.local.yaml if present.
func ResolveAndLoad(explicitPath string) (*Config, error) {
	if trimmed := strings.TrimSpace(explicitPath); trimmed != "" {
		return Load(trimmed)
	}
	return LoadWithLocal(DefaultConfigFile, DefaultLocalConfigFile)
}

func (c *Config) Validate() error {
	if strings.TrimSpace(c.Ollama.BaseURL) == "" {
		return errors.New("ollama.base_url cannot be empty")
	}

	u, err := url.Parse(c.Ollama.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("ollama.base_url %q must be a valid http or https URL", c.Ollama.BaseURL)
	}

	if strings.TrimSpace(c.Ollama.DefaultModel) == "" {
		return errors.New("ollama.default_model cannot be empty")
	}

	if c.Ollama.TimeoutSeconds <= 0 {
		return fmt.Errorf("ollama.timeout_seconds must be greater than 0, got %d", c.Ollama.TimeoutSeconds)
	}

	seen := make(map[string]struct{}, len(c.MCPServers))

	for i := range c.MCPServers {
		srv := &c.MCPServers[i]
		srv.Name = strings.TrimSpace(srv.Name)
		srv.Transport = strings.TrimSpace(strings.ToLower(srv.Transport))
		srv.Command = strings.TrimSpace(srv.Command)

		if srv.Name == "" {
			return fmt.Errorf("mcp_servers[%d]: 'name' is required", i)
		}
		if strings.Contains(srv.Name, ".") {
			return fmt.Errorf("mcp_servers[%d] (%q): 'name' cannot contain '.' (reserved for tool namespacing)", i, srv.Name)
		}
		if _, exists := seen[srv.Name]; exists {
			return fmt.Errorf("mcp_servers[%d]: duplicate server name %q", i, srv.Name)
		}
		seen[srv.Name] = struct{}{}

		// Default to stdio if omitted, or validate explicitly.
		if srv.Transport == "" {
			srv.Transport = "stdio"
		}
		if srv.Transport != "stdio" {
			return fmt.Errorf("mcp_servers[%d] (%q): unsupported transport %q (only 'stdio' is currently supported)", i, srv.Name, srv.Transport)
		}

		// Validate command even if disabled so broken configs fail fast.
		if srv.Command == "" {
			return fmt.Errorf("mcp_servers[%d] (%q): 'command' is required for stdio transport", i, srv.Name)
		}

		// Expand ${VAR} placeholders from host environment so secrets stay out of YAML.
		for k, v := range srv.Env {
			srv.Env[k] = os.ExpandEnv(v)
		}
	}

	return nil
}

func (c *Config) EnabledMCPServers() []MCPServerConfig {
	var enabled []MCPServerConfig
	for _, srv := range c.MCPServers {
		if srv.Enabled {
			enabled = append(enabled, srv)
		}
	}
	return enabled
}
