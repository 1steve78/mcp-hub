package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/security"
)

func newFilesystemTestWorkspace(t *testing.T) (*security.Workspace, string) {
	t.Helper()
	root := t.TempDir()
	ws, err := security.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace(%q): %v", root, err)
	}
	return ws, root
}

func writeTestFile(t *testing.T, path string, contents []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func toolArgs(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestListFilesListsWorkspaceEntries(t *testing.T) {
	ws, root := newFilesystemTestWorkspace(t)
	writeTestFile(t, filepath.Join(root, "alpha.txt"), []byte("alpha"))
	writeTestFile(t, filepath.Join(root, "nested", "beta.txt"), []byte("beta"))

	result := NewListFilesTool(ws).Execute(context.Background(), toolArgs(t, map[string]string{"path": "."}))
	if result.IsError {
		t.Fatalf("list_files failed: %s", result.Content)
	}
	if result.Content != "alpha.txt\nnested/" {
		t.Fatalf("unexpected listing: %q", result.Content)
	}
}

func TestReadFileEnforcesSensitiveAndSizeLimits(t *testing.T) {
	ws, root := newFilesystemTestWorkspace(t)
	writeTestFile(t, filepath.Join(root, "ordinary.txt"), []byte("readable"))
	writeTestFile(t, filepath.Join(root, ".env"), []byte("SECRET=value"))
	writeTestFile(t, filepath.Join(root, "large.txt"), make([]byte, maxReadBytes+1))

	tool := NewReadFileTool(ws)
	tests := []struct {
		name       string
		path       string
		want       string
		wantErr    bool
		errContain string
	}{
		{name: "reads text", path: "ordinary.txt", want: "readable"},
		{name: "denies sensitive file", path: ".env", wantErr: true, errContain: "sensitive file policy"},
		{name: "limits large file", path: "large.txt", wantErr: true, errContain: "maximum read size"},
		{name: "rejects traversal", path: "../outside.txt", wantErr: true, errContain: "escapes workspace root"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := tool.Execute(context.Background(), toolArgs(t, map[string]string{"path": tc.path}))
			if result.IsError != tc.wantErr {
				t.Fatalf("IsError = %v, want %v; content: %q", result.IsError, tc.wantErr, result.Content)
			}
			if !tc.wantErr && result.Content != tc.want {
				t.Fatalf("content = %q, want %q", result.Content, tc.want)
			}
			if tc.errContain != "" && !strings.Contains(result.Content, tc.errContain) {
				t.Fatalf("error %q does not contain %q", result.Content, tc.errContain)
			}
		})
	}
}

func TestSearchFilesMatchesLiteralTextAndSkipsSensitiveFiles(t *testing.T) {
	ws, root := newFilesystemTestWorkspace(t)
	writeTestFile(t, filepath.Join(root, "src", "main.go"), []byte("value = a.b\nvalue = axb\n"))
	writeTestFile(t, filepath.Join(root, ".env"), []byte("value = a.b\n"))
	writeTestFile(t, filepath.Join(root, "vendor", "dep.go"), []byte("value = a.b\n"))

	result := NewSearchFilesTool(ws).Execute(context.Background(), toolArgs(t, map[string]string{"query": "a.b"}))
	if result.IsError {
		t.Fatalf("search_files failed: %s", result.Content)
	}
	if result.Content != "src/main.go:1\nvalue = a.b" {
		t.Fatalf("unexpected search results: %q", result.Content)
	}
}
