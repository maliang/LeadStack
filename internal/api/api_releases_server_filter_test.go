package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// 本文件守护 IDE-31：GET /releases?server_id=<id>（服务器详情「发布」tab 的数据源）。
//
// 契约要点：
//  1. 只返回「这一台机器在 release_runs 里留下过记录」的发布，按创建时间倒序，
//     可与 app_id / status / limit / cursor 自由组合；
//  2. 该机器没发布过 → 正常空态 `{data:[]}`，不是错误；
//  3. 机器不在调用者范围 → 200 + 空列表，且响应与「确实没有发布」**逐字节一致**
//     （既不 403/404，也不带 empty_reason 之类的旁证——否则等于告诉调用者这台
//     机器的发布存在，只是他看不到）；
//  4. 不传 server_id 时零回归。

// serverFilterListBody 是带单机过滤时的列表信封（含 runs_summary / targets 以便断言
// 「每条都带着这台机器这一次的记录」）。
type serverFilterListBody struct {
	Data        []releaseListItem `json:"data"`
	EmptyReason string            `json:"empty_reason"`
	Page        *struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
}

// fetchServerFilteredReleases 发一次列表请求，同时返回解析后的信封与原始 body
// （byte 比较要原始 body：结构调整会立刻暴露出来）。
func fetchServerFilteredReleases(t *testing.T, env *testEnv, jwt, path string) (serverFilterListBody, []byte) {
	t.Helper()
	status, raw := env.request(http.MethodGet, path, jwt, nil)
	if status != http.StatusOK {
		t.Fatalf("查询发布列表失败: %s → status=%d body=%s", path, status, raw)
	}
	var body serverFilterListBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("解析发布列表失败: %v body=%s", err, raw)
	}
	return body, raw
}

// serverFilterItemIDs 取列表项的 ID 序列。
func serverFilterItemIDs(items []releaseListItem) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.ID)
	}
	return out
}

// targetStatus 在 targets 里找某台服务器的状态；缺失返回 ok=false。
func targetStatus(item releaseListItem, serverID string) (string, bool) {
	for _, target := range item.Targets.Servers {
		if target.ServerID == serverID {
			return target.Status, true
		}
	}
	return "", false
}

