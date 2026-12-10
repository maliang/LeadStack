package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// appsByID 取应用列表并按 ID 建索引（列表口径的断言都从这里取）。
func (e *testEnv) appsByID(jwt string) map[string]appPayload {
	e.t.Helper()
	status, raw := e.request(http.MethodGet, "/api/v1/apps", jwt, nil)
	if status != http.StatusOK {
		e.t.Fatalf("查询应用列表失败: status=%d body=%s", status, raw)
	}
	var list []appPayload
	decodeData(e.t, raw, &list)
	out := make(map[string]appPayload, len(list))
	for _, app := range list {
		out[app.ID] = app
	}
	return out
}

// appDetail 取单个应用详情。
func (e *testEnv) appDetail(jwt, appID string) appPayload {
	e.t.Helper()
	status, raw := e.request(http.MethodGet, "/api/v1/apps/"+appID, jwt, nil)
	if status != http.StatusOK {
		e.t.Fatalf("查询应用详情失败: status=%d body=%s", status, raw)
	}
	var app appPayload
	decodeData(e.t, raw, &app)
	return app
}

// assertAppStatsFieldsPresent 断言两个新字段恒出现（不省略、不改形状）。
func assertAppStatsFieldsPresent(t *testing.T, raw []byte, where string) {
	t.Helper()
	if !strings.Contains(string(raw), `"server_count":`) {
		t.Fatalf("%s 未返回 server_count: %s", where, raw)
	}
	if !strings.Contains(string(raw), `"last_release":`) {
		t.Fatalf("%s 未返回 last_release: %s", where, raw)
	}
}

