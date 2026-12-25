package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/1steve78/mcp-hub/internal/config"
	"github.com/1steve78/mcp-hub/internal/ollama"
)

func Run(args []string) error {
	out, err := process(args)
	if err != nil {
		if out != "" {
			fmt.Println(out)
		}
		return err
	}

	fmt.Println(out)
	return nil
}

func process(arg []string) (string, error) {
	configPath, rest, err := extractConfigFlag(arg)
	if err != nil {
		return "", err
	}

	if len(rest) == 0 {
		return printHelp(), nil
	}

	switch rest[0] {
	case "help", "-h", "--help":
		return printHelp(), nil
	}

	cfg, err := config.ResolveAndLoad(configPath)
	if err != nil {
		return "", fmt.Errorf("config error: %w", err)
	}

	switch rest[0] {
	case "version", "-v", "--version":
		return fmt.Sprintf("%s v%s", cfg.App.Name, cfg.App.Version), nil

	case "models":
		return getOllamaModels(cfg.Ollama)

	case "chat":
		client := ollama.NewClient(cfg.Ollama)
		return runChat(client, cfg.Ollama, cfg.MCPServers, cfg.Logging, rest[1:])

	case "servers":
		return runServers(cfg, rest[1:])

	default:
		return printHelp(), fmt.Errorf("unknown command: %s", rest[0])
	}
}

func extractConfigFlag(args []string) (configPath string, rest []string, err error) {
	rest = make([]string, 0, len(args))
	i := 0

	// Scan leading global flags before the subcommand.
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i+1:]...)
			return configPath, rest, nil
		}
		if val, ok := cutConfigFlagValue(arg); ok {
			if strings.TrimSpace(val) == "" {
				return "", nil, errors.New("--config requires a non-empty file path")
			}
			configPath = val
			i++
			continue
		}
		if isConfigFlagName(arg) {
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return "", nil, fmt.Errorf("%s requires a file path", arg)
			}
			configPath = args[i+1]
			i += 2
			continue
		}
		break
	}

	if i >= len(args) {
		return configPath, rest, nil
	}

	// Preserve subcommand and scan leading flags immediately following it.
	rest = append(rest, args[i])
	i++

	for i < len(args) {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, args[i:]...)
			return configPath, rest, nil
		}
		if val, ok := cutConfigFlagValue(arg); ok {
			if strings.TrimSpace(val) == "" {
				return "", nil, errors.New("--config requires a non-empty file path")
			}
			configPath = val
			i++
			continue
		}
		if isConfigFlagName(arg) {
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return "", nil, fmt.Errorf("%s requires a file path", arg)
			}
			configPath = args[i+1]
			i += 2
			continue
		}

		rest = append(rest, arg)
		if (arg == "--model" || arg == "-m" || arg == "--timeout") && i+1 < len(args) {
			rest = append(rest, args[i+1])
			i += 2
			continue
		}
		i++
	}

	return configPath, rest, nil
}

func isConfigFlagName(arg string) bool {
	return arg == "--config" || arg == "-config" || arg == "-c"
}

func cutConfigFlagValue(arg string) (string, bool) {
	for _, prefix := range []string{"--config=", "-config=", "-c="} {
		if val, ok := strings.CutPrefix(arg, prefix); ok {
			return val, true
		}
	}
	return "", false
}

func printHelp() string {
	return `MCP Hub - Local AI Developer Assistant

Usage: mcp-hub [--config <path>] <command> [flags]

Global Flags:
  -c, --config <path>   Load a specific config file (default: config.yaml + config.local.yaml)

Commands:
  version   Print the current version
  models    List available Ollama models
  chat      Start a chat session (--model, -m)
  servers   Inspect configured MCP servers (--no-connect, --tools, --json, --timeout)
  help      Show this help message`
}

func getOllamaModels(cfg config.OllamaConfig) (string, error) {
	client := ollama.NewClient(cfg)

	models, err := client.ListModels()
	if err != nil {
		return "", fmt.Errorf("failed to list ollama models: %w", err)
	}

	if len(models) == 0 {
		return "No models found.", nil
	}

	var b strings.Builder
	for i, m := range models {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- %s (Size: %d bytes)", m.Name, m.Size)
	}

	return b.String(), nil
}
