# keel-sandbox

Keel 兼容的 Agent **沙箱 HTTP 运行时**（Go）。

> TypeScript Keel 仓库仍保留 HTTP **客户端**与工具导出（`connectSandboxHttp` / `exportSandboxTools`）；**本仓库是运行时服务**，按同一套 REST 路径挂房间。

支持 **local**（本机进程）与 **docker**（推荐给 Personal Agent）两种部署形态。  
模式：`workspace-write` / `read-only` / `danger-full-access`；路径策略：`workspace` | `all`。

Linux 优先使用 **bubblewrap (`bwrap`)**（最小白名单只读挂载 + `--unshare-pid` + `--unshare-net` + 盒外受控出口代理），macOS 开发机使用 **Seatbelt (`sandbox-exec`)**；宿主机 `local` 部署默认 **Fail-Closed**（无可用内核隔离即拒绝启动，除非显式传 `--allow-fallback` 或 `--sandbox-mode danger-full-access`；Docker 容器内默认以容器为隔离边界）。

Kubernetes / AgentOS UI / Oracle 自动 redeploy：**未实现**，见 [NOTES.md](./NOTES.md)。变更见 [CHANGELOG.md](./CHANGELOG.md)。

产品需求（开箱即用 / 闭环 / 主流基线）：[docs/产品需求-主流沙箱闭环.md](./docs/产品需求-主流沙箱闭环.md)。

## 快速开始

### Local

```bash
go test ./...
go build -o bin/keel-sandbox ./cmd/keel-sandbox

# 本机若无 bwrap，加 --allow-fallback
export KEEL_SANDBOX_API_KEY=dev-secret   # 可选

./bin/keel-sandbox serve \
  --runtime local \
  --sandbox-mode workspace-write \
  --paths workspace \
  --workspace /tmp/ws \
  --ro-mount /opt/toolchains \
  --addr :8787 \
  --skill-allow-prefix /opt/skills
```

### Docker（推荐）

```bash
mkdir -p workspace
# 可选: export KEEL_SANDBOX_API_KEY=dev-secret
# 可选: export KEEL_WORKSPACE=/path/to/your/project
# 可选: export KEEL_SANDBOX_SKILL_ALLOW_PREFIXES=https://cdn.example/skills/

docker compose up --build
```

镜像内工作目录 `/workspace`，预装 **python3 / node / go**，`PATH` 已注入（含 login shell）。  
鉴权环境变量：`KEEL_SANDBOX_API_KEY`（兼容读 `AGENTOS_SANDBOX_API_KEY`）。

## HTTP API

鉴权（仅当设置了 API key）：`Authorization: Bearer <key>` 或 `X-Api-Key: <key>`。  
除 `GET /healthz` 外，设了密钥的路由全部要鉴权（含 `/info`）。

