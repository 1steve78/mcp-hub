use std::path::Path;
use std::process::Stdio;
use std::time::{Duration, Instant};
use tokio::io::{AsyncRead, AsyncReadExt};
use tokio::process::Command;

const POST_KILL_DRAIN_GRACE: Duration = Duration::from_millis(500);

#[derive(Clone, Debug)]
pub struct ExecConfig {
    pub shell: String,
    pub shell_flag: String,
    pub default_timeout: Duration,
    pub max_timeout: Duration,
    pub max_output_bytes: usize,
}

impl Default for ExecConfig {
    fn default() -> Self {
        #[cfg(windows)]
        let (shell, shell_flag) = ("cmd".to_string(), "/C".to_string());
        #[cfg(not(windows))]
        let (shell, shell_flag) = ("/bin/bash".to_string(), "-c".to_string());

        Self {
            shell,
            shell_flag,
            default_timeout: Duration::from_secs(30),
            max_timeout: Duration::from_secs(300),
            max_output_bytes: 64 * 1024, // 64 KiB per stream
        }
    }
}

#[derive(Debug)]
pub struct ExecOutcome {
    pub stdout: String,
    pub stderr: String,
    pub exit_code: i32,
    pub timed_out: bool,
    pub truncated: bool,
    pub duration_ms: u64,
}

