package security

import (
	"fmt"
	"strings"
)

type PermissionCategory string

const (
	PermUnknown PermissionCategory = "unknown"
	PermRead    PermissionCategory = "read"
	PermSearch  PermissionCategory = "search"
	PermGitRead PermissionCategory = "git_read"
	PermWrite   PermissionCategory = "write"
	PermExecute PermissionCategory = "execute"
	PermDelete  PermissionCategory = "delete"
	PermMCP     PermissionCategory = "mcp"
)

type Decision string

const (
	DecisionAllow           Decision = "allow"
	DecisionRequireApproval Decision = "require_approval"
	DecisionDeny            Decision = "deny"
)

type EvaluationResult struct {
	Decision      Decision
	Category      PermissionCategory
	Reason        string
	SanitizedArgs map[string]any
}

type ToolRequest struct {
	ToolName string
	Args     map[string]any
}

type Policy struct {
	toolCategories map[string]PermissionCategory
	categoryRules  map[PermissionCategory]Decision
	pathArgKeys    map[string][]string
	workspace      *Workspace
}

func (p *Policy) WorkspaceRoot() string {
	if p == nil || p.workspace == nil {
		return ""
	}
	return p.workspace.Root()
}

func DefaultPolicy(workspace *Workspace) *Policy {
	return &Policy{
		workspace: workspace,
		toolCategories: map[string]PermissionCategory{
			"get_time":     PermRead,
			"read_file":    PermRead,
			"list_files":   PermRead,
			"search_files": PermSearch,
			"grep_search":  PermSearch,
			"git_status":   PermGitRead,
			"git_diff":     PermGitRead,
			"git_log":      PermGitRead,
			"write_file":   PermWrite,
			"edit_file":    PermWrite,
			"run_command":  PermExecute,
			"delete_file":  PermDelete,
		},
		categoryRules: map[PermissionCategory]Decision{
			PermRead:    DecisionAllow,
			PermSearch:  DecisionAllow,
			PermGitRead: DecisionAllow,
			PermWrite:   DecisionRequireApproval,
			PermExecute: DecisionDeny,
			PermDelete:  DecisionDeny,
			PermMCP:     DecisionRequireApproval,
		},
		// Explicitly register which arguments represent filesystem paths per tool
		pathArgKeys: map[string][]string{
			"read_file":    {"path"},
			"list_files":   {"path"},
			"search_files": {"path"},
			"grep_search":  {"path"},
			"write_file":   {"path"},
			"edit_file":    {"path"},
			"delete_file":  {"path"},
			"git_diff":     {"path"},
		},
	}
}

func (p *Policy) Evaluate(req ToolRequest) EvaluationResult {
	if p.workspace == nil {
		return EvaluationResult{
			Decision: DecisionDeny,
			Category: PermUnknown,
			Reason:   "security policy misconfigured: missing workspace validator",
		}
	}

	category, known := p.toolCategories[req.ToolName]
	if !known {
		serverName, toolName, namespaced := strings.Cut(req.ToolName, ".")
		if namespaced && serverName != "" && toolName != "" {
			category, known = PermMCP, true
		}
	}
	if !known || category == PermUnknown {
		return EvaluationResult{
			Decision: DecisionDeny,
			Category: PermUnknown,
			Reason:   fmt.Sprintf("unregistered or unknown tool: %q", req.ToolName),
		}
	}

	decision, ruleExists := p.categoryRules[category]
	if !ruleExists {
		return EvaluationResult{
			Decision: DecisionDeny,
			Category: category,
			Reason:   fmt.Sprintf("no policy rule defined for category: %q", category),
		}
	}

	if decision == DecisionDeny {
		return EvaluationResult{
			Decision: DecisionDeny,
			Category: category,
			Reason:   fmt.Sprintf("category %q is disabled by security policy", category),
		}
	}

	sanitizedArgs, err := p.validateToolPaths(req.ToolName, req.Args)
	if err != nil {
		return EvaluationResult{
			Decision: DecisionDeny,
			Category: category,
			Reason:   fmt.Sprintf("workspace boundary violation: %v", err),
		}
	}

	return EvaluationResult{
		Decision:      decision,
		Category:      category,
		Reason:        fmt.Sprintf("tool %q classified as %q -> %s", req.ToolName, category, decision),
		SanitizedArgs: sanitizedArgs,
	}

}

func (p *Policy) validateToolPaths(toolName string, args map[string]any) (map[string]any, error) {
	sanitized := make(map[string]any, len(args))
	for k, v := range args {
		sanitized[k] = v
	}

	expectedKeys, hasPaths := p.pathArgKeys[toolName]
	if !hasPaths {
		return sanitized, nil
	}

	for _, key := range expectedKeys {
		rawVal, exists := args[key]
		if !exists {
			// Default missing directory search paths to workspace root if applicable,
			// otherwise fail closed on missing required paths.
			if toolName == "search_files" || toolName == "list_files" || toolName == "grep_search" {
				sanitized[key] = p.workspace.Root()
				continue
			}
			if toolName == "git_diff" {
				continue
			}
			return nil, fmt.Errorf("missing required path argument %q for tool %q", key, toolName)
		}

		pathStr, ok := rawVal.(string)
		if !ok {
			return nil, fmt.Errorf("path argument %q must be a string, got %T", key, rawVal)
		}

		resolvedPath, err := p.workspace.Resolve(pathStr)
		if err != nil {
			return nil, err
		}

		sanitized[key] = resolvedPath
	}

	return sanitized, nil
}
