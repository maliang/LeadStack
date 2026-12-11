package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/maliang/leadstack/internal/store"
)

// 本文件覆盖 IDE-30（数据库备份执行历史）的后端验收：
// 写入点（手动/定时/失败）、文件被保留策略清理后历史仍在、游标分页读到末尾、
// 范围校验、以及「历史写失败不改变备份结论」的 best-effort 约定。

const testDatabaseBackupPassword = "dbpass-for-tests"

// seedDatabaseBackupConfigForRuns 直接落库一条备份配置（加密口令由 testEnv 的 cipher 生成）。
func seedDatabaseBackupConfigForRuns(t *testing.T, env *testEnv, serverID, configID string) {
	t.Helper()
	enc, err := env.cipher.Encrypt([]byte(testDatabaseBackupPassword))
	if err != nil {
		t.Fatalf("加密测试口令失败: %v", err)
	}
	now := store.NowMS()
	cfg := &store.DatabaseBackupConfig{
		ID: configID, ServerID: serverID, Databases: []string{"app"},
		Host: "127.0.0.1", Port: 3306, Username: "backup", PasswordEnc: enc,
		IntervalHours: 24, Retention: 7, Enabled: true,
		NextRunAt: now + 3600_000, CreatedAt: now, UpdatedAt: now,
	}
	if err := env.st.UpsertDatabaseBackupConfig(context.Background(), cfg); err != nil {
		t.Fatalf("落库备份配置失败: %v", err)
	}
}

// databaseBackupRunsResponse 是 GET .../runs 的响应（分页形态：data + page）。
type databaseBackupRunsResponse struct {
	Data []databaseBackupRunPayload `json:"data"`
	Page pageMeta                   `json:"page"`
}

// listBackupRuns 请求历史列表并返回解析后的响应。
func listBackupRuns(t *testing.T, env *testEnv, jwt, serverID, configID, query string) (int, databaseBackupRunsResponse) {
	t.Helper()
	status, raw := env.request(http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/database-backups/%s/runs%s", serverID, configID, query), jwt, nil)
	if status != http.StatusOK {
		return status, databaseBackupRunsResponse{}
	}
	var out databaseBackupRunsResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析历史响应失败: %v body=%s", err, raw)
	}
	return status, out
}

// TestDatabaseBackupRunsRecordManualAndScheduled 覆盖验收第 1 条：
// 手动 1 次成功 + 定时 7 次其中 1 次失败 → 历史 8 条，字段齐全。
func TestDatabaseBackupRunsRecordManualAndScheduled(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "backup-runs-1", "host": "10.44.0.1", "mode": "agent"})
	seedDatabaseBackupConfigForRuns(t, env, srv.ID, "cfg-runs-1")

	// 手动执行一次（走 HTTP，确认写入点真的挂在 run 路由上）。
	env.api.remoteExec = &fakeRemoteExecutor{stdout: "-- dump\n", exitCode: 0}
	status, raw := env.request(http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/database-backups/%s/run", srv.ID, "cfg-runs-1"), admin, nil)
	if status != http.StatusOK {
		t.Fatalf("手动执行期望 200，实际 %d（body=%s）", status, raw)
	}

	// 定时执行 7 次，其中第 5 次失败（非零退出码）。
	cfg, err := env.st.GetDatabaseBackupConfig(ctx, "cfg-runs-1")
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	for i := 0; i < 7; i++ {
		if i == 4 {
			env.api.remoteExec = &fakeRemoteExecutor{exitCode: 1, stderr: "Access denied for user 'backup'"}
		} else {
			env.api.remoteExec = &fakeRemoteExecutor{stdout: "-- dump\n", exitCode: 0}
		}
		if _, err := env.api.executeDatabaseBackup(ctx, cfg, store.DatabaseBackupTriggerScheduled); err != nil && i != 4 {
			t.Fatalf("第 %d 次定时备份失败: %v", i+1, err)
		}
	}

	status, out := listBackupRuns(t, env, admin, srv.ID, "cfg-runs-1", "?limit=20")
	if status != http.StatusOK {
		t.Fatalf("历史列表期望 200，实际 %d", status)
	}
	if len(out.Data) != 8 {
		t.Fatalf("历史期望 8 条，实际 %d", len(out.Data))
	}
	if out.Page.HasMore {
		t.Fatalf("8 条历史在 limit=20 下不应有下一页: %+v", out.Page)
	}
	var manual, scheduled, failed int
	for _, run := range out.Data {
		switch run.Trigger {
		case store.DatabaseBackupTriggerManual:
			manual++
		case store.DatabaseBackupTriggerScheduled:
			scheduled++
		default:
			t.Fatalf("触发方式取值不合法: %q", run.Trigger)
		}
		if run.Result == store.DatabaseBackupResultFailed {
			failed++
			if run.Error == nil || *run.Error == "" {
				t.Fatalf("失败条目必须带失败原因: %+v", run)
			}
		} else if run.Result != store.DatabaseBackupResultSuccess {
			t.Fatalf("结果取值不合法: %q", run.Result)
		}
		if run.FinishedAt == nil || run.DurationMS == nil {
			t.Fatalf("已完成条目必须有结束时间与耗时: %+v", run)
		}
		if run.Result == store.DatabaseBackupResultSuccess {
			if run.FileName == nil || *run.FileName == "" {
				t.Fatalf("成功条目必须有文件名: %+v", run)
			}
			if len(run.Files) != 1 || !run.Files[0].Available {
				t.Fatalf("成功条目的产物应可下载: %+v", run.Files)
			}
			if run.SizeBytes <= 0 || run.Files[0].SizeBytes <= 0 {
				t.Fatalf("成功条目应记录文件大小: %+v", run)
			}
		}
	}
	if manual != 1 || scheduled != 7 || failed != 1 {
		t.Fatalf("触发方式/结果统计不符：manual=%d scheduled=%d failed=%d", manual, scheduled, failed)
	}
	// 顺序：最近一次（定时）在最前。
	if out.Data[0].Trigger != store.DatabaseBackupTriggerScheduled {
		t.Fatalf("历史应按 started_at 倒序，首条为 %+v", out.Data[0])
	}
}

