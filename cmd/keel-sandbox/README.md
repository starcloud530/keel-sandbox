# cmd/keel-sandbox

## 1. 职责

`keel-sandbox` 进程入口。子命令只有 `serve` 和 `version`。`serve` 打开一间沙箱房间并监听 HTTP。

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

常用开关：`--skill-allow-prefix`（可重复）、`--auto-approve`、`--approve-webhook`。未在命令行给出时，可读 `KEEL_SANDBOX_MODE`、`KEEL_SANDBOX_SKILL_ALLOW_PREFIXES`、`KEEL_SANDBOX_AUTO_APPROVE`、`KEEL_SANDBOX_APPROVE_WEBHOOK`。API 密钥来自 `KEEL_SANDBOX_API_KEY`，未设置时回退到 `AGENTOS_SANDBOX_API_KEY`。Docker 镜像的 ENTRYPOINT 调用同一个二进制，`--runtime docker` 时默认允许无 bubblewrap 的降级。

## 3. 放什么

`main.go`：flag 解析、创建工作区、选择审批器（自动放行、webhook，或无 webhook 时全拒绝）、调用 `sandbox.Open` 与 `server.New`。版本号常量也在这里。

## 4. 不放什么

路由、文件与命令实现、隔离策略。HTTP handler 和 bwrap 逻辑不要写进这个包。
