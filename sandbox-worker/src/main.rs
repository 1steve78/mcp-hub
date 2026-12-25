mod executor;
mod workspace;

use axum::{
    extract::{DefaultBodyLimit, State},
    http::StatusCode,
    response::{IntoResponse, Response},
    routing::{get, post},
    Json, Router,
};
use executor::{run_command, ExecConfig};
use serde::{Deserialize, Serialize};
use std::{net::SocketAddr, sync::Arc, time::Duration};
use tracing::{info, warn};
use workspace::{Workspace, WorkspaceError};

const MAX_REQUEST_BODY_BYTES: usize = 64 * 1024;

#[derive(Clone)]
struct AppState {
    workspace: Workspace,
    exec_cfg: ExecConfig,
}

#[derive(Serialize)]
struct HealthResponse {
    status: &'static str,
    workspace: String,
}

#[derive(Deserialize)]
struct ExecuteRequest {
    command: String,
    timeout: Option<u64>,
    cwd: Option<String>,
}

#[derive(Serialize)]
struct ExecuteResponse {
    stdout: String,
    stderr: String,
    exit_code: i32,
    timed_out: bool,
    truncated: bool,
    duration_ms: u64,
}

#[derive(Serialize)]
struct ErrorBody {
    error: String,
    code: &'static str,
}

enum ApiError {
    BadRequest(&'static str, String),
    Forbidden(&'static str, String),
    ServiceUnavailable(String),
    Internal(String),
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let (status, code, msg) = match self {
            ApiError::BadRequest(c, m) => (StatusCode::BAD_REQUEST, c, m),
            ApiError::Forbidden(c, m) => (StatusCode::FORBIDDEN, c, m),
            ApiError::ServiceUnavailable(m) => (StatusCode::SERVICE_UNAVAILABLE, "unhealthy", m),
            ApiError::Internal(m) => (StatusCode::INTERNAL_SERVER_ERROR, "internal_error", m),
        };
        (status, Json(ErrorBody { error: msg, code })).into_response()
    }
}

fn build_router(state: Arc<AppState>) -> Router {
    Router::new()
        .route("/healthz", get(healthz))
        .route("/execute", post(execute))
        .layer(DefaultBodyLimit::max(MAX_REQUEST_BODY_BYTES))
        .with_state(state)
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env()
                .unwrap_or_else(|_| "sandbox_worker=info".into()),
        )
        .json()
        .init();

    let workspace_root =
        std::env::var("SANDBOX_WORKSPACE").unwrap_or_else(|_| "/workspace".to_string());
    let listen_addr: SocketAddr = std::env::var("SANDBOX_LISTEN_ADDR")
        .unwrap_or_else(|_| "127.0.0.1:8080".to_string())
        .parse()?;

    let mut exec_cfg = ExecConfig::default();
    if let Ok(shell) = std::env::var("SANDBOX_SHELL") {
        if !shell.trim().is_empty() {
            exec_cfg.shell = shell;
        }
    }
    if let Ok(flag) = std::env::var("SANDBOX_SHELL_FLAG") {
        if !flag.trim().is_empty() {
            exec_cfg.shell_flag = flag;
        }
    }
    if let Ok(cap) = std::env::var("SANDBOX_MAX_OUTPUT_BYTES") {
        exec_cfg.max_output_bytes = cap.parse()?;
    }
    if let Ok(def_t) = std::env::var("SANDBOX_DEFAULT_TIMEOUT_SECS") {
        exec_cfg.default_timeout = Duration::from_secs(def_t.parse()?);
    }
    if let Ok(max_t) = std::env::var("SANDBOX_MAX_TIMEOUT_SECS") {
        exec_cfg.max_timeout = Duration::from_secs(max_t.parse()?);
    }

    let workspace = Workspace::new(&workspace_root)?;
    info!(
        workspace = %workspace.root().display(),
        listen = %listen_addr,
        "starting sandbox-worker"
    );

    let state = Arc::new(AppState {
        workspace,
        exec_cfg,
    });
    let app = build_router(state);

    let listener = tokio::net::TcpListener::bind(listen_addr).await?;
    axum::serve(listener, app)
        .with_graceful_shutdown(shutdown_signal())
        .await?;

    Ok(())
}

async fn healthz(State(state): State<Arc<AppState>>) -> Result<Json<HealthResponse>, ApiError> {
    let root = state.workspace.root();
    match std::fs::metadata(root) {
        Ok(meta) if meta.is_dir() => Ok(Json(HealthResponse {
            status: "ok",
            workspace: root.display().to_string(),
        })),
        Ok(_) => Err(ApiError::ServiceUnavailable(
            "workspace root is no longer a directory".into(),
        )),
        Err(e) => Err(ApiError::ServiceUnavailable(format!(
            "workspace root unavailable: {e}"
        ))),
    }
}

