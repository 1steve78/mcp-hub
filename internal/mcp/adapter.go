package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/1steve78/mcp-hub/internal/tools"
)

type toolCaller interface {
	CallTool(ctx context.Context, qualifiedToolName string, args map[string]any) (*ToolResult, error)
}

type Adapter struct {
	caller toolCaller
	tool   Tool
	schema tools.ParametersSchema
}

func NewAdapter(manager *Manager, tool Tool) (*Adapter, error) {
	if manager == nil {
		return nil, errors.New("MCP manager cannot be nil")
	}
	return newAdapter(manager, tool)
}

func newAdapter(caller toolCaller, tool Tool) (*Adapter, error) {
	if caller == nil {
		return nil, errors.New("MCP tool caller cannot be nil")
	}

	serverName, toolName, err := ParseQualifiedName(tool.QualifiedName)
	if err != nil {
		return nil, err
	}
	if serverName != tool.ServerName || toolName != tool.Name {
		return nil, fmt.Errorf("MCP tool metadata does not match qualified name %q", tool.QualifiedName)
	}

	rawSchema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		return nil, fmt.Errorf("marshal input schema for %q: %w", tool.QualifiedName, err)
	}
	var schemaObject map[string]json.RawMessage
	if err := json.Unmarshal(rawSchema, &schemaObject); err != nil {
		return nil, fmt.Errorf("decode input schema for %q: %w", tool.QualifiedName, err)
	}
	if schemaObject == nil {
		return nil, fmt.Errorf("input schema for %q must be a JSON object", tool.QualifiedName)
	}

	return &Adapter{
		caller: caller,
		tool:   tool,
		schema: tools.ParametersSchema{RawSchema: rawSchema},
	}, nil
}

func (a *Adapter) Name() string {
	return a.tool.QualifiedName
}

func (a *Adapter) Description() string {
	return a.tool.Description
}

func (a *Adapter) Schema() tools.ParametersSchema {
	return a.schema
}

func (a *Adapter) Execute(ctx context.Context, rawArgs json.RawMessage) tools.Result {
	args := make(map[string]any)
	if len(bytes.TrimSpace(rawArgs)) > 0 && !bytes.Equal(bytes.TrimSpace(rawArgs), []byte("null")) {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return tools.Result{
				Content: fmt.Sprintf("invalid arguments for %q: %v", a.Name(), err),
				IsError: true,
			}
		}
		if args == nil {
			return tools.Result{
				Content: fmt.Sprintf("arguments for %q must be a JSON object", a.Name()),
				IsError: true,
			}
		}
	}

	result, err := a.caller.CallTool(ctx, a.Name(), args)
	if result == nil && err == nil {
		return tools.Result{
			Content: fmt.Sprintf("MCP tool %q returned no result", a.Name()),
			IsError: true,
		}
	}

	var content string
	isError := false
	if result != nil {
		content = strings.Join(result.Content, "\n")
		isError = result.IsError
	}
	if err != nil {
		if content == "" {
			content = err.Error()
		} else {
			content += "\n" + err.Error()
		}
		isError = true
	}

	return tools.Result{Content: content, IsError: isError}
}

func RegisterTools(ctx context.Context, manager *Manager, registry *tools.Registry) error {
	if manager == nil {
		return errors.New("MCP manager cannot be nil")
	}
	if registry == nil {
		return errors.New("tool registry cannot be nil")
	}

	discovered, err := manager.ListAllTools(ctx)
	if err != nil {
		return fmt.Errorf("discover MCP tools: %w", err)
	}
	for _, tool := range discovered {
		adapter, err := NewAdapter(manager, tool)
		if err != nil {
			return fmt.Errorf("create adapter for %q: %w", tool.QualifiedName, err)
		}
		if err := registry.Register(adapter); err != nil {
			return fmt.Errorf("register MCP tool %q: %w", tool.QualifiedName, err)
		}
	}
	return nil
}
