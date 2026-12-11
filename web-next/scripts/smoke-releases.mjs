#!/usr/bin/env node
/**
 * 发布页冒烟（hermetic：Playwright 无头 + 内存 mock API，不碰真后端）。
 *
 * 覆盖：列表渲染与进度 / 搜索与状态筛选 / 发起发布（表单必填校验、计划预览、提交后可见） /
 * 详情步骤时间线与日志 / 回滚二次确认（取消不发请求、确认才发） / 中止二次确认 /
 * 无 deploy.write 时写按钮隐藏且 0 写请求 / 320px 无横向滚动 / 无未捕获异常。
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-releases.mjs [--headed]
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
  writes,
} from './lib/smoke-harness.mjs'

const HERE = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(HERE, '..')
const flag = parseFlags(process.argv.slice(2))
const HEADED = flag('headed', false) === true
const TOKEN = 'smoke-password-smoke-token'
const PASSWORD = 'smoke-servers-password'

const APPS = [
  { id: 'app-shop', name: 'shop-web-v2', slug: 'shop-web', root: '/srv/shop-web', deploy_mode: 'release', server_count: 2 },
  { id: 'app-api', name: 'api-service', slug: 'api-service', root: '/srv/api', deploy_mode: 'inplace', server_count: 1 },
]

const TEMPLATES = [
  { id: 'tpl-1', name: '二进制发布', kind: 'binary', content: '#!/bin/sh', created_at: 1, updated_at: 1 },
  { id: 'tpl-2', name: '静态站点', kind: 'static', content: '#!/bin/sh', created_at: 1, updated_at: 1 },
]

const SERVERS = [
  { id: 'srv-alpha', name: 'alpha-node', host: '10.0.0.11', port: 22, mode: 'agent', status: 'online', tags: [] },
  { id: 'srv-beta', name: 'beta-node', host: '10.0.0.12', port: 22, mode: 'agent', status: 'online', tags: [] },
]

function makeReleases() {
  const now = Date.now()
  return [
    {
      id: 'rel-success',
      app_id: 'app-shop',
      template_id: 'tpl-1',
      template_name: '二进制发布',
      version: '1.4.2',
      status: 'success',
      strategy: 'all',
      canary_count: 0,
      hold_seconds: 0,
      concurrency: 2,
      created_at: now - 7_200_000,
      started_at: now - 7_200_000,
      finished_at: now - 7_140_000,
      runs: [
        {
          id: 'run-1',
          release_id: 'rel-success',
          server_id: 'srv-alpha',
          server_name: 'alpha-node',
          status: 'success',
          started_at: now - 7_200_000,
          finished_at: now - 7_140_000,
          message: '',
          failed_step: null,
        },
      ],
    },
    {
      id: 'rel-canary',
      app_id: 'app-shop',
      template_id: 'tpl-1',
      template_name: '二进制发布',
      version: '1.5.0',
      status: 'running',
      strategy: 'canary',
      canary_count: 1,
      hold_seconds: 300,
      concurrency: 1,
      created_at: now - 600_000,
      started_at: now - 600_000,
      runs: [
        {
          id: 'run-2',
          release_id: 'rel-canary',
          server_id: 'srv-alpha',
          server_name: 'alpha-node',
          status: 'success',
          started_at: now - 600_000,
          finished_at: now - 540_000,
          message: '',
          failed_step: null,
        },
        {
          id: 'run-3',
          release_id: 'rel-canary',
          server_id: 'srv-beta',
          server_name: 'beta-node',
          status: 'running',
          started_at: now - 30_000,
          finished_at: null,
          message: '',
          failed_step: null,
        },
      ],
    },
    {
      id: 'rel-failed',
      app_id: 'app-api',
      template_id: 'tpl-1',
      template_name: '二进制发布',
      version: '2.1.0',
      status: 'failed',
      strategy: 'all',
      canary_count: 0,
      hold_seconds: 0,
      concurrency: 1,
      created_at: now - 86_400_000,
      runs: [
        {
          id: 'run-4',
          release_id: 'rel-failed',
          server_id: 'srv-alpha',
          server_name: 'alpha-node',
          status: 'failed',
          started_at: now - 86_400_000,
          finished_at: now - 86_340_000,
          message: 'health check timeout',
          failed_step: 'healthcheck',
        },
      ],
    },
  ]
}

/** 一条「还在跑」的发布：实时刷新用例的基线数据。 */
function liveRelease(overrides = {}) {
  const now = Date.now()
  return {
    id: 'rel-live',
    app_id: 'app-shop',
    template_id: 'tpl-1',
    template_name: '二进制发布',
    version: '3.0.0',
    status: 'running',
    strategy: 'all',
    canary_count: 0,
    hold_seconds: 0,
    concurrency: 1,
    created_at: now - 30_000,
    started_at: now - 30_000,
    runs: [
      {
        id: 'run-live-1',
        release_id: 'rel-live',
        server_id: 'srv-beta',
        server_name: 'beta-node',
        status: 'running',
        started_at: now - 30_000,
        finished_at: null,
        message: '',
        failed_step: null,
      },
    ],
    ...overrides,
  }
}

/** 实时刷新用例各自的 mock 状态：互不干扰，可注入「第 N 次调用推进状态 / 失败一次」。 */
function liveState(releases) {
  return {
    releases,
    actions: [],
    releaseListCalls: 0,
    readOnly: false,
    permissions: null,
    appsFail: false,
    listFailNext: 0,
    logStreams: {},
    onListCall: null,
    onDetailCall: null,
    onLogsCall: null,
    /** true = 模拟旧后端：不分页、不返回 runs_summary / targets（兼容性用例） */
    legacyList: false,
    /** 空列表时的归因（后端 empty_reason 原样透出） */
    emptyReason: null,
    moreFailNext: 0,
  }
}

/** 按 run 明细聚合出后端 `runs_summary` 的形状（列表接口的真实口径）。 */
function summarizeRuns(runs) {
  const summary = { success: 0, failed: 0, active: 0, canceled: 0, total: runs.length }
  for (const run of runs) {
    if (run.status === 'success') summary.success += 1
    else if (run.status === 'failed') summary.failed += 1
    else if (run.status === 'canceled') summary.canceled += 1
    else summary.active += 1
  }
  return summary
}

/**
 * 列表项：与真实后端一致——**不带 runs**，只带 `runs_summary` + `targets`（前 3 台）。
 * 这样冒烟就是在验证「前端只吃聚合字段」，而不是偷偷用 run 明细兜底。
 */
function listItem(release) {
  const { runs, runs_summary: summary, targets, ...rest } = release
  const detailRuns = runs ?? []
  const servers = targets?.servers
    ?? detailRuns.slice(0, 3).map((run) => ({ server_id: run.server_id, server_name: run.server_name ?? '', status: run.status }))
  return {
    ...rest,
    runs_summary: summary ?? summarizeRuns(detailRuns),
    targets: { target_count: targets?.target_count ?? detailRuns.length, servers },
  }
}

