## 需求理解与假设

本单只出设计稿，不改代码。范围 = issue 列出的 7 个视图，每个都要 **正常 / 空 / 加载失败** 三态（另补「加载中」骨架，因为前端必须实现），并给出可直接落地的中英文案键。

**已锁定口径（父单决策，不再讨论）**：服务器数 = 绑定标签命中的服务器数（未绑标签 = 可见服务器总数）；「安全标签」= 服务器详情「安全」tab；备份历史条目永久保留；发布列表服务器展示 = 「N 台 + 前 3 个名称」可展开。

### 代码事实核对（设计据此落地，不臆造）

| 事实 | 位置 | 对设计的影响 |
|---|---|---|
| `releaseStats()` 已含 `canceled` / `total`，但列表与详情只渲染成功/失败/进行中三段 | `web-next/src/lib/deploy-domain.ts`、`pages/releases/ReleasesPage.vue`、`pages/apps/AppDetailPage.vue` | 进度组件直接补第四段 + 合计，不新造口径 |
| `releaseStatusTone()` 已把 `canceled` 映射为 `muted` | `web-next/src/lib/deploy-domain.ts` | 已取消用中性色，不新增语义色 |
| 发布详情时间线已有 `run.server_name \|\| run.server_id` 的 ID 兜底先例 | `pages/releases/ReleaseDetailPage.vue` | 目标服务器列沿用同一兜底规则与样式 |
| 应用列表「最近发布」已渲染徽标 + 相对时间；服务器数写的是 `app.server_count ?? 0` | `pages/apps/AppsPage.vue` | 必须删掉 `?? 0` 兜底，否则后端缺字段会被静默显示成 0 |
| 发布列表无分页 UI，`useReleases` 默认 `limit: 200` | `composables/useReleases.ts` | 分页是新增控件，不是改造 |
| 已有游标分页范式：`has_more` / `next_cursor` / 「加载更多」/ 失败保留已加载项 | `pages/ops/AuditPage.vue`、`.ls-adminpage__pager` | 分页控件复用该范式，不发明第二套 |
| `.ls-deploy__table` 有 `min-width: 44rem` + `.ls-deploy__scroll{overflow-x:auto}`，窄屏是横向滚动 | `styles/main.css` | **当前窄屏不降级**，验收要求的卡片式必须新增 CSS；可照抄 `.ls-adminpage__table` / `.ls-checkspage__table` 的 `td::before{content:attr(data-label)}` 范式 |
| 服务器详情 tab 契约集中在 `ServerDetailTab` 联合类型 + `SERVER_DETAIL_TABS` + `SERVER_DETAIL_TAB_QUERY` | `src/router/serverDetailTab.ts` | 新增「发布」tab 要同步这三处，深链 `?tab=releases` |
| 安全 tab 现有组件是只读（`server.checks.readOnly` / `notRunHere`） | `components/server-detail/ServerChecksTab.vue` | 新增写入口，保留「不提供执行按钮」的既有约束 |
| 检测表单 props 只有 `check`；`supportsProbe` 仅 tcp/http/ping；创建走 `POST /checks` 带 `server_ids` | `components/checks/CheckFormDialog.vue` | 「锁定当前服务器」是新模式；process 预设不显示探测通道 |
| 备份 tab 只有配置 + 现存文件列表，`canWrite` 来自 `server.write` | `components/server-detail/ServerDatabaseBackupTab.vue` | 历史是新增区块，不动现有配置编辑流程 |
| i18n 为扁平点号键、13 个领域文件同名同结构，`pnpm check:i18n` 要求 zh/en 键集合逐字相等（当前基线 3530 / 3530） | `src/i18n/**`、`scripts/check-i18n-keys.mjs` | 新增键必须 zh/en 成对加，并重跑该闸门 |

### ⚠️ 一处必须先纠正的口径偏差（不阻塞本稿，但会影响后端 T7）

父单方案里写的检测写权限是 `checks.write`，**代码里不存在这个权限点**。权限目录的唯一事实源是 `internal/auth/perm.go`：检测读 = `check.read`、检测写 = `check.write`（单数），路由 `internal/api/router.go` 用的也是 `auth.PermCheckWrite`；前端 `pages/ChecksPage.vue` 判的是 `can('check.write')`。本设计稿按 **`check.write`** 写。请产品/后端在 T7 落地前把权限点改成 `check.write`，否则会出现「按钮渲染了但接口 403」。

另外：数据库备份现有接口的权限是读 `server.read`、写 `server.write`（`internal/api/router.go`），**不是** `backup.*`。备份历史查询接口建议沿用 `server.read`（见「待后端确认」）。

### 假设（信息不足处按最小可行推进，均可推翻）

- **假设 1**：进度四态中的「进行中」包含排队（`pending`）与执行中（`running`），不单列「排队」。理由：现有 `releaseStats` 就是把非终态合并为 `active`；单列会破坏「3 / 1 / 0 / 1」这一验收形态。
- **假设 2**：行内「重试」复用页面级刷新（整页重拉），不新增按行请求。理由：不新增后端契约；失败行数通常很少。
- **假设 3**：目标服务器展开用**行内展开**（表格内追加一行），不用 hover 浮层。理由：触屏与键盘可达、不遮挡相邻行、可截图留证。
- **假设 4**：本单按 issue 范围只做「添加检测指标」，不做编辑/删除（父单 R8 提到编辑/删除，列为待决策）。
- **假设 5**：预设是前端常量（下方给出默认表）；若后端提供预设枚举，以后端为准，文案键仍由前端 i18n 提供。
- **假设 6**：前端不做任何二次推导——四态计数、合计、目标台数、口径标记全部由后端给字段，前端只渲染。理由：父单已把「一处算、多处读」定为验收指标。

## 用户流程

### F1 看懂一次发布的进度（列表 → 详情）

1. 打开「发布记录」→ 每行「进度」列渲染 `成功 / 失败 / 进行中 / 已取消` 四个数字 + `共 N 台`。
2. 悬停/聚焦该格 → 显示四态释义（含「已取消」为什么会出现）。
3. 有未进终态的发布 → 页面自动轮询（现有 `useLiveAnnouncer` 播报，最多两条，不刷屏）。
4. 分支：
   - 无进度数据（后端没给或 total 为 0）→ 显示「—」+「暂无进度数据」，**不显示 0**。
   - 拉取失败 → 「—」+「进度加载失败」+ 行内「重试」（触发页面刷新）。
   - 四态之和 ≠ 合计（脏数据）→ 「—」+「进度数据不一致」+ 重试，不渲染分段条（避免误导）。
5. 点「详情」→ 发布详情页用**展开形态**渲染同一组数字（分段条 + 四项图例 + 合计），数值必须与列表一致。

### F2 确认发布打到了哪些机器

1. 列表「目标服务器」列显示 `N 台` + 前 3 个名称（每行带状态点与状态文字）。
2. `N ≤ 3` → 三个名称全列，**不出现**展开按钮。
3. `N > 3` → 前 3 个 + 「还有 M 台」；点「展开全部 N 台」→ 行内展开全量列表（含失败步骤摘要、跳服务器详情），同时自动收起其它已展开的行。
4. 分支：
   - 服务器已删（无名称）→ 显示 ID（等宽）+「服务器已删除」徽标，不可点击。
   - `target_count = 0` → 「无目标服务器」占位，不显示「0 台」。
   - 拉取失败 → 「—」+「目标服务器加载失败」+ 重试。
   - 目标台数与进度合计不一致 → 展开态顶部提示「目标服务器数与进度合计不一致」。

### F3 翻页

1. 首屏 20 条，底部显示「已加载 20 条」+「加载更多」。
2. 点「加载更多」→ 按钮进入 loading（`disabled` + `aria-busy` + spinner），已加载列表不清空；成功后追加，焦点留在按钮上，播报「已加载 N 条」。
3. 改筛选（应用 / 状态 / 关键词）→ 重置游标、清空已加载、从第一页重拉；筛选写回 URL，游标不写回 URL。
4. 分支：
   - 加载更多失败 → 已加载列表保留 + 行内错误「加载更多失败」+「重试」，游标不丢。
   - `has_more = false` → 按钮隐藏，显示「已加载全部 N 条」。
   - 轮询期间翻页 → 只刷新已加载页，不重置展开态与滚动位置；新发布插入首行并播报。