// TestListReleasesFiltersByServerID 覆盖主验收：S 参与过 4 次发布 → 返回 4 条、时间倒序、
// 每条的目标摘要里都带着 S 这一次的记录（状态与落库一致）。
func TestListReleasesFiltersByServerID(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	app := env.createAppWithTagsVia(admin, "单机发布应用", "ide31-single-server", nil)
	base := store.NowMS()

	s1 := env.createServerVia(admin, map[string]any{"name": "ide31-s1", "host": "10.131.0.1", "mode": "agent"})
	s2 := env.createServerVia(admin, map[string]any{"name": "ide31-s2", "host": "10.131.0.2", "mode": "agent"})
	s3 := env.createServerVia(admin, map[string]any{"name": "ide31-s3", "host": "10.131.0.3", "mode": "agent"})

	// s1 参与 4 次（其中两次是多机发布，一次带取消态）。
	seedReleaseWithRuns(t, env.st, "rel-s1-new", app.ID, base+4000, []store.ReleaseRun{
		{ServerID: s1.ID, Status: store.ReleaseStatusSuccess},
		{ServerID: s2.ID, Status: store.ReleaseStatusFailed},
	})
	seedReleaseWithRuns(t, env.st, "rel-s1-failed", app.ID, base+2000, []store.ReleaseRun{
		{ServerID: s1.ID, Status: store.ReleaseStatusFailed},
	})
	seedReleaseWithRuns(t, env.st, "rel-s1-canceled", app.ID, base+1000, []store.ReleaseRun{
		{ServerID: s1.ID, Status: store.ReleaseStatusCanceled},
		{ServerID: s3.ID, Status: store.ReleaseStatusSuccess},
	})
	seedReleaseWithRuns(t, env.st, "rel-s1-oldest", app.ID, base, []store.ReleaseRun{
		{ServerID: s1.ID, Status: store.ReleaseStatusSuccess},
	})
	// 与 s1 无关的发布：最新的一条比 s1 的任何一条都新，列表里出现它就是「没过滤」。
	seedReleaseWithRuns(t, env.st, "rel-other-newest", app.ID, base+5000, []store.ReleaseRun{
		{ServerID: s2.ID, Status: store.ReleaseStatusSuccess},
	})
	seedReleaseWithRuns(t, env.st, "rel-other-old", app.ID, base-1000, []store.ReleaseRun{
		{ServerID: s3.ID, Status: store.ReleaseStatusSuccess},
	})

	body, raw := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id="+s1.ID)
	wantIDs := []string{"rel-s1-new", "rel-s1-failed", "rel-s1-canceled", "rel-s1-oldest"}
	gotIDs := serverFilterItemIDs(body.Data)
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("s1 期望 %d 条，实际 %v（原文 %s）", len(wantIDs), gotIDs, raw)
	}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("第 %d 条期望 %s，实际 %v（时间倒序被破坏？）", i, wantIDs[i], gotIDs)
		}
	}

	// 每条都带 S 这一次的记录：状态来自 release_runs，total 与目标台数一致。
	wantStatus := map[string]struct {
		status string
		total  int
	}{
		"rel-s1-new":      {status: store.ReleaseStatusSuccess, total: 2},
		"rel-s1-failed":   {status: store.ReleaseStatusFailed, total: 1},
		"rel-s1-canceled": {status: store.ReleaseStatusCanceled, total: 2},
		"rel-s1-oldest":   {status: store.ReleaseStatusSuccess, total: 1},
	}
	for _, item := range body.Data {
		want := wantStatus[item.ID]
		status, ok := targetStatus(item, s1.ID)
		if !ok {
			t.Fatalf("发布 %s 的 targets 里没有 s1：%+v", item.ID, item.Targets)
		}
		if status != want.status {
			t.Fatalf("发布 %s 里 s1 的状态期望 %s，实际 %s", item.ID, want.status, status)
		}
		if item.Targets.TargetCount != want.total {
			t.Fatalf("发布 %s 的 target_count 期望 %d，实际 %d", item.ID, want.total, item.Targets.TargetCount)
		}
		if item.RunsSummary.Total != want.total {
			t.Fatalf("发布 %s 的 runs_summary.total 期望 %d，实际 %d", item.ID, want.total, item.RunsSummary.Total)
		}
	}

	// 空值/纯空白视为未传：全局列表形状与条数零回归（6 条全在）。
	for _, path := range []string{"/api/v1/releases", "/api/v1/releases?server_id=", "/api/v1/releases?server_id=%20%20"} {
		all, allRaw := fetchServerFilteredReleases(t, env, admin, path)
		if len(all.Data) != 6 {
			t.Fatalf("%s 应按未传 server_id 处理（期望 6 条），实际 %v", path, serverFilterItemIDs(all.Data))
		}
		if all.Page != nil {
			t.Fatalf("%s 未传分页参数时不应带 page 元信息", path)
		}
		if allRaw == nil {
			t.Fatalf("%s 响应为空", path)
		}
	}
}

