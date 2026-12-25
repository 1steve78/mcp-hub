package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultHealthCheckInterval = 15 * time.Second
	defaultHealthCheckTimeout  = 5 * time.Second
	defaultInitialBackoff      = 2 * time.Second
	defaultMaxBackoff          = 60 * time.Second
)

// HealthCheckConfig configures periodic MCP server health checks and auto-reconnect.
type HealthCheckConfig struct {
	Interval       time.Duration
	Timeout        time.Duration
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
	OnToolsChanged func([]Tool)
}

type serverBackoff struct {
	consecutiveFailures int
	nextRetry           time.Time
}

type monitorHandle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type Manager struct {
	clients   map[string]*Client
	tools     map[string]Tool
	statuses  map[string]*ServerStatus
	configs   map[string]ServerConfig
	backoff   map[string]serverBackoff
	healthCfg HealthCheckConfig
	monitorMu sync.Mutex
	monitor   *monitorHandle
	mu        sync.RWMutex
}

func NewManager() *Manager {
	return &Manager{
		clients:   make(map[string]*Client),
		tools:     make(map[string]Tool),
		statuses:  make(map[string]*ServerStatus),
		configs:   make(map[string]ServerConfig),
		backoff:   make(map[string]serverBackoff),
		healthCfg: normalizeHealthCheckConfig(HealthCheckConfig{}),
	}
}

