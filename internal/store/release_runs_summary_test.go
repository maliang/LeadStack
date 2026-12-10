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

// seedSummaryServer 直接落库一台服务器（名称用于断言目标服务器摘要）。
func seedSummaryServer(t *testing.T, st *Store, id, name string) {
	t.Helper()
	srv := &Server{ID: id, Name: name, Host: "10.80.0.1", Port: 22, Mode: ModeAgent, TagsJSON: `[]`, CreatedAt: NowMS()}
	if err := st.CreateServer(context.Background(), srv); err != nil {
		t.Fatalf("创建服务器 %s 失败: %v", id, err)
	}
}

// seedSummaryRelease 直接落库一条发布与其 runs（不经过编排器，只用于读路径断言）。
func seedSummaryRelease(t *testing.T, st *Store, releaseID string, createdAt int64, runs []ReleaseRun) {
	t.Helper()
	rel := &Release{
		ID: releaseID, AppID: "app-" + releaseID, TemplateID: "tpl", Version: "1.0.0",
		TemplateSnapshot: "{}", Status: ReleaseStatusRunning, CreatedAt: createdAt, Concurrency: 1,
	}
	for i := range runs {
		runs[i].ReleaseID = releaseID
		if runs[i].ID == "" {
			runs[i].ID = fmt.Sprintf("%s-run-%02d", releaseID, i)
		}
	}
	if err := st.CreateRelease(context.Background(), rel, runs); err != nil {
		t.Fatalf("创建发布 %s 失败: %v", releaseID, err)
	}
}

// TestSummarizeReleaseRunsFourStates 覆盖四态口径：取消态单独计数、合计恒等于目标数。
//
// 复现点：列表原先没有 runs，前端按 runs 计数 → 恒 0/0/0；即便补上 runs，若把
// canceled 并进 active，三段加总仍然对不上目标台数（IDE-28 验收第 1 条）。
func TestSummarizeReleaseRunsFourStates(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	statuses := []string{
		ReleaseStatusSuccess, ReleaseStatusSuccess, ReleaseStatusSuccess,
		ReleaseStatusFailed, ReleaseStatusCanceled,
	}
	runs := make([]ReleaseRun, 0, len(statuses))
	for i, status := range statuses {
		id := fmt.Sprintf("srv-%02d", i+1)
		seedSummaryServer(t, st, id, "机器 "+id)
		runs = append(runs, ReleaseRun{ServerID: id, Status: status})
	}
	seedSummaryRelease(t, st, "rel-five", NowMS(), runs)

	got, err := st.SummarizeReleaseRuns(ctx, []string{"rel-five"}, 3)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	agg := got["rel-five"]
	if agg.Summary != (ReleaseRunsSummary{Success: 3, Failed: 1, Active: 0, Canceled: 1, Total: 5}) {
		t.Fatalf("四态计数应为 3/1/0/1/5，实际 %+v", agg.Summary)
	}
	if agg.TargetCount != 5 {
		t.Fatalf("target_count 应为 5，实际 %d", agg.TargetCount)
	}
	if len(agg.Targets) != 3 {
		t.Fatalf("targets 只应回前 3 台，实际 %d 条", len(agg.Targets))
	}
	// 按 server_id 稳定排序：前 3 台必须是 srv-01/02/03，与 runs 的插入顺序无关。
	for i, target := range agg.Targets {
		want := fmt.Sprintf("srv-%02d", i+1)
		if target.ServerID != want {
			t.Fatalf("第 %d 个目标应为 %s（server_id 升序），实际 %s", i+1, want, target.ServerID)
		}
		if target.ServerName != "机器 "+want {
			t.Fatalf("目标 %s 的服务器名应为「机器 %s」，实际 %q", want, want, target.ServerName)
		}
	}
	if agg.Targets[0].Status != ReleaseStatusSuccess || agg.Targets[1].Status != ReleaseStatusSuccess {
		t.Fatalf("目标状态应来自 release_runs，实际 %+v", agg.Targets)
	}

	// 重复 ID 只统计一次（列表可能拼出重复 ID，不能把计数翻倍）
	dup, err := st.SummarizeReleaseRuns(ctx, []string{"rel-five", "rel-five"}, 3)
	if err != nil {
		t.Fatalf("重复 ID 聚合失败: %v", err)
	}
	if dup["rel-five"].Summary.Total != 5 {
		t.Fatalf("重复 ID 不应重复计数，实际 %+v", dup["rel-five"].Summary)
	}
}

