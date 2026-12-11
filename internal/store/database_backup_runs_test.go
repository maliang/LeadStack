package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedDatabaseBackupConfig 直接落库一条备份配置（历史用例不关心加密/执行路径）。
func seedDatabaseBackupConfig(t *testing.T, st *Store, id, serverID string) {
	t.Helper()
	now := NowMS()
	cfg := &DatabaseBackupConfig{
		ID: id, ServerID: serverID, Databases: []string{"app"}, Host: "127.0.0.1", Port: 3306,
		Username: "backup", PasswordEnc: []byte("cipher"), IntervalHours: 24, Retention: 7,
		Enabled: true, NextRunAt: now + 3600_000, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.UpsertDatabaseBackupConfig(context.Background(), cfg); err != nil {
		t.Fatalf("落库备份配置 %s 失败: %v", id, err)
	}
}

// seedDatabaseBackupRuns 批量落 n 条成功历史（started_at 递增，用于分页断言）。
func seedDatabaseBackupRuns(t *testing.T, st *Store, configID, serverID string, n int) {
	t.Helper()
	ctx := context.Background()
	base := int64(1_700_000_000_000)
	for i := 0; i < n; i++ {
		started := base + int64(i)*60_000
		finished := started + 1_500
		name := fmt.Sprintf("app-%03d.sql", i)
		run := &DatabaseBackupRun{
			ID:        fmt.Sprintf("run-%03d", i),
			ConfigID:  configID,
			ServerID:  serverID,
			Trigger:   DatabaseBackupTriggerScheduled,
			StartedAt: started,
			Result:    DatabaseBackupResultRunning,
			CreatedAt: started,
		}
		if err := st.CreateDatabaseBackupRun(ctx, run); err != nil {
			t.Fatalf("落库历史 %s 失败: %v", run.ID, err)
		}
		updated := *run
		updated.FinishedAt = &finished
		updated.Result = DatabaseBackupResultSuccess
		updated.FileName = &name
		updated.SizeBytes = 4096
		updated.Files = []DatabaseBackupRunFile{{Name: name, SizeBytes: 4096}}
		if err := st.FinishDatabaseBackupRun(ctx, &updated); err != nil {
			t.Fatalf("回写历史 %s 失败: %v", run.ID, err)
		}
	}
}

// TestDatabaseBackupRunsCreateFinish 覆盖「执行中 → 成功」的回写与字段还原。
func TestDatabaseBackupRunsCreateFinish(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seedDatabaseBackupConfig(t, st, "cfg-1", "srv-1")

	started := NowMS()
	run := &DatabaseBackupRun{
		ID: "run-1", ConfigID: "cfg-1", ServerID: "srv-1", Trigger: DatabaseBackupTriggerManual,
		StartedAt: started, Result: DatabaseBackupResultRunning, CreatedAt: started,
	}
	if err := st.CreateDatabaseBackupRun(ctx, run); err != nil {
		t.Fatalf("创建历史失败: %v", err)
	}
	got, err := st.ListDatabaseBackupRuns(ctx, DatabaseBackupRunFilter{ConfigID: "cfg-1"})
	if err != nil {
		t.Fatalf("查询历史失败: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("历史上限期望 1 条，实际 %d", len(got))
	}
	if got[0].Result != DatabaseBackupResultRunning || got[0].FinishedAt != nil || got[0].Error != nil {
		t.Fatalf("执行中的历史字段不符: %+v", got[0])
	}
	if got[0].Files == nil {
		t.Fatal("执行中的历史产物清单应为空数组而不是 nil")
	}

	finished := started + 2_000
	name := "app-20260101-000000.sql"
	updated := *run
	updated.FinishedAt = &finished
	updated.Result = DatabaseBackupResultSuccess
	updated.FileName = &name
	updated.SizeBytes = 1024
	updated.Files = []DatabaseBackupRunFile{{Name: name, SizeBytes: 1024}}
	if err := st.FinishDatabaseBackupRun(ctx, &updated); err != nil {
		t.Fatalf("回写历史失败: %v", err)
	}
	got, err = st.ListDatabaseBackupRuns(ctx, DatabaseBackupRunFilter{ConfigID: "cfg-1"})
	if err != nil {
		t.Fatalf("查询历史失败: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("回写后历史条数期望 1，实际 %d", len(got))
	}
	item := got[0]
	if item.Result != DatabaseBackupResultSuccess || item.FinishedAt == nil || *item.FinishedAt != finished {
		t.Fatalf("回写后结果字段不符: %+v", item)
	}
	if item.FileName == nil || *item.FileName != name || item.SizeBytes != 1024 {
		t.Fatalf("回写后文件字段不符: %+v", item)
	}
	if len(item.Files) != 1 || item.Files[0].Name != name || item.Files[0].SizeBytes != 1024 {
		t.Fatalf("回写后产物清单不符: %+v", item.Files)
	}
}

// TestDatabaseBackupRunsPaginationReadsToEnd 覆盖验收第 3 条：100 条历史逐页读到末尾，
// 无重复、无遗漏，且顺序恒为 started_at DESC。
func TestDatabaseBackupRunsPaginationReadsToEnd(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seedDatabaseBackupConfig(t, st, "cfg-page", "srv-page")
	seedDatabaseBackupRuns(t, st, "cfg-page", "srv-page", 100)

	const pageSize = 20
	seen := make(map[string]struct{}, 100)
	pages := 0
	offset := 0
	var lastStarted int64
	for {
		runs, err := st.ListDatabaseBackupRuns(ctx, DatabaseBackupRunFilter{
			ConfigID: "cfg-page", Limit: pageSize + 1, Offset: offset,
		})
		if err != nil {
			t.Fatalf("查询第 %d 页失败: %v", pages+1, err)
		}
		hasMore := len(runs) > pageSize
		if hasMore {
			runs = runs[:pageSize]
		}
		if len(runs) == 0 {
			t.Fatalf("第 %d 页为空，分页提前结束（已读 %d 条）", pages+1, len(seen))
		}
		for _, run := range runs {
			if _, dup := seen[run.ID]; dup {
				t.Fatalf("历史 %s 跨页重复", run.ID)
			}
			seen[run.ID] = struct{}{}
			if lastStarted != 0 && run.StartedAt > lastStarted {
				t.Fatalf("顺序错误：%s 的 started_at %d 应不大于上一条 %d", run.ID, run.StartedAt, lastStarted)
			}
			lastStarted = run.StartedAt
		}
		pages++
		offset += len(runs)
		if !hasMore {
			break
		}
	}
	if pages != 5 {
		t.Fatalf("期望 5 页，实际 %d 页", pages)
	}
	if len(seen) != 100 {
		t.Fatalf("期望读到 100 条，实际 %d 条", len(seen))
	}
}

// TestDatabaseBackupRunsSurviveConfigDelete 覆盖「永久保留」：删除备份配置不删历史。
func TestDatabaseBackupRunsSurviveConfigDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seedDatabaseBackupConfig(t, st, "cfg-del", "srv-del")
	seedDatabaseBackupRuns(t, st, "cfg-del", "srv-del", 3)

	if err := st.DeleteDatabaseBackupConfig(ctx, "cfg-del"); err != nil {
		t.Fatalf("删除配置失败: %v", err)
	}
	runs, err := st.ListDatabaseBackupRuns(ctx, DatabaseBackupRunFilter{ConfigID: "cfg-del"})
	if err != nil {
		t.Fatalf("查询历史失败: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("删除配置后历史期望仍为 3 条，实际 %d", len(runs))
	}
}

// TestDatabaseBackupRunsRejectIncomplete 覆盖写入校验：缺 config_id / trigger 直接报错。
func TestDatabaseBackupRunsRejectIncomplete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	cases := []struct {
		name string
		run  *DatabaseBackupRun
	}{
		{name: "空记录", run: nil},
		{name: "缺配置", run: &DatabaseBackupRun{ID: "x", ServerID: "s", Trigger: DatabaseBackupTriggerManual}},
		{name: "缺触发方式", run: &DatabaseBackupRun{ID: "x", ConfigID: "c", ServerID: "s"}},
	}
	for _, tc := range cases {
		if err := st.CreateDatabaseBackupRun(ctx, tc.run); err == nil {
			t.Fatalf("%s: 期望报错，实际成功", tc.name)
		}
	}
	if err := st.FinishDatabaseBackupRun(ctx, &DatabaseBackupRun{}); err == nil {
		t.Fatal("回写空记录期望报错，实际成功")
	}
	if err := st.FinishDatabaseBackupRun(ctx, &DatabaseBackupRun{ID: "missing", Result: DatabaseBackupResultSuccess}); err == nil {
		t.Fatal("回写不存在的记录期望 ErrNotFound，实际成功")
	} else if err != ErrNotFound {
		t.Fatalf("回写不存在的记录期望 ErrNotFound，实际 %v", err)
	}
}

// databaseBackupRunsRollbackSQL 是本次迁移的回滚语句（与 0022 注释中的清单一致）。
//
// 仓库的迁移机制只有 up：回滚能力靠「迁移脚本本身幂等 + 明确记录 down 语句」保证，
// 本用例把注释里的 down 真的执行一遍，避免清单与表结构漂移。
var databaseBackupRunsRollbackSQL = []string{
	`DROP INDEX IF EXISTS idx_database_backup_runs_config`,
	`DROP INDEX IF EXISTS idx_database_backup_runs_server`,
	`DROP TABLE IF EXISTS database_backup_runs`,
}

// migrationSQLByName 返回指定迁移文件的 SQL 内容。
func migrationSQLByName(t *testing.T, name string) string {
	t.Helper()
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("读取内嵌迁移失败: %v", err)
	}
	for _, m := range migrations {
		if m.name == name {
			return m.sql
		}
	}
	t.Fatalf("未找到迁移 %s", name)
	return ""
}

// tableExists 判断表是否存在。
func tableExists(t *testing.T, st *Store, name string) bool {
	t.Helper()
	var n int
	err := st.DB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	if err != nil {
		t.Fatalf("检查表 %s 失败: %v", name, err)
	}
	return n > 0
}

// TestDatabaseBackupRunsMigrationRollback 覆盖验收第 5 条：迁移在空库与已有库上均可执行、
// 并可回滚（回滚后再应用一次仍然可用）。
func TestDatabaseBackupRunsMigrationRollback(t *testing.T) {
	const migrationName = "0022_database_backup_runs.sql"
	st := newTestStore(t)
	ctx := context.Background()

	if !tableExists(t, st, "database_backup_runs") {
		t.Fatal("迁移后 database_backup_runs 应存在")
	}
	// 空库回滚：表与索引都可移除，历史读写随之失效但不会破坏其他表。
	for _, stmt := range databaseBackupRunsRollbackSQL {
		if _, err := st.DB().Exec(stmt); err != nil {
			t.Fatalf("执行回滚语句 %q 失败: %v", stmt, err)
		}
	}
	if tableExists(t, st, "database_backup_runs") {
		t.Fatal("回滚后 database_backup_runs 不应存在")
	}
	if !tableExists(t, st, "database_backup_configs") {
		t.Fatal("回滚不应影响 database_backup_configs")
	}

	// 已有库再应用：模拟升级（版本号已登记的情况下重新执行迁移脚本仍然幂等）。
	if _, err := st.DB().Exec(migrationSQLByName(t, migrationName)); err != nil {
		t.Fatalf("重新应用迁移失败: %v", err)
	}
	if !tableExists(t, st, "database_backup_runs") {
		t.Fatal("重新应用迁移后 database_backup_runs 应存在")
	}
	seedDatabaseBackupConfig(t, st, "cfg-after", "srv-after")
	seedDatabaseBackupRuns(t, st, "cfg-after", "srv-after", 1)
	if runs, err := st.ListDatabaseBackupRuns(ctx, DatabaseBackupRunFilter{ConfigID: "cfg-after"}); err != nil || len(runs) != 1 {
		t.Fatalf("回滚并重建后历史读写应可用，got=%d err=%v", len(runs), err)
	}

	// 迁移脚本幂等：再执行一次不报错。
	if _, err := st.DB().Exec(migrationSQLByName(t, migrationName)); err != nil {
		t.Fatalf("迁移脚本应可重复执行: %v", err)
	}
}

// TestDatabaseBackupRunsMigrationAppliesToExistingDB 覆盖「已有库」路径：
// 版本号被移除（模拟旧库升级）后 Migrate 会重新应用 0022。
func TestDatabaseBackupRunsMigrationAppliesToExistingDB(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	for _, stmt := range databaseBackupRunsRollbackSQL {
		if _, err := st.DB().Exec(stmt); err != nil {
			t.Fatalf("回滚失败: %v", err)
		}
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 22`); err != nil {
		t.Fatalf("移除迁移版本失败: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("已有库升级迁移失败: %v", err)
	}
	if !tableExists(t, st, "database_backup_runs") {
		t.Fatal("升级后 database_backup_runs 应存在")
	}
}

// TestDatabaseBackupRunsMigrationFileEmbedded 确认迁移文件确实被打包（漏提交文件会让
// 部署后的库缺表，而本地 go test 仍可能通过）。
func TestDatabaseBackupRunsMigrationFileEmbedded(t *testing.T) {
	if _, err := os.Stat(filepath.Join("migrations", "0022_database_backup_runs.sql")); err != nil {
		t.Fatalf("迁移文件应在 migrations 目录: %v", err)
	}
	content := migrationSQLByName(t, "0022_database_backup_runs.sql")
	for _, want := range []string{"database_backup_runs", "files_json", `"trigger"`} {
		if !strings.Contains(content, want) {
			t.Fatalf("迁移内容缺少 %q", want)
		}
	}
}

// TestMaxSchemaVersionMatchesHighestMigration 守护「版本常量不再手抄」这件事：
// 新增迁移后 MaxSchemaVersion 必须自动跟上最高版本号。
func TestMaxSchemaVersionMatchesHighestMigration(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("读取内嵌迁移失败: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("内嵌迁移为空")
	}
	highest := migrations[len(migrations)-1].version
	if got := MaxSchemaVersion(); got != highest {
		t.Fatalf("MaxSchemaVersion 期望 %d，实际 %d", highest, got)
	}
}
