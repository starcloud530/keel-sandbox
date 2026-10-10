# 迁移说明 / gaps

## 与 TypeScript Keel `src/sandbox` 的关系

- **本仓库**：沙箱 **HTTP 运行时服务**（Go），供 Agent / 远程部署使用。
- **Keel TS**：仍保留 `connectSandboxHttp` / `probeSandboxHttp` 客户端、`exportSandboxTools`、本机 `createOsSandbox`。客户端打本服务即可。

## API 对齐情况

已对齐（行为兼容）：

| HTTP | 说明 |
|------|------|
| `GET /info` | `mode` / `paths` / `workspaceRoot` / `pythonRuntimes` / `defaultPython`（另附 `runtimes`、`confineBackend`） |
| `GET /files` | list；可选 `shellId` |
| `GET/PUT /files/content` | read / write；可选 `shellId` |
| `POST /files/replace` | edit；`replaceAll` / `regex` / `shellId` |
| `POST /commands` | run；`cwd` / `timeoutMs` / `shellId` |
| `POST/GET /shells` | create / list；PATH/`export`/`init`/`idleTimeoutMs`；元数据 `.agentos/shells/` |
| `POST /commands/jobs` + output + DELETE | 后台作业 |
| `POST /kill` | 收掉作业与会话 shell |
| API key | `KEEL_SANDBOX_API_KEY` 或 `AGENTOS_SANDBOX_API_KEY`；Bearer / `X-Api-Key` |

## 刻意差异 / 缺口

1. **`POST /commands/skill`**：未移植（技能白名单拉文件 + 哈希）。宿主技能中间件仍应打 TS 侧或后续补齐。
2. **审批钩子 `approve`**：HTTP 服务进程内无交互审批；由上游 AgentOS 做。
3. **内核隔离**：Linux 优先 `bwrap`；不可用时 `--allow-fallback`（Docker runtime 默认开启，容器即隔离）。TS 在无 bwrap 时对非 `danger-full-access` **直接拒绝**；本服务可降级，见 `/info.confineBackend`。
4. **macOS Seatbelt**：代码路径保留探测；主目标为 Linux / Docker。
5. **Windows 持久 cmd**：未实现（服务面向 Linux 容器）。
6. **MCP 工具导出**：仍在 Keel TS；本服务不挂 MCP。
7. **K8s**：未做（out of scope）。
8. **AgentOS UI**：不展示 shell 列表（宿主侧待办）。
9. **Oracle 远程沙箱**：需重新部署才能挂上 `/shells` 与 `/info` pythonRuntimes（见 Keel `docs/沙箱设计/会话级shell.md`）。本仓库镜像可作新运行时替换，不自动 redeploy Oracle。

## Docker 注意

- 镜像预装 `python3` / `node` / `npm` / `go` / `bash` / `bubblewrap`，`PATH` 已注入。
- 工作区挂载到 `/workspace`。
- 嵌套 bwrap 常因 user namespace 失败 → 自动 fallback；需要严格 bwrap 时可开 `privileged`（不推荐默认）。
