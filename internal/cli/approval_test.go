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
