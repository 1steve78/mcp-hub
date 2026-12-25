package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/1steve78/mcp-hub/internal/agent"
	"github.com/1steve78/mcp-hub/internal/config"
	"github.com/1steve78/mcp-hub/internal/logging"
	mcphub "github.com/1steve78/mcp-hub/internal/mcp"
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

const mcpStartupTimeout = 30 * time.Second

func runChat(client *ollama.Client, ollamaCfg config.OllamaConfig, mcpServers []config.MCPServerConfig, loggingCfg config.LoggingConfig, args []string) (output string, runErr error) {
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
	executor, mcpManager, cleanup, err := newAgent(client, ollamaCfg, mcpServers, loggingCfg)
	if err != nil {
		return "", err
	}
	defer func() {
		if cleanup != nil {
			if closeErr := cleanup(); closeErr != nil {
				runErr = errors.Join(runErr, closeErr)
			}
		}
	}()

	if prompt := strings.TrimSpace(strings.Join(fs.Args(), " ")); prompt != "" {
		if notice := formatMCPStartupFailures(mcpManager.ServerStatuses()); notice != "" {
			fmt.Fprintln(os.Stderr, notice)
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		return executor.Run(ctx, prompt)
	}

	return runChatREPL(executor, mcpManager, timeout)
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

func newAgent(client *ollama.Client, ollamaCfg config.OllamaConfig, mcpServers []config.MCPServerConfig, loggingCfg config.LoggingConfig) (*agent.Agent, *mcphub.Manager, func() error, error) {
	workspaceRoot, err := os.Getwd()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to determine workspace root: %w", err)
	}

	registry, err := newToolRegistry(workspaceRoot)
	if err != nil {
		return nil, nil, nil, err
	}

	workspace, err := security.NewWorkspace(workspaceRoot)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to initialize security workspace: %w", err)
	}

	auditPath := resolveAuditLogPath(workspaceRoot, loggingCfg.AuditFile)
	audit, err := logging.NewFileAuditLogger(auditPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to initialize audit log %q: %w", auditPath, err)
	}

	manager := mcphub.NewManager()
	serverConfigs := toMCPServerConfigs(mcpServers)
	if len(serverConfigs) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), mcpStartupTimeout)
		// Degrade gracefully: keep connected servers and surface any failures in /servers.
		_ = manager.ConnectAll(ctx, serverConfigs)
		_ = mcphub.SyncCachedTools(manager, registry)
		cancel()

		manager.StartHealthMonitor(context.Background(), mcphub.HealthCheckConfig{
			OnToolsChanged: func(_ []mcphub.Tool) {
				_ = mcphub.SyncCachedTools(manager, registry)
			},
		})
	}
	policy := security.DefaultPolicy(workspace)
	prompter := NewTerminalPrompter(os.Stdin, os.Stdout)
	approvals := security.NewApprovalManager(prompter)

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

	executor := agent.New(client, registry, systemPrompt, hooks, agent.SecurityConfig{
		Policy:    policy,
		Approvals: approvals,
		Audit:     audit,
	})
	cleanup := func() error {
		var errs []error
		if closeErr := manager.CloseAll(); closeErr != nil {
			errs = append(errs, fmt.Errorf("close MCP servers: %w", closeErr))
		}
		if closeErr := audit.Close(); closeErr != nil {
			errs = append(errs, fmt.Errorf("close audit log: %w", closeErr))
		}
		return errors.Join(errs...)
	}
	return executor, manager, cleanup, nil
}

func resolveAuditLogPath(workspaceRoot, configuredPath string) string {
	path := strings.TrimSpace(configuredPath)
	if path == "" {
		path = filepath.FromSlash(logging.DefaultAuditLogFile)
	}
	if !filepath.IsAbs(path) {
		return filepath.Join(workspaceRoot, path)
	}
	return path
}

func formatMCPStartupFailures(statuses []mcphub.ServerStatus) string {
	var failed []mcphub.ServerStatus
	for _, st := range statuses {
		if st.State == mcphub.StateFailed {
			failed = append(failed, st)
		}
	}
	if len(failed) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Warning: %d MCP server(s) failed to connect (type /servers for details):", len(failed))
	for _, st := range failed {
		if st.LastError != "" {
			fmt.Fprintf(&b, "\n- %s [%s]: %s", st.Name, st.State, st.LastError)
		} else {
			fmt.Fprintf(&b, "\n- %s [%s]", st.Name, st.State)
		}
	}
	return b.String()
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

func runChatREPL(executor *agent.Agent, manager *mcphub.Manager, timeout time.Duration) (string, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		_ = os.Stdin.Close()
	}()

	return runChatREPLWithIO(ctx, os.Stdin, os.Stdout, executor, manager, timeout)
}

func runChatREPLWithIO(ctx context.Context, in io.Reader, out io.Writer, executor *agent.Agent, manager *mcphub.Manager, timeout time.Duration) (string, error) {
	if manager != nil {
		if notice := formatMCPStartupFailures(manager.ServerStatuses()); notice != "" {
			fmt.Fprintf(out, "%s\n\n", notice)
		}
	}

	scanner := bufio.NewScanner(in)
	for {
		fmt.Fprint(out, "You > ")
		if !scanner.Scan() {
			if ctx.Err() != nil {
				fmt.Fprintln(out, "\nSession ended.")
				return "", nil
			}
			if err := scanner.Err(); err != nil {
				return "", fmt.Errorf("input error: %w", err)
			}

			fmt.Fprintln(out, "\nSession ended.")
			return "", nil
		}

		input := strings.TrimSpace(scanner.Text())
		if input == "" {
			continue
		}

		switch input {
		case "/exit", "/quit":
			fmt.Fprintln(out, "\nSession ended.")
			return "", nil

		case "/clear":
			executor.Clear()
			fmt.Fprint(out, "Conversation cleared.\n\n")
			continue

		case "/help":
			fmt.Fprintln(out, "REPL Commands: /help, /servers, /tools, /clear, /exit, /quit")
			fmt.Fprintln(out)
			continue

		case "/servers":
			if manager == nil {
				fmt.Fprint(out, "No MCP servers configured.\n\n")
			} else {
				fmt.Fprintf(out, "%s\n\n", formatServerStatuses(manager.ServerStatuses(), nil))
			}
			continue

		case "/tools":
			defs := executor.ToolDefinitions()
			if len(defs) == 0 {
				fmt.Fprint(out, "No tools registered.\n\n")
			} else {
				fmt.Fprintf(out, "Registered Tools (%d):\n", len(defs))
				for _, def := range defs {
					if desc := strings.TrimSpace(def.Function.Description); desc != "" {
						fmt.Fprintf(out, "- %s: %s\n", def.Function.Name, desc)
					} else {
						fmt.Fprintf(out, "- %s\n", def.Function.Name)
					}
				}
				fmt.Fprintln(out)
			}
			continue
		}

		reCtx, cancel := context.WithTimeout(ctx, timeout)
		start := time.Now()
		reply, err := executor.Run(reCtx, input)
		elapsed := time.Since(start)
		cancel()

		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(out, "\nSession ended.")
				return "", nil
			}

			fmt.Fprintf(out, "Error: %v\n\n", err)
			continue
		}

		fmt.Fprintf(out, "\nMCP Hub > %s\n", reply)
		fmt.Fprintf(out, "Response received (%.2fs)\n\n", elapsed.Seconds())
	}
}