### F4 应用列表两列

1. 「最近发布」列：版本 + 状态徽标 + 相对时间（`title` 给绝对时间）。
2. 「服务器数」列：数字 + 口径说明小字。
3. 分支：
   - 字段为 `null`（真无发布）→「暂无发布」。
   - 字段**缺失**（后端没返回）→「最近发布不可用」+ 重试（不能当成「暂无发布」，否则契约缺失会被静默掩盖）。
   - 未绑定标签 → 数字 + 「按全部可见服务器计算」；列头 info 按钮可展开完整口径说明。
   - 绑定标签但命中 0 台 → 数字 `0` + 「标签未命中任何服务器」（合法 0，与失败区分）。
   - 拉取失败 → 「—」+ 行内重试（icon-only，`aria-label` 带应用名）。

### F5 服务器详情看「这台机器发过什么」

1. 打开服务器详情 → tab 栏在「安全」之后出现「发布」。
2. 进入 tab → 按时间倒序列出该台参与过的发布：应用 / 版本 / 本机状态 / 该次发布整体进度（紧凑形态）/ 时间 / 「详情」。
3. 深链 `?tab=releases` 直达；页内切换 `router.replace` 写回（沿用现有范式）。
4. 分支：
   - 从未参与发布 → 「这台服务器还没有发布记录」+ 引导文案。
   - 范围外 → 「当前授权范围内暂无发布记录」。
   - 缺 `deploy.read` → tab 仍可见，内容区只给权限说明，**不发请求**（沿用现有 `TOOL_TABS` 范式）。
   - 加载失败 → 错误块 + 重试。
   - 存在进行中发布且 tab 可见 → 轮询；离开 tab 停止。

### F6 查备份执行历史

1. 备份 tab → 每个配置卡片下方新增「执行历史」区块，默认展开首屏 5 条。
2. 每条：触发方式 / 起止时间 / 耗时 / 结果 / 文件名 / 大小 / 失败原因 / 下载。
3. 分支：
   - 文件已被保留策略清理 → 条目仍在；文件名后加「文件已清理」徽标；下载按钮 `disabled` + `aria-disabled` + 同行可见说明（不只靠 `title`）。
   - 运行中 → 结果「运行中」+ spinner + 「已运行 X」。
   - 失败 → 失败原因单行截断，点「展开全部」看全文。
   - 无记录 → 「还没有执行记录」+ 引导（有 `server.write` 时给「开始备份并下载」入口）。
   - 加载失败 → 区块级错误 + 重试，**不影响配置表单**（表单错误仍走原有通道）。

### F7 在安全 tab 加检测指标

1. 安全 tab 右上角「添加检测指标」（仅 `check.write` 时渲染；否则显示「需要 check.write 权限…」+ 保留「只读」chip）。
2. 打开表单 → 顶部「预设」四个 chip：nginx / mysql / redis / 自定义应用。
3. 选预设 → 自动填类型 / 目标 / 最小进程数 / 默认名称，全部可改；「自定义应用」聚焦到检测目标输入框。
4. mysql / redis / nginx 预设旁给「改用端口探测」次级按钮 → 切到 TCP 类型，目标用**该服务器的可达地址**（复用 `serverAddress(server)` / `server.host` 规则，不写死 IP）。
5. 目标服务器区只读：「仅绑定到：{name}（{host}）」；不发 `GET /servers`。
6. 保存 → `server_ids = [当前服务器]` → 成功后关闭弹窗、列表立即重拉、新条目高亮 2s、提示「已添加检测指标「{name}」」。
7. 分支：
   - 校验失败 → 复用现有 `checks.form.error*` 行内错误。
   - 服务器为 SSH 接入且选了进程类预设 → 表单顶部提示进程检测在目标机执行、可能失败。
   - 切换预设时目标已被手动改过 → 覆盖并给行内提示「已按预设覆盖检测目标」，不弹窗。

## 组件规格（新增）

### C1 发布进度 `ReleaseProgress`

- **输入（待后端确认字段名）**：`runs_summary = { success, failed, active, canceled, total }`。前端不做本地折算，不再依赖 `release.runs`。
- **不变量**：`success + failed + active + canceled === total`；渲染前校验，不满足走「数据不一致」态。
- **紧凑形态**（列表单元格 / 应用详情最新发布卡片 / 服务器发布 tab）：

```
3 / 1 / 0 / 1          共 5 台
▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬   ← 0.25rem 高分段条，aria-hidden="true"
```

  - 顺序固定：成功 / 失败 / 进行中 / 已取消；分隔符 `/` 用 `--ls-text-subtle`。
  - 数字 `font-variant-numeric: tabular-nums`；**计数为 0 的段仍显示数字**，但颜色降为 `--ls-text-subtle`（0 不抢眼，验收要求 3 / 1 / 0 / 1 完整可见）。
  - 合计用 `--ls-text-2xs` + `--ls-text-subtle`，文案 `release.progress.total`。
  - 整格 `aria-label` = `release.progress.ariaLabel`（四个计数 + 合计的完整句子）；`title` = `release.progress.canceledHint`；icon-only 重试用 `release.progress.retryNamed`。
  - 灰度徽标（现有 `release.canaryBadge`）**保留在进度格内右侧**，不被进度组件吞掉。

- **展开形态**（发布详情页 / 展开行）：

```
▬▬▬▬▬▬▬▬▬▬▬▬▬▬ ▬▬▬▬ ▬▬▬▬ ▬▬▬▬      ← 0.5rem 高分段条，全宽，圆角 --ls-radius-full
● 成功 3 台（60%）   ● 失败 1 台（20%）
● 进行中 0 台（0%）  ● 已取消 1 台（20%）
共 5 台
```

  - 段宽 = `count / total`；段间留 1px 间隙（保证相邻同色段可分辨）；轨道色 `--ls-surface-muted`。
  - 区块标题用 `release.progress.label`；图例下方一行小字用 `release.progress.hint`（说明顺序固定与加总规则）。
  - 段色：成功 `--ls-success`、失败 `--ls-danger`、进行中 `--ls-warning`、已取消 `--ls-border-strong`。
  - 图例每项 = 色块 + 标签 + 数字 + 占比；占比四舍五入到整数，允许合计 99%/101%，**不修正**。
  - 颜色不是唯一信息通道：图例文字与数字始终可见，分段条 `aria-hidden="true"`。

- **五态**：

| 态 | 触发 | 渲染 | 文案键 |
|---|---|---|---|
| 正常 | `total > 0` 且不变量成立 | 四态数字 + 合计 + 条 | `release.progress.compact` / `total` / `legendItem` |
| 空 | 字段缺失或 `total === 0` | 「—」+ 一行小字，**不渲染条、不显示 0** | `release.progress.noData` |
| 加载失败 | 请求失败 | 「—」+ 警示图标 + 小字 + 行内「重试」 | `release.progress.loadFailed` |
| 加载中 | 首次加载 | `.ls-skeleton`（6rem × 1rem），不显示 0 | — |
| 数据不一致 | 四态之和 ≠ `total` | 「—」+ 小字 + 重试，不渲染条 | `release.progress.inconsistent` |

- **动效**：段宽变化用 `--ls-duration` 过渡；`prefers-reduced-motion: reduce` 下不做过渡。

### C2 目标服务器 `ReleaseTargets`

- **输入（待后端确认）**：`target_count` + `targets[]`（`server_id` / `server_name` / `status` / `failed_step`），列表里至少给前 3 条摘要。
- **折叠态**：