// TestSummarizeReleaseRunsPendingCountsAsActive 覆盖「刚创建的发布」：
// runs 全是 pending 时必须显示 0/0/5/0/5，而不是全 0（全 0 会被前端读成「没有目标」）。
func TestSummarizeReleaseRunsPendingCountsAsActive(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	runs := make([]ReleaseRun, 0, 5)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("srv-p%d", i)
		seedSummaryServer(t, st, id, "机器 "+id)
		runs = append(runs, ReleaseRun{ServerID: id, Status: ReleaseStatusPending})
	}
	seedSummaryRelease(t, st, "rel-pending", NowMS(), runs)

	got, err := st.SummarizeReleaseRuns(ctx, []string{"rel-pending"}, 3)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	if want := (ReleaseRunsSummary{Active: 5, Total: 5}); got["rel-pending"].Summary != want {
		t.Fatalf("pending 应计入 active（0/0/5/0/5），实际 %+v", got["rel-pending"].Summary)
	}

	// running 同样算进行中
	seedSummaryRelease(t, st, "rel-running", NowMS(), []ReleaseRun{
		{ServerID: "srv-p0", Status: ReleaseStatusRunning},
		{ServerID: "srv-p1", Status: ReleaseStatusSuccess},
	})
	got, err = st.SummarizeReleaseRuns(ctx, []string{"rel-running"}, 3)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	if want := (ReleaseRunsSummary{Success: 1, Active: 1, Total: 2}); got["rel-running"].Summary != want {
		t.Fatalf("running 应计入 active（1/0/1/0/2），实际 %+v", got["rel-running"].Summary)
	}
}

// TestSummarizeReleaseRunsPreviewCapAndMissingServer 覆盖 targets 的边界：
// 8 台只回 3 条名称但 target_count=8；服务器已被删除（runs 里的 server_id 没有对应
// servers 行）时 server_name 是空串而不是省略字段。
func TestSummarizeReleaseRunsPreviewCapAndMissingServer(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	runs := make([]ReleaseRun, 0, 8)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("srv-c%d", i)
		// 第 3 台（srv-c2）故意不落库：模拟服务器已被删除但 runs 仍在。
		if i != 2 {
			seedSummaryServer(t, st, id, "机器 "+id)
		}
		runs = append(runs, ReleaseRun{ServerID: id, Status: ReleaseStatusSuccess})
	}
	seedSummaryRelease(t, st, "rel-eight", NowMS(), runs)

	got, err := st.SummarizeReleaseRuns(ctx, []string{"rel-eight"}, 3)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	agg := got["rel-eight"]
	if agg.TargetCount != 8 {
		t.Fatalf("target_count 应为 8，实际 %d", agg.TargetCount)
	}
	if len(agg.Targets) != 3 {
		t.Fatalf("只应回前 3 台名称，实际 %d 条", len(agg.Targets))
	}
	if agg.Targets[2].ServerID != "srv-c2" || agg.Targets[2].ServerName != "" {
		t.Fatalf("服务器已删除时应回空串名称（由前端用 ID 兜底），实际 %+v", agg.Targets[2])
	}
	if agg.Summary.Total != 8 || agg.Summary.Success != 8 {
		t.Fatalf("删除服务器不影响计数，实际 %+v", agg.Summary)
	}

	// 不存在的发布：条目仍在（零值），调用方无需判存在。
	got, err = st.SummarizeReleaseRuns(ctx, []string{"rel-missing"}, 3)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	missing, ok := got["rel-missing"]
	if !ok {
		t.Fatalf("不存在的发布也应有一个零值条目")
	}
	if missing.Summary.Total != 0 || missing.TargetCount != 0 || len(missing.Targets) != 0 {
		t.Fatalf("不存在的发布应为零值，实际 %+v", missing)
	}

	// previewLimit ≤ 0：只统计不回名称（服务器维度列表等场景可用）。
	got, err = st.SummarizeReleaseRuns(ctx, []string{"rel-eight"}, 0)
	if err != nil {
		t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
	}
	if got["rel-eight"].TargetCount != 8 || len(got["rel-eight"].Targets) != 0 {
		t.Fatalf("previewLimit=0 时只应计数，实际 %+v", got["rel-eight"])
	}
}

