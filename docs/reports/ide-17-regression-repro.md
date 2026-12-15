# IDE-17 标签化发布端到端回归 · 可复现附录

> 测试角色产出的复现工具，非产品代码；脚本均放在临时 worktree 内运行，未并入任何产品分支。
> 被测版本：`4793c0f`（`master`，= PR #5 合并点，已含 IDE-11/12/13/14/15/16 全部落地）。
> 所有账号口令均运行时随机生成或用本地伪造占位，样本全部脱敏虚构；不含任何真实凭据、token、用户数据。

## 一、环境与前提

- Go 1.27.2 / darwin-arm64；Node v26；`jq`、`curl`、`sqlite3`、`openssl`、`ssh-keygen` 可用。
- 全局 `playwright` 可解析（仓库 smoke harness 的口径：本地包 → 全局包 → 缓存 chromium）。
- **务必用集成版**：`git worktree add --detach <dir> 4793c0f` 后在该目录内构建；不要在各 feature 分支上验（会缺合并后的字段/文案）。
- 前端需先 `vite build` 并把 `web-next/dist` 拷进 `internal/webui/dist`（`go:embed`），控制端才会提供真实前端页面。

## 二、可复现命令（一键序列）

```bash
WT=<你的 worktree 路径>; cd "$WT"

# 1) Go 全量 + 竞态闸门
go test ./... -count=1
go test -race ./internal/store ./internal/api \
  -run 'AppServerTags|ReleaseTarget|EmptyReason|OrphanRelease|ListReleases|Migration0020|ReleasesExposeAppName|ReleaseCarriesAppName' -count=1

# 2) 前端构建 / 类型 / i18n
cd web-next
npx vue-tsc -b                       # 0 错误
npx vite build                       # 成功
node scripts/check-i18n-keys.mjs     # zh = en，无未翻译键
cd .. && rm -rf internal/webui/dist/* && cp -R web-next/dist/. internal/webui/dist/

# 3) 全量 smoke（20 个套件，0 非零退出）
for f in web-next/scripts/smoke-*.mjs; do node "$f" || echo "FAILED: $f"; done
# 关键套件：smoke-app-tags(25) / smoke-releases(67) / smoke-apps(39) / smoke-dashboard(64)

# 4) 真后端二进制（控制端 + DEV-ONLY devssh，绝不进发布产物）
CGO_ENABLED=0 go build -o bin/leadstack ./cmd/leadstack
CGO_ENABLED=0 go build -o bin/leadstack-devssh ./cmd/leadstack-devssh

# 5) 6 组场景 · 真实接口/编排层回归（44 项断言）
bash scripts/ide17_live_regression.sh       # 期望 RESULT: PASS=44 FAIL=0

# 6) 真机时间维度 · 真实浏览器 + 真实编排器（4 项断言）
bash scripts/ide17_browser_live.sh          # 期望 RESULT: PASS=4 FAIL=0

# 7) 范围口径核对（4 项断言）
bash scripts/ide17_scope_edge.sh            # 期望 RESULT: PASS=4 FAIL=0
```

脚本输出的 `EV |` 行是脱敏实测证据；`PASS/FAIL` 行是断言。三份日志见附件 `IDE-17-实测证据.txt`。

## 三、手工手顺（真机 / 联调环境，浏览器可眼见为实）

