package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// 本文件守护 IDE-11 归因结论 D1 的修复：受限账号拿到空列表时，必须能区分
// 「授权范围为空」与「授权范围内确实没有发布」，而不是两种都回一个静默的
// `{"data":[]}`（用户会误判成权限配置问题，只能反复去查）。
//
// 同时守住归因里「已正确、不要动」的两点：
//   - S1（范围过滤下沉 SQL、LIMIT 之前）由 api_releases_scope_test.go 守护，本文件不重复；
//   - S2（孤儿发布 app_name 为空串而非报错）在本文件里补一条端到端断言。

// releaseListEnvelope 是 GET /releases 的响应信封，带上本次新增的 empty_reason。
type releaseListEnvelope struct {
	Data        []store.Release `json:"data"`
	EmptyReason string          `json:"empty_reason"`
	Page        *struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
}

// seedReleaseForApp 落库一条属于指定应用的发布（用于验证 app_name 兜底）。
func seedReleaseForApp(t *testing.T, st *store.Store, releaseID, appID, serverID string, createdAt int64) {
	t.Helper()
	rel := &store.Release{
		ID:               releaseID,
		AppID:            appID,
		TemplateID:       "tpl-" + releaseID,
		Version:          "1.2.3",
		TemplateSnapshot: "{}",
		Status:           store.ReleaseStatusPending,
		CreatedAt:        createdAt,
		Concurrency:      4,
	}
	runs := []store.ReleaseRun{{
		ID:        releaseID + "-run",
		ReleaseID: releaseID,
		ServerID:  serverID,
		Status:    store.ReleaseStatusPending,
	}}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", releaseID, err)
	}
}

// fetchReleaseList 发一次列表请求并解析信封。
func fetchReleases(t *testing.T, env *testEnv, jwt, path string) releaseListEnvelope {
	t.Helper()
	status, raw := env.request(http.MethodGet, path, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询发布列表失败: status=%d body=%s", status, raw)
	}
	var body releaseListEnvelope
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("解析发布列表失败: %v body=%s", err, raw)
	}
	return body
}