// TestReleaseListAggregatesQueriesStayConstant 钉住「列表聚合不得 N+1」。
//
// 列表路径只有 ListReleases（1 条）+ SummarizeReleaseRuns（2 条）三条语句；
// 无论是 1 条还是 20 条发布，都必须完全相同。任何「按发布查一遍 runs」的退化都会失败。
func TestReleaseListAggregatesQueriesStayConstant(t *testing.T) {
	st, calls := newReleaseCountedStore(t)
	ctx := context.Background()
	seedSummaryServer(t, st, "srv-agg", "机器")

	runList := func() int64 {
		before := calls.Load()
		rels, err := st.ListReleases(ctx, ReleaseFilter{Limit: releaseListMaxProbe})
		if err != nil {
			t.Fatalf("ListReleases 失败: %v", err)
		}
		ids := make([]string, 0, len(rels))
		for _, rel := range rels {
			ids = append(ids, rel.ID)
		}
		if _, err := st.SummarizeReleaseRuns(ctx, ids, 3); err != nil {
			t.Fatalf("SummarizeReleaseRuns 失败: %v", err)
		}
		return calls.Load() - before
	}

	var base int64
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("rel-agg-%02d", i)
		seedSummaryRelease(t, st, id, NowMS()+int64(i), []ReleaseRun{
			{ServerID: "srv-agg", Status: ReleaseStatusSuccess},
		})
		if i == 0 {
			base = runList()
			if base == 0 {
				t.Fatalf("未统计到任何语句，计数驱动未生效")
			}
		}
	}
	got := runList()
	if got != base {
		t.Fatalf("列表聚合查询条数随发布数量增长：1 条发布 %d 条语句，20 条发布 %d 条", base, got)
	}
}

// ---------------------------------------------- 语句计数（本文件专用） ----------------------------------------------

// 为什么单独再实现一个计数驱动，而不是复用应用列表那套：本单（IDE-28）只碰发布读路径，
// 需要在**不含其它未合并分支**的基线上独立可测，避免测试互相定义同一个符号而无法合并。
// 驱动只能按名字全局注册一次，因此这里用独立的名字与独立的计数器。

const releaseCountDriverName = "sqlite-counted-releases-test"

var (
	releaseCountDriverOnce atomic.Bool
	releaseCountCalls      atomic.Int64
)

type releaseCountingDriver struct {
	inner driver.Driver
	calls *atomic.Int64
}

func (d *releaseCountingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &releaseCountingConn{Conn: conn, calls: d.calls}, nil
}

// releaseCountingConn 统计经过驱动的语句条数（Prepare 与 *Context 直连都算）。
type releaseCountingConn struct {
	driver.Conn
	calls *atomic.Int64
}

func (c *releaseCountingConn) Prepare(query string) (driver.Stmt, error) {
	c.calls.Add(1)
	return c.Conn.Prepare(query)
}

func (c *releaseCountingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.calls.Add(1)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return pc.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *releaseCountingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.calls.Add(1)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func (c *releaseCountingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.calls.Add(1)
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// newReleaseCountedStore 打开迁移完成的临时库，并把语句计数器归零交给调用方。
func newReleaseCountedStore(t *testing.T) (*Store, *atomic.Int64) {
	t.Helper()
	if releaseCountDriverOnce.CompareAndSwap(false, true) {
		sql.Register(releaseCountDriverName, &releaseCountingDriver{inner: &sqlite.Driver{}, calls: &releaseCountCalls})
	}
	path := filepath.Join(t.TempDir(), "leadstack.db")
	dsn, err := buildDSN(path)
	if err != nil {
		t.Fatalf("构造 DSN 失败: %v", err)
	}
	db, err := sql.Open(releaseCountDriverName, dsn)
	if err != nil {
		t.Fatalf("打开计数数据库失败: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	st := &Store{db: db, path: path}
	t.Cleanup(func() { _ = db.Close() })
	releaseCountCalls.Store(0)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("执行迁移失败: %v", err)
	}
	releaseCountCalls.Store(0)
	return st, &releaseCountCalls
}

// releaseListMaxProbe 是本测试里取列表用的上限（足够覆盖 20 条种子数据）。
const releaseListMaxProbe = 100
