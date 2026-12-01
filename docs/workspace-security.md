# Workspace security design

## Scope and threat model

The workspace is the current working directory captured when the CLI starts.
Repository tools are read-only and are intended to prevent accidental access
outside that directory. The design protects against untrusted tool arguments
and symlinks already present in the workspace; it does not protect against a
local process that can concurrently replace files or symlinks while a tool is
running.

## Workspace boundary

`security.NewWorkspace` converts the configured root to an absolute,
canonical path and requires it to be an existing directory. Each requested
path is cleaned and checked relative to that canonical root. Absolute paths
are accepted only when they remain inside the root; relative paths may use
`.` and `..` as long as their normalized result stays inside.

Existing symlinks are resolved before a path is returned. For a not-yet
existing destination, resolution walks up to the nearest existing ancestor,
resolves symlinks there, then appends the missing path segments. The final
resolved path must still be within the workspace. This rejects both direct
traversal and paths that escape through an existing symlink.

Path resolution and subsequent filesystem operations are separate, so the
boundary is not race-free against a hostile process that can modify the
workspace concurrently. A stronger local-adversary threat model would require
handle-relative filesystem operations and platform-specific safeguards.

## Tool-specific controls

- `list_files` only reads one resolved directory. It reports symlinks without
  recursively traversing them and identifies links that resolve outside the
  workspace.
- `read_file` resolves the path, rejects sensitive filenames and extensions,
  limits reads to 256 KiB, and rejects binary or invalid UTF-8 content.
- `search_files` walks from a resolved root, does not follow symlinks, skips
  common generated/dependency directories, sensitive filenames, known binary
  extensions, and files over 1 MiB. Results are capped at 50 matches.
- `git_status` runs Git with the canonical workspace as its working directory
  and reports status metadata and paths, not file contents.
- `git_diff` runs Git with the canonical workspace as its working directory,
  limits output to 256 KiB, and checks an explicitly requested path against
  workspace and sensitive-file policies. An unscoped diff includes changes
  from the repository as a whole; callers should not use it where changed
  sensitive files may be present.
- Git commands are read-only, non-interactive, and limited to 10 seconds.

## Validation expectations

Tests should cover relative traversal and absolute paths outside the root,
symlink escape rejection where the platform permits creating symlinks, file
size and sensitive-file restrictions, bounded literal search behavior, and
Git status/diff output and path restrictions. The full Go test, vet, and build
commands are `go test ./...`, `go vet ./...`, and `go build ./...`.
