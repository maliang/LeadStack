package store

import (
	"context"
	"fmt"
	"testing"
)

// 本文件守护 IDE-31：ReleaseFilter.ServerID（「这一台机器参与过的发布」）。
//
// 为什么需要独立字段：范围字段 ServerIDs 是 any-of（调用者的可见性交集），单机查询
// 是 exact。把单机塞进 ServerIDs 会让「一台范围外机器的发布」因为同时打到了范围内
// 另一台而被命中，等于告诉调用者这台看不到的机器参与过这次发布（越权读）。

// seedReleaseOnServers 落库一条发布 + 指定目标服务器（状态用 pending），
// created_at 显式指定以构造稳定顺序。
func seedReleaseOnServers(t *testing.T, st *Store, releaseID string, serverIDs []string, createdAt int64) {
	t.Helper()
	rel := &Release{
		ID:               releaseID,
		AppID:            "app-" + releaseID,
		TemplateID:       "tpl-" + releaseID,
		Version:          "1.0.0",
		TemplateSnapshot: "{}",
		Status:           ReleaseStatusPending,
		CreatedAt:        createdAt,
		Concurrency:      4,
	}
	runs := make([]ReleaseRun, 0, len(serverIDs))
	for i, serverID := range serverIDs {
		runs = append(runs, ReleaseRun{
			ID:        fmt.Sprintf("%s-run-%02d", releaseID, i),
			ReleaseID: releaseID,
			ServerID:  serverID,
			Status:    ReleaseStatusPending,
		})
	}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", releaseID, err)
	}
}

// TestListReleasesFiltersByServerID 覆盖 ServerID 的 exact 语义与组合能力。
func TestListReleasesFiltersByServerID(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	base := NowMS()

	// 多机发布会把同一发布挂到多台机器上：按任意一台过滤都必须能取到它，
	// 且 EXIST 不会把同一条发布复制成多行（JOIN 的坑）。
	seedReleaseOnServers(t, st, "rel-multi", []string{"srv-a", "srv-b", "srv-c"}, base)
	// 只打到 srv-a 的更早发布。
	seedReleaseOnServers(t, st, "rel-a-only", []string{"srv-a"}, base-1000)
	// 只打到 srv-b，更新：按 srv-a 查询时不能出现（否则就是「不过滤」）。
	seedReleaseOnServers(t, st, "rel-b-new", []string{"srv-b"}, base+1000)

	got, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-a", Limit: 50})
	if err != nil {
		t.Fatalf("按单服务器查询失败: %v", err)
	}
	want := []string{"rel-multi", "rel-a-only"}
	if len(got) != len(want) {
		t.Fatalf("srv-a 期望 %d 条，实际 %v", len(want), releaseIDs(got))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("第 %d 条期望 %s，实际 %v", i, id, releaseIDs(got))
		}
	}

	// 多机发布的另外两台同样命中同一发布（且只命中一次：EXISTS 不改行粒度）。
	for _, serverID := range []string{"srv-b", "srv-c"} {
		rels, err := st.ListReleases(ctx, ReleaseFilter{ServerID: serverID, Limit: 50})
		if err != nil {
			t.Fatalf("按 %s 查询失败: %v", serverID, err)
		}
		if len(rels) == 0 {
			t.Fatalf("%s 应至少命中 rel-multi，实际 %v", serverID, releaseIDs(rels))
		}
		if serverID == "srv-c" && rels[0].ID != "rel-multi" {
			t.Fatalf("srv-c 只参与过 rel-multi，实际 %v", releaseIDs(rels))
		}
		count := 0
		for _, rel := range rels {
			if rel.ID == "rel-multi" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s 查询里 rel-multi 出现 %d 次（EXISTS 应保持一条发布一行）", serverID, count)
		}
	}

	// 从未参与发布的服务器：空列表，不是错误、也不是不过滤。
	none, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-never", Limit: 50})
	if err != nil {
		t.Fatalf("无发布服务器不应报错: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("无发布服务器应返回空列表，实际 %v", releaseIDs(none))
	}

	// 与范围（any-of）取交集：范围里有 srv-a 且单机条件也是 srv-a → 命中；
	// 范围里有 srv-a 但单机条件是 srv-b → srv-b 那条命中（它自身也在范围内）；
	// 单机条件是范围外的 srv-c、范围只有 srv-a → **空**（不能因为发布同时打到
	// srv-a 就把 srv-c 的情况返回出去）。
	both, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-a", ServerIDs: []string{"srv-a"}, Limit: 50})
	if err != nil {
		t.Fatalf("单服务器 + 范围查询失败: %v", err)
	}
	if len(both) != 2 || both[0].ID != "rel-multi" || both[1].ID != "rel-a-only" {
		t.Fatalf("交集期望 [rel-multi rel-a-only]，实际 %v", releaseIDs(both))
	}
	leaked, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-c", ServerIDs: []string{"srv-a"}, Limit: 50})
	if err != nil {
		t.Fatalf("范围外单服务器查询失败: %v", err)
	}
	// 两个条件都是「这条发布上的存在性判断」，所以是**合取**而不是「范围把单机条件收窄」：
	// rel-multi 同时打到 srv-a 与 srv-c，于是两个 EXISTS 都成立。
	//
	// 这个语义**不能**用来越权保密：库层没有办法表达「srv-c 是否在我的范围里」。
	// 因此 handler 必须在查库之前就把范围外的 server_id 收窄成空集（见
	// internal/api/api_releases_server_filter_test.go 的 TestListReleasesServerIDOutOfScope）；
	// 一旦把逐行保密的责任推给这条 SQL，范围外机器的参与情况就会随「它是否还打了
	// 别的可见机器」而时隐时现。本断言把这一层写死，改 SQL 时不会稀里糊涂地改掉它。
	if len(leaked) != 1 || leaked[0].ID != "rel-multi" {
		t.Fatalf("单机条件与范围条件应各自独立求解，期望 [rel-multi]，实际 %v", releaseIDs(leaked))
	}

	// 组合 app_id / status：单机过滤必须与它们同时生效。
	relApp := &Release{
		ID: "rel-app", AppID: "app-x", TemplateID: "tpl", Version: "2.0.0",
		TemplateSnapshot: "{}", Status: ReleaseStatusSuccess, CreatedAt: base - 2000, Concurrency: 1,
	}
	if err := st.CreateRelease(ctx, relApp, []ReleaseRun{{
		ID: "rel-app-run", ReleaseID: "rel-app", ServerID: "srv-a", Status: ReleaseStatusSuccess,
	}}); err != nil {
		t.Fatalf("创建发布 rel-app 失败: %v", err)
	}
	combo, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-a", AppID: "app-x", Status: ReleaseStatusSuccess, Limit: 50})
	if err != nil {
		t.Fatalf("组合筛选失败: %v", err)
	}
	if len(combo) != 1 || combo[0].ID != "rel-app" {
		t.Fatalf("组合筛选期望 [rel-app]，实际 %v", releaseIDs(combo))
	}
	// 同一台机器、同一应用，但状态不匹配 → 空。
	comboMiss, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-a", AppID: "app-x", Status: ReleaseStatusFailed, Limit: 50})
	if err != nil {
		t.Fatalf("组合筛选失败: %v", err)
	}
	if len(comboMiss) != 0 {
		t.Fatalf("状态不匹配时应为空，实际 %v", releaseIDs(comboMiss))
	}
}

