package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/1steve78/mcp-hub/internal/security"
)

const (
	maxReadBytes       = 256 * 1024
	maxSearchMatches   = 50
	maxSearchFileBytes = 1024 * 1024
)

func IsSensitive(targetPath string) bool {
	base := strings.ToLower(filepath.Base(targetPath))

	switch base {
	case ".env", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"credentials.json", "service-account.json", "secrets.json", "secrets.yaml", "secrets.yml",
		".npmrc", ".pypirc", ".netrc", ".htpasswd", "kubeconfig":
		return true
	}

	if strings.HasPrefix(base, ".env.") || strings.HasPrefix(base, "id_rsa") {
		return true
	}

	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx":
		return true

	}

	return false
}

type ListFilesTool struct {
	ws *security.Workspace
}

func NewListFilesTool(ws *security.Workspace) *ListFilesTool {
	return &ListFilesTool{ws: ws}
}

func (t *ListFilesTool) Name() string {
	return "list_files"
}

func (t *ListFilesTool) Description() string {
	return "List files and directories at a relative path within the workspace. Directories end with '/'."
}

func (t *ListFilesTool) Schema() ParametersSchema {
	return NewObjectSchema(map[string]Property{
		"path": {
			Type:        "string",
			Description: "Relative path inside the workspace (defaults to '.' if empty).",
		},
	})
}

type listFilesArgs struct {
	Path string `json:"path"`
}

func (t *ListFilesTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	if err := ctx.Err(); err != nil {
		return Result{Content: fmt.Sprintf("execution cancelled: %v", err), IsError: true}
	}

	var args listFilesArgs
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return Result{Content: fmt.Sprintf("invalid arguments for list_files: %v", err), IsError: true}
		}
	}

	reqPath := strings.TrimSpace(args.Path)
	if reqPath == "" {
		reqPath = "."
	}

	resolved, err := t.ws.Resolve(reqPath)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}

	entries, err := os.ReadDir(resolved)
	if err != nil {
		return Result{Content: fmt.Sprintf("failed to read directory %q: %v", reqPath, err), IsError: true}
	}

	if len(entries) == 0 {
		return Result{Content: "(empty directory)"}
	}

	var out strings.Builder
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Result{Content: fmt.Sprintf("execution cancelled: %v", err), IsError: true}
		}

		name := entry.Name()

		if entry.Type()&fs.ModeSymlink != 0 {
			entryRelPath := filepath.Join(reqPath, name)
			targetResolved, resolveErr := t.ws.Resolve(entryRelPath)
			if resolveErr != nil {
				fmt.Fprintf(&out, "%s [symlink -> outside workspace]\n", name)
				continue
			}
			if targetInfo, statErr := os.Stat(targetResolved); statErr == nil && targetInfo.IsDir() {
				fmt.Fprintf(&out, "%s/ [symlink]\n", name)
			} else {
				fmt.Fprintf(&out, "%s [symlink]\n", name)
			}
			continue
		}

		if entry.IsDir() {
			fmt.Fprintf(&out, "%s/\n", name)
		} else {
			fmt.Fprintf(&out, "%s\n", name)
		}
	}

	return Result{Content: strings.TrimSuffix(out.String(), "\n")}
}

type ReadFileTool struct {
	ws *security.Workspace
}

func NewReadFileTool(ws *security.Workspace) *ReadFileTool {
	return &ReadFileTool{ws: ws}
}

func (t *ReadFileTool) Name() string {
	return "read_file"
}

func (t *ReadFileTool) Description() string {
	return "Read the UTF-8 text contents of a file within the workspace (max 256 KB)."
}

func (t *ReadFileTool) Schema() ParametersSchema {
	return NewObjectSchema(map[string]Property{
		"path": {
			Type:        "string",
			Description: "Relative path to the file within the workspace.",
		},
	}, "path")
}

type readFileArgs struct {
	Path string `json:"path"`
}

func (t *ReadFileTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	if err := ctx.Err(); err != nil {
		return Result{Content: fmt.Sprintf("execution cancelled: %v", err), IsError: true}
	}

	var args readFileArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("invalid arguments for read_file: %v", err), IsError: true}
	}

	reqPath := strings.TrimSpace(args.Path)
	if reqPath == "" {
		return Result{Content: "path is required", IsError: true}
	}

	if IsSensitive(reqPath) {
		return Result{Content: fmt.Sprintf("access denied: %q matches sensitive file policy", reqPath), IsError: true}
	}

	resolved, err := t.ws.Resolve(reqPath)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}

	if IsSensitive(resolved) {
		return Result{Content: fmt.Sprintf("access denied: resolved path %q matches sensitive file policy", filepath.Base(resolved)), IsError: true}
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return Result{Content: fmt.Sprintf("failed to stat %q: %v", reqPath, err), IsError: true}
	}
	if info.IsDir() {
		return Result{Content: fmt.Sprintf("path %q is a directory; use list_files instead", reqPath), IsError: true}
	}

	f, err := os.Open(resolved)
	if err != nil {
		return Result{Content: fmt.Sprintf("failed to open %q: %v", reqPath, err), IsError: true}
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if err != nil {
		return Result{Content: fmt.Sprintf("failed to read %q: %v", reqPath, err), IsError: true}
	}
	if len(data) > maxReadBytes {
		return Result{Content: fmt.Sprintf("file exceeds maximum read size of 256 KB (%d bytes)", info.Size()), IsError: true}
	}

	if bytes.IndexByte(data, 0) != -1 || !utf8.Valid(data) {
		return Result{Content: fmt.Sprintf("cannot read %q: file appears to be binary or non-UTF-8", reqPath), IsError: true}
	}

	if err := ctx.Err(); err != nil {
		return Result{Content: fmt.Sprintf("execution cancelled: %v", err), IsError: true}
	}

	return Result{Content: string(data)}
}

