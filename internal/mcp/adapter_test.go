package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/tools"
)

type adapterTestCaller struct {
	qualifiedName string
	args          map[string]any
	result        *ToolResult
	err           error
}

func (c *adapterTestCaller) CallTool(_ context.Context, qualifiedName string, args map[string]any) (*ToolResult, error) {
	c.qualifiedName = qualifiedName
	c.args = args
	return c.result, c.err
}

func TestAdapterPreservesMetadataRoutesCallAndConvertsResult(t *testing.T) {
	caller := &adapterTestCaller{result: &ToolResult{Content: []string{"created", "issue-1"}}}
	externalTool := Tool{
		ServerName:    "github",
		QualifiedName: "github.create_issue",
		Name:          "create_issue",
		Description:   "Create an issue",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{
					"type":        "string",
					"description": "Issue title",
					"minLength":   3,
				},
			},
			"required": []string{"title"},
		},
	}

	adapter, err := newAdapter(caller, externalTool)
	if err != nil {
		t.Fatalf("newAdapter() error = %v", err)
	}
	if adapter.Name() != externalTool.QualifiedName {
		t.Errorf("Name() = %q, want %q", adapter.Name(), externalTool.QualifiedName)
	}
	if adapter.Description() != externalTool.Description {
		t.Errorf("Description() = %q, want %q", adapter.Description(), externalTool.Description)
	}

	definitionJSON, err := json.Marshal(tools.ToDefinition(adapter))
	if err != nil {
		t.Fatalf("marshal tool definition: %v", err)
	}
	var definition map[string]any
	if err := json.Unmarshal(definitionJSON, &definition); err != nil {
		t.Fatalf("unmarshal tool definition: %v", err)
	}
	function := definition["function"].(map[string]any)
	schema := function["parameters"].(map[string]any)
	properties := schema["properties"].(map[string]any)
	title := properties["title"].(map[string]any)
	if title["minLength"] != float64(3) {
		t.Fatalf("input schema lost minLength: %s", definitionJSON)
	}

	result := adapter.Execute(context.Background(), json.RawMessage(`{"title":"Bug report"}`))
	if result.IsError || result.Content != "created\nissue-1" {
		t.Fatalf("Execute() result = %#v", result)
	}
	if caller.qualifiedName != externalTool.QualifiedName {
		t.Errorf("routed qualified name = %q, want %q", caller.qualifiedName, externalTool.QualifiedName)
	}
	if caller.args["title"] != "Bug report" {
		t.Errorf("routed args = %#v, want title argument", caller.args)
	}
}

func TestAdapterPreservesMCPExecutionErrors(t *testing.T) {
	caller := &adapterTestCaller{
		result: &ToolResult{Content: []string{"remote rejected request"}, IsError: true},
		err:    errors.New("MCP execution failed"),
	}
	adapter, err := newAdapter(caller, Tool{
		ServerName:    "remote",
		QualifiedName: "remote.run",
		Name:          "run",
		InputSchema:   map[string]any{"type": "object"},
	})
	if err != nil {
		t.Fatalf("newAdapter() error = %v", err)
	}

	result := adapter.Execute(context.Background(), json.RawMessage(`{}`))
	if !result.IsError {
		t.Fatalf("Execute() result = %#v, want an error", result)
	}
	for _, expected := range []string{"remote rejected request", "MCP execution failed"} {
		if !strings.Contains(result.Content, expected) {
			t.Errorf("Execute() content %q does not include %q", result.Content, expected)
		}
	}
}
