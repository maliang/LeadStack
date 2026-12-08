-- 0020_app_server_tags.sql — 应用绑定「发布目标服务器标签」（IDE-13）。
-- 语义：JSON 字符串数组；空数组 = 未绑定 = 发布范围为全部服务器（存量应用零行为变更）。
-- 多标签为 OR：目标服务器持任一标签即匹配（口径与 GET /servers?tag= 一致）。
-- 标签不是新实体：候选值仍是 servers.tags 里已存在的标签，本期不做归一化与自动补全。
ALTER TABLE apps ADD COLUMN server_tags TEXT NOT NULL DEFAULT '[]';