```
8 台
● web-01   成功
● web-02   失败
● web-03   进行中
[展开全部 8 台]
```

  - `N ≤ 3` → 全部列出，**不渲染展开按钮**（验收：目标 3 台 → 「3 台」+ 3 个名称）。
  - `N > 3` → 前 3 条 + 「还有 M 台」（`release.targets.more`）+ 「展开全部 N 台」（`release.targets.expand`）；收起用 `common.collapse`。
  - 列头用 `release.targets.label`；折叠态整格 `aria-label` = `release.targets.ariaLabel`；icon-only 重试用 `release.targets.retryNamed`。
  - 每条：状态点 + 名称 + 状态文字（复用 `.ls-srv-status--{tone}`）；名称 `overflow-wrap: anywhere`，最多 2 行，超出 `title` 给全名。

- **展开态**（行内追加 `<tr class="ls-deploy__row--targets">`，`colspan` 覆盖全列）：

```
共 8 台目标服务器（release.targets.expandedTitle）     [收起]（common.collapse）
● web-01   成功
● web-02   失败 · 失败步骤：重启服务              [查看服务器]
● web-03   进行中
…（max-height: 24rem 内滚动，标题行 sticky）
○ 9f2c1a…  已取消 · 服务器已删除
```

  - 全量列表按后端顺序渲染，**前端不重排**；折叠前 3 必须等于全量前 3。
  - 同一时间只展开一行（展开新行自动收起旧行），避免多行展开把表头挤出视口。
  - 服务器已删：`server_name` 为空 → 显示 `server_id`（`--ls-font-mono`）+「服务器已删除」徽标，不可点击，`title` = `release.targets.deletedHint`。

- **五态**：正常 / 空（`target_count === 0` → `release.targets.empty`，不显示「0 台」）/ 加载失败（`—` + `loadFailed` + 重试）/ 加载中（骨架）/ 不一致（展开态顶部 `release.targets.inconsistent`）。

### C3 游标分页 `CursorPager`

```
已加载 20 条                                  [加载更多]
已加载 20 条        加载更多失败  [重试]
已加载全部 120 条
```

- 布局复用 `.ls-adminpage__pager`（左信息、右按钮）；窄屏按钮 `flex: 1 1 auto` 通栏，信息行在上。
- **模式**：默认**追加式「加载更多」**（`release.pager.loadMore`，与 `AuditPage` 一致，保留已读上下文）；加载中按钮文案 `release.pager.loading`；按钮 `title` 给 `release.pager.keepFilters`。替换式「上一页 / 下一页」需后端反向游标，列为待决策。
- **五态**：有更多（按钮可用）/ 加载中（`disabled` + `aria-busy` + `.ls-spinner`，列表不清空）/ 失败（保留已加载 + 行内错误 + 重试，游标不丢）/ 到底（按钮隐藏 + `release.pager.end`）/ 空列表（不渲染控件，由页面空态接管）。
- **筛选跨页保持**：筛选变更 → 重置游标 + 清空已加载 + 从第一页重拉；请求始终携带当前筛选；筛选写回 URL，游标不写回 URL。
- **无障碍**：追加后焦点留在按钮；`aria-live="polite"` 独立区域播报 `release.pager.loaded`；按钮 `aria-describedby` 指向计数。

### C4 应用列表两列（列级规格）

| 列 | 正常 | 空 | 失败 | 加载中 |
|---|---|---|---|---|
| 最近发布 | `v{version}` + 状态徽标 + 相对时间（`title` 绝对时间） | `last_release === null` → 「暂无发布」 | 字段缺失或请求失败 → 「—」+ 重试 | 整页骨架（行内不做骨架，避免闪烁） |
| 服务器数 | 数字（tabular-nums，右对齐）+ 口径小字 | 命中 0 台 → 数字 `0` + 「标签未命中任何服务器」 | 「—」+ icon-only 重试（`aria-label` 带应用名） | 同上 |

- 口径小字（`--ls-text-2xs` + `--ls-text-subtle`，位于数字下方）：绑定标签 → `apps.servers.byTags`；未绑定 → `apps.servers.allVisible`。
- 列头「服务器数」右侧加可聚焦 info 按钮（`.ls-chip--button`，命中区 ≥ `--ls-hit-size`，`aria-label` = `apps.col.serversHint`），点按展开一段口径说明 `apps.servers.howCounted`；**不能只靠 `title`**（触屏与键盘不可达）。
- 必须删除 `app.server_count ?? 0` 与「缺字段当无发布」的兜底：区分 `null`（真无发布）与 `undefined`（契约缺失）。

### C5 服务器详情「发布」tab

- tab 顺序：`概览 / 访问账号 / 安全 / 发布 / 日志 / 数据库备份 / 一键登录 / SSH 登录信息`（发布插在「安全」之后）。
- 路由：`src/router/serverDetailTab.ts` 的 `ServerDetailTab` 联合类型、`SERVER_DETAIL_TABS`、`SERVER_DETAIL_TAB_QUERY` 三处同步；深链 `?tab=releases`；未知值仍回 `overview`。
- 区块标题 `server.releases.title`、副标题 `server.releases.hint`、区块 `aria-label` 同标题。
- 列：应用（链接到 `/apps/{id}`）/ 版本 / 本机状态（`.ls-srv-status` + `server.releases.failedStep` 摘要）/ 发布进度（紧凑 `ReleaseProgress`）/ 时间 / 「详情」（`/releases/{id}`）。
- 权限：`server.read` + `deploy.read`；缺 `deploy.read` → tab 可见、内容区只给说明、零请求。
- 分页：`CursorPager`（追加式）；轮询仅在 tab 可见且存在进行中发布时开启。
- tab 键盘行为沿用现有 roving tabindex（`onTabKeydown`）+ `revealActiveTab()`（320px 下把选中 tab 滚进可视区）。

### C6 备份「执行历史」

```
执行历史                                   [仅看可下载]
历史记录永久保留；磁盘文件按「保留份数」清理，清理后记录仍在但无法下载。
┌──────┬──────────────────────┬──────────┬──────┬────────────────────────┬────────┬──────────┬────────┐
│ 触发 │ 起止时间             │ 耗时     │ 结果 │ 文件名                 │ 大小   │ 失败原因 │ 操作   │
├──────┼──────────────────────┼──────────┼──────┼────────────────────────┼────────┼──────────┼────────┤
│ 定时 │ 12-09 02:00 → 02:04  │ 4 分 12 秒│ 成功 │ app_prod-1209.sql.gz   │ 12.4 MB│ —        │ 下载   │
│ 手动 │ 12-08 15:20 → 15:21  │ 1 分 02 秒│ 失败 │ —                      │ —      │ mysqldump: Access denied… [展开全部] │ — │
│ 定时 │ 12-07 02:00 → 02:03  │ 3 分 40 秒│ 成功 │ app_prod-1207.sql.gz [文件已清理] │ 12.1 MB│ —   │ 下载（禁用）文件已清理 │
└──────┴──────────────────────┴──────────┴──────┴────────────────────────┴────────┴──────────┴────────┘
[加载更多]
```

- 位置：`ServerDatabaseBackupTab` 内每个配置卡片下方，默认展开首屏 5 条 + `CursorPager`。
- 触发方式：`.ls-chip--muted` + 文案（手动 / 定时）。
- 结果：成功 `.ls-badge--success` / 失败 `.ls-badge--danger` / 运行中 `.ls-badge--warning` + `.ls-spinner` + `runningFor`。
- 文件已清理：文件名后加 `.ls-badge--muted`「文件已清理」；下载按钮 `disabled` + `aria-disabled="true"` + `aria-label` = `server.database.history.downloadDisabled` + **同行可见小字**说明 + `title` 兜底。
- 失败原因：单行截断 + 「展开全部」（`server.database.history.reasonExpand`）/「收起」（`common.collapse`）按钮（`aria-expanded`），全文 `overflow-wrap: anywhere`。
- 区块 `aria-label` = `server.database.history.ariaLabel`（带库名，区分多个配置）。
- 「仅看可下载」筛选 chip（`.ls-chip--button` + `aria-pressed`）为可选增强（见待决策）。
- 区块级错误与表单错误**分通道**：历史加载失败不得影响配置编辑与「开始备份并下载」。
- 权限：读 `server.read`（待后端确认）；执行/下载沿用现状（写 `server.write`，下载读 `server.read`）。