const encodeCursor = (offset) => Buffer.from(String(offset), 'utf8').toString('base64')
const decodeCursor = (cursor) => {
  if (!cursor) return 0
  const offset = Number(Buffer.from(String(cursor), 'base64').toString('utf8'))
  return Number.isFinite(offset) && offset >= 0 ? offset : 0
}

/**
 * 120 条发布：分页用例的数据底座。
 * 状态分布固定——success 60 / failed 48 / canceled 12，让「按状态筛选后翻页」有 3 页可读。
 */
function makeManyReleases(count) {
  const now = Date.now()
  return Array.from({ length: count }, (_, index) => {
    const status = index % 10 === 3 ? 'canceled' : index % 2 === 1 ? 'failed' : 'success'
    return {
      id: `rel-many-${index + 1}`,
      app_id: index % 3 === 0 ? 'app-api' : 'app-shop',
      template_id: 'tpl-1',
      template_name: '二进制发布',
      version: `9.${Math.floor(index / 10)}.${index % 10}`,
      status,
      strategy: 'all',
      canary_count: 0,
      hold_seconds: 0,
      concurrency: 1,
      created_at: now - index * 60_000,
      started_at: now - index * 60_000,
      finished_at: status === 'canceled' ? null : now - index * 60_000 + 30_000,
      runs: [
        {
          id: `run-many-${index + 1}`,
          release_id: `rel-many-${index + 1}`,
          server_id: 'srv-alpha',
          server_name: 'alpha-node',
          status,
          started_at: now - index * 60_000,
          finished_at: null,
          message: '',
          failed_step: null,
        },
      ],
    }
  })
}

/**
 * 打开一个独立上下文（独立 mock 状态）+ 登录 + 直达某个 hash 路由。
 * env 由 run() 传入：{ browser, base, pageErrors }。
 */
async function openLivePage(env, state, hash, initScript) {
  const context = await env.browser.newContext({ viewport: { width: 1280, height: 900 } })
  await installMockApi(context, state)
  const page = await context.newPage()
  page.on('pageerror', (error) => env.pageErrors.push(error.message))
  if (initScript) await page.addInitScript(initScript)
  const calls = watchApiCalls(page)
  await login(page, env.base, { password: PASSWORD })
  await page.goto(`${env.base}/#${hash}`, { waitUntil: 'domcontentloaded' })
  return { context, page, calls }
}

/** 覆写 document.visibilityState，用来验证「切后台暂停 / 切回前台补刷」。 */
function visibilityProbe() {
  let hidden = false
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => (hidden ? 'hidden' : 'visible'),
  })
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden })
  window.__setVisibility = (value) => {
    hidden = value === 'hidden'
    document.dispatchEvent(new Event('visibilitychange'))
  }
}

function mockUser(state) {
  const permissions = state.permissions ?? (state.readOnly
    ? ['deploy.read', 'server.read']
    : ['deploy.read', 'deploy.write', 'server.read'])
  return {
    id: 'user-smoke',
    username: state.readOnly ? 'viewer' : 'admin',
    role: state.readOnly ? 'viewer' : 'admin',
    role_name: state.readOnly ? '只读' : '管理员',
    permissions,
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

/** 假后端：只覆盖发布域需要的端点，其他一律 404，避免静默放过。 */
async function installMockApi(context, state) {
  await context.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const method = request.method()
    const path = url.pathname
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
      if (state.appsFail) return json(403, { error: { code: 'forbidden', message: 'forbidden' } })
      return json(200, { data: APPS })
    }
    if (path === '/api/v1/templates' && method === 'GET') {
      return json(200, { data: TEMPLATES })
    }
    if (path === '/api/v1/servers' && method === 'GET') {
      return json(200, { data: SERVERS })
    }
    if (path === '/api/v1/releases' && method === 'GET') {
      state.releaseListCalls += 1
      // 让用例可以「在第 N 次列表请求时把发布推进到下一个状态」。
      if (typeof state.onListCall === 'function') state.onListCall(state)
      if (state.listFailNext > 0) {
        state.listFailNext -= 1
        return json(500, { error: { code: 'internal', message: 'mock 500' } })
      }
      const limitParam = url.searchParams.get('limit')
      const cursorParam = url.searchParams.get('cursor')
      const appId = url.searchParams.get('app_id')
      const status = url.searchParams.get('status')
      let rows = state.releases.slice()
      if (appId) rows = rows.filter((item) => item.app_id === appId)
      if (status) rows = rows.filter((item) => item.status === status)
      if (state.legacyList) {
        // 旧后端：不分页、不认 cursor，列表项也不带聚合字段（前端必须降级而不是报 0）。
        return json(200, { data: rows })
      }
      if (!limitParam && !cursorParam) {
        return json(200, { data: rows.map(listItem) })
      }
      const limit = Math.min(Math.max(Number(limitParam) || 20, 1), 50)
      if (cursorParam && state.moreFailNext > 0) {
        state.moreFailNext -= 1
        return json(500, { error: { code: 'internal', message: 'mock load-more 500' } })
      }
      const offset = decodeCursor(cursorParam)
      const page = rows.slice(offset, offset + limit)
      const hasMore = offset + page.length < rows.length
      return json(200, {
        data: page.map(listItem),
        page: { has_more: hasMore, next_cursor: hasMore ? encodeCursor(offset + page.length) : null },
        ...(rows.length === 0 && state.emptyReason ? { empty_reason: state.emptyReason } : {}),
      })
    }
    if (path === '/api/v1/releases/preview' && method === 'POST') {
      const body = JSON.parse(request.postData() || '{}')
      return json(200, {
        data: {
          app_id: body.app_id,
          app_slug: APPS.find((app) => app.id === body.app_id)?.slug ?? '',
          version: body.version,
          provider: 'builtin',
          deploy_mode: 'release',
          servers: (body.server_ids ?? []).map((id) => ({
            server_id: id,
            server_name: SERVERS.find((server) => server.id === id)?.name ?? id,
            plan_root: '/srv/shop-web/releases/r1',
            steps: [{ name: 'sync', command: 'rsync', timeout_s: 60 }],
            rollback_steps: [],
            notes: [],
          })),
        },
      })
    }
    if (path === '/api/v1/releases' && method === 'POST') {
      const body = JSON.parse(request.postData() || '{}')
      const release = {
        id: `rel-new-${state.releases.length + 1}`,
        app_id: body.app_id,
        template_id: body.template_id,
        template_name: TEMPLATES.find((template) => template.id === body.template_id)?.name ?? '',
        version: body.version,
        status: 'pending',
        strategy: body.strategy ?? 'all',
        canary_count: body.canary_count ?? 0,
        hold_seconds: body.hold_seconds ?? 0,
        concurrency: body.concurrency ?? 1,
        created_at: Date.now(),
        runs: (body.server_ids ?? []).map((id, index) => ({
          id: `run-new-${index + 1}`,
          release_id: 'pending',
          server_id: id,
          server_name: SERVERS.find((server) => server.id === id)?.name ?? id,
          status: 'pending',
          started_at: null,
          finished_at: null,
          message: 'queued',
          failed_step: null,
        })),
      }
      state.releases.unshift(release)
      return json(200, { data: { release, runs: release.runs } })
    }

    const logs = /^\/api\/v1\/releases\/([^/]+)\/runs\/([^/]+)\/logs$/.exec(path)
    if (logs && method === 'GET') {
      const serverId = decodeURIComponent(logs[2])
      const afterSeq = Number(url.searchParams.get('after_seq') ?? '0') || 0
      // 用例可以按请求次数往日志流里追加内容，模拟「服务器还在输出」。
      if (typeof state.onLogsCall === 'function') state.onLogsCall(state, serverId)
      const stream = state.logStreams?.[serverId] ?? [
        { seq: 1, ts: Date.now(), stream: 'stdout', chunk: 'deploy ok' },
      ]
      return json(200, { data: { logs: stream.filter((entry) => entry.seq > afterSeq) } })
    }

    const targets = /^\/api\/v1\/apps\/([^/]+)\/rollback-targets$/.exec(path)
    if (targets && method === 'GET') {
      return json(200, {
        data: [
          {
            release_id: 'rel-old',
            version: '1.3.0',
            created_at: Date.now() - 86_400_000,
            finished_at: Date.now() - 86_340_000,
            server_ids: ['srv-alpha'],
          },
        ],
      })
    }

    const detail = /^\/api\/v1\/releases\/([^/]+)$/.exec(path)
    if (detail && method === 'GET') {
      const found = state.releases.find((item) => item.id === decodeURIComponent(detail[1]))
      if (!found) return json(404, { error: { code: 'not_found' } })
      if (typeof state.onDetailCall === 'function') state.onDetailCall(state, found)
      const { runs, ...release } = found
      return json(200, { data: { release, runs } })
    }

    const action = /^\/api\/v1\/releases\/([^/]+)\/(retry|rollback|cancel)$/.exec(path)
    if (action && method === 'POST') {
      const id = decodeURIComponent(action[1])
      state.actions.push(`${action[2]} ${id}`)
      const found = state.releases.find((item) => item.id === id)
      if (!found) return json(404, { error: { code: 'not_found' } })
      if (action[2] === 'cancel') return route.fulfill({ status: 204, body: '' })
      return json(200, { data: { release: found, runs: found.runs } })
    }

    return json(404, { error: { code: 'not_found', message: `mock api 未覆盖 ${method} ${path}` } })
  })
}

