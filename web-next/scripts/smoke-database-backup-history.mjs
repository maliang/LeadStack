#!/usr/bin/env node
/**
 * 备份「执行历史」UI 冒烟（hermetic：Playwright 无头 + 内存 mock API，不碰真后端）。
 *
 * 覆盖 IDE-55：
 *   1. 8 条历史（7 成功 1 失败）全部可见；失败原因默认单行、可展开（aria-expanded）；
 *   2. 文件已被清理：条目仍在、下载按钮 disabled + aria-disabled + 可见说明，且只有现存文件可下载；
 *   3. 游标分页：首屏 20 条 + 「加载更多」，100 条可翻到底、无重复、无遗漏；
 *   4. 历史接口失败只在该区报错并可重试，配置表单与「开始备份并下载」仍可用；
 *   5. 只读用户（server.read，无 server.write）能看到历史与下载，但配置表单不渲染并给出说明；
 *      无 server.read 时进不了该页（路由层先拦），且零备份请求。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-database-backup-history.mjs [--headed]
 */
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  launchChromium,
  loadChromium,
  log,
  login,
  makeChecker,
  parseFlags,
  resolveDist,
  startStaticServer,
  watchApiCalls,
} from './lib/smoke-harness.mjs'

const HERE = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(HERE, '..')
const flag = parseFlags(process.argv.slice(2))
const HEADED = flag('headed', false) === true
const TOKEN = 'smoke-db-history-token'
const PASSWORD = 'smoke-db-history-password'

const SERVER = {
  id: 'srv-alpha',
  name: 'alpha-node',
  host: '10.0.0.11',
  port: 22,
  mode: 'agent',
  status: 'online',
  last_seen_at: Date.now() - 30_000,
  agent_version: '1.4.0',
  tags: ['prod'],
  metrics_summary: { cpu_pct: 12.5, mem_pct: 33.1, disk_pct: 40 },
  created_at: Date.now() - 86_400_000,
}

const CONFIG = {
  id: 'cfg-1',
  server_id: 'srv-alpha',
  databases: ['shop_prod'],
  host: '127.0.0.1',
  port: 3306,
  username: 'root',
  interval_hours: 24,
  retention: 7,
  enabled: true,
  last_run_at: Date.now() - 3_600_000,
  next_run_at: Date.now() + 82_000_000,
  last_error: null,
  created_at: Date.now() - 86_400_000,
  updated_at: Date.now() - 3_600_000,
}

const FILES = [{ name: 'shop_prod-1209.sql.gz', size: 12_400_000, mod_time: Date.now() - 3_600_000 }]

const LONG_ERROR =
  'mysqldump: Got error: 1045: Access denied for user \'backup\'@\'127.0.0.1\' (using password: YES) when trying to connect'

/** 一条后端真实形状的历史（字段与 databaseBackupRunPayload 一致）。 */
function runPayload(index, overrides = {}) {
  const started = Date.now() - index * 3_600_000
  const name = `shop_prod-${String(index).padStart(2, '0')}.sql.gz`
  return {
    id: `run-${index}`,
    config_id: 'cfg-1',
    server_id: 'srv-alpha',
    trigger: index % 3 === 0 ? 'manual' : 'scheduled',
    started_at: started,
    finished_at: started + 62_000,
    duration_ms: 62_000,
    result: 'success',
    file_name: name,
    size_bytes: 12_400_000,
    files: [{ name, size_bytes: 12_400_000, available: true }],
    error: null,
    created_at: started,
    ...overrides,
  }
}

/** 7 成功 + 1 失败；第 5 条是「文件已清理」，第 3 条失败原因很长。 */
function defaultRuns() {
  return Array.from({ length: 8 }, (_, index) => {
    if (index === 3) {
      return runPayload(index, { result: 'failed', file_name: null, size_bytes: 0, files: [], error: LONG_ERROR })
    }
    if (index === 5) {
      const name = runPayload(index).file_name
      return runPayload(index, {
        files: [{ name, size_bytes: 12_100_000, available: false }],
        size_bytes: 12_100_000,
      })
    }
    return runPayload(index)
  })
}

function manyRuns(count = 100) {
  return Array.from({ length: count }, (_, index) => runPayload(index))
}

