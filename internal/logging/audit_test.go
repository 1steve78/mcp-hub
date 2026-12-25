package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAuditLoggerLogsStructuredJSONAndRedactsSensitiveArgs(t *testing.T) {
	var buf bytes.Buffer
	logger := NewAuditLogger(&buf)

	logger.LogToolExecution(context.Background(), AuditEvent{
		Tool:      "write_file",
		CallID:    "call-42",
		Decision:  DecisionLoggedAllowed,
		Approval:  ApprovalUserApproved,
		Execution: ExecutionSuccess,
		Duration:  25 * time.Millisecond,
		Reason:    "user approved write",
		SafeArgs: map[string]any{
			"path":    "notes.txt",
			"content": "top-secret-file-body",
			"nested": map[string]any{
				"api_key": "sk-12345",
				"mode":    "append",
			},
		},
	})

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("failed to decode audit JSON %q: %v", buf.String(), err)
	}

	if record["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", record["level"])
	}
	if record["event"] != "tool_execution" {
		t.Errorf("event = %v, want tool_execution", record["event"])
	}
	if record["tool"] != "write_file" || record["call_id"] != "call-42" {
		t.Errorf("unexpected tool/call_id: %#v", record)
	}
	if record["decision"] != string(DecisionLoggedAllowed) || record["approval"] != string(ApprovalUserApproved) {
		t.Errorf("unexpected decision/approval: %#v", record)
	}
	if record["execution"] != string(ExecutionSuccess) {
		t.Errorf("execution = %v, want success", record["execution"])
	}
	if record["timestamp"] == "" {
		t.Error("expected non-empty timestamp")
	}

	args := record["args"].(map[string]any)
	if args["path"] != "notes.txt" {
		t.Errorf("args[path] = %v, want notes.txt", args["path"])
	}
	if !strings.HasPrefix(args["content"].(string), "[REDACTED:") {
		t.Errorf("args[content] = %v, want [REDACTED:...]", args["content"])
	}
	nested := args["nested"].(map[string]any)
	if !strings.HasPrefix(nested["api_key"].(string), "[REDACTED:") {
		t.Errorf("nested[api_key] = %v, want [REDACTED:...]", nested["api_key"])
	}
	if nested["mode"] != "append" {
		t.Errorf("nested[mode] = %v, want append", nested["mode"])
	}
	if strings.Contains(buf.String(), "top-secret-file-body") || strings.Contains(buf.String(), "sk-12345") {
		t.Fatalf("audit output leaked sensitive data: %s", buf.String())
	}
}

func TestAuditLoggerUsesWarnLevelForDeniedAndFailed(t *testing.T) {
	var buf bytes.Buffer
	logger := NewAuditLogger(&buf)

	logger.LogToolExecution(context.Background(), AuditEvent{
		Tool:      "run_command",
		CallID:    "call-deny",
		Decision:  DecisionLoggedDenied,
		Approval:  ApprovalPolicyBlocked,
		Execution: ExecutionSkipped,
		ErrorMsg:  "category execute disabled",
	})

	var record map[string]any
	if err := json.Unmarshal(buf.Bytes(), &record); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if record["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", record["level"])
	}
	if record["error"] != "category execute disabled" {
		t.Errorf("error = %v, want error message", record["error"])
	}
}

func TestAuditLoggerNilAndSanitizeEmpty(t *testing.T) {
	var logger *AuditLogger
	logger.LogToolExecution(context.Background(), AuditEvent{Tool: "get_time"})

	if got := SanitizeArgsForAudit(nil); got != nil {
		t.Errorf("SanitizeArgsForAudit(nil) = %#v, want nil", got)
	}
	if got := SanitizeArgsForAudit(map[string]any{}); got != nil {
		t.Errorf("SanitizeArgsForAudit(empty) = %#v, want nil", got)
	}
}
