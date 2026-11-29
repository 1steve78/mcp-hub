package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/1steve78/mcp-hub/internal/tools"
)

const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

type ToolCall struct {
	ID       string       `json:"id,omitempty"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Message struct {
	Role      string     `json:"role"`
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	ToolName  string     `json:"tool_name,omitempty"`
}

type ChatRequest struct {
	Model    string                 `json:"model"`
	Messages []Message              `json:"messages"`
	Stream   bool                   `json:"stream"`
	Tools    []tools.ToolDefinition `json:"tools,omitempty"`
	Options  ChatOptions            `json:"options,omitempty"`
}

type ChatOptions struct {
	Temperature float64 `json:"temperature"`
}

type ChatResponse struct {
	Model     string  `json:"model"`
	CreatedAt string  `json:"created_at"`
	Message   Message `json:"message"`
	Done      bool    `json:"done"`
	Error     string  `json:"error,omitempty"`
}

func (c *Client) Chat(ctx context.Context, messages []Message, toolDefs []tools.ToolDefinition) (Message, error) {
	reqBody := ChatRequest{
		Model:    c.model,
		Messages: messages,
		Stream:   false,
		Tools:    toolDefs,
		Options:  ChatOptions{Temperature: 0.2},
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return Message{}, fmt.Errorf("failed to marshal chat request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/chat", bytes.NewBuffer(payload))
	if err != nil {
		return Message{}, fmt.Errorf("failed to create chat request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Message{}, fmt.Errorf("make sure Ollama is running (ollama serve): %w", err)

	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

		var errResp ChatResponse
		if json.Unmarshal(bodyBytes, &errResp) == nil && strings.TrimSpace(errResp.Error) != "" {
			return Message{}, fmt.Errorf("ollama error (status %d): %s", resp.StatusCode, errResp.Error)
		}

		snippet := strings.TrimSpace(string(bodyBytes))
		if snippet != "" {
			return Message{}, fmt.Errorf("unexpected status %d: %s", resp.StatusCode, snippet)
		}

		return Message{}, fmt.Errorf("unexpected status: %d", resp.StatusCode)
	}

	var chatResp ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&chatResp); err != nil {
		return Message{}, fmt.Errorf("failed to decode chat response: %w", err)
	}

	if len(chatResp.Message.ToolCalls) == 0 && strings.TrimSpace(chatResp.Message.Content) == "" {
		return Message{}, errors.New("ollama returned an empty response")
	}

	return chatResp.Message, nil
}
