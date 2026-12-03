package mcp

import (
	"fmt"
	"strings"
)

type ServerConfig struct {
	Name      string
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	Enabled   bool
}

type Tool struct {
	ServerName    string `json:"server_name"`
	QualifiedName string `json:"qualified_name"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	InputSchema   any    `json:"input_schema"`
}

type ToolResult struct {
	Content []string `json:"content"`
	IsError bool     `json:"is_error"`
}

func FormatQualifiedName(serverName, toolName string) string {
	return serverName + "." + toolName
}

func ParseQualifiedName(qualified string) (serverName, toolName string, err error) {
	serverName, toolName, ok := strings.Cut(qualified, ".")
	if !ok || serverName == "" || toolName == "" {
		return "", "", fmt.Errorf("invalid qualified tool name %q: expected '<server>.<tool>'", qualified)
	}
	return serverName, toolName, nil
}