### C7 安全 tab「添加检测指标」+ 预设

```
┌ 添加检测指标 ──────────────────────────────────────┐
│ 预设   [nginx] [mysql] [redis] [自定义应用]          │
│        选择预设会自动填好类型与目标，之后仍可修改      │
│ 名称   [nginx 进程]                                 │
│ 类型   [进程 ▾]                                     │
│ 检测目标 [nginx]   进程名 nginx；常用端口 80 / 443     │
│                  [改用端口探测（10.0.0.11:80）]        │
│ 最小进程数 [1]                                      │
│ 间隔 [60] 秒        超时 [5] 秒                      │
│ 目标服务器（只读）                                   │
│   仅绑定到：web-01（10.0.0.11）                      │
│   从服务器详情进入时只能绑定当前服务器；…              │
│                              [取消]  [保存]          │
└─────────────────────────────────────────────────────┘
```

- 入口：`ServerChecksTab` 头部右侧 `.ls-btn--primary`「添加检测指标」（`server.checks.add`），按钮旁说明 `server.checks.addHint`；仅 `check.write` 渲染，否则显示 `server.checks.needWrite` 并保留「只读」chip。既有「本页不提供执行按钮」约束不变。
- 表单：复用 `CheckFormDialog`，新增「锁定服务器」模式 —— 目标区从多选 checkbox 列表改为只读单行，**不发 `GET /servers`**；提交 `server_ids = [当前服务器]`；校验与错误键完全复用现有实现。
- 预设默认表（前端常量，可改；不写死目标机地址）：

| 预设 | 类型 | 目标 | 参数 | 默认名称 | 提示 | 次级动作 |
|---|---|---|---|---|---|---|
| nginx | process | `nginx` | `min_count=1` | nginx 进程 | 常用端口 80 / 443 | 改用端口探测 |
| mysql | process | `mysqld` | `min_count=1` | mysql 进程 | MariaDB 可填 `mariadbd`；常用端口 3306 | 改用端口探测 |
| redis | process | `redis-server` | `min_count=1` | redis 进程 | 常用端口 6379 | 改用端口探测 |
| 自定义应用 | process | 空（聚焦输入框） | `min_count=1` | 空 | 填写进程名，例如 java | — |

- 「改用端口探测」：切 `kind=tcp`，目标 = **该服务器可达地址 + 端口**（复用 `serverAddress(server)` / `server.host` 规则），探测通道默认「控制端直连」并给出 `checks.preset.portProbeHint`。
- 预设切换规则：只覆盖「类型 / 目标 / 参数 / 名称」四项，保留间隔 / 超时 / 启用；若目标已被手动改过，覆盖后给行内提示 `checks.preset.overwritten`，不弹窗。「不使用预设」（`checks.preset.clear`）清空四项并回到手动填写；最小进程数字段 hint 用 `checks.preset.minCountHint`。
- 选中态：`.ls-chip--button` + `aria-pressed="true"` + `.ls-chip--active`。
- 保存成功：关闭弹窗 → `emit('reload')` 让页面重拉 → 提示 `server.checks.added` → 新条目高亮 2s（reduced-motion 下不高亮）。
- 新建项初始 `state=unknown` / `last_result=null` → 列表显示既有「还没有结果」。
- SSH 接入 + 进程类预设 → 表单顶部 `checks.preset.sshWarning`（待后端确认 process 检测在 SSH 模式下的行为）。

## 页面与区块清单

### V1 发布进度（发布列表 / 应用详情 / 发布详情 / 服务器发布 tab）

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 发布记录 | 进度列 | 四态数字 + 合计 + 分段条 | 正常 / 空 / 失败 / 加载中 / 不一致 | 悬停或聚焦看释义；失败与不一致给行内重试 | 5 台（3 成功 1 失败 1 取消）渲染 `3 / 1 / 0 / 1` + `共 5 台`；无数据不显示 0 |
| 发布记录 | 进度列 | 灰度徽标 | 正常 | 无 | 既有 `release.canaryBadge` 仍在进度格内 |
| 应用详情 | 最新发布卡片 | 紧凑进度 | 同上 | 同上 | 与发布列表同一发布数值一致 |
| 应用详情 | 发布历史表 | 紧凑进度 | 同上 | 同上 | 同上 |
| 发布详情 | 进度卡 | 展开形态（分段条 + 四项图例 + 合计） | 同上 | 无 | 图例四项齐全、合计等于四态之和 |
| 服务器详情 | 发布 tab | 紧凑进度 | 同上 | 同上 | 与发布列表同一发布数值一致 |

### V2 目标服务器（发布列表 / 应用详情发布历史）

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 发布记录 | 目标服务器列 | `N 台` + 前 3 条（状态点 + 名称 + 状态文字） | 正常 / 空 / 失败 / 加载中 | `N ≤ 3` 无展开按钮；`N > 3` 显示「还有 M 台」 | 目标 3 台 → 「3 台」+ 3 个名称；8 台 → 折叠且可展开 |
| 发布记录 | 展开行 | 全量列表 + 失败步骤 + 「查看服务器」 | 正常 / 不一致 | 「展开全部 N 台」/「收起」；同屏只展开一行；列表内滚动 | 展开后能看到全部 N 台；前 3 条与折叠态一致 |
| 发布记录 | 目标服务器列 | 已删服务器条目 | 正常 | 不可点击，`title` 给 ID | 无名称时显示 ID + 「服务器已删除」，不留空白 |
| 应用详情 | 发布历史表 | 同上（同一组件） | 同上 | 同上 | 与发布列表一致 |

### V3 分页（发布列表 / 服务器发布 tab / 备份历史）

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 发布记录 | 列表底部 | 「已加载 N 条」+「加载更多」 | 有更多 / 加载中 / 失败 / 到底 | 点击追加；失败给重试 | 第 2 页非空且与第 1 页无重复；失败时已加载项不清空 |
| 发布记录 | 筛选栏 | 应用 / 状态 / 关键词 | 正常 | 改筛选重置游标；清除筛选同时重置分页 | 翻页保持筛选；刚创建的发布在首屏第一行 |
| 服务器详情 | 发布 tab 底部 | 同上 | 同上 | 同上 | 同上 |
| 备份 tab | 历史区块底部 | 同上 | 同上 | 同上 | 长历史可翻页，不影响配置表单 |

### V4 应用列表两列

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 应用 | 最近发布列 | 版本 + 状态徽标 + 相对时间 | 正常 / 空（`null`）/ 不可用（字段缺失）/ 失败 | 悬停看绝对时间；失败给行内重试 | 有发布时显示版本 + 状态 + 相对时间；从未发布显示「暂无发布」；不再恒为「无发布」 |
| 应用 | 服务器数列 | 数字 + 口径小字 | 正常 / 命中 0 台 / 失败 | 失败给 icon-only 重试 | 标签命中 3 台 → `3`；未绑定标签 → 可见服务器总数 + 「按全部可见服务器计算」；失败 → 「—」+ 重试，**不显示 0** |
| 应用 | 服务器数列头 | info 按钮 + 口径说明 | 折叠 / 展开 | 点击或回车展开说明 | 口径可被键盘与触屏读到，不只靠 `title` |

### V5 服务器详情「发布」tab

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 服务器详情 | tab 栏 | 「发布」tab | 正常 | 键盘左右键切换；深链 `?tab=releases` | tab 顺序与键盘行为与现有 tab 一致；深链直达 |
| 服务器详情 | 发布 tab | 列表（应用 / 版本 / 本机状态 / 进度 / 时间 / 详情） | 正常 / 空 / 范围外空 / 失败 / 无权限 | 「详情」跳发布详情；应用名跳应用详情 | 参与 4 次发布 → 倒序 4 条；本机状态与失败步骤可见；范围外数据不出现 |
| 服务器详情 | 发布 tab | 分页控件 | 见 V3 | 见 V3 | 可翻页 |

