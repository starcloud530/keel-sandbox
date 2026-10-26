# cmd

## 1. 职责

放可执行程序的入口。本仓库只有一个命令：`keel-sandbox`。

## 2. 怎么用

```bash
go build -o bin/keel-sandbox ./cmd/keel-sandbox
go run ./cmd/keel-sandbox version
```

新命令在这里加子目录，每个子目录一个 `package main`。构建产物写到 `bin/`，该目录已在 `.gitignore` 里。

## 3. 放什么

各二进制的 `main` 包：解析参数、读环境变量、把 `internal/sandbox` 和 `internal/server` 接起来并启动。

## 4. 不放什么

沙箱策略、HTTP 路由和业务实现。库代码放 `internal/`。镜像与 Compose 留在仓库根目录。
