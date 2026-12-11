package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// 本文件守护 IDE-29：GET /releases 的分页。
//
// 缺陷形态（修前）：`parsePage` 的 limit 走 SQL LIMIT 取库，handler 再按 offset 在
// 内存里切片。start = offset 一旦超过本次取回的条数，**第 2 页起必然空页**，而
// `page.next_cursor` / `has_more` 照旧宣称还有数据——前端「加载更多」永远拿不到东西。
//
// 修复后的契约：
//   - OFFSET/LIMIT 下推到 SQL，且排在范围 EXISTS 之后（先范围、后分页）；
//   - 多取 1 条判断 has_more，不额外 COUNT；
//   - 默认页大小 20、上限 50；`limit` 参数保留，不传分页参数时形状仍是 `{data:[...]}`；
//   - 非法 cursor → 400；offset 超出总数 → 空页 + has_more=false（不归因到范围）。

// seedPagedRelease 落库一条发布（单台目标服务器），created_at/状态显式指定。
func seedPagedRelease(t *testing.T, st *store.Store, releaseID, appID, serverID, status string, createdAt int64) {
	t.Helper()
	rel := &store.Release{
		ID:               releaseID,
		AppID:            appID,
		TemplateID:       "tpl-" + releaseID,
		Version:          "1.0.0",
		TemplateSnapshot: "{}",
		Status:           status,
		CreatedAt:        createdAt,
		Concurrency:      4,
	}
	runs := []store.ReleaseRun{{
		ID:        releaseID + "-run",
		ReleaseID: releaseID,
		ServerID:  serverID,
		Status:    status,
	}}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", releaseID, err)
	}
}

// seedPagedReleases 落库 n 条发布，返回按期望顺序（最新在前）排列的 ID。
func seedPagedReleases(t *testing.T, st *store.Store, idPrefix, appID, serverID, status string, n int, newest int64) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s-%03d", idPrefix, i)
		ids = append(ids, id)
		seedPagedRelease(t, st, id, appID, serverID, status, newest-int64(i)*1000)
	}
	return ids
}

// TestListReleasesPaginationCoversAllPages 是 IDE-29 的主守护用例：
// 120 条发布按 limit=20 逐页读到末尾，6 页全覆盖、无空页、无重复、无遗漏，
// 最后一页 20 条且 has_more=false；刚创建的发布在第一页第一行。
func TestListReleasesPaginationCoversAllPages(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "rel-page-srv", "host": "10.41.0.1", "mode": "agent"})

	const total = 120
	const pageSize = 20
	want := seedPagedReleases(t, env.st, "rel-page", "app-rel-page", srv.ID, store.ReleaseStatusPending, total, store.NowMS())

	cursor := ""
	got := make([]string, 0, total)
	pages := 0
	for {
		path := fmt.Sprintf("/api/v1/releases?limit=%d", pageSize)
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		body := fetchReleases(t, env, admin, path)
		if body.Page == nil {
			t.Fatalf("带 limit 的请求必须返回 page 元信息，实际: %+v", body)
		}
		pages++
		if len(body.Data) == 0 {
			t.Fatalf("第 %d 页是空页（第 2 页起恒空的回归）", pages)
		}
		if len(body.Data) > pageSize {
			t.Fatalf("第 %d 页超过页大小 %d，实际 %d 条", pages, pageSize, len(body.Data))
		}
		for _, rel := range body.Data {
			got = append(got, rel.ID)
		}
		if !body.Page.HasMore {
			break
		}
		if body.Page.NextCursor == "" {
			t.Fatalf("has_more=true 时必须给 next_cursor，第 %d 页: %+v", pages, body.Page)
		}
		cursor = body.Page.NextCursor
		if pages > total {
			t.Fatalf("分页没有终止（疑似 cursor 未前进）")
		}
	}

	if pages != total/pageSize {
		t.Fatalf("期望 %d 页，实际 %d 页", total/pageSize, pages)
	}
	if len(got) != total {
		t.Fatalf("逐页合计期望 %d 条，实际 %d 条", total, len(got))
	}
	seen := make(map[string]bool, total)
	for i, id := range got {
		if seen[id] {
			t.Fatalf("发布 %s 在分页结果里重复出现（第 %d 条）", id, i)
		}
		seen[id] = true
		if id != want[i] {
			t.Fatalf("第 %d 条期望 %s，实际 %s", i, want[i], id)
		}
	}
	if got[0] != want[0] {
		t.Fatalf("最新一条必须落在第一页第一行，期望 %s，实际 %s", want[0], got[0])
	}
}