// TestListReleasesServerIDPaginatesInSQL 固化「单机过滤 + 分页」：LIMIT/OFFSET 必须
// 作用在过滤之后的集合上，逐页读到末尾无空页、无重复、无遗漏。
func TestListReleasesServerIDPaginatesInSQL(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	base := NowMS()

	// srv-page 有 7 条，srv-other 有 6 条且时间上交错——如果 LIMIT 排在过滤之前，
	// 页里会混进别人的发布、页数也会对不上。
	const mine = 7
	wantAll := make([]string, 0, mine)
	for i := 0; i < mine; i++ {
		id := fmt.Sprintf("rel-mine-%02d", i)
		wantAll = append(wantAll, id)
		seedReleaseOnServers(t, st, id, []string{"srv-page"}, base-int64(i)*2000)
		seedReleaseOnServers(t, st, fmt.Sprintf("rel-other-%02d", i), []string{"srv-other"}, base-int64(i)*2000-1000)
	}

	got := make([]string, 0, mine)
	for offset := 0; offset < mine; offset += 3 {
		page, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-page", Limit: 4, Offset: offset})
		if err != nil {
			t.Fatalf("单机分页查询 offset=%d 失败: %v", offset, err)
		}
		limit := 3
		if len(page) < limit {
			limit = len(page)
		}
		if limit == 0 && offset < mine {
			t.Fatalf("offset=%d 返回空页（分页没有作用在过滤后的集合上）", offset)
		}
		for _, rel := range page[:limit] {
			got = append(got, rel.ID)
		}
	}
	if len(got) != mine {
		t.Fatalf("逐页合计期望 %d 条，实际 %d 条: %v", mine, len(got), got)
	}
	for i := range wantAll {
		if got[i] != wantAll[i] {
			t.Fatalf("第 %d 条期望 %s，实际 %s（全量 %v）", i, wantAll[i], got[i], got)
		}
	}

	// 超出总数：空页，不是错误，也不回退到第一页。
	beyond, err := st.ListReleases(ctx, ReleaseFilter{ServerID: "srv-page", Limit: 4, Offset: mine})
	if err != nil {
		t.Fatalf("offset 超出总数不应报错: %v", err)
	}
	if len(beyond) != 0 {
		t.Fatalf("offset 超出总数应返回空页，实际 %v", releaseIDs(beyond))
	}
}
