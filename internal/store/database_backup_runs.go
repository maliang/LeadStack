package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// 数据库备份执行历史的取值（与 0022_database_backup_runs.sql 的注释保持一致）。
const (
	// DatabaseBackupResultRunning 表示执行中（行已落库、结果未回写）。
	DatabaseBackupResultRunning = "running"
	// DatabaseBackupResultSuccess 表示本次执行成功。
	DatabaseBackupResultSuccess = "success"
	// DatabaseBackupResultFailed 表示本次执行失败（error 必填）。
	DatabaseBackupResultFailed = "failed"

	// DatabaseBackupTriggerManual 表示手动执行。
	DatabaseBackupTriggerManual = "manual"
	// DatabaseBackupTriggerScheduled 表示定时调度。
	DatabaseBackupTriggerScheduled = "scheduled"

	// databaseBackupRunPageDefault 是历史列表的默认页大小。
	databaseBackupRunPageDefault = 20
)

// databaseBackupRunColumns 是全部读路径共用的列清单。
//
// "trigger" 是 SQLite 保留字：这里已带双引号，调用方拼接时不要再自行加引号或改序，
// 否则 scanDatabaseBackupRun 的扫描顺序会错位。
const databaseBackupRunColumns = `id, config_id, server_id, "trigger", started_at, finished_at,
	result, file_name, size_bytes, files_json, error, created_at`

// DatabaseBackupRunFile 是一次执行产出的单个备份文件。
//
// 是否还能下载**不**落库：磁盘文件可能被保留策略清理或人工删除，落库的布尔值会过期，
// 读取时 stat 才算准（见 api 侧 payload 的 available）。
type DatabaseBackupRunFile struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
}

// DatabaseBackupRun 是一行数据库备份执行历史（永久保留）。
type DatabaseBackupRun struct {
	ID         string                  `json:"id"`
	ConfigID   string                  `json:"config_id"`
	ServerID   string                  `json:"server_id"`
	Trigger    string                  `json:"trigger"`
	StartedAt  int64                   `json:"started_at"`
	FinishedAt *int64                  `json:"finished_at"`
	Result     string                  `json:"result"`
	FileName   *string                 `json:"file_name"`
	SizeBytes  int64                   `json:"size_bytes"`
	Files      []DatabaseBackupRunFile `json:"files"`
	Error      *string                 `json:"error"`
	CreatedAt  int64                   `json:"created_at"`
}

// DatabaseBackupRunFilter 是历史列表的查询条件（游标分页由 offset 承载）。
type DatabaseBackupRunFilter struct {
	ConfigID string
	Limit    int
	Offset   int
}

// CreateDatabaseBackupRun 落一条执行历史，初始 result 通常是 running。
func (s *Store) CreateDatabaseBackupRun(ctx context.Context, run *DatabaseBackupRun) error {
	if run == nil {
		return errors.New("创建数据库备份历史: 记录为空")
	}
	if run.ConfigID == "" || run.ServerID == "" {
		return errors.New("创建数据库备份历史: config_id / server_id 不能为空")
	}
	if run.Trigger == "" {
		return errors.New("创建数据库备份历史: trigger 不能为空")
	}
	files, err := marshalDatabaseBackupRunFiles(run.Files)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO database_backup_runs (`+databaseBackupRunColumns+`)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		run.ID, run.ConfigID, run.ServerID, run.Trigger, run.StartedAt, nullableIntValue(run.FinishedAt),
		run.Result, nullableStr(run.FileName), run.SizeBytes, files, nullableStr(run.Error), run.CreatedAt)
	if err != nil {
		return fmt.Errorf("创建数据库备份历史: %w", err)
	}
	return nil
}

// FinishDatabaseBackupRun 用执行结果回写一条历史（按 ID 更新，不新增行）。
//
// 不复用 Upsert：历史是「一次执行一行」，插入与回写语义不同，用 UPSERT 会让调用方
// 误以为可以拿它改触发方式或起止时间。
func (s *Store) FinishDatabaseBackupRun(ctx context.Context, run *DatabaseBackupRun) error {
	if run == nil || run.ID == "" {
		return errors.New("回写数据库备份历史: 记录或 ID 为空")
	}
	if run.Result == "" {
		return errors.New("回写数据库备份历史: result 不能为空")
	}
	files, err := marshalDatabaseBackupRunFiles(run.Files)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE database_backup_runs
		    SET finished_at = ?, result = ?, file_name = ?, size_bytes = ?, files_json = ?, error = ?
		  WHERE id = ?`,
		nullableIntValue(run.FinishedAt), run.Result, nullableStr(run.FileName), run.SizeBytes,
		files, nullableStr(run.Error), run.ID)
	if err != nil {
		return fmt.Errorf("回写数据库备份历史: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDatabaseBackupRuns 按配置倒序取一页历史。
//
// 排序固定为 started_at DESC, id DESC：started_at 同毫秒的多条记录也需要稳定顺序，
// 否则 offset 游标翻页会重复或遗漏。
func (s *Store) ListDatabaseBackupRuns(ctx context.Context, filter DatabaseBackupRunFilter) ([]DatabaseBackupRun, error) {
	if filter.ConfigID == "" {
		return nil, errors.New("查询数据库备份历史: config_id 不能为空")
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = databaseBackupRunPageDefault
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+databaseBackupRunColumns+`
		   FROM database_backup_runs
		  WHERE config_id = ?
		  ORDER BY started_at DESC, id DESC
		  LIMIT ? OFFSET ?`, filter.ConfigID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("查询数据库备份历史: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]DatabaseBackupRun, 0, limit)
	for rows.Next() {
		run, serr := scanDatabaseBackupRun(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, *run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历数据库备份历史: %w", err)
	}
	return out, nil
}

// scanDatabaseBackupRun 扫描一行历史（列顺序必须与 databaseBackupRunColumns 一致）。
func scanDatabaseBackupRun(row interface{ Scan(...any) error }) (*DatabaseBackupRun, error) {
	var (
		run      DatabaseBackupRun
		finished sql.NullInt64
		fileName sql.NullString
		errorMsg sql.NullString
		filesRaw string
	)
	if err := row.Scan(&run.ID, &run.ConfigID, &run.ServerID, &run.Trigger, &run.StartedAt,
		&finished, &run.Result, &fileName, &run.SizeBytes, &filesRaw, &errorMsg, &run.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("扫描数据库备份历史: %w", err)
	}
	run.FinishedAt = intPtr(finished)
	run.FileName = strPtr(fileName)
	run.Error = strPtr(errorMsg)
	run.Files = []DatabaseBackupRunFile{}
	// 产物清单是附加信息：解析失败降级为空数组，绝不让一条坏历史拖垮整页。
	if filesRaw != "" {
		var files []DatabaseBackupRunFile
		if err := json.Unmarshal([]byte(filesRaw), &files); err == nil && files != nil {
			run.Files = files
		}
	}
	return &run, nil
}

// marshalDatabaseBackupRunFiles 把产物清单编码成 JSON（nil 编码为 []，避免落 NULL）。
func marshalDatabaseBackupRunFiles(files []DatabaseBackupRunFile) (string, error) {
	if files == nil {
		return "[]", nil
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return "", fmt.Errorf("编码数据库备份产物清单: %w", err)
	}
	return string(raw), nil
}
