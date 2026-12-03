package security

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	ErrApprovalDenied      = errors.New("operation denied by user")
	ErrNoApprovalPrompt    = errors.New("approval required but no interactive prompt handler configured")
	ErrInvalidDecision     = errors.New("invalid or unknown approval decision")
	ErrInvalidCallID       = errors.New("tool call ID is required for authorization")
	ErrApprovalMismatch    = errors.New("approval token does not match call ID or arguments")
	ErrApprovalAlreadyUsed = errors.New("one-time approval token has already been consumed")
	ErrApprovalNotFound    = errors.New("no valid approval found for this tool call")
)

type RiskLevel string

const (
	RiskLow    RiskLevel = "LOW"
	RiskMedium RiskLevel = "MEDIUM"
	RiskHigh   RiskLevel = "HIGH"
)

type ApprovalDecision string

const (
	ApprovalAllow ApprovalDecision = "ALLOW"
	ApprovalDeny  ApprovalDecision = "DENY"
)

type ApprovalRequest struct {
	CallID    string
	ToolName  string
	Category  PermissionCategory
	RiskLevel RiskLevel
	Workspace string
	Args      map[string]any
	Reason    string
}

type ApprovalReceipt struct {
	CallID    string
	PayloadFP string
	GrantedAt time.Time
	consumed  bool
}

type ApprovalPrompter interface {
	PromptApproval(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)
}

type ApprovalPromptFunc func(ctx context.Context, req ApprovalRequest) (bool, error)

type ApprovalManager struct {
	mu          sync.Mutex
	prompter    ApprovalPrompter
	receipts    map[string]*ApprovalReceipt // keyed by CallID
	usedCallIDs map[string]struct{}
}

func NewApprovalManager(prompter ApprovalPrompter) *ApprovalManager {
	return &ApprovalManager{
		prompter:    prompter,
		receipts:    make(map[string]*ApprovalReceipt),
		usedCallIDs: make(map[string]struct{}),
	}
}

func (m *ApprovalManager) Authorize(ctx context.Context, callID string, req ToolRequest, eval EvaluationResult, workspaceRoot string) error {
	switch eval.Decision {
	case DecisionAllow:
		return nil

	case DecisionDeny:
		return fmt.Errorf("policy denied execution: %s", eval.Reason)

	case DecisionRequireApproval:
		if callID == "" {
			return ErrInvalidCallID
		}

		argsToBind := eval.SanitizedArgs
		if argsToBind == nil {
			argsToBind = req.Args
		}

		receipt, err := m.RequestApproval(ctx, ApprovalRequest{
			CallID:    callID,
			ToolName:  req.ToolName,
			Category:  eval.Category,
			RiskLevel: mapCategoryToRisk(eval.Category),
			Workspace: workspaceRoot,
			Args:      argsToBind,
			Reason:    eval.Reason,
		})
		if err != nil {
			return err
		}
		return m.VerifyAndConsume(receipt.CallID, req.ToolName, workspaceRoot, argsToBind)

	default:
		return fmt.Errorf("fail-closed on unknown policy decision: %q", eval.Decision)
	}
}

func (m *ApprovalManager) RequestApproval(ctx context.Context, req ApprovalRequest) (*ApprovalReceipt, error) {
	if req.CallID == "" {
		return nil, ErrInvalidCallID
	}

	m.mu.Lock()
	if _, used := m.usedCallIDs[req.CallID]; used {
		m.mu.Unlock()
		return nil, ErrApprovalAlreadyUsed
	}
	m.mu.Unlock()

	if m.prompter == nil {
		return nil, ErrNoApprovalPrompt
	}
	decision, err := m.prompter.PromptApproval(ctx, req)
	if err != nil {

		return nil, fmt.Errorf("approval prompt failed (fail-closed): %w", err)
	}

	switch decision {
	case ApprovalAllow:
		fp, err := fingerprintInvocation(req.ToolName, req.Workspace, req.Args)
		if err != nil {
			return nil, fmt.Errorf("failed to bind approval arguments: %w", err)
		}

		receipt := &ApprovalReceipt{
			CallID:    req.CallID,
			PayloadFP: fp,
			GrantedAt: time.Now().UTC(),
			consumed:  false,
		}

		m.mu.Lock()
		m.receipts[req.CallID] = receipt
		m.mu.Unlock()

		return receipt, nil

	case ApprovalDeny:
		return nil, ErrApprovalDenied
	default:
		return nil, fmt.Errorf("%w : %q", ErrInvalidDecision, decision)
	}
}

func (m *ApprovalManager) VerifyAndConsume(callID, toolName, workspace string, args map[string]any) error {
	if callID == "" {
		return ErrInvalidCallID
	}

	expectedFP, err := fingerprintInvocation(toolName, workspace, args)
	if err != nil {
		return fmt.Errorf("failed to verify invocation fingerpoint : %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	receipt, exists := m.receipts[callID]
	if !exists {
		if _, used := m.usedCallIDs[callID]; used {
			return ErrApprovalAlreadyUsed
		}
		return ErrApprovalNotFound
	}
	if receipt.consumed {
		m.usedCallIDs[callID] = struct{}{}
		return ErrApprovalAlreadyUsed
	}
	if receipt.PayloadFP != expectedFP {
		delete(m.receipts, callID)
		m.usedCallIDs[callID] = struct{}{}
		return ErrApprovalMismatch
	}

	receipt.consumed = true
	delete(m.receipts, callID)
	m.usedCallIDs[callID] = struct{}{}
	return nil

}

func fingerprintInvocation(toolName, Workspace string, args map[string]any) (string, error) {
	payload := struct {
		Tool      string         `json:"tool"`
		Workspace string         `json:"workspace"`
		Args      map[string]any `json:"args"`
	}{
		Tool:      toolName,
		Workspace: Workspace,
		Args:      args,
	}

	cannonicalBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	sum := sha256.Sum256(cannonicalBytes)
	return hex.EncodeToString(sum[:]), nil
}

func mapCategoryToRisk(cat PermissionCategory) RiskLevel {
	switch cat {
	case PermWrite:
		return RiskMedium
	case PermExecute, PermDelete, PermMCP:
		return RiskHigh
	default:
		return RiskLow
	}
}
