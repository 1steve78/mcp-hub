package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/1steve78/mcp-hub/internal/security"
)

func TestTerminalPrompterDeniesOnEOF(t *testing.T) {
	var output bytes.Buffer
	prompter := NewTerminalPrompter(strings.NewReader(""), &output)

	decision, err := prompter.PromptApproval(context.Background(), security.ApprovalRequest{
		CallID:   "write-1",
		ToolName: "write_file",
		Category: security.PermWrite,
	})

	if err != nil {
		t.Fatalf("PromptApproval returned unexpected error: %v", err)
	}
	if decision != security.ApprovalDeny {
		t.Fatalf("decision = %q, want %q", decision, security.ApprovalDeny)
	}
	if !strings.Contains(output.String(), "EOF received. Denying operation") {
		t.Fatalf("EOF denial message missing from output: %q", output.String())
	}
}

func TestTerminalPrompterRetriesInvalidInputAndAllows(t *testing.T) {
	var output bytes.Buffer
	prompter := NewTerminalPrompter(strings.NewReader("maybe\na\n"), &output)

	decision, err := prompter.PromptApproval(context.Background(), security.ApprovalRequest{
		CallID:    "write-2",
		ToolName:  "write_file",
		Category:  security.PermWrite,
		RiskLevel: security.RiskMedium,
		Workspace: t.TempDir(),
		Args: map[string]any{
			"file":    "notes.txt",
			"content": "hello world",
		},
	})

	if err != nil {
		t.Fatalf("PromptApproval error = %v", err)
	}
	if decision != security.ApprovalAllow {
		t.Fatalf("decision = %q, want %q", decision, security.ApprovalAllow)
	}

	rendered := output.String()
	if !strings.Contains(rendered, `Invalid input "maybe"`) {
		t.Errorf("expected retry warning in output: %q", rendered)
	}
	if !strings.Contains(rendered, "Resource:  notes.txt") {
		t.Errorf("expected Resource line in output: %q", rendered)
	}
	if strings.Contains(rendered, "Arg [file]:") {
		t.Errorf("file arg was duplicated in extra args: %q", rendered)
	}
	if !strings.Contains(rendered, "Arg [content]: <11 bytes>") {
		t.Errorf("expected redacted byte count for content arg: %q", rendered)
	}
}

func TestTerminalPrompterHandlesUTF8BoxAlignment(t *testing.T) {
	var output bytes.Buffer
	prompter := NewTerminalPrompter(strings.NewReader("d\n"), &output)

	decision, err := prompter.PromptApproval(context.Background(), security.ApprovalRequest{
		CallID:    "mcp-1",
		ToolName:  "remote.tool",
		Category:  security.PermMCP,
		RiskLevel: security.RiskHigh,
		Args: map[string]any{
			"command": "echo — café 🚀 " + strings.Repeat("x", 60),
		},
	})

	if err != nil {
		t.Fatalf("PromptApproval error = %v", err)
	}
	if decision != security.ApprovalDeny {
		t.Fatalf("decision = %q, want %q", decision, security.ApprovalDeny)
	}
	if strings.Contains(output.String(), "Arg [command]:") {
		t.Errorf("command arg was duplicated in extra args: %q", output.String())
	}
	if !strings.Contains(output.String(), "...") {
		t.Errorf("expected truncated ellipsis for long resource line: %q", output.String())
	}
}
