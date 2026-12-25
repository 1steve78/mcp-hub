use std::ffi::OsString;
use std::fs;
use std::io;
use std::path::{Component, Path, PathBuf};
use thiserror::Error;

const MAX_SYMLINK_HOPS: usize = 40;

#[derive(Debug, Error)]
pub enum WorkspaceError {
    #[error("workspace root cannot be empty")]
    EmptyRoot,
    #[error("path cannot be empty")]
    EmptyPath,
    #[error("path escapes workspace root: {0}")]
    PathEscapesRoot(String),
    #[error("workspace root is not a directory: {0}")]
    NotADirectory(String),
    #[error("cwd does not exist or is not a directory: {0}")]
    InvalidCwd(String),
    #[error("filesystem error: {0}")]
    Io(#[from] io::Error),
}

/// Workspace confines all resolved filesystem paths and command working directories
/// inside a canonicalized workspace root directory, rejecting traversals and symlink escapes.
#[derive(Clone, Debug)]
pub struct Workspace {
    root: PathBuf,
}

impl Workspace {
    pub fn new(root: impl AsRef<Path>) -> Result<Self, WorkspaceError> {
        let root_str = root.as_ref().to_string_lossy();
        if root_str.trim().is_empty() {
            return Err(WorkspaceError::EmptyRoot);
        }

        let canonical_root = fs::canonicalize(root.as_ref())?;
        let meta = fs::metadata(&canonical_root)?;
        if !meta.is_dir() {
            return Err(WorkspaceError::NotADirectory(
                canonical_root.display().to_string(),
            ));
        }

        Ok(Self {
            root: clean_path(&canonical_root),
        })
    }

    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Resolves `requested_path` inside the workspace root, allowing non-existent trailing
    /// segments while ensuring all existing ancestors and symlinks remain confined.
    pub fn resolve(&self, requested_path: &str) -> Result<PathBuf, WorkspaceError> {
        if requested_path.trim().is_empty() {
            return Err(WorkspaceError::EmptyPath);
        }

        let req = Path::new(requested_path);
        let candidate = if req.is_absolute() {
            clean_path(req)
        } else {
            clean_path(&self.root.join(req))
        };

        if !self.is_within_root(&candidate) {
            return Err(WorkspaceError::PathEscapesRoot(requested_path.to_string()));
        }

        let resolved = resolve_symlinks_allow_missing(&candidate)?;
        if !self.is_within_root(&resolved) {
            return Err(WorkspaceError::PathEscapesRoot(format!(
                "{requested_path} -> {}",
                resolved.display()
            )));
        }

        Ok(resolved)
    }

    /// Resolves `cwd` for command execution. `None` or blank defaults to workspace root.
    pub fn resolve_cwd(&self, cwd: Option<&str>) -> Result<PathBuf, WorkspaceError> {
        let Some(raw) = cwd.map(str::trim).filter(|s| !s.is_empty()) else {
            return Ok(self.root.clone());
        };

        let resolved = self.resolve(raw)?;
        match fs::metadata(&resolved) {
            Ok(meta) if meta.is_dir() => Ok(resolved),
            Ok(_) => Err(WorkspaceError::InvalidCwd(raw.to_string())),
            Err(e) if e.kind() == io::ErrorKind::NotFound => {
                Err(WorkspaceError::InvalidCwd(raw.to_string()))
            }
            Err(e) => Err(WorkspaceError::Io(e)),
        }
    }

