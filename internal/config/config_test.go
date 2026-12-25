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

func TestLoadWithLocalOverlaysConfigAndRespectsEnv(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "config.yaml")
	localPath := filepath.Join(dir, "config.local.yaml")

	baseYAML := `app:
  name: "mcp-hub"
  version: "0.1.0-dev"
ollama:
  base_url: "http://localhost:11434"
  default_model: "qwen3:1.7b"
  timeout_seconds: 180
mcp_servers:
  - name: filesystem
    command: npx
    enabled: true
`
	localYAML := `ollama:
  default_model: "browserpilot:3b"
`
	if err := os.WriteFile(basePath, []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte(localYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadWithLocal(basePath, localPath)
	if err != nil {
		t.Fatalf("LoadWithLocal() error = %v", err)
	}
	if cfg.Ollama.DefaultModel != "browserpilot:3b" {
		t.Errorf("DefaultModel = %q, want browserpilot:3b", cfg.Ollama.DefaultModel)
	}
	if cfg.Ollama.BaseURL != "http://localhost:11434" || cfg.Ollama.TimeoutSeconds != 180 {
		t.Errorf("base ollama settings were lost: %#v", cfg.Ollama)
	}
	if len(cfg.MCPServers) != 1 || cfg.MCPServers[0].Name != "filesystem" {
		t.Errorf("MCPServers = %#v, want preserved filesystem server", cfg.MCPServers)
	}

	t.Setenv("MCP_HUB_MODEL", "env-model")
	cfg, err = LoadWithLocal(basePath, localPath)
	if err != nil {
		t.Fatalf("LoadWithLocal() with env error = %v", err)
	}
	if cfg.Ollama.DefaultModel != "env-model" {
		t.Errorf("DefaultModel = %q, want env override", cfg.Ollama.DefaultModel)
	}
}

func TestLoadWithLocalFallsBackWhenBaseMissingAndErrorsWhenBothMissing(t *testing.T) {
	dir := t.TempDir()
	missingBase := filepath.Join(dir, "config.yaml")
	localPath := filepath.Join(dir, "config.local.yaml")

	if _, err := LoadWithLocal(missingBase, localPath); err == nil {
		t.Fatal("LoadWithLocal() error = nil when neither file exists")
	}

	if err := os.WriteFile(localPath, []byte("ollama:\n  default_model: \"local-only\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadWithLocal(missingBase, localPath)
	if err != nil {
		t.Fatalf("LoadWithLocal() error = %v, want fallback to local file", err)
	}
	if cfg.Ollama.DefaultModel != "local-only" {
		t.Errorf("DefaultModel = %q, want local-only", cfg.Ollama.DefaultModel)
	}
}

func TestResolveAndLoadExplicitSkipsLocalOverlay(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("ollama:\n  default_model: \"base\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.local.yaml"), []byte("ollama:\n  default_model: \"local\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	customPath := filepath.Join(dir, "custom.yaml")
	if err := os.WriteFile(customPath, []byte("ollama:\n  default_model: \"explicit\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ResolveAndLoad("")
	if err != nil {
		t.Fatalf("ResolveAndLoad(\"\") error = %v", err)
	}
	if cfg.Ollama.DefaultModel != "local" {
		t.Errorf("default load model = %q, want local", cfg.Ollama.DefaultModel)
	}

	cfg, err = ResolveAndLoad(customPath)
	if err != nil {
		t.Fatalf("ResolveAndLoad(custom) error = %v", err)
	}
	if cfg.Ollama.DefaultModel != "explicit" {
		t.Errorf("explicit load model = %q, want explicit", cfg.Ollama.DefaultModel)
	}
}

func TestLoadSupportsLoggingAuditFileAndEnvOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("logging:\n  audit_file: logs/custom-audit.jsonl\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Logging.AuditFile != "logs/custom-audit.jsonl" {
		t.Errorf("Logging.AuditFile = %q, want logs/custom-audit.jsonl", cfg.Logging.AuditFile)
	}

	t.Setenv("MCP_HUB_AUDIT_LOG", "/tmp/override-audit.jsonl")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load() with env error = %v", err)
	}
	if cfg.Logging.AuditFile != "/tmp/override-audit.jsonl" {
		t.Errorf("Logging.AuditFile = %q, want env override", cfg.Logging.AuditFile)
	}
}