// TestListReleasesEmptyReasonScopeEmpty 覆盖 AC2 的第一种空集：授权范围内一台服务器都没有。
//
// 期望：200 + `{"data":[]}` + `empty_reason:"scope_empty"`（非 500、非静默空白），
// 分页模式下同样带 page 元信息与 empty_reason。
func TestListReleasesEmptyReasonScopeEmpty(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	now := store.NowMS()

	// 全局范围里确实有发布：空列表不能是因为「库里没数据」，而要把原因指向范围。
	srv := env.createServerVia(admin, map[string]any{"name": "rel-er-out", "host": "10.34.0.1", "mode": "agent"})
	seedReleaseForScope(t, env.st, "rel-er-existing", srv.ID, now)

	emptyGroup := env.createGroupVia(admin, "发布空范围组")
	roleKey := env.createRoleVia(admin, "空范围发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{emptyGroup}, "server_ids": []string{}})
	env.createUserVia(admin, "rel-er-empty", "RelErEmpty-123", roleKey)
	scoped := env.loginAs(t, "rel-er-empty", "RelErEmpty-123")

	body := fetchReleases(t, env, scoped, "/api/v1/releases")
	if len(body.Data) != 0 {
		t.Fatalf("空范围应返回空列表，实际 %d 条", len(body.Data))
	}
	if body.EmptyReason != releaseEmptyReasonScopeEmpty {
		t.Fatalf("空范围 empty_reason 期望 %q，实际 %q", releaseEmptyReasonScopeEmpty, body.EmptyReason)
	}

	// 分页模式：形状仍是 {data,page}，只多一个 empty_reason。
	paged := fetchReleases(t, env, scoped, "/api/v1/releases?limit=5")
	if len(paged.Data) != 0 {
		t.Fatalf("空范围分页应返回空列表，实际 %d 条", len(paged.Data))
	}
	if paged.Page == nil {
		t.Fatalf("分页请求应带 page 元信息")
	}
	if paged.Page.HasMore || paged.Page.NextCursor != "" {
		t.Fatalf("空范围不应有下一页")
	}
	if paged.EmptyReason != releaseEmptyReasonScopeEmpty {
		t.Fatalf("空范围分页 empty_reason 期望 %q，实际 %q", releaseEmptyReasonScopeEmpty, paged.EmptyReason)
	}
}

// TestListReleasesEmptyReasonScopeNoMatch 覆盖 AC2 的第二种空集：范围里有服务器，
// 但没有任何发布以它们为目标。
//
// 期望：`empty_reason:"scope_no_match"`；一旦范围内出现发布，该字段必须消失（不能常驻）。
func TestListReleasesEmptyReasonScopeNoMatch(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	now := store.NowMS()

	srvIn := env.createServerVia(admin, map[string]any{"name": "rel-en-in", "host": "10.34.1.1", "mode": "agent"})
	srvOut := env.createServerVia(admin, map[string]any{"name": "rel-en-out", "host": "10.34.1.2", "mode": "agent"})
	groupID := env.createGroupVia(admin, "发布有服务器范围组")
	env.setGroupMembers(admin, groupID, []string{srvIn.ID})

	roleKey := env.createRoleVia(admin, "有服务器范围发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "rel-en-viewer", "RelEnViewer-123", roleKey)
	scoped := env.loginAs(t, "rel-en-viewer", "RelEnViewer-123")

	// 发布只打到范围外的服务器：范围用户在列表上看到的是空集。
	seedReleaseForScope(t, env.st, "rel-en-outside", srvOut.ID, now)

	body := fetchReleases(t, env, scoped, "/api/v1/releases")
	if len(body.Data) != 0 {
		t.Fatalf("范围内没有发布时应返回空列表，实际 %d 条", len(body.Data))
	}
	if body.EmptyReason != releaseEmptyReasonScopeNoMatch {
		t.Fatalf("无交集 empty_reason 期望 %q，实际 %q", releaseEmptyReasonScopeNoMatch, body.EmptyReason)
	}

	// 范围内新增一条发布：立刻可见（首屏第一行），且不再宣称「范围内没有发布」。
	seedReleaseForScope(t, env.st, "rel-en-inside", srvIn.ID, now+1000)
	after := fetchReleases(t, env, scoped, "/api/v1/releases")
	if len(after.Data) != 1 || after.Data[0].ID != "rel-en-inside" {
		t.Fatalf("范围内应恰好返回 rel-en-inside，实际: %+v", after.Data)
	}
	if after.EmptyReason != "" {
		t.Fatalf("非空列表不应带 empty_reason，实际 %q", after.EmptyReason)
	}
}

// TestListReleasesEmptyReasonOnlyAttributesToScope 确认 empty_reason 不会被滥用：
//   - 全局范围账号空列表 → 不归因（真的是没有发布，字段缺失）；
//   - 受限范围账号但调用方自己加了 app_id 筛选 → 空集解释权归调用方，不带 empty_reason。
func TestListReleasesEmptyReasonOnlyAttributesToScope(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	now := store.NowMS()

	// 全新库、全局账号：空列表 + 无 empty_reason（零回归，前端仍走「还没有发布记录」）。
	global := fetchReleases(t, env, admin, "/api/v1/releases")
	if len(global.Data) != 0 {
		t.Fatalf("初始库应无发布，实际 %d 条", len(global.Data))
	}
	if global.EmptyReason != "" {
		t.Fatalf("全局范围空列表不应带 empty_reason，实际 %q", global.EmptyReason)
	}

	srvIn := env.createServerVia(admin, map[string]any{"name": "rel-eo-in", "host": "10.34.2.1", "mode": "agent"})
	groupID := env.createGroupVia(admin, "发布归因判断组")
	env.setGroupMembers(admin, groupID, []string{srvIn.ID})
	roleKey := env.createRoleVia(admin, "归因判断发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "rel-eo-viewer", "RelEoViewer-123", roleKey)
	scoped := env.loginAs(t, "rel-eo-viewer", "RelEoViewer-123")

	app := env.createAppVia(admin, "归因判断应用", "rel-eo-app")
	seedReleaseForApp(t, env.st, "rel-eo-1", app.ID, srvIn.ID, now)

	// 范围内有数据，但按一个不存在的应用筛选 → 空集，不归因到范围。
	filtered := fetchReleases(t, env, scoped, "/api/v1/releases?app_id=app-does-not-exist")
	if len(filtered.Data) != 0 {
		t.Fatalf("不存在的 app_id 应返回空列表，实际 %d 条", len(filtered.Data))
	}
	if filtered.EmptyReason != "" {
		t.Fatalf("调用方自带筛选时不应带 empty_reason，实际 %q", filtered.EmptyReason)
	}

	// 同一账号无筛选：不应带 empty_reason（列表非空）。
	plain := fetchReleases(t, env, scoped, "/api/v1/releases")
	if len(plain.Data) != 1 || plain.EmptyReason != "" {
		t.Fatalf("范围内有发布时应返回 1 条且无 empty_reason，实际: %+v reason=%q", plain.Data, plain.EmptyReason)
	}
}

// TestListReleasesInScopeReleaseFirstRowWithAppName 覆盖 AC1：授权范围内发起的发布，
// 列表加载完毕后位于首屏第一行，且应用名与版本正确（app_name 走 LEFT JOIN 带出）。
func TestListReleasesInScopeReleaseFirstRowWithAppName(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	now := store.NowMS()

	srvIn := env.createServerVia(admin, map[string]any{"name": "rel-ac1-in", "host": "10.34.3.1", "mode": "agent"})
	srvOut := env.createServerVia(admin, map[string]any{"name": "rel-ac1-out", "host": "10.34.3.2", "mode": "agent"})
	groupID := env.createGroupVia(admin, "首屏可见组")
	env.setGroupMembers(admin, groupID, []string{srvIn.ID})
	roleKey := env.createRoleVia(admin, "首屏可见发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "rel-ac1-viewer", "RelAc1Viewer-123", roleKey)
	scoped := env.loginAs(t, "rel-ac1-viewer", "RelAc1Viewer-123")

	app := env.createAppVia(admin, "首屏可见应用", "rel-ac1-app")
	// 范围内发布是最新的；范围外还有 3 条更新的干扰项（验证范围过滤先于截断）。
	seedReleaseForApp(t, env.st, "rel-ac1-mine", app.ID, srvIn.ID, now)
	for i := 0; i < 3; i++ {
		suffix := fmt.Sprintf("noise-%d", i)
		seedReleaseForApp(t, env.st, "rel-ac1-"+suffix, "app-"+suffix, srvOut.ID, now+int64(i+1)*1000)
	}

	body := fetchReleases(t, env, scoped, "/api/v1/releases?limit=1")
	if len(body.Data) != 1 {
		t.Fatalf("应恰好返回 1 条，实际 %d 条", len(body.Data))
	}
	first := body.Data[0]
	if first.ID != "rel-ac1-mine" {
		t.Fatalf("首屏第一行应为范围内最新的 rel-ac1-mine，实际 %s", first.ID)
	}
	if first.AppName != "首屏可见应用" {
		t.Fatalf("应用名期望「首屏可见应用」，实际 %q", first.AppName)
	}
	if first.AppSlug != "rel-ac1-app" {
		t.Fatalf("应用 slug 期望 rel-ac1-app，实际 %q", first.AppSlug)
	}
	if first.Version != "1.2.3" {
		t.Fatalf("版本期望 1.2.3，实际 %q", first.Version)
	}
}

// TestOrphanReleaseReadableWithEmptyAppName 覆盖 AC3（归因 S2 的守护）：应用已被删除的
// 历史发布，列表与详情都正常返回，app_name/app_slug 为空串（字段存在）而不是 500。
func TestOrphanReleaseReadableWithEmptyAppName(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()

	srv := env.createServerVia(admin, map[string]any{"name": "rel-orphan-srv", "host": "10.34.4.1", "mode": "agent"})
	// 直接落库一个指向不存在应用的发布，等价于「应用被运维直删后留下的孤儿行」。
	seedReleaseForApp(t, env.st, "rel-orphan", "app-deleted-by-ops", srv.ID, store.NowMS())

	body := fetchReleases(t, env, admin, "/api/v1/releases")
	if len(body.Data) != 1 || body.Data[0].ID != "rel-orphan" {
		t.Fatalf("孤儿发布应出现在列表里，实际: %+v", body.Data)
	}
	if body.Data[0].AppName != "" || body.Data[0].AppSlug != "" {
		t.Fatalf("孤儿发布的 app_name/app_slug 应为空串，实际 %q / %q",
			body.Data[0].AppName, body.Data[0].AppSlug)
	}
	// 字段必须存在（不能 omitempty）：前端靠「空串」与「字段缺失」区分两种状态。
	status, raw := env.request(http.MethodGet, "/api/v1/releases", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("查询列表失败: status=%d", status)
	}
	for _, key := range []string{`"app_name"`, `"app_slug"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("列表响应应包含字段 %s，实际: %s", key, raw)
		}
	}

	status, raw = env.request(http.MethodGet, "/api/v1/releases/rel-orphan", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("孤儿发布详情应返回 200，实际 status=%d body=%s", status, raw)
	}
	if !strings.Contains(string(raw), `"app_name":""`) {
		t.Fatalf("详情应返回空串 app_name，实际: %s", raw)
	}
}