#[derive(Debug, thiserror::Error)]
pub enum ExecError {
    #[error("failed to spawn command: {0}")]
    Spawn(#[from] std::io::Error),
}

/// Runs `command` inside `cwd` using the configured shell, enforcing `timeout`
/// and per-stream output caps while preserving partial output on timeout.
pub async fn run_command(
    command: &str,
    cwd: &Path,
    timeout: Duration,
    cfg: &ExecConfig,
) -> Result<ExecOutcome, ExecError> {
    let started = Instant::now();

    let mut cmd = Command::new(&cfg.shell);
    cmd.arg(&cfg.shell_flag)
        .arg(command)
        .current_dir(cwd)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .kill_on_drop(true);

    #[cfg(unix)]
    unsafe {
        cmd.pre_exec(|| {
            // Isolate the shell and descendants into their own process group so timeout
            // kills clean up pipelines/background children holding stdout/stderr pipes.
            if libc::setpgid(0, 0) != 0 {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        });
    }

    let mut child = cmd.spawn()?;
    let pid = child.id();

    let stdout_pipe = child.stdout.take();
    let stderr_pipe = child.stderr.take();
    let cap = cfg.max_output_bytes;

    let mut stdout_task = tokio::spawn(async move { read_capped(stdout_pipe, cap).await });
    let mut stderr_task = tokio::spawn(async move { read_capped(stderr_pipe, cap).await });

    let (status_opt, timed_out) = match tokio::time::timeout(timeout, child.wait()).await {
        Ok(res) => (Some(res?), false),
        Err(_) => {
            kill_process_tree(pid).await;
            let _ = child.kill().await;
            let _ = tokio::time::timeout(Duration::from_secs(2), child.wait()).await;
            (None, true)
        }
    };

    let (stdout, out_trunc) = join_reader(&mut stdout_task, timed_out).await;
    let (stderr, err_trunc) = join_reader(&mut stderr_task, timed_out).await;

    let exit_code = if timed_out {
        124 // Matches GNU timeout(1) convention
    } else if let Some(status) = status_opt {
        extract_exit_code(&status)
    } else {
        -1
    };

    Ok(ExecOutcome {
        stdout,
        stderr,
        exit_code,
        timed_out,
        truncated: out_trunc || err_trunc,
        duration_ms: u64::try_from(started.elapsed().as_millis()).unwrap_or(u64::MAX),
    })
}

async fn join_reader(
    handle: &mut tokio::task::JoinHandle<(String, bool)>,
    timed_out: bool,
) -> (String, bool) {
    if !timed_out {
        return handle.await.unwrap_or_default();
    }

    match tokio::time::timeout(POST_KILL_DRAIN_GRACE, &mut *handle).await {
        Ok(Ok(res)) => res,
        _ => {
            handle.abort();
            (String::new(), false)
        }
    }
}

async fn read_capped<R: AsyncRead + Unpin>(
    mut reader: Option<R>,
    max_bytes: usize,
) -> (String, bool) {
    let Some(mut r) = reader.take() else {
        return (String::new(), false);
    };

    let mut buf = Vec::with_capacity(max_bytes.min(8192));
    let mut chunk = [0u8; 4096];
    let mut truncated = false;

    loop {
        match r.read(&mut chunk).await {
            Ok(0) => break,
            Ok(n) => {
                if buf.len() < max_bytes {
                    let remaining = max_bytes - buf.len();
                    let take = n.min(remaining);
                    buf.extend_from_slice(&chunk[..take]);
                    if take < n {
                        truncated = true;
                    }
                } else {
                    truncated = true;
                }
            }
            Err(_) => break,
        }
    }

    let mut text = String::from_utf8_lossy(&buf).into_owned();
    if truncated {
        text.push_str(&format!("\n... [output truncated at {} bytes]", max_bytes));
    }
    (text, truncated)
}

#[cfg(unix)]
async fn kill_process_tree(pid: Option<u32>) {
    if let Some(p) = pid {
        unsafe {
            libc::kill(-(p as libc::pid_t), libc::SIGKILL);
        }
    }
}

#[cfg(windows)]
async fn kill_process_tree(pid: Option<u32>) {
    if let Some(p) = pid {
        let _ = Command::new("taskkill")
            .args(["/F", "/T", "/PID", &p.to_string()])
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .await;
    }
}

#[cfg(unix)]
fn extract_exit_code(status: &std::process::ExitStatus) -> i32 {
    use std::os::unix::process::ExitStatusExt;
    status
        .code()
        .unwrap_or_else(|| status.signal().map(|sig| 128 + sig).unwrap_or(-1))
}

#[cfg(not(unix))]
fn extract_exit_code(status: &std::process::ExitStatus) -> i32 {
    status.code().unwrap_or(-1)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::time::{SystemTime, UNIX_EPOCH};

    struct TempDirGuard(std::path::PathBuf);
    impl Drop for TempDirGuard {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    fn temp_cwd() -> TempDirGuard {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let dir = std::env::temp_dir().join(format!("exec_test_{}_{}", std::process::id(), nanos));
        fs::create_dir_all(&dir).unwrap();
        TempDirGuard(dir)
    }

    #[tokio::test]
    async fn runs_command_and_captures_exit_code_and_streams() {
        let dir = temp_cwd();
        let cfg = ExecConfig::default();

        #[cfg(windows)]
        let cmd = "echo hello_out & echo hello_err 1>&2 & exit /b 7";
        #[cfg(not(windows))]
        let cmd = "echo hello_out; echo hello_err >&2; exit 7";

        let out = run_command(cmd, &dir.0, Duration::from_secs(5), &cfg)
            .await
            .unwrap();
        assert!(!out.timed_out);
        assert!(!out.truncated);
        assert_eq!(out.exit_code, 7);
        assert!(out.stdout.contains("hello_out"), "stdout={:?}", out.stdout);
        assert!(out.stderr.contains("hello_err"), "stderr={:?}", out.stderr);
    }

    #[tokio::test]
    async fn enforces_output_cap_and_marks_truncated() {
        let dir = temp_cwd();
        let cfg = ExecConfig {
            max_output_bytes: 32,
            ..ExecConfig::default()
        };

        #[cfg(windows)]
        let cmd = "echo 01234567890123456789012345678901234567890123456789";
        #[cfg(not(windows))]
        let cmd = "printf '0123456789%.0s' 1 2 3 4 5 6";

        let out = run_command(cmd, &dir.0, Duration::from_secs(5), &cfg)
            .await
            .unwrap();
        assert!(out.truncated);
        assert!(out.stdout.contains("[output truncated at 32 bytes]"));
    }

    #[tokio::test]
    async fn kills_timed_out_command_and_reports_partial_output() {
        let dir = temp_cwd();
        let cfg = ExecConfig::default();

        #[cfg(windows)]
        let cmd = "echo started & ping -n 6 127.0.0.1 >nul";
        #[cfg(not(windows))]
        let cmd = "echo started; sleep 5";

        let out = run_command(cmd, &dir.0, Duration::from_millis(250), &cfg)
            .await
            .unwrap();
        assert!(out.timed_out);
        assert_eq!(out.exit_code, 124);
        assert!(out.stdout.contains("started"), "stdout={:?}", out.stdout);
    }
}