// TestDatabaseBackupRunsPagination100 覆盖验收第 3 条：100 条历史用 limit=20 逐页读到末尾。
func TestDatabaseBackupRunsPagination100(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "backup-runs-page", "host": "10.44.0.2", "mode": "agent"})
	seedDatabaseBackupConfigForRuns(t, env, srv.ID, "cfg-runs-page")

	base := store.NowMS() - 10_000_000
	for i := 0; i < 100; i++ {
		started := base + int64(i)*60_000
		finished := started + 900
		name := fmt.Sprintf("app-%03d.sql", i)
		run := &store.DatabaseBackupRun{
			ID: fmt.Sprintf("page-run-%03d", i), ConfigID: "cfg-runs-page", ServerID: srv.ID,
			Trigger: store.DatabaseBackupTriggerScheduled, StartedAt: started,
			FinishedAt: &finished, Result: store.DatabaseBackupResultSuccess,
			FileName: &name, SizeBytes: 512,
			Files:     []store.DatabaseBackupRunFile{{Name: name, SizeBytes: 512}},
			CreatedAt: started,
		}
		if err := env.st.CreateDatabaseBackupRun(ctx, run); err != nil {
			t.Fatalf("落库历史失败: %v", err)
		}
	}

	seen := map[string]struct{}{}
	query := "?limit=20"
	pages := 0
	for {
		status, out := listBackupRuns(t, env, admin, srv.ID, "cfg-runs-page", query)
		if status != http.StatusOK {
			t.Fatalf("第 %d 页期望 200，实际 %d", pages+1, status)
		}
		if len(out.Data) == 0 {
			t.Fatalf("第 %d 页为空，分页提前结束（已读 %d 条）", pages+1, len(seen))
		}
		for _, run := range out.Data {
			if _, dup := seen[run.ID]; dup {
				t.Fatalf("历史 %s 跨页重复", run.ID)
			}
			seen[run.ID] = struct{}{}
		}
		pages++
		if !out.Page.HasMore {
			break
		}
		if out.Page.NextCursor == "" {
			t.Fatal("has_more=true 时必须给 next_cursor")
		}
		query = "?limit=20&cursor=" + out.Page.NextCursor
		if pages > 10 {
			t.Fatal("分页未收敛，疑似游标不前进")
		}
	}
	if pages != 5 {
		t.Fatalf("期望 5 页，实际 %d 页", pages)
	}
	if len(seen) != 100 {
		t.Fatalf("期望读到 100 条，实际 %d 条", len(seen))
	}
}

// TestDatabaseBackupRunsSurviveFilePrune 覆盖验收第 2 条：文件被保留策略删除后，
// 历史条目仍在，且 API 标记该文件不可下载。
func TestDatabaseBackupRunsSurviveFilePrune(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "backup-runs-prune", "host": "10.44.0.3", "mode": "agent"})
	seedDatabaseBackupConfigForRuns(t, env, srv.ID, "cfg-runs-prune")

	// 先确认空历史是数组而不是 null，且分页形状稳定。
	status, empty := listBackupRuns(t, env, admin, srv.ID, "cfg-runs-prune", "")
	if status != http.StatusOK {
		t.Fatalf("空历史期望 200，实际 %d", status)
	}
	if empty.Data == nil || len(empty.Data) != 0 || empty.Page.HasMore {
		t.Fatalf("空历史应为 [] 且 has_more=false: %+v", empty)
	}

	env.api.remoteExec = &fakeRemoteExecutor{stdout: "-- dump\n", exitCode: 0}
	cfg, err := env.st.GetDatabaseBackupConfig(ctx, "cfg-runs-prune")
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	files, err := env.api.executeDatabaseBackup(ctx, cfg, store.DatabaseBackupTriggerManual)
	if err != nil {
		t.Fatalf("执行备份失败: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("执行备份未产出文件")
	}

	// 模拟保留策略清理：直接删磁盘文件（历史行不动）。
	dir := env.api.databaseBackupDir(srv.ID, "cfg-runs-prune")
	for _, name := range files {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatalf("删除备份文件失败: %v", err)
		}
	}

	status, out := listBackupRuns(t, env, admin, srv.ID, "cfg-runs-prune", "?limit=20")
	if status != http.StatusOK {
		t.Fatalf("历史列表期望 200，实际 %d", status)
	}
	if len(out.Data) != 1 {
		t.Fatalf("文件被清理后历史仍应有 1 条，实际 %d", len(out.Data))
	}
	run := out.Data[0]
	if run.Result != store.DatabaseBackupResultSuccess {
		t.Fatalf("历史结果不应因文件被清理而改变: %+v", run)
	}
	if len(run.Files) == 0 {
		t.Fatalf("历史应保留产物清单: %+v", run)
	}
	for _, file := range run.Files {
		if file.Available {
			t.Fatalf("文件已删除，available 应为 false: %+v", file)
		}
	}
	if run.FileName == nil || *run.FileName == "" {
		t.Fatalf("历史应保留文件名（仅下载置灰）: %+v", run)
	}
}

