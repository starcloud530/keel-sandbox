# keel-sandbox — Personal Agent recommended runtime
# Preinstalls python3, node, go (lightweight). Same binary serves in "docker" mode.
FROM golang:1.22-bookworm AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -o /out/keel-sandbox ./cmd/keel-sandbox

FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl bash python3 python3-pip \
      nodejs npm \
    && rm -rf /var/lib/apt/lists/*

# Lightweight Go toolchain for agent tasks (sdk + compiler)
COPY --from=golang:1.22-bookworm /usr/local/go /usr/local/go

ENV PATH="/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
    GOPATH="/home/sandbox/go" \
    KEEL_SANDBOX_MODE=docker

RUN useradd -m -u 1000 -s /bin/bash sandbox \
    && mkdir -p /workspace /home/sandbox/go \
    && chown -R sandbox:sandbox /workspace /home/sandbox

COPY --from=build /out/keel-sandbox /usr/local/bin/keel-sandbox

USER sandbox
WORKDIR /workspace
EXPOSE 8787

# Optional: set KEEL_SANDBOX_API_KEY at runtime
ENTRYPOINT ["keel-sandbox", "serve", "--mode", "docker", "--workspace", "/workspace", "--addr", ":8787"]
