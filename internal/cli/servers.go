package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/1steve78/mcp-hub/internal/config"
	mcphub "github.com/1steve78/mcp-hub/internal/mcp"
)

type serverReportEntry struct {
	mcphub.ServerStatus
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
}

type serversReport struct {
	Servers []serverReportEntry `json:"servers"`
	Tools   []mcphub.Tool       `json:"tools,omitempty"`
}

func toMCPServerConfigs(servers []config.MCPServerConfig) []mcphub.ServerConfig {
	out := make([]mcphub.ServerConfig, 0, len(servers))
	for _, s := range servers {
		out = append(out, mcphub.ServerConfig{
			Name:      s.Name,
			Transport: s.Transport,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			Enabled:   s.Enabled,
		})
	}
	return out
}

func runServers(cfg *config.Config, args []string) (output string, runErr error) {
	fs := flag.NewFlagSet("servers", flag.ContinueOnError)
	noConnectFlag := fs.Bool("no-connect", false, "show configured servers without connecting")
	toolsFlag := fs.Bool("tools", false, "list discovered tools from connected MCP servers")
	jsonFlag := fs.Bool("json", false, "output server statuses as JSON")
	timeoutFlag := fs.Duration("timeout", mcpStartupTimeout, "timeout for connecting and discovering MCP tools")

	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if *timeoutFlag <= 0 {
		return "", errors.New("--timeout must be greater than 0")
	}
	if fs.NArg() > 0 {
		return "", fmt.Errorf("unexpected arguments for servers: %s", strings.Join(fs.Args(), " "))
	}

	if len(cfg.MCPServers) == 0 {
		if *jsonFlag {
			return "{\n  \"servers\": []\n}", nil
		}
		return "No MCP servers configured.", nil
	}

	cfgByName := make(map[string]config.MCPServerConfig, len(cfg.MCPServers))
	for _, srv := range cfg.MCPServers {
		cfgByName[srv.Name] = srv
	}

	var statuses []mcphub.ServerStatus
	var discoveredTools []mcphub.Tool

	if *noConnectFlag {
		statuses = staticServerStatuses(cfg.MCPServers)
	} else {
		manager := mcphub.NewManager()
		ctx, cancel := context.WithTimeout(context.Background(), *timeoutFlag)
		_ = manager.ConnectAll(ctx, toMCPServerConfigs(cfg.MCPServers))
		cancel()

		statuses = manager.ServerStatuses()
		if *toolsFlag {
			discoveredTools = manager.CachedTools()
		}
		if closeErr := manager.CloseAll(); closeErr != nil {
			runErr = fmt.Errorf("close MCP servers: %w", closeErr)
		}
	}

	if *jsonFlag {
		report := serversReport{
			Servers: make([]serverReportEntry, 0, len(statuses)),
			Tools:   discoveredTools,
		}
		for _, st := range statuses {
			entry := serverReportEntry{ServerStatus: st}
			if srvCfg, ok := cfgByName[st.Name]; ok {
				entry.Command = srvCfg.Command
				entry.Args = srvCfg.Args
			}
			report.Servers = append(report.Servers, entry)
		}
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return "", fmt.Errorf("marshal servers report: %w", err)
		}
		return string(raw), runErr
	}

	var out strings.Builder
	out.WriteString(formatServerStatuses(statuses, cfgByName))

	if *toolsFlag {
		out.WriteString("\n\n")
		if *noConnectFlag {
			out.WriteString("Tool discovery skipped (--no-connect).")
		} else if len(discoveredTools) == 0 {
			out.WriteString("No MCP tools discovered.")
		} else {
			fmt.Fprintf(&out, "Discovered Tools (%d):\n", len(discoveredTools))
			for i, tool := range discoveredTools {
				if i > 0 {
					out.WriteByte('\n')
				}
				if desc := strings.TrimSpace(tool.Description); desc != "" {
					fmt.Fprintf(&out, "- %s: %s", tool.QualifiedName, desc)
				} else {
					fmt.Fprintf(&out, "- %s", tool.QualifiedName)
				}
			}
		}
	}

	return out.String(), runErr
}

func staticServerStatuses(servers []config.MCPServerConfig) []mcphub.ServerStatus {
	statuses := make([]mcphub.ServerStatus, 0, len(servers))
	for _, srv := range servers {
		state := mcphub.StateDisconnected
		if !srv.Enabled {
			state = mcphub.StateDisabled
		}
		statuses = append(statuses, mcphub.ServerStatus{
			Name:      srv.Name,
			Transport: srv.Transport,
			State:     state,
		})
	}
	slices.SortFunc(statuses, func(a, b mcphub.ServerStatus) int {
		return strings.Compare(a.Name, b.Name)
	})
	return statuses
}

func formatServerStatuses(statuses []mcphub.ServerStatus, cfgByName map[string]config.MCPServerConfig) string {
	if len(statuses) == 0 {
		return "No MCP servers configured."
	}

	var b strings.Builder
	fmt.Fprintf(&b, "MCP Servers (%d):", len(statuses))
	for _, st := range statuses {
		b.WriteByte('\n')
		fmt.Fprintf(&b, "- %s [%s] (transport: %s, tools: %d", st.Name, st.State, st.Transport, st.ToolCount)
		if srvCfg, ok := cfgByName[st.Name]; ok && srvCfg.Command != "" {
			cmdDisplay := srvCfg.Command
			if len(srvCfg.Args) > 0 {
				cmdDisplay += " " + strings.Join(srvCfg.Args, " ")
			}
			fmt.Fprintf(&b, ", command: %s", cmdDisplay)
		}
		b.WriteByte(')')
		if st.LastError != "" {
			fmt.Fprintf(&b, "\n  error: %s", st.LastError)
		}
	}
	return b.String()
}