// TestDatabaseBackupRunsScopeOutOfServer 覆盖验收第 4 条：范围外用户拿不到历史。
func TestDatabaseBackupRunsScopeOutOfServer(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srvIn := env.createServerVia(admin, map[string]any{"name": "backup-rs-in", "host": "10.44.1.1", "mode": "agent"})
	srvOut := env.createServerVia(admin, map[string]any{"name": "backup-rs-out", "host": "10.44.1.2", "mode": "agent"})
	seedDatabaseBackupConfigForRuns(t, env, srvIn.ID, "cfg-rs-in")
	seedDatabaseBackupConfigForRuns(t, env, srvOut.ID, "cfg-rs-out")

	groupID := env.createGroupVia(admin, "备份历史范围组")
	env.setGroupMembers(admin, groupID, []string{srvIn.ID})
	roleKey := env.createRoleVia(admin, "备份历史只读", []string{"server.read"},
		map[string]any{"mode": "groups", "group_ids": []string{groupID}, "server_ids": []string{}})
	env.createUserVia(admin, "backup-rs-viewer", "{{SECRET_d9kzlq7m}}", roleKey)
	scoped := env.loginAs(t, "backup-rs-viewer", "{{SECRET_d9kzlq7m}}")

	if status, _ := listBackupRuns(t, env, scoped, srvIn.ID, "cfg-rs-in", "?limit=20"); status != http.StatusOK {
		t.Fatalf("范围内服务器历史期望 200，实际 %d", status)
	}
	// 范围外：404（不泄露存在性），口径与既有备份接口一致。
	status, raw := env.request(http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/database-backups/%s/runs", srvOut.ID, "cfg-rs-out"), scoped, nil)
	if status != http.StatusNotFound {
		t.Fatalf("范围外服务器历史期望 404，实际 %d（body=%s）", status, raw)
	}
	// 配置不属于该服务器：409，不能拿别人的配置 ID 查历史。
	status, _ = env.request(http.MethodGet,
		fmt.Sprintf("/api/v1/servers/%s/database-backups/%s/runs", srvIn.ID, "cfg-rs-out"), admin, nil)
	if status != http.StatusConflict {
		t.Fatalf("跨服务器配置期望 409，实际 %d", status)
	}
}

// TestDatabaseBackupRunsWriteFailureKeepsBackupOutcome 覆盖边界第 5 条：
// 历史写失败只记日志，不改变备份本身的成败结论。
func TestDatabaseBackupRunsWriteFailureKeepsBackupOutcome(t *testing.T) {
	env := newTestEnv(t)
	admin := env.login()
	srv := env.createServerVia(admin, map[string]any{"name": "backup-runs-besteffort", "host": "10.44.2.1", "mode": "agent"})
	seedDatabaseBackupConfigForRuns(t, env, srv.ID, "cfg-runs-be")
	env.api.remoteExec = &fakeRemoteExecutor{stdout: "-- dump\n", exitCode: 0}

	// 让历史写入必失败：把表改名（模拟历史表损坏/未迁移的部署）。
	if _, err := env.st.DB().Exec(`ALTER TABLE database_backup_runs RENAME TO database_backup_runs_offline`); err != nil {
		t.Fatalf("改名历史表失败: %v", err)
	}
	status, raw := env.request(http.MethodPost,
		fmt.Sprintf("/api/v1/servers/%s/database-backups/%s/run", srv.ID, "cfg-runs-be"), admin, nil)
	if status != http.StatusOK {
		t.Fatalf("历史写失败不应让备份失败，期望 200，实际 %d（body=%s）", status, raw)
	}
	var out struct {
		Data struct {
			Files []string `json:"files"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析执行响应失败: %v", err)
	}
	if len(out.Data.Files) == 0 {
		t.Fatalf("备份应正常产出文件: %s", raw)
	}
}
