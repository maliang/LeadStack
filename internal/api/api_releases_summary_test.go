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

// seedReleaseWithRuns 直接落库一条发布 + 指定 runs（不启动编排器，只验读路径）。
func seedReleaseWithRuns(t *testing.T, st *store.Store, id, appID string, createdAt int64, runs []store.ReleaseRun) {
	t.Helper()
	rel := &store.Release{
		ID: id, AppID: appID, TemplateID: "tpl", Version: "1.0.0", TemplateSnapshot: "{}",
		Status: store.ReleaseStatusRunning, CreatedAt: createdAt, Concurrency: 1,
	}
	for i := range runs {
		runs[i].ReleaseID = id
		if runs[i].ID == "" {
			runs[i].ID = fmt.Sprintf("%s-run-%02d", id, i)
		}
	}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", id, err)
	}
}

// releaseListItemsByID 取 GET /releases 的列表项并按 ID 建索引。
func (e *testEnv) releaseListItemsByID(jwt, query string) (map[string]releaseListItem, []byte) {
	e.t.Helper()
	status, raw := e.request(http.MethodGet, "/api/v1/releases"+query, jwt, nil)
	if status != http.StatusOK {
		e.t.Fatalf("查询发布列表失败: status=%d body=%s", status, raw)
	}
	var list []releaseListItem
	decodeData(e.t, raw, &list)
	out := make(map[string]releaseListItem, len(list))
	for _, item := range list {
		out[item.ID] = item
	}
	return out, raw
}

// TestListReleasesRunsSummaryAndTargets 覆盖 IDE-28 的主验收：
// 列表项带 runs_summary（四态 + 总数，取消态单独成段）与 targets（前 3 台名称 + 总数），
// 且数值与发布详情接口的 runs 逐条统计完全一致。
func TestListReleasesRunsSummaryAndTargets(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()
	app := env.createAppWithTagsVia(jwt, "进度应用", "progress-app", nil)

	// 5 台目标：3 成功 1 失败 1 取消（验收第 1 条的给定条件）
	statuses := []string{
		store.ReleaseStatusSuccess, store.ReleaseStatusSuccess, store.ReleaseStatusSuccess,
		store.ReleaseStatusFailed, store.ReleaseStatusCanceled,
	}
	runs := make([]store.ReleaseRun, 0, len(statuses))
	serverNames := map[string]string{}
	for i, status := range statuses {
		srv := env.createServerVia(jwt, map[string]any{
			"name": fmt.Sprintf("target-%02d", i+1), "host": fmt.Sprintf("10.92.0.%d", i+1), "mode": "agent",
		})
		serverNames[srv.ID] = fmt.Sprintf("target-%02d", i+1)
		runs = append(runs, store.ReleaseRun{ServerID: srv.ID, Status: status})
	}
	now := store.NowMS()
	seedReleaseWithRuns(t, env.st, "rel-listed", app.ID, now, runs)

	// 刚创建的发布：runs 全 pending（验收第 2 条的给定条件）
	pendingRuns := make([]store.ReleaseRun, 0, 3)
	for i := 0; i < 3; i++ {
		srv := env.createServerVia(jwt, map[string]any{
			"name": fmt.Sprintf("pending-%02d", i+1), "host": fmt.Sprintf("10.92.1.%d", i+1), "mode": "agent",
		})
		pendingRuns = append(pendingRuns, store.ReleaseRun{ServerID: srv.ID, Status: store.ReleaseStatusPending})
	}
	seedReleaseWithRuns(t, env.st, "rel-pending", app.ID, now+1000, pendingRuns)

	items, raw := env.releaseListItemsByID(jwt, "")
	listed, ok := items["rel-listed"]
	if !ok {
		t.Fatalf("列表应包含 rel-listed，实际 %s", raw)
	}

	want := store.ReleaseRunsSummary{Success: 3, Failed: 1, Active: 0, Canceled: 1, Total: 5}
	if listed.RunsSummary != want {
		t.Fatalf("runs_summary 应为 3/1/0/1/5，实际 %+v", listed.RunsSummary)
	}
	if listed.Targets.TargetCount != 5 {
		t.Fatalf("targets.target_count 应为 5，实际 %d", listed.Targets.TargetCount)
	}
	if len(listed.Targets.Servers) != 3 {
		t.Fatalf("targets.servers 只应回前 3 台，实际 %d 条", len(listed.Targets.Servers))
	}
	// 按 server_id 稳定升序，名称取自 servers 表
	prev := ""
	for _, target := range listed.Targets.Servers {
		if prev != "" && target.ServerID <= prev {
			t.Fatalf("targets.servers 必须按 server_id 升序稳定排列，实际 %+v", listed.Targets.Servers)
		}
		prev = target.ServerID
		if want, ok := serverNames[target.ServerID]; !ok || target.ServerName != want {
			t.Fatalf("目标 %s 的服务器名应为 %q，实际 %q", target.ServerID, want, target.ServerName)
		}
		if target.Status == "" {
			t.Fatalf("目标 %s 应带上该台 run 的状态", target.ServerID)
		}
	}

	// 与发布详情接口数值一致：详情给全量 runs，列表给聚合，两者必须能对上。
	status, detailRaw := env.request(http.MethodGet, "/api/v1/releases/rel-listed", jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询发布详情失败: status=%d body=%s", status, detailRaw)
	}
	var detail struct {
		Data releaseDetailPayload `json:"data"`
	}
	if err := json.Unmarshal(detailRaw, &detail); err != nil {
		t.Fatalf("解析发布详情失败: %v", err)
	}
	counts := map[string]int{}
	for _, run := range detail.Data.Runs {
		counts[run.Status]++
	}
	if listed.RunsSummary.Success != counts[store.ReleaseStatusSuccess] ||
		listed.RunsSummary.Failed != counts[store.ReleaseStatusFailed] ||
		listed.RunsSummary.Canceled != counts[store.ReleaseStatusCanceled] ||
		listed.RunsSummary.Total != len(detail.Data.Runs) {
		t.Fatalf("列表 runs_summary 与详情 runs 不一致：列表 %+v，详情 %+v",
			listed.RunsSummary, counts)
	}
	if listed.Targets.TargetCount != len(detail.Data.Runs) {
		t.Fatalf("target_count 应等于详情的目标台数 %d，实际 %d",
			len(detail.Data.Runs), listed.Targets.TargetCount)
	}

	// 刚创建的发布：0/0/3/0/3 而不是全 0
	pending, ok := items["rel-pending"]
	if !ok {
		t.Fatalf("列表应包含 rel-pending，实际 %s", raw)
	}
	if wantPending := (store.ReleaseRunsSummary{Active: 3, Total: 3}); pending.RunsSummary != wantPending {
		t.Fatalf("全 pending 的发布应为 0/0/3/0/3，实际 %+v", pending.RunsSummary)
	}

	// 形状兼容：既有字段一律不变，新字段只做附加（未分页仍是 {data:[...]}）。
	if !strings.Contains(string(raw), `"app_name":`) || !strings.Contains(string(raw), `"app_slug":`) {
		t.Fatalf("既有 app_name/app_slug 字段丢失: %s", raw)
	}
	if !strings.Contains(string(raw), `"runs_summary":`) || !strings.Contains(string(raw), `"targets":`) {
		t.Fatalf("新字段应与既有字段同时出现: %s", raw)
	}
	if strings.Contains(string(raw), `"page":`) {
		t.Fatalf("未传分页参数时不应出现 page: %s", raw)
	}
	if listed.AppName != app.Name || listed.AppSlug != app.Slug || listed.Version != "1.0.0" {
		t.Fatalf("既有字段被改动：%+v", listed.Release)
	}
}

