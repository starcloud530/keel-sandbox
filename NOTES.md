# 迁移说明 / gaps

## 与 TypeScript Keel `src/sandbox` 的关系

- **本仓库**：沙箱 **HTTP 运行时服务**（Go），供 Agent / 远程部署使用。
- **Keel TS**：仍保留 `connectSandboxHttp` / `probeSandboxHttp` 客户端、`exportSandboxTools`、本机 `createOsSandbox`。客户端打本服务即可。

## API 对齐情况

已对齐（行为兼容）：

| HTTP | 说明 |
|------|------|
| `GET /info` | `mode` / `paths` / `workspaceRoot` / `pythonRuntimes` / `defaultPython`（另附 `runtimes`、`confineBackend`） |
| `GET /files` | list；可选 `shellId`（相对路径按 shell cwd） |
| `GET/PUT /files/content` | read / write；可选 `shellId` |
| `POST /files/replace` | edit；`replaceAll` / `regex` / `shellId` |
| `POST /commands` | run；`cwd` / `timeoutMs` / `shellId` |
| `POST /files/submit` | `bytes`（base64）或白名单 `url`；可选 sha256 跳过；`headers` 仅 `Authorization` / `X-Amz-*`；拒绝 `file://` 与本机路径 |
| `POST /commands/skill` | 已提交文件用 path+hash 执行；旧 payload（path+url+hash，含白名单本地路径）仍可用。`--skill-allow-prefix` / `KEEL_SANDBOX_SKILL_ALLOW_PREFIXES` |
| `POST/GET /shells` | create / list；PATH/`export`/`init`/`idleTimeoutMs`；元数据 `.agentos/shells/`。创建时并入房间 env（`export` 优先）；已有 shell 的 `run` 不再合并 |
| `GET/PUT /env`、`PUT/DELETE /env/{key}` | 房间级 KEY=VALUE，存放于盒外宿主机 `vault/env.json`（0600；自动迁移清理历史工作区 `.agentos/env.json`）。secret 读接口打码为 `***` |
| `GET /credentials`、`PUT/DELETE /credentials/{name}` | 盒外受控出口凭证代填规则（`vault/credentials.json`，密钥永不进盒，经 `EgressProxy` `/__keel_egress/{name}` 按绑定域名代填） |
| `POST /rooms`、`GET/DELETE /rooms/{token}`、`POST .../renew`、`.../exec` | 多租户房间池（256-bit 不透明句柄 SHA-256 哈希落盘、软休眠唤醒、硬到期禁静默重建、同构子路由 `/rooms/{token}/...`） |
| `POST /commands/jobs` + output + DELETE | 后台作业 |
| `POST /kill` | 收掉作业与会话 shell |
| API key | `KEEL_SANDBOX_API_KEY` 或 `AGENTOS_SANDBOX_API_KEY`；Bearer / `X-Api-Key` |
| 审批 | HTTP 默认 **auto-approve**；可选 `--approve-webhook` / `KEEL_SANDBOX_APPROVE_WEBHOOK`（POST `ApprovalRequest`，期望 `{"allow":true}`）；`--auto-approve=false` 且无 webhook 则拒绝写/跑 |

## 刻意差异 / 仍未移植（true gaps）

1. **交互式审批 UI**：TS 本机 `createOsSandbox({ approve })` 可接 AgentOS 弹窗；HTTP 服务无 TTY，用 webhook / auto-approve 代替（见上）。
2. **内核隔离与出网控制（阶段一）**：Linux 使用 `bwrap` 最小白名单只读挂载（支持 `--ro-mount` / `KEEL_SANDBOX_RO_MOUNTS` 追加共享工具链）+ `--unshare-pid` + `--unshare-net` + 纯 Go 盒外受控出口代理（拦截本机回环、私网、云元数据与 DNS 重绑定，支持 `--egress-allow-domain` 域名白名单）；macOS 使用 `sandbox-exec` 限制敏感凭据读取、越界写入与直连出网。宿主机默认 Fail-Closed；仅在容器内 `--runtime docker` 或显式传 `--allow-fallback` 时允许降级，见 `/info.confineBackend`。
3. **macOS Seatbelt**：开发机可用，拦截宿主机 `~/.ssh` 等敏感目录读取、工作区外写入及绕过代理的直连网络；生产主目标为 Linux。
4. **Windows 持久 cmd**：未实现（服务面向 Linux 容器）。
5. **MCP 工具导出**：仍在 Keel TS；本服务不挂 MCP。
6. **K8s**：未做（out of scope）。
7. **AgentOS UI shell 列表**：宿主侧待办。
8. **Oracle 远程沙箱 redeploy**：不自动；本仓库镜像可作新运行时手动替换。

## Docker 注意

- 镜像预装 `python3` / `node` / `npm` / `go` / `bash` / `bubblewrap`。
- 工作区挂载到 `/workspace`。
- 嵌套 bwrap 常因 user namespace 失败 → 自动 fallback；需要严格 bwrap 时可开 `privileged`（不推荐默认）。
- 一次性命令用 `bash -lc`（与 TS 对齐），login shell 会重置 PATH；镜像内已 `ln -s` go 到 `/usr/local/bin` 并写 `/etc/profile.d/keel-path.sh`。
- 会话 shell 用 `bash --noprofile --norc` + 高熵 stdout marker（printf 参数），相对文件路径按 shell cwd 解析。