// TestListReleasesPaginationShapesAndBounds 覆盖分页的形状兼容与边界：不传分页参数
// 零回归、只传 cursor 用默认页大小、limit 上限 50、非法参数 400、翻过界是空页。
func TestListReleasesPaginationShapesAndBounds(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "rel-page-shape", "host": "10.41.0.2", "mode": "agent"})
	seedPagedReleases(t, env.st, "rel-shape", "app-rel-shape", srv.ID, store.ReleaseStatusPending, 120, store.NowMS())

	// 1) 不传任何分页参数：响应形状与改动前完全一致（顶层只有 data，没有 page）。
	status, raw := env.request(http.MethodGet, "/api/v1/releases", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("不分页查询失败: status=%d body=%s", status, raw)
	}
	var plain map[string]json.RawMessage
	if err := json.Unmarshal(raw, &plain); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, raw)
	}
	if _, ok := plain["page"]; ok {
		t.Fatalf("未传分页参数时不应出现 page 字段，实际: %s", raw)
	}
	var plainList []store.Release
	if err := json.Unmarshal(plain["data"], &plainList); err != nil {
		t.Fatalf("未传分页参数时 data 必须还是数组: %v body=%s", err, raw)
	}
	if len(plainList) != releaseListDefault {
		t.Fatalf("不分页时应沿用旧上限 %d，实际 %d 条", releaseListDefault, len(plainList))
	}

	// 2) 只传 cursor（客户端翻页时不必重复传 limit）：页大小回落到默认 20。
	body := fetchReleases(t, env, admin, "/api/v1/releases?cursor="+encodeCursor(0))
	if body.Page == nil || !body.Page.HasMore {
		t.Fatalf("只传 cursor 也应分页且还有下一页，实际: %+v", body.Page)
	}
	if len(body.Data) != releasePageDefault {
		t.Fatalf("默认页大小期望 %d，实际 %d", releasePageDefault, len(body.Data))
	}

	// 3) limit 上限 50：超出的值按上限截断，不报错。
	capped := fetchReleases(t, env, admin, "/api/v1/releases?limit=500")
	if len(capped.Data) != releasePageMax {
		t.Fatalf("limit 上限期望 %d，实际 %d 条", releasePageMax, len(capped.Data))
	}

	// 4) 非法 cursor → 400（不是静默忽略、也不是回第一页）。
	for _, path := range []string{
		"/api/v1/releases?cursor=not-a-cursor",
		"/api/v1/releases?limit=20&cursor=not-a-cursor",
	} {
		status, raw = env.request(http.MethodGet, path, admin, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("非法 cursor 期望 400，实际 status=%d body=%s (%s)", status, raw, path)
		}
	}

	// 5) 非法 limit 仍是 400（旧行为不变）。
	for _, path := range []string{"/api/v1/releases?limit=0", "/api/v1/releases?limit=abc"} {
		status, raw = env.request(http.MethodGet, path, admin, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("非法 limit 期望 400，实际 status=%d body=%s (%s)", status, raw, path)
		}
	}

	// 6) offset 超出总数：空页 + has_more=false，且不冒充「本页还有数据」。
	beyond := fetchReleases(t, env, admin, "/api/v1/releases?limit=20&cursor="+encodeCursor(500))
	if len(beyond.Data) != 0 {
		t.Fatalf("offset 超出总数应返回空页，实际 %d 条", len(beyond.Data))
	}
	if beyond.Page == nil || beyond.Page.HasMore || beyond.Page.NextCursor != "" {
		t.Fatalf("offset 超出总数时 has_more 必须为 false，实际: %+v", beyond.Page)
	}
}