// TestListReleasesServerIDOutOfScope 覆盖「范围外服务器」：200 + 空列表，且与
// 「范围内的服务器确实没有发布」的响应逐字节一致（不泄露存在性、不误导）。
func TestListReleasesServerIDOutOfScope(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	app := env.createAppWithTagsVia(admin, "范围发布应用", "ide31-scope-server", nil)
	base := store.NowMS()

	sIn := env.createServerVia(admin, map[string]any{"name": "ide31-in", "host": "10.131.1.1", "mode": "agent"})
	sBare := env.createServerVia(admin, map[string]any{"name": "ide31-bare", "host": "10.131.1.2", "mode": "agent"})
	sOut := env.createServerVia(admin, map[string]any{"name": "ide31-out", "host": "10.131.1.3", "mode": "agent"})

	// 关键形态：一次发布同时打到范围内与范围外两台。若服务端只把 server_id 交给 SQL
	// 的 EXISTS，范围条件会被「另一台在范围内」满足，范围外那台的存在就泄露了。
	seedReleaseWithRuns(t, env.st, "rel-shared", app.ID, base, []store.ReleaseRun{
		{ServerID: sIn.ID, Status: store.ReleaseStatusSuccess},
		{ServerID: sOut.ID, Status: store.ReleaseStatusSuccess},
	})

	groupID := env.createGroupVia(admin, "IDE31 范围组")
	env.setGroupMembers(admin, groupID, []string{sIn.ID, sBare.ID})
	roleKey := env.createRoleVia(admin, "IDE31 范围发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "ide31-scoped", "Ide31Scoped-123", roleKey)
	scoped := env.loginAs(t, "ide31-scoped", "Ide31Scoped-123")

	// 范围内那台确实能看到这次发布：说明「范围外为空」不是库里的数据不一致造成的。
	inBody, _ := fetchServerFilteredReleases(t, env, scoped, "/api/v1/releases?server_id="+sIn.ID)
	if len(inBody.Data) != 1 || inBody.Data[0].ID != "rel-shared" {
		t.Fatalf("范围内服务器应返回 rel-shared，实际 %v", serverFilterItemIDs(inBody.Data))
	}

	// 范围外服务器：200 + 空列表（不 403、不 404），不带 empty_reason。
	outBody, outRaw := fetchServerFilteredReleases(t, env, scoped, "/api/v1/releases?server_id="+sOut.ID)
	if len(outBody.Data) != 0 {
		t.Fatalf("范围外服务器必须返回空列表（泄露出这次发布），实际 %v", serverFilterItemIDs(outBody.Data))
	}
	if outBody.EmptyReason != "" {
		t.Fatalf("范围外服务器不应带 empty_reason（会与「确实没有发布」区分开），实际 %q", outBody.EmptyReason)
	}
	if outBody.Page != nil {
		t.Fatalf("未传分页参数时不应带 page 元信息")
	}

	// 「范围内但确实没有发布」：同一个账号，响应对两者必须完全一致。
	bareBody, bareRaw := fetchServerFilteredReleases(t, env, scoped, "/api/v1/releases?server_id="+sBare.ID)
	if len(bareBody.Data) != 0 || bareBody.EmptyReason != "" {
		t.Fatalf("无发布服务器应为空且不带 empty_reason，实际 %s", bareRaw)
	}
	if !bytes.Equal(bytes.TrimSpace(outRaw), bytes.TrimSpace(bareRaw)) {
		t.Fatalf("范围外与「确实没有发布」的响应必须一致，否则可反推存在性：\n范围外: %s\n无发布: %s", outRaw, bareRaw)
	}

	// 分页形态同样必须一致（带 page 元信息，且 has_more=false）。
	outPaged, outPagedRaw := fetchServerFilteredReleases(t, env, scoped, "/api/v1/releases?server_id="+sOut.ID+"&limit=5")
	barePaged, barePagedRaw := fetchServerFilteredReleases(t, env, scoped, "/api/v1/releases?server_id="+sBare.ID+"&limit=5")
	if len(outPaged.Data) != 0 || len(barePaged.Data) != 0 {
		t.Fatalf("范围外 / 无发布的分页结果都应为空，实际 %v / %v",
			serverFilterItemIDs(outPaged.Data), serverFilterItemIDs(barePaged.Data))
	}
	if outPaged.Page == nil || outPaged.Page.HasMore || outPaged.Page.NextCursor != "" {
		t.Fatalf("范围外服务器的分页元信息应为空页，实际 %s", outPagedRaw)
	}
	if outPaged.EmptyReason != "" || barePaged.EmptyReason != "" {
		t.Fatalf("分页形态下也不应带 empty_reason：%s / %s", outPagedRaw, barePagedRaw)
	}
	if !bytes.Equal(bytes.TrimSpace(outPagedRaw), bytes.TrimSpace(barePagedRaw)) {
		t.Fatalf("分页形态下两者响应必须一致：\n范围外: %s\n无发布: %s", outPagedRaw, barePagedRaw)
	}

	// 全局账号查同一台范围外服务器能查到：证明 SQL 的单机过滤本身没问题，
	// 上面那个空列表是「范围」这一个原因造成的。
	allBody, _ := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id="+sOut.ID)
	if len(allBody.Data) != 1 || allBody.Data[0].ID != "rel-shared" {
		t.Fatalf("全局账号按 sOut 应返回 rel-shared，实际 %v", serverFilterItemIDs(allBody.Data))
	}

	// 范围内无任何服务器（范围为空）：以调用者事实归因，不涉及目标机器。
	emptyGroup := env.createGroupVia(admin, "IDE31 空范围组")
	emptyRole := env.createRoleVia(admin, "IDE31 空范围发布只读", []string{"deploy.read"},
		map[string]any{"mode": "groups", "group_ids": []string{emptyGroup}, "server_ids": []string{}})
	env.createUserVia(admin, "ide31-empty", "Ide31Empty-123", emptyRole)
	emptyJWT := env.loginAs(t, "ide31-empty", "Ide31Empty-123")
	emptyBody, _ := fetchServerFilteredReleases(t, env, emptyJWT, "/api/v1/releases?server_id="+sIn.ID)
	if len(emptyBody.Data) != 0 {
		t.Fatalf("空范围账号应返回空列表，实际 %v", serverFilterItemIDs(emptyBody.Data))
	}
	if emptyBody.EmptyReason != releaseEmptyReasonScopeEmpty {
		t.Fatalf("空范围仍应按调用者事实归因 %q，实际 %q", releaseEmptyReasonScopeEmpty, emptyBody.EmptyReason)
	}
}

// TestListReleasesServerIDPagination 覆盖「与 limit / cursor 组合」：逐页读到末尾，
// 无重复、无遗漏、页内不含别的机器的发布。
func TestListReleasesServerIDPagination(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	app := env.createAppWithTagsVia(admin, "单机分页应用", "ide31-paged", nil)
	base := store.NowMS()

	sPage := env.createServerVia(admin, map[string]any{"name": "ide31-page", "host": "10.131.2.1", "mode": "agent"})
	sOther := env.createServerVia(admin, map[string]any{"name": "ide31-page-other", "host": "10.131.2.2", "mode": "agent"})

	const total = 25
	wantIDs := make([]string, 0, total)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("rel-page-%02d", i)
		wantIDs = append(wantIDs, id)
		seedReleaseWithRuns(t, env.st, id, app.ID, base-int64(i)*2000, []store.ReleaseRun{
			{ServerID: sPage.ID, Status: store.ReleaseStatusSuccess},
		})
		// 交错插入别的机器的发布：若 LIMIT 排在过滤之前，页里会混进它们。
		seedReleaseWithRuns(t, env.st, fmt.Sprintf("rel-page-other-%02d", i), app.ID, base-int64(i)*2000-1000,
			[]store.ReleaseRun{{ServerID: sOther.ID, Status: store.ReleaseStatusSuccess}})
	}

	got := make([]string, 0, total)
	path := "/api/v1/releases?server_id=" + sPage.ID + "&limit=10"
	pages := 0
	for {
		body, raw := fetchServerFilteredReleases(t, env, admin, path)
		pages++
		if len(body.Data) == 0 {
			t.Fatalf("第 %d 页为空（分页与单机过滤没有作用在同一顺序上）：%s", pages, raw)
		}
		if len(body.Data) > 10 {
			t.Fatalf("第 %d 页超过 limit=10，实际 %d 条", pages, len(body.Data))
		}
		for _, item := range body.Data {
			if _, ok := targetStatus(item, sPage.ID); !ok {
				t.Fatalf("第 %d 页混入了不含目标机器的发布 %s", pages, item.ID)
			}
			got = append(got, item.ID)
		}
		if body.Page == nil {
			t.Fatalf("分页请求必须带 page 元信息：%s", raw)
		}
		if !body.Page.HasMore {
			break
		}
		if body.Page.NextCursor == "" {
			t.Fatalf("has_more=true 时必须给 next_cursor：%s", raw)
		}
		path = "/api/v1/releases?server_id=" + sPage.ID + "&limit=10&cursor=" + body.Page.NextCursor
		if pages > total {
			t.Fatalf("分页没有终止（已翻 %d 页）", pages)
		}
	}

	if pages != 3 {
		t.Fatalf("25 条按 limit=10 期望 3 页，实际 %d 页", pages)
	}
	if len(got) != total {
		t.Fatalf("逐页合计期望 %d 条，实际 %d 条: %v", total, len(got), got)
	}
	seen := map[string]bool{}
	for i, id := range got {
		if seen[id] {
			t.Fatalf("翻页出现重复条目 %s（全量 %v）", id, got)
		}
		seen[id] = true
		if id != wantIDs[i] {
			t.Fatalf("第 %d 条期望 %s，实际 %s（全量 %v）", i, wantIDs[i], id, got)
		}
	}
}