| Method | Path | 说明 |
|--------|------|------|
| GET | `/healthz` | 健康检查（无需鉴权） |
| GET | `/info` | `mode`、`paths`、`workspaceRoot`、`pythonRuntimes`、`defaultPython`、`capabilities.envStore`、`envKeyCount` |
| GET | `/files?path=` | 列目录；可选 `shellId`（相对路径按 shell cwd） |
| GET | `/files/content?path=` | 读文件；可选 `shellId` |
| PUT | `/files/content` | 写文件：`path`、`content`，可选 `shellId` |
| POST | `/files/submit` | 提交技能文件：`bytes`（base64）或白名单 `url`，可选 sha256 跳过 |
| POST | `/files/replace` | 片段替换：`oldText`/`newText`，可选 `replaceAll`/`regex`/`shellId` |
| POST | `/commands` | 跑命令：`command`，可选 `cwd`/`timeoutMs`/`shellId` |
| POST | `/commands/skill` | 执行技能命令；`files` 引用已提交的 path/hash，或旧版 path/url/hash |
| POST | `/shells` | 创建会话级 shell：`path`(PATH)、`export`、`init`、`cwd`、`idleTimeoutMs` |
| GET | `/shells` | 列出 shell（`active`/`dead`） |
| GET | `/env` | 房间级环境变量（secret 值打码为 `***`） |
| PUT | `/env` | 合并写入多个变量；可选 `secrets` |
| PUT | `/env/{key}` | 写入单个变量 |
| DELETE | `/env/{key}` | 删除；不存在则 404 |
| GET | `/credentials` | 列出当前房间盒外凭证代填规则（仅返回脱敏元数据与 `envVar`，不含密钥值） |
| PUT | `/credentials/{name}` | 注册盒外代填规则（`targetUrl`、`headerName`、`headerValue`；密钥永不进盒） |
| DELETE | `/credentials/{name}` | 删除盒外代填规则；不存在则 404 |
| POST | `/commands/jobs` | 后台作业 |
| GET | `/commands/jobs/{id}/output` | 取作业增量输出 |
| DELETE | `/commands/jobs/{id}` | 停作业 |
| POST | `/kill` | 收掉作业与全部活 shell，关闭房间 |
| POST | `/rooms` | 分配多租户独立房间租约（返回高熵不透明 `leaseToken`） |
| GET | `/rooms/{token}` | 查询租约状态（`active` / `hibernated` / `expired` / `released`）与剩余 TTL |
| POST | `/rooms/{token}/renew` | 心跳续租（已到期/已释放租约拒绝复活，返回 `410`） |
| DELETE | `/rooms/{token}` | 校验 `owner` 归属后幂等释放租约（整树杀进程并清理工作区与盒外 Vault） |
| POST | `/rooms/{token}/exec` | 托管执行命令（`async:true` 走独立后台槽位不阻塞前台，支持 `idempotencyKey`、`queueTimeoutMs`） |
| GET | `/rooms/{token}/exec/{execId}` | 查询托管执行状态（`running`/`completed`/`timeout`/`cancelled`/`expired`） |
| POST | `/rooms/{token}/exec/{execId}/cancel` | 整棵进程组取消执行（幂等） |
| `*` | `/rooms/{token}/{info,files*,shells*,env*,credentials*,commands*,kill}` | 与顶层单房间完全同构的按房间子路由（`AgentOS` 传 `.../rooms/{token}` 作 `baseURL` 即可零改造接入） |

### 前后台并发解耦与 Linux 双层 `slice` 硬限额

- **前后台双通道解耦**：后台任务（`POST /rooms/{token}/exec` 带 `async:true` 与 `POST /commands/jobs`）使用独立的后台槽位（`--max-bg-per-room` 默认 `3` / `code="room_bg_busy"`、`--max-active-bg` 默认 `12` / `code="bg_busy"`，满额默认快速失败返回 HTTP `429`），**完全不占用前台槽位**（`--room-fg-concurrency` 默认 `2` / `code="room_busy"`、`--max-active-exec` 默认 `8` / `code="busy"`）。Agent 拉起后台服务或长任务后，前台工具调用可零阻塞继续执行。
- **Linux 双层 `cgroup v2` 硬电表**：顶层 `keel_sandbox.slice`（`--total-memory-max-mb` 默认 `6144` MiB，`MemorySwapMax=0`）兜底保护宿主机内存；每个房间拥有共享父 slice `keel_sandbox-r_<roomId>.slice`（默认 `768` MiB / `100%` CPU / `256` tasks），使同一房间的后台任务与前台命令共享同一份物理资源电表，租约释放或到期时整棵 slice 一键清零。
- **`systemd-user` 的 user bus**：该模式下外层 `systemd-run --user` 使用 keel-sandbox 进程自己的 `XDG_RUNTIME_DIR` 与 `DBUS_SESSION_BUS_ADDRESS` 连接 user D-Bus。单元若设置 `ProtectHome=read-only` 或 `ProtectHome=true`，服务挂载命名空间里看不到原来的 `/run/user/<uid>`（`ProtectHome=true` 还会挡住 `/root`、`/home`、`/run/user`），这两个变量要写在服务进程上，例如 `agentos-sandbox.service`。沙箱命令只拿到清洗后的环境，服务进程上的 bus 地址只留在外层 `systemd-run`。

### 会话级 shell

- 持久 `/bin/bash --noprofile --norc`；元数据在工作区 `.agentos/shells/<shellId>.json`
- `run` / 文件工具可传 `shellId` 复用 cwd 与环境
- 空闲超时默认 30 分钟（`idleTimeoutMs`；`0` 关闭）
- 创建时并入房间级环境变量（见下）。同名键以本次 `path` / `export` 为准

