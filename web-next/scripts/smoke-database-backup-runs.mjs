#!/usr/bin/env node
/**
 * 备份执行历史数据层冒烟（IDE-53）。
 *
 * 不起服务、不连后端、不需要浏览器：用 fetch 桩喂「后端真实形状」的响应
 * （字段照抄 internal/api/handlers_database_backups.go 的 databaseBackupRunPayload 与
 * audit.go 的 pageMeta），断言四件事：
 *   1. 第一页拿到 20 条 + next_cursor，limit / cursor 真的进了 query；
 *   2. 归一化：duration_ms 后端没给时按起止时间补算，执行中为 null，files[].available 透传；
 *   3. 历史接口 4xx / 5xx reject 成 ApiError（带 status / code / requestId）；
 *   4. 历史接口失败不牵连并行的配置列表请求（「仅该区失败」）。
 *
 * 用法：node scripts/smoke-database-backup-runs.mjs
 */
import { existsSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

// 让 Node 像 Vite/TS 那样解析无后缀的 `./x` 相对导入（api.ts → ../i18n、./toast）。
registerHooks({
  resolve(specifier, context, nextResolve) {
    try {
      return nextResolve(specifier, context)
    } catch (error) {
      if (context.parentURL && specifier.startsWith('.') && !/\.[cm]?[jt]sx?$/.test(specifier)) {
        for (const candidate of [`${specifier}.ts`, `${specifier}/index.ts`]) {
          const url = new URL(candidate, context.parentURL)
          if (existsSync(fileURLToPath(url))) return { url: url.href, shortCircuit: true }
        }
      }
      throw error
    }
  },
})

const WEB_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const { api, ApiError } = await import(resolve(WEB_ROOT, 'src/lib/api.ts'))

let failures = 0
const check = (name, ok, detail = '') => {
  if (ok) {
    console.log(`✔ ${name}`)
    return
  }
  failures += 1
  console.error(`✖ ${name}${detail ? ` —— ${detail}` : ''}`)
}

// ---- fetch 桩：按路径分发，记录可断言的 URL ----
const calls = []
const store = new Map([['leadstack.token', 'stub-token']])
globalThis.localStorage = {
  getItem: (key) => store.get(key) ?? null,
  setItem: (key, value) => store.set(key, String(value)),
  removeItem: (key) => store.delete(key),
}

const jsonResponse = (body, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const runPayload = (index, overrides = {}) => ({
  id: `run-${index}`,
  config_id: 'cfg-1',
  server_id: 'srv-1',
  trigger: index % 2 === 0 ? 'scheduled' : 'manual',
  started_at: 1_700_000_000_000 + index * 60_000,
  finished_at: 1_700_000_000_000 + index * 60_000 + 9_000,
  // duration_ms 刻意留空：验证前端补算分支
  result: 'success',
  file_name: `srv-1-all-${index}.sql.gz`,
  size_bytes: 1024 * (index + 1),
  files: [{ name: `srv-1-all-${index}.sql.gz`, size_bytes: 1024 * (index + 1), available: index !== 0 }],
  error: null,
  created_at: 1_700_000_000_000 + index * 60_000,
  ...overrides,
})

const handlers = {
  '/api/v1/servers/srv-1/database-backups/cfg-1/runs': {
    status: 200,
    body: { data: Array.from({ length: 20 }, (_, i) => runPayload(i)), page: { next_cursor: 'offset-20', has_more: true } },
  },
  '/api/v1/servers/srv-1/database-backups': {
    status: 200,
    body: { data: [{ id: 'cfg-1', databases: ['app'], enabled: true }] },
  },
}

let failRunsWith = null
globalThis.fetch = async (url) => {
  const url_ = String(url)
  calls.push(url_)
  // 匹配用去掉 query 的路径，断言用的 url 保留完整形式（能查 limit/cursor）。
  const path = url_.replace(/^https?:\/\/[^/]+/, '').split('?')[0]
  if (failRunsWith && path === '/api/v1/servers/srv-1/database-backups/cfg-1/runs') {
    return jsonResponse(failRunsWith.body, failRunsWith.status)
  }
  const handler = handlers[path]
  if (!handler) return jsonResponse({ error: { code: 'not_found', message: 'no stub' } }, 404)
  return jsonResponse(handler.body, handler.status)
}

// ---- 1. 第一页：20 条 + next_cursor ----
const page = await api.databaseBackupRuns('srv-1', 'cfg-1', { limit: 20 })
const runsUrl = calls.at(-1) ?? ''
check('第一页返回 20 条', page.items.length === 20, `实际 ${page.items.length}`)
check('page.next_cursor 透传', page.page?.next_cursor === 'offset-20', String(page.page?.next_cursor))
check('page.has_more 为 true', page.page?.has_more === true)
check('limit=20 进了 query', runsUrl.includes('limit=20'), runsUrl)
check('路径与后端口径一致', runsUrl.includes('/api/v1/servers/srv-1/database-backups/cfg-1/runs'), runsUrl)

// ---- 2. 归一化语义 ----
const first = page.items[0]
check('duration_ms 缺失时按起止补算', first.duration_ms === 9_000, String(first.duration_ms))
check('files[].available 透传（已清理=false）', first.files[0]?.available === false)
check('files[].available 透传（仍存在=true）', page.items[1].files[0]?.available === true)
check('error/file_name 为 null 时归一为 null', first.error === null)
check('trigger / result 原样保留', first.trigger === 'scheduled' && first.result === 'success')

const running = await (async () => {
  handlers['/api/v1/servers/srv-1/database-backups/cfg-1/runs'].body.data[0] = runPayload(0, {
    result: 'running',
    finished_at: null,
    file_name: null,
    files: [],
    error: null,
  })
  return api.databaseBackupRuns('srv-1', 'cfg-1', { limit: 20 })
})()
check('执行中：finished_at / duration_ms 为 null', running.items[0].finished_at === null && running.items[0].duration_ms === null)
check('执行中：files 空数组而不是 undefined', Array.isArray(running.items[0].files) && running.items[0].files.length === 0)
handlers['/api/v1/servers/srv-1/database-backups/cfg-1/runs'].body.data[0] = runPayload(0)

// ---- 3. cursor 透传 ----
await api.databaseBackupRuns('srv-1', 'cfg-1', { limit: 20, cursor: 'offset-20' })
check('cursor 进了 query', (calls.at(-1) ?? '').includes('cursor=offset-20'), calls.at(-1) ?? '')

// ---- 4. 错误隔离：历史 409/500 只 reject 自己那条 Promise ----
for (const [status, code] of [
  [409, 'conflict'],
  [500, 'internal'],
]) {
  failRunsWith = { status, body: { error: { code, message: 'boom', request_id: `req-${status}` } } }
  const [historyResult, configsResult] = await Promise.allSettled([
    api.databaseBackupRuns('srv-1', 'cfg-1', { limit: 20 }),
    api.databaseBackupConfigs('srv-1'),
  ])
  const error = historyResult.status === 'rejected' ? historyResult.reason : null
  check(`${status}：历史请求 reject 成 ApiError`, error instanceof ApiError, String(error))
  check(`${status}：ApiError.status / code 可识别`, error?.status === status && error?.code === code, `${error?.status}/${error?.code}`)
  check(`${status}：requestId 带上（便于报障）`, error?.requestId === `req-${status}`, String(error?.requestId))
  check(`${status}：并行配置列表请求不受影响`, configsResult.status === 'fulfilled', String(configsResult.reason))
  failRunsWith = null
}

if (failures > 0) {
  console.error(`\n✖ 备份执行历史数据层冒烟失败 ${failures} 项`)
  process.exit(1)
}
console.log('\n✔ 备份执行历史数据层冒烟通过（分页 / 归一化 / 错误隔离）')
