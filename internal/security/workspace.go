package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrEmptyRoot       = errors.New("workspace root cannot be empty")
	ErrEmptyPath       = errors.New("path cannot be empty")
	ErrPathEscapesRoot = errors.New("path escapes workspace root")
)

type Workspace struct {
	root string
}

func NewWorkspace(root string) (*Workspace, error) {
	if strings.TrimSpace(root) == "" {
		return nil, ErrEmptyPath
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve absolute workspace root: %w", err)
	}

	canonicalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to canonicalize workspace root: %w", err)
	}

	info, err := os.Stat(canonicalRoot)
	if err != nil {
		return nil, fmt.Errorf("failed to stat workspace root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace root %q is not a directory", canonicalRoot)
	}

	return &Workspace{root: filepath.Clean(canonicalRoot)}, nil
}

func (w *Workspace) Root() string {
	return w.root
}

func (w *Workspace) Resolve(requestedPath string) (string, error) {
	if strings.TrimSpace(requestedPath) == "" {
		return "", ErrEmptyPath
	}

	var candidate string
	if filepath.IsAbs(requestedPath) {
		candidate = filepath.Clean(requestedPath)
	} else {
		candidate = filepath.Clean(filepath.Join(w.root, requestedPath))
	}

	if !w.isWithinRoot(candidate) {
		return "", fmt.Errorf("%w : %q", ErrPathEscapesRoot, requestedPath)
	}

	resolved, err := resolveSymlinksAllowMissing(candidate)
	if err != nil {
		return "", fmt.Errorf("failed to resolve symlinks for %q: %w", requestedPath, err)
	}

	if !w.isWithinRoot(resolved) {
		return "", fmt.Errorf("%w (via symlink): %q -> %q", ErrPathEscapesRoot, requestedPath, resolved)
	}

	return resolved, nil
}

func (w *Workspace) Validate(requestedPath string) error {
	_, err := w.Resolve(requestedPath)
	return err
}

func (w *Workspace) isWithinRoot(targetPath string) bool {
	rel, err := filepath.Rel(w.root, targetPath)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}

	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveSymlinksAllowMissing(target string) (string, error) {
	current := filepath.Clean(target)
	var missingSegments []string

	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(missingSegments) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missingSegments[i])
			}
			return filepath.Clean(resolved), nil
		}

		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}

		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}

		missingSegments = append(missingSegments, filepath.Base(current))
		current = parent
	}

}
