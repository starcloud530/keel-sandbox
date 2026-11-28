# Contributing

感谢参与 **keel-sandbox**。提交变更前请阅读 [README.md](README.md)、[AGENTS.md](AGENTS.md) 以及项目纲领 [Issue #7](https://github.com/starcloud530/keel-sandbox/issues/7)（沙箱本质与四条设计底线）。

## 本地检查（提 PR 前必跑）

需要 Go `1.22+`（见 `go.mod`）。在仓库根目录运行：

```bash
test -z "$(gofmt -l cmd internal)"
go vet ./...
# 与 CI 锁定同一版本；未安装时运行：GOTOOLCHAIN=auto go install honnef.co/go/tools/cmd/staticcheck@2026.2.2
staticcheck ./...
go test -race -count=1 ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/keel-sandbox ./cmd/keel-sandbox

bash scripts/check-source-lines.sh .
bash scripts/check-repo-size.sh .
bash scripts/check-secrets.sh .
```

代码维护者：`@starcloud530`。本仓库当前为**个人私有仓库（GitHub Free 套餐）**，GitHub Rulesets、分支保护与原生 `CODEOWNERS` 路由在服务端未生效（详见 [`.github/rulesets/README.md`](.github/rulesets/README.md)）。合并遵循流程软约定：从最新 `main` 切出特性分支 → 提交 PR → 待 `test`、`Source lines, file size and secret-bearing config`、`gitleaks` 全部通过并取得维护者确认后再合入 `main`。

## 分支与设计先行（GitHub Flow）

遵循 [GitHub Flow](https://docs.github.com/en/get-started/using-github/github-flow)：

- `main` 保持随时可构建、可交付。
- 每个独立任务从 `origin/main` 创建独立工作空间（如 `git worktree`）与短期分支；同一功能迭代复用原分支与原 PR。
- 功能级改动或会影响隔离边界、API 契约、生命周期语义的修复，遵循**先讨论确认、后正式实现**：
  1. 实施前先明确目标与场景、做与不做的范围、关键取舍（尤其对照 [Issue #7](https://github.com/starcloud530/keel-sandbox/issues/7) 的四道门底线与 [Issue #6](https://github.com/starcloud530/keel-sandbox/issues/6) 能力合同）、风险及验收标准，取得确认后再写实现代码。
  2. 在平台支持时尽早建立 Draft PR 作为讨论、实现与验证入口（个人私有免费仓若不支持原生 Draft PR，须在正文中如实说明限制，不得靠在标题加 `[Draft]` 冒充不可合并状态，也不得为凑 PR 差异抢跑功能代码）。
  3. 经确认的阶段结论按要求归档至 PR 评论区，PR 正文仅维护当前有效结论索引、实现偏差与真实测试证据；若出现“先实现、后确认”，必须明确标注为事后补记，不伪造事前共识。

## 提交与 PR 标题规范（Conventional Commits）

提交信息与 PR 标题采用 `type(scope): description` 格式（`scope` 可选）：

| Type | 用途 |
|---|---|
| `feat` | 新增能力 |
| `fix` | 缺陷修复（不要用 `bug` 作为提交 type） |
| `perf` | 不改变预期行为的性能改进 |
| `refactor` | 不新增能力、不改变预期行为的结构整理 |
| `docs` | 文档变更 |
| `test` | 测试补充或修正 |
| `build` | 构建、镜像、依赖变更 |
| `ci` | CI 工作流与仓库自动化配置 |
| `style` | 纯格式/空白调整（如 `gofmt`），不含行为变更 |
| `chore` | 无法归入以上类别的维护杂项 |
| `revert` | 回滚既有提交（正文中写明回滚对象与原因） |

- 一个 PR 聚焦单一主目的；伴随的测试与文档随同提交，不相关的改动拆成独立 PR。
- 破坏性变更在冒号前加 `!`（如 `feat(server)!: ...`）并在正文及 `BREAKING CHANGE:` 页脚写清迁移方式，同时同步 `CHANGELOG.md`。
- Squash 合并时请核对最终合并标题与正文，不假定 PR 标题会自动成为唯一提交信息。

## Pull Request 与缺陷修复要求

- 按 [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md) 填写变更摘要、设计索引（适用时）、验证命令与实际结果。
- 缺陷修复 PR 保留模板中的缺陷复盘表（或链接完整记录），将处理优先级（P0–P4）与影响范围分开记录，明确归因证据、代码定位与回归验证结果；未完成目标环境验收前使用 `Refs #N` 关联，满足关闭条件后才使用 `Fixes/Closes #N`。
- 接口、目录职责或运行约束变化时，同步更新根目录 `README.md`、`NOTES.md` 及对应子目录 `README.md`。
- 严禁向仓库、Issue 或 PR 提交 `.env`、真实 API Key 或运行态工作区（`/workspace/`、`.agentos/`）。

## 安全漏洞报告

请**不要**通过公开 Issue 披露未修复的安全或逃逸漏洞，按 [SECURITY.md](SECURITY.md) 的私密渠道联系维护者。
