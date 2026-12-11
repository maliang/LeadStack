#!/usr/bin/env node
/**
 * 服务器详情「发布」tab 冒烟（hermetic：Playwright 无头 + 内存 mock API，不碰真后端）。
 *
 * 覆盖 IDE-35：
 *   1. tab 存在、深链 `?tab=releases` 直达、页内切换写回 query（replace 不新增历史）；
 *   2. 列表按时间倒序、应用名/版本/本机状态/进度/时间/详情链接齐全，
 *      请求只带 `server_id`；进页面不发多余请求（tab 不打开就不拉）；
 *   3. 本机状态：目标 ≤3 台直接读 targets 摘要；超过 3 台时按需补一次
 *      `GET /releases/{id}/runs`（串行、按 id 缓存、不按行预拉），失败步骤可见；
 *   4. 空态、加载失败 + 重试、无 deploy.read 时只给说明且零请求；
 *   5. 游标分页（20 → 25，无重复，翻页请求带 cursor + server_id）；
 *   6. 键盘：左右方向键在 tab 间移动；320px 无横向滚动；其他 tab 深链不受影响。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-server-releases.mjs [--headed]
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
const TOKEN = 'smoke-password-smoke-token'
const PASSWORD = 'smoke-servers-password'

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
  group: '默认分组',
  group_ids: ['grp-default'],
  group_names: ['默认分组'],
}

const APPS = [
  { id: 'app-shop', name: 'shop-web-v2', slug: 'shop-web' },
  { id: 'app-api', name: 'api-service', slug: 'api-service' },
]

/** 列表项：后端 GET /releases 的形状（字段平铺 + runs_summary + targets）。 */
function listItem(release) {
  return {
    id: release.id,
    app_id: release.app_id,
    app_name: release.app_name,
    app_slug: release.app_slug,
    template_id: 'tpl-1',
    template_name: '二进制发布',
    version: release.version,
    status: release.status,
    strategy: 'all',
    canary_count: 0,
    hold_seconds: 0,
    concurrency: 1,
    created_at: release.created_at,
    started_at: release.created_at,
    finished_at: release.created_at + 30_000,
    runs_summary: release.runs_summary,
    targets: release.targets,
  }
}

/** 一次发布 5 台、摘要只回前 3 台：本机（srv-alpha）不在摘要里，要按需补查。 */
function wideRelease(now) {
  return {
    id: 'rel-wide',
    app_id: 'app-shop',
    app_name: 'shop-web-v2',
    version: '6.4.0',
    status: 'failed',
    created_at: now - 60_000,
    /** 参与这次发布的服务器（真后端按 release_runs 过滤，mock 用这份清单等价实现） */
    runServerIds: ['srv-a1', 'srv-a2', 'srv-a3', 'srv-alpha', 'srv-a9'],
    runs_summary: { success: 3, failed: 1, active: 0, canceled: 1, total: 5 },
    targets: {
      target_count: 5,
      servers: [
        { server_id: 'srv-a1', server_name: 'node-a1', status: 'success' },
        { server_id: 'srv-a2', server_name: 'node-a2', status: 'success' },
        { server_id: 'srv-a3', server_name: 'node-a3', status: 'success' },
      ],
    },
  }
}

