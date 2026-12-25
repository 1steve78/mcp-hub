# syntax=docker/dockerfile:1

# Override with immutable @sha256:... digests in CI, e.g.:
#   --build-arg RUST_IMAGE=rust:1.85-slim-bookworm@sha256:...
#   --build-arg KALI_IMAGE=kalilinux/kali-rolling@sha256:...
#   --build-arg WORKER_SHA256=<expected-sha256-of-sandbox-worker>
ARG RUST_IMAGE=rust:1.85-slim-bookworm
ARG KALI_IMAGE=kalilinux/kali-rolling

# --- Stage 1: Reproducible static worker binary (cached independently of Kali churn) ---
FROM ${RUST_IMAGE} AS worker-builder
WORKDIR /src

RUN rustup target add x86_64-unknown-linux-musl \
    && apt-get update \
    && apt-get install -y --no-install-recommends musl-tools \
    && rm -rf /var/lib/apt/lists/*

COPY Cargo.toml Cargo.lock ./
COPY src ./src

RUN cargo build --release --locked --target x86_64-unknown-linux-musl \
    && sha256sum target/x86_64-unknown-linux-musl/release/sandbox-worker > /tmp/sandbox-worker.sha256

# --- Stage 2: Kali runtime (no Rust toolchain; copies & digest-verifies the pinned binary) ---
FROM ${KALI_IMAGE} AS runtime

ARG WORKER_SHA256=""

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates bash coreutils \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --shell /bin/bash sandbox \
    && mkdir -p /workspace \
    && chown sandbox:sandbox /workspace

COPY --from=worker-builder /src/target/x86_64-unknown-linux-musl/release/sandbox-worker /usr/local/bin/sandbox-worker

RUN if [ -n "$WORKER_SHA256" ]; then \
      echo "${WORKER_SHA256}  /usr/local/bin/sandbox-worker" | sha256sum -c -; \
    fi \
    && chmod 0755 /usr/local/bin/sandbox-worker

USER sandbox
WORKDIR /workspace

ENV SANDBOX_WORKSPACE=/workspace \
    SANDBOX_LISTEN_ADDR=0.0.0.0:8080 \
    SANDBOX_SHELL=/bin/bash

EXPOSE 8080

HEALTHCHECK --interval=10s --timeout=3s --retries=3 \
  CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/8080 && printf 'GET /healthz HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n' >&3 && grep -q '200 OK' <&3"]

ENTRYPOINT ["/usr/local/bin/sandbox-worker"]
