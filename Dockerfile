# keel-sandbox — Personal Agent recommended runtime
# Preinstalls python3, node, go. Prefer bubblewrap when usable; container is isolation fallback.
FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -o /out/keel-sandbox ./cmd/keel-sandbox

FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl bash \
      python3 python3-pip python3-venv \
      nodejs npm \
      bubblewrap \
    && rm -rf /var/lib/apt/lists/*

# Lightweight Go toolchain for agent tasks
COPY --from=golang:1.22-bookworm /usr/local/go /usr/local/go

ENV PATH="/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
    GOPATH="/home/sandbox/go" \
    KEEL_SANDBOX_MODE=docker

# bash -lc (one-shot /commands) resets PATH via /etc/profile; keep toolchains visible.
RUN ln -sf /usr/local/go/bin/go /usr/local/bin/go \
    && ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt \
    && printf '%s\n' 'export PATH="/usr/local/go/bin:/usr/local/bin:$PATH"' > /etc/profile.d/keel-path.sh \
    && useradd -m -u 1000 -s /bin/bash sandbox \
    && mkdir -p /workspace /home/sandbox/go \
    && chown -R sandbox:sandbox /workspace /home/sandbox

COPY --from=build /out/keel-sandbox /usr/local/bin/keel-sandbox

USER sandbox
WORKDIR /workspace
EXPOSE 8787

# Container isolation is the primary boundary; --allow-fallback is on by default for runtime=docker.
# Optional: KEEL_SANDBOX_API_KEY at runtime. Mount host project at /workspace.
ENTRYPOINT ["keel-sandbox", "serve", \
  "--runtime", "docker", \
  "--sandbox-mode", "workspace-write", \
  "--paths", "workspace", \
  "--workspace", "/workspace", \
  "--addr", ":8787"]
