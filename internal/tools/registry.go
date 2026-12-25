package tools

import (
	"fmt"
	"sort"
	"sync"
)

type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

func (r *Registry) Register(t Tool) error {
	if t == nil {
		return fmt.Errorf("cannot register nil tool")
	}
	name := t.Name()
	if name == "" {
		return fmt.Errorf("cannot register tool with empty name")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.tools[name]; exists {
		return fmt.Errorf("tool %q is already registered", name)
	}

	r.tools[name] = t
	return nil
}

// SyncMatching atomically replaces every registered tool whose name satisfies match
// with the provided replacements, leaving all non-matching tools untouched.
func (r *Registry) SyncMatching(match func(name string) bool, replacements []Tool) error {
	if match == nil {
		return fmt.Errorf("match predicate cannot be nil")
	}

	next := make(map[string]Tool, len(replacements))
	for _, t := range replacements {
		if t == nil {
			return fmt.Errorf("cannot register nil tool")
		}
		name := t.Name()
		if name == "" {
			return fmt.Errorf("cannot register tool with empty name")
		}
		if !match(name) {
			return fmt.Errorf("replacement tool %q does not satisfy match predicate", name)
		}
		if _, dup := next[name]; dup {
			return fmt.Errorf("duplicate replacement tool %q", name)
		}
		next[name] = t
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for name := range next {
		if _, exists := r.tools[name]; exists && !match(name) {
			return fmt.Errorf("tool %q conflicts with existing non-matching tool", name)
		}
	}

	for name := range r.tools {
		if match(name) {
			delete(r.tools, name)
		}
	}
	for name, t := range next {
		r.tools[name] = t
	}
	return nil
}

func (r *Registry) Definitions() []ToolDefinition {
	r.mu.RLock()
	defer r.mu.RUnlock()

	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)

	defs := make([]ToolDefinition, 0, len(names))
	for _, name := range names {
		defs = append(defs, ToDefinition(r.tools[name]))
	}

	return defs
}

func (r *Registry) Get(name string) (Tool, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	t, ok := r.tools[name]
	if !ok {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	return t, nil
}