/** 一次发布 5 台（3 成功 1 失败 1 取消），最后一台的服务器已被删除。 */
function fiveTargetRelease() {
  const now = Date.now()
  const statuses = ['success', 'success', 'success', 'failed', 'canceled']
  return {
    id: 'rel-five',
    app_id: 'app-shop',
    template_id: 'tpl-1',
    template_name: '二进制发布',
    version: '7.0.0',
    status: 'failed',
    strategy: 'all',
    canary_count: 0,
    hold_seconds: 0,
    concurrency: 2,
    created_at: now - 60_000,
    started_at: now - 60_000,
    finished_at: now - 30_000,
    runs: statuses.map((status, index) => ({
      id: `run-five-${index + 1}`,
      release_id: 'rel-five',
      server_id: index === 4 ? 'srv-gone' : `srv-five-${index + 1}`,
      server_name: index === 4 ? '' : `node-${index + 1}`,
      status,
      started_at: now - 60_000,
      finished_at: index === 2 ? null : now - 30_000,
      message: '',
      failed_step: status === 'failed' ? 'healthcheck' : null,
    })),
  }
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
  const state = {
    releases: makeReleases(),
    actions: [],
    releaseListCalls: 0,
    readOnly: false,
    permissions: null,
    appsFail: false,
    listFailNext: 0,
    logStreams: {},
    onListCall: null,
    onDetailCall: null,
    onLogsCall: null,
    legacyList: false,
    emptyReason: null,
    moreFailNext: 0,
  }

  try {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(context, state)
    const page = await context.newPage()
    page.on('pageerror', (error) => pageErrors.push(error.message))
    const calls = watchApiCalls(page)
    const posts = () => writes(calls).filter((call) => call.method === 'POST')

    await login(page, base, { password: PASSWORD })
    // 登录后默认落在 #/：首页总览会预取 /apps 等列表（照样留在 calls 里，不靠过滤抹掉）。
    // 等首页首屏（总览标题）渲染完记基线，之后只数发布列表页自己发的 /apps。
    await page.waitForSelector('.ls-adminpage__title', { timeout: 15000 })
    const callsSince = calls.length
    await page.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#releases-title', { timeout: 15000 })

    // 1) 列表渲染：三行 + 状态 + 进度 + 灰度徽标
    await page.waitForSelector('.ls-deploy__row[data-release-id="rel-canary"]', { timeout: 15000 })
    check('发布列表渲染三行', (await page.locator('.ls-deploy__row').count()) === 3)
    const canaryRow = await page.locator('.ls-deploy__row[data-release-id="rel-canary"]').innerText()
    check('运行中发布显示状态徽标', canaryRow.includes('发布中'))
    check('灰度发布显示 canary 进度', canaryRow.includes('灰度 1/2'))
    const failedRow = await page.locator('.ls-deploy__row[data-release-id="rel-failed"]').innerText()
    check('失败发布透出失败计数', failedRow.includes('失败'))

    // 1b) 应用列：列表接口只给 app_id，页面须用一次 /apps 的映射显示应用名
    await page.waitForFunction(
      () => (document.querySelector('.ls-deploy__row[data-release-id="rel-success"]')?.textContent ?? '').includes('shop-web-v2'),
      null,
      { timeout: 5000 },
    )
    const shopRow = await page.locator('.ls-deploy__row[data-release-id="rel-success"]').innerText()
    const apiRow = await page.locator('.ls-deploy__row[data-release-id="rel-failed"]').innerText()
    check(
      '列表应用列显示应用名而非 app_id',
      shopRow.includes('shop-web-v2') &&
        !shopRow.includes('app-shop') &&
        apiRow.includes('api-service') &&
        !apiRow.includes('app-api'),
      `${shopRow.replace(/\s+/g, ' ')} | ${apiRow.replace(/\s+/g, ' ')}`,
    )
    const listText = await page.locator('body').innerText()
    check('列表页不出现 app_id 形态文本', !/app-shop|app-api/.test(listText))
    const appsGets = (list) => list.filter((call) => call.method === 'GET' && call.path === '/api/v1/apps')
    // 抖动窗口：行渲染完再等一拍，任何轮询/按行补请求都会把增量推成 >1。
    await page.waitForTimeout(800)
    const appListGetsSettled = appsGets(calls.slice(callsSince))
    check(
      '列表只拉一次应用列表（不按行请求）',
      appListGetsSettled.length === 1,
      `目标页 ${appListGetsSettled.length} 次（首页预取 ${appsGets(calls.slice(0, callsSince)).length} 次，总计 ${calls.length} 条）`,
    )

    // 2) 搜索与状态筛选
    await page.fill('#releases-search', '2.1.0')
    await page.waitForTimeout(150)
    check('按版本搜索只剩一行', (await page.locator('.ls-deploy__row').count()) === 1)
    await page.fill('#releases-search', '')
    await page.selectOption('#releases-status', 'failed')
    await page.waitForTimeout(150)
    check('按状态筛选只剩失败行', (await page.locator('.ls-deploy__row').count()) === 1)
    check('筛选后出现清空入口', (await page.locator('#releases-filter-reset').count()) === 1)
    await page.click('#releases-filter-reset')
    await page.waitForTimeout(150)
    check('清空筛选恢复三行', (await page.locator('.ls-deploy__row').count()) === 3)

    // 3) 发起发布：必填校验 → 预览 → 提交 → 列表可见
    await page.click('#releases-new')
    await page.waitForSelector('[data-testid="release-form-dialog"]', { timeout: 5000 })
    await page.waitForFunction(
      () => document.querySelectorAll('#release-form-template option').length > 1,
      null,
      { timeout: 5000 },
    )
    check('打开弹窗后按需拉到模板与服务器', (await page.locator('#release-form-template option').count()) === 3)
    await page.click('#release-form-submit')
    await page.waitForTimeout(150)
    check('空表单出现字段错误', (await page.locator('[data-testid="release-form-dialog"] .ls-field__error').count()) >= 2)
    check('空表单不发 POST /releases', posts().length === 0, `${posts().length} 次`)

    await page.selectOption('#release-form-app', 'app-shop')
    await page.fill('#release-form-version', '2.0.0')
    await page.selectOption('#release-form-template', 'tpl-1')
    await page.locator('[data-testid="release-targets"] input[type="checkbox"]').first().check()
    await page.click('#release-form-preview')
    await page.waitForSelector('[data-testid="release-preview"]', { timeout: 5000 })
    const previewText = await page.locator('[data-testid="release-preview"]').innerText()
    check('发布计划预览展示目标与步数', previewText.includes('2.0.0') && previewText.includes('1 步'), previewText.replace(/\s+/g, ' '))

    await page.click('#release-form-submit')
    await page.waitForSelector('[data-testid="release-form-dialog"]', { state: 'detached', timeout: 5000 })
    await page.waitForTimeout(300)
    check('提交发出 1 次 POST /releases', posts().filter((call) => call.path === '/api/v1/releases').length === 1)
    check('新发布出现在列表', (await page.locator('.ls-deploy__row').count()) === 4)
    const createdNotice = await page.locator('.ls-ok-hint').innerText()
    check(
      '创建成功提示展示应用名而非 app_id',
      createdNotice.includes('shop-web-v2') && !createdNotice.includes('app-shop'),
      createdNotice.replace(/\s+/g, ' '),
    )

    // 4) 详情：步骤时间线 + 日志按需展开
    await page.goto(`${base}/#/releases/rel-success`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    check('详情渲染步骤时间线', (await page.locator('.ls-timeline__item').count()) === 1)
    const successTitle = await page.locator('#release-detail-title').innerText()
    check(
      '详情标题展示应用名而非 app_id',
      successTitle.includes('shop-web-v2') && !successTitle.includes('app-shop'),
      successTitle.replace(/\s+/g, ' '),
    )
    check(
      '时间线按服务器展示成功态',
      (await page.locator('[data-run-server="srv-alpha"]').innerText()).includes('alpha-node'),
    )
    check('统计区展示成功/失败/进行中', (await page.locator('.ls-deploy__stats').innerText()).includes('成功'))
    await page.locator('.ls-timeline__item .ls-btn').first().click()
    await page.waitForSelector('.ls-timeline__pre', { timeout: 5000 })
    check('查看日志按钮按需拉取并渲染', (await page.locator('.ls-timeline__pre').innerText()).includes('deploy ok'))

    // 5) 回滚二次确认：取消不发请求，确认才发
    const rollbackPosts = () => state.actions.filter((item) => item.startsWith('rollback')).length
    await page.locator('header .ls-btn', { hasText: '回滚' }).first().click()
    await page.waitForSelector('[data-testid="rollback-dialog"]', { timeout: 5000 })
    await page.waitForSelector('[data-testid="rollback-dialog"] input[type="radio"]', { timeout: 5000 })
    check('回滚弹窗列出可回滚版本', (await page.locator('[data-testid="rollback-dialog"] input[type="radio"]').count()) === 1)
    await page.locator('[data-testid="rollback-dialog"] input[type="radio"]').first().check()
    const rollbackText = await page.locator('[data-testid="rollback-dialog"]').innerText()
    check(
      '回滚弹窗写明应用名/目标版本/影响服务器',
      rollbackText.includes('shop-web') && rollbackText.includes('1.3.0') && rollbackText.includes('1 台'),
      rollbackText.replace(/\s+/g, ' ').slice(0, 80),
    )
    await page.locator('[data-testid="rollback-dialog"] .ls-modal__foot .ls-btn:not(.ls-btn--danger)').click()
    await page.waitForSelector('[data-testid="rollback-dialog"]', { state: 'detached', timeout: 5000 })
    await page.waitForTimeout(200)
    check('取消回滚不发请求', rollbackPosts() === 0, `${rollbackPosts()} 次`)
    await page.locator('header .ls-btn', { hasText: '回滚' }).first().click()
    await page.waitForSelector('[data-testid="rollback-dialog"] input[type="radio"]', { timeout: 5000 })
    await page.locator('[data-testid="rollback-dialog"] input[type="radio"]').first().check()
    await page.locator('[data-testid="rollback-dialog"] .ls-modal__foot .ls-btn--danger').click()
    await page.waitForSelector('[data-testid="rollback-dialog"]', { state: 'detached', timeout: 5000 })
    await page.waitForTimeout(200)
    check('确认回滚发出一次请求', rollbackPosts() === 1, `${rollbackPosts()} 次`)

    // 6) 详情只给 app_id 时也能用 api.apps() 兜底出应用名
    await page.goto(`${base}/#/releases/rel-failed`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    const fallbackTitle = await page.locator('#release-detail-title').innerText()
    check(
      '详情只给 app_id 时仍显示应用名（api.apps 兜底）',
      fallbackTitle.includes('api-service') && !fallbackTitle.includes('app-api'),
      fallbackTitle.replace(/\s+/g, ' '),
    )

    // 7) 中止进行中的发布：二次确认 + 取消不中止
    await page.goto(`${base}/#/releases/rel-canary`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    check('灰度发布时间线两台服务器', (await page.locator('.ls-timeline__item').count()) === 2)
    await page.locator('header .ls-btn--danger').click()
    await page.waitForSelector('[data-testid="release-cancel-dialog"]', { timeout: 5000 })
    check(
      '中止弹窗写明影响台数',
      (await page.locator('[data-testid="release-cancel-dialog"]').innerText()).includes('1'),
    )
    await page.locator('[data-testid="release-cancel-dialog"] .ls-modal__foot .ls-btn:not(.ls-btn--danger)').click()
    await page.waitForSelector('[data-testid="release-cancel-dialog"]', { state: 'detached', timeout: 5000 })
    check('取消中止不发请求', state.actions.filter((item) => item.startsWith('cancel')).length === 0)
    await page.locator('header .ls-btn--danger').click()
    await page.waitForSelector('[data-testid="release-cancel-dialog"]', { timeout: 5000 })
    await page.locator('[data-testid="release-cancel-dialog"] .ls-modal__foot .ls-btn--danger').click()
    await page.waitForSelector('[data-testid="release-cancel-dialog"]', { state: 'detached', timeout: 5000 })
    await page.waitForTimeout(200)
    check(
      '确认中止发出一次请求',
      state.actions.filter((item) => item.startsWith('cancel')).length === 1,
      state.actions.join(','),
    )

    // 8) 320px：列表页与详情页都不横向滚动
    await page.setViewportSize({ width: 320, height: 800 })
    await page.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('.ls-deploy__row', { timeout: 15000 })
    await page.waitForTimeout(200)
    const listOverflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
    check('320px 发布列表无横向滚动', listOverflow <= 1, `溢出 ${listOverflow}px`)
    await page.goto(`${base}/#/releases/rel-canary`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    await page.waitForTimeout(200)
    const detailOverflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
    check('320px 发布详情无横向滚动', detailOverflow <= 1, `溢出 ${detailOverflow}px`)
    await page.setViewportSize({ width: 1280, height: 900 })

    // 9) 无 deploy.write：写按钮隐藏且 0 写请求
    state.readOnly = true
    const viewerContext = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(viewerContext, state)
    const viewer = await viewerContext.newPage()
    viewer.on('pageerror', (error) => pageErrors.push(error.message))
    const viewerCalls = watchApiCalls(viewer)
    await login(viewer, base, { username: 'viewer', password: PASSWORD })
    await viewer.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await viewer.waitForSelector('.ls-deploy__row', { timeout: 15000 })
    check('只读账号能看到发布列表', (await viewer.locator('.ls-deploy__row').count()) >= 3)
    check('只读账号隐藏发起发布按钮', (await viewer.locator('#releases-new').count()) === 0)
    check('只读账号 0 写请求', writes(viewerCalls).length === 0, `${writes(viewerCalls).length} 次`)
    await viewerContext.close()

    // 10) 权限一致性：详情页与列表页同点 deploy.read；仅 server.read 不得绕过
    state.permissions = ['deploy.read']
    const deployOnlyContext = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(deployOnlyContext, state)
    const deployOnly = await deployOnlyContext.newPage()
    deployOnly.on('pageerror', (error) => pageErrors.push(error.message))
    const deployOnlyCalls = watchApiCalls(deployOnly)
    await login(deployOnly, base, { username: 'deploy-only', password: PASSWORD })
    await deployOnly.goto(`${base}/#/releases/rel-success`, { waitUntil: 'domcontentloaded' })
    await deployOnly.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    await deployOnly.waitForFunction(
      () => (document.querySelector('#release-detail-title')?.textContent ?? '').includes('1.4.2'),
      null,
      { timeout: 15000 },
    )
    check('仅 deploy.read 可进发布详情（未被重定向）', !deployOnly.url().includes('/forbidden'), deployOnly.url())
    check(
      '仅 deploy.read 发布详情渲染版本',
      (await deployOnly.locator('#release-detail-title').innerText()).includes('1.4.2'),
    )
    const releaseDetailGets = deployOnlyCalls.filter(
      (call) => call.method === 'GET' && call.path === '/api/v1/releases/rel-success',
    )
    check(
      '仅 deploy.read 发布详情发出 1 次 GET /releases/rel-success',
      releaseDetailGets.length === 1,
      `${releaseDetailGets.length} 次`,
    )
    await deployOnlyContext.close()

    state.permissions = ['server.read']
    const serverOnlyContext = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(serverOnlyContext, state)
    const serverOnly = await serverOnlyContext.newPage()
    serverOnly.on('pageerror', (error) => pageErrors.push(error.message))
    const serverOnlyCalls = watchApiCalls(serverOnly)
    await login(serverOnly, base, { username: 'server-only', password: PASSWORD })
    await serverOnly.goto(`${base}/#/releases/rel-success`, { waitUntil: 'domcontentloaded' })
    await serverOnly.waitForFunction(() => window.location.hash.startsWith('#/forbidden'), null, { timeout: 15000 })
    check('仅 server.read 进发布详情被重定向到 /forbidden', serverOnly.url().includes('/forbidden'), serverOnly.url())
    check(
      '仅 server.read 不请求 GET /releases/rel-success',
      serverOnlyCalls.every((call) => !(call.method === 'GET' && call.path === '/api/v1/releases/rel-success')),
      serverOnlyCalls.map((call) => call.path).join(','),
    )
    await serverOnlyContext.close()
    state.permissions = null

    // 11) 应用列表不可读（如仅 deploy.read）：列表主流程不受影响，应用列回退 app_id
    state.appsFail = true
    const noAppsContext = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(noAppsContext, state)
    const noApps = await noAppsContext.newPage()
    noApps.on('pageerror', (error) => pageErrors.push(error.message))
    await login(noApps, base, { username: 'deploy-only', password: PASSWORD })
    await noApps.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await noApps.waitForSelector('.ls-deploy__row[data-release-id="rel-success"]', { timeout: 15000 })
    check('应用列表不可读时发布列表仍渲染', (await noApps.locator('.ls-deploy__row').count()) === 4)
    const noAppsRow = await noApps.locator('.ls-deploy__row[data-release-id="rel-success"]').innerText()
    check('应用列表不可读时应用列回退 app_id', noAppsRow.includes('app-shop'), noAppsRow.replace(/\s+/g, ' '))
    check(
      '应用列表不可读时列表不显示加载失败',
      (await noApps.locator('.ls-notice--error').count()) === 0,
    )
    await noAppsContext.close()
    state.appsFail = false

    // 12) 实时刷新：列表状态自动推进 + 终态停表
    const env = { browser, base, pageErrors }
    const liveA = liveState([liveRelease()])
    const a = await openLivePage(env, liveA, '/releases')
    await a.page.waitForSelector('.ls-deploy__row[data-release-id="rel-live"]', { timeout: 15000 })
    check(
      '列表首屏显示发布中',
      (await a.page.locator('.ls-deploy__row[data-release-id="rel-live"]').innerText()).includes('发布中'),
    )
    check('存在进行中的发布时显示自动刷新指示', (await a.page.locator('[data-testid="releases-live"]').count()) === 1)
    // 基线渲染完成后再让「下一次列表请求」把状态推进到 success（模拟后端推进），
    // 这样断言的就是「不点刷新、只靠轮询」看到的更新。
    liveA.onListCall = (state) => {
      state.onListCall = null
      state.releases[0].status = 'success'
      state.releases[0].runs[0].status = 'success'
    }
    let autoUpdated = true
    await a.page
      .waitForFunction(
        () =>
          (
            document.querySelector('.ls-deploy__row[data-release-id="rel-live"]')?.textContent ?? ''
          ).includes('成功'),
        null,
        { timeout: 5000 },
      )
      .catch(() => {
        autoUpdated = false
      })
    check('不点刷新，列表状态在 3 秒内自动推进到成功', autoUpdated)
    const aAnnounce = await a.page.locator('[data-testid="releases-live-announcer"]').innerText()
    check('状态变化进入 aria-live 播报区', aAnnounce.includes('成功'), aAnnounce.replace(/\s+/g, ' '))
    await a.page.waitForTimeout(500)
    const callsAtTerminal = liveA.releaseListCalls
    await a.page.waitForTimeout(6000)
    check(
      '全部终态后停止轮询（Network 面板无新请求）',
      liveA.releaseListCalls === callsAtTerminal,
      `${callsAtTerminal} → ${liveA.releaseListCalls}`,
    )
    check('终态后自动刷新指示消失', (await a.page.locator('[data-testid="releases-live"]').count()) === 0)
    await a.context.close()

    // 13) 切后台暂停 / 切回前台立刻补一次
    const liveB = liveState([liveRelease()])
    const b = await openLivePage(env, liveB, '/releases', visibilityProbe)
    await b.page.waitForSelector('.ls-deploy__row[data-release-id="rel-live"]', { timeout: 15000 })
    await b.page.waitForFunction(() => true, null, { timeout: 1000 })
    const waitCalls = async (target, timeout) => {
      const deadline = Date.now() + timeout
      while (Date.now() < deadline) {
        if (liveB.releaseListCalls >= target) return true
        await b.page.waitForTimeout(100)
      }
      return false
    }
    const firstPoll = await waitCalls(2, 6000)
    check('进行中的发布触发第一次轮询', firstPoll, `${liveB.releaseListCalls} 次列表请求`)
    await b.page.evaluate(() => window.__setVisibility('hidden'))
    await b.page.waitForTimeout(300)
    const callsHidden = liveB.releaseListCalls
    await b.page.waitForTimeout(6000)
    check('页面不可见时轮询暂停', liveB.releaseListCalls === callsHidden, `${callsHidden} → ${liveB.releaseListCalls}`)
    await b.page.evaluate(() => window.__setVisibility('visible'))
    const resumed = await waitCalls(callsHidden + 1, 1500)
    check('切回前台立刻补一次刷新', resumed, `${callsHidden} → ${liveB.releaseListCalls}`)
    await b.context.close()

    // 14) 轮询失败可恢复：保留数据 + 重试入口 + 恢复后继续更新
    const liveC = liveState([liveRelease()])
    const c = await openLivePage(env, liveC, '/releases')
    await c.page.waitForSelector('.ls-deploy__row[data-release-id="rel-live"]', { timeout: 15000 })
    liveC.listFailNext = 1
    let pollErrorShown = true
    await c.page
      .waitForSelector('[data-testid="releases-poll-error"]', { timeout: 8000 })
      .catch(() => {
        pollErrorShown = false
      })
    check('轮询失败时出现重试入口', pollErrorShown)
    check('轮询失败不清空已有数据', (await c.page.locator('.ls-deploy__row[data-release-id="rel-live"]').count()) === 1)
    let pollRecovered = true
    await c.page
      .waitForSelector('[data-testid="releases-poll-error"]', { state: 'detached', timeout: 8000 })
      .catch(() => {
        pollRecovered = false
      })
    check('恢复后提示消失并继续更新', pollRecovered && (await c.page.locator('.ls-deploy__row').count()) === 1)
    await c.context.close()

    // 15) 详情页日志增量续读：只追加、不重复、终态停表
    const liveD = liveState([liveRelease()])
    liveD.logStreams = {
      'srv-beta': [{ seq: 1, ts: Date.now(), stream: 'stdout', chunk: 'step 1 done\n' }],
    }
    liveD.onLogsCall = (state, serverId) => {
      const stream = state.logStreams[serverId]
      if (!stream) return
      stream.push({ seq: stream.length + 1, ts: Date.now(), stream: 'stdout', chunk: `line ${stream.length + 1}\n` })
    }
    const d = await openLivePage(env, liveD, '/releases/rel-live')
    await d.page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    await d.page.locator('.ls-timeline__item .ls-btn').first().click()
    await d.page.waitForSelector('[data-testid="run-logs"]', { timeout: 5000 })
    const logsFirst = await d.page.locator('[data-testid="run-logs"]').innerText()
    check('展开日志先按 after_seq=0 拉全量', logsFirst.includes('step 1 done'), logsFirst.replace(/\s+/g, ' '))
    await d.page.waitForTimeout(3200)
    const logsSecond = await d.page.locator('[data-testid="run-logs"]').innerText()
    check(
      '日志在停留期间自动追加新行',
      logsSecond.includes('line 3') || logsSecond.includes('line 4'),
      logsSecond.replace(/\s+/g, ' '),
    )
    const logLines = logsSecond.split('\n').filter((line) => line.trim() !== '')
    check('日志无重复行', new Set(logLines).size === logLines.length, `${logLines.length} 行 / ${new Set(logLines).size} 唯一`)
    const logGets = d.calls.filter((call) => call.method === 'GET' && call.path.includes('/logs'))
    const afterSeqs = logGets.map((call) => Number(new URL(call.url).searchParams.get('after_seq') ?? '0'))
    check(
      '日志续读按已拿到的最大 seq 递增 after_seq',
      afterSeqs.length >= 2 && afterSeqs.every((seq, index) => index === 0 || seq >= afterSeqs[index - 1]),
      afterSeqs.join(','),
    )
    liveD.onLogsCall = null
    liveD.releases[0].status = 'success'
    liveD.releases[0].runs[0].status = 'success'
    let detailTerminal = true
    await d.page
      .waitForFunction(
        () => (document.querySelector('#release-detail-title')?.textContent ?? '').includes('成功'),
        null,
        { timeout: 5000 },
      )
      .catch(() => {
        detailTerminal = false
      })
    check('详情页状态在 3 秒内自动推进到成功', detailTerminal)
    const detailAnnounce = await d.page.locator('[data-testid="release-live-announcer"]').innerText()
    check('详情状态变化进入 aria-live 播报区', detailAnnounce.includes('成功'), detailAnnounce.replace(/\s+/g, ' '))
    await d.page.waitForTimeout(500)
    const detailGetsAtTerminal = d.calls.filter(
      (call) => call.method === 'GET' && call.path === '/api/v1/releases/rel-live',
    ).length
    const logGetsAtTerminal = d.calls.filter((call) => call.method === 'GET' && call.path.includes('/logs')).length
    await d.page.waitForTimeout(6000)
    const detailGetsAfter = d.calls.filter(
      (call) => call.method === 'GET' && call.path === '/api/v1/releases/rel-live',
    ).length
    const logGetsAfter = d.calls.filter((call) => call.method === 'GET' && call.path.includes('/logs')).length
    check(
      '详情终态后不再请求详情与日志',
      detailGetsAfter === detailGetsAtTerminal && logGetsAfter === logGetsAtTerminal,
      `详情 ${detailGetsAtTerminal}→${detailGetsAfter} / 日志 ${logGetsAtTerminal}→${logGetsAfter}`,
    )
    await d.context.close()

    // 16) 组件卸载后不留定时器：离开详情页不再请求该发布
    const liveE = liveState([liveRelease()])
    const e = await openLivePage(env, liveE, '/releases/rel-live')
    await e.page.waitForSelector('[data-testid="release-timeline"]', { timeout: 15000 })
    await e.page.waitForTimeout(3200)
    const detailCallsBeforeLeave = e.calls.filter(
      (call) => call.method === 'GET' && call.path === '/api/v1/releases/rel-live',
    ).length
    check('进行中的发布在详情页自动轮询', detailCallsBeforeLeave >= 2, `${detailCallsBeforeLeave} 次详情请求`)
    await e.page.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await e.page.waitForSelector('#releases-title', { timeout: 15000 })
    await e.page.waitForTimeout(5000)
    const detailCallsAfterLeave = e.calls.filter(
      (call) => call.method === 'GET' && call.path === '/api/v1/releases/rel-live',
    ).length
    check(
      '离开详情页后不再请求该发布（无遗留定时器）',
      detailCallsAfterLeave === detailCallsBeforeLeave,
      `${detailCallsBeforeLeave} → ${detailCallsAfterLeave}`,
    )
    await e.context.close()

    // 17) 游标分页：120 条 → 首屏 20、逐页追加到底、无重复无遗漏
    const manyState = liveState(makeManyReleases(120))
    const paged = await openLivePage(env, manyState, '/releases')
    await paged.page.waitForSelector('.ls-deploy__row', { timeout: 15000 })
    // 只取发布列表页自己发的分页请求：首页总览也会预取 /releases（limit=5），不混进来。
    const listCalls = (list) =>
      list.filter((call) => {
        if (call.method !== 'GET' || call.path !== '/api/v1/releases') return false
        return new URL(call.url).searchParams.get('limit') === '20'
      })
    const firstListCall = listCalls(paged.calls)[0]
    const firstParams = new URL(firstListCall.url).searchParams
    check(
      '首屏请求带 limit=20 且不带 cursor',
      firstParams.get('limit') === '20' && firstParams.get('cursor') === null,
      firstListCall.url,
    )
    const firstPageRows = await paged.page.locator('.ls-deploy__row').count()
    check('首屏只渲染 20 条', firstPageRows === 20, `${firstPageRows} 条`)
    check('有下一页时显示加载更多', (await paged.page.locator('#releases-load-more').count()) === 1)
    check(
      '计数文案说的是已加载而不是总数',
      (await paged.page.locator('[data-testid="releases-count"]').innerText()).includes('已加载 20 条'),
      await paged.page.locator('[data-testid="releases-count"]').innerText(),
    )
    let clicks = 0
    while (await paged.page.locator('#releases-load-more').count()) {
      const before = await paged.page.locator('.ls-deploy__row').count()
      await paged.page.click('#releases-load-more')
      // 每一页都必须真的新增行：若中间出现空页，这里会超时而不是默默通过。
      await paged.page.waitForFunction(
        (expected) => document.querySelectorAll('.ls-deploy__row').length > expected,
        before,
        { timeout: 5000 },
      )
      clicks += 1
      if (clicks > 10) break
    }
    const allIds = await paged.page.$$eval('.ls-deploy__row', (rows) => rows.map((row) => row.getAttribute('data-release-id')))
    check('翻到底共 120 条', allIds.length === 120, `${allIds.length} 条`)
    check('逐页追加无重复', new Set(allIds).size === 120, `唯一 ${new Set(allIds).size} 条`)
    check('has_more=false 后加载更多消失', (await paged.page.locator('#releases-load-more').count()) === 0)
    check(
      '到底后计数文案给总数',
      (await paged.page.locator('[data-testid="releases-count"]').innerText()).includes('共 120 条'),
      await paged.page.locator('[data-testid="releases-count"]').innerText(),
    )
    const pagedSeqs = listCalls(paged.calls).map((call) => new URL(call.url).searchParams.get('cursor'))
    check(
      '每次加载更多都带上一页的 next_cursor',
      pagedSeqs.length === 6 && pagedSeqs.slice(1).every((cursor) => cursor !== null && cursor !== ''),
      pagedSeqs.map((cursor) => (cursor === null ? '∅' : 'c')).join(','),
    )
    await paged.context.close()

    // 18) 状态筛选跨页保持：筛选下沉到服务端，第 2 页不空且条件不被丢掉
    const filterState = liveState(makeManyReleases(120))
    const filtered = await openLivePage(env, filterState, '/releases')
    await filtered.page.waitForSelector('.ls-deploy__row', { timeout: 15000 })
    await filtered.page.selectOption('#releases-status', 'failed')
    await filtered.page.waitForFunction(
      () => document.querySelectorAll('.ls-deploy__row').length === 20,
      null,
      { timeout: 5000 },
    )
    const filteredListCall = listCalls(filtered.calls).at(-1)
    check(
      '状态筛选传到服务端',
      new URL(filteredListCall.url).searchParams.get('status') === 'failed',
      filteredListCall.url,
    )
    await filtered.page.waitForSelector('#releases-load-more', { timeout: 5000 })
    await filtered.page.click('#releases-load-more')
    await filtered.page.waitForFunction(
      () => document.querySelectorAll('.ls-deploy__row').length === 40,
      null,
      { timeout: 5000 },
    )
    check('筛选后第 2 页非空（20 → 40 条）', (await filtered.page.locator('.ls-deploy__row').count()) === 40)
    check(
      '筛选条件翻页后仍保持',
      (await filtered.page.locator('#releases-status').inputValue()) === 'failed',
    )
    const pageTwoCall = listCalls(filtered.calls).at(-1)
    check(
      '第 2 页请求同时带 status 与 cursor',
      new URL(pageTwoCall.url).searchParams.get('status') === 'failed' &&
        Boolean(new URL(pageTwoCall.url).searchParams.get('cursor')),
      pageTwoCall.url,
    )
    const filteredRowsText = await filtered.page.locator('.ls-deploy__row').allInnerTexts()
    check(
      '翻页后每一行都满足状态筛选',
      filteredRowsText.every((text) => text.includes('失败')),
      filteredRowsText.slice(0, 1).join(' | ').replace(/\s+/g, ' ').slice(0, 80),
    )
    await filtered.context.close()

    // 19) 四态进度（合计等于总数）+ 目标服务器列可展开全量 + 已删除服务器 ID 兜底
    const fiveState = liveState([fiveTargetRelease()])
    const five = await openLivePage(env, fiveState, '/releases')
    await five.page.waitForSelector('.ls-deploy__row[data-release-id="rel-five"]', { timeout: 15000 })
    const fiveRow = five.page.locator('.ls-deploy__row[data-release-id="rel-five"]')
    const counts = await fiveRow.locator('.ls-relprogress__num').allInnerTexts()
    check('进度渲染四段', counts.length === 4, counts.join('/'))
    check('四段为 3/1/0/1（含已取消）', counts.join('/') === '3/1/0/1', counts.join('/'))
    check('进度合计等于总数', (await fiveRow.innerText()).includes('共 5 台'))
    check('取消态有 tooltip 解释', (await fiveRow.locator('.ls-relprogress').getAttribute('title') ?? '').includes('已取消'))
    const fiveText = await fiveRow.innerText()
    check('目标服务器列显示 5 台 + 前 3 个名称', fiveText.includes('5 台') && fiveText.includes('node-1') && fiveText.includes('node-3'), fiveText.replace(/\s+/g, ' ').slice(0, 120))
    await fiveRow.locator('.ls-reltargets__toggle').click()
    await five.page.waitForSelector('[id="release-targets-rel-five"] .ls-reltargets--expanded', { timeout: 5000 })
    const panel = five.page.locator('[id="release-targets-rel-five"]')
    await panel.locator('.ls-reltargets__item--expanded').first().waitFor({ timeout: 5000 })
    const panelItems = await panel.locator('.ls-reltargets__item--expanded').count()
    check('展开后列出全量 5 台', panelItems === 5, `${panelItems} 台`)
    check(
      '已删除服务器用 ID 兜底并标注',
      (await panel.innerText()).includes('srv-gone') && (await panel.innerText()).includes('服务器已删除'),
      (await panel.innerText()).replace(/\s+/g, ' ').slice(0, 120),
    )
    await five.context.close()

    // 20) 轮询只刷新已加载页：状态会更新，但分页位置不回退
    const pollState = liveState(makeManyReleases(40))
    pollState.releases[0].status = 'running'
    pollState.releases[0].runs[0].status = 'running'
    const sticky = await openLivePage(env, pollState, '/releases')
    await sticky.page.waitForSelector('.ls-deploy__row[data-release-id="rel-many-1"]', { timeout: 15000 })
    await sticky.page.click('#releases-load-more')
    await sticky.page.waitForFunction(() => document.querySelectorAll('.ls-deploy__row').length === 40, null, {
      timeout: 5000,
    })
    pollState.onListCall = (state) => {
      state.onListCall = null
      state.releases[0].status = 'success'
      state.releases[0].runs[0].status = 'success'
    }
    let polled = true
    await sticky.page
      .waitForFunction(
        () =>
          (document.querySelector('.ls-deploy__row[data-release-id="rel-many-1"]')?.textContent ?? '').includes(
            '成功',
          ),
        null,
        { timeout: 8000 },
      )
      .catch(() => {
        polled = false
      })
    check('轮询把进行中的发布推进到成功', polled)
    check(
      '轮询不清空已加载页（仍为 40 条）',
      (await sticky.page.locator('.ls-deploy__row').count()) === 40,
      `${await sticky.page.locator('.ls-deploy__row').count()} 条`,
    )
    const stickyIds = await sticky.page.$$eval('.ls-deploy__row', (rows) =>
      rows.map((row) => row.getAttribute('data-release-id')),
    )
    check(
      '轮询后分页位置不回退（首行尾行不变）',
      stickyIds[0] === 'rel-many-1' && stickyIds.at(-1) === 'rel-many-40',
      `${stickyIds[0]} … ${stickyIds.at(-1)}`,
    )
    await sticky.context.close()

    // 21) 旧响应兼容：无 runs_summary / targets 时降级标注，绝不显示 0
    const legacyState = liveState(makeReleases())
    legacyState.legacyList = true
    const legacy = await openLivePage(env, legacyState, '/releases')
    await legacy.page.waitForSelector('.ls-deploy__row[data-release-id="rel-success"]', { timeout: 15000 })
    const legacyRow = legacy.page.locator('.ls-deploy__row[data-release-id="rel-success"]')
    const legacyCounts = await legacyRow.locator('.ls-relprogress__num').allInnerTexts()
    check('旧响应按 run 明细统计进度', legacyCounts.join('/') === '1/0/0/0', legacyCounts.join('/'))
    check('旧响应标注统计来源', (await legacyRow.innerText()).includes('按明细统计'))
    const legacyText = await legacyRow.innerText()
    check(
      '无 targets 时目标服务器列给占位而非 0 台',
      legacyText.includes('目标服务器不可用') && !legacyText.includes('0 台'),
      legacyText.replace(/\s+/g, ' ').slice(0, 120),
    )
    await legacy.context.close()

    // 22) 空列表仍按 empty_reason 区分「授权范围为空」与「范围内暂无记录」
    const emptyScope = liveState([])
    emptyScope.emptyReason = 'scope_empty'
    const emptyScopePage = await openLivePage(env, emptyScope, '/releases')
    await emptyScopePage.page.waitForSelector('.ls-empty__title', { timeout: 15000 })
    const emptyScopeTitle = await emptyScopePage.page.locator('.ls-empty__title').innerText()
    check('范围为空时空态说明是授权范围问题', emptyScopeTitle.includes('授权'), emptyScopeTitle)
    check(
      '范围为空时不引导发起发布',
      (await emptyScopePage.page.locator('.ls-empty .ls-btn--primary').count()) === 0,
    )
    await emptyScopePage.context.close()

    const emptyNoMatch = liveState([])
    emptyNoMatch.emptyReason = 'scope_no_match'
    const emptyNoMatchPage = await openLivePage(env, emptyNoMatch, '/releases')
    await emptyNoMatchPage.page.waitForSelector('.ls-empty__title', { timeout: 15000 })
    const emptyNoMatchTitle = await emptyNoMatchPage.page.locator('.ls-empty__title').innerText()
    check(
      '范围内无记录与范围为空文案不同',
      emptyNoMatchTitle !== emptyScopeTitle && emptyNoMatchTitle.includes('暂无发布'),
      emptyNoMatchTitle,
    )
    await emptyNoMatchPage.context.close()

    // 23) 加载更多失败：只报这一页，已加载记录不清空且可重试
    const moreFail = liveState(makeManyReleases(60))
    const moreFailPage = await openLivePage(env, moreFail, '/releases')
    await moreFailPage.page.waitForSelector('#releases-load-more', { timeout: 15000 })
    moreFail.moreFailNext = 1
    await moreFailPage.page.click('#releases-load-more')
    await moreFailPage.page.waitForSelector('[data-testid="releases-more-error"]', { timeout: 5000 })
    check('加载更多失败给出错误提示', (await moreFailPage.page.locator('[data-testid="releases-more-error"]').count()) === 1)
    check(
      '加载更多失败不清空已加载记录',
      (await moreFailPage.page.locator('.ls-deploy__row').count()) === 20,
      `${await moreFailPage.page.locator('.ls-deploy__row').count()} 条`,
    )
    await moreFailPage.page.locator('[data-testid="releases-more-error"] .ls-btn').click()
    await moreFailPage.page.waitForFunction(() => document.querySelectorAll('.ls-deploy__row').length === 40, null, {
      timeout: 5000,
    })
    check('重试后继续追加成功', (await moreFailPage.page.locator('.ls-deploy__row').count()) === 40)
    await moreFailPage.context.close()

    check('无未捕获异常', pageErrors.length === 0, pageErrors.join(' / ').slice(0, 160))
    await context.close()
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