// TestAppPayloadServerCountAndLastRelease 覆盖应用表示的新契约（IDE-27）：
// server_count 按绑定标签命中口径计算（未绑定 = 可见服务器总数、无命中 = 0），
// last_release 恒出现且无发布时为 null；列表/详情/创建/更新四处口径一致。
func TestAppPayloadServerCountAndLastRelease(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()

	for i := 1; i <= 3; i++ {
		env.createServerVia(jwt, map[string]any{
			"name": "web-0" + string(rune('0'+i)), "host": "10.90.0." + string(rune('0'+i)),
			"mode": "agent", "tags": []string{"web"},
		})
	}
	env.createServerVia(jwt, map[string]any{"name": "db-01", "host": "10.90.1.1", "mode": "agent", "tags": []string{"db"}})
	env.createServerVia(jwt, map[string]any{"name": "plain-01", "host": "10.90.2.1", "mode": "agent"})

	// 创建响应就要带上新字段（否则「新建后列表不对」又会回归一次）。
	status, raw := env.request(http.MethodPost, "/api/v1/apps", jwt,
		map[string]any{"name": "web 应用", "slug": "web-app", "server_tags": []string{"web"}})
	if status != http.StatusCreated {
		t.Fatalf("创建应用失败: status=%d body=%s", status, raw)
	}
	assertAppStatsFieldsPresent(t, raw, "创建应用响应")
	var created struct {
		Data appPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("解析创建响应失败: %v", err)
	}
	if created.Data.ServerCount != 3 {
		t.Fatalf("绑定 web 标签的应用 server_count 应为 3，实际 %d", created.Data.ServerCount)
	}
	if created.Data.LastRelease != nil {
		t.Fatalf("新应用没有发布，last_release 应为 null，实际 %+v", created.Data.LastRelease)
	}

	appWeb := env.createAppWithTagsVia(jwt, "web 应用 2", "web-app-2", []string{"web"})
	appDb := env.createAppWithTagsVia(jwt, "db 应用", "db-app", []string{"db"})
	appMiss := env.createAppWithTagsVia(jwt, "无命中", "no-hit", []string{"no-such-tag"})
	appOpen := env.createAppWithTagsVia(jwt, "未绑定", "open-app", nil)

	// 列表口径
	apps := env.appsByID(jwt)
	want := map[string]int{
		appWeb.ID:  3, // 标签命中 3 台
		appDb.ID:   1, // 标签命中 1 台
		appMiss.ID: 0, // 标签无命中
		appOpen.ID: 5, // 未绑定 = 可见服务器总数
	}
	for id, count := range want {
		if got := apps[id].ServerCount; got != count {
			t.Fatalf("应用 %s 的 server_count 期望 %d，实际 %d", apps[id].Slug, count, got)
		}
		if apps[id].LastRelease != nil {
			t.Fatalf("应用 %s 还没有发布，last_release 应为 null，实际 %+v", apps[id].Slug, apps[id].LastRelease)
		}
	}

	// 详情口径：与列表同源
	status, raw = env.request(http.MethodGet, "/api/v1/apps/"+appWeb.ID, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询应用详情失败: status=%d body=%s", status, raw)
	}
	assertAppStatsFieldsPresent(t, raw, "应用详情")
	if detail := env.appDetail(jwt, appWeb.ID); detail.ServerCount != 3 {
		t.Fatalf("详情 server_count 应与列表一致（3），实际 %d", detail.ServerCount)
	}

	// 绑定标签从 web 改成 db → 更新响应与列表都要跟着变（否则「改完标签还显示旧数字」）
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+appWeb.ID, jwt,
		map[string]any{"server_tags": []string{"db"}})
	if status != http.StatusOK {
		t.Fatalf("更新应用标签失败: status=%d body=%s", status, raw)
	}
	assertAppStatsFieldsPresent(t, raw, "更新应用响应")
	var patched struct {
		Data appPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &patched); err != nil {
		t.Fatalf("解析更新响应失败: %v", err)
	}
	if patched.Data.ServerCount != 1 {
		t.Fatalf("改成 db 标签后 server_count 应为 1，实际 %d", patched.Data.ServerCount)
	}
	if got := env.appsByID(jwt)[appWeb.ID].ServerCount; got != 1 {
		t.Fatalf("列表未跟上标签变更：期望 1，实际 %d", got)
	}

	// 解除绑定 → 回到可见服务器总数
	status, raw = env.request(http.MethodPatch, "/api/v1/apps/"+appWeb.ID, jwt,
		map[string]any{"server_tags": []string{}})
	if status != http.StatusOK {
		t.Fatalf("清空应用标签失败: status=%d body=%s", status, raw)
	}
	if got := env.appsByID(jwt)[appWeb.ID].ServerCount; got != 5 {
		t.Fatalf("解除绑定后 server_count 应为可见服务器总数 5，实际 %d", got)
	}
}

