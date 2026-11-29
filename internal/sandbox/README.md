# internal/sandbox

## 1. 职责

一间沙箱房间的服务端实现：模式与路径策略、bubblewrap / seatbelt、文件、一次性命令与后台作业、持久 shell、房间级环境变量、审批，以及语言运行时探测。

## 2. 怎么用

入口是 `Open`。HTTP 层只使用 `Sandbox` 上的 `Files`、`Commands`、`Shells`、`Env`，以及 `Info`、`Kill`。

```bash
go test ./internal/sandbox/
```

## 3. 放什么

与「房间里能做什么」直接相关的 Go 代码和同包测试。

| 文件 | 内容 |
|------|------|
| `sandbox.go`、`types.go` | 房间、模式、`/info` 载荷 |
| `path.go` | 路径解析与写权限 |
| `confine.go`、`childenv.go` | `Confiner`（`bwrap` 白名单挂载 / `Seatbelt` 最小权限与跨房间禁读）与子进程干净环境构建 |
| `egress.go`、`credentials.go`、`netbridge*.go` | 宿主机受控 HTTP/CONNECT 出口代理（防 SSRF / DNS 重绑定）、盒外凭证代填网关 `CredentialStore` 与 Linux `--unshare-net` 桥接 |
| `rooms.go`、`rooms_exec.go` | 多租户房间池 `RoomManager`（高熵句柄哈希、软休眠唤醒、TTL 硬到期、重启对账、`/exec` 与 `/cancel`） |
| `cgroup.go`、`concurrency.go` | Linux `cgroup v2` 瞬态 scope 配额封装、宿主机全局并发闸门 `ExecGate` 与单房间串行槽 `RoomSlot` |
| `files.go` | 列目录、读、写、片段替换（拒绝直接访问受保护机密路径） |
| `commands.go` | 一次性命令与后台作业 |
| `shells.go` | 持久 bash |
| `env.go` | 盒外房间环境变量存储（平滑迁移工作区旧 `.agentos/env.json`） |
| `approve.go` | 自动放行、webhook、全拒绝 |
| `runtimes.go` | Python / node / go 探测 |
| `output.go` | 命令输出截断 |

运行时数据写在调用方指定的工作区，不在本目录：`.agentos/env.json`（权限 0600，明文）、`.agentos/shells/`、`.agentos/python-runtimes.json`。

## 4. 不放什么

HTTP 路由、鉴权、技能 URL 拉取与白名单（在 `internal/server`）。不要把工作区样例、`.agentos` 数据或密钥提交到这里。
