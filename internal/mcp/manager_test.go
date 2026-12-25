package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/1steve78/mcp-hub/internal/tools"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_MCP_HELPER_PROCESS") == "1" {
		runHelperMCPServer()
		return
	}
	os.Exit(m.Run())
}

func runHelperMCPServer() {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "helper-mcp", Version: "1.0.0"}, nil)
	type echoIn struct {
		Message string `json:"message" jsonschema:"Message to echo"`
	}
	sdkmcp.AddTool(server, &sdkmcp.Tool{
		Name:        "echo",
		Description: "Echoes a message back",
	}, func(_ context.Context, _ *sdkmcp.CallToolRequest, in echoIn) (*sdkmcp.CallToolResult, any, error) {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "echo: " + in.Message}},
		}, nil, nil
	})
	if err := server.Run(context.Background(), &sdkmcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
}

func TestConnectAllTracksDisabledAndFailedServers(t *testing.T) {
	manager := NewManager()
	err := manager.ConnectAll(context.Background(), []ServerConfig{
		{
			Name:      "unavailable",
			Transport: "stdio",
			Command:   "mcp-hub-command-that-does-not-exist",
			Enabled:   true,
		},
		{
			Name:      "disabled",
			Transport: "stdio",
			Enabled:   false,
		},
	})
	if err == nil {
		t.Fatal("ConnectAll() error = nil, want failed-server error")
	}

	statuses := manager.ServerStatuses()
	if len(statuses) != 2 {
		t.Fatalf("ServerStatuses() returned %d entries, want 2", len(statuses))
	}
	if statuses[0].Name != "disabled" || statuses[0].State != StateDisabled {
		t.Errorf("disabled server status = %#v", statuses[0])
	}
	if statuses[1].Name != "unavailable" || statuses[1].State != StateFailed {
		t.Errorf("failed server status = %#v", statuses[1])
	}
	if statuses[1].LastError == "" {
		t.Error("failed server status has no LastError")
	}
}

func TestCallToolRejectsInvalidAndUnknownRoutes(t *testing.T) {
	manager := NewManager()

	if _, err := manager.CallTool(context.Background(), "not-qualified", nil); err == nil {
		t.Fatal("CallTool() error = nil for invalid qualified name")
	}
	if _, err := manager.CallTool(context.Background(), "missing.tool", nil); err == nil ||
		!strings.Contains(err.Error(), "unknown MCP server") {
		t.Fatalf("CallTool() error = %v, want unknown-server error", err)
	}
}

func TestCloseServerPreservesNonConnectedLifecycleState(t *testing.T) {
	manager := NewManager()
	if err := manager.ConnectAll(context.Background(), []ServerConfig{{
		Name:    "disabled",
		Enabled: false,
	}}); err != nil {
		t.Fatalf("ConnectAll() error = %v", err)
	}

	if err := manager.CloseServer("disabled"); err != nil {
		t.Fatalf("CloseServer() error = %v", err)
	}
	if status := manager.ServerStatuses()[0]; status.State != StateDisabled {
		t.Fatalf("status after CloseServer() = %#v, want disabled state preserved", status)
	}
	if err := manager.CloseServer("unknown"); err == nil {
		t.Fatal("CloseServer() error = nil for unknown server")
	}
}

func TestAddServerRejectsNamesThatBreakQualifiedNames(t *testing.T) {
	manager := NewManager()
	err := manager.AddServer(context.Background(), ServerConfig{
		Name:    "invalid.name",
		Enabled: true,
	})
	if err == nil || !strings.Contains(err.Error(), "cannot contain") {
		t.Fatalf("AddServer() error = %v, want invalid-name error", err)
	}
}

func TestValidateDiscoveredToolsRejectsDuplicateQualifiedNames(t *testing.T) {
	discovered := []Tool{
		{ServerName: "server", Name: "tool", QualifiedName: "server.tool"},
		{ServerName: "server", Name: "tool", QualifiedName: "server.tool"},
	}
	if err := validateDiscoveredTools("server", discovered, nil); err == nil {
		t.Fatal("validateDiscoveredTools() error = nil for duplicate qualified names")
	}
}