// TestListReleasesServerIDCombinesFilters 覆盖「可与 app_id / status 组合」。
func TestListReleasesServerIDCombinesFilters(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	base := store.NowMS()
	appA := env.createAppWithTagsVia(admin, "组合应用 A", "ide31-combo-a", nil)
	appB := env.createAppWithTagsVia(admin, "组合应用 B", "ide31-combo-b", nil)
	s1 := env.createServerVia(admin, map[string]any{"name": "ide31-combo", "host": "10.131.3.1", "mode": "agent"})

	seedPagedRelease(t, env.st, "rel-combo-a-ok", appA.ID, s1.ID, store.ReleaseStatusSuccess, base)
	seedPagedRelease(t, env.st, "rel-combo-a-bad", appA.ID, s1.ID, store.ReleaseStatusFailed, base-1000)
	seedPagedRelease(t, env.st, "rel-combo-b-ok", appB.ID, s1.ID, store.ReleaseStatusSuccess, base-2000)

	byApp, byAppRaw := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id="+s1.ID+"&app_id="+appA.ID)
	if got := serverFilterItemIDs(byApp.Data); len(got) != 2 || got[0] != "rel-combo-a-ok" || got[1] != "rel-combo-a-bad" {
		t.Fatalf("单机 + app_id 期望 [rel-combo-a-ok rel-combo-a-bad]，实际 %v（%s）", got, byAppRaw)
	}

	byStatus, byStatusRaw := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id="+s1.ID+"&status="+store.ReleaseStatusFailed)
	if got := serverFilterItemIDs(byStatus.Data); len(got) != 1 || got[0] != "rel-combo-a-bad" {
		t.Fatalf("单机 + status 期望 [rel-combo-a-bad]，实际 %v（%s）", got, byStatusRaw)
	}

	// 三者叠加 + 分页：筛选条件跨页保持，第 2 页非空且无重复。
	first, firstRaw := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id="+s1.ID+"&app_id="+appA.ID+"&limit=1")
	if got := serverFilterItemIDs(first.Data); len(got) != 1 || got[0] != "rel-combo-a-ok" {
		t.Fatalf("组合筛选第一页期望 [rel-combo-a-ok]，实际 %v（%s）", got, firstRaw)
	}
	if first.Page == nil || !first.Page.HasMore || first.Page.NextCursor == "" {
		t.Fatalf("组合筛选第一页应宣称还有下一页：%s", firstRaw)
	}
	second, secondRaw := fetchServerFilteredReleases(t, env, admin,
		"/api/v1/releases?server_id="+s1.ID+"&app_id="+appA.ID+"&limit=1&cursor="+first.Page.NextCursor)
	if got := serverFilterItemIDs(second.Data); len(got) != 1 || got[0] != "rel-combo-a-bad" {
		t.Fatalf("组合筛选第二页期望 [rel-combo-a-bad]（筛选条件必须跨页保持），实际 %v（%s）", got, secondRaw)
	}
	if second.Page == nil || second.Page.HasMore {
		t.Fatalf("组合筛选第二页不应再宣称有下一页：%s", secondRaw)
	}

	// 不匹配的单机 ID：空列表而不是全量（验证空串以外的值真的进了查询条件）。
	missing, missingRaw := fetchServerFilteredReleases(t, env, admin, "/api/v1/releases?server_id=srv-does-not-exist")
	if len(missing.Data) != 0 {
		t.Fatalf("不存在的服务器应返回空列表，实际 %v（%s）", serverFilterItemIDs(missing.Data), missingRaw)
	}
	if missing.EmptyReason != "" {
		t.Fatalf("不存在的服务器不应带 empty_reason，实际 %q", missing.EmptyReason)
	}
}
