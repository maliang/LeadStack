-- 0020_healthcheck_probe.sql — 健康检查的探测位置（服务器地址 / 本机回环 / 自定义主机）。
--
-- healthcheck_probe      探测位置，server（默认）/ loopback / custom。
--                        server = 用服务器接入地址探测（与迁移前完全一致）；
--                        loopback = 在目标机上探测 127.0.0.1；
--                        custom   = 在目标机上探测 healthcheck_probe_host。
-- healthcheck_probe_host 仅 custom 有效：主机名 / IPv4 / IPv6（IPv6 用方括号）。
--                        只存主机，端口仍由 healthcheck_port（为空回退 site_port）决定；
--                        协议、路径、端口一律不接受，校验在 API 层。
--
-- 旧数据默认 server：迁移前已存在的应用读回后探测地址与行为不变。
-- 迁移由 schema_migrations 记录版本、单个事务执行，重复执行不会发生；
-- 极端情况下手工重放会在事务内因列已存在而报错并整条回滚，既有数据不受影响。
ALTER TABLE apps ADD COLUMN healthcheck_probe TEXT NOT NULL DEFAULT 'server';
ALTER TABLE apps ADD COLUMN healthcheck_probe_host TEXT;
