# Security Policy

## Supported versions

| Version | Supported |
| ------- | --------- |
| `main` / latest | :white_check_mark: |
| older commits | :x: (best effort) |

## 报告安全问题

请**不要**在 GitHub Issue、PR 评论或公开渠道直接贴出未修复的沙箱逃逸、越权读写、SSRF、命令注入或凭据泄露细节。

请通过邮件私下联系维护者：`starcloud530@users.noreply.github.com`，邮件标题建议注明 `[SECURITY] keel-sandbox`。

> 说明：本仓库当前为个人私有仓库（GitHub Free 套餐），GitHub 原生 Private Vulnerability Reporting（`/security/advisories/new`）不可用，邮件为当前唯一私密报告入口。若后续仓库转为公开或启用相应安全套件，再同步开启 GitHub Advisory 入口。

来信建议包含：

- 受影响提交 SHA、运行模式（`local` / `docker`）、隔离后端（`/info.confineBackend`）与相关启动参数
- 问题现象、跨越的安全边界与潜在影响范围
- 最小可复现步骤或脱敏验证载荷（切勿附带真实生产密钥或用户私密数据）
- 可选的修复建议

## 密钥与边界维护约定

- **凭据不入库**：`KEEL_SANDBOX_API_KEY`、`AGENTOS_SANDBOX_API_KEY`、`.env*`（除提交的示例文件外）、私钥以及运行期工作区 `.agentos/` 严禁提交进 Git，也不得出现在 Issue、PR 或日志截图中。
- **当前扫描防线**：个人私有免费仓无法启用 GitHub 原生私有 secret scanning 与 pre-receive push protection；当前由 `.github/workflows/secret-scan.yml`（`gitleaks`）、`.github/workflows/hygiene-limits.yml`（`scripts/check-secrets.sh`）与 `.gitignore` 提供推送后 CI 检测与本地提交前拦截。它们不等同于服务端 pre-receive 阻断，一旦怀疑真实凭据入库，必须立即轮换对应密钥。
