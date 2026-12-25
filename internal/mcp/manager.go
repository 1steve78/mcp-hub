package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

type Manager struct {
	clients  map[string]*Client
	tools    map[string]Tool
	statuses map[string]*ServerStatus
	mu       sync.RWMutex
}

func NewManager() *Manager {
	return &Manager{
		clients:  make(map[string]*Client),
		tools:    make(map[string]Tool),
		statuses: make(map[string]*ServerStatus),
	}
}

func (m *Manager) ConnectAll(ctx context.Context, configs []ServerConfig) error {
	var errs []error
	for _, cfg := range configs {
		if !cfg.Enabled {
			m.mu.Lock()
			m.statuses[cfg.Name] = &ServerStatus{
				Name:      cfg.Name,
				Transport: cfg.Transport,
				State:     StateDisabled,
				ToolCount: 0,
			}
			m.mu.Unlock()
			continue
		}
		if err := m.AddServer(ctx, cfg); err != nil {
			errs = append(errs, fmt.Errorf("server %q : %w", cfg.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) AddServer(ctx context.Context, cfg ServerConfig) error {
	if strings.TrimSpace(cfg.Name) == "" {
		return fmt.Errorf("server config must have a non-empty Name")
	}
	if !cfg.Enabled {
		m.mu.Lock()
		m.statuses[cfg.Name] = &ServerStatus{
			Name:      cfg.Name,
			Transport: cfg.Transport,
			State:     StateDisabled,
		}
		m.mu.Unlock()
		return fmt.Errorf("server %q is disabled", cfg.Name)
	}
	if strings.Contains(cfg.Name, ".") {
		err := fmt.Errorf("server name %q cannot contain '.'", cfg.Name)
		m.recordFailure(cfg.Name, cfg.Transport, err)
		return err
	}

	m.mu.Lock()
	if _, exists := m.clients[cfg.Name]; exists {
		m.mu.Unlock()
		return fmt.Errorf("server %q is already registered", cfg.Name)
	}
	if status, exists := m.statuses[cfg.Name]; exists && status.State == StateConnecting {
		m.mu.Unlock()
		return fmt.Errorf("server %q is already connecting", cfg.Name)
	}
	m.statuses[cfg.Name] = &ServerStatus{
		Name:      cfg.Name,
		Transport: cfg.Transport,
		State:     StateConnecting,
	}
	m.mu.Unlock()

	client := NewClient(cfg)
	if err := client.Connect(ctx); err != nil {
		_ = client.Close()
		m.recordFailure(cfg.Name, cfg.Transport, err)
		return err
	}

	discovered, err := client.ListTools(ctx)
	if err != nil {
		_ = client.Close()
		m.recordFailure(cfg.Name, cfg.Transport, fmt.Errorf("initial tool discovery failed: %w", err))
		return err
	}

	m.mu.Lock()
	if _, exists := m.clients[cfg.Name]; exists {
		m.mu.Unlock()
		_ = client.Close()
		return fmt.Errorf("server %q was registered concurrently", cfg.Name)
	}
	if status, exists := m.statuses[cfg.Name]; !exists || status.State != StateConnecting {
		m.mu.Unlock()
		_ = client.Close()
		return fmt.Errorf("server %q connection was cancelled", cfg.Name)
	}

	if err := validateDiscoveredTools(cfg.Name, discovered, m.tools); err != nil {
		m.mu.Unlock()
		_ = client.Close()
		m.recordFailure(cfg.Name, cfg.Transport, err)
		return err
	}

	m.clients[cfg.Name] = client
	for _, tool := range discovered {
		m.tools[tool.QualifiedName] = tool
	}
	m.statuses[cfg.Name] = &ServerStatus{
		Name:      cfg.Name,
		Transport: cfg.Transport,
		State:     StateConnected,
		ToolCount: len(discovered),
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) recordFailure(serverName, transport string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordFailureLocked(serverName, transport, err)
}

func (m *Manager) recordFailureLocked(serverName, transport string, err error) {
	for qualifiedName, tool := range m.tools {
		if tool.ServerName == serverName {
			delete(m.tools, qualifiedName)
		}
	}

	st, ok := m.statuses[serverName]
	if !ok {
		st = &ServerStatus{Name: serverName, Transport: transport}
		m.statuses[serverName] = st
	}
	st.State = StateFailed
	st.ToolCount = 0
	st.LastError = err.Error()
}

func validateDiscoveredTools(serverName string, discovered []Tool, current map[string]Tool) error {
	seen := make(map[string]struct{}, len(discovered))
	for _, tool := range discovered {
		if tool.ServerName != serverName || tool.QualifiedName != FormatQualifiedName(serverName, tool.Name) {
			return fmt.Errorf("invalid tool namespace %q for server %q", tool.QualifiedName, serverName)
		}
		if _, exists := seen[tool.QualifiedName]; exists {
			return fmt.Errorf("duplicate qualified tool name %q", tool.QualifiedName)
		}
		seen[tool.QualifiedName] = struct{}{}
		if existing, exists := current[tool.QualifiedName]; exists && existing.ServerName != serverName {
			return fmt.Errorf("duplicate qualified tool name %q", tool.QualifiedName)
		}
	}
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
	servers := m.ListServers()

	var allTools []Tool
	var errs []error

	for _, serverName := range servers {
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

func (m *Manager) CloseServer(serverName string) error {
	m.mu.Lock()
	client, connected := m.clients[serverName]
	status, known := m.statuses[serverName]
	if !known {
		m.mu.Unlock()
		return fmt.Errorf("unknown MCP server %q", serverName)
	}
	if connected {
		delete(m.clients, serverName)
		for qualifiedName, tool := range m.tools {
			if tool.ServerName == serverName {
				delete(m.tools, qualifiedName)
			}
		}
		status.State = StateDisconnected
		status.ToolCount = 0
		status.LastError = ""
	}
	m.mu.Unlock()

	if connected {
		return client.Close()
	}
	return nil
}

func (m *Manager) CloseAll() error {
	m.mu.Lock()
	snapshot := m.clients
	m.clients = make(map[string]*Client)
	m.tools = make(map[string]Tool)
	for name, st := range m.statuses {
		if _, wasConnected := snapshot[name]; wasConnected {
			st.State = StateDisconnected
			st.ToolCount = 0
			st.LastError = ""
		}
	}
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
		m.recordFailure(serverName, "", err)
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
	if err := validateDiscoveredTools(serverName, tools, m.tools); err != nil {
		m.recordFailureLocked(serverName, "", err)
		return nil, err
	}
	for qualifiedName, tool := range m.tools {
		if tool.ServerName == serverName {
			delete(m.tools, qualifiedName)
		}
	}
	for _, tool := range tools {
		m.tools[tool.QualifiedName] = tool
	}
	if status, ok := m.statuses[serverName]; ok {
		status.State = StateConnected
		status.ToolCount = len(tools)
		status.LastError = ""
	}

	return tools, nil
}

func (m *Manager) ServerStatuses() []ServerStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()

	list := make([]ServerStatus, 0, len(m.statuses))
	for _, st := range m.statuses {
		list = append(list, *st)
	}
	slices.SortFunc(list, func(a, b ServerStatus) int {
		return strings.Compare(a.Name, b.Name)
	})

	return list
}

func (m *Manager) CachedTools() []Tool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	list := make([]Tool, 0, len(m.tools))
	for _, t := range m.tools {
		list = append(list, t)
	}
	slices.SortFunc(list, func(a, b Tool) int {
		return strings.Compare(a.QualifiedName, b.QualifiedName)
	})
	return list
}
