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
	"github.com/1steve78/mcp-hub/internal/ollama"
	"github.com/1steve78/mcp-hub/internal/tools"
)

const systemPrompt = "You are MCP Hub, a helpful local-first coding assistant."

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
	for _, model := range models {
		if strings.TrimSpace(model.Name) == configured && configured != "" {
			return configured, nil
		}
	}

	for _, model := range models {
		if name := strings.TrimSpace(model.Name); name != "" {
			return name, nil
		}
	}

	return "", errors.New("no Ollama models are installed; install one with 'ollama pull <model>'")
}

func newAgent(client *ollama.Client, ollamaCfg config.OllamaConfig) (*agent.Agent, error) {
	registry := tools.NewRegistry()
	if err := registry.Register(tools.NewTimeTool()); err != nil {
		return nil, fmt.Errorf("failed to register tools: %w", err)
	}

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

	return agent.New(client, registry, systemPrompt, hooks), nil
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