    fn is_within_root(&self, target: &Path) -> bool {
        target.starts_with(&self.root)
    }
}

/// Normalizes paths lexically without touching the filesystem and strips Windows verbatim
/// `\\?\` prefixes so user-supplied paths and `fs::canonicalize` paths share prefix form.
fn clean_path(path: &Path) -> PathBuf {
    #[cfg(windows)]
    let normalized_storage = strip_windows_verbatim_prefix(path);
    #[cfg(windows)]
    let path = normalized_storage.as_path();

    let mut out = PathBuf::new();
    let is_abs = path.is_absolute();

    for comp in path.components() {
        match comp {
            Component::Prefix(p) => out.push(p.as_os_str()),
            Component::RootDir => out.push(Component::RootDir.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => {
                let can_pop = matches!(out.components().next_back(), Some(Component::Normal(_)));
                if can_pop {
                    out.pop();
                } else if !is_abs {
                    out.push(Component::ParentDir.as_os_str());
                }
            }
            Component::Normal(seg) => out.push(seg),
        }
    }

    if out.as_os_str().is_empty() {
        PathBuf::from(".")
    } else {
        out
    }
}

#[cfg(windows)]
fn strip_windows_verbatim_prefix(path: &Path) -> PathBuf {
    let raw = path.to_string_lossy();
    if let Some(rest) = raw.strip_prefix(r"\\?\UNC\") {
        return PathBuf::from(format!(r"\\{rest}"));
    }
    if let Some(rest) = raw.strip_prefix(r"\\?\") {
        return PathBuf::from(rest);
    }
    path.to_path_buf()
}

fn resolve_symlinks_allow_missing(target: &Path) -> Result<PathBuf, WorkspaceError> {
    let mut current = clean_path(target);
    let mut missing_segments: Vec<OsString> = Vec::new();
    let mut symlink_hops = 0usize;

    loop {
        match fs::canonicalize(&current) {
            Ok(mut resolved) => {
                for seg in missing_segments.into_iter().rev() {
                    resolved.push(seg);
                }
                return Ok(clean_path(&resolved));
            }
            Err(err) if err.kind() == io::ErrorKind::NotFound => {
                // Follow dangling symlinks explicitly so an escaping dangling symlink is caught.
                if let Ok(meta) = fs::symlink_metadata(&current) {
                    if meta.file_type().is_symlink() {
                        symlink_hops += 1;
                        if symlink_hops > MAX_SYMLINK_HOPS {
                            return Err(WorkspaceError::Io(io::Error::new(
                                io::ErrorKind::InvalidInput,
                                "too many levels of symbolic links",
                            )));
                        }
                        let link_target = fs::read_link(&current)?;
                        current = if link_target.is_absolute() {
                            clean_path(&link_target)
                        } else if let Some(parent) = current.parent() {
                            clean_path(&parent.join(link_target))
                        } else {
                            clean_path(&link_target)
                        };
                        continue;
                    }
                }

                let Some(parent) = current.parent() else {
                    return Err(WorkspaceError::Io(err));
                };
                if parent == current {
                    return Err(WorkspaceError::Io(err));
                }
                let Some(file_name) = current.file_name() else {
                    return Err(WorkspaceError::Io(err));
                };
                missing_segments.push(file_name.to_os_string());
                current = parent.to_path_buf();
            }
            Err(err) => return Err(WorkspaceError::Io(err)),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::{SystemTime, UNIX_EPOCH};

    struct TempDirGuard(PathBuf);

    impl Drop for TempDirGuard {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    fn make_temp_pair() -> (TempDirGuard, PathBuf, PathBuf) {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let base = std::env::temp_dir().join(format!("ws_test_{}_{}", std::process::id(), nanos));
        let ws = base.join("project");
        let outside = base.join("outside");
        fs::create_dir_all(ws.join("internal")).unwrap();
        fs::create_dir_all(&outside).unwrap();
        fs::write(ws.join("main.rs"), "fn main() {}").unwrap();
        fs::write(outside.join("secret.txt"), "secret").unwrap();
        (TempDirGuard(base), ws, outside)
    }

    #[test]
    fn resolves_inside_and_rejects_traversal_and_symlinks() {
        let (guard, ws_dir, outside_dir) = make_temp_pair();
        let base = &guard.0;
        let ws = Workspace::new(&ws_dir).unwrap();

        assert!(ws.resolve("main.rs").is_ok());
        assert!(ws.resolve("internal/new_file.rs").is_ok());
        assert!(ws.resolve("internal/../main.rs").is_ok());
        assert!(ws.resolve("").is_err());
        assert!(ws.resolve("   ").is_err());
        assert!(ws.resolve("../../outside/secret.txt").is_err());
        assert!(ws
            .resolve(&outside_dir.join("secret.txt").to_string_lossy())
            .is_err());

        // Prefix-collision sibling directory must fail.
        let sibling = base.join("project_evil");
        fs::create_dir_all(&sibling).unwrap();
        assert!(ws.resolve(&sibling.to_string_lossy()).is_err());

        assert!(ws.resolve_cwd(None).is_ok());
        assert!(ws.resolve_cwd(Some("   ")).is_ok());
        assert!(ws.resolve_cwd(Some("internal")).is_ok());
        assert!(ws.resolve_cwd(Some("main.rs")).is_err());
        assert!(ws.resolve_cwd(Some("nonexistent_dir")).is_err());

        #[cfg(unix)]
        {
            use std::os::unix::fs::symlink;
            let escape_link = ws_dir.join("escape_link");
            symlink(&outside_dir, &escape_link).unwrap();
            assert!(ws.resolve("escape_link/secret.txt").is_err());
            assert!(ws.resolve("escape_link/new_payload.txt").is_err());
            assert!(ws.resolve_cwd(Some("escape_link")).is_err());

            let dangling_escape = ws_dir.join("dangling_escape");
            symlink(outside_dir.join("missing.txt"), &dangling_escape).unwrap();
            assert!(ws.resolve("dangling_escape").is_err());
        }
    }
}