### V6 数据库备份「执行历史」

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 备份 tab | 配置卡片内 | 历史区块头 + 说明 | 正常 | 「仅看可下载」筛选（可选） | 说明写明「历史永久保留、文件按保留份数清理」 |
| 备份 tab | 历史表 | 触发方式 / 起止时间 / 耗时 / 结果 / 文件名 / 大小 / 失败原因 / 下载 | 正常 / 空 / 失败 / 加载中 | 下载；失败原因展开收起 | 近 7 天 8 次（7 成功 1 失败）→ 8 条，字段齐全；手动与定时都进历史 |
| 备份 tab | 历史表 | 已清理条目 | 正常 | 下载按钮禁用 | 条目仍在；下载置灰且有可见说明，不只靠 `title` |
| 备份 tab | 历史区块 | 错误块 | 加载失败 | 重试 | 历史失败不影响配置编辑与立即执行 |

### V7 安全 tab「添加检测指标」

| 页面 | 区块 | 元素 | 状态 | 交互 | 验收点 |
|---|---|---|---|---|---|
| 安全 tab | 卡片头部 | 「添加检测指标」按钮 / 权限说明 | 有 `check.write` / 无权限 | 点击打开表单 | 无权限时入口不渲染并给所需权限说明；仍不提供执行按钮 |
| 表单 | 预设区 | 四个预设 chip + 提示 | 未选 / 选中 | 点选预填；可再改 | 选 nginx → 自动填 process + nginx 且可改；预设不写死目标机地址 |
| 表单 | 目标区 | 「仅绑定到：{name}（{host}）」只读行 | 正常 | 无 | 只能建绑定当前服务器的检测项；不发 `GET /servers` |
| 表单 | 端口探测 | 「改用端口探测」次级按钮 + 提示 | 正常 | 切 TCP 并填该服务器可达地址 | 目标地址来自服务器数据，不是硬编码 IP |
| 表单 | 提示条 | SSH 接入警告 | 条件显示 | 无 | SSH 接入 + 进程类预设时可见 |
| 安全 tab | 列表 | 新增条目 | 正常 | 保存后自动重拉 | 保存成功立即出现该检测项与初始状态（未知 / 还没有结果） |

## 三态矩阵

| 视图 | 正常 | 空 | 加载失败 | 加载中（补充） |
|---|---|---|---|---|
| V1 发布进度 | 四态数字 + 合计（+ 条） | 「—」+「暂无进度数据」，不显示 0 | 「—」+「进度加载失败」+ 重试 | 骨架，不显示 0 |
| V2 目标服务器 | `N 台` + 前 3 条，可展开 | 「无目标服务器」，不显示「0 台」 | 「—」+「目标服务器加载失败」+ 重试 | 骨架 |
| V3 分页 | 「已加载 N 条」+「加载更多」 | 不渲染控件（页面空态接管） | 保留已加载 +「加载更多失败」+ 重试 | 按钮 disabled + spinner |
| V4 应用列表两列 | 版本 + 状态 + 相对时间；数字 + 口径 | 「暂无发布」；`0` + 「标签未命中任何服务器」 | 「—」+ 重试（两列各自） | 整页骨架 |
| V5 服务器发布 tab | 倒序列表 | 「这台服务器还没有发布记录」/ 范围外文案 | 错误块 + 重试 | 骨架行 |
| V6 备份执行历史 | 历史表 | 「还没有执行记录」+ 引导 | 区块级错误 + 重试（不影响表单） | 骨架行 |
| V7 检测指标表单 | 预设 + 锁定服务器表单 | 列表空态沿用既有「还没有适用的检测项」 | 保存失败走行内错误；列表加载失败沿用既有错误块 | 提交中按钮 `aria-busy` |

## 文案键清单（中英）

新增 **114** 个键，zh-CN / en-US 各加一份，按领域文件归属；另 **5** 个既有键只改值。落地后必须重跑 `pnpm check:i18n`（基线 3530 / 3530，键集合必须逐字相等）。

### A. `deploy.ts` — 发布进度（15）

> 位置：四态标签 `success` / `failed` / `active` / `canceled` 用于图例与 `ariaLabel`；紧凑形态用 `compact`；合计用 `total`；图例项用 `legendItem`；区块标题 `label`；图例说明 `hint`；三种占位分别用 `noData`（空）/ `loadFailed`（失败）/ `inconsistent`（数据不一致）；行内重试 `aria-label` 用 `retryNamed`；悬停释义 `title` 用 `canceledHint`。

| 键 | 中文 | English |
|---|---|---|
| `release.progress.label` | 发布进度 | Release progress |
| `release.progress.success` | 成功 | Succeeded |
| `release.progress.failed` | 失败 | Failed |
| `release.progress.active` | 进行中 | In progress |
| `release.progress.canceled` | 已取消 | Canceled |
| `release.progress.total` | 共 {count} 台 | {count} servers in total |
| `release.progress.compact` | {success} / {failed} / {active} / {canceled} | {success} / {failed} / {active} / {canceled} |
| `release.progress.ariaLabel` | 成功 {success} 台，失败 {failed} 台，进行中 {active} 台，已取消 {canceled} 台，共 {total} 台 | Succeeded {success}, failed {failed}, in progress {active}, canceled {canceled}, {total} in total |
| `release.progress.legendItem` | {label} {count} 台（{percent}） | {label} {count} ({percent}) |
| `release.progress.noData` | 暂无进度数据 | No progress data |
| `release.progress.loadFailed` | 进度加载失败 | Failed to load progress |
| `release.progress.inconsistent` | 进度数据不一致 | Progress data is inconsistent |
| `release.progress.canceledHint` | 灰度观察期取消或发布被中止时，未执行的服务器记为已取消 | Servers that never ran are counted as canceled when a canary hold is canceled or the release is aborted |
| `release.progress.hint` | 四项顺序固定：成功 / 失败 / 进行中 / 已取消，之和恒等于总台数 | Fixed order: succeeded / failed / in progress / canceled; the four always add up to the total |
| `release.progress.retryNamed` | 重试加载「{app}」v{version} 的进度 | Retry loading progress for {app} v{version} |

### B. `deploy.ts` — 目标服务器（14）

> 位置：列头 `label`；折叠计数 `count`；超出提示 `more`；展开按钮 `expand`；展开态标题 `expandedTitle`；条目状态文字复用既有 `releases.status.*`；失败步骤 `failedStep`；已删徽标 `deleted` + `deletedHint`；跳服务器按钮 `openServer`；占位 `empty`（空）/ `loadFailed`（失败）/ `inconsistent`（与进度合计不符）；整格 `ariaLabel`；行内重试 `retryNamed`。

| 键 | 中文 | English |
|---|---|---|
| `release.targets.label` | 目标服务器 | Target servers |
| `release.targets.count` | {count} 台 | {count} servers |
| `release.targets.more` | 还有 {count} 台 | {count} more |
| `release.targets.expand` | 展开全部 {count} 台 | Show all {count} servers |
| `release.targets.expandedTitle` | 共 {count} 台目标服务器 | {count} target servers in total |
| `release.targets.empty` | 无目标服务器 | No target servers |
| `release.targets.loadFailed` | 目标服务器加载失败 | Failed to load target servers |
| `release.targets.deleted` | 服务器已删除 | Server deleted |
| `release.targets.deletedHint` | 该服务器已从领栈移除，仅保留 ID：{id} | This server was removed from LeadStack; only its ID is kept: {id} |
| `release.targets.openServer` | 查看服务器 | View server |
| `release.targets.failedStep` | 失败步骤：{step} | Failed step: {step} |
| `release.targets.ariaLabel` | 目标服务器 {count} 台：{names} | {count} target servers: {names} |
| `release.targets.inconsistent` | 目标服务器数与进度合计不一致 | Target count does not match the progress total |
| `release.targets.retryNamed` | 重试加载「{app}」v{version} 的目标服务器 | Retry loading target servers for {app} v{version} |

