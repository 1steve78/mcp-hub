package security

import (
	"context"
	"errors"
	"testing"
)

type approvalTestPrompter struct {
	decision ApprovalDecision
	requests int
}

func (p *approvalTestPrompter) PromptApproval(context.Context, ApprovalRequest) (ApprovalDecision, error) {
	p.requests++
	return p.decision, nil
}

func TestApprovalIsOneTimeAndBoundToInvocation(t *testing.T) {
	prompter := &approvalTestPrompter{decision: ApprovalAllow}
	manager := NewApprovalManager(prompter)

	workspace, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(workspace)

	req := ToolRequest{
		ToolName: "write_file",
		Args: map[string]any{
			"path":    "file.txt",
			"content": "hello",
		},
	}
	eval := policy.Evaluate(req)

	if err := manager.Authorize(context.Background(), "call-1", req, eval, workspace.Root()); err != nil {
		t.Fatalf("first authorization failed: %v", err)
	}

	if err := manager.Authorize(context.Background(), "call-1", req, eval, workspace.Root()); !errors.Is(err, ErrApprovalAlreadyUsed) {
		t.Fatalf("approval reuse error = %v, want %v", err, ErrApprovalAlreadyUsed)
	}
	if prompter.requests != 1 {
		t.Fatalf("prompt requests = %d, want 1", prompter.requests)
	}
}

func TestApprovalRejectsChangedArguments(t *testing.T) {
	prompter := &approvalTestPrompter{decision: ApprovalAllow}
	manager := NewApprovalManager(prompter)

	workspace, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy(workspace)

	originalReq := ToolRequest{
		ToolName: "write_file",
		Args: map[string]any{
			"path":    "file.txt",
			"content": "hello",
		},
	}
	eval := policy.Evaluate(originalReq)
	receipt, err := manager.RequestApproval(context.Background(), ApprovalRequest{
		CallID:    "call-change",
		ToolName:  originalReq.ToolName,
		Category:  eval.Category,
		RiskLevel: RiskMedium,
		Workspace: workspace.Root(),
		Args:      eval.SanitizedArgs,
	})
	if err != nil {
		t.Fatal(err)
	}

	changedArgs := map[string]any{
		"path":    "different.txt",
		"content": "changed",
	}
	err = manager.VerifyAndConsume(receipt.CallID, originalReq.ToolName, workspace.Root(), changedArgs)
	if !errors.Is(err, ErrApprovalMismatch) {
		t.Fatalf("changed arguments error = %v, want %v", err, ErrApprovalMismatch)
	}
}
