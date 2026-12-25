package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/1steve78/mcp-hub/internal/logging"
	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/security"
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

type SecurityConfig struct {
	Policy    *security.Policy
	Approvals *security.ApprovalManager
	Audit     *logging.AuditLogger
}

// Agent coordinates multi-turn LLM reasoning and tool execution.
type Agent struct {
	provider      ChatProvider
	registry      *tools.Registry
	maxIterations int
	history       []ollama.Message
	hooks         Hooks
	systemPrompt  string
	security      SecurityConfig
	callSequence  uint64
}

// New creates a configured Agent instance.
func New(provider ChatProvider, registry *tools.Registry, systemPrompt string, hooks Hooks, securityConfig ...SecurityConfig) *Agent {
	var history []ollama.Message
	if systemPrompt != "" {
		history = append(history, ollama.Message{
			Role:    "system",
			Content: systemPrompt,
		})
	}
	var configuredSecurity SecurityConfig
	if len(securityConfig) > 0 {
		configuredSecurity = securityConfig[0]
	}
	return &Agent{
		provider:      provider,
		registry:      registry,
		maxIterations: DefaultMaxIterations,
		history:       history,
		hooks:         hooks,
		systemPrompt:  systemPrompt,
		security:      configuredSecurity,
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

func (a *Agent) executeSingleTool(ctx context.Context, tc ollama.ToolCall) (result tools.Result) {
	started := time.Now()
	callID := tc.ID
	if callID == "" {
		callID = fmt.Sprintf("call-%d", atomic.AddUint64(&a.callSequence, 1))
	}

	event := logging.AuditEvent{
		Event:     "tool_execution",
		Tool:      tc.Function.Name,
		CallID:    callID,
		Decision:  logging.DecisionLoggedDenied,
		Approval:  logging.ApprovalPolicyBlocked,
		Execution: logging.ExecutionSkipped,
		SafeArgs:  make(map[string]any),
	}
	defer func() {
		event.Duration = time.Since(started)
		if event.Execution == logging.ExecutionSkipped {
			event.Execution = logging.ExecutionSkipped
		} else if result.IsError {
			event.Execution = logging.ExecutionFailure
		} else {
			event.Execution = logging.ExecutionSuccess
		}
		if event.Decision == "" {
			event.Decision = logging.DecisionLoggedDenied
		}
		if a.security.Audit != nil {
			a.security.Audit.LogToolExecution(ctx, event)
		}
	}()

	if _, err := a.registry.Get(tc.Function.Name); err != nil {
		event.Reason = err.Error()
		event.ErrorMsg = err.Error()
		return tools.Result{
			Content: err.Error(),
			IsError: true,
		}
	}

	if a.security.Policy == nil {
		event.Reason = "security policy is not configured"
		event.ErrorMsg = "security policy is not configured"
		return tools.Result{
			Content: "security policy is not configured",
			IsError: true,
		}
	}

	var args map[string]any
	if len(tc.Function.Arguments) == 0 || string(tc.Function.Arguments) == "null" {
		args = make(map[string]any)
	} else if !json.Valid(tc.Function.Arguments) {
		event.Reason = "malformed JSON arguments"
		event.ErrorMsg = fmt.Sprintf("malformed JSON arguments for tool %q", tc.Function.Name)
		return tools.Result{
			Content: fmt.Sprintf("malformed JSON arguments for tool %q", tc.Function.Name),
			IsError: true,
		}
	} else if err := json.Unmarshal(tc.Function.Arguments, &args); err != nil {
		event.Reason = "invalid JSON object arguments"
		event.ErrorMsg = err.Error()
		return tools.Result{
			Content: fmt.Sprintf("invalid JSON object arguments for tool %q: %v", tc.Function.Name, err),
			IsError: true,
		}
	}

	eval := a.security.Policy.Evaluate(security.ToolRequest{
		ToolName: tc.Function.Name,
		Args:     args,
	})
	event.Reason = eval.Reason
	event.SafeArgs = args
	if eval.SanitizedArgs != nil {
		event.SafeArgs = eval.SanitizedArgs
	}

	if eval.Decision == security.DecisionAllow {
		args = eval.SanitizedArgs
		event.Decision = logging.DecisionLoggedAllowed
		event.Approval = logging.ApprovalAutoAllowed
	}

	if a.security.Approvals != nil {
		if err := a.security.Approvals.Authorize(
			ctx,
			callID,
			security.ToolRequest{ToolName: tc.Function.Name, Args: args},
			eval,
			a.security.Policy.WorkspaceRoot(),
		); err != nil {
			event.ErrorMsg = err.Error()
			event.Decision = logging.DecisionLoggedDenied
			switch {
			case eval.Decision == security.DecisionDeny:
				event.Approval = logging.ApprovalPolicyBlocked
			case errors.Is(err, security.ErrApprovalDenied):
				event.Approval = logging.ApprovalUserDenied
			case errors.Is(err, security.ErrNoApprovalPrompt):
				event.Approval = logging.ApprovalPromptError
			default:
				event.Approval = logging.ApprovalPromptError
			}
			return tools.Result{Content: err.Error(), IsError: true}
		}
	} else if eval.Decision != security.DecisionAllow {
		event.ErrorMsg = fmt.Sprintf("policy denied execution: %s", eval.Reason)
		event.Decision = logging.DecisionLoggedDenied
		event.Approval = logging.ApprovalPolicyBlocked
		return tools.Result{
			Content: fmt.Sprintf("policy denied execution: %s", eval.Reason),
			IsError: true,
		}
	}

	if eval.Decision == security.DecisionRequireApproval {
		event.Decision = logging.DecisionLoggedAllowed
		event.Approval = logging.ApprovalUserApproved
	}

	if eval.SanitizedArgs != nil {
		sanitized, err := json.Marshal(eval.SanitizedArgs)
		if err != nil {
			event.ErrorMsg = err.Error()
			return tools.Result{Content: fmt.Sprintf("failed to encode sanitized arguments: %v", err), IsError: true}
		}
		tc.Function.Arguments = sanitized
	}

	tool, _ := a.registry.Get(tc.Function.Name)
	result = tool.Execute(ctx, tc.Function.Arguments)
	event.Execution = logging.ExecutionSuccess
	if result.IsError {
		event.Execution = logging.ExecutionFailure
		event.ErrorMsg = result.Content
	}
	return result
}

// History returns a copy of the current conversation messages.
func (a *Agent) History() []ollama.Message {
	out := make([]ollama.Message, len(a.history))
	copy(out, a.history)
	return out
}

// ToolDefinitions returns the sorted definitions of all registered tools.
func (a *Agent) ToolDefinitions() []tools.ToolDefinition {
	if a.registry == nil {
		return nil
	}
	return a.registry.Definitions()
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