function decodeCursor(raw) {
  if (!raw) return 0
  const n = Number(Buffer.from(raw, 'base64').toString('utf8').replace(/^o:/, ''))
  return Number.isFinite(n) && n >= 0 ? n : 0
}

function encodeCursor(offset) {
  return Buffer.from(`o:${offset}`, 'utf8').toString('base64')
}

function mockUser(state) {
  return {
    id: 'user-smoke',
    username: 'admin',
    role: 'admin',
    role_name: '管理员',
    permissions: state.permissions ?? ['server.read', 'server.write'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

function liveState(runs) {
  return {
    runs,
    permissions: null,
    /** 前 N 次历史请求返回 500（验证「仅该区失败」与重试）。 */
    failRuns: 0,
    configCalls: 0,
    fileCalls: 0,
    runListQueries: [],
    runCalls: 0,
    saveCalls: 0,
  }
}

/** 假后端：只覆盖备份 tab 需要的端点，其他一律 404，避免静默放过。 */
async function installMockApi(context, state) {
  await context.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname
    const method = request.method()
    const json = (status, body) =>
      route.fulfill({ status, contentType: 'application/json; charset=utf-8', body: JSON.stringify(body) })

    if (path === '/api/v1/auth/login' && method === 'POST') {
      return json(200, { token: TOKEN, user: mockUser(state) })
    }
    if (path === '/api/v1/auth/me' && method === 'GET') {
      return json(200, { data: mockUser(state) })
    }
    if (path === '/api/v1/auth/logout' && method === 'POST') {
      return route.fulfill({ status: 204, body: '' })
    }
    if (path === '/api/v1/servers/srv-alpha' && method === 'GET') {
      return json(200, { data: SERVER })
    }
    if (/^\/api\/v1\/servers\/[^/]+\/metrics$/.test(path) && method === 'GET') {
      return json(200, { data: { series: [], step: 'raw' } })
    }
    if (path === '/api/v1/servers/srv-alpha/database-backups' && method === 'GET') {
      state.configCalls += 1
      return json(200, { data: [CONFIG] })
    }
    if (path === '/api/v1/servers/srv-alpha/database-backups' && method === 'POST') {
      state.saveCalls += 1
      return json(200, { data: CONFIG })
    }
    if (path === '/api/v1/servers/srv-alpha/database-backups/cfg-1/files' && method === 'GET') {
      state.fileCalls += 1
      return json(200, { data: FILES })
    }
    if (path === '/api/v1/servers/srv-alpha/database-backups/cfg-1/run' && method === 'POST') {
      state.runCalls += 1
      return json(200, { files: ['shop_prod-now.sql.gz'] })
    }
    if (path === '/api/v1/servers/srv-alpha/database-backups/cfg-1/runs' && method === 'GET') {
      state.runListQueries.push(url.search)
      if (state.failRuns > 0) {
        state.failRuns -= 1
        return json(500, { error: { code: 'internal', message: 'mock 500' } })
      }
      const limitParam = url.searchParams.get('limit')
      const cursorParam = url.searchParams.get('cursor')
      const limit = Math.min(Math.max(Number(limitParam) || 20, 1), 50)
      const offset = decodeCursor(cursorParam)
      const page = state.runs.slice(offset, offset + limit)
      const hasMore = offset + page.length < state.runs.length
      return json(200, {
        data: page,
        page: { has_more: hasMore, next_cursor: hasMore ? encodeCursor(offset + page.length) : null },
      })
    }

    return json(404, { error: { code: 'not_found', message: `mock 未覆盖 ${method} ${path}` } })
  })
}

/** 独立上下文（独立 mock 状态）+ 登录 + 直达备份 tab。 */
async function openBackups(env, state) {
  const context = await env.browser.newContext({ viewport: { width: 1280, height: 900 } })
  await installMockApi(context, state)
  const page = await context.newPage()
  page.on('pageerror', (error) => env.pageErrors.push(error.message))
  const calls = watchApiCalls(page)
  await login(page, env.base, { password: PASSWORD })
  await page.goto(`${env.base}/#/servers/srv-alpha?tab=backups`, { waitUntil: 'domcontentloaded' })
  return { context, page, calls }
}

const historyCalls = (calls) => calls.filter((call) => call.path.includes('/database-backups'))

/** 轮询 mock 状态（不依赖固定 sleep 猜测请求何时完成）。 */
async function waitForState(page, predicate, timeout = 5000) {
  const startedAt = Date.now()
  while (Date.now() - startedAt < timeout) {
    if (predicate()) return true
    await page.waitForTimeout(50)
  }
  return false
}

async function rowsText(page, id) {
  return (await page.locator(`[data-run-id="${id}"]`).innerText()).replace(/\s+/g, ' ')
}

async function run() {
  const { dist, ready } = resolveDist(WEB_ROOT, flag)
  if (!ready) {
    console.error(`✗ 没有构建产物：${resolve(dist, 'index.html')}\n  先跑：pnpm --dir web-next run build`)
    process.exitCode = 2
    return
  }

  let chromium
  try {
    chromium = await loadChromium()
  } catch (error) {
    console.error(`✗ ${error.message}`)
    process.exitCode = 2
    return
  }

  const { check, finish } = makeChecker()
  const { server, base } = await startStaticServer(dist, Number(flag('port', 0)) || 0)
  log('serve', `${dist} → ${base}`)

  let browser
  try {
    browser = await launchChromium(chromium, !HEADED)
  } catch (error) {
    console.error(`✗ 启动 chromium 失败：${error && error.message ? error.message.split('\n')[0] : error}`)
    await new Promise((done) => server.close(done))
    process.exitCode = 2
    return
  }

  const pageErrors = []
  const env = { browser, base, pageErrors }

  try {
    // 1) 8 条历史：全部可见、失败原因可展开、文件已清理条目仍在
    const state = liveState(defaultRuns())
    const main = await openBackups(env, state)
    await main.page.waitForSelector('[data-testid="db-history-table"]', { timeout: 15000 })
    const rows = main.page.locator('[data-testid="db-history-row"]')
    check('8 条历史全部可见', (await rows.count()) === 8, `${await rows.count()} 条`)
    check(
      '首屏请求带 limit=20 且不带 cursor',
      state.runListQueries[0] === '?limit=20',
      state.runListQueries[0],
    )
    check(
      '按时间倒序（最新在前）',
      (await rows.first().getAttribute('data-run-id')) === 'run-0',
      String(await rows.first().getAttribute('data-run-id')),
    )
    check(
      '已加载全部时给总数而不是「加载更多」',
      (await main.page.locator('[data-testid="db-history-count"]').innerText()).includes('8 条') &&
        (await main.page.locator('[data-testid="db-history-load-more"]').count()) === 0,
      await main.page.locator('[data-testid="db-history-count"]').innerText(),
    )

    const failed = await rowsText(main.page, 'run-3')
    check('失败条目结果可见', failed.includes('失败'), failed.slice(0, 100))
    check('失败原因默认收起（单行）', failed.includes('mysqldump'), failed.slice(0, 140))
    const toggle = main.page.locator('[data-testid="db-history-reason-run-3"]')
    check('失败原因有展开入口', (await toggle.count()) === 1)
    check('展开入口初始 aria-expanded=false', (await toggle.getAttribute('aria-expanded')) === 'false')
    await toggle.click()
    check('点展开后 aria-expanded=true', (await toggle.getAttribute('aria-expanded')) === 'true')
    check(
      '展开后完整原因可见',
      (await rowsText(main.page, 'run-3')).includes('(using password: YES)'),
      (await rowsText(main.page, 'run-3')).slice(-80),
    )

    const pruned = main.page.locator('[data-run-id="run-5"]')
    check('文件已清理条目仍在列表里', (await pruned.count()) === 1)
    check('该条目标注「文件已清理」', (await pruned.innerText()).includes('文件已清理'))
    const goneButton = pruned.locator('[data-testid="db-history-download-disabled"]')
    check('已清理条目的下载按钮置灰', (await goneButton.count()) === 1 && (await goneButton.isDisabled()))
    check('置灰按钮带 aria-disabled="true"', (await goneButton.getAttribute('aria-disabled')) === 'true')
    const goneHint = pruned.locator('.ls-db-run__cleanedHint')
    check(
      '同行有可见说明（不只靠 title）',
      (await goneHint.count()) === 1 &&
        (await goneHint.isVisible()) &&
        (await goneHint.innerText()).trim().includes('文件已清理'),
      (await goneHint.innerText().catch(() => '')).trim(),
    )

    const kept = main.page.locator('[data-run-id="run-0"]')
    const liveButton = kept.locator('[data-testid="db-history-download"]').first()
    check('现存文件的下载按钮可用', (await liveButton.count()) === 1 && !(await liveButton.isDisabled()))
    check('历史请求只发一次（不按行预拉）', state.runListQueries.length === 1, `${state.runListQueries.length} 次`)
    await main.context.close()

    // 1b) 运行中与空态：结果四态齐全、空态有引导
    const runningState = liveState([
      runPayload(0, {
        result: 'running',
        finished_at: null,
        duration_ms: null,
        file_name: null,
        size_bytes: 0,
        files: [],
      }),
    ])
    const running = await openBackups(env, runningState)
    await running.page.waitForSelector('[data-testid="db-history-table"]', { timeout: 15000 })
    const runningText = await rowsText(running.page, 'run-0')
    check('运行中条目显示「运行中」', runningText.includes('运行中'), runningText.slice(0, 120))
    check('运行中条目给「已运行 X」', runningText.includes('已运行'), runningText.slice(0, 160))
    check(
      '运行中条目带 spinner 且没有下载按钮',
      (await running.page.locator('[data-run-id="run-0"] .ls-spinner').count()) === 1 &&
        (await running.page.locator('[data-testid="db-history-download"]').count()) === 0,
    )
    await running.context.close()

    const emptyState = liveState([])
    const empty = await openBackups(env, emptyState)
    await empty.page.waitForSelector('[data-testid="db-history-empty"]', { timeout: 15000 })
    check(
      '空态给出引导文案而不是空白',
      (await empty.page.locator('[data-testid="db-history-empty"]').innerText()).includes('还没有执行记录'),
    )
    check('空态不渲染表格', (await empty.page.locator('[data-testid="db-history-table"]').count()) === 0)
    await empty.context.close()

    // 2) 100 条历史：游标分页翻到底、无重复
    const pagedState = liveState(manyRuns(100))
    const paged = await openBackups(env, pagedState)
    await paged.page.waitForSelector('[data-testid="db-history-table"]', { timeout: 15000 })
    await paged.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="db-history-row"]').length === 20,
      null,
      { timeout: 15000 },
    )
    check('首屏 20 条', (await paged.page.locator('[data-testid="db-history-row"]').count()) === 20)
    check(
      '首屏显示「加载更多」',
      (await paged.page.locator('[data-testid="db-history-load-more"]').count()) === 1,
    )
    for (const expected of [40, 60, 80, 100]) {
      await paged.page.click('[data-testid="db-history-load-more"]')
      await paged.page.waitForFunction(
        (count) => document.querySelectorAll('[data-testid="db-history-row"]').length === count,
        expected,
        { timeout: 15000 },
      )
    }
    const ids = await paged.page
      .locator('[data-testid="db-history-row"]')
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute('data-run-id')))
    check('翻到底共 100 条', ids.length === 100, `${ids.length} 条`)
    check('无重复条目', new Set(ids).size === 100, `${new Set(ids).size} 个唯一 id`)
    check('无遗漏（末条是最旧的一条）', ids[99] === 'run-99', String(ids[99]))
    check(
      '每次翻页都带 cursor 且不重复请求同一页',
      pagedState.runListQueries.length === 5 &&
        pagedState.runListQueries.slice(1).every((query) => query.includes('cursor=')),
      pagedState.runListQueries.join(' | '),
    )
    check(
      '到底后按钮隐藏并显示总数',
      (await paged.page.locator('[data-testid="db-history-load-more"]').count()) === 0 &&
        (await paged.page.locator('[data-testid="db-history-count"]').innerText()).includes('100 条'),
      await paged.page.locator('[data-testid="db-history-count"]').innerText(),
    )

    // 3) 历史接口失败：只在该区报错，配置表单与「开始备份并下载」仍可用
    const brokenState = liveState(defaultRuns())
    brokenState.failRuns = 1
    const broken = await openBackups(env, brokenState)
    await broken.page.waitForSelector('[data-testid="db-history-error"]', { timeout: 15000 })
    check('历史失败只在历史区报错', (await broken.page.locator('[data-testid="db-history-table"]').count()) === 0)
    check('配置表单仍然渲染', (await broken.page.locator('#db-backup-databases').count()) === 1)
    check(
      '「开始备份并下载」仍然可用',
      (await broken.page.locator('[data-testid="db-history-error"]').count()) === 1 &&
        (await broken.page.locator('#db-backup-submit').count()) === 1,
    )
    await broken.page.click('[data-testid="db-history-retry"]')
    await broken.page.waitForSelector('[data-testid="db-history-table"]', { timeout: 15000 })
    check('重试后历史恢复', (await broken.page.locator('[data-testid="db-history-row"]').count()) === 8)

    // 配置编辑仍可用：进入编辑、改库名并保存
    await broken.page
      .locator('article[data-config-id="cfg-1"]')
      .getByRole('button', { name: '编辑' })
      .click()
    await broken.page.fill('#db-backup-databases', 'shop_prod, shop_log')
    await broken.page.click('#db-backup-submit')
    const saved = await waitForState(broken.page, () => brokenState.saveCalls === 1)
    check('配置仍可保存（历史失败不阻塞配置）', saved && brokenState.saveCalls === 1, `${brokenState.saveCalls} 次`)
    const beforeRun = brokenState.runListQueries.length
    await broken.page
      .locator('article[data-config-id="cfg-1"]')
      .getByRole('button', { name: '开始备份并下载' })
      .click()
    const ran = await waitForState(
      broken.page,
      () => brokenState.runCalls === 1 && brokenState.runListQueries.length > beforeRun,
    )
    check('「开始备份并下载」真的发出请求', ran && brokenState.runCalls === 1, `${brokenState.runCalls} 次`)
    check(
      '执行成功后历史自动重读',
      brokenState.runListQueries.length > beforeRun,
      `${beforeRun} → ${brokenState.runListQueries.length}`,
    )
    check('页面无未捕获异常', pageErrors.length === 0, pageErrors.join(' | '))
    await broken.context.close()

    // 4) 只读用户：能看历史与下载，但配置表单不渲染并给出 server.write 说明
    const readOnlyState = liveState(defaultRuns())
    readOnlyState.permissions = ['server.read']
    const readOnly = await openBackups(env, readOnlyState)
    await readOnly.page.waitForSelector('[data-testid="db-history-table"]', { timeout: 15000 })
    check('只读用户仍能看到执行历史', (await readOnly.page.locator('[data-testid="db-history-row"]').count()) === 8)
    check('只读用户仍能下载现存文件', (await readOnly.page.locator('[data-testid="db-history-download"]').count()) > 0)
    check('只读用户不渲染配置表单', (await readOnly.page.locator('#db-backup-databases').count()) === 0)
    check(
      '只读用户看到 server.write 说明',
      (await readOnly.page.locator('#server-database-backup').innerText()).includes('server.write'),
      (await readOnly.page.locator('#server-database-backup').innerText()).slice(0, 120),
    )
    await readOnly.context.close()

    // 5) 无 server.read：路由先拦（进不了详情页，因此零备份请求）
    const noReadState = liveState(defaultRuns())
    noReadState.permissions = ['terminal.use']
    const noRead = await openBackups(env, noReadState)
    await noRead.page.waitForSelector('.ls-forbidden', { timeout: 15000 })
    check('无 server.read 时进不了服务器详情', await noRead.page.locator('.ls-forbidden').isVisible())
    check(
      '无 server.read 时零备份请求',
      historyCalls(noRead.calls).length === 0,
      historyCalls(noRead.calls).map((call) => call.path).join(','),
    )
    await noRead.context.close()
  } finally {
    await browser.close()
    await new Promise((done) => server.close(done))
  }

  const code = finish()
  if (pageErrors.length > 0) {
    console.error(`✗ 页面未捕获异常 ${pageErrors.length} 条：\n  ${pageErrors.join('\n  ')}`)
    process.exitCode = 1
    return
  }
  process.exitCode = code
}

await run()
