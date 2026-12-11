-- 数据库备份执行历史（IDE-30）。
--
-- 为什么需要独立表：0017 只在配置行上留了 last_run_at / last_error，文件列表读的是
-- 「磁盘上现在还在的文件」。保留策略一清理，既看不出何时备份过，也看不出失败过。
--
-- 保留策略：**永久保留**（已确认）。磁盘上的备份文件被保留策略清理时，这里的历史行
-- 不删——可下载性在读取时 stat 磁盘得出（见 database_backup_runs.go、api 的 payload），
-- 因此保留策略清理和人工删除都能正确反映为「文件已清理、下载置灰」。
--
-- 列语义：
--   trigger     manual（手动执行）| scheduled（定时调度）
--   result      running | success | failed
--   file_name   本次执行产出的第一个文件名（失败且无产物为 NULL），契约字段
--   size_bytes  本次执行产出的全部文件总字节数
--   files_json  全部产物的 JSON 数组 [{"name":..,"size_bytes":..}]
--               一个配置可含多个库，一次执行产出多个文件；顺序即写入顺序
--
-- 注意：trigger 是 SQLite 保留字，读写语句必须写成 "trigger"（加双引号）。
--
-- 回滚（store.TestDatabaseBackupRunsMigrationRollback 演示了完整路径）：
--   DROP INDEX IF EXISTS idx_database_backup_runs_config;
--   DROP INDEX IF EXISTS idx_database_backup_runs_server;
--   DROP TABLE IF EXISTS database_backup_runs;
CREATE TABLE IF NOT EXISTS database_backup_runs (
    id          TEXT PRIMARY KEY,
    config_id   TEXT NOT NULL,
    server_id   TEXT NOT NULL,
    "trigger"   TEXT NOT NULL,
    started_at  INTEGER NOT NULL,
    finished_at INTEGER,
    result      TEXT NOT NULL,
    file_name   TEXT,
    size_bytes  INTEGER NOT NULL DEFAULT 0,
    files_json  TEXT NOT NULL DEFAULT '[]',
    error       TEXT,
    created_at  INTEGER NOT NULL
);

-- 主查询：按配置倒序取页（游标分页按 started_at DESC, id DESC 排序）。
CREATE INDEX IF NOT EXISTS idx_database_backup_runs_config
    ON database_backup_runs(config_id, started_at DESC);

-- 备用：按服务器维度汇总/排查时不必全表扫。
CREATE INDEX IF NOT EXISTS idx_database_backup_runs_server
    ON database_backup_runs(server_id, started_at DESC);