### C. `deploy.ts` — 游标分页（6）

> 位置：计数与播报 `loaded`；主按钮 `loadMore`；按钮加载中文案 `loading`；失败 `loadFailed`；到底 `end`；按钮 `title` 用 `keepFilters`。

| 键 | 中文 | English |
|---|---|---|
| `release.pager.loaded` | 已加载 {count} 条 | {count} loaded |
| `release.pager.loadMore` | 加载更多 | Load more |
| `release.pager.loading` | 正在加载更多… | Loading more… |
| `release.pager.loadFailed` | 加载更多失败 | Failed to load more |
| `release.pager.end` | 已加载全部 {count} 条 | All {count} loaded |
| `release.pager.keepFilters` | 翻页会保持当前筛选条件 | Filters are kept while paging |

### D. `deploy.ts` — 应用列表两列（10）

> 位置：列头 info 按钮 `aria-label` 用 `col.serversHint`；数字下方口径小字 `byTags`（已绑标签）/ `allVisible`（未绑标签）/ `tagNoMatch`（命中 0 台）；info 展开内容 `howCounted`；两列失败文案 `servers.loadFailed` / `lastRelease.loadFailed`；行内重试 `aria-label` 用 `servers.retryNamed` / `lastRelease.retryNamed`；后端未返回字段时用 `lastRelease.unavailable`（与真无发布 `apps.noRelease` 区分）。

| 键 | 中文 | English |
|---|---|---|
| `apps.col.serversHint` | 服务器数按应用绑定的标签命中计算 | Server count is the number of servers matching the app's tags |
| `apps.servers.byTags` | 按标签命中：{tags} | Matching tags: {tags} |
| `apps.servers.allVisible` | 按全部可见服务器计算 | Counted across all visible servers |
| `apps.servers.tagNoMatch` | 标签未命中任何服务器 | No server matches these tags |
| `apps.servers.howCounted` | 口径：绑定标签时取命中该标签的服务器数；未绑定标签时取当前账号可见的服务器总数 | How it's counted: with tags bound, the servers matching those tags; without tags, all servers visible to this account |
| `apps.servers.loadFailed` | 服务器数加载失败 | Failed to load the server count |
| `apps.servers.retryNamed` | 重试加载「{name}」的服务器数 | Retry loading the server count for {name} |
| `apps.lastRelease.unavailable` | 最近发布不可用 | Last release unavailable |
| `apps.lastRelease.loadFailed` | 最近发布加载失败 | Failed to load the last release |
| `apps.lastRelease.retryNamed` | 重试加载「{name}」的最近发布 | Retry loading the last release for {name} |

### E. `servers.ts` — 服务器「发布」tab（16）

> 位置：tab 名 `server.tab.releases`；区块标题 `title`、副标题 `hint`；列头 `col.app` / `col.version` / `col.thisServer` / `col.progress` / `col.time`；空态 `emptyTitle` / `emptyText`；范围外空态 `emptyScopeTitle` / `emptyScopeText`；错误块 `loadFailed`；无权限 `noPermissionTitle` / `noPermissionText`；本机失败步骤 `failedStep`。

| 键 | 中文 | English |
|---|---|---|
| `server.tab.releases` | 发布 | Releases |
| `server.releases.title` | 发布记录 | Releases |
| `server.releases.hint` | 这台服务器参与过的发布，按时间倒序 | Releases this server took part in, newest first |
| `server.releases.col.app` | 应用 | App |
| `server.releases.col.version` | 版本 | Version |
| `server.releases.col.thisServer` | 本机状态 | This server |
| `server.releases.col.progress` | 发布进度 | Release progress |
| `server.releases.col.time` | 时间 | Time |
| `server.releases.emptyTitle` | 这台服务器还没有发布记录 | No releases on this server yet |
| `server.releases.emptyText` | 在「应用」里发起发布并选中这台服务器后，记录会出现在这里。 | Once you start a release that includes this server, it shows up here. |
| `server.releases.emptyScopeTitle` | 当前授权范围内暂无发布记录 | No releases in your scope yet |
| `server.releases.emptyScopeText` | 这台服务器参与的发布不在当前账号的可见范围内。 | Releases involving this server are outside this account's scope. |
| `server.releases.loadFailed` | 加载发布记录失败 | Failed to load releases |
| `server.releases.noPermissionTitle` | 需要发布查看权限 | Release read permission required |
| `server.releases.noPermissionText` | 当前账号缺少 deploy.read 权限，看不到发布记录。请联系管理员分配权限。 | This account lacks the deploy.read permission, so releases are hidden. Ask an admin for access. |
| `server.releases.failedStep` | 失败步骤：{step} | Failed step: {step} |

### F. `servers.ts` — 备份执行历史（26）

> 位置：区块标题 `title`、说明 `hint`、`aria-label` 用 `ariaLabel`；列头 `col.trigger` / `col.startedAt` / `col.finishedAt` / `col.duration` / `col.result` / `col.file` / `col.size` / `col.reason`；触发徽标 `trigger.manual` / `trigger.scheduled`；结果徽标 `result.success` / `result.failed` / `result.running`（+ `runningFor`）；文件已清理徽标 `fileCleaned`、可见说明 `fileCleanedHint`、禁用下载 `aria-label` 用 `downloadDisabled`；下载按钮 `download`；失败原因展开 `reasonExpand`；空态 `emptyTitle` / `emptyText`；错误块 `loadFailed`；筛选 chip `onlyDownloadable`。

| 键 | 中文 | English |
|---|---|---|
| `server.database.history.title` | 执行历史 | Run history |
| `server.database.history.hint` | 历史记录永久保留；磁盘文件按「保留份数」清理，清理后记录仍在但无法下载。 | History is kept forever; files on disk follow the retention count, so cleaned-up runs stay visible but can't be downloaded. |
| `server.database.history.col.trigger` | 触发方式 | Trigger |
| `server.database.history.col.startedAt` | 开始时间 | Started |
| `server.database.history.col.finishedAt` | 结束时间 | Finished |
| `server.database.history.col.duration` | 耗时 | Duration |
| `server.database.history.col.result` | 结果 | Result |
| `server.database.history.col.file` | 文件名 | File |
| `server.database.history.col.size` | 大小 | Size |
| `server.database.history.col.reason` | 失败原因 | Failure reason |
| `server.database.history.trigger.manual` | 手动 | Manual |
| `server.database.history.trigger.scheduled` | 定时 | Scheduled |
| `server.database.history.result.success` | 成功 | Succeeded |
| `server.database.history.result.failed` | 失败 | Failed |
| `server.database.history.result.running` | 运行中 | Running |
| `server.database.history.runningFor` | 已运行 {duration} | Running for {duration} |
| `server.database.history.fileCleaned` | 文件已清理 | File cleaned up |
| `server.database.history.fileCleanedHint` | 该备份文件已被保留策略清理，历史记录保留但无法下载。 | The backup file was removed by the retention policy; the history entry is kept but can't be downloaded. |
| `server.database.history.download` | 下载 | Download |
| `server.database.history.downloadDisabled` | 不可下载：文件已清理 | Unavailable: file cleaned up |
| `server.database.history.reasonExpand` | 展开全部 | Show all |
| `server.database.history.emptyTitle` | 还没有执行记录 | No runs yet |
| `server.database.history.emptyText` | 启用自动备份或点「开始备份并下载」后，这里会出现记录。 | Runs appear here after you enable scheduled backups or use "Back up and download now". |
| `server.database.history.loadFailed` | 加载执行历史失败 | Failed to load run history |
| `server.database.history.onlyDownloadable` | 仅看可下载 | Downloadable only |
| `server.database.history.ariaLabel` | {config} 的执行历史 | Run history for {config} |

### G. `servers.ts` + `checks.ts` — 安全 tab 检测指标（25）

