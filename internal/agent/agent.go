package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/tools"
)

const DefaultMaxIterations = 5

var ErrMaxIterationsReached = errors.New("agent reached maximum tool-calling iterations without a final response")

// ChatProvider abstracts the LLM backend (Ollama in production, FakeProvider in tests).
type ChatProvider interface {
	Chat(ctx context.Context, messages []ollama.Message, toolDefs []tools.ToolDefinition) (ollama.Message, error)
}

// Hooks provides optional observability callbacks for CLI/UI output during the agent loop.
type Hooks struct {
	OnAssistantThought func(content string)
	OnToolCall         func(name string, args json.RawMessage)
	OnToolResult       func(name string, res tools.Result)
}

// Agent coordinates multi-turn LLM reasoning and tool execution.
type Agent struct {
	provider      ChatProvider
	registry      *tools.Registry
	maxIterations int
	history       []ollama.Message
	hooks         Hooks
	systemPrompt  string
}

// New creates a configured Agent instance.
func New(provider ChatProvider, registry *tools.Registry, systemPrompt string, hooks Hooks) *Agent {
	var history []ollama.Message
	if systemPrompt != "" {
		history = append(history, ollama.Message{
			Role:    "system",
			Content: systemPrompt,
		})
	}
	return &Agent{
		provider:      provider,
		registry:      registry,
		maxIterations: DefaultMaxIterations,
		history:       history,
		hooks:         hooks,
		systemPrompt:  systemPrompt,
	}
}

// Run processes a user message through the bounded tool-calling loop until a final text answer is produced.
func (a *Agent) Run(ctx context.Context, userPrompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	a.history = append(a.history, ollama.Message{
		Role:    "user",
		Content: userPrompt,
	})

	toolDefs := a.registry.Definitions()

	for iteration := 1; iteration <= a.maxIterations; iteration++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		assistantMsg, err := a.provider.Chat(ctx, a.history, toolDefs)
		if err != nil {
			return "", fmt.Errorf("provider error on iteration %d: %w", iteration, err)
		}

		// Record the assistant's turn (including any tool_calls) in conversation history.
		a.history = append(a.history, assistantMsg)

		// If no tool calls were requested, we have our final answer.
		if len(assistantMsg.ToolCalls) == 0 {
			return assistantMsg.Content, nil
		}

		// Optional hook if the model emitted reasoning text alongside tool_calls.
		if assistantMsg.Content != "" && a.hooks.OnAssistantThought != nil {
			a.hooks.OnAssistantThought(assistantMsg.Content)
		}

		// Execute every requested tool sequentially and append results to history.
		for _, tc := range assistantMsg.ToolCalls {
			if err := ctx.Err(); err != nil {
				return "", err
			}

			toolName := tc.Function.Name
			if a.hooks.OnToolCall != nil {
				a.hooks.OnToolCall(toolName, tc.Function.Arguments)
			}

			res := a.executeSingleTool(ctx, tc)

			if a.hooks.OnToolResult != nil {
				a.hooks.OnToolResult(toolName, res)
			}

			// Format error clearly if IsError is true so the LLM can self-correct or explain.
			toolContent := res.Content
			if res.IsError {
				toolContent = "Error: " + res.Content
			}

			a.history = append(a.history, ollama.Message{
				Role:     "tool",
				Content:  toolContent,
				ToolName: toolName,
			})
		}
	}

	return "", fmt.Errorf("%w (%d)", ErrMaxIterationsReached, a.maxIterations)
}

func (a *Agent) executeSingleTool(ctx context.Context, tc ollama.ToolCall) tools.Result {
	tool, err := a.registry.Get(tc.Function.Name)
	if err != nil {
		return tools.Result{
			Content: err.Error(),
			IsError: true,
		}
	}

	// Validate that arguments (if present) are valid JSON before invoking the tool.
	if len(tc.Function.Arguments) > 0 && !json.Valid(tc.Function.Arguments) {
		return tools.Result{
			Content: fmt.Sprintf("malformed JSON arguments for tool %q", tc.Function.Name),
			IsError: true,
		}
	}

	return tool.Execute(ctx, tc.Function.Arguments)
}

// History returns a copy of the current conversation messages.
func (a *Agent) History() []ollama.Message {
	out := make([]ollama.Message, len(a.history))
	copy(out, a.history)
	return out
}

// Clear resets the agent to a new conversation while preserving its system prompt.
func (a *Agent) Clear() {
	a.history = nil
	if a.systemPrompt != "" {
		a.history = append(a.history, ollama.Message{
			Role:    "system",
			Content: a.systemPrompt,
		})
	}
}