// TestAppPayloadLastReleaseMatchesReleaseDetail 覆盖 last_release 的取值口径：
// 取最新一条发布，字段与发布详情接口一致（版本/状态/时间），旧发布不会盖住新发布。
func TestAppPayloadLastReleaseMatchesReleaseDetail(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	jwt := env.login()
	srv := env.createServerVia(jwt, map[string]any{"name": "rel-target", "host": "10.91.0.1", "mode": "agent"})
	tmpl := env.createTemplateVia(jwt, "binary 部署", "binary", "mkdir -p {{RELEASE_DIR}}")
	app := env.createAppWithTagsVia(jwt, "有发布的应用", "released-app", nil)

	createRelease := func(version string) store.Release {
		t.Helper()
		status, raw := env.request(http.MethodPost, "/api/v1/releases", jwt, map[string]any{
			"app_id": app.ID, "template_id": tmpl.ID, "version": version, "server_ids": []string{srv.ID},
		})
		if status != http.StatusCreated {
			t.Fatalf("创建发布 %s 失败: status=%d body=%s", version, status, raw)
		}
		var out struct {
			Data createReleaseResponse `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("解析发布响应失败: %v", err)
		}
		return out.Data.Release
	}

	older := createRelease("1.0.0")
	// 拉开时间差，保证 created_at 排序稳定（同一毫秒内会退化为按 id 排序）。
	env.st.UpdateReleaseStatus(ctx, older.ID, store.ReleaseStatusSuccess, nil, nil)
	newer := createRelease("1.2.3")
	started := store.NowMS() - 1500
	finished := store.NowMS()
	if err := env.st.UpdateReleaseStatus(ctx, newer.ID, store.ReleaseStatusSuccess, &started, &finished); err != nil {
		t.Fatalf("更新发布状态失败: %v", err)
	}

	// 发布详情的权威值
	status, raw := env.request(http.MethodGet, "/api/v1/releases/"+newer.ID, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询发布详情失败: status=%d body=%s", status, raw)
	}
	var detail struct {
		Data releaseDetailPayload `json:"data"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("解析发布详情失败: %v", err)
	}

	last := env.appDetail(jwt, app.ID).LastRelease
	if last == nil {
		t.Fatalf("应用已有发布，last_release 不应为 null")
	}
	if last.ID != newer.ID || last.Version != "1.2.3" {
		t.Fatalf("last_release 应取最新一条发布（%s / 1.2.3），实际 %+v", newer.ID, last)
	}
	if last.Status != detail.Data.Release.Status {
		t.Fatalf("last_release.status 应与发布详情一致：%q vs %q", last.Status, detail.Data.Release.Status)
	}
	if last.CreatedAt != detail.Data.Release.CreatedAt {
		t.Fatalf("last_release.created_at 应与发布详情一致：%d vs %d", last.CreatedAt, detail.Data.Release.CreatedAt)
	}
	if last.StartedAt == nil || last.FinishedAt == nil {
		t.Fatalf("last_release 应带起止时间（用于算耗时），实际 %+v", last)
	}
	// 列表与详情必须给出同一份最新发布
	if listLast := env.appsByID(jwt)[app.ID].LastRelease; listLast == nil || listLast.ID != newer.ID {
		t.Fatalf("列表的 last_release 与详情不一致：%+v", listLast)
	}
}

// TestAppPayloadServerCountRespectsScope 覆盖范围收窄：
// 非全局范围用户的 server_count 只统计范围内服务器，不泄露范围外数量。
func TestAppPayloadServerCountRespectsScope(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()

	inA := env.createServerVia(admin, map[string]any{"name": "scope-in-a", "host": "10.92.0.1", "mode": "agent", "tags": []string{"web"}})
	inB := env.createServerVia(admin, map[string]any{"name": "scope-in-b", "host": "10.92.0.2", "mode": "agent", "tags": []string{"web"}})
	env.createServerVia(admin, map[string]any{"name": "scope-out", "host": "10.92.0.3", "mode": "agent", "tags": []string{"web"}})

	groupID := env.createGroupVia(admin, "应用统计范围组")
	env.setGroupMembers(admin, groupID, []string{inA.ID, inB.ID})
	roleKey := env.createRoleVia(admin, "范围内应用只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "app-stats-viewer", "{{SECRET_appscope01}}", roleKey)
	scoped := env.loginAs(t, "app-stats-viewer", "{{SECRET_appscope01}}")

	tagged := env.createAppWithTagsVia(admin, "范围应用", "scoped-app", []string{"web"})
	open := env.createAppWithTagsVia(admin, "范围应用未绑定", "scoped-open", nil)

	// 全局管理员按真实数量统计：标签命中 3 台、未绑定 3 台（可见总数）。
	adminApps := env.appsByID(admin)
	if adminApps[tagged.ID].ServerCount != 3 || adminApps[open.ID].ServerCount != 3 {
		t.Fatalf("全局口径错误：tagged=%d open=%d（期望 3/3）",
			adminApps[tagged.ID].ServerCount, adminApps[open.ID].ServerCount)
	}

	// 范围用户只应看到范围内的 2 台，真实总数 3 不得外泄。
	scopedApps := env.appsByID(scoped)
	if got := scopedApps[tagged.ID].ServerCount; got != 2 {
		t.Fatalf("范围用户的标签命中数应为范围内 2 台，实际 %d", got)
	}
	if got := scopedApps[open.ID].ServerCount; got != 2 {
		t.Fatalf("范围用户未绑定应用的 server_count 应为范围内 2 台，实际 %d", got)
	}
}
