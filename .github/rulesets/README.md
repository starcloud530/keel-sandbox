# 分支保护规则集

`default.json` 是 `main` 分支的目标规则集（GitHub Ruleset）：

- 必须走 PR 才能合并（`required_approving_review_count: 0`，单人维护仓库不要求自审阻塞）
- 必须通过状态检查：`test`、`Source lines, file size and secret-bearing config`、`gitleaks`
- 禁止强推（`non_fast_forward`）
- 禁止删除默认分支（`deletion`）
- 仓库 admin 角色可绕过（`bypass_actors` 中的 `RepositoryRole:5`），供紧急止损使用

## 当前状态：已在服务端强制生效（`enforcement: active`）

仓库转为公开后，`default.json` 已通过 GitHub Rulesets API 应用至默认分支 `main`（Ruleset ID：`28302567`，状态：`active`）。直接向 `main` 强推、删除默认分支或未通过上述三项必检工作流的普通合并均会被服务端拦截。

## 查询与同步命令

```bash
# 查看当前已生效的规则集列表与详情
gh api repos/starcloud530/keel-sandbox/rulesets
gh api repos/starcloud530/keel-sandbox/rulesets/28302567

# 更新规则集（修改 default.json 后同步到服务端）
gh api -X PUT repos/starcloud530/keel-sandbox/rulesets/28302567 \
  --input .github/rulesets/default.json
```

## 配套说明

- `Settings → Code security`：已启用 GitHub 原生 `secret_scanning`、`secret_scanning_push_protection`、Private Vulnerability Reporting 与 Dependabot Vulnerability Alerts；同时保留 `.github/workflows/secret-scan.yml`（`gitleaks`）、`.github/workflows/hygiene-limits.yml`（`scripts/check-secrets.sh`）与 `.gitignore` 作为双重校验防线。
- 状态检查名与工作流实际汇报名称严格对应：`ci.yml` → `test`，`hygiene-limits.yml` → `Source lines, file size and secret-bearing config`，`secret-scan.yml` → `gitleaks`。