// TestListReleasesTargetsPreviewCapAndDeletedServer 覆盖目标服务器摘要的边界：
// 8 台只回 3 条名称且 target_count=8；服务器已删除时 server_name 为空串（前端用 ID 兜底）。
func TestListReleasesTargetsPreviewCapAndDeletedServer(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()
	app := env.createAppWithTagsVia(jwt, "大目标应用", "many-targets", nil)

	now := store.NowMS()
	runs := make([]store.ReleaseRun, 0, 8)
	for i := 0; i < 8; i++ {
		srv := env.createServerVia(jwt, map[string]any{
			"name": fmt.Sprintf("many-%02d", i), "host": fmt.Sprintf("10.93.0.%d", i+1), "mode": "agent",
		})
		runs = append(runs, store.ReleaseRun{ServerID: srv.ID, Status: store.ReleaseStatusSuccess})
	}
	// 一台「已删除的服务器」：runs 里存在、servers 表里没有（不落库，直接造一个稳定可比较的 ID）。
	ghostID := "00000000-0000-4000-8000-000000000000"
	runs = append(runs, store.ReleaseRun{ServerID: ghostID, Status: store.ReleaseStatusFailed})
	seedReleaseWithRuns(t, env.st, "rel-eight", app.ID, now, runs)

	items, raw := env.releaseListItemsByID(jwt, "")
	listed, ok := items["rel-eight"]
	if !ok {
		t.Fatalf("列表应包含 rel-eight，实际 %s", raw)
	}
	if listed.Targets.TargetCount != 9 {
		t.Fatalf("target_count 应为 9（8 台在册 + 1 台已删），实际 %d", listed.Targets.TargetCount)
	}
	if len(listed.Targets.Servers) != 3 {
		t.Fatalf("只应回前 3 台，实际 %d 条", len(listed.Targets.Servers))
	}
	// 幽灵 ID 排在最小，必然落在前 3 条里：名称必须为空串而不是省略字段。
	if listed.Targets.Servers[0].ServerID != ghostID {
		t.Fatalf("按 server_id 升序，幽灵服务器应排第一，实际 %+v", listed.Targets.Servers)
	}
	if listed.Targets.Servers[0].ServerName != "" {
		t.Fatalf("服务器已删除时 server_name 应为空串，实际 %q", listed.Targets.Servers[0].ServerName)
	}
	if !strings.Contains(string(raw), `"server_name":""`) {
		t.Fatalf("server_name 为空时也要出现该字段（不省略）: %s", raw)
	}
}

