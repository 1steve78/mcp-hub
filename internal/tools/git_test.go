package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/security"
)

func newGitTestWorkspace(t *testing.T) (*security.Workspace, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	root := t.TempDir()
	runGitFixtureCommand(t, root, "init", "-q")
	runGitFixtureCommand(t, root, "config", "user.email", "test@example.invalid")
	runGitFixtureCommand(t, root, "config", "user.name", "Workspace Test")
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitFixtureCommand(t, root, "add", "tracked.txt")
	runGitFixtureCommand(t, root, "commit", "-q", "-m", "initial")

	ws, err := security.NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace(%q): %v", root, err)
	}
	return ws, root
}

func runGitFixtureCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
}

func gitToolArgs(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGitStatusReportsModifiedAndUntrackedFiles(t *testing.T) {
	ws, root := newGitTestWorkspace(t)
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := NewGitStatusTool(ws).Execute(context.Background(), nil)
	if result.IsError {
		t.Fatalf("git_status failed: %s", result.Content)
	}
	for _, expected := range []string{"working tree: modified", "Modified:\n  tracked.txt", "Untracked:\n  new.txt"} {
		if !strings.Contains(result.Content, expected) {
			t.Errorf("git_status output %q does not contain %q", result.Content, expected)
		}
	}
}

func TestGitDiffReportsStagedChangesAndRestrictsSensitivePaths(t *testing.T) {
	ws, root := newGitTestWorkspace(t)
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitFixtureCommand(t, root, "add", "tracked.txt")

	tool := NewGitDiffTool(ws)
	result := tool.Execute(context.Background(), gitToolArgs(t, map[string]any{"staged": true, "path": "tracked.txt"}))
	if result.IsError {
		t.Fatalf("git_diff failed: %s", result.Content)
	}
	if !strings.Contains(result.Content, "-original") || !strings.Contains(result.Content, "+changed") {
		t.Fatalf("staged diff missing expected change: %q", result.Content)
	}

	result = tool.Execute(context.Background(), gitToolArgs(t, map[string]string{"path": ".env"}))
	if !result.IsError || !strings.Contains(result.Content, "sensitive file policy") {
		t.Fatalf("expected sensitive path to be denied, got %#v", result)
	}

	result = tool.Execute(context.Background(), gitToolArgs(t, map[string]string{"path": "../outside"}))
	if !result.IsError || !strings.Contains(result.Content, "escapes workspace root") {
		t.Fatalf("expected outside path to be denied, got %#v", result)
	}
}

func TestGitDiffReportsNoChanges(t *testing.T) {
	ws, _ := newGitTestWorkspace(t)
	result := NewGitDiffTool(ws).Execute(context.Background(), nil)
	if result.IsError || result.Content != "No unstaged changes" {
		t.Fatalf("unexpected no-change diff result: %#v", result)
	}
}
