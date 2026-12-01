package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/1steve78/mcp-hub/internal/agent"
	"github.com/1steve78/mcp-hub/internal/config"
	"github.com/1steve78/mcp-hub/internal/logging"
	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/security"
	"github.com/1steve78/mcp-hub/internal/tools"
)

const systemPrompt = `You are MCP Hub, a helpful local-first coding assistant.

For repository questions, follow these rules:
- For a repository overview, use list_files on the root and relevant subdirectories; do not describe the whole repository from a root-only listing.
- Use search_files with literal terms inferred from the request to locate code. If a search has no matches, make another tool call with related terms before concluding. For database connection questions, try terms such as database/sql, sql.Open, and database.
- Use read_file to inspect relevant matches before explaining file contents. Never reproduce or describe file contents that were not returned by read_file.
- For working-tree questions, call git_status. If asked to summarize differences, also call git_diff.
- Never call unrelated tools, such as get_time, for repository questions. Do not announce a future search or action; perform it using a tool call first.
- Only report facts present in tool results. Never invent file contents, paths, or Git status. If a tool fails, explain the failure instead of guessing.

All repository tools are read-only and restricted to the workspace.`

func runChat(client *ollama.Client, ollamaCfg config.OllamaConfig, args []string) (string, error) {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	modelFlag := fs.String("model", ollamaCfg.DefaultModel, "ollama model to use")
	fs.StringVar(modelFlag, "m", ollamaCfg.DefaultModel, "Ollama model to use (shorthand)")

	if err := fs.Parse(args); err != nil {
		return "", err
	}

	model := strings.TrimSpace(*modelFlag)
	if model == "" {
		return "", errors.New("model name cannot be empty (set ollama.default_model in config.yaml or pass --model)")
	}

	modelExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "model" || f.Name == "m" {
			modelExplicit = true
		}
	})
	if !modelExplicit {
		models, err := client.ListModels()
		if err != nil {
			return "", fmt.Errorf("failed to list Ollama models: %w", err)
		}
		model, err = resolveDefaultModel(ollamaCfg.DefaultModel, models)
		if err != nil {
			return "", err
		}
	}

	timeout := time.Duration(ollamaCfg.TimeoutSeconds) * time.Second
	ollamaCfg.DefaultModel = model
	client = ollama.NewClient(ollamaCfg)
	executor, err := newAgent(client, ollamaCfg)
	if err != nil {
		return "", err
	}

	if prompt := strings.TrimSpace(strings.Join(fs.Args(), " ")); prompt != "" {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		return executor.Run(ctx, prompt)
	}

	return runChatREPL(executor, timeout)
}

func resolveDefaultModel(configured string, models []ollama.Model) (string, error) {
	configured = strings.TrimSpace(configured)
	if len(models) == 0 {
		return "", errors.New("no Ollama models are installed; install one with 'ollama pull <model>'")
	}

	for _, model := range models {
		if strings.TrimSpace(model.Name) == configured && configured != "" {
			return configured, nil
		}
	}

	return "", fmt.Errorf("configured Ollama model %q is not installed; install it with 'ollama pull %s' or pass --model", configured, configured)
}

func newAgent(client *ollama.Client, ollamaCfg config.OllamaConfig) (*agent.Agent, error) {
	workspaceRoot, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("failed to determine workspace root: %w", err)
	}

	registry, err := newToolRegistry(workspaceRoot)
	if err != nil {
		return nil, err
	}

	workspace, err := security.NewWorkspace(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize security workspace: %w", err)
	}
	policy := security.DefaultPolicy(workspace)
	prompter := NewTerminalPrompter(os.Stdin, os.Stdout)
	approvals := security.NewApprovalManager(prompter)
	audit := logging.NewAuditLogger(os.Stdout)

	hooks := agent.Hooks{
		OnAssistantThought: func(content string) {
			fmt.Printf("\nThinking: %s\n", content)
		},
		OnToolCall: func(name string, args json.RawMessage) {
			fmt.Printf("[Tool requested: %s]\n", name)
		},
		OnToolResult: func(name string, res tools.Result) {
			if res.IsError {
				fmt.Printf("[Tool failed: %s] %s\n", name, res.Content)
			} else {
				fmt.Printf("[Tool result: %s] %s\n", name, res.Content)
			}
		},
	}

	return agent.New(client, registry, systemPrompt, hooks, agent.SecurityConfig{
		Policy:    policy,
		Approvals: approvals,
		Audit:     audit,
	}), nil
}

func newToolRegistry(workspaceRoot string) (*tools.Registry, error) {
	workspace, err := security.NewWorkspace(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize workspace: %w", err)
	}

	registry := tools.NewRegistry()
	for _, tool := range []tools.Tool{
		tools.NewTimeTool(),
		tools.NewListFilesTool(workspace),
		tools.NewReadFileTool(workspace),
		tools.NewSearchFilesTool(workspace),
		tools.NewGitStatusTool(workspace),
		tools.NewGitDiffTool(workspace),
	} {
		if err := registry.Register(tool); err != nil {
			return nil, fmt.Errorf("failed to register tool %q: %w", tool.Name(), err)
		}
	}

	return registry, nil
}

func runChatREPL(executor *agent.Agent, timeout time.Duration) (string, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		_ = os.Stdin.Close()
	}()

	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("You > ")
		if !scanner.Scan() {
			if ctx.Err() != nil {
				fmt.Println("\nSession ended.")
				return "", nil
			}
			if err := scanner.Err(); err != nil {
				return "", fmt.Errorf("input error: %w", err)
			}

			fmt.Println("\nSession ended.")
			return "", nil
		}

		input := strings.TrimSpace(scanner.Text())
		if input == "" {
			continue
		}

		switch input {
		case "/exit", "/quit":
			fmt.Println("\nSession ended.")
			return "", nil

		case "/clear":
			executor.Clear()
			fmt.Print("Conversation cleared.\n\n")
			continue
		}

		reCtx, cancel := context.WithTimeout(ctx, timeout)
		start := time.Now()
		reply, err := executor.Run(reCtx, input)
		elapsed := time.Since(start)
		cancel()

		if err != nil {
			if ctx.Err() != nil {
				fmt.Println("\nSession ended.")
				return "", nil
			}

			fmt.Printf("Error: %v\n\n", err)
			continue
		}

		fmt.Printf("\nMCP Hub > %s\n", reply)
		fmt.Printf("Response received (%.2fs)\n\n", elapsed.Seconds())
	}
}