> 位置：入口按钮 `server.checks.add`、按钮旁说明 `addHint`、无权限说明 `needWrite`、保存成功提示 `added`；锁定服务器只读区 `server.checks.form.lockedTitle` / `lockedHint`；预设区标题 `checks.preset.label`、说明 `hint`、四个预设 `nginx` / `mysql` / `redis` / `custom`、取消预设 `clear`；默认名称 `name.*`；目标下方提示 `hint.*`；端口探测按钮 `usePortProbe`、通道提示 `portProbeHint`；覆盖提示 `overwritten`；SSH 警告条 `sshWarning`；最小进程数 hint `minCountHint`。

| 键 | 文件 | 中文 | English |
|---|---|---|---|
| `server.checks.add` | servers | 添加检测指标 | Add check |
| `server.checks.addHint` | servers | 新建的检测指标只会绑定到这台服务器 | New checks are bound to this server only |
| `server.checks.needWrite` | servers | 需要 check.write 权限才能添加检测指标 | The check.write permission is required to add checks |
| `server.checks.added` | servers | 已添加检测指标「{name}」 | Check "{name}" added |
| `server.checks.form.lockedTitle` | servers | 仅绑定到：{name}（{host}） | Bound to: {name} ({host}) only |
| `server.checks.form.lockedHint` | servers | 从服务器详情进入时只能绑定当前服务器；需要绑定多台请到「检测」页新建。 | Checks created here bind to this server only; use the Checks page to bind several servers. |
| `checks.preset.label` | checks | 预设 | Preset |
| `checks.preset.hint` | checks | 选择预设会自动填好类型与目标，之后仍可修改 | A preset fills in kind and target; you can still edit them |
| `checks.preset.nginx` | checks | nginx | nginx |
| `checks.preset.mysql` | checks | mysql | mysql |
| `checks.preset.redis` | checks | redis | redis |
| `checks.preset.custom` | checks | 自定义应用 | Custom app |
| `checks.preset.name.nginx` | checks | nginx 进程 | nginx process |
| `checks.preset.name.mysql` | checks | mysql 进程 | mysql process |
| `checks.preset.name.redis` | checks | redis 进程 | redis process |
| `checks.preset.hint.nginx` | checks | 进程名 nginx；常用端口 80 / 443 | Process name nginx; common ports 80 / 443 |
| `checks.preset.hint.mysql` | checks | 进程名 mysqld（MariaDB 可填 mariadbd）；常用端口 3306 | Process name mysqld (mariadbd for MariaDB); common port 3306 |
| `checks.preset.hint.redis` | checks | 进程名 redis-server；常用端口 6379 | Process name redis-server; common port 6379 |
| `checks.preset.hint.custom` | checks | 填写进程名，例如 java | Enter a process name, e.g. java |
| `checks.preset.usePortProbe` | checks | 改用端口探测（{target}） | Use a port probe ({target}) |
| `checks.preset.portProbeHint` | checks | 端口探测默认由控制端直连；目标机未开放入向端口时请把探测通道改为 agent 代检。 | Port probes run from the control plane by default; switch the probe channel to agent if the target machine doesn't expose inbound ports. |
| `checks.preset.overwritten` | checks | 已按预设覆盖检测目标 | Target replaced by the preset |
| `checks.preset.sshWarning` | checks | 进程检测在目标机执行；当前服务器为 SSH 接入，可能无法执行，请确认接入方式。 | Process checks run on the target machine; this server is connected over SSH, so the check may fail — confirm the connection mode. |
| `checks.preset.minCountHint` | checks | 最少进程数，默认 1 | Minimum process count, default 1 |
| `checks.preset.clear` | checks | 不使用预设 | No preset |

### H. `common.ts`（2）

> 位置：通用「展开 / 收起」（目标服务器展开行、失败原因展开、预设说明等），避免各页面重复造键。

| 键 | 中文 | English |
|---|---|---|
| `common.expand` | 展开 | Expand |
| `common.collapse` | 收起 | Collapse |

### I. 需改值的既有键（键名不变）

| 键 | 现值（zh） | 改为（zh） | 改为（en） |
|---|---|---|---|
| `releases.progress` | 进度（成功/失败/进行中） | 进度（成功/失败/进行中/已取消） | Progress (ok/failed/active/canceled) |
| `apps.col.servers` | 服务器 | 服务器数 | Servers |
| `server.checks.hint` | 只读展示应用到这台服务器的检测项与最近状态；执行检测请到「检测」页。 | 展示应用到这台服务器的检测项与最近状态；可在此添加只绑定本机的检测指标，执行检测请到「检测」页。 | Shows the checks applied to this server and their latest state; you can add checks bound to this server here. Run checks from the Checks page. |
| `server.checks.emptyHint` | 到「检测」页创建检测项并应用到这台服务器，结果会显示在这里。 | 点「添加检测指标」新建只绑定这台服务器的检测项，或到「检测」页创建后应用到这台服务器。 | Use "Add check" to create one bound to this server, or create it on the Checks page and apply it here. |
| `server.checks.readOnly` | 只读 | 只读（无 check.write） | Read-only (no check.write) |

复用既有键、不新增：`common.retry` / `common.na` / `common.loading` / `common.details` / `common.refresh` / `releases.status.*`（已含 canceled）/ `apps.noRelease` / `release.canaryBadge` / `server.checks.noResult` / `checks.form.*`；通用「展开 / 收起」统一用新增的 `common.expand` / `common.collapse`（不按页面重复造键）。

## 响应式与无障碍

**断点**：沿用仓库既有的 `≤760px`（卡片化）、`≤639.98px`、`≤480px` 三档，不新造断点。

**窄屏表格降级（当前缺失，必须新增）**：`.ls-deploy__table` 现在是 `min-width: 44rem` + 横向滚动，验收要求「不出现横向裁切」。规则（照抄 `.ls-adminpage__table` / `.ls-checkspage__table` 范式）：

1. `≤760px`：`.ls-deploy__scroll` 去掉边框与阴影、`overflow: visible`；`table / tbody / tr / td` 改 `display: block; width: 100%`；`thead` 隐藏。
2. 每个 `td` 必须带 `:data-label="t(列头键)"`，用 `td::before { content: attr(data-label); flex: 0 0 5.5rem; }` 出行内标签；`data-label` 为空的单元格（操作列）不加标签。
3. 每行变卡片：`border: 1px solid var(--ls-border)` + `border-radius: var(--ls-radius-md)` + `background: var(--ls-surface)` + `margin-bottom: var(--ls-space-2)`。
4. 目标服务器展开行在卡片形态下作为该卡片的子块（不跨卡片），标题行不 sticky。
5. 备份历史表列多，卡片形态下每项一行；失败原因与文件已清理说明允许换行，`overflow-wrap: anywhere`。
6. 进度组件在卡片形态下保持一行四数字 + 合计，分段条可省略（数字已完整表达）。

**无障碍**：

- 颜色不是唯一信息通道：四态始终有文字标签与数字；分段条 `aria-hidden="true"`；状态点 `aria-hidden="true"` 且同行有状态文字。
- 展开类控件一律 `<button aria-expanded aria-controls>`；表格内展开行用 `aria-controls` 指向展开行 `id`。
- 预设 chip 用 `aria-pressed`；tab 沿用现有 `role="tablist" / role="tab" / role="tabpanel"` 与 roving tabindex。
- 命中区不小于 `--ls-hit-size`（2rem）；icon-only 重试按钮必须有带上下文的 `aria-label`（用 `*Named` 键）。
- 状态变化播报走 `aria-live="polite"`，最多两条，不刷屏（沿用 `useLiveAnnouncer`）；分页追加后焦点留在「加载更多」。
- 禁用下载按钮用 `disabled` + `aria-disabled="true"`，并把可见说明用 `aria-describedby` 关联（不只靠 `title`）。
- 动效遵循 `prefers-reduced-motion`。
- 深浅色：全部用语义 token（`--ls-success` / `--ls-warning` / `--ls-danger` / `--ls-text-subtle` / `--ls-border-strong` / `--ls-surface-muted`），不写死色值，深色模式自动成立；界面密度与字号缩放同理（只用 token，不写 px）。

## 设计规范引用

