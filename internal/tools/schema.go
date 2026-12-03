package tools

import (
	"encoding/json"
	"fmt"
)

type Property struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type ParametersSchema struct {
	Type       string              `json:"type"`
	Properties map[string]Property `json:"properties,omitempty"`
	Required   []string            `json:"required,omitempty"`
	RawSchema  json.RawMessage     `json:"-"`
}

func (s ParametersSchema) MarshalJSON() ([]byte, error) {
	if len(s.RawSchema) > 0 {
		var schema map[string]json.RawMessage
		if err := json.Unmarshal(s.RawSchema, &schema); err != nil {
			return nil, fmt.Errorf("invalid raw parameters schema: %w", err)
		}
		if schema == nil {
			return nil, fmt.Errorf("raw parameters schema must be a JSON object")
		}
		return append([]byte(nil), s.RawSchema...), nil
	}

	type parametersSchema ParametersSchema
	return json.Marshal(parametersSchema(s))
}

type ToolDefinition struct {
	Type     string             `json:"type"`
	Function FunctionDefinition `json:"function"`
}

type FunctionDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Parameters  ParametersSchema `json:"parameters"`
}

func NewObjectSchema(props map[string]Property, required ...string) ParametersSchema {
	if props == nil {
		props = make(map[string]Property)
	}

	return ParametersSchema{
		Type:       "object",
		Properties: props,
		Required:   required,
	}
}
