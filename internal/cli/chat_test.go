package cli

import (
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/config"
	"github.com/1steve78/mcp-hub/internal/ollama"
)

func TestResolveDefaultModel(t *testing.T) {
	models := []ollama.Model{
		{Name: "llama3.2:latest"},
		{Name: "qwen3:1.7b"},
	}

	tests := []struct {
		name       string
		configured string
		models     []ollama.Model
		want       string
		wantErr    string
	}{
		{
			name:       "configured model is installed",
			configured: "qwen3:1.7b",
			models:     models,
			want:       "qwen3:1.7b",
		},
		{
			name:       "configured model is unavailable",
			configured: "missing-model",
			models:     models,
			want:       "llama3.2:latest",
		},
		{
			name:       "no models are installed",
			configured: "qwen3:1.7b",
			wantErr:    "no Ollama models are installed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDefaultModel(tc.configured, tc.models)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveDefaultModel returned error: %v", err)
			}
			if got != tc.want {
				t.Errorf("expected model %q, got %q", tc.want, got)
			}
		})
	}
}

func TestAgentClearResetsHistory(t *testing.T) {
	client := ollama.NewClient(config.OllamaConfig{
		BaseURL:        "http://localhost:11434",
		DefaultModel:   "test-model",
		TimeoutSeconds: 1,
	})
	executor, err := newAgent(client, config.OllamaConfig{})
	if err != nil {
		t.Fatalf("newAgent returned error: %v", err)
	}

	history := executor.History()
	if len(history) != 1 {
		t.Fatalf("expected 1 system message, got %d", len(history))
	}
	if history[0].Role != ollama.RoleSystem {
		t.Errorf("expected system role, got %q", history[0].Role)
	}

	executor.Clear()
	history = executor.History()
	if len(history) != 1 {
		t.Fatalf("expected clear to restore 1 system message, got %d", len(history))
	}
}