**颜色语义**（`web-next/src/styles/main.css`）：成功 `--ls-success`（`#15803d`）/ 失败 `--ls-danger`（`#b91c1c`）/ 进行中 `--ls-warning`（`#b45309`）/ 已取消 `--ls-border-strong`（`#cbd5e1`，中性，与 `releaseStatusTone` 的 `muted` 一致）/ 轨道 `--ls-surface-muted` / 说明文字 `--ls-text-subtle` / 正文 `--ls-text` / 卡片底 `--ls-surface` / 分隔 `--ls-border`。**不新增语义色**，不引入品牌资产。

**字号**：数字与合计 `--ls-text-sm`（0.8125rem）；口径与说明小字 `--ls-text-2xs`（0.6875rem）；图例 `--ls-text-xs`；区块标题 `--ls-text-md`/`lg`。数字一律 `font-variant-numeric: tabular-nums`。

**间距**：单元格内元素 `--ls-space-1` / `--ls-space-2`；区块内 `--ls-space-3`；卡片与区块间 `--ls-space-4` / `--ls-space-6`；展开列表项 `--ls-space-2`。

**圆角与阴影**：卡片 `--ls-radius-md`；分段条与徽标 `--ls-radius-full`；表格容器 `--ls-radius-lg` + `--ls-shadow-sm`。

**复用既有类**：`.ls-badge`（`--success/--warning/--danger/--muted`）、`.ls-chip`（`--muted/--ok/--warn/--danger/--button/--active`）、`.ls-srv-status`（`--success/--danger/--muted` + `__dot`）、`.ls-tone--success/warning/danger/muted`、`.ls-empty`、`.ls-notice`（`--error`）、`.ls-inline-error`、`.ls-banner--warning`、`.ls-skeleton`、`.ls-spinner`、`.ls-btn`（`--small/--primary/--danger`）、`.ls-card`、`.ls-tabs`、`.ls-timeline`、`.ls-kv`、`.ls-visually-hidden`、`.ls-deploy__*`、`.ls-adminpage__pager`。

**新增类（建议命名，与仓库 `ls-` + BEM 风格一致）**：

| 类 | 用途 |
|---|---|
| `.ls-relprogress` / `--compact` / `--detail` | 进度组件容器 |
| `.ls-relprogress__bar` / `__seg`（`--success/--failed/--active/--canceled`） | 分段条与段 |
| `.ls-relprogress__legend` / `__legend-item` / `__num` / `__total` / `__placeholder` | 图例、数字、合计、占位 |
| `.ls-reltargets` / `__count` / `__list` / `__item` / `__name` / `__status` / `__id` / `__more` | 目标服务器 |
| `.ls-deploy__row--targets` / `.ls-reltargets--expanded` | 行内展开行与展开容器 |
| `.ls-deploy__pager` / `__info` / `__more` / `__error` | 游标分页（布局可继承 `.ls-adminpage__pager`） |
| `.ls-dbhistory` / `__head` / `__table` / `__row` / `__trigger` / `__result` / `__file` / `__size` / `__reason` / `__cleaned` | 备份执行历史 |
| `.ls-checkpresets` / `__item` / `--active` | 预设选择器 |
| `.ls-check-form__locked` | 锁定服务器只读区 |

**建议组件文件**（前端可调整，命名与目录遵循现有约定）：`components/deploy/ReleaseProgress.vue`、`components/deploy/ReleaseTargets.vue`、`components/deploy/CursorPager.vue`、`components/server-detail/ServerReleasesTab.vue`、`components/server-detail/ServerDatabaseBackupHistory.vue`；`CheckFormDialog.vue` 增加「锁定服务器 + 预设」模式（新增 props，不改既有调用方行为）。

## 待后端确认

1. **进度字段**：`runs_summary`（四态 + `total`）在发布列表 / 发布详情 / 服务器发布 tab 三处是否同名字段、恒出现？前端不再用 `release.runs` 本地折算。
2. **目标服务器字段**：`target_count` + `targets[]`（`server_id` / `server_name` / `status` / `failed_step`）；列表是否只给前 3 条摘要、展开时是否需要二次请求（`GET /releases/{id}`）？
3. **排序**：建议后端按「失败 → 进行中/排队 → 成功 → 已取消」返回，并保证折叠前 3 等于全量前 3；前端不重排。
4. **分页**：`has_more` / `next_cursor` 是否稳定；默认页大小 20、上限 50；是否返回总数（游标分页通常没有）；是否支持反向游标（决定能否做「上一页」）。
5. **服务器维度**：`GET /releases` 的 `server_id` 过滤 + 该台 run 状态与失败步骤字段；范围外是否给 `empty_reason`。
6. **应用表示**：`last_release` 与 `server_count` 是否恒出现（区分 `null` 与字段缺失）；`server_count` 是否带口径标记（如 `server_count_basis` + 命中标签列表），避免前端自行判断「未绑定标签」。
7. **备份历史接口**：权限建议 `server.read`（与现有备份读接口一致）；字段 `trigger` / `started_at` / `finished_at` / `result` / `file_name` / `size_bytes` / `error` / 文件是否已清理；游标分页与按 `config_id` 过滤。
8. **检测项**：写权限点确认为 `check.write`（见上文偏差）；预设由后端枚举还是前端常量；单服务器绑定是否直接走 `POST /checks` 的 `server_ids`（现状支持）。
9. **process 检测在 SSH 接入服务器上的行为**（现有 `checks.probeAgentNote` 只覆盖 tcp/http/ping 的 agent 代检），决定 `checks.preset.sshWarning` 的措辞。
10. **进度四态是否单列「排队」**（当前 `pending` 计入进行中）。

## 待决策项

1. **分页模式**：默认追加式「加载更多」（与审计页一致）。是否还需要替换式「上一页 / 下一页」？后者需要后端反向游标。
2. **发布列表是否显示总条数**：游标分页一般拿不到总数，现状只显示「已加载 N 条」。是否需要后端补总数？
3. **安全 tab 是否要编辑 / 删除检测项**：父单 R8 提到新增/编辑/删除，本单按 issue 范围只做「添加」。若要编辑/删除，复用同一弹窗，成本低，请产品确认是否纳入。
4. **备份「现存文件列表」与「执行历史」的关系**：建议保留现有文件列表不动（不破坏既有流程），历史区块加「仅看可下载」筛选；是否合并成一处请产品定。
5. **行内重试粒度**：行内「重试」复用页面级刷新（整页重拉），不新增按行请求。是否可接受？
6. **目标服务器展开**：同屏只展开一行（自动收起旧行）是否可接受？若需多行对比可放开。
7. **列名**：`apps.col.servers` 由「服务器」改为「服务器数」，是否照改？
8. **权限点纠正（需在 T7 落地前处理）**：父单写的 `checks.write` 在代码中不存在，实际为 `check.write`；备份相关权限是 `server.read` / `server.write` 而非 `backup.*`。本设计稿按代码事实写，请产品/后端同步修正 T7 描述。

以上均不阻塞前端开工：每一项都已在稿中给出默认取值，前端按默认值实现即可。

## 验收标准自检

| 验收标准 | 覆盖位置 |
|---|---|
| 7 个视图都有三态稿与文案键清单 | 「三态矩阵」+「文案键清单」A–I |
| 5 台（3 成功 1 失败 1 取消）→ 3 / 1 / 0 / 1（合计 5）；无数据给占位不显示 0 | C1 紧凑形态 + 五态表；V1 表 |
| 目标 3 台 → 「3 台」+ 3 个名称；8 台 → 折叠可展开 | C2 折叠/展开规则；V2 表 |
| 窄屏表格降级为卡片式，不横向裁切 | 「响应式与无障碍」第 1–6 条 |
| 文案全部给中英键名 | 「文案键清单」114 新增 + 5 改值 |
| 边界：只出稿、不写业务代码、不臆造品牌资产、不改后端契约与优先级 | 全稿只用既有 token 与既有类；后端字段全部标注「待后端确认」 |

设计稿已交付，状态置 `in_review` 待验收。
