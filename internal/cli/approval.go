package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/1steve78/mcp-hub/internal/security"
)

type TerminalPrompter struct {
	in  io.Reader
	out io.Writer
}

func NewTerminalPrompter(in io.Reader, out io.Writer) *TerminalPrompter {
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stdout
	}
	return &TerminalPrompter{
		in:  in,
		out: out,
	}
}

func (p *TerminalPrompter) PromptApproval(ctx context.Context, req security.ApprovalRequest) (security.ApprovalDecision, error) {
	p.renderBox(req)

	reader := bufio.NewReader(p.in)

	for {
		if err := ctx.Err(); err != nil {
			fmt.Fprintln(p.out, "\nApproval interrupted. Denying operation.")
			return security.ApprovalDeny, err
		}
		fmt.Fprint(p.out, "Your choice [A/D]:")

		line, err := p.readLineWithContext(ctx, reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(p.out, "\nEOF received. Denying operation (fail-closed).")
				return security.ApprovalDeny, nil
			}
			fmt.Fprintln(p.out, "\nInput error. Denying operation (fail-closed).")
			return security.ApprovalDeny, err
		}

		choice := strings.ToUpper(strings.TrimSpace(line))
		switch choice {
		case "A", "ALLOW":
			fmt.Fprintln(p.out, "->Allowed once")
			return security.ApprovalAllow, nil
		case "D", "DENY":
			fmt.Fprintln(p.out, "->Denied")
			return security.ApprovalDeny, nil
		default:
			fmt.Fprintf(p.out, "Invalid input %q. Enter 'A' to allow once or 'D' to deny.\n", strings.TrimSpace(line))
		}
	}
}

func (p *TerminalPrompter) readLineWithContext(ctx context.Context, reader *bufio.Reader) (string, error) {
	type readResult struct {
		line string
		err  error
	}

	ch := make(chan readResult, 1)
	go func() {
		line, err := reader.ReadString('\n')
		ch <- readResult{line: line, err: err}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if errors.Is(res.err, io.EOF) && len(strings.TrimSpace(res.line)) > 0 {
			return res.line, nil
		}

		return res.line, res.err
	}

}
func (p *TerminalPrompter) renderBox(req security.ApprovalRequest) {
	const boxWidth = 56
	border := strings.Repeat("─", boxWidth)

	printRow := func(text string) {
		runes := []rune(text)
		if len(runes) > boxWidth-2 {
			text = string(runes[:boxWidth-5]) + "..."
			runes = []rune(text)
		}
		pad := boxWidth - 2 - len(runes)
		if pad < 0 {
			pad = 0
		}
		fmt.Fprintf(p.out, "│ %s%s │\n", text, strings.Repeat(" ", pad))
	}

	fmt.Fprintf(p.out, "\n┌%s┐\n", border)
	// Center header title
	title := "TOOL APPROVAL"
	padLeft := (boxWidth - len(title)) / 2
	padRight := boxWidth - len(title) - padLeft
	fmt.Fprintf(p.out, "│%s%s%s│\n", strings.Repeat(" ", padLeft), title, strings.Repeat(" ", padRight))
	fmt.Fprintf(p.out, "├%s┤\n", border)

	printRow(fmt.Sprintf("Tool:      %s", req.ToolName))
	printRow(fmt.Sprintf("Action:    %s (Risk: %s)", describeAction(req.Category), req.RiskLevel))

	target, targetKey := extractDisplayTarget(req.Workspace, req.Args)
	if target != "" {
		printRow(fmt.Sprintf("Resource:  %s", target))
	}

	// Render additional non-path arguments concisely
	extraArgs := formatExtraArgs(req.Args, targetKey)
	for _, argLine := range extraArgs {
		printRow(argLine)
	}

	printRow("")
	printRow("Do you approve this operation?")
	printRow("")
	printRow("[A] Allow once   [D] Deny")
	fmt.Fprintf(p.out, "└%s┘\n", border)
}

func describeAction(cat security.PermissionCategory) string {
	switch cat {
	case security.PermWrite:
		return "Modify / Write"
	case security.PermDelete:
		return "Delete"
	case security.PermExecute:
		return "Execute Command"
	case security.PermGitRead, security.PermRead, security.PermSearch:
		return "Read"
	default:
		return "Unknown Operation"
	}
}

func extractDisplayTarget(workspace string, args map[string]any) (string, string) {
	for _, key := range []string{"path", "root", "file", "command"} {
		val, ok := args[key]
		if !ok {
			continue
		}
		strVal, ok := val.(string)
		if !ok || strVal == "" {
			continue
		}

		if key != "command" && workspace != "" {
			if rel, err := filepath.Rel(workspace, strVal); err == nil && !strings.HasPrefix(rel, "..") {
				return rel, key
			}
		}

		return strVal, key
	}
	return "", ""
}

func formatExtraArgs(args map[string]any, displayedKey string) []string {
	if len(args) == 0 {
		return nil
	}

	keys := make([]string, 0, len(args))
	for k := range args {
		if k == displayedKey || k == "path" || k == "root" || k == "file" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var lines []string
	for _, k := range keys {
		switch v := args[k].(type) {
		case string:
			if k == "content" || k == "diff" || len(v) > 40 {
				lines = append(lines, fmt.Sprintf("Arg [%s]: <%d bytes>", k, len(v)))
			} else {
				lines = append(lines, fmt.Sprintf("Arg [%s]: %q", k, v))
			}
		default:
			lines = append(lines, fmt.Sprintf("Arg [%s]: %v", k, v))
		}
	}
	return lines
}