func normalizeHealthCheckConfig(cfg HealthCheckConfig) HealthCheckConfig {
	if cfg.Interval <= 0 {
		cfg.Interval = defaultHealthCheckInterval
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultHealthCheckTimeout
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = defaultInitialBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	if cfg.MaxBackoff < cfg.InitialBackoff {
		cfg.MaxBackoff = cfg.InitialBackoff
	}
	return cfg
}

func computeBackoffDelay(failures int, initial, max time.Duration) time.Duration {
	if failures <= 1 {
		return initial
	}
	delay := initial
	for i := 1; i < failures; i++ {
		if delay >= max {
			return max
		}
		if delay > max/2 {
			return max
		}
		delay *= 2
	}
	return delay
}

func (m *Manager) ConnectAll(ctx context.Context, configs []ServerConfig) error {
	var errs []error
	for _, cfg := range configs {
		if !cfg.Enabled {
			m.mu.Lock()
			if m.configs == nil {
				m.configs = make(map[string]ServerConfig)
			}
			m.configs[cfg.Name] = cfg
			delete(m.backoff, cfg.Name)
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
		if m.configs == nil {
			m.configs = make(map[string]ServerConfig)
		}
		m.configs[cfg.Name] = cfg
		delete(m.backoff, cfg.Name)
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
		m.mu.Lock()
		delete(m.configs, cfg.Name)
		evicted := m.recordFailureLocked(cfg.Name, cfg.Transport, err)
		m.mu.Unlock()
		if evicted != nil {
			_ = evicted.Close()
		}
		return err
	}

	m.mu.Lock()
	if m.configs == nil {
		m.configs = make(map[string]ServerConfig)
	}
	m.configs[cfg.Name] = cfg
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
	delete(m.backoff, cfg.Name)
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
	evicted := m.recordFailureLocked(serverName, transport, err)
	m.mu.Unlock()
	if evicted != nil {
		_ = evicted.Close()
	}
}

func (m *Manager) recordFailureLocked(serverName, transport string, err error) *Client {
	evicted := m.clients[serverName]
	delete(m.clients, serverName)

	for qualifiedName, tool := range m.tools {
		if tool.ServerName == serverName {
			delete(m.tools, qualifiedName)
		}
	}

	st, ok := m.statuses[serverName]
	if !ok {
		st = &ServerStatus{Name: serverName, Transport: transport}
		m.statuses[serverName] = st
	} else if st.Transport == "" && transport != "" {
		st.Transport = transport
	}
	st.State = StateFailed
	st.ToolCount = 0
	st.LastError = err.Error()

	if m.backoff == nil {
		m.backoff = make(map[string]serverBackoff)
	}
	healthCfg := normalizeHealthCheckConfig(m.healthCfg)
	entry := m.backoff[serverName]
	entry.consecutiveFailures++
	delay := computeBackoffDelay(entry.consecutiveFailures, healthCfg.InitialBackoff, healthCfg.MaxBackoff)
	entry.nextRetry = time.Now().Add(delay)
	m.backoff[serverName] = entry

	return evicted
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
	delete(m.backoff, serverName)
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
	m.StopHealthMonitor()

	m.mu.Lock()
	snapshot := m.clients
	m.clients = make(map[string]*Client)
	m.tools = make(map[string]Tool)
	m.backoff = make(map[string]serverBackoff)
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
	if current, ok := m.clients[serverName]; !ok || current != client {
		m.mu.Unlock()
		return nil, fmt.Errorf("server %q was disconnected during tool discovery", serverName)
	}
	if m.tools == nil {
		m.tools = make(map[string]Tool)
	}
	if err := validateDiscoveredTools(serverName, tools, m.tools); err != nil {
		evicted := m.recordFailureLocked(serverName, "", err)
		m.mu.Unlock()
		if evicted != nil {
			_ = evicted.Close()
		}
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
	m.mu.Unlock()

	return tools, nil
}

// StartHealthMonitor runs periodic background health checks on connected MCP
// servers and automatically attempts to reconnect failed enabled servers with
// exponential backoff until ctx is cancelled or StopHealthMonitor / CloseAll is called.
func (m *Manager) StartHealthMonitor(ctx context.Context, cfg HealthCheckConfig) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := normalizeHealthCheckConfig(cfg)

	m.mu.Lock()
	m.healthCfg = normalized
	now := time.Now()
	for name, entry := range m.backoff {
		maxAllowed := now.Add(computeBackoffDelay(entry.consecutiveFailures, normalized.InitialBackoff, normalized.MaxBackoff))
		if entry.nextRetry.After(maxAllowed) {
			entry.nextRetry = maxAllowed
			m.backoff[name] = entry
		}
	}
	m.mu.Unlock()

	for {
		m.StopHealthMonitor()

		monitorCtx, cancel := context.WithCancel(ctx)
		handle := &monitorHandle{
			cancel: cancel,
			done:   make(chan struct{}),
		}

		m.monitorMu.Lock()
		if m.monitor != nil {
			m.monitorMu.Unlock()
			cancel()
			continue
		}
		m.monitor = handle
		m.monitorMu.Unlock()

		go func() {
			defer close(handle.done)
			ticker := time.NewTicker(normalized.Interval)
			defer ticker.Stop()

			for {
				select {
				case <-monitorCtx.Done():
					return
				case <-ticker.C:
					m.CheckHealth(monitorCtx)
				}
			}
		}()
		return
	}
}

// StopHealthMonitor stops any active background health monitor and waits for it to exit.
func (m *Manager) StopHealthMonitor() {
	m.monitorMu.Lock()
	handle := m.monitor
	m.monitor = nil
	m.monitorMu.Unlock()

	if handle != nil {
		handle.cancel()
		<-handle.done
	}
}

// CheckHealth pings all connected servers, marks unresponsive ones as Failed,
// and attempts to reconnect eligible Failed servers whose backoff window has elapsed.
// It reports whether any server connection membership changed.
func (m *Manager) CheckHealth(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false
	}

	type connectedTarget struct {
		name   string
		client *Client
	}

	now := time.Now()
	m.mu.RLock()
	healthCfg := normalizeHealthCheckConfig(m.healthCfg)
	connected := make([]connectedTarget, 0, len(m.clients))
	for name, client := range m.clients {
		connected = append(connected, connectedTarget{name: name, client: client})
	}
	var reconnect []ServerConfig
	for name, st := range m.statuses {
		if st.State != StateFailed {
			continue
		}
		cfg, ok := m.configs[name]
		if !ok || !cfg.Enabled {
			continue
		}
		if b, hasBackoff := m.backoff[name]; hasBackoff && b.nextRetry.After(now) {
			continue
		}
		reconnect = append(reconnect, cfg)
	}
	m.mu.RUnlock()

	var wg sync.WaitGroup
	var changedMu sync.Mutex
	changed := false
	markChanged := func() {
		changedMu.Lock()
		changed = true
		changedMu.Unlock()
	}

	for _, target := range connected {
		wg.Add(1)
		go func(t connectedTarget) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			pingCtx, cancel := context.WithTimeout(ctx, healthCfg.Timeout)
			err := t.client.Ping(pingCtx)
			cancel()
			if err == nil || ctx.Err() != nil {
				return
			}

			m.mu.Lock()
			current, ok := m.clients[t.name]
			if !ok || current != t.client {
				m.mu.Unlock()
				return
			}
			evicted := m.recordFailureLocked(t.name, "", err)
			m.mu.Unlock()
			if evicted != nil {
				_ = evicted.Close()
			}
			markChanged()
		}(target)
	}

	for _, cfg := range reconnect {
		wg.Add(1)
		go func(c ServerConfig) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			connCtx, cancel := context.WithTimeout(ctx, healthCfg.Timeout)
			err := m.AddServer(connCtx, c)
			cancel()
			if err == nil {
				markChanged()
			}
		}(cfg)
	}

	wg.Wait()

	if changed && healthCfg.OnToolsChanged != nil && ctx.Err() == nil {
		healthCfg.OnToolsChanged(m.CachedTools())
	}
	return changed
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
