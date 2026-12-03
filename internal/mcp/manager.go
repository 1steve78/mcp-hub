package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

type Manager struct {
	clients map[string]*Client
	tools   map[string]Tool
	mu      sync.RWMutex
}

func NewManager() *Manager {
	return &Manager{
		clients: make(map[string]*Client),
		tools:   make(map[string]Tool),
	}
}

func (m *Manager) ConnectAll(ctx context.Context, configs []ServerConfig) error {
	var errs []error
	for _, cfg := range configs {
		if !cfg.Enabled {
			continue
		}
		if err := m.AddServer(ctx, cfg); err != nil {
			errs = append(errs, fmt.Errorf("server %q : %w", cfg.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) AddServer(ctx context.Context, cfg ServerConfig) error {
	if !cfg.Enabled {
		return fmt.Errorf("server %q is disabled", cfg.Name)
	}

	if cfg.Name == "" {
		return fmt.Errorf("server config must have a non-empty Name")
	}

	m.mu.Lock()
	if _, exists := m.clients[cfg.Name]; exists {
		m.mu.Unlock()
		return fmt.Errorf("server %q is already registered", cfg.Name)
	}
	m.mu.Unlock()

	client := NewClient(cfg)
	if err := client.Connect(ctx); err != nil {
		_ = client.Close()
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.clients[cfg.Name]; exists {
		_ = client.Close()
		return fmt.Errorf("server %q was registered concurrently", cfg.Name)
	}

	m.clients[cfg.Name] = client
	return nil
}

func (m *Manager) GetClient(serverName string) (*Client, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	client, ok := m.clients[serverName]
	if !ok {
		return nil, fmt.Errorf("unknown MCP server %q", serverName)
	}
	return client, nil
}

func (m *Manager) ListAllTools(ctx context.Context) ([]Tool, error) {
	var allTools []Tool
	var errs []error

	for _, serverName := range m.ListServers() {
		tools, err := m.DiscoverTools(ctx, serverName)
		if err != nil {
			errs = append(errs, fmt.Errorf("discover tools from %q: %w", serverName, err))
			continue
		}
		allTools = append(allTools, tools...)
	}
	if len(errs) > 0 {
		return allTools, errors.Join(errs...)
	}
	return allTools, nil
}

func (m *Manager) CallTool(ctx context.Context, qualifiedToolName string, args map[string]any) (*ToolResult, error) {
	serverName, toolName, err := ParseQualifiedName(qualifiedToolName)
	if err != nil {
		return nil, err
	}

	client, err := m.GetClient(serverName)
	if err != nil {
		return nil, err
	}

	return client.CallTool(ctx, toolName, args)
}

func (m *Manager) CloseAll() error {
	m.mu.Lock()
	snapshot := m.clients
	m.clients = make(map[string]*Client)
	m.tools = make(map[string]Tool)
	m.mu.Unlock()

	var errs []error
	for _, client := range snapshot {
		if err := client.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

func (m *Manager) ListServers() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	names := make([]string, 0, len(m.clients))
	for name := range m.clients {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (m *Manager) DiscoverTools(ctx context.Context, serverName string) ([]Tool, error) {
	client, err := m.GetClient(serverName)
	if err != nil {
		return nil, err
	}

	tools, err := client.ListTools(ctx)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if current, ok := m.clients[serverName]; !ok || current != client {
		return nil, fmt.Errorf("server %q was disconnected during tool discovery", serverName)
	}
	if m.tools == nil {
		m.tools = make(map[string]Tool)
	}
	for qualifiedName, tool := range m.tools {
		if tool.ServerName == serverName {
			delete(m.tools, qualifiedName)
		}
	}
	for _, tool := range tools {
		m.tools[tool.QualifiedName] = tool
	}

	return tools, nil
}
