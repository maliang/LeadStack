package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestAppServerTagsRoundTrip 覆盖 server_tags 的读回：创建 → 三条 SELECT 路径都能扫出新列。
func TestAppServerTagsRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	app := &App{
		ID: "app-tags", Name: "标签应用", Slug: "tags", CreatedAt: NowMS(),
		DeployMode: DeployModeScript, ServerTags: []string{"web", "bj"},
	}
	if err := st.CreateApp(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	assertTags := func(from string, got *App) {
		t.Helper()
		if len(got.ServerTags) != 2 || got.ServerTags[0] != "web" || got.ServerTags[1] != "bj" {
			t.Fatalf("%s 返回的 server_tags 不正确: %+v", from, got.ServerTags)
		}
	}
	got, err := st.GetApp(ctx, app.ID)
	if err != nil {
		t.Fatalf("GetApp 失败: %v", err)
	}
	assertTags("GetApp", got)
	bySlug, err := st.GetAppBySlug(ctx, app.Slug)
	if err != nil {
		t.Fatalf("GetAppBySlug 失败: %v", err)
	}
	assertTags("GetAppBySlug", bySlug)
	apps, err := st.ListApps(ctx)
	if err != nil {
		t.Fatalf("ListApps 失败: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("应返回 1 个应用，实际 %d", len(apps))
	}
	assertTags("ListApps", &apps[0])
}

// TestAppServerTagsDefaultsForLegacyRows 覆盖存量数据：迁移前的行（未写 server_tags）读回空数组而不是 nil。
func TestAppServerTagsDefaultsForLegacyRows(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	// 模拟迁移前创建的存量应用：直接插行，不指定 server_tags，走列默认值 '[]'。
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO apps (id, name, slug, created_at, deploy_mode) VALUES ('app-legacy', '存量', 'legacy', ?, 'release')`,
		NowMS()); err != nil {
		t.Fatalf("插入存量应用失败: %v", err)
	}
	for _, path := range []string{"GetApp", "GetAppBySlug", "ListApps"} {
		var tags []string
		switch path {
		case "GetApp":
			app, err := st.GetApp(ctx, "app-legacy")
			if err != nil {
				t.Fatalf("GetApp 失败: %v", err)
			}
			tags = app.ServerTags
		case "GetAppBySlug":
			app, err := st.GetAppBySlug(ctx, "legacy")
			if err != nil {
				t.Fatalf("GetAppBySlug 失败: %v", err)
			}
			tags = app.ServerTags
		case "ListApps":
			apps, err := st.ListApps(ctx)
			if err != nil {
				t.Fatalf("ListApps 失败: %v", err)
			}
			if len(apps) != 1 {
				t.Fatalf("应返回 1 个应用，实际 %d", len(apps))
			}
			tags = apps[0].ServerTags
		}
		if tags == nil {
			t.Fatalf("%s 对存量应用返回 nil，应为空切片（JSON 里必须是 []）", path)
		}
		if len(tags) != 0 {
			t.Fatalf("%s 对存量应用返回 %+v，应为空数组", path, tags)
		}
	}
}

// TestAppServerTagsToleratesBadJSON 覆盖脏数据：server_tags 不是合法 JSON 时按空数组处理，不报错。
func TestAppServerTagsToleratesBadJSON(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	app := &App{ID: "app-bad", Name: "脏数据", Slug: "bad", CreatedAt: NowMS()}
	if err := st.CreateApp(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE apps SET server_tags = '{"broken"' WHERE id = ?`, app.ID); err != nil {
		t.Fatalf("写入脏数据失败: %v", err)
	}
	got, err := st.GetApp(ctx, app.ID)
	if err != nil {
		t.Fatalf("脏数据不应导致读取失败: %v", err)
	}
	if got.ServerTags == nil || len(got.ServerTags) != 0 {
		t.Fatalf("脏数据应按空数组处理，实际 %+v", got.ServerTags)
	}
}

// TestUpdateAppServerTags 覆盖 PATCH 语义：nil 不改、空切片清空、非空整体覆盖。
func TestUpdateAppServerTags(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	app := &App{ID: "app-upd", Name: "更新", Slug: "upd", CreatedAt: NowMS()}
	if err := st.CreateApp(ctx, app); err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}
	tags := []string{"web"}
	updated, err := st.UpdateApp(ctx, app.ID, nil, nil, nil, &tags)
	if err != nil {
		t.Fatalf("更新标签失败: %v", err)
	}
	if len(updated.ServerTags) != 1 || updated.ServerTags[0] != "web" {
		t.Fatalf("标签未写回: %+v", updated.ServerTags)
	}
	// nil = 不改
	updated, err = st.UpdateApp(ctx, app.ID, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("空 PATCH 失败: %v", err)
	}
	if len(updated.ServerTags) != 1 {
		t.Fatalf("nil 不应改动标签，实际 %+v", updated.ServerTags)
	}
	// 空切片 = 清空绑定
	empty := []string{}
	updated, err = st.UpdateApp(ctx, app.ID, nil, nil, nil, &empty)
	if err != nil {
		t.Fatalf("清空标签失败: %v", err)
	}
	if len(updated.ServerTags) != 0 {
		t.Fatalf("清空后应为空数组，实际 %+v", updated.ServerTags)
	}
	// 不存在的应用仍返回 ErrNotFound
	if _, err := st.UpdateApp(ctx, "ghost", nil, nil, nil, &tags); !errors.Is(err, ErrNotFound) {
		t.Fatalf("更新不存在的应用应返回 ErrNotFound，实际 %v", err)
	}
}

// TestMigration0020Repeatable 覆盖完成判据「迁移可正向应用，重复执行不报错」：
// 已迁移的库再次执行 Migrate 应当无操作且不报错。
func TestMigration0020Repeatable(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("重复执行迁移不应报错: %v", err)
	}
	var ddl string
	if err := st.DB().QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'apps'`).Scan(&ddl); err != nil {
		t.Fatalf("读取 apps 表结构失败: %v", err)
	}
	if !strings.Contains(ddl, "server_tags") {
		t.Fatalf("apps 表缺少 server_tags 列: %s", ddl)
	}
	// 默认值为 '[]'：不指定该列的插入也应得到合法空数组。
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO apps (id, name, slug, created_at) VALUES ('app-def', '默认', 'def', ?)`, NowMS()); err != nil {
		t.Fatalf("插入默认应用失败: %v", err)
	}
	var raw string
	if err := st.DB().QueryRowContext(ctx, `SELECT server_tags FROM apps WHERE id = 'app-def'`).Scan(&raw); err != nil {
		t.Fatalf("读取默认值失败: %v", err)
	}
	if raw != "[]" {
		t.Fatalf("server_tags 默认值应为 []，实际 %q", raw)
	}
}
