package security_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/1steve78/mcp-hub/internal/security"
)

func TestWorkspace_ValidateAndResolve(t *testing.T) {
	// Create isolated workspace and an outside directory
	baseDir := t.TempDir()
	wsDir := filepath.Join(baseDir, "project")
	outsideDir := filepath.Join(baseDir, "outside")

	if err := os.MkdirAll(filepath.Join(wsDir, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create valid files inside workspace
	mainFile := filepath.Join(wsDir, "main.go")
	agentFile := filepath.Join(wsDir, "internal", "agent.go")
	outsideFile := filepath.Join(outsideDir, "secret.txt")

	for _, f := range []string{mainFile, agentFile, outsideFile} {
		if err := os.WriteFile(f, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Symlink creation may be unavailable on Windows without elevated privileges.
	escapingSymlink := filepath.Join(wsDir, "escape_link")
	symlinkErr := os.Symlink(outsideDir, escapingSymlink)
	if symlinkErr != nil {
		t.Logf("skipping symlink cases because symlink creation failed: %v", symlinkErr)
	}

	ws, err := security.NewWorkspace(wsDir)
	if err != nil {
		t.Fatalf("NewWorkspace failed: %v", err)
	}

	type testCase struct {
		name      string
		inputPath string
		wantAllow bool
	}
	tests := []testCase{
		{
			name:      "root relative file",
			inputPath: "main.go",
			wantAllow: true,
		},
		{
			name:      "nested relative file",
			inputPath: "internal/agent.go",
			wantAllow: true,
		},
		{
			name:      "non-existent new file inside workspace",
			inputPath: "internal/new_file.go",
			wantAllow: true,
		},
		{
			name:      "normalized internal traversal staying inside root",
			inputPath: "internal/../main.go",
			wantAllow: true,
		},
		{
			name:      "relative traversal escaping root",
			inputPath: "../../.ssh/id_rsa",
			wantAllow: false,
		},
		{
			name:      "another project absolute path",
			inputPath: outsideFile,
			wantAllow: false,
		},
	}
	if symlinkErr == nil {
		tests = append(tests,
			testCase{
				name:      "symlink escaping workspace",
				inputPath: "escape_link/secret.txt",
				wantAllow: false,
			},
			testCase{
				name:      "non-existent file inside escaping symlink",
				inputPath: "escape_link/new_payload.txt",
				wantAllow: false,
			},
		)
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ws.Validate(tc.inputPath)
			if tc.wantAllow && err != nil {
				t.Errorf("expected path %q to be ALLOWED, got error: %v", tc.inputPath, err)
			}
			if !tc.wantAllow && err == nil {
				t.Errorf("expected path %q to be DENIED, but it was allowed", tc.inputPath)
			}
		})
	}
}