// TestListReleasesSummaryHidesOutOfScopeServerNames 覆盖范围收窄：
// 计数与详情一致（详情本来就返回全部 run），但范围外服务器的**名称**一律回空串，
// 不能借列表把「别的组有哪些机器、叫什么」带出来。
func TestListReleasesSummaryHidesOutOfScopeServerNames(t *testing.T) {
	env := newTestEnv(t)
	jwt := env.login()
	app := env.createAppWithTagsVia(jwt, "跨组应用", "cross-group-app", nil)

	srvIn := env.createServerVia(jwt, map[string]any{"name": "in-scope-named", "host": "10.94.0.1", "mode": "agent"})
	srvOut := env.createServerVia(jwt, map[string]any{"name": "out-of-scope-secret", "host": "10.94.0.2", "mode": "agent"})

	now := store.NowMS()
	seedReleaseWithRuns(t, env.st, "rel-cross", app.ID, now, []store.ReleaseRun{
		{ServerID: srvIn.ID, Status: store.ReleaseStatusSuccess},
		{ServerID: srvOut.ID, Status: store.ReleaseStatusFailed},
	})

	groupID := env.createGroupVia(jwt, "摘要范围组")
	env.setGroupMembers(jwt, groupID, []string{srvIn.ID})
	roleKey := env.createRoleVia(jwt, "摘要范围只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(jwt, "summary-scope-viewer", "RelScope-123", roleKey)
	scoped := env.loginAs(t, "summary-scope-viewer", "RelScope-123")

	items, raw := env.releaseListItemsByID(scoped, "")
	listed, ok := items["rel-cross"]
	if !ok {
		t.Fatalf("范围内发布应可见，实际 %s", raw)
	}
	// 计数与详情同源：不因范围收窄而变小（否则「列表 1 台、详情 2 台」又是新的口径分裂）。
	if listed.RunsSummary.Total != 2 || listed.RunsSummary.Success != 1 || listed.RunsSummary.Failed != 1 {
		t.Fatalf("计数应与发布详情一致（1 成功 1 失败），实际 %+v", listed.RunsSummary)
	}
	status, detailRaw := env.request(http.MethodGet, "/api/v1/releases/rel-cross", scoped, nil)
	if status != http.StatusOK {
		t.Fatalf("范围用户查询发布详情失败: status=%d body=%s", status, detailRaw)
	}
	var detail struct {
		Data releaseDetailPayload `json:"data"`
	}
	if err := json.Unmarshal(detailRaw, &detail); err != nil {
		t.Fatalf("解析发布详情失败: %v", err)
	}
	if listed.RunsSummary.Total != len(detail.Data.Runs) {
		t.Fatalf("列表 total 应等于详情的 run 数 %d，实际 %d", len(detail.Data.Runs), listed.RunsSummary.Total)
	}
	// 名称：范围内正常、范围外空串；范围外名称一个字符都不能出现。
	if strings.Contains(string(raw), "out-of-scope-secret") {
		t.Fatalf("列表不得泄露范围外服务器名称: %s", raw)
	}
	names := map[string]string{}
	for _, target := range listed.Targets.Servers {
		names[target.ServerID] = target.ServerName
	}
	if names[srvIn.ID] != "in-scope-named" {
		t.Fatalf("范围内服务器名称应正常返回，实际 %q", names[srvIn.ID])
	}
	if names[srvOut.ID] != "" {
		t.Fatalf("范围外服务器名称应为空串，实际 %q", names[srvOut.ID])
	}

	// 全局账号（管理员）看到的仍是原名——收窄只影响范围受限的调用者。
	adminItems, adminRaw := env.releaseListItemsByID(jwt, "")
	adminNames := map[string]string{}
	for _, target := range adminItems["rel-cross"].Targets.Servers {
		adminNames[target.ServerID] = target.ServerName
	}
	if adminNames[srvOut.ID] != "out-of-scope-secret" {
		t.Fatalf("全局账号应看到范围外服务器的原名，实际 %q（body=%s）", adminNames[srvOut.ID], adminRaw)
	}
}
