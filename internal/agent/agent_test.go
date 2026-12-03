package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/logging"
	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/security"
	"github.com/1steve78/mcp-hub/internal/tools"
)

type approvalPrompterStub struct {
	decision security.ApprovalDecision
	requests []security.ApprovalRequest
}

func (p *approvalPrompterStub) PromptApproval(_ context.Context, req security.ApprovalRequest) (security.ApprovalDecision, error) {
	p.requests = append(p.requests, req)
	return p.decision, nil
}

type testTool struct {
	name     string
	executed int
}

func (t *testTool) Name() string                   { return t.name }
func (t *testTool) Description() string            { return "test tool" }
func (t *testTool) Schema() tools.ParametersSchema { return tools.NewObjectSchema(nil) }
func (t *testTool) Execute(context.Context, json.RawMessage) tools.Result {
	t.executed++
	return tools.Result{Content: "executed"}
}

func newSecurityTestAgent(t *testing.T, prompter security.ApprovalPrompter) (*Agent, *tools.Registry, *security.Policy) {
	t.Helper()

	root := t.TempDir()
	workspace, err := security.NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	registry := tools.NewRegistry()
	for _, name := range []string{"list_files", "read_file", "git_status", "write_file", "run_command", "delete_file"} {
		if err := registry.Register(&testTool{name: name}); err != nil {
			t.Fatal(err)
		}
	}

	policy := security.DefaultPolicy(workspace)
	approvals := security.NewApprovalManager(prompter)
	a := New(nil, registry, "", Hooks{}, SecurityConfig{
		Policy:    policy,
		Approvals: approvals,
	})
	return a, registry, policy
}

