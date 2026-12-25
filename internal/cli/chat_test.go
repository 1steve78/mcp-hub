package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1steve78/mcp-hub/internal/agent"
	"github.com/1steve78/mcp-hub/internal/config"
	mcphub "github.com/1steve78/mcp-hub/internal/mcp"
	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/tools"
)

func TestResolveDefaultModel(t *testing.T) {
	models := []ollama.Model{
		{Name: "llama3.2:latest"},
		{Name: "qwen3:1.7b"},
	}

	tests := []struct {
		name       string
		configured string
		models     []ollama.Model
		want       string
		wantErr    string
	}{
		{
			name:       "configured model is installed",
			configured: "qwen3:1.7b",
			models:     models,
			want:       "qwen3:1.7b",
		},
		{
			name:       "configured model is unavailable",
			configured: "missing-model",
			models:     models,
			wantErr:    `configured Ollama model "missing-model" is not installed`,
		},
		{
			name:       "no models are installed",
			configured: "qwen3:1.7b",
			wantErr:    "no Ollama models are installed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDefaultModel(tc.configured, tc.models)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveDefaultModel returned error: %v", err)
			}
			if got != tc.want {
				t.Errorf("expected model %q, got %q", tc.want, got)
			}
		})
	}
}

func TestAgentClearResetsHistory(t *testing.T) {
	client := ollama.NewClient(config.OllamaConfig{
		BaseURL:        "http://localhost:11434",
		DefaultModel:   "test-model",
		TimeoutSeconds: 1,
	})
	executor, manager, err := newAgent(client, config.OllamaConfig{}, nil)
	if err != nil {
		t.Fatalf("newAgent returned error: %v", err)
	}
	if err := manager.CloseAll(); err != nil {
		t.Fatalf("closing MCP manager returned error: %v", err)
	}

	history := executor.History()
	if len(history) != 1 {
		t.Fatalf("expected 1 system message, got %d", len(history))
	}
	if history[0].Role != ollama.RoleSystem {
		t.Errorf("expected system role, got %q", history[0].Role)
	}

	executor.Clear()
	history = executor.History()
	if len(history) != 1 {
		t.Fatalf("expected clear to restore 1 system message, got %d", len(history))
	}
}

func TestNewToolRegistryRegistersTools(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "readme.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	registry, err := newToolRegistry(root)
	if err != nil {
		t.Fatalf("newToolRegistry returned error: %v", err)
	}

	definitions := registry.Definitions()
	if len(definitions) != 6 {
		t.Fatalf("expected 6 registered tools, got %d", len(definitions))
	}

	var readFileSchema, searchFilesSchema tools.ParametersSchema
	registeredNames := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		registeredNames[definition.Function.Name] = true
		if definition.Function.Name == "read_file" {
			readFileSchema = definition.Function.Parameters
		}
		if definition.Function.Name == "search_files" {
			searchFilesSchema = definition.Function.Parameters
		}
	}
	for _, name := range []string{"get_time", "list_files", "read_file", "search_files", "git_status", "git_diff"} {
		if !registeredNames[name] {
			t.Errorf("expected %q to be registered", name)
		}
	}
	if len(readFileSchema.Required) != 1 || readFileSchema.Required[0] != "path" {
		t.Fatalf("expected read_file schema to require path, got %#v", readFileSchema.Required)
	}
	if len(searchFilesSchema.Required) != 1 || searchFilesSchema.Required[0] != "query" {
		t.Fatalf("expected search_files schema to require query, got %#v", searchFilesSchema.Required)
	}

	readFile, err := registry.Get("read_file")
	if err != nil {
		t.Fatalf("read_file was not registered: %v", err)
	}
	result := readFile.Execute(context.Background(), json.RawMessage(`{"path":"docs/readme.txt"}`))
	if result.IsError || result.Content != "hello" {
		t.Fatalf("unexpected read_file result: %#v", result)
	}

	listFiles, err := registry.Get("list_files")
	if err != nil {
		t.Fatalf("list_files was not registered: %v", err)
	}
	result = listFiles.Execute(context.Background(), json.RawMessage(`{"path":"docs"}`))
	if result.IsError || result.Content != "readme.txt" {
		t.Fatalf("unexpected list_files result: %#v", result)
	}

	searchFiles, err := registry.Get("search_files")
	if err != nil {
		t.Fatalf("search_files was not registered: %v", err)
	}
	result = searchFiles.Execute(context.Background(), json.RawMessage(`{"query":"hello","path":"docs"}`))
	if result.IsError || result.Content != "docs/readme.txt:1\nhello" {
		t.Fatalf("unexpected search_files result: %#v", result)
	}
}

type replFakeProvider struct {
	reply string
}

func (p *replFakeProvider) Chat(_ context.Context, _ []ollama.Message, _ []tools.ToolDefinition) (ollama.Message, error) {
	return ollama.Message{Role: ollama.RoleAssistant, Content: p.reply}, nil
}

func TestRunChatREPLWithIOHandlesSlashCommandsAndPrompts(t *testing.T) {
	registry := tools.NewRegistry()
	if err := registry.Register(tools.NewTimeTool()); err != nil {
		t.Fatal(err)
	}

	manager := mcphub.NewManager()
	_ = manager.ConnectAll(context.Background(), []mcphub.ServerConfig{
		{Name: "github", Transport: "stdio", Command: "npx", Enabled: false},
	})

	executor := agent.New(&replFakeProvider{reply: "Hello from mock model"}, registry, "system", agent.Hooks{})

	input := strings.NewReader("/help\n/servers\n/tools\nhi there\n/clear\n/exit\n")
	var output bytes.Buffer

	_, err := runChatREPLWithIO(context.Background(), input, &output, executor, manager, 5*time.Second)
	if err != nil {
		t.Fatalf("runChatREPLWithIO() error = %v", err)
	}

	text := output.String()
	for _, want := range []string{
		"REPL Commands: /help, /servers, /tools, /clear, /exit, /quit",
		"MCP Servers (1):",
		"- github [Disabled]",
		"Registered Tools (1):",
		"- get_time:",
		"MCP Hub > Hello from mock model",
		"Conversation cleared.",
		"Session ended.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("REPL output missing %q:\n%s", want, text)
		}
	}
}
