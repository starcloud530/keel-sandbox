# internal/sandbox

## 1. 职责

一间沙箱房间的服务端实现：模式与路径策略、bubblewrap / seatbelt、文件、一次性命令与后台作业、持久 shell、房间级环境变量、审批，以及语言运行时探测。

## 2. 怎么用

入口是 `Open`。HTTP 层只使用 `Sandbox` 上的 `Files`、`Commands`、`Shells`、`Env`，以及 `Info`、`Kill`。

```bash
go test ./internal/sandbox/
```

`cgroup=systemd-user` 时，外层 `systemd-run --user --scope` 要能连上 user D-Bus。`XDG_RUNTIME_DIR` 和 `DBUS_SESSION_BUS_ADDRESS` 从 keel-sandbox 进程环境读取，只放进这次 `systemd-run` 的环境。`--scope` 会把该环境继承给它 fork 出来的命令，所以内层改为 `/usr/bin/env -i` 加上清洗后的沙箱环境。前台命令、后台作业、技能命令和持久 shell 都走 `commandLaunch`。

单元使用 `ProtectHome=read-only` 或 `ProtectHome=true` 时，服务看不到原来的 `/run/user/<uid>`。这两个变量写在服务进程上（例如 `agentos-sandbox.service` 的 `Environment=`）。房间 env 不能代替这份宿主机配置。

## 3. 放什么

与「房间里能做什么」直接相关的 Go 代码和同包测试。

| 文件 | 内容 |
|------|------|
| `sandbox.go`、`types.go` | 房间、模式、`/info` 载荷 |
| `path.go` | 路径解析与写权限 |
| `confine.go`、`childenv.go` | `Confiner`（`bwrap` 白名单挂载 / `Seatbelt` 最小权限与跨房间禁读）与子进程干净环境构建 |
| `egress.go`、`credentials.go`、`netbridge*.go` | 宿主机受控 HTTP/CONNECT 出口代理（防 SSRF / DNS 重绑定）、盒外凭证代填网关 `CredentialStore` 与 Linux `--unshare-net` 桥接 |
| `rooms.go`、`rooms_exec.go` | 多租户房间池 `RoomManager`（高熵句柄哈希、软休眠唤醒、TTL 硬到期、重启对账、`/exec` 与 `/cancel`） |
| `cgroup.go`、`concurrency.go` | Linux `cgroup v2` 瞬态 scope 配额；`systemd-user` 下宿主机 user bus 只交给外层 `systemd-run`；并发闸门 `ExecGate` 与单房间槽 `RoomSlot` |
| `files.go` | 列目录、读、写、片段替换（拒绝直接访问受保护机密路径） |
| `commands.go` | 一次性命令与后台作业 |
| `shells.go` | 持久 bash |
| `env.go` | 盒外房间环境变量存储（平滑迁移工作区旧 `.agentos/env.json`） |
| `approve.go` | 自动放行、webhook、全拒绝 |
| `runtimes.go` | Python / node / go 探测 |
| `output.go` | 命令输出截断 |

运行时数据写在调用方指定的工作区，不在本目录：`.agentos/env.json`（权限 0600，明文）、`.agentos/shells/`、`.agentos/python-runtimes.json`。

## 4. 不放什么

HTTP 路由、鉴权、技能 URL 拉取与白名单（在 `internal/server`）。不要把工作区样例、`.agentos` 数据或密钥提交到这里。不要把宿主机 `XDG_RUNTIME_DIR`、`DBUS_SESSION_BUS_ADDRESS` 放进 `safeHostEnvKeys`，也不要把 `/run/user` 挂进沙箱；user bus 只留在外层 `systemd-run --user`。
