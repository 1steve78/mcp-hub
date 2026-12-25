package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type stubTool struct {
	name string
}

func (s *stubTool) Name() string             { return s.name }
func (s *stubTool) Description() string      { return "stub" }
func (s *stubTool) Schema() ParametersSchema { return NewObjectSchema(nil) }
func (s *stubTool) Execute(context.Context, json.RawMessage) Result {
	return Result{Content: s.name}
}

func TestRegistrySyncMatchingReplacesOnlyMatchingTools(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(&stubTool{name: "get_time"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&stubTool{name: "srv.old"}); err != nil {
		t.Fatal(err)
	}

	isMCP := func(name string) bool { return strings.Contains(name, ".") }

	if err := reg.SyncMatching(isMCP, []Tool{&stubTool{name: "srv.new"}}); err != nil {
		t.Fatalf("SyncMatching() error = %v", err)
	}

	if _, err := reg.Get("get_time"); err != nil {
		t.Errorf("non-matching tool get_time was removed: %v", err)
	}
	if _, err := reg.Get("srv.old"); err == nil {
		t.Error("stale matching tool srv.old remained in registry")
	}
	if _, err := reg.Get("srv.new"); err != nil {
		t.Errorf("replacement tool srv.new missing: %v", err)
	}

	// Empty replacement clears matching tools while preserving built-ins.
	if err := reg.SyncMatching(isMCP, nil); err != nil {
		t.Fatalf("SyncMatching(nil) error = %v", err)
	}
	if defs := reg.Definitions(); len(defs) != 1 || defs[0].Function.Name != "get_time" {
		t.Fatalf("Definitions() after clearing MCP tools = %#v, want only get_time", defs)
	}
}

func TestRegistrySyncMatchingRejectsInvalidInputsWithoutMutating(t *testing.T) {
	reg := NewRegistry()
	if err := reg.Register(&stubTool{name: "srv.keep"}); err != nil {
		t.Fatal(err)
	}

	isMCP := func(name string) bool { return strings.Contains(name, ".") }

	if err := reg.SyncMatching(nil, nil); err == nil {
		t.Fatal("SyncMatching(nil predicate) error = nil")
	}
	if err := reg.SyncMatching(isMCP, []Tool{&stubTool{name: "builtin"}}); err == nil {
		t.Fatal("SyncMatching(non-matching tool) error = nil")
	}
	if err := reg.SyncMatching(isMCP, []Tool{
		&stubTool{name: "srv.dup"},
		&stubTool{name: "srv.dup"},
	}); err == nil {
		t.Fatal("SyncMatching(duplicate tool) error = nil")
	}

	if _, err := reg.Get("srv.keep"); err != nil {
		t.Fatalf("existing tool srv.keep lost after failed SyncMatching: %v", err)
	}
}
