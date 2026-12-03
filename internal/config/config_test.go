package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadUsesDefaultsAndEnvironmentOverrides(t *testing.T) {
	t.Setenv("MCP_HUB_OLLAMA_HOST", "https://ollama.example")
	t.Setenv("MCP_HUB_MODEL", "test-model")
	t.Setenv("MCP_HUB_TIMEOUT", "45")

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("app:\n  name: test\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.App.Name != "test" {
		t.Errorf("App.Name = %q, want %q", cfg.App.Name, "test")
	}
	if cfg.App.Version != "0.1.0-dev" {
		t.Errorf("App.Version = %q, want default %q", cfg.App.Version, "0.1.0-dev")
	}
	if cfg.Ollama.BaseURL != "https://ollama.example" {
		t.Errorf("Ollama.BaseURL = %q, want environment override", cfg.Ollama.BaseURL)
	}
	if cfg.Ollama.DefaultModel != "test-model" {
		t.Errorf("Ollama.DefaultModel = %q, want environment override", cfg.Ollama.DefaultModel)
	}
	if cfg.Ollama.TimeoutSeconds != 45 {
		t.Errorf("Ollama.TimeoutSeconds = %d, want 45", cfg.Ollama.TimeoutSeconds)
	}
}

func TestLoadRequiresConfigFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err == nil || !strings.Contains(err.Error(), "read config file") {
		t.Fatalf("Load() error = %v, want a read config file error", err)
	}
}

func TestLoadValidatesEnvironmentOverrides(t *testing.T) {
	t.Setenv("MCP_HUB_OLLAMA_HOST", "http://localhost:11434")
	t.Setenv("MCP_HUB_MODEL", "test-model")
	t.Setenv("MCP_HUB_TIMEOUT", "0")

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "timeout_seconds must be greater than 0") {
		t.Fatalf("Load() error = %v, want timeout validation error", err)
	}
}

func TestLoadValidatesMCPServersAndExpandsEnvironment(t *testing.T) {
	t.Setenv("MCP_HUB_OLLAMA_HOST", "http://localhost:11434")
	t.Setenv("MCP_HUB_MODEL", "test-model")
	t.Setenv("MCP_HUB_TIMEOUT", "45")
	t.Setenv("CONFIG_TEST_TOKEN", "test-token")

	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("mcp_servers:\n  - name: test-server\n    env:\n      TOKEN: ${CONFIG_TEST_TOKEN}\n    command: echo\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.MCPServers[0].Transport != "stdio" {
		t.Errorf("MCPServers[0].Transport = %q, want default %q", cfg.MCPServers[0].Transport, "stdio")
	}
	if cfg.MCPServers[0].Env["TOKEN"] != "test-token" {
		t.Errorf("MCPServers[0].Env[TOKEN] = %q, want expanded environment value", cfg.MCPServers[0].Env["TOKEN"])
	}
}

func TestLoadValidatesMCPServerFields(t *testing.T) {
	t.Setenv("MCP_HUB_OLLAMA_HOST", "http://localhost:11434")
	t.Setenv("MCP_HUB_MODEL", "test-model")
	t.Setenv("MCP_HUB_TIMEOUT", "45")

	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("mcp_servers:\n  - name: invalid.server\n    command: echo\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "cannot contain '.'") {
		t.Fatalf("Load() error = %v, want MCP server name validation error", err)
	}
}
