# keel-sandbox

Keel 兼容的 Agent 沙箱 HTTP 服务骨架（Go）。

提供最小可用的 `/info`、`/commands` 与 `/shells`（创建/列表骨架），支持 **local** 与 **docker** 两种模式。  
**Personal Agent 推荐使用 Docker 模式**（镜像预装 python3 / node / go，PATH 已注入）。

> Kubernetes 部署暂未实现，后续可加 Deployment + Service；当前以 local / docker 为主。

## 快速开始

### Local 模式

```bash
go build -o bin/keel-sandbox ./cmd/keel-sandbox

# 可选鉴权
export KEEL_SANDBOX_API_KEY=dev-secret

./bin/keel-sandbox serve --mode local --workspace /tmp/ws --addr :8787
```

### Docker 模式（推荐）

```bash
mkdir -p workspace
# 可选: export KEEL_SANDBOX_API_KEY=dev-secret
# 可选: export KEEL_WORKSPACE=/path/to/your/project

docker compose up --build
```

镜像内工作目录为 `/workspace`，宿主机目录通过 compose 挂载。

## HTTP API

鉴权（仅当设置了 `KEEL_SANDBOX_API_KEY` 时启用）：

- `Authorization: Bearer <key>`
- 或 `X-Api-Key: <key>`

| Method | Path | 说明 |
|--------|------|------|
| GET | `/healthz` | 健康检查（无需鉴权） |
| GET | `/info` | 模式、路径、`workspaceRoot`、`pythonRuntimes` / `runtimes` |
| POST | `/commands` | 在 workspace 内执行命令：`{"command":"ls -la","timeout":"30s"}` |
| POST | `/shells` | 创建 shell 会话（返回 id；完整 PTY 为 TODO） |
| GET | `/shells` | 列出 shell |
| GET | `/shells/{id}` | 查询单个 shell |

### 示例

```bash
curl -s http://127.0.0.1:8787/info | jq .

curl -s -X POST http://127.0.0.1:8787/commands \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $KEEL_SANDBOX_API_KEY" \
  -d '{"command":"python3 -V && node -v && go version"}'

curl -s -X POST http://127.0.0.1:8787/shells \
  -H 'Content-Type: application/json' -d '{}'
```

## 布局

```
cmd/keel-sandbox/main.go
internal/server/          # HTTP API
internal/local/           # 本机/容器内 exec + shell 注册
Dockerfile
docker-compose.yml
```

模块路径：`github.com/starcloud530/keel-sandbox`

## TODO

- [ ] 完整 PTY / 交互式 shell（WebSocket）
- [ ] Kubernetes 部署清单
- [ ] 更细的文件系统与网络策略（对齐 Keel policy）

## License

MIT（或按仓库后续声明）
