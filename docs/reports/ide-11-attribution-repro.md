# IDE-11 归因复现附录（可复现命令 / 手顺）

> 本文件为「测试」角色产出的复现工具，非产品代码；复现用 Go 用例验证后即删除，不并入产品分支。
> 被测版本：`d27fb39`（2026-12-08，main 分支当前 HEAD）。所有结论基于该版本静态核查 + 既有守护测试 + 临时复现用例。
> 附录中的账号/口令均为内存态 httptest 的伪造占位值（用常量 `reproPwd` 表示），不涉及任何真实凭据、token 或用户数据；样本均为脱敏/虚构。

## 一、环境

- Go 1.27.2 / darwin-arm64；仓库根执行。
- 复现方式：复用 `internal/api` 包内 `newTestEnv`（httptest 起真实 handler + 真实 SQLite 迁移 + 真实 authz），因此 `GET /api/v1/releases` / `GET /api/v1/releases/{id}` 走的是与线上完全相同的处理链与 SQL，非 mock。
- 前端「不自动刷新」采用静态核查（源码无定时器/订阅）+ 接口层证据，未在真浏览器截图（见报告「风险与盲区」）。

## 二、可复现命令

```bash
# 1) 既有守护测试（S1 的 F2 修复、S2 的 app_name/孤儿发布）
go test ./internal/store/ -run 'TestReleaseCarriesAppName' -count=1 -v
go test ./internal/api/   -run 'TestListReleasesScopeFilterAppliesBeforeLimit|TestReleasesExposeAppName' -count=1 -v
# 期望：全 PASS

# 2) 静态核查（发布列表/详情/应用详情是否有轮询或订阅）
grep -nE 'setInterval|setTimeout|requestAnimationFrame|EventSource|WebSocket|visibilitychange|after_seq' \
  web-next/src/pages/releases/ReleasesPage.vue \
  web-next/src/pages/releases/ReleaseDetailPage.vue \
  web-next/src/composables/useReleases.ts \
  web-next/src/pages/apps/AppDetailPage.vue
# 期望：四个文件均无命中；全仓唯一 WebSocket 在 ServerTerminalPanel.vue（交互式终端，与发布状态无关）

# 3) 归因复现用例（把下方第三节代码另存为 internal/api/zz_ide11_repro_test.go 后运行，跑完删除）
go test ./internal/api/ -run 'TestIDE11AttributionReproduce' -count=1 -v
# 期望：--- PASS，并打印 [AC1]/[AC1-detail]/[S1-残留]/[AC2]/[AC2-list]/[AC3] 证据行
rm internal/api/zz_ide11_repro_test.go
```

## 三、归因复现用例源码（`internal/api/zz_ide11_repro_test.go`）