// TestListReleasesPaginationKeepsScopeAndFilters 覆盖「先范围/筛选、后分页」：
// 范围角色逐页读到的全是范围内发布，且翻过界不能被误报成「授权范围内暂无发布」；
// app_id / status 筛选跨页保持。
func TestListReleasesPaginationKeepsScopeAndFilters(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	base := store.NowMS()

	srvIn := env.createServerVia(admin, map[string]any{"name": "rel-page-in", "host": "10.41.1.1", "mode": "agent"})
	srvOut := env.createServerVia(admin, map[string]any{"name": "rel-page-out", "host": "10.41.1.2", "mode": "agent"})
	groupID := env.createGroupVia(admin, "发布分页范围组")
	env.setGroupMembers(admin, groupID, []string{srvIn.ID})
	roleKey := env.createRoleVia(admin, "发布分页范围只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "rel-page-viewer", "RelPageViewer-123", roleKey)
	scoped := env.loginAs(t, "rel-page-viewer", "RelPageViewer-123")

	// 范围内 25 条（跨两页），范围外 30 条且更新——先范围后分页才可能读到第 2 页。
	inIDs := seedPagedReleases(t, env.st, "rel-page-in", "app-rel-page-in", srvIn.ID, store.ReleaseStatusPending, 25, base)
	outIDs := seedPagedReleases(t, env.st, "rel-page-out", "app-rel-page-out", srvOut.ID, store.ReleaseStatusPending, 30, base+500)
	outSet := make(map[string]bool, len(outIDs))
	for _, id := range outIDs {
		outSet[id] = true
	}

	got := make([]string, 0, len(inIDs))
	cursor := ""
	pages := 0
	for {
		path := "/api/v1/releases?limit=20"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		body := fetchReleases(t, env, scoped, path)
		pages++
		if body.EmptyReason != "" {
			t.Fatalf("有数据时不应带 empty_reason，实际 %q（第 %d 页）", body.EmptyReason, pages)
		}
		for _, rel := range body.Data {
			if outSet[rel.ID] {
				t.Fatalf("范围外发布 %s 出现在第 %d 页", rel.ID, pages)
			}
			got = append(got, rel.ID)
		}
		if body.Page == nil || !body.Page.HasMore {
			break
		}
		cursor = body.Page.NextCursor
		if pages > len(inIDs) {
			t.Fatalf("分页没有终止")
		}
	}
	if len(got) != len(inIDs) {
		t.Fatalf("范围角色期望读到 %d 条，实际 %d 条", len(inIDs), len(got))
	}
	for i, id := range got {
		if id != inIDs[i] {
			t.Fatalf("第 %d 条期望 %s，实际 %s", i, inIDs[i], id)
		}
	}

	// 翻过界：空页、has_more=false，且**不能**把正常翻页误归因成范围为空/无匹配。
	beyond := fetchReleases(t, env, scoped, "/api/v1/releases?limit=20&cursor="+encodeCursor(len(inIDs)+5))
	if len(beyond.Data) != 0 {
		t.Fatalf("翻过界应为空页，实际 %d 条", len(beyond.Data))
	}
	if beyond.EmptyReason != "" {
		t.Fatalf("翻过界不应归因到范围，实际 empty_reason=%q", beyond.EmptyReason)
	}
	if beyond.Page == nil || beyond.Page.HasMore {
		t.Fatalf("翻过界 has_more 必须为 false，实际: %+v", beyond.Page)
	}

	// 筛选跨页保持：按 app_id 取范围内 25 条中的 20 条 + 第 2 页 5 条。
	seedPagedReleases(t, env.st, "rel-page-other-app", "app-rel-page-other", srvIn.ID, store.ReleaseStatusPending, 5, base-60_000)
	filtered := make([]string, 0, len(inIDs))
	cursor = ""
	for {
		path := "/api/v1/releases?limit=20&app_id=app-rel-page-in"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		body := fetchReleases(t, env, scoped, path)
		for _, rel := range body.Data {
			if rel.AppID != "app-rel-page-in" {
				t.Fatalf("app_id 筛选跨页失效：第 2 页混入 %s（%s）", rel.AppID, rel.ID)
			}
			filtered = append(filtered, rel.ID)
		}
		if body.Page == nil || !body.Page.HasMore {
			break
		}
		cursor = body.Page.NextCursor
	}
	if len(filtered) != len(inIDs) {
		t.Fatalf("app_id 筛选期望 %d 条，实际 %d 条", len(inIDs), len(filtered))
	}

	// status 筛选跨页保持：只有 success 的 3 条，第 2 页空但不是「筛选条件丢失」。
	seedPagedReleases(t, env.st, "rel-page-ok", "app-rel-page-in", srvIn.ID, store.ReleaseStatusSuccess, 3, base-1_000_000)
	statusPages := 0
	cursor = ""
	for {
		path := "/api/v1/releases?limit=2&status=success"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		body := fetchReleases(t, env, scoped, path)
		for _, rel := range body.Data {
			if rel.Status != store.ReleaseStatusSuccess {
				t.Fatalf("status 筛选跨页失效：混入 %s（%s）", rel.Status, rel.ID)
			}
		}
		statusPages++
		if body.Page == nil || !body.Page.HasMore {
			break
		}
		cursor = body.Page.NextCursor
	}
	if statusPages != 2 {
		t.Fatalf("status 筛选（3 条、每页 2 条）期望 2 页，实际 %d 页", statusPages)
	}
}
