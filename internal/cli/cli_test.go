package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/ollama"
)

func TestExtractConfigFlag(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantConfig string
		wantRest   []string
		wantErr    bool
	}{
		{
			name:       "global flag before subcommand",
			args:       []string{"--config", "custom.yaml", "chat", "--model", "llama3"},
			wantConfig: "custom.yaml",
			wantRest:   []string{"chat", "--model", "llama3"},
		},
		{
			name:       "short flag with equals after subcommand",
			args:       []string{"servers", "-c=local.yaml", "--no-connect"},
			wantConfig: "local.yaml",
			wantRest:   []string{"servers", "--no-connect"},
		},
		{
			name:       "after model flag in chat",
			args:       []string{"chat", "-m", "qwen3:1.7b", "--config", "alt.yaml", "hello"},
			wantConfig: "alt.yaml",
			wantRest:   []string{"chat", "-m", "qwen3:1.7b", "hello"},
		},
		{
			name:       "positional prompt containing flag text is untouched",
			args:       []string{"chat", "explain --config flag"},
			wantConfig: "",
			wantRest:   []string{"chat", "explain --config flag"},
		},
		{
			name:    "missing flag value errors",
			args:    []string{"--config"},
			wantErr: true,
		},
		{
			name:    "empty equals value errors",
			args:    []string{"servers", "--config="},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, rest, err := extractConfigFlag(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (cfg=%q rest=%v)", cfgPath, rest)
				}
				return
			}
			if err != nil {
				t.Fatalf("extractConfigFlag() error = %v", err)
			}
			if cfgPath != tc.wantConfig {
				t.Errorf("configPath = %q, want %q", cfgPath, tc.wantConfig)
			}
			if strings.Join(rest, "|") != strings.Join(tc.wantRest, "|") {
				t.Errorf("rest = %v, want %v", rest, tc.wantRest)
			}
		})
	}
}

func TestProcessHelpDoesNotRequireConfigFile(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}} {
		out, err := process(args)
		if err != nil {
			t.Fatalf("process(%v) returned error: %v", args, err)
		}
		if !strings.Contains(out, "MCP Hub - Local AI Developer Assistant") || !strings.Contains(out, "servers") {
			t.Fatalf("unexpected help output for %v: %q", args, out)
		}
	}
}

func TestProcessVersionAndServersWithLocalOverrideAndExplicitConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	baseConfig := `app:
  name: "mcp-hub"
  version: "0.1.0-test"
ollama:
  base_url: "http://localhost:11434"
  default_model: "base-model"
  timeout_seconds: 60
mcp_servers:
  - name: broken
    transport: stdio
    command: mcp-hub-missing-binary
    enabled: true
  - name: github
    transport: stdio
    command: npx
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: "super-secret-value"
    enabled: false
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(baseConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.local.yaml"), []byte("app:\n  version: \"0.2.0-local\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	altConfig := `app:
  name: "mcp-hub-alt"
  version: "9.9.9"
ollama:
  base_url: "http://localhost:11434"
  default_model: "alt-model"
  timeout_seconds: 30
mcp_servers: []
`
	altPath := filepath.Join(dir, "alt.yaml")
	if err := os.WriteFile(altPath, []byte(altConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := process([]string{"version"})
	if err != nil {
		t.Fatalf("version error = %v", err)
	}
	if out != "mcp-hub v0.2.0-local" {
		t.Errorf("version output = %q, want config.local.yaml override", out)
	}

	out, err = process([]string{"--config", altPath, "version"})
	if err != nil {
		t.Fatalf("--config version error = %v", err)
	}
	if out != "mcp-hub-alt v9.9.9" {
		t.Errorf("--config version output = %q, want mcp-hub-alt v9.9.9", out)
	}

	out, err = process([]string{"--config", altPath, "servers"})
	if err != nil {
		t.Fatalf("empty servers error = %v", err)
	}
	if out != "No MCP servers configured." {
		t.Errorf("empty servers output = %q", out)
	}

	out, err = process([]string{"servers", "--no-connect"})
	if err != nil {
		t.Fatalf("servers --no-connect error = %v", err)
	}
	if !strings.Contains(out, "- broken [Disconnected]") || !strings.Contains(out, "- github [Disabled]") {
		t.Errorf("unexpected --no-connect output:\n%s", out)
	}
	if strings.Contains(out, "super-secret-value") {
		t.Fatalf("servers output leaked env secret: %s", out)
	}

	out, err = process([]string{"servers"})
	if err != nil {
		t.Fatalf("servers probe error = %v", err)
	}
	if !strings.Contains(out, "- broken [Failed]") || !strings.Contains(out, "error:") {
		t.Errorf("expected failed status and error line in:\n%s", out)
	}
	if !strings.Contains(out, "- github [Disabled]") {
		t.Errorf("expected disabled github server in:\n%s", out)
	}

	jsonOut, err := process([]string{"servers", "--json", "--no-connect"})
	if err != nil {
		t.Fatalf("servers --json error = %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("failed to parse servers JSON %q: %v", jsonOut, err)
	}
	servers := parsed["servers"].([]any)
	if len(servers) != 2 {
		t.Fatalf("expected 2 servers in JSON, got %d", len(servers))
	}
	if strings.Contains(jsonOut, "super-secret-value") {
		t.Fatalf("servers JSON leaked env secret: %s", jsonOut)
	}
}

func TestProcessChatStartsCleanlyWithDisabledAndFailedMCPServers(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	mockOllama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []ollama.Model{{Name: "test-model"}},
			})
		case "/api/chat":
			_ = json.NewEncoder(w).Encode(ollama.ChatResponse{
				Model:   "test-model",
				Message: ollama.Message{Role: ollama.RoleAssistant, Content: "Ready despite MCP failure."},
				Done:    true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockOllama.Close()

	cfgYAML := `ollama:
  base_url: "` + mockOllama.URL + `"
  default_model: "test-model"
  timeout_seconds: 10
logging:
  audit_file: "logs/chat-audit.jsonl"
mcp_servers:
  - name: broken_disabled
    transport: stdio
    command: mcp-hub-nonexistent-disabled
    enabled: false
  - name: broken_enabled
    transport: stdio
    command: mcp-hub-nonexistent-enabled
    enabled: true
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := process([]string{"chat", "hello"})
	if err != nil {
		t.Fatalf("process(chat) failed on degraded MCP startup: %v", err)
	}
	if out != "Ready despite MCP failure." {
		t.Errorf("chat output = %q, want mocked reply", out)
	}

	srvOut, err := process([]string{"servers"})
	if err != nil {
		t.Fatalf("process(servers) error = %v", err)
	}
	if !strings.Contains(srvOut, "- broken_disabled [Disabled]") || !strings.Contains(srvOut, "- broken_enabled [Failed]") {
		t.Fatalf("unexpected servers status output:\n%s", srvOut)
	}
}