async fn execute(
    State(state): State<Arc<AppState>>,
    Json(req): Json<ExecuteRequest>,
) -> Result<Json<ExecuteResponse>, ApiError> {
    if req.command.trim().is_empty() {
        return Err(ApiError::BadRequest(
            "empty_command",
            "command cannot be empty".into(),
        ));
    }

    let timeout = match req.timeout {
        None => state.exec_cfg.default_timeout,
        Some(0) => {
            return Err(ApiError::BadRequest(
                "invalid_timeout",
                "timeout must be greater than 0 seconds".into(),
            ));
        }
        Some(secs) => {
            let requested = Duration::from_secs(secs);
            if requested > state.exec_cfg.max_timeout {
                return Err(ApiError::BadRequest(
                    "timeout_exceeds_limit",
                    format!(
                        "timeout {}s exceeds max {}s",
                        secs,
                        state.exec_cfg.max_timeout.as_secs()
                    ),
                ));
            }
            requested
        }
    };

    let resolved_cwd = state
        .workspace
        .resolve_cwd(req.cwd.as_deref())
        .map_err(|err| {
            warn!(error = %err, requested_cwd = ?req.cwd, "rejected cwd");
            match err {
                WorkspaceError::PathEscapesRoot(_) => {
                    ApiError::Forbidden("path_escapes_workspace", err.to_string())
                }
                WorkspaceError::InvalidCwd(_) | WorkspaceError::EmptyPath => {
                    ApiError::BadRequest("invalid_cwd", err.to_string())
                }
                other => ApiError::Internal(other.to_string()),
            }
        })?;

    let outcome = run_command(&req.command, &resolved_cwd, timeout, &state.exec_cfg)
        .await
        .map_err(|e| ApiError::Internal(e.to_string()))?;

    info!(
        cwd = %resolved_cwd.display(),
        exit_code = outcome.exit_code,
        timed_out = outcome.timed_out,
        truncated = outcome.truncated,
        duration_ms = outcome.duration_ms,
        "executed command"
    );

    Ok(Json(ExecuteResponse {
        stdout: outcome.stdout,
        stderr: outcome.stderr,
        exit_code: outcome.exit_code,
        timed_out: outcome.timed_out,
        truncated: outcome.truncated,
        duration_ms: outcome.duration_ms,
    }))
}

async fn shutdown_signal() {
    let _ = tokio::signal::ctrl_c().await;
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::path::PathBuf;
    use std::time::{SystemTime, UNIX_EPOCH};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::{TcpListener, TcpStream};

    struct TempDirGuard(PathBuf);
    impl Drop for TempDirGuard {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }

    async fn spawn_test_server() -> (SocketAddr, TempDirGuard, tokio::task::JoinHandle<()>) {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap()
            .as_nanos();
        let ws = std::env::temp_dir().join(format!("srv_test_{}_{}", std::process::id(), nanos));
        fs::create_dir_all(ws.join("sub")).unwrap();

        let state = Arc::new(AppState {
            workspace: Workspace::new(&ws).unwrap(),
            exec_cfg: ExecConfig::default(),
        });
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let app = build_router(state);
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, app).await;
        });
        (addr, TempDirGuard(ws), handle)
    }

    async fn send_raw_http(addr: SocketAddr, request: String) -> (u16, String) {
        let mut stream = TcpStream::connect(addr).await.unwrap();
        stream.write_all(request.as_bytes()).await.unwrap();
        stream.flush().await.unwrap();

        let mut resp = Vec::new();
        stream.read_to_end(&mut resp).await.unwrap();
        let text = String::from_utf8(resp).unwrap();
        let (head, body) = text
            .split_once("\r\n\r\n")
            .unwrap_or_else(|| panic!("invalid HTTP response: {text:?}"));
        let status_line = head.lines().next().unwrap();
        let code: u16 = status_line
            .split_whitespace()
            .nth(1)
            .unwrap()
            .parse()
            .unwrap();
        (code, body.to_string())
    }

    #[tokio::test]
    async fn healthz_and_execute_enforce_workspace_boundary() {
        let (addr, _ws, handle) = spawn_test_server().await;

        let (code, body) = send_raw_http(
            addr,
            format!("GET /healthz HTTP/1.1\r\nHost: {addr}\r\nConnection: close\r\n\r\n"),
        )
        .await;
        assert_eq!(code, 200);
        let health: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(health["status"], "ok");

        let exec_payload = serde_json::json!({
            "command": "echo sandbox_ok",
            "timeout": 5,
            "cwd": "sub"
        })
        .to_string();
        let (code, body) = send_raw_http(
            addr,
            format!(
                "POST /execute HTTP/1.1\r\nHost: {addr}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                exec_payload.len(),
                exec_payload
            ),
        )
        .await;
        assert_eq!(code, 200);
        let exec_res: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(exec_res["exit_code"], 0);
        assert!(exec_res["stdout"].as_str().unwrap().contains("sandbox_ok"));

        let escape_payload = serde_json::json!({
            "command": "echo nope",
            "cwd": "../../outside"
        })
        .to_string();
        let (code, body) = send_raw_http(
            addr,
            format!(
                "POST /execute HTTP/1.1\r\nHost: {addr}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                escape_payload.len(),
                escape_payload
            ),
        )
        .await;
        assert_eq!(code, 403);
        let err_res: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(err_res["code"], "path_escapes_workspace");

        let empty_payload = serde_json::json!({ "command": "   " }).to_string();
        let (code, body) = send_raw_http(
            addr,
            format!(
                "POST /execute HTTP/1.1\r\nHost: {addr}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                empty_payload.len(),
                empty_payload
            ),
        )
        .await;
        assert_eq!(code, 400);
        let bad_res: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert_eq!(bad_res["code"], "empty_command");

        handle.abort();
    }
}