### 房间级环境变量与盒外凭证代填（秘密门）

- **房间级环境变量（`/env`）**：持久保存在**盒外宿主机隔离 Vault 目录**（多租户 `<roomsRoot>/<roomId>/vault/env.json`，默认房间 `--vault-dir`，权限 `0600`；打开房间时自动平滑迁移并清除历史遗留工作区 `.agentos/env.json`），盒内进程与 `/files` 接口均无法读取原始 JSON 文件。房间变量会自动注入之后新建的 shell 和一次性命令。
- **盒外受控出口凭证代填（`/credentials/{name}`，推荐用于高敏 Token）**：真实 `headerValue` 仅存于盒外 `vault/credentials.json`（`0600`），**永不进入工作区或子进程环境变量**。子进程仅收到无敏感信息的本地网关基址变量 `KEEL_EGRESS_<NAME>_URL=http://127.0.0.1:<port>/__keel_egress/<name>`；当盒内程序请求该网关时，宿主机 `EgressProxy` 在盒外剥离伪造头、代填真实请求头并发起端到端 HTTPS 请求（严格限定目标主机与路径前缀，且绝不跟随 `3xx` 跨域重定向泄漏凭证）。房间硬到期或释放时连同盒外 Vault 一并销毁。

`GET /env` 与 `PUT /env` 的响应：

```json
{ "vars": { "FOO": "bar", "GITHUB_TOKEN": "***" }, "secrets": ["GITHUB_TOKEN"] }
```

`secrets` 列出标为 secret 的键；这些键在 `vars` 里的值固定为 `"***"`（占位，表示键存在）。非 secret 返回原值。`***` 同时是打码占位符，非 secret 的值如果恰好是这三个星号，读接口无法区分。

`PUT /env` 合并写入，不删除未出现的键：

```json
{ "vars": { "A": "1" }, "secrets": ["A"] }
```

- `vars` 里的键写入或覆盖。省略 `secrets` 时，这些键记为非 secret。
- 提供了 `secrets` 时：本次 `vars` 里、且出现在 `secrets` 中的键标为 secret，其余本次写入的键为非 secret。
- `secrets` 里有、但 `vars` 里没有的键：房间里已存在则只改 secret 标记、不改值；不存在则 400。

`PUT /env/{key}`：

```json
{ "value": "ghp_…", "secret": true }
```

`value` 必填（可以是空字符串）。`secret` 省略则为 false。响应只有 `{ "key", "secret" }`，不回显 value。

`DELETE /env/{key}` 删除该键；不存在返回 404。

注入只发生在**新进程**上，顺序是：

1. 经安全清洗的基础环境（仅保留 `PATH`、`LANG`/`LC_*`、`TERM`、`TZ` 等安全键，设 `HOME=<workspaceRoot>`、`TMPDIR=<workspaceRoot>/.agentos/tmp` 及受控出口代理 `HTTP_PROXY`/`HTTPS_PROXY`。宿主机 `KEEL_SANDBOX_API_KEY`、`XDG_RUNTIME_DIR`、`DBUS_SESSION_BUS_ADDRESS` 不在此列）
2. 房间 env（覆盖同名）
3. `POST /shells` 的 `path`（若有，覆盖 `PATH`）
4. `POST /shells` 的 `export`（同名时覆盖房间 env）

- `init` 在这个 shell 进程里跑，因此看得到合并结果，它拉起的子进程也会继承。
- `POST /commands` **不带** `shellId`：按 1–2 注入该次命令。`POST /commands/skill` 也是一次性命令，同样注入。
- `POST /commands` **带** `shellId`：**不再**合并房间 env。shell 只用创建时的环境；之后改 `/env` 不会进已经在跑的 shell，需要新建 shell。
- `POST /commands/jobs` 是新进程，启动时按 1–2 注入；已经在跑的作业不会热更新。
- `cgroup=systemd-user` 时，前台命令、后台作业、`POST /commands/skill` 与新建 shell 仍按 1–4 组装沙箱环境。外层 `systemd-run --user` 另外带上服务进程里非空的 `XDG_RUNTIME_DIR` 与 `DBUS_SESSION_BUS_ADDRESS`，用来连接 user D-Bus。`--scope` 的子进程会继承启动环境，因此内层命令经 `/usr/bin/env -i` 按沙箱环境重新装配。房间 env 里的同名键只进入沙箱命令；外层连接始终用服务进程上的值。