1. **主链路**：应用「电商-web」绑定标签 `web` → 保存后刷新仍选中 → 「立即发布」→ 目标区只列持 `web` 的机器、计数「可选 N 台 / 共 M 台」→ 勾选提交 → **停在列表页不点任何刷新**，2–3 秒内状态徽标由「发布中」自己变「成功」→ 该发布位于列表首屏第一行、应用名/版本正确。
2. **实时边界**：进入该发布详情 → 展开某台服务器日志，日志自动追加、不重复、不漏行（Network 里 `…/logs?after_seq=N` 的 N 递增）→ 终态后静置 6 秒，Network 不再有 `GET /releases/{id}` 与 `…/logs` → 切到别的标签页再切回，切回瞬间补发一次请求。
3. **范围受限账号**：建分组只含 web-01、角色 `deploy.read+server.read` 且 scope=groups → 登录后「目标服务器」候选只 1 台、列表只显示与该范围有交集的发布；空成员分组 → 空态提示「当前账号还没有被授权的服务器」；有服务器但无发布的分组 → 「当前授权范围内暂无发布记录」。两者文案可区分。
4. **存量应用**：未绑定标签的应用 → 弹窗列全部服务器 + 「未绑定标签，发布范围为全部服务器」退化提示 → 提交任意机器（含 `db`）照常 201 并推进到 success。
5. **无命中 / 越界**：绑定「无任何服务器持有」标签的应用 → 弹窗阻断块 + 提交/预览禁用 + 读屏可拿到原因；绕过前端 `POST /releases` 提交越界目标 → 400 且报文点名不匹配服务器。
6. **孤儿数据**：造一条发布后由运维直删其应用（正常 `DELETE /apps` 在有发布时返回 409）→ 列表与详情仍 200，`app_name=""` 且字段存在（不报错、不空白应用名异常）。

## 四、踩坑记录（避免同一问题重复发生）

- **两台逻辑服务器共用一个 devssh 部署根**时，`strategy=all` 会并行抢 `current` 符号链接，导致一条 run `failed` —— 这是验收环境假象（真实多机不存在共享路径），仓库 `scripts/verify_deploy_rollout.sh:160` 已注明。主链路复现请用 `strategy=canary, canary_count=1` 串行两批。首轮 4 条 FAIL 全部来源于此 + 一处字符串顺序断言，均非产品缺陷；修正后 44/44 全绿。
- `GET /servers?tag=web` 的返回顺序不保证，断言要用集合/排序比较，不要固定字符串顺序。
- 断网/失败恢复、切后台暂停等**纯前端时序**用 `smoke-releases.mjs`（hermetic mock API）断言更稳定；真后端侧只验接口契约（终态不可变、`after_seq` 增量）。

## 五、跨角色待确认项的回归结论

- **IDE-14 待决策 3 / IDE-16 待确认 3（`GET /servers` 是否 = 授权范围）**：**是**。`internal/api/handlers_servers.go:179` 在分页前 `filterServersByScope`，实测受限账号只返回组内那 1 台。因此「共 M 台」的 M 与可提交范围一致，设计稿假设成立，前端无需改计数口径。
- **越界目标报文**：实测含不匹配服务器名与标签（`目标服务器不在应用绑定标签 [web] 范围内，以下服务器未持有任一标签: db-01(<id>)`），IDE-14 待决策 4 可关闭；前端沿用后端 message 即可。
- **`empty_reason`**：实测 `scope_empty` / `scope_no_match` 两态可区分，分页模式同样带该字段，全局 admin 不误报；IDE-15 契约落地正确。

## 六、代码锚点（集成版实测）

| 能力 | 位置 |
|---|---|
| 迁移 0020 `apps.server_tags` | `internal/store/migrations/0020_app_server_tags.sql` |
| 标签校验 / 越界 400 | `internal/api/handlers_deploy.go`（`checkAppTagTargets`，`handleCreateRelease` 内 `requireServersInScope` 之后） |
| 空集语义 `empty_reason` | `internal/api/handlers_deploy.go:1268-1305`、`writeReleaseList` |
| 范围过滤在分页前 | `internal/api/handlers_deploy.go:1205-1260`、`handlers_servers.go:179` |
| 日志增量 `after_seq` | `internal/store/deploy.go:1084/1114`（`seq = MAX+1`，`seq > afterSeq`） |
| 前端三态唯一口径 | `web-next/src/lib/deploy-domain.ts:487 resolveReleaseTargets` |
| 轮询 / 停表 / 播报 | `web-next/src/composables/useLivePoll.ts`、`useLiveAnnouncer.ts` |
