# cmd/keel-sandbox

## 1. 职责

`keel-sandbox` 进程入口。公开子命令为 `serve` 和 `version`（另有供 Linux `bwrap --unshare-net` 盒内转发代理使用的内部子命令 `__netns-bridge`）。`serve` 打开一间沙箱房间并监听 HTTP。

## 2. 怎么用

```bash
go run ./cmd/keel-sandbox serve \
  --runtime local \
  --sandbox-mode workspace-write \
  --paths workspace \
  --workspace /tmp/ws \
  --addr :8787 \
  --allow-fallback
```

常用开关：`--rooms-root`（多租户房间池根目录，须与 `--workspace` 互不嵌套）、`--vault-dir`（默认房间盒外机密 Vault 目录）、`--max-rooms`、`--room-fg-concurrency`、`--max-active-exec`、`--max-bg-per-room`、`--max-active-bg`、`--room-ttl`、`--room-idle-timeout`、`--total-memory-max-mb`、`--room-memory-max-mb`、`--room-cpu-quota`、`--room-tasks-max`、`--require-cgroup`、`--ro-mount`（可重复，只读共享宿主机工具链）、`--egress-allow-domain`（可重复，限制出网域名白名单）、`--skill-allow-prefix`（可重复）、`--auto-approve`、`--approve-webhook`。对应环境变量支持 `KEEL_SANDBOX_*`。API 密钥来自 `KEEL_SANDBOX_API_KEY`，未设置时回退到 `AGENTOS_SANDBOX_API_KEY`。宿主机默认 Fail-Closed；仅在容器内运行 `--runtime docker` 或显式传 `--allow-fallback` 时允许无内核隔离降级。

`cgroup=systemd-user`（日志里的 `cgroup=systemd-user`）要求服务进程自己带有 `XDG_RUNTIME_DIR` 和 `DBUS_SESSION_BUS_ADDRESS`。`ProtectHome=read-only` 与 `ProtectHome=true` 都会让服务看不到原来的 `/run/user/<uid>`，user D-Bus 套接字因此要靠这两个变量指过去，例如：

```
Environment=XDG_RUNTIME_DIR=/run/user/1000
Environment=DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus
```

这两个变量属于 keel-sandbox 进程和外层 `systemd-run --user`。沙箱命令拿不到服务进程上的这份值。房间 `/env` 不能拿来代替单元配置。

## 3. 放什么

`main.go`：flag 解析、创建工作区、选择审批器（自动放行、webhook，或无 webhook 时全拒绝）、调用 `sandbox.Open` 与 `server.New`。版本号常量也在这里。

## 4. 不放什么

路由、文件与命令实现、隔离策略。HTTP handler 和 bwrap 逻辑不要写进这个包。