```go
package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

func seedIDE11Release(t *testing.T, st *store.Store, releaseID, appID string, serverIDs []string, status string, createdAt int64) {
	t.Helper()
	rel := &store.Release{
		ID: releaseID, AppID: appID, TemplateID: "tpl-" + releaseID, Version: "1.0.0",
		TemplateSnapshot: "{}", Status: status, CreatedAt: createdAt, Concurrency: 4,
	}
	runs := make([]store.ReleaseRun, 0, len(serverIDs))
	for i, sid := range serverIDs {
		runs = append(runs, store.ReleaseRun{
			ID: fmt.Sprintf("%s-run-%d", releaseID, i), ReleaseID: releaseID,
			ServerID: sid, Status: status,
		})
	}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", releaseID, err)
	}
}

// reproPwd：仅用于内存态 httptest 账号的伪造占位口令，非任何真实凭据。
const reproPwd = "local-test-placeholder"

func TestIDE11AttributionReproduce(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	admin := env.login()
	now := store.NowMS()

	app := &store.App{ID: "app-ide11", Name: "归因演示应用", Slug: "ide11", CreatedAt: now}
	if err := env.st.CreateApp(ctx, app); err != nil { t.Fatalf("创建应用失败: %v", err) }
	srvA := env.createServerVia(admin, map[string]any{"name": "ide11-A", "host": "10.44.0.1", "mode": "agent"})
	srvB := env.createServerVia(admin, map[string]any{"name": "ide11-B", "host": "10.44.0.2", "mode": "agent"})

	// AC1：混合目标 A(范围内) + B(范围外) 的一条 running 发布
	seedIDE11Release(t, env.st, "rel-mix", app.ID, []string{srvA.ID, srvB.ID}, store.ReleaseStatusRunning, now-3000)

	groupA := env.createGroupVia(admin, "IDE11-仅A")
	env.setGroupMembers(admin, groupA, []string{srvA.ID})
	roleA := env.createRoleVia(admin, "IDE11-范围A只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupA}, "server_ids": []string{}})
	env.createUserVia(admin, "ide11-a", reproPwd, roleA)
	scopedA := env.loginAs(t, "ide11-a", reproPwd)

	status, raw := env.request(http.MethodGet, "/api/v1/releases", scopedA, nil)
	var listA []store.Release
	decodeData(t, raw, &listA)
	hit := ""
	for _, r := range listA {
		if r.ID == "rel-mix" { hit = fmt.Sprintf("app_name=%q app_slug=%q status=%q", r.AppName, r.AppSlug, r.Status) }
	}
	t.Logf("[AC1] 受限账号(范围=A) GET /releases status=%d count=%d rel-mix命中=%v %s", status, len(listA), hit != "", hit)
	t.Logf("[AC1] 原始响应=%s", string(raw))

	statusD, rawD := env.request(http.MethodGet, "/api/v1/releases/rel-mix", scopedA, nil)
	t.Logf("[AC1-detail] GET /releases/rel-mix status=%d body=%s", statusD, string(rawD))

	// S1 残留：空授权范围账号（分组无任何成员）
	groupEmpty := env.createGroupVia(admin, "IDE11-空组")
	roleEmpty := env.createRoleVia(admin, "IDE11-空范围只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupEmpty}, "server_ids": []string{}})
	env.createUserVia(admin, "ide11-empty", reproPwd, roleEmpty)
	scopedEmpty := env.loginAs(t, "ide11-empty", reproPwd)
	statusE, rawE := env.request(http.MethodGet, "/api/v1/releases", scopedEmpty, nil)
	t.Logf("[S1-残留] 空范围账号 GET /releases status=%d body=%s", statusE, string(rawE))

	// AC2：孤儿发布（应用被直删）
	app2 := &store.App{ID: "app-ide11-orphan", Name: "将被删除", Slug: "gone", CreatedAt: now}
	if err := env.st.CreateApp(ctx, app2); err != nil { t.Fatalf("创建应用2失败: %v", err) }
	seedIDE11Release(t, env.st, "rel-orphan", app2.ID, []string{srvA.ID}, store.ReleaseStatusSuccess, now-2000)
	if _, err := env.st.DB().ExecContext(ctx, `DELETE FROM apps WHERE id = ?`, app2.ID); err != nil { t.Fatalf("直删应用失败: %v", err) }
	statusO, rawO := env.request(http.MethodGet, "/api/v1/releases/rel-orphan", admin, nil)
	t.Logf("[AC2] 孤儿发布详情 GET /releases/rel-orphan status=%d body=%s", statusO, string(rawO))
	statusOL, rawOL := env.request(http.MethodGet, "/api/v1/releases", admin, nil)
	t.Logf("[AC2-list] 管理员列表 status=%d 含孤儿=%v", statusOL, contains(string(rawOL), "rel-orphan"))

	// AC3：running 发布连续两次读取（之间不触发任何执行器动作）
	s1, r1 := env.request(http.MethodGet, "/api/v1/releases/rel-mix", admin, nil)
	s2, r2 := env.request(http.MethodGet, "/api/v1/releases/rel-mix", admin, nil)
	t.Logf("[AC3] 连续两次 GET（无刷新动作）status=%d/%d 响应完全一致=%v", s1, s2, string(r1) == string(r2))
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ { if s[i:i+len(sub)] == sub { return true } }
	return false
}
```

## 四、手工手顺（真机 / 联调环境复现，供后续回归复用）

1. 用 admin 建两个应用、两台服务器 A/B（各自授权范围可控），建两个账号：
   - `admin`：全局范围；
   - `limited`：分组仅含 A 的受限范围（仅 `deploy.read` + `deploy.create`）。