func TestExecuteSingleToolReadOnlyToolDoesNotRequireApproval(t *testing.T) {
	tests := []struct {
		name string
		args string
	}{
		{name: "list_files", args: `{"path":"."}`},
		{name: "read_file", args: `{"path":"file.txt"}`},
		{name: "git_status", args: `{}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
			a, registry, _ := newSecurityTestAgent(t, prompter)
			tool, _ := registry.Get(tc.name)

			result := a.executeSingleTool(context.Background(), ollama.ToolCall{
				ID: tc.name + "-1",
				Function: ollama.FunctionCall{
					Name:      tc.name,
					Arguments: json.RawMessage(tc.args),
				},
			})

			if result.IsError || tool.(*testTool).executed != 1 {
				t.Fatalf("unexpected %s result: %#v", tc.name, result)
			}
			if len(prompter.requests) != 0 {
				t.Fatalf("%s unexpectedly requested approval", tc.name)
			}
		})
	}
}

func TestExecuteSingleToolApprovalAllowAndDeny(t *testing.T) {
	t.Run("allow executes once", func(t *testing.T) {
		prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
		a, registry, _ := newSecurityTestAgent(t, prompter)
		writeTool, _ := registry.Get("write_file")

		result := a.executeSingleTool(context.Background(), ollama.ToolCall{
			ID: "write-1",
			Function: ollama.FunctionCall{
				Name:      "write_file",
				Arguments: json.RawMessage(`{"path":"file.txt","content":"hello"}`),
			},
		})

		if result.IsError || writeTool.(*testTool).executed != 1 {
			t.Fatalf("unexpected write result: %#v", result)
		}
		if len(prompter.requests) != 1 {
			t.Fatalf("expected one approval request, got %d", len(prompter.requests))
		}
	})

	t.Run("deny does not execute", func(t *testing.T) {
		prompter := &approvalPrompterStub{decision: security.ApprovalDeny}
		a, registry, _ := newSecurityTestAgent(t, prompter)
		writeTool, _ := registry.Get("write_file")

		result := a.executeSingleTool(context.Background(), ollama.ToolCall{
			ID: "write-2",
			Function: ollama.FunctionCall{
				Name:      "write_file",
				Arguments: json.RawMessage(`{"path":"file.txt","content":"hello"}`),
			},
		})

		if !result.IsError || writeTool.(*testTool).executed != 0 {
			t.Fatalf("denied write unexpectedly executed: %#v", result)
		}
	})
}

func TestExecuteSingleToolShellAndDeleteRemainDenied(t *testing.T) {
	prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
	a, registry, _ := newSecurityTestAgent(t, prompter)

	for _, name := range []string{"run_command", "delete_file"} {
		tool, _ := registry.Get(name)
		result := a.executeSingleTool(context.Background(), ollama.ToolCall{
			ID: name,
			Function: ollama.FunctionCall{
				Name:      name,
				Arguments: json.RawMessage(`{"path":"file.txt"}`),
			},
		})
		if !result.IsError || tool.(*testTool).executed != 0 {
			t.Fatalf("%s unexpectedly executed: %#v", name, result)
		}
	}
	if len(prompter.requests) != 0 {
		t.Fatal("denied shell/delete operations unexpectedly requested approval")
	}
}

func TestExecuteSingleToolRejectsOutsideWorkspacePath(t *testing.T) {
	prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
	a, registry, _ := newSecurityTestAgent(t, prompter)
	writeTool, _ := registry.Get("write_file")

	result := a.executeSingleTool(context.Background(), ollama.ToolCall{
		ID: "write-outside",
		Function: ollama.FunctionCall{
			Name:      "write_file",
			Arguments: json.RawMessage(`{"path":"../../outside.txt","content":"no"}`),
		},
	})

	if !result.IsError || writeTool.(*testTool).executed != 0 {
		t.Fatalf("outside-workspace write unexpectedly executed: %#v", result)
	}
	if len(prompter.requests) != 0 {
		t.Fatal("outside-workspace write unexpectedly requested approval")
	}
}

func TestExecuteSingleToolRejectsUnknownPolicyTool(t *testing.T) {
	prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
	a, registry, _ := newSecurityTestAgent(t, prompter)
	unknownTool := &testTool{name: "unknown_tool"}
	if err := registry.Register(unknownTool); err != nil {
		t.Fatal(err)
	}

	result := a.executeSingleTool(context.Background(), ollama.ToolCall{
		ID: "unknown-1",
		Function: ollama.FunctionCall{
			Name:      unknownTool.name,
			Arguments: json.RawMessage(`{}`),
		},
	})

	if !result.IsError || unknownTool.executed != 0 {
		t.Fatalf("unknown policy tool unexpectedly executed: %#v", result)
	}
	if len(prompter.requests) != 0 {
		t.Fatal("unknown policy tool unexpectedly requested approval")
	}
}

func TestExecuteSingleToolMCPToolRequiresApproval(t *testing.T) {
	t.Run("approved call executes", func(t *testing.T) {
		prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
		a, registry, _ := newSecurityTestAgent(t, prompter)
		mcpTool := &testTool{name: "filesystem.write_file"}
		if err := registry.Register(mcpTool); err != nil {
			t.Fatal(err)
		}

		result := a.executeSingleTool(context.Background(), ollama.ToolCall{
			ID: "mcp-write-1",
			Function: ollama.FunctionCall{
				Name:      mcpTool.name,
				Arguments: json.RawMessage(`{"path":"file.txt"}`),
			},
		})
		if result.IsError || mcpTool.executed != 1 {
			t.Fatalf("approved MCP tool did not execute: %#v", result)
		}
		if len(prompter.requests) != 1 || prompter.requests[0].RiskLevel != security.RiskHigh {
			t.Fatalf("MCP approval requests = %#v, want one high-risk approval", prompter.requests)
		}
	})

	t.Run("denied call does not execute", func(t *testing.T) {
		prompter := &approvalPrompterStub{decision: security.ApprovalDeny}
		a, registry, _ := newSecurityTestAgent(t, prompter)
		mcpTool := &testTool{name: "filesystem.write_file"}
		if err := registry.Register(mcpTool); err != nil {
			t.Fatal(err)
		}

		result := a.executeSingleTool(context.Background(), ollama.ToolCall{
			ID: "mcp-write-2",
			Function: ollama.FunctionCall{
				Name:      mcpTool.name,
				Arguments: json.RawMessage(`{"path":"file.txt"}`),
			},
		})
		if !result.IsError || mcpTool.executed != 0 {
			t.Fatalf("denied MCP tool unexpectedly executed: %#v", result)
		}
	})
}

func TestExecuteSingleToolWritesAuditEvent(t *testing.T) {
	prompter := &approvalPrompterStub{decision: security.ApprovalAllow}
	a, _, _ := newSecurityTestAgent(t, prompter)

	var output bytes.Buffer
	a.security.Audit = logging.NewAuditLogger(&output)

	result := a.executeSingleTool(context.Background(), ollama.ToolCall{
		ID: "audit-write-1",
		Function: ollama.FunctionCall{
			Name:      "write_file",
			Arguments: json.RawMessage(`{"path":"file.txt","content":"sensitive text"}`),
		},
	})
	if result.IsError {
		t.Fatalf("unexpected audit test result: %#v", result)
	}

	logLine := output.String()
	for _, expected := range []string{
		`"event":"tool_execution"`,
		`"tool":"write_file"`,
		`"call_id":"audit-write-1"`,
		`"decision":"allowed"`,
		`"approval":"user_approved"`,
		`"execution":"success"`,
		`[REDACTED`,
	} {
		if !strings.Contains(logLine, expected) {
			t.Errorf("audit log %q does not contain %q", logLine, expected)
		}
	}
	if strings.Contains(logLine, "sensitive text") {
		t.Fatalf("audit log leaked sensitive argument content: %s", logLine)
	}
}
