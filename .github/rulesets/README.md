# 分支保护规则集

`default.json` 是 `main` 分支的目标规则集（GitHub Ruleset）：

- 必须走 PR 才能合并（`required_approving_review_count: 0`，单人维护仓库不要求自审阻塞）
- 必须通过状态检查：`test`、`Source lines, file size and secret-bearing config`、`gitleaks`
- 禁止强推（`non_fast_forward`）
- 禁止删除默认分支（`deletion`）
- 仓库 admin 角色可绕过（`bypass_actors` 中的 `RepositoryRole:5`），供紧急止损使用

## 当前状态：未在服务端强制生效（流程软约定）

本仓库当前为**个人私有仓库 + GitHub Free 套餐**，`GET/POST /repos/starcloud530/keel-sandbox/rulesets` 返回：

```text
403 Upgrade to GitHub Pro or make this repository public to enable this feature.
```

因此 `default.json` 当前仅作为目标配置存档，**不会**在 GitHub 服务端自动阻止直接推送或未通过检查的合并。现阶段依赖流程软约定执行：特性分支 → PR → `test` / `Hygiene limits` / `Secret scan` 全绿且经维护者确认后再合入 `main`。

待满足以下任一条件后再启用服务端强制保护：

1. 账户升级 GitHub Pro（个人私有仓库即可启用 rulesets / branch protection）
2. 仓库转为 public

## 应用与校验命令（具备权限后）

```bash
gh api -X POST repos/starcloud530/keel-sandbox/rulesets \
  --input .github/rulesets/default.json

gh api repos/starcloud530/keel-sandbox/rulesets
```

## 配套说明

- `Settings → Code security`：原生私有仓库 secret scanning、push protection 与 CodeQL 同样受套餐限制未启用；当前密钥防线由 `.github/workflows/secret-scan.yml`（`gitleaks`）、`.github/workflows/hygiene-limits.yml`（`scripts/check-secrets.sh`）与 `.gitignore` 承担（属于推送后 CI 检测与本地检查，不等同服务端 pre-receive 拦截）。
- 状态检查名与工作流实际汇报名称严格对应：`ci.yml` → `test`，`hygiene-limits.yml` → `Source lines, file size and secret-bearing config`，`secret-scan.yml` → `gitleaks`。