/** 这台机器参与的 4 次发布（含失败 / 已取消两种状态）。 */
function serverReleases(now) {
  return [
    wideRelease(now),
    {
      id: 'rel-failed',
      app_id: 'app-shop',
      app_name: 'shop-web-v2',
      version: '1.4.2',
      status: 'failed',
      created_at: now - 600_000,
      runServerIds: ['srv-alpha', 'srv-beta'],
      runs_summary: { success: 1, failed: 1, active: 0, canceled: 0, total: 2 },
      targets: {
        target_count: 2,
        servers: [
          { server_id: 'srv-alpha', server_name: 'alpha-node', status: 'failed' },
          { server_id: 'srv-beta', server_name: 'beta-node', status: 'success' },
        ],
      },
    },
    {
      id: 'rel-canceled',
      app_id: 'app-api',
      app_name: 'api-service',
      version: '2.0.0',
      status: 'canceled',
      created_at: now - 1_200_000,
      runServerIds: ['srv-alpha'],
      runs_summary: { success: 0, failed: 0, active: 0, canceled: 1, total: 1 },
      targets: {
        target_count: 1,
        servers: [{ server_id: 'srv-alpha', server_name: 'alpha-node', status: 'canceled' }],
      },
    },
    {
      id: 'rel-old',
      app_id: 'app-api',
      app_name: 'api-service',
      version: '1.9.0',
      status: 'success',
      created_at: now - 1_800_000,
      runServerIds: ['srv-alpha'],
      runs_summary: { success: 1, failed: 0, active: 0, canceled: 0, total: 1 },
      targets: {
        target_count: 1,
        servers: [{ server_id: 'srv-alpha', server_name: 'alpha-node', status: 'success' }],
      },
    },
  ]
}

/** wideRelease 的全量 run 明细（后端 GET /releases/{id}/runs）：本机失败在 healthcheck。 */
function wideRuns(now) {
  const base = { release_id: 'rel-wide', started_at: now - 60_000, finished_at: now - 30_000, message: '' }
  return [
    { ...base, id: 'run-a1', server_id: 'srv-a1', server_name: 'node-a1', status: 'success', failed_step: null },
    { ...base, id: 'run-a2', server_id: 'srv-a2', server_name: 'node-a2', status: 'success', failed_step: null },
    { ...base, id: 'run-a3', server_id: 'srv-a3', server_name: 'node-a3', status: 'success', failed_step: null },
    {
      ...base,
      id: 'run-alpha',
      server_id: 'srv-alpha',
      server_name: 'alpha-node',
      status: 'failed',
      failed_step: 'healthcheck',
    },
    {
      ...base,
      id: 'run-a9',
      server_id: 'srv-a9',
      server_name: 'node-a9',
      status: 'canceled',
      failed_step: null,
    },
  ]
}

/** 25 条单机发布（分页用例）：目标都只含本机，状态交替。 */
function manyReleases(now, count = 25) {
  return Array.from({ length: count }, (_, index) => {
    const status = index % 3 === 0 ? 'failed' : 'success'
    return {
      id: `rel-many-${index + 1}`,
      app_id: index % 2 === 0 ? 'app-shop' : 'app-api',
      app_name: index % 2 === 0 ? 'shop-web-v2' : 'api-service',
      version: `9.${index}`,
      status,
      created_at: now - index * 60_000,
      runServerIds: ['srv-alpha'],
      runs_summary: {
        success: status === 'success' ? 1 : 0,
        failed: status === 'failed' ? 1 : 0,
        active: 0,
        canceled: 0,
        total: 1,
      },
      targets: {
        target_count: 1,
        servers: [{ server_id: 'srv-alpha', server_name: 'alpha-node', status }],
      },
    }
  })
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
    permissions: state.permissions ?? ['server.read', 'server.write', 'deploy.read', 'deploy.write', 'terminal.use'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

function liveState(releases) {
  return {
    releases,
    permissions: null,
    releaseListCalls: 0,
    /** 每次列表请求的查询串（断言 server_id / cursor 真的发出去了） */
    listQueries: [],
    /** 每次 runs 补查的 release id（断言不按行预拉） */
    runsCalls: [],
    listFailNext: 0,
    moreFailNext: 0,
    emptyReason: null,
  }
}

/** 假后端：只覆盖本 tab 需要的端点，其他一律 404，避免静默放过。 */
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
    if (path === '/api/v1/apps' && method === 'GET') {
      return json(200, { data: APPS })
    }
    if (path === '/api/v1/servers/srv-alpha' && method === 'GET') {
      return json(200, { data: SERVER })
    }
    if (/^\/api\/v1\/servers\/[^/]+\/metrics$/.test(path) && method === 'GET') {
      return json(200, { data: { series: [], step: 'raw' } })
    }
    if (path === '/api/v1/checks' && method === 'GET') {
      return json(200, { data: [] })
    }

    const runsMatch = /^\/api\/v1\/releases\/([^/]+)\/runs$/.exec(path)
    if (runsMatch && method === 'GET') {
      const id = runsMatch[1]
      state.runsCalls.push(id)
      return json(200, { data: { runs: id === 'rel-wide' ? wideRuns(Date.now()) : [] } })
    }

    if (path === '/api/v1/releases' && method === 'GET') {
      state.releaseListCalls += 1
      state.listQueries.push(url.search)
      const limitParam = url.searchParams.get('limit')
      const cursorParam = url.searchParams.get('cursor')
      const serverId = url.searchParams.get('server_id')
      // 只让「本 tab 的请求」失败：总览页的 /releases?limit=5 预取不该消耗这次失败。
      if (serverId && state.listFailNext > 0) {
        state.listFailNext -= 1
        return json(500, { error: { code: 'internal', message: 'mock 500' } })
      }
      let rows = state.releases.slice()
      if (serverId === 'srv-alpha') {
        // 真后端用 SQL EXISTS 精确过滤：这里按「目标里含本机」等价实现。
        rows = rows.filter((item) => item.runServerIds.includes('srv-alpha'))
      } else if (serverId) {
        rows = []
      }
      if (cursorParam && state.moreFailNext > 0) {
        state.moreFailNext -= 1
        return json(500, { error: { code: 'internal', message: 'mock load-more 500' } })
      }
      if (!limitParam && !cursorParam) {
        return json(200, { data: rows.map(listItem) })
      }
      const limit = Math.min(Math.max(Number(limitParam) || 20, 1), 50)
      const offset = decodeCursor(cursorParam)
      const page = rows.slice(offset, offset + limit)
      const hasMore = offset + page.length < rows.length
      return json(200, {
        data: page.map(listItem),
        page: { has_more: hasMore, next_cursor: hasMore ? encodeCursor(offset + page.length) : null },
        ...(rows.length === 0 && state.emptyReason ? { empty_reason: state.emptyReason } : {}),
      })
    }

    return json(404, { error: { code: 'not_found', message: `mock 未覆盖 ${method} ${path}` } })
  })
}

