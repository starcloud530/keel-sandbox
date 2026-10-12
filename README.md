# keel-sandbox

Keel 兼容的 Agent **沙箱 HTTP 运行时**（Go）。

> TypeScript Keel 仓库仍保留 HTTP **客户端**与工具导出（`connectSandboxHttp` / `exportSandboxTools`）；**本仓库是运行时服务**，按同一套 REST 路径挂房间。

支持 **local**（本机进程）与 **docker**（推荐给 Personal Agent）两种部署形态。  
模式：`workspace-write` / `read-only` / `danger-full-access`；路径策略：`workspace` | `all`。

Linux 优先使用 **bubblewrap**；不可用时可用 `--allow-fallback`（Docker 默认开启，容器本身即隔离边界）。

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
  --addr :8787 \
  --allow-fallback \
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
| GET | `/info` | `mode`、`paths`、`workspaceRoot`、`pythonRuntimes`、`defaultPython` |
| GET | `/files?path=` | 列目录；可选 `shellId`（相对路径按 shell cwd） |
| GET | `/files/content?path=` | 读文件；可选 `shellId` |
| PUT | `/files/content` | 写文件：`path`、`content`，可选 `shellId` |
| POST | `/files/replace` | 片段替换：`oldText`/`newText`，可选 `replaceAll`/`regex`/`shellId` |
| POST | `/commands` | 跑命令：`command`，可选 `cwd`/`timeoutMs`/`shellId` |
| POST | `/commands/skill` | 技能：白名单拉文件 + sha256，再执行 `command` |
| POST | `/shells` | 创建会话级 shell：`path`(PATH)、`export`、`init`、`cwd`、`idleTimeoutMs` |
| GET | `/shells` | 列出 shell（`active`/`dead`） |
| POST | `/commands/jobs` | 后台作业 |
| GET | `/commands/jobs/{id}/output` | 取作业增量输出 |
| DELETE | `/commands/jobs/{id}` | 停作业 |
| POST | `/kill` | 收掉作业与全部活 shell，关闭房间 |

### 会话级 shell

- 持久 `/bin/bash --noprofile --norc`；元数据在工作区 `.agentos/shells/<shellId>.json`
- `run` / 文件工具可传 `shellId` 复用 cwd 与环境
- 空闲超时默认 30 分钟（`idleTimeoutMs`；`0` 关闭）

### `/commands/skill`

请求体：`{ "command": "...", "files": [{ "path", "url", "hash" }] }`。  
`url` 须落在白名单（本地目录前缀或 `http(s)` URL 前缀）。未配置白名单时返回错误。  
响应：`stdout` / `stderr` / `exitCode`。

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

MIT（或按仓库后续声明）
