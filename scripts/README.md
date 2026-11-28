# scripts

## 1. 职责

仓库本地与 CI 共用的门禁检查脚本（同步自 `opc-skill-hub/skills/repo-bootstrap`）。

## 2. 怎么用

在仓库根目录执行：

```bash
bash scripts/check-source-lines.sh .
bash scripts/check-repo-size.sh .
bash scripts/check-secrets.sh .
```

路径分类与例外规则由根目录 [`.repo-bootstrap-limits`](../.repo-bootstrap-limits) 声明；CI 由 [`.github/workflows/hygiene-limits.yml`](../.github/workflows/hygiene-limits.yml) 自动调用。

## 3. 放什么

- `check-source-lines.sh`：源码非空行上限检查（实现 400 警告 / 800 失败；测试 800 警告 / 1500 失败）。
- `check-repo-size.sh`：跟踪文件体积检查（>1MB 警告，>5MB 失败）。
- `check-secrets.sh`：阻断被跟踪或未被 `.gitignore` 忽略的 `.env*`（示例除外）与私钥文件，并在本机装有 `gitleaks` 时执行扫描（从不打印密钥明文）。
- 后续验收脚本（如闭环冒烟 `smoke-closed-loop.sh`）。

## 4. 不放什么

运行时业务逻辑、带真实环境地址或密钥的私人运维脚本。
