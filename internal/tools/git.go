package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/1steve78/mcp-hub/internal/security"
)

const (
	maxGitOutputBytes = 256 * 1024
	gitCommandTimeout = 10 * time.Second
)

func runGitCommand(ctx context.Context, ws *security.Workspace, args ...string) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", fmt.Errorf("git is not installed or not found in PATH")
	}

	cmdCtx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()

	fullArgs := append([]string{"--no-optional-locks"}, args...)
	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	cmd.Dir = ws.Root()

	cmd.Env = []string{
		"PATH=" + getSystemPath(),
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	}

	var stdout, stderr cappedBuffer
	stdout.limit = maxGitOutputBytes
	stderr.limit = 16 * 1024
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if cmdCtx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("git command timed out after %s", gitCommandTimeout)
	}

	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if strings.Contains(errMsg, "not a git repository") {
			return "", fmt.Errorf("workspace is not a git repository")
		}
		if errMsg != "" {
			return "", fmt.Errorf("git %s failed: %s", args[0], errMsg)
		}

		return "", fmt.Errorf("git %s failed: %w", args[0], err)
	}

	out := stdout.String()
	if stdout.truncated {
		out += "\n\n[Output truncated at 256 kb. Narrow your diff or inspect specific files .]"
	}
	return out, nil

}

// A. git_status

type GitStatusTool struct {
	ws *security.Workspace
}

func NewGitStatusTool(ws *security.Workspace) *GitStatusTool {
	return &GitStatusTool{ws: ws}
}

func (t *GitStatusTool) Name() string {
	return "git_status"
}

func (t *GitStatusTool) Description() string {
	return "Inspect the current Git branch, modified files, and untracked files in the workspace."
}

func (t *GitStatusTool) Schema() ParametersSchema {
	return NewObjectSchema(nil)
}

func (t *GitStatusTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	raw, err := runGitCommand(ctx, t.ws, "status", "--porcelain=v1", "-b", "--untracked-files=all")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}

	return Result{Content: formatGitStatus(raw)}
}

func formatGitStatus(porcelain string) string {
	lines := strings.Split(strings.TrimRight(porcelain, "\r\n"), "\n")

	branch := "unknown"
	var modified []string
	var untracked []string

	for _, line := range lines {
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "##") {
			header := strings.TrimPrefix(line, "##")
			if idx := strings.Index(header, "..."); idx != -1 {
				branch = header[:idx]
			} else if strings.HasPrefix(header, "No commits yet on") {
				branch = strings.TrimPrefix(header, "No commits yet on ") + " (unborn)"
			} else {
				branch = header
			}
			continue

		}

		if len(line) < 4 {
			continue
		}

		statusCode := line[:2]
		filePath := line[3:]

		if statusCode == "??" {
			untracked = append(untracked, filePath)
		} else {
			modified = append(modified, filePath)
		}
	}

	treeState := "clean"
	if len(modified) > 0 || len(untracked) > 0 {
		treeState = "modified"
	}

	var out strings.Builder
	fmt.Fprintf(&out, "Branch : %s\n", branch)
	fmt.Fprintf(&out, "working tree: %s\n", treeState)

	if len(modified) > 0 {
		out.WriteString("\nModified:\n")
		for _, f := range modified {
			fmt.Fprintf(&out, "  %s\n", f)
		}
	}

	if len(untracked) > 0 {
		out.WriteString("\nUntracked:\n")
		for _, f := range untracked {
			fmt.Fprintf(&out, "  %s\n", f)
		}
	}

	return strings.TrimSuffix(out.String(), "\n")
}

//B . git_diff

type GitDiffTool struct {
	ws *security.Workspace
}

func NewGitDiffTool(ws *security.Workspace) *GitDiffTool {
	return &GitDiffTool{ws: ws}
}

func (t *GitDiffTool) Name() string {
	return "git_diff"
}

func (t *GitDiffTool) Description() string {
	return "Show bounded Git diff output for unstaged or staged changes in the workspace."
}

func (t *GitDiffTool) Schema() ParametersSchema {
	return NewObjectSchema(map[string]Property{
		"path": {
			Type:        "string",
			Description: "Optional relative path to restrict the diff to a specific file or directory.",
		},
		"staged": {
			Type:        "boolean",
			Description: "If true, inspect staged changes (--cached) instead of unstaged working tree changes.",
		},
	})
}

type gitDiffArgs struct {
	Path   string `json:"path"`
	Staged bool   `json:"staged"`
}

func (t *GitDiffTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	var args gitDiffArgs
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: fmt.Sprintf("invalid arguments: %v", err), IsError: true}
		}
	}

	gitArgs := []string{"diff", "--no-color", "--no-ext-diff"}
	if args.Staged {
		gitArgs = append(gitArgs, "--cached")
	}

	reqPath := strings.TrimSpace(args.Path)
	if reqPath != "" {
		if IsSensitive(reqPath) {
			return Result{Content: fmt.Sprintf("access denied: %q matches sensitive file policy", reqPath), IsError: true}
		}

		resolved, err := t.ws.Resolve(reqPath)
		if err != nil {
			return Result{Content: err.Error(), IsError: true}
		}

		if IsSensitive(resolved) {
			return Result{Content: "access denied: resolved path matches sensitive file policy", IsError: true}
		}

		relPath, err := filepath.Rel(t.ws.Root(), resolved)
		if err != nil {
			return Result{Content: fmt.Sprintf("failed to compute workspace-relative path: %v", err), IsError: true}
		}

		gitArgs = append(gitArgs, "--", relPath)
	}

	diffOut, err := runGitCommand(ctx, t.ws, gitArgs...)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}

	if strings.TrimSpace(diffOut) == "" {
		if args.Staged {
			return Result{Content: "No staged changes"}
		}
		return Result{Content: "No unstaged changes"}
	}
	return Result{Content: strings.TrimSuffix(diffOut, "\n")}
}

// Helpers

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}

func getSystemPath() string {
	if p, ok := lookupEnv("PATH"); ok {
		return p
	}
	return "/usr/local/bin:/usr/bin:/bin"
}

var lookupEnv = func(key string) (string, bool) {
	return os.LookupEnv(key)
}
