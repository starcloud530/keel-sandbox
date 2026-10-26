# .github/workflows

## 1. 职责

GitHub Actions。现在只有 `ci.yml`：检出代码，按 `go.mod` 安装 Go，然后执行 `go test ./...`、`go vet ./...`，并交叉编译 linux/amd64 的 `bin/keel-sandbox`。

## 2. 怎么用

改本目录的 `*.yml`。模块没有第三方依赖，也没有 `go.sum`，所以 `setup-go` 的模块缓存是关掉的（`cache: false`）。补上 `go.sum` 之前保持关闭。

本地等价命令：

```bash
go test ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/keel-sandbox ./cmd/keel-sandbox
```

## 3. 放什么

`push` 与 `pull_request` 上的检查工作流。权限保持 `contents: read`。

## 4. 不放什么

部署、发版、推镜像。`bin/` 不入库。工作流里不要写 API 密钥，也不要提交测试用的工作区。
