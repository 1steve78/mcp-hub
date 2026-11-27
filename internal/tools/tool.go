package tools

import (
	"context"
	"encoding/json"
)

type Result struct {
	Content string `json:"content"`
	IsError bool   `json:"is_error"`
}

type Tool interface {
	Name() string
	Description() string
	Schema() ParametersSchema
	Execute(ctx context.Context, args json.RawMessage) Result
}

func ToDefinition(t Tool) ToolDefinition {
	return ToolDefinition{
		Type: "function",
		Function: FunctionDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Schema(),
		},
	}
}
