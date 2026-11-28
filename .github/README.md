# .github

## 1. 职责

GitHub 仓库协作规范、自动依赖更新与持续集成配置（对齐 `opc-skill-hub/skills/repo-bootstrap` 的个人私有仓库基线）。

## 2. 怎么用

- 工作流检查见 [`workflows/README.md`](workflows/README.md)。
- Issue 表单在 `ISSUE_TEMPLATE/`（Bug / Feature / Docs / Question，禁空白 Issue，安全漏洞走私密邮件）。
- PR 模板在 `PULL_REQUEST_TEMPLATE.md`。
- 自动依赖更新在 `dependabot.yml`（仅维护 `github-actions` 与 `gomod`）。
- 默认分支目标保护规则存档在 [`rulesets/`](rulesets/README.md)（当前个人私有免费仓服务端返回 `403`，按流程软约定执行）。

## 3. 放什么

GitHub 识别的仓库级模板、Actions 工作流、Dependabot 配置与目标 Ruleset 存档。

## 4. 不放什么

应用运行时配置、镜像、Compose、真实密钥（如 `KEEL_SANDBOX_API_KEY`）以及受套餐限制不可用的私有 CodeQL / Scorecard 上传工作流。
