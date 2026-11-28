# AI 协作入口

在本仓库开展调研、设计、编码、审查与验证前，遵循 `opc-skill-hub` 的基本准则（尽职尽责、有始有终、主观能动性与自我改进）及 [CONTRIBUTING.md](CONTRIBUTING.md) 的协作流程。每次对外交付前必须结合真实命令输出与代码证据完成自审。

## 1. 项目立足点与四条设计底线

修改任何沙箱隔离、命令/shell 执行、网络、环境变量或文件接口前，必须先对照 [Issue #7（沙箱本质与主要矛盾）](https://github.com/starcloud530/keel-sandbox/issues/7) 与 [Issue #6（隔离执行实例、租约生命周期与能力合同）](https://github.com/starcloud530/keel-sandbox/issues/6)：

1. **最小文件挂载边界**：既防越界写也防越界读，严禁向盒内暴露宿主机敏感路径或 socket；符号链接解析必须在边界校验内闭合。
2. **无孤儿的进程树 / 租约管控**：取消、超时或销毁时清理整棵进程树，明确区分 `expired` / `interrupted` / `cancelled` 等非正常结束语义，禁止静默假装原状态仍在。
3. **受控出网（Egress）**：默认最小网络授权，阻断宿主、私网与云元数据 SSRF，防止“读私密数据 + 接不可信输入 + 任意外发”形成闭环。
4. **真密钥不入盒**：接口层打码（`***`）不等于盒内隔离；平台长期主密钥不得明文进入沙箱进程环境或工作区，优先采用短期最小权限凭证或盒外受控代理注入。
5. **Fail-Closed（失败即拒绝）**：当要求的隔离边界无法建立时必须硬报错拒绝执行，不得在免审批（`auto-approve`）前提下静默降级裸跑。

## 2. 接手任务与设计确认流程

- 修改前先读目标目录的 `README.md`（本仓各子目录均维护职责说明）并检查当前分支/工作树状态，保留无关改动。
- 独立任务使用独立分支与隔离工作空间（推荐 `git worktree`）。
- 功能级开发或改变边界/接口契约的改动，严格执行**先讨论并取得用户确认、再正式实现**；经确认的阶段结论按授权归档到 PR 评论并在 PR 正文维护当前有效索引，不额外复制重复的设计文档。若已先执行实现，必须主动警告并标为“事后补记，待用户确认”，绝不伪造事前共识。
- 代码源码行数硬上限为实现文件 800 非空行（400 软警告）、测试文件 1500 非空行（800 软警告），单文件体积 1MB 警告 / 5MB 失败，路径分类见 [`.repo-bootstrap-limits`](.repo-bootstrap-limits)。

## 3. 验证与交付门槛

- Go 改动提交前必须在仓库根目录实跑并通过：
  - `test -z "$(gofmt -l cmd internal)"`
  - `go vet ./...`
  - `staticcheck ./...`（锁定 `2026.2.2`）
  - `go test -race -count=1 ./...`
  - `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/keel-sandbox ./cmd/keel-sandbox`
- 所有提交前必须实跑并通过仓库卫生门禁：
  - `bash scripts/check-source-lines.sh .`
  - `bash scripts/check-repo-size.sh .`
  - `bash scripts/check-secrets.sh .`
- 明确区分单测/mock 通过、Docker Compose 冒烟验证、真实内核隔离后端验证与跨仓联调证据；未运行的检查在 PR Test plan 中如实标注，不得把构建通过或入口绿灯写成全链路已验证。
- 仅要求提交 PR 时保持 PR 打开等待审阅；仅在用户明确授权且当前提交全部适用检查通过后，才通过 GitHub 合入 `main`。