2. **AC1**：用受限账号发起一次发布，目标同时勾 A 与 B → 打开 `/releases` 列表 → 期望该发布出现在首屏且应用名/版本正确；`GET /api/v1/releases/{id}` 返回 200。
3. **S1 残留**：再造一个「分组无任何成员」的受限账号 → 打开列表 → 观察是否只有一片空白、有无「当前授权范围内暂无发布记录」之类解释文案；`GET /api/v1/releases` 返回体是否只有 `{"data":[]}`。
4. **AC2**：造一条发布后，用运维直删其应用（绕过 `DELETE /apps` 的 409）→ 列表与详情应仍可读、不 500；记录 `app_name` 与前端应用名列显示。
5. **AC3**：发起一条 running 发布 → 停留列表页/详情页不点刷新 → 观察 3 秒内状态与日志是否自变；打开 DevTools Network 观察有无轮询请求；手动点刷新后是否立即看到最新状态/日志。

## 五、实测证据（`go test -v` 输出摘录，脱敏样本）

```
[AC1] 受限账号(范围=A) GET /releases status=200 count=1 rel-mix命中=true app_name="归因演示应用" app_slug="ide11" status="running"
[AC1] 原始响应={"data":[{... "app_name":"归因演示应用","app_slug":"ide11","status":"running" ...}]}
[AC1-detail] GET /releases/rel-mix status=200 body={"data":{"release":{...app_name...},"runs":[{...A,status:"running"},{...B,status:"running"}]}}
[S1-残留] 空范围账号 GET /releases status=200 body={"data":[]}
[AC2] 孤儿发布详情 GET /releases/rel-orphan status=200 body={"data":{"release":{...,"app_name":"","app_slug":"",...},"runs":[...]}}
[AC2-list] 管理员列表 status=200 含孤儿=true
[AC3] 连续两次 GET（无刷新动作）status=200/200 响应完全一致=true
--- PASS: TestIDE11AttributionReproduce
TestReleaseCarriesAppName --- PASS ; TestListReleasesScopeFilterAppliesBeforeLimit --- PASS ; TestReleasesExposeAppName --- PASS
```

## 六、代码锚点（当前版本实测）

| 主题 | 位置 | 现状 |
|---|---|---|
| 列表范围过滤（F2 修复） | `internal/api/handlers_deploy.go:998-1010`、`internal/store/deploy.go:614-650`（`EXISTS` 子查询在 `WHERE` 中、`LIMIT` 之前） | 已修复，SQL 内先筛范围再截断；`allowedServerIDList` 空集直接回空页 |
| 空范围分支 | `internal/api/handlers_deploy.go:1003-1007` | `writePagedList(..., []store.Release{}, ...)` → `{"data":[]}`，无 empty 原因语义 |
| 应用名 / 孤儿发布 | `internal/store/deploy.go:584-592`（`releaseColumns` + `LEFT JOIN`）、`deploy.go:759-761`（NULL→空串）、`handlers_deploy.go:1182-1184`（创建响应带 app_name） | 已修复，孤儿 `app_name=""`、`app_slug=""`，字段始终存在 |
| 前端应用名兜底 | `web-next/src/lib/deploy-domain.ts:280-282`（`releaseAppLabel`）、`pages/releases/ReleaseDetailPage.vue:62-74` | 空名回退 `app_id`，不空白、不报错 |
| 前端无轮询 | `web-next/src/pages/releases/ReleasesPage.vue`、`ReleaseDetailPage.vue:118-135`（`api.releaseLogs(id, sid, 0)` 只拉一次）、`composables/useReleases.ts` | 无 setInterval/visibilitychange/订阅，进页面读一次 + 手动刷新 |
| 后端状态推进（正常） | `internal/api/deploy_orchestrator.go:266`（→running）、`448`（run→running）、`580-592`（`SummarizeReleaseStatus`→终态）、`456-458`（`AppendReleaseLog` 增量写日志） | 执行器确实把状态与日志推进到终态；DB 数据正确 |

## 七、修复提交溯源

- `1e717de`（2026-10-27）：「收口范围越权与『假空』列表」→ S1（F2）在此修复。
- `7da00e3`（2026-11-19）：「发布列表与详情直接返回应用名」→ S2 在此修复，LEFT JOIN 孤儿兜底同期落地。
- 两者均早于本 issue（2026-12-08）创建时间，故 issue 中的「首要嫌疑点」为**过时前提**。
