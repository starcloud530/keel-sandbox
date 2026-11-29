# internal/server

## 1. 职责

Keel 兼容的 HTTP API：鉴权、路由、请求体校验，再调用 `internal/sandbox`。技能文件的提交和拉取白名单也在这里。

## 2. 怎么用

`New(Config)` 之后 `ListenAndServe`。测试用 `Handler()` 配合 `httptest`，不必真的监听端口。

```bash
go test ./internal/server/
```

设置了 API 密钥时，除 `GET /healthz` 外都要 `Authorization: Bearer` 或 `X-Api-Key`。

## 3. 放什么

HTTP 适配、技能拉取规则，以及对应的 `*_test.go`。请求校验和错误文案放这里；房间状态交给 sandbox。

| 文件 | 内容 |
|------|------|
| `server.go` | 路由、鉴权、监听 |
| `rooms_handlers.go` | 多租户 `/rooms` 租约生命周期、`/exec` & `/cancel` 与 `/rooms/{token}/...` 同构子路由 |
| `handlers.go` | 文件、shell、命令、作业、kill |
| `env.go` | `/env` |
| `credentials_handlers.go` | `/credentials` 与 `/rooms/{token}/credentials` 盒外凭证代填规则管理 |
| `submit.go` | `POST /files/submit` |
| `skill.go` | `POST /commands/skill` |
| `fetch.go` | URL 与本地前缀白名单、体积限制 |

## 4. 不放什么

进程隔离、路径策略、env 文件格式、shell 生命周期。handler 里不要直接 `os/exec`，也不要自己改工作区里的 `.agentos/`。OpenAPI 与产品说明放仓库 `docs/` 和根目录 `README.md`。
