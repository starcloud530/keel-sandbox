# internal

## 1. 职责

本模块的私有实现。按 Go 的 `internal` 规则，别的模块不能 import 这里。

## 2. 怎么用

两个包：

- `sandbox`：一间房间能做的事（文件、命令、shell、环境变量、隔离）。
- `server`：把这些能力挂成 Keel 兼容的 HTTP API。

进程入口在 `cmd/keel-sandbox`。测试：`go test ./internal/...`。

## 3. 放什么

只给本仓库用的包。新能力放进已有子包；房间状态和策略类型放在被依赖的一侧，通常是 `sandbox`。

## 4. 不放什么

可执行入口、产品文档、Dockerfile 与 Compose。给外部调用的 HTTP 客户端仍在 TypeScript Keel 仓库，不在这里做 SDK。
