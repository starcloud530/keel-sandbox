# .github

## 1. 职责

GitHub 仓库配置。当前只有持续集成。

## 2. 怎么用

改检查步骤到 `workflows/`。推送和 Pull Request 都会触发，说明见 `workflows/README.md`。

## 3. 放什么

GitHub 会识别的配置：Actions 工作流；以后若需要，也可以放 issue 或 PR 模板。

## 4. 不放什么

应用配置、镜像、Compose、运行时密钥。`KEEL_SANDBOX_API_KEY` 一类密钥不要写进这个目录。
