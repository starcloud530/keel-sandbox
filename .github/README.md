# .github

## 1. 职责

GitHub 仓库协作规范、自动依赖更新与持续集成配置（对齐 `opc-skill-hub/skills/repo-bootstrap` 公开仓库基线）。

## 2. 怎么用

- 工作流检查见 [`workflows/README.md`](workflows/README.md)。
- Issue 表单在 `ISSUE_TEMPLATE/`（Bug / Feature / Docs / Question，禁空白 Issue，安全漏洞走 GitHub Security Advisories 私密入口）。
- PR 模板在 `PULL_REQUEST_TEMPLATE.md`。
- 自动依赖更新在 `dependabot.yml`（仅维护 `github-actions` 与 `gomod`）。
- 默认分支保护规则存档在 [`rulesets/`](rulesets/README.md)，已在 GitHub 服务端强制启用（`enforcement: active`）。

## 3. 放什么

GitHub 识别的仓库级模板、Actions 工作流、Dependabot 配置与 Ruleset 规则配置。

## 4. 不放什么

应用运行时配置、镜像、Compose 与任何真实密钥（如 `KEEL_SANDBOX_API_KEY`）。
