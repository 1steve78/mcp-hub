package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	t.Chdir(t.TempDir())

	client := ollama.NewClient(config.OllamaConfig{
		BaseURL:        "http://localhost:11434",
		DefaultModel:   "test-model",
		TimeoutSeconds: 1,
	})
	executor, _, cleanup, err := newAgent(client, config.OllamaConfig{}, nil, config.LoggingConfig{})
	if err != nil {
		t.Fatalf("newAgent returned error: %v", err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Fatalf("cleanup returned error: %v", err)
		}
	}()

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

func TestNewAgentDegradesGracefullyAndWritesAuditToFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	turn := 0
	mockOllama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		turn++
		w.Header().Set("Content-Type", "application/json")
		var msg ollama.Message
		if turn == 1 {
			msg = ollama.Message{
				Role: ollama.RoleAssistant,
				ToolCalls: []ollama.ToolCall{{
					ID: "call-time-1",
					Function: ollama.FunctionCall{
						Name:      "get_time",
						Arguments: json.RawMessage(`{}`),
					},
				}},
			}
		} else {
			msg = ollama.Message{
				Role:    ollama.RoleAssistant,
				Content: "Checked the current time.",
			}
		}
		_ = json.NewEncoder(w).Encode(ollama.ChatResponse{
			Model:   "test-model",
			Message: msg,
			Done:    true,
		})
	}))
	defer mockOllama.Close()

	client := ollama.NewClient(config.OllamaConfig{
		BaseURL:        mockOllama.URL,
		DefaultModel:   "test-model",
		TimeoutSeconds: 5,
	})
	servers := []config.MCPServerConfig{
		{
			Name:      "broken",
			Transport: "stdio",
			Command:   "mcp-hub-missing-binary",
			Enabled:   true,
		},
		{
			Name:      "github",
			Transport: "stdio",
			Command:   "npx",
			Enabled:   false,
		},
	}

	executor, manager, cleanup, err := newAgent(client, config.OllamaConfig{}, servers, config.LoggingConfig{})
	if err != nil {
		t.Fatalf("newAgent() should degrade gracefully on failed MCP server, got error: %v", err)
	}
	cleaned := false
	defer func() {
		if !cleaned && cleanup != nil {
			_ = cleanup()
		}
	}()

	statuses := manager.ServerStatuses()
	if len(statuses) != 2 {
		t.Fatalf("ServerStatuses() count = %d, want 2", len(statuses))
	}
	if statuses[0].Name != "broken" || statuses[0].State != mcphub.StateFailed {
		t.Errorf("statuses[0] = %#v, want broken [Failed]", statuses[0])
	}
	if statuses[1].Name != "github" || statuses[1].State != mcphub.StateDisabled {
		t.Errorf("statuses[1] = %#v, want github [Disabled]", statuses[1])
	}

	hasGetTime := false
	for _, def := range executor.ToolDefinitions() {
		if def.Function.Name == "get_time" {
			hasGetTime = true
			break
		}
	}
	if !hasGetTime {
		t.Fatal("built-in get_time tool missing after degraded MCP startup")
	}

	// Capture stdout while running REPL and executing get_time to verify audit JSON
	// is written to the dedicated file and does not interleave with stdout output.
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	var replOut bytes.Buffer
	_, replErr := runChatREPLWithIO(
		context.Background(),
		strings.NewReader("/servers\nwhat time is it\n/exit\n"),
		&replOut,
		executor,
		manager,
		5*time.Second,
	)

	_ = w.Close()
	os.Stdout = oldStdout
	var capturedStdout bytes.Buffer
	_, _ = capturedStdout.ReadFrom(r)
	_ = r.Close()

	if replErr != nil {
		t.Fatalf("runChatREPLWithIO() error = %v", replErr)
	}
	text := replOut.String()
	for _, want := range []string{
		"Warning: 1 MCP server(s) failed to connect",
		"- broken [Failed]",
		"- github [Disabled]",
		"MCP Hub > Checked the current time.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("REPL output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(capturedStdout.String(), `"tool_execution"`) {
		t.Fatalf("stdout leaked audit JSON:\n%s", capturedStdout.String())
	}

	if err := cleanup(); err != nil {
		t.Fatalf("cleanup() error = %v", err)
	}
	cleaned = true

	expectedAuditPath := filepath.Join(dir, ".mcp-hub", "audit.jsonl")
	rawAudit, readErr := os.ReadFile(expectedAuditPath)
	if readErr != nil {
		t.Fatalf("expected audit log file at %s: %v", expectedAuditPath, readErr)
	}
	var auditRecord map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(rawAudit), &auditRecord); err != nil {
		t.Fatalf("invalid audit JSON %q: %v", string(rawAudit), err)
	}
	if auditRecord["event"] != "tool_execution" || auditRecord["tool"] != "get_time" {
		t.Fatalf("unexpected audit record: %#v", auditRecord)
	}
}