func TestAddServerRejectsEmptyNameEvenWhenDisabled(t *testing.T) {
	manager := NewManager()
	if err := manager.AddServer(context.Background(), ServerConfig{Name: "", Enabled: false}); err == nil {
		t.Fatal("AddServer() error = nil for empty name")
	}
	if statuses := manager.ServerStatuses(); len(statuses) != 0 {
		t.Fatalf("ServerStatuses() = %#v, want empty", statuses)
	}
}

func TestRecordFailureClearsStaleTools(t *testing.T) {
	manager := NewManager()
	manager.mu.Lock()
	manager.tools["srv.ping"] = Tool{ServerName: "srv", Name: "ping", QualifiedName: "srv.ping"}
	manager.tools["other.ping"] = Tool{ServerName: "other", Name: "ping", QualifiedName: "other.ping"}
	manager.statuses["srv"] = &ServerStatus{Name: "srv", Transport: "stdio", State: StateConnected, ToolCount: 1}
	manager.mu.Unlock()

	manager.recordFailure("srv", "stdio", errors.New("connection lost"))

	cached := manager.CachedTools()
	if len(cached) != 1 || cached[0].QualifiedName != "other.ping" {
		t.Fatalf("CachedTools() = %#v, want only other.ping remaining", cached)
	}
	statuses := manager.ServerStatuses()
	if len(statuses) != 1 || statuses[0].State != StateFailed || statuses[0].ToolCount != 0 {
		t.Fatalf("ServerStatuses() = %#v, want failed status with ToolCount=0", statuses)
	}
}

func TestManagerLiveStdioServerLifecycleAndRegistryIntegration(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable() error = %v", err)
	}

	manager := NewManager()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err = manager.ConnectAll(ctx, []ServerConfig{
		{
			Name:      "helper",
			Transport: "stdio",
			Command:   exe,
			Env:       map[string]string{"GO_WANT_MCP_HELPER_PROCESS": "1"},
			Enabled:   true,
		},
		{
			Name:      "github",
			Transport: "stdio",
			Command:   "npx",
			Enabled:   false,
		},
	})
	if err != nil {
		t.Fatalf("ConnectAll() error = %v", err)
	}
	defer func() { _ = manager.CloseAll() }()

	statuses := manager.ServerStatuses()
	if len(statuses) != 2 {
		t.Fatalf("ServerStatuses() count = %d, want 2", len(statuses))
	}
	if statuses[0].Name != "github" || statuses[0].State != StateDisabled {
		t.Errorf("statuses[0] = %#v, want github Disabled", statuses[0])
	}
	if statuses[1].Name != "helper" || statuses[1].State != StateConnected || statuses[1].ToolCount != 1 {
		t.Errorf("statuses[1] = %#v, want helper Connected with 1 tool", statuses[1])
	}

	registry := tools.NewRegistry()
	if err := RegisterTools(ctx, manager, registry); err != nil {
		t.Fatalf("RegisterTools() error = %v", err)
	}

	adaptedTool, err := registry.Get("helper.echo")
	if err != nil {
		t.Fatalf("registry.Get(helper.echo) error = %v", err)
	}
	res := adaptedTool.Execute(ctx, json.RawMessage(`{"message":"hello mcp"}`))
	if res.IsError || res.Content != "echo: hello mcp" {
		t.Fatalf("adaptedTool.Execute() = %#v, want 'echo: hello mcp'", res)
	}

	if err := manager.CloseServer("helper"); err != nil {
		t.Fatalf("CloseServer(helper) error = %v", err)
	}
	if len(manager.CachedTools()) != 0 {
		t.Fatalf("CachedTools() after CloseServer = %#v, want empty", manager.CachedTools())
	}
	statuses = manager.ServerStatuses()
	if statuses[1].State != StateDisconnected || statuses[1].ToolCount != 0 {
		t.Fatalf("helper status after CloseServer = %#v, want Disconnected", statuses[1])
	}
}
