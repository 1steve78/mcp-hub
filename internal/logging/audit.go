package logging

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
)

type AuditDecision string

const (
	DecisionLoggedAllowed AuditDecision = "allowed"
	DecisionLoggedDenied  AuditDecision = "denied"
)

type AuditApproval string

const (
	ApprovalAutoAllowed   AuditApproval = "auto_allowed"
	ApprovalUserApproved  AuditApproval = "user_approved"
	ApprovalUserDenied    AuditApproval = "user_denied"
	ApprovalPolicyBlocked AuditApproval = "policy_blocked"
	ApprovalPromptError   AuditApproval = "prompt_error"
)

type AuditExecution string

const (
	ExecutionSuccess AuditExecution = "success"
	ExecutionFailure AuditExecution = "failure"
	ExecutionSkipped AuditExecution = "skipped"
)

type AuditEvent struct {
	Timestamp string
	Event     string
	Tool      string
	CallID    string
	Decision  AuditDecision
	Approval  AuditApproval
	Execution AuditExecution
	Duration  time.Duration
	Reason    string
	SafeArgs  map[string]any
	ErrorMsg  string
}

type AuditLogger struct {
	logger *slog.Logger
}

func NewAuditLogger(out io.Writer) *AuditLogger {
	if out == nil {
		out = os.Stdout
	}

	opts := &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.TimeKey:
				a.Key = "timestamp"
				if t, ok := a.Value.Any().(time.Time); ok {
					a.Value = slog.StringValue(t.UTC().Format(time.RFC3339Nano))
				}
			case slog.MessageKey:
				a.Key = "event"
			}
			return a
		},
	}
	handler := slog.NewJSONHandler(out, opts)
	return &AuditLogger{
		logger: slog.New(handler),
	}
}

func (a *AuditLogger) LogToolExecution(ctx context.Context, ev AuditEvent) {
	if a == nil || a.logger == nil {
		return
	}

	eventName := ev.Event
	if eventName == "" {
		eventName = "tool_execution"
	}

	attrs := []slog.Attr{
		slog.String("tool", ev.Tool),
		slog.String("call_id", ev.CallID),
		slog.String("decision", string(ev.Decision)),
		slog.String("approval", string(ev.Approval)),
		slog.String("execution", string(ev.Execution)),
		slog.Int64("duration_ms", ev.Duration.Milliseconds()),
	}

	if ev.Reason != "" {
		attrs = append(attrs, slog.String("reason", ev.Reason))
	}
	if ev.ErrorMsg != "" {
		attrs = append(attrs, slog.String("error", ev.ErrorMsg))
	}
	if len(ev.SafeArgs) > 0 {
		attrs = append(attrs, slog.Any("args", SanitizeArgsForAudit(ev.SafeArgs)))
	}
	level := slog.LevelInfo
	if ev.Decision == DecisionLoggedDenied || ev.Execution == ExecutionFailure {
		level = slog.LevelWarn
	}

	a.logger.LogAttrs(ctx, level, eventName, attrs...)
}

var sensitiveKeySubstrings = []string{
	"content",
	"diff",
	"patch",
	"secret",
	"token",
	"password",
	"passwd",
	"credential",
	"api_key",
	"apikey",
	"auth",
	"private_key",
	"env",
}

func SanitizeArgsForAudit(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}

	sanitized := make(map[string]any, len(args))
	for k, v := range args {
		if isSensitiveKey(k) {
			if strVal, ok := v.(string); ok {
				sanitized[k] = "[REDACTED:" + formatByteLen(len(strVal)) + "]"
			} else {
				sanitized[k] = "[REDACTED]"
			}
			continue
		}

		if nested, ok := v.(map[string]any); ok {
			sanitized[k] = SanitizeArgsForAudit(nested)
			continue
		}
		sanitized[k] = v
	}

	return sanitized
}
func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, sub := range sensitiveKeySubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func formatByteLen(n int) string {
	return slog.IntValue(n).String() + "B"
}