### `POST /files/submit`

技能执行的第一步。鉴权与其它 API 相同（`X-Api-Key` 或 `Authorization: Bearer`）。`bytes` 不需要白名单；`url` 需要。

```json
{
  "path": "scripts/run.py",
  "hash": "<sha256 hex，可选>",
  "bytes": "<base64>",
  "url": "https://…",
  "headers": { "Authorization": "Bearer …" }
}
```

- `bytes` 与 `url` 互斥，必须且只能提供一个。`bytes` 为标准 base64。
- `path` 是工作区相对路径。拒绝 `..`、绝对路径、盘符、空段。
- `hash` 为 sha256 十六进制（64 位）。该路径已落盘且哈希相同则返回 `skipped: true`，不再拉取或覆盖。
- `url` 只接受 `http` / `https`。比对时去掉 query 与 fragment；host 必须与白名单前缀一致（拒绝 userinfo、host 后缀混淆、路径 `..`）。不跟随重定向。体积上限 32MiB。
- `https` 是预期 scheme。`http` 只有在白名单前缀本身是 `http://` 时才放行（例如 `http://127.0.0.1:…` 或显式配置的内网 artifact 前缀）。
- `file://` 与本机路径在本接口一律拒绝。本机目录只保留给旧版 `/commands/skill` 的 `url` 字段。
- `headers` 只随 `url` 发出。头名仅允许 `Authorization` 与 `X-Amz-*`。
- 未配置白名单时，`url` 返回错误；`bytes` 仍可提交。
- 响应：`{ "path", "hash", "skipped" }`。

### `/commands/skill`

第二步，或兼容旧客户端的一步调用。响应：`stdout` / `stderr` / `exitCode`。

已提交文件（新）：

```json
{ "command": "python scripts/run.py", "files": [{ "path": "scripts/run.py", "hash": "<sha256>" }] }
```

只校验工作区里该相对路径的 sha256 是否与 `hash` 一致（通常由 `/files/submit` 或先前的拉取写入），不再访问 `url`。文件不存在返回 `文件未提交`；内容不一致返回 `哈希不符`。

旧 payload 仍可用：`{ "command", "files": [{ "path", "url", "hash" }] }`。  
`url` 须落在白名单（本地目录前缀，或与 submit 相同规则的 `http(s)` 前缀）。未配置白名单时返回错误。相同 path+hash 已就位则跳过拉取。

### 审批（HTTP）

进程内无交互审批。默认 **auto-approve**。

| 配置 | 行为 |
|------|------|
| （默认） | 自动放行写/改/跑 |
| `--approve-webhook URL` | POST `ApprovalRequest` JSON，期望 `{"allow":true}` |
| `--auto-approve=false` 且无 webhook | 拒绝所有需审批操作 |

Env：`KEEL_SANDBOX_AUTO_APPROVE`、`KEEL_SANDBOX_APPROVE_WEBHOOK`。

### 示例

```bash
curl -s http://127.0.0.1:8787/info | jq .

curl -s -X POST http://127.0.0.1:8787/commands \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $KEEL_SANDBOX_API_KEY" \
  -d '{"command":"python3 -V && node -v && go version"}'

curl -s -X POST http://127.0.0.1:8787/shells \
  -H 'Content-Type: application/json' \
  -d '{"init":"export FOO=1","idleTimeoutMs":0}'
```

## 布局

```
cmd/keel-sandbox/          # CLI
internal/sandbox/          # 模式、路径、bwrap、文件、命令、会话 shell、审批、runtimes
internal/server/           # HTTP（对齐 Keel REST，含 /commands/skill）
Dockerfile / docker-compose.yml
NOTES.md                   # 剩余 true gaps
CHANGELOG.md
```

模块：`github.com/starcloud530/keel-sandbox`

## License

Apache-2.0（见 [LICENSE](./LICENSE)）
