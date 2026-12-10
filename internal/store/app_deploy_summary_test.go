package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

// ------------------------------------------------ 计数驱动（测试专用） ------------------------------------------------

// countedDriverName 是计数包装驱动的注册名，只在本文件的测试里使用。
const countedDriverName = "sqlite-counted-test"

var (
	countedDriverOnce atomic.Bool
	// countedCalls 是计数驱动写入的全局计数器。驱动只能按名字全局注册一次，
	// 因此计数器也全局共享；本包不使用 t.Parallel，取基线前重置即可。
	countedCalls atomic.Int64
)

// countingDriver 包装 SQLite 驱动，统计经过它的语句条数。
//
// 为什么需要：N+1 这类缺陷在功能测试里完全看不出来（结果都对，只是查询放大），
// 只能靠「查询条数不随数据量增长」来钉住。这里选择在驱动层计数，不改生产代码。
type countingDriver struct {
	inner driver.Driver
	calls *atomic.Int64
}

func (d *countingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, calls: d.calls}, nil
}

type countingConn struct {
	driver.Conn
	calls *atomic.Int64
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	c.calls.Add(1)
	return c.Conn.Prepare(query)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.calls.Add(1)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return pc.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.calls.Add(1)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.calls.Add(1)
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// newCountedStore 返回一个统计语句条数的 Store（迁移也计入，因此调用方读完基线再重置）。
func newCountedStore(t *testing.T) (*Store, *atomic.Int64) {
	t.Helper()
	if countedDriverOnce.CompareAndSwap(false, true) {
		sql.Register(countedDriverName, &countingDriver{inner: &sqlite.Driver{}, calls: &countedCalls})
	}
	path := filepath.Join(t.TempDir(), "leadstack.db")
	dsn, err := buildDSN(path)
	if err != nil {
		t.Fatalf("构造 DSN 失败: %v", err)
	}
	db, err := sql.Open(countedDriverName, dsn)
	if err != nil {
		t.Fatalf("打开计数数据库失败: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	st := &Store{db: db, path: path}
	t.Cleanup(func() { _ = db.Close() })
	countedCalls.Store(0)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	countedCalls.Store(0)
	return st, &countedCalls
}

// TestAppListDeployStatsQueriesStayConstant 钉住「应用列表不得 N+1」。
//
// 应用列表的统计字段走三条批量查询：ListApps（应用本体）+ ListAppDeploySummaries
// （发布数、最新发布各一条）+ ListServerTagRefs（服务器标签一条）。这里断言
// 1 个应用与 20 个应用执行完全相同的语句条数，任何「按行查一遍」的退化都会让它失败。
func TestAppListDeployStatsQueriesStayConstant(t *testing.T) {
	st, calls := newCountedStore(t)
	ctx := context.Background()
	for _, tag := range []string{`["web"]`, `["db"]`, `[]`} {
		srv := &Server{ID: "srv-" + tag, Name: "srv", Host: "10.70.0.1", Port: 22, Mode: ModeAgent, TagsJSON: tag, CreatedAt: NowMS()}
		if err := st.CreateServer(ctx, srv); err != nil {
			t.Fatalf("创建服务器失败: %v", err)
		}
	}

	runList := func() int64 {
		before := calls.Load()
		apps, err := st.ListApps(ctx)
		if err != nil {
			t.Fatalf("ListApps 失败: %v", err)
		}
		if _, err := st.ListAppDeploySummaries(ctx, appIDsOf(apps)); err != nil {
			t.Fatalf("ListAppDeploySummaries 失败: %v", err)
		}
		if _, err := st.ListServerTagRefs(ctx, nil); err != nil {
			t.Fatalf("ListServerTagRefs 失败: %v", err)
		}
		return calls.Load() - before
	}

	var base int64
	for i := 0; i < 20; i++ {
		app := &App{
			ID: fmt.Sprintf("app-%02d", i), Name: fmt.Sprintf("应用 %02d", i), Slug: fmt.Sprintf("app-%02d", i),
			CreatedAt: NowMS(), DeployMode: DeployModeScript,
		}
		if i%2 == 0 {
			app.ServerTags = []string{"web"}
		}
		if err := st.CreateApp(ctx, app); err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
		if i == 0 {
			base = runList()
			if base == 0 {
				t.Fatalf("未统计到任何语句，计数驱动未生效")
			}
		}
	}
	got := runList()
	if got != base {
		t.Fatalf("列表查询条数随应用数量增长：1 个应用 %d 条，20 个应用 %d 条", base, got)
	}
}

// TestListAppDeploySummariesBatches 覆盖批量摘要的正确性：无发布、单条、多条时都取最新一条。
func TestListAppDeploySummariesBatches(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	now := NowMS()
	for _, app := range []*App{
		{ID: "app-none", Name: "无发布", Slug: "none", CreatedAt: now, DeployMode: DeployModeScript},
		{ID: "app-many", Name: "多次发布", Slug: "many", CreatedAt: now, DeployMode: DeployModeScript},
	} {
		if err := st.CreateApp(ctx, app); err != nil {
			t.Fatalf("创建应用失败: %v", err)
		}
	}
	seed := func(id, appID, version, status string, createdAt int64) {
		rel := &Release{
			ID: id, AppID: appID, TemplateID: "tpl", Version: version, TemplateSnapshot: "{}",
			Status: status, CreatedAt: createdAt, Concurrency: 1,
		}
		if err := st.CreateRelease(ctx, rel, []ReleaseRun{{
			ID: id + "-run", ReleaseID: id, ServerID: "srv-1", Status: status,
		}}); err != nil {
			t.Fatalf("创建发布失败: %v", err)
		}
	}
	seed("rel-old", "app-many", "1.0.0", ReleaseStatusSuccess, now-3000)
	seed("rel-new", "app-many", "1.1.0", ReleaseStatusFailed, now-1000)

	got, err := st.ListAppDeploySummaries(ctx, []string{"app-none", "app-many", "app-missing", "app-many"})
	if err != nil {
		t.Fatalf("ListAppDeploySummaries 失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("应返回 3 个应用的摘要（去重后），实际 %d", len(got))
	}
	if s := got["app-none"]; s.ReleaseCount != 0 || s.LastRelease != nil {
		t.Fatalf("无发布的应用应为 0 条 + nil 最新发布，实际 %+v", s)
	}
	if s := got["app-missing"]; s.ReleaseCount != 0 || s.LastRelease != nil {
		t.Fatalf("不存在的应用应为零值，实际 %+v", s)
	}
	many := got["app-many"]
	if many.ReleaseCount != 2 {
		t.Fatalf("app-many 应有 2 条发布，实际 %d", many.ReleaseCount)
	}
	if many.LastRelease == nil || many.LastRelease.ID != "rel-new" || many.LastRelease.Version != "1.1.0" {
		t.Fatalf("app-many 的最新发布应为 rel-new(v1.1.0)，实际 %+v", many.LastRelease)
	}
	if many.LastRelease.Status != ReleaseStatusFailed {
		t.Fatalf("最新发布状态应为 failed，实际 %q", many.LastRelease.Status)
	}
}

// TestListServerTagRefsScope 覆盖范围语义：nil = 全量、空切片 = 空集、非空 = 只返回范围内。
func TestListServerTagRefsScope(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"srv-in", "srv-out"} {
		srv := &Server{ID: id, Name: id, Host: "10.71.0.1", Port: 22, Mode: ModeAgent, TagsJSON: `["web"]`, CreatedAt: NowMS()}
		if err := st.CreateServer(ctx, srv); err != nil {
			t.Fatalf("创建服务器失败: %v", err)
		}
	}
	all, err := st.ListServerTagRefs(ctx, nil)
	if err != nil {
		t.Fatalf("全量查询失败: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("全局范围应返回 2 台，实际 %d", len(all))
	}
	none, err := st.ListServerTagRefs(ctx, []string{})
	if err != nil {
		t.Fatalf("空范围查询失败: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("空范围应返回 0 台，实际 %d", len(none))
	}
	scoped, err := st.ListServerTagRefs(ctx, []string{"srv-in"})
	if err != nil {
		t.Fatalf("范围查询失败: %v", err)
	}
	if len(scoped) != 1 || scoped[0].ID != "srv-in" || scoped[0].TagsJSON != `["web"]` {
		t.Fatalf("范围查询应只返回 srv-in，实际 %+v", scoped)
	}
}

// appIDsOf 取出应用 ID（与 API 列表调用同一形状）。
func appIDsOf(apps []App) []string {
	ids := make([]string, 0, len(apps))
	for _, app := range apps {
		ids = append(ids, app.ID)
	}
	return ids
}