var skippedDirs = map[string]bool{
	".git":         true,
	".hg":          true,
	".svn":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
	".idea":        true,
	".vscode":      true,
}

var binaryExts = map[string]bool{
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".bin": true,
	".o": true, ".a": true, ".obj": true, ".class": true, ".jar": true,
	".zip": true, ".tar": true, ".gz": true, ".7z": true, ".rar": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true, ".pdf": true,
	".woff": true, ".woff2": true, ".ttf": true, ".eot": true,
	".mp3": true, ".mp4": true, ".wav": true, ".mov": true,
	".sqlite": true, ".db": true,
}

type SearchFilesTool struct {
	ws *security.Workspace
}

func NewSearchFilesTool(ws *security.Workspace) *SearchFilesTool {
	return &SearchFilesTool{ws: ws}
}

func (t *SearchFilesTool) Name() string {
	return "search_files"
}

func (t *SearchFilesTool) Description() string {
	return "Search for exact literal text in workspace files, optionally limited to a relative path."
}

func (t *SearchFilesTool) Schema() ParametersSchema {
	return NewObjectSchema(map[string]Property{
		"query": {
			Type:        "string",
			Description: "Exact literal text to search for.",
		},
		"path": {
			Type:        "string",
			Description: "Relative directory or file path to search within (defaults to '.').",
		},
	}, "query")
}

type searchFileArgs struct {
	Query string `json:"query"`
	Path  string `json:"path"`
}

func (t *SearchFilesTool) Execute(ctx context.Context, rawArgs json.RawMessage) Result {
	var args searchFileArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return Result{Content: fmt.Sprintf("invalid arguments: %v", err), IsError: true}
	}

	if args.Query == "" {
		return Result{Content: "query is required", IsError: true}
	}

	reqPath := strings.TrimSpace(args.Path)
	if reqPath == "" {
		reqPath = "."
	}

	resolvedRoot, err := t.ws.Resolve(reqPath)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}

	var results []string
	limitReached := false
	errLimit := fmt.Errorf("match limit reached")

	walkErr := filepath.WalkDir(resolvedRoot, func(currentPath string, d fs.DirEntry, err error) error {
		// Respect context cancellation on large repositories
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Gracefully skip unreadable directories or files without aborting the search
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		name := d.Name()

		if d.IsDir() {
			if currentPath != resolvedRoot && skippedDirs[name] {
				return filepath.SkipDir
			}
			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}

		if IsSensitive(currentPath) {
			return nil
		}

		if binaryExts[strings.ToLower(filepath.Ext(name))] {
			return nil
		}

		if info, infoErr := d.Info(); infoErr == nil && info.Size() > maxSearchFileBytes {
			return nil
		}

		relPath, relErr := filepath.Rel(t.ws.Root(), currentPath)
		if relErr != nil {
			return nil
		}
		relPath = filepath.ToSlash(relPath)

		matches, scanErr := searchSingleFile(currentPath, relPath, args.Query, maxSearchMatches-len(results))
		if scanErr != nil {

			return nil
		}

		results = append(results, matches...)
		if len(results) >= maxSearchMatches {
			limitReached = true
			return errLimit
		}

		return nil
	})

	if walkErr != nil && walkErr != errLimit {
		return Result{Content: fmt.Sprintf("search failed: %v", walkErr), IsError: true}
	}

	if len(results) == 0 {
		return Result{Content: fmt.Sprintf("No matches found for %q.", args.Query)}
	}

	output := strings.Join(results, "\n\n")
	if limitReached {
		output += fmt.Sprintf("\n\n[Results truncated at %d matches. Narrow your path or query to see more.]", maxSearchMatches)
	}

	return Result{Content: output}

}

func searchSingleFile(absPath, relPath, query string, remainingQuota int) ([]string, error) {
	if remainingQuota <= 0 {
		return nil, nil
	}

	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}

	defer f.Close()

	var header [512]byte
	n, readErr := f.Read(header[:])
	if readErr != nil && readErr != io.EOF {
		return nil, readErr
	}

	if bytes.IndexByte(header[:n], 0) != -1 {
		return nil, fmt.Errorf("binary file")
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxSearchFileBytes)

	var matches []string
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := scanner.Text()

		if strings.Contains(line, query) {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) > 300 {
				trimmed = trimmed[:300] + "..."
			}
			matches = append(matches, fmt.Sprintf("%s:%d\n%s", relPath, lineNum, trimmed))
			if len(matches) >= remainingQuota {
				break

			}
		}

	}
	return matches, scanner.Err()
}
