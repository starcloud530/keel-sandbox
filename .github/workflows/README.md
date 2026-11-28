# .github/workflows

## 1. 职责

GitHub Actions 门禁检查，包含三条工作流：

- `ci.yml`（检查名 `test`）：`gofmt`、`go vet`、`staticcheck@2026.2.2`、`go test -race -count=1 ./...`（含核心包非空收集校验）及 `linux/amd64` 二进制构建。
- `hygiene-limits.yml`（检查名 `Source lines, file size and secret-bearing config`）：调用 `scripts/` 下的源码非空行上限、单文件体积与本地密钥配置检查。
- `secret-scan.yml`（检查名 `gitleaks`）：扫描提交与 PR 中的疑似硬编码密钥（推送后 CI 检测，不等同服务端 pre-receive 拦截）。

## 2. 怎么用

工作流在推送 `main`、向 `main` 发起 `pull_request` 或手动 `workflow_dispatch` 时触发，并自动取消同一引用的过期并发运行。第三方 Action 统一固定为 40 位提交 SHA。

模块当前没有第三方依赖与 `go.sum`，`actions/setup-go` 的模块缓存保持 `cache: false`（补上 `go.sum` 前勿开启）；`staticcheck` 二进制通过 `actions/cache` 按版本独立缓存。

本地等价命令见根目录 [`CONTRIBUTING.md`](../../CONTRIBUTING.md)。

## 3. 放什么

`main` 与 `pull_request` 上的最小权限门禁检查工作流。

## 4. 不放什么

部署、发版、推镜像。`bin/` 不入库。工作流里不写业务 API 密钥，也不提交运行期工作区。
