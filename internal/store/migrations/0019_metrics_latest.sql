-- 0019_metrics_latest.sql — 最新指标物化表。
-- 列表页与状态轮询只需要每台服务器每个指标的最新值；从 metrics_samples
-- 现算 GROUP BY + MAX(ts) 在样本量大时会随历史数据线性变慢。
CREATE TABLE IF NOT EXISTS metrics_latest(
  server_id TEXT NOT NULL,
  metric    TEXT NOT NULL,
  ts        INTEGER NOT NULL,
  value     REAL NOT NULL,
  PRIMARY KEY (server_id, metric)
) WITHOUT ROWID;

-- 一次性回填历史数据；后续由 InsertSamples 在同一写事务内维护。
INSERT OR REPLACE INTO metrics_latest (server_id, metric, ts, value)
SELECT m.server_id, m.metric, m.ts, m.value
  FROM metrics_samples m
  JOIN (
    SELECT server_id, metric, MAX(ts) AS max_ts
      FROM metrics_samples
     GROUP BY server_id, metric
  ) latest
    ON latest.server_id = m.server_id
   AND latest.metric = m.metric
   AND latest.max_ts = m.ts;

-- 分组列表的成员计数与范围解析按 group_id 过滤；补齐反向索引。
CREATE INDEX IF NOT EXISTS idx_server_group_members_group ON server_group_members (group_id);