/** 独立上下文（独立 mock 状态）+ 登录 + 直达某个 hash 路由。 */
async function openPage(env, state, hash) {
  const context = await env.browser.newContext({ viewport: { width: 1280, height: 900 } })
  await installMockApi(context, state)
  const page = await context.newPage()
  page.on('pageerror', (error) => env.pageErrors.push(error.message))
  const calls = watchApiCalls(page)
  await login(page, env.base, { password: PASSWORD })
  // 登录后落在总览页，它会预取 /releases?limit=5（与发布页共用 deploy.read），
  // 所以「本 tab 发了几个请求」只能看增量，不能用全局计数。
  const baseline = state.releaseListCalls
  await page.goto(`${env.base}/#${hash}`, { waitUntil: 'domcontentloaded' })
  return { context, page, calls, baseline }
}

/** 只数带 server_id 的列表请求（排除总览页的 /releases?limit=5 预取）。 */
function serverQueries(state) {
  return state.listQueries.filter((query) => query.includes('server_id='))
}

/** 页面级横向溢出（子元素自己的 overflow-x 不算问题）。 */
async function pageOverflow(page) {
  return page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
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
    // 1) 主路径：进服务器详情不拉发布，点「发布」tab 才拉一次
    const state = liveState(serverReleases(Date.now()))
    const main = await openPage(env, state, `/servers/srv-alpha`)
    await main.page.waitForSelector('#server-tab-overview', { timeout: 15000 })
    check('tab 栏包含「发布」tab', (await main.page.locator('#server-tab-releases').count()) === 1)
    check(
      '「发布」tab 文案正确',
      (await main.page.locator('#server-tab-releases').innerText()).trim() === '发布',
      (await main.page.locator('#server-tab-releases').innerText()).trim(),
    )
    check('进页面不预拉发布列表', state.releaseListCalls === main.baseline, `${state.releaseListCalls - main.baseline} 次`)

    await main.page.click('#server-tab-releases')
    await main.page.waitForSelector('[data-testid="server-releases-table"]', { timeout: 15000 })
    check('点 tab 后只拉一次列表', state.releaseListCalls === main.baseline + 1, `${state.releaseListCalls - main.baseline} 次`)
    check(
      '列表请求带 server_id 且首屏不带 cursor',
      serverQueries(state)[0].includes('server_id=srv-alpha') && !serverQueries(state)[0].includes('cursor'),
      serverQueries(state)[0],
    )

    // 2) 列表内容：倒序 5 条 + 应用名 / 版本 / 本机状态 / 进度 / 时间 / 详情
    await main.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-release-row"]').length === 4,
      null,
      { timeout: 15000 },
    )
    const rows = main.page.locator('[data-testid="server-release-row"]')
    check('参与 4 次发布 → 4 条', (await rows.count()) === 4, `${await rows.count()} 条`)
    const ids = await rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute('data-release-id')))
    check(
      '按时间倒序',
      ids.join(',') === 'rel-wide,rel-failed,rel-canceled,rel-old',
      ids.join(','),
    )
    const failedRow = main.page.locator('[data-release-id="rel-failed"]')
    const failedText = await failedRow.innerText()
    check('应用名来自列表字段而非 app_id', failedText.includes('shop-web-v2') && !failedText.includes('app-shop'))
    check('版本可见', failedText.includes('1.4.2'), failedText.replace(/\s+/g, ' ').slice(0, 80))
    check('本机状态取本机这一次的 run', failedText.includes('失败'), failedText.replace(/\s+/g, ' ').slice(0, 80))
    check('进度合计等于目标台数', failedText.includes('共 2 台'), failedText.replace(/\s+/g, ' ').slice(0, 120))
    check(
      '已取消单独可见',
      (await main.page.locator('[data-release-id="rel-canceled"]').innerText()).includes('已取消'),
    )
    check(
      '成功状态可见',
      (await main.page.locator('[data-release-id="rel-old"]').innerText()).includes('成功'),
    )
    const detailHref = await failedRow.locator('a.ls-btn').getAttribute('href')
    check('详情链接指向发布详情', String(detailHref).includes('/releases/rel-failed'), String(detailHref))
    check(
      '计数文案给出总数',
      (await main.page.locator('[data-testid="server-releases-count"]').innerText()).includes('4 条'),
      await main.page.locator('[data-testid="server-releases-count"]').innerText(),
    )

    // 3) 本机不在摘要里（5 台只回 3 台）→ 只补查这一行，且不按行预拉
    await main.page.waitForFunction(
      () => (document.querySelector('[data-release-id="rel-wide"]')?.textContent ?? '').includes('失败步骤'),
      null,
      { timeout: 15000 },
    )
    const wideText = await main.page.locator('[data-release-id="rel-wide"]').innerText()
    check('本机不在摘要时按需补查并显示状态', wideText.includes('失败'), wideText.replace(/\s+/g, ' ').slice(0, 120))
    check('失败步骤摘要可见', wideText.includes('失败步骤：healthcheck'), wideText.replace(/\s+/g, ' ').slice(0, 160))
    check('只补查缺摘要的那一行', state.runsCalls.join(',') === 'rel-wide', state.runsCalls.join(','))
    check(
      '补查不重复请求',
      state.runsCalls.filter((id) => id === 'rel-wide').length === 1,
      state.runsCalls.join(','),
    )

    // 4) 切 tab 写回 query，切回概览去掉参数；replace 不新增历史
    await main.page.waitForFunction(() => location.hash.includes('tab=releases'), null, { timeout: 5000 })
    check('点 tab 后 URL 写回 ?tab=releases', main.page.url().includes('tab=releases'))
    const historyBefore = await main.page.evaluate(() => history.length)
    await main.page.click('#server-tab-overview')
    await main.page.waitForFunction(() => !location.hash.includes('tab='), null, { timeout: 5000 })
    check('切回概览后 URL 去掉 tab 参数', !main.page.url().includes('tab='))
    check(
      '切 tab 用 replace 不新增历史',
      (await main.page.evaluate(() => history.length)) === historyBefore,
      `${historyBefore} → ${await main.page.evaluate(() => history.length)}`,
    )

    // 5) 键盘：左右方向键在 tab 间移动（顺序 概览/账号/安全/发布/日志/…）
    await main.page.click('#server-tab-releases')
    await main.page.waitForSelector('[data-testid="server-releases-table"]', { timeout: 15000 })
    await main.page.locator('#server-tab-releases').focus()
    await main.page.keyboard.press('ArrowRight')
    await main.page.waitForTimeout(200)
    check(
      'ArrowRight 从发布移到日志',
      (await main.page.locator('#server-tab-logs').getAttribute('aria-selected')) === 'true',
    )
    await main.page.locator('#server-tab-logs').focus()
    await main.page.keyboard.press('ArrowLeft')
    await main.page.waitForTimeout(200)
    check(
      'ArrowLeft 从日志回到发布',
      (await main.page.locator('#server-tab-releases').getAttribute('aria-selected')) === 'true',
    )

    // 6) 320px：tab 与表格都不制造页面级横向滚动
    await main.page.setViewportSize({ width: 320, height: 720 })
    await main.page.waitForTimeout(200)
    const overflow = await pageOverflow(main.page)
    check('320px 发布 tab 无页面级横向滚动', overflow <= 0, `溢出 ${overflow}px`)
    await main.page.setViewportSize({ width: 1280, height: 900 })

    // 7) 其他 tab 深链不受影响
    // 深链是「新加载」语义：hash 变化会复用同一组件（tab 只在 setup 读一次 query），
    // 所以这里显式 reload，等价于用户直接打开这个地址。
    await main.page.goto(`${base}/#/servers/srv-alpha?tab=backups`, { waitUntil: 'domcontentloaded' })
    await main.page.reload({ waitUntil: 'domcontentloaded' })
    await main.page.waitForSelector('#server-tab-backups', { timeout: 15000 })
    check(
      '既有 tab 深链仍生效',
      (await main.page.locator('#server-tab-backups').getAttribute('aria-selected')) === 'true',
    )
    check('未落到发布 tab', (await main.page.locator('#server-tab-releases').getAttribute('aria-selected')) === 'false')
    await main.context.close()

    // 8) 空态：明确说明而不是空白
    const emptyState = liveState([])
    const empty = await openPage(env, emptyState, '/servers/srv-alpha?tab=releases')
    await empty.page.waitForSelector('[data-testid="server-releases-empty"]', { timeout: 15000 })
    const emptyText = await empty.page.locator('[data-testid="server-releases-empty"]').innerText()
    check('空态给出明确文案', emptyText.includes('这台服务器还没有发布记录'), emptyText.replace(/\s+/g, ' '))
    check('空态不再渲染表格', (await empty.page.locator('[data-testid="server-releases-table"]').count()) === 0)
    await empty.context.close()

    // 9) 加载失败 → 可重试
    const failState = liveState(serverReleases(Date.now()))
    failState.listFailNext = 1
    const failing = await openPage(env, failState, '/servers/srv-alpha?tab=releases')
    await failing.page.waitForSelector('[data-testid="server-releases-error"]', { timeout: 15000 })
    check('加载失败给出错误块', (await failing.page.locator('[data-testid="server-releases-error"]').count()) === 1)
    await failing.page.locator('[data-testid="server-releases-error"] .ls-btn').click()
    await failing.page.waitForSelector('[data-testid="server-releases-table"]', { timeout: 15000 })
    check('重试后列表恢复', (await failing.page.locator('[data-testid="server-release-row"]').count()) === 4)
    check(
      '重试没有无限重发',
      failState.releaseListCalls === failing.baseline + 2,
      `${failState.releaseListCalls - failing.baseline} 次`,
    )
    await failing.context.close()

    // 10) 无 deploy.read：只给权限说明，零发布请求
    const noPerm = liveState(serverReleases(Date.now()))
    noPerm.permissions = ['server.read']
    const denied = await openPage(env, noPerm, '/servers/srv-alpha?tab=releases')
    await denied.page.waitForSelector('[data-testid="server-releases-no-permission"]', { timeout: 15000 })
    const deniedText = await denied.page.locator('[data-testid="server-releases-no-permission"]').innerText()
    check('缺权限给出 deploy.read 说明', deniedText.includes('deploy.read'), deniedText.replace(/\s+/g, ' '))
    check('缺权限不发发布请求', serverQueries(noPerm).length === 0, `${serverQueries(noPerm).length} 次`)
    check(
      '缺权限不渲染表格 / 分页',
      (await denied.page.locator('[data-testid="server-releases-table"]').count()) === 0 &&
        (await denied.page.locator('[data-testid="server-releases-load-more"]').count()) === 0,
    )
    await denied.context.close()

    // 11) 游标分页：20 → 25，无重复，翻页请求同时带 server_id + cursor
    const manyState = liveState(manyReleases(Date.now()))
    const paged = await openPage(env, manyState, '/servers/srv-alpha?tab=releases')
    await paged.page.waitForSelector('[data-testid="server-releases-load-more"]', { timeout: 15000 })
    check('首屏 20 条', (await paged.page.locator('[data-testid="server-release-row"]').count()) === 20)
    check(
      '首屏计数说明「已加载 20 条」',
      (await paged.page.locator('[data-testid="server-releases-count"]').innerText()).includes('已加载 20 条'),
    )
    await paged.page.click('[data-testid="server-releases-load-more"]')
    await paged.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-release-row"]').length === 25,
      null,
      { timeout: 15000 },
    )
    check('翻到底共 25 条', (await paged.page.locator('[data-testid="server-release-row"]').count()) === 25)
    const pagedIds = await paged.page
      .locator('[data-testid="server-release-row"]')
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute('data-release-id')))
    check('翻页无重复', new Set(pagedIds).size === pagedIds.length, `${pagedIds.length} 条 / ${new Set(pagedIds).size} 个 id`)
    const second = serverQueries(manyState)[1] || ''
    check(
      '翻页请求同时带 server_id 与 cursor',
      second.includes('server_id=srv-alpha') && second.includes('cursor='),
      second,
    )
    check(
      '到底后按钮消失且计数改为总数',
      (await paged.page.locator('[data-testid="server-releases-load-more"]').count()) === 0 &&
        (await paged.page.locator('[data-testid="server-releases-count"]').innerText()).includes('共 25 条'),
    )
    await paged.context.close()

    // 12) 加载更多失败：保留已加载记录，只报该页并可重试
    const moreFail = liveState(manyReleases(Date.now()))
    const moreFailPage = await openPage(env, moreFail, '/servers/srv-alpha?tab=releases')
    await moreFailPage.page.waitForSelector('[data-testid="server-releases-load-more"]', { timeout: 15000 })
    moreFail.moreFailNext = 1
    await moreFailPage.page.click('[data-testid="server-releases-load-more"]')
    await moreFailPage.page.waitForSelector('[data-testid="server-releases-more-error"]', { timeout: 15000 })
    check(
      '加载更多失败不清空已加载记录',
      (await moreFailPage.page.locator('[data-testid="server-release-row"]').count()) === 20,
      `${await moreFailPage.page.locator('[data-testid="server-release-row"]').count()} 条`,
    )
    await moreFailPage.page.locator('[data-testid="server-releases-more-error"] .ls-btn').click()
    await moreFailPage.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-release-row"]').length === 25,
      null,
      { timeout: 15000 },
    )
    check('重试后继续追加', (await moreFailPage.page.locator('[data-testid="server-release-row"]').count()) === 25)
    await moreFailPage.context.close()

    check('无未捕获异常', pageErrors.length === 0, pageErrors.join(' / ').slice(0, 160))
  } catch (error) {
    console.error(`✗ 冒烟中断：${error && error.stack ? error.stack.split('\n').slice(0, 4).join('\n') : error}`)
    process.exitCode = 1
  } finally {
    await browser.close()
    await new Promise((done) => server.close(done))
  }

  if (process.exitCode !== 1) process.exitCode = finish()
}

await run()
