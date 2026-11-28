<!--
https://docs.github.com/en/communities/using-templates-to-encourage-useful-issues-and-pull-requests/creating-a-pull-request-template-for-your-repository
-->

## Summary

<!-- 本次 PR 改了什么、为什么改？关联相关 Issue。目标环境验收未完成前使用 Refs #N，满足关闭条件后才使用 Fixes/Closes #N。 -->

### Design record (feature-level work)

<!-- 不涉及新设计决策的小修可省略本小节。此处只索引当前有效 PR 评论结论，不重复贴整份设计。未获准发布评论前注明“待归档”，禁止编造评论链接或事前确认。 -->

- Current design conclusion / comment link and user confirmation basis: to fill
- Four-gate boundary check (Refs #7 — mount / process-lease / egress / secret + fail-closed): to fill or not applicable
- Superseded conclusions / pending decisions: to fill or not applicable
- Implementation status / deviations from confirmed scope: to fill
- If implementation started before confirmation: explicitly mark after-the-fact, state the gap and pending confirmation; otherwise not applicable

## Test plan

- [ ] `gofmt -l cmd internal` clean, `go vet ./...`, `staticcheck ./...` (`2026.2.2`)
- [ ] `go test -race -count=1 ./...`
- [ ] `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/keel-sandbox ./cmd/keel-sandbox`
- [ ] `bash scripts/check-source-lines.sh . && bash scripts/check-repo-size.sh . && bash scripts/check-secrets.sh .`
- [ ] Docker Compose / real isolation backend / cross-repo verification (record actual output below, or state why excluded / not run)

<!-- 记录实跑命令、对应提交 SHA、运行环境、实际输出与证据；明确标注未执行项与排除原因，不把编译通过或入口绿灯当作端到端验证。 -->

### Bug fixes only

<!-- 非缺陷修复 PR 请删除本小节。一行一个独立缺陷（或链接已有完整记录）。处理优先级（P0–P4）与影响范围分开填写；未证实原因/定位与未运行验证须如实标明。 -->

| Issue | Priority / rationale | Impact | Observed / reproduction | Expected / basis | Cause status / evidence | File / symbol / commit or stable line | Fix | Regression / version / environment / result / evidence | Owner / status / closure reason |
|---|---|---|---|---|---|---|---|---|---|
| To fill | Untriaged | Unknown | To fill | To confirm | Unconfirmed | Not located | To fill | Not verified | To fill |

## Breaking changes

- [ ] No breaking changes
- [ ] Breaking change — describe migration / SemVer / `CHANGELOG.md` impact below

## Checklist

- [ ] PR title follows `type(scope): description`; one primary purpose, secondary changes explained
- [ ] Commit messages or proposed final squash message match the actual merge strategy; breaking-change markers recorded when applicable
- [ ] `README.md` / `NOTES.md` / `CHANGELOG.md` / directory `README.md` updated if contracts or layout changed
- [ ] No `.env`, API keys, or runtime workspace artifacts committed
- [ ] Linked issues referenced above
