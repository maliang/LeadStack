#!/usr/bin/env node
/**
 * 服务器详情「数据库备份」tab 执行历史冒烟（hermetic：Playwright 无头 + 内存 mock API，不碰真后端）。
 *
 * 覆盖 IDE-36：
 *   1. 每个配置卡片下都有「执行历史」区块；8 条历史全部可见（7 成功 1 失败），
 *      触发方式 / 起止时间 / 耗时 / 结果 / 文件名 / 大小 / 失败原因齐全；
 *   2. 文件已清理：条目仍在、下载按钮 disabled + aria-disabled、同行有可见说明；
 *   3. 游标分页：首屏 20，「加载更多」按 next_cursor 追加，翻到底无重复；
 *   4. 历史接口失败只让该区块报错（可重试），配置表单与「立即执行」照常可用；
 *   5. 无 server.read：路由拦截到无权限页，零备份请求；只有 server.read 时：
 *      历史只读、可下载，配置表单不渲染并给出权限说明；
 *   6. 执行后历史刷新（新记录置顶）；320px 历史表转卡片、无页面级横向滚动。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-server-backups.mjs [--headed]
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

const CONFIG_APP = 'cfg-app'
const CONFIG_IDLE = 'cfg-idle'
const CONFIG_MANY = 'cfg-many'

function config(id, databases, enabled) {
  const now = Date.now()
  return {
    id,
    server_id: 'srv-alpha',
    databases,
    host: '127.0.0.1',
    port: 3306,
    username: 'backup',
    interval_hours: 24,
    retention: 7,
    enabled,
    last_run_at: now - 3_600_000,
    next_run_at: now + 82_800_000,
    last_error: null,
    created_at: now - 30 * 86_400_000,
    updated_at: now - 3_600_000,
  }
}

/**
 * 后端 `GET .../runs` 的形状：字段与 0022 迁移的列一一对应 + 读取时 stat 出的
 * `files[].available`，外加派生的 `duration_ms`（执行中为 null）。
 */
function runEntry(entry) {
  return {
    id: entry.id,
    config_id: entry.config_id,
    server_id: 'srv-alpha',
    trigger: entry.trigger,
    started_at: entry.started_at,
    finished_at: entry.finished_at ?? null,
    duration_ms:
      entry.duration_ms ??
      (entry.finished_at ? entry.finished_at - entry.started_at : null),
    result: entry.result,
    file_name: entry.file_name ?? null,
    size_bytes: entry.size_bytes ?? 0,
    files: entry.files ?? [],
    error: entry.error ?? null,
    created_at: entry.started_at,
  }
}

/** 8 条历史：7 成功（含 1 条文件已被保留策略清理）+ 1 失败。 */
function appRuns(now) {
  return [
    // 最新一条：手动执行成功，文件仍在磁盘上
    runEntry({
      id: 'run-manual-ok',
      config_id: CONFIG_APP,
      trigger: 'manual',
      started_at: now - 3_600_000,
      finished_at: now - 3_600_000 + 62_000,
      duration_ms: 62_000,
      result: 'success',
      file_name: 'app_prod-1209.sql.gz',
      size_bytes: 12_900_000,
      files: [{ name: 'app_prod-1209.sql.gz', size_bytes: 12_900_000, available: true }],
    }),
    // 失败：有失败原因，无文件
    runEntry({
      id: 'run-failed',
      config_id: CONFIG_APP,
      trigger: 'scheduled',
      started_at: now - 7_200_000,
      finished_at: now - 7_200_000 + 8_000,
      duration_ms: 8_000,
      result: 'failed',
      error: "mysqldump: Got error: 1045: Access denied for user 'backup'@'127.0.0.1' (using password: YES)",
    }),
    // 成功但文件已被保留策略清理：条目保留、不可下载
    runEntry({
      id: 'run-pruned',
      config_id: CONFIG_APP,
      trigger: 'scheduled',
      started_at: now - 86_400_000,
      finished_at: now - 86_400_000 + 220_000,
      duration_ms: 220_000,
      result: 'success',
      file_name: 'app_prod-1207.sql.gz',
      size_bytes: 12_100_000,
      files: [{ name: 'app_prod-1207.sql.gz', size_bytes: 12_100_000, available: false }],
    }),
    ...Array.from({ length: 5 }, (_, index) =>
      runEntry({
        id: `run-old-${index + 1}`,
        config_id: CONFIG_APP,
        trigger: 'scheduled',
        started_at: now - (index + 2) * 86_400_000,
        finished_at: now - (index + 2) * 86_400_000 + 180_000,
        duration_ms: 180_000,
        result: 'success',
        file_name: `app_prod-120${6 - index}.sql.gz`,
        size_bytes: 11_000_000,
        files: [
          { name: `app_prod-120${6 - index}.sql.gz`, size_bytes: 11_000_000, available: true },
        ],
      }),
    ),
  ]
}

/** 45 条历史：第 1 页 20 条，三页读完，最后一页 5 条。 */
function manyRuns(now) {
  return Array.from({ length: 45 }, (_, index) =>
    runEntry({
      id: `run-many-${String(index + 1).padStart(2, '0')}`,
      config_id: CONFIG_MANY,
      trigger: index % 2 === 0 ? 'scheduled' : 'manual',
      started_at: now - index * 3_600_000,
      finished_at: now - index * 3_600_000 + 90_000,
      duration_ms: 90_000,
      result: 'success',
      file_name: `many-${index + 1}.sql.gz`,
      size_bytes: 1_000_000 + index,
      files: [{ name: `many-${index + 1}.sql.gz`, size_bytes: 1_000_000 + index, available: true }],
    }),
  )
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
    permissions: state.permissions ?? ['server.read', 'server.write', 'deploy.read'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

function liveState(runsByConfig, configIds = [CONFIG_APP, CONFIG_IDLE]) {
  return {
    runsByConfig,
    configIds,
    permissions: null,
    /** 每次历史请求的 {configId, limit, cursor}（断言 limit / cursor 真的发出去了） */
    runsCalls: [],
    backupCalls: 0,
    /** 每个配置剩余的历史失败次数（验证"只影响该区"） */
    failRuns: {},
    moreFail: 0,
    runCalls: 0,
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
    if (path === '/api/v1/servers/srv-alpha' && method === 'GET') {
      return json(200, { data: SERVER })
    }
    if (/^\/api\/v1\/servers\/[^/]+\/metrics$/.test(path) && method === 'GET') {
      return json(200, { data: { series: [], step: 'raw' } })
    }
    if (path === '/api/v1/checks' && method === 'GET') {
      return json(200, { data: [] })
    }

    if (path === '/api/v1/servers/srv-alpha/database-backups' && method === 'GET') {
      state.backupCalls += 1
      return json(200, {
        data: state.configIds.map((id) =>
          config(id, id === CONFIG_MANY ? ['app_many'] : id === CONFIG_IDLE ? ['app_idle'] : ['app_prod', 'app_logs'], id !== CONFIG_IDLE),
        ),
      })
    }

    const filesMatch = /^\/api\/v1\/servers\/srv-alpha\/database-backups\/([^/]+)\/files$/.exec(path)
    if (filesMatch && method === 'GET') {
      state.backupCalls += 1
      const configId = filesMatch[1]
      return json(200, {
        data:
          configId === CONFIG_APP
            ? [{ name: 'app_prod-1209.sql.gz', size: 12_900_000, mod_time: Date.now() - 3_600_000 }]
            : [],
      })
    }

    const runsMatch = /^\/api\/v1\/servers\/srv-alpha\/database-backups\/([^/]+)\/runs$/.exec(path)
    if (runsMatch && method === 'GET') {
      const configId = runsMatch[1]
      const limitParam = url.searchParams.get('limit')
      const cursorParam = url.searchParams.get('cursor')
      state.runsCalls.push({ configId, limit: limitParam, cursor: cursorParam })
      if ((state.failRuns[configId] ?? 0) > 0) {
        state.failRuns[configId] -= 1
        return json(500, { error: { code: 'internal', message: 'mock 500' } })
      }
      if (cursorParam && state.moreFail > 0) {
        state.moreFail -= 1
        return json(500, { error: { code: 'internal', message: 'mock load-more 500' } })
      }
      const rows = state.runsByConfig[configId] ?? []
      if (!limitParam && !cursorParam) return json(200, { data: rows })
      const limit = Math.min(Math.max(Number(limitParam) || 20, 1), 50)
      const offset = decodeCursor(cursorParam)
      const page = rows.slice(offset, offset + limit)
      const hasMore = offset + page.length < rows.length
      return json(200, {
        data: page,
        page: { has_more: hasMore, next_cursor: hasMore ? encodeCursor(offset + page.length) : null },
      })
    }

    const runMatch = /^\/api\/v1\/servers\/srv-alpha\/database-backups\/([^/]+)\/run$/.exec(path)
    if (runMatch && method === 'POST') {
      const configId = runMatch[1]
      state.runCalls += 1
      const now = Date.now()
      const name = `app_prod-${new Date(now).toISOString().slice(0, 10)}.sql.gz`
      // 真后端执行是同步的：新记录落库后才返回，所以历史里应立刻看到这条。
      const rows = state.runsByConfig[configId] ?? []
      rows.unshift(
        runEntry({
          id: 'run-just-now',
          config_id: configId,
          trigger: 'manual',
          started_at: now,
          finished_at: now + 45_000,
          duration_ms: 45_000,
          result: 'success',
          file_name: name,
          size_bytes: 12_500_000,
          files: [{ name, size_bytes: 12_500_000, available: true }],
        }),
      )
      state.runsByConfig[configId] = rows
      return json(200, { data: { files: [name] } })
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
  await page.goto(`${env.base}/#${hash}`, { waitUntil: 'domcontentloaded' })
  return { context, page, calls }
}

function runsCallsFor(state, configId) {
  return state.runsCalls.filter((call) => call.configId === configId)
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
    /** 主状态：cfg-app 8 条历史 + cfg-idle 空历史。cfg-many 由分页用例单独建。 */
    function mainState() {
      return liveState({
        [CONFIG_APP]: appRuns(Date.now()),
        [CONFIG_IDLE]: [],
      })
    }

    // 1) 主路径：8 条历史全部可见（7 成功 1 失败），字段齐全
    const state = mainState()
    const main = await openPage(env, state, '/servers/srv-alpha?tab=backups')
    await main.page.waitForSelector(`[data-testid="db-history-${CONFIG_APP}"]`, { timeout: 15000 })
    await main.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="db-run-run-old-5"]').length === 1,
      null,
      { timeout: 15000 },
    )
    check(
      '每个配置卡片下都有执行历史区块',
      (await main.page.locator('[data-testid^="db-history-cfg-"]').count()) === 2,
      `${await main.page.locator('[data-testid^="db-history-cfg-"]').count()} 个`,
    )
    check(
      '8 条历史全部可见（7 成功 1 失败）',
      (await main.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()) === 8,
      `${await main.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()} 条`,
    )
    check(
      '历史请求带 limit 且首屏不带 cursor',
      runsCallsFor(state, CONFIG_APP)[0]?.limit === '20' && !runsCallsFor(state, CONFIG_APP)[0]?.cursor,
      JSON.stringify(runsCallsFor(state, CONFIG_APP)[0]),
    )

    const failedText = await main.page.locator('[data-testid="db-run-run-failed"]').innerText()
    check('失败原因展示', failedText.includes('Access denied'), failedText.replace(/\s+/g, ' ').slice(0, 120))
    check('失败结果标签', failedText.includes('失败'))
    check(
      '失败原因可展开全部',
      (await main.page.locator('[data-testid="db-run-run-failed"] button[aria-expanded="false"]').count()) === 1,
    )
    await main.page.locator('[data-testid="db-run-run-failed"] button[aria-expanded="false"]').click()
    check(
      '展开后 aria-expanded=true',
      (await main.page.locator('[data-testid="db-run-run-failed"] button[aria-expanded="true"]').count()) === 1,
    )

    const manualText = await main.page.locator('[data-testid="db-run-run-manual-ok"]').innerText()
    check('触发方式（手动）可见', manualText.includes('手动'), manualText.replace(/\s+/g, ' ').slice(0, 80))
    check('耗时可见', /分钟|秒/.test(manualText), manualText.replace(/\s+/g, ' ').slice(0, 120))
    check('文件名与大小可见', manualText.includes('app_prod-1209.sql.gz') && /MB/.test(manualText))
    check(
      '定时触发也进历史',
      (await main.page.locator('[data-testid="db-run-run-pruned"]').innerText()).includes('定时'),
    )

    // 2) 文件已清理：条目仍在、下载置灰、同行可见说明
    const prunedRow = main.page.locator('[data-testid="db-run-run-pruned"]')
    const prunedText = await prunedRow.innerText()
    check('已清理条目仍在', (await prunedRow.count()) === 1)
    const disabledDownload = prunedRow.locator('button[aria-disabled="true"]')
    check('已清理文件下载按钮禁用', (await disabledDownload.count()) === 1)
    check('禁用按钮带 aria-disabled 与 aria-label', (await disabledDownload.getAttribute('aria-label')) === '不可下载：文件已清理')
    check('已清理有可见说明（不只靠 title）', prunedText.includes('文件已清理'))
    check(
      '现存文件可下载',
      (await main.page.locator('[data-testid="db-run-run-manual-ok"] button[aria-disabled="true"]').count()) === 0,
    )

    // 3) 空配置：明确空态 + 引导入口
    const emptyText = await main.page.locator(`[data-testid="db-history-empty-${CONFIG_IDLE}"]`).innerText()
    check('空态给出明确文案', emptyText.includes('还没有执行记录'), emptyText.replace(/\s+/g, ' '))
    check('空态给「开始备份并下载」引导', emptyText.includes('开始备份并下载'))
    check(
      '空配置不渲染表格',
      (await main.page.locator(`[data-testid="db-history-${CONFIG_IDLE}"] table`).count()) === 0,
    )

    // 4) 立即执行后历史刷新，新记录置顶
    await main.page.locator(`[data-config-id="${CONFIG_APP}"] .ls-db-backup__actions .ls-btn`).first().click()
    await main.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="db-run-run-just-now"]').length === 1,
      null,
      { timeout: 15000 },
    )
    check('执行后历史刷新出新记录', (await main.page.locator('[data-testid="db-run-run-just-now"]').count()) === 1)
    check('新记录排在第一条', (await main.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).first().getAttribute('data-testid')) === 'db-run-run-just-now')
    check(
      '执行后共 9 条',
      (await main.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()) === 9,
      `${await main.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()} 条`,
    )
    check('执行接口只发一次', state.runCalls === 1, `${state.runCalls} 次`)

    // 5) 320px：历史表转卡片，不制造页面级横向滚动
    await main.page.setViewportSize({ width: 320, height: 720 })
    await main.page.waitForTimeout(200)
    const overflow = await pageOverflow(main.page)
    check('320px 备份 tab 无页面级横向滚动', overflow <= 0, `溢出 ${overflow}px`)
    await main.page.setViewportSize({ width: 1280, height: 900 })
    await main.context.close()

    // 6) 历史接口失败：只该区报错（可重试），配置表单与立即执行仍可用
    const failState = mainState()
    failState.failRuns = { [CONFIG_APP]: 1 }
    const failing = await openPage(env, failState, '/servers/srv-alpha?tab=backups')
    await failing.page.waitForSelector(`[data-testid="db-history-error-${CONFIG_APP}"]`, { timeout: 15000 })
    check('历史失败给出区块级错误', (await failing.page.locator(`[data-testid="db-history-error-${CONFIG_APP}"]`).count()) === 1)
    check(
      '同一页另一个配置的历史不受影响',
      (await failing.page.locator(`[data-testid="db-history-empty-${CONFIG_IDLE}"]`).count()) === 1,
    )
    check(
      '历史失败不影响配置表单',
      (await failing.page.locator('#db-backup-submit').isEnabled()) &&
        (await failing.page.locator('#db-backup-databases').count()) === 1,
    )
    check(
      '历史失败不影响「立即执行」',
      await failing.page.locator(`[data-config-id="${CONFIG_APP}"] .ls-db-backup__actions .ls-btn`).first().isEnabled(),
    )
    await failing.page.locator(`[data-testid="db-history-error-${CONFIG_APP}"] .ls-btn`).click()
    await failing.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="db-run-run-manual-ok"]').length === 1,
      null,
      { timeout: 15000 },
    )
    check('重试后历史恢复', (await failing.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()) === 8)
    await failing.context.close()

    // 7) 只有 server.read：历史只读可见可下载，配置表单不渲染并给出权限说明
    const readOnly = mainState()
    readOnly.permissions = ['server.read']
    const readOnlyPage = await openPage(env, readOnly, '/servers/srv-alpha?tab=backups')
    await readOnlyPage.page.waitForSelector('[data-testid="db-backup-readonly"]', { timeout: 15000 })
    const readOnlyText = await readOnlyPage.page.locator('[data-testid="db-backup-readonly"]').innerText()
    check('只读说明提到 server.write / server.read', /server\.(write|read)/.test(readOnlyText), readOnlyText.replace(/\s+/g, ' ').slice(0, 120))
    check(
      '只读时执行历史仍可见',
      (await readOnlyPage.page.locator(`[data-testid="db-history-${CONFIG_APP}"] tbody tr`).count()) === 8,
    )
    check('只读时可下载现存文件', (await readOnlyPage.page.locator('[data-testid="db-run-run-manual-ok"] button[aria-disabled="true"]').count()) === 0)
    check('只读时不渲染配置表单', (await readOnlyPage.page.locator('#db-backup-submit').count()) === 0)
    check(
      '只读时不渲染增删改按钮',
      (await readOnlyPage.page.locator(`[data-config-id="${CONFIG_APP}"] .ls-db-backup__actions .ls-btn:not([disabled])`).count()) === 0,
    )
    await readOnlyPage.context.close()

    // 8) 无 server.read：路由拦截到无权限页，且零备份请求
    const noRead = mainState()
    noRead.permissions = ['deploy.read']
    const denied = await openPage(env, noRead, '/servers/srv-alpha?tab=backups')
    await denied.page.waitForTimeout(800)
    check(
      '无 server.read 时被路由拦到无权限页',
      denied.page.url().includes('/forbidden'),
      denied.page.url().slice(denied.page.url().indexOf('#')),
    )
    check(
      '无 server.read 时零备份请求',
      denied.calls.filter((call) => call.path.includes('database-backups')).length === 0,
      `${denied.calls.filter((call) => call.path.includes('database-backups')).length} 次`,
    )
    await denied.context.close()

    // 9) 游标分页：20 → 40 → 45，无重复，翻页请求带 cursor
    const many = liveState({ [CONFIG_MANY]: manyRuns(Date.now()) }, [CONFIG_MANY])
    const paged = await openPage(env, many, '/servers/srv-alpha?tab=backups')
    await paged.page.waitForSelector(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`, { timeout: 15000 })
    check('首屏 20 条', (await paged.page.locator(`[data-testid="db-history-${CONFIG_MANY}"] tbody tr`).count()) === 20)
    await paged.page.click(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`)
    await paged.page.waitForFunction(
      () => document.querySelectorAll('[data-testid^="db-run-run-many-"]').length === 40,
      null,
      { timeout: 15000 },
    )
    check('第二页共 40 条', (await paged.page.locator('[data-testid^="db-run-run-many-"]').count()) === 40)
    await paged.page.click(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`)
    await paged.page.waitForFunction(
      () => document.querySelectorAll('[data-testid^="db-run-run-many-"]').length === 45,
      null,
      { timeout: 15000 },
    )
    check('翻到底共 45 条', (await paged.page.locator('[data-testid^="db-run-run-many-"]').count()) === 45)
    const ids = await paged.page
      .locator('[data-testid^="db-run-run-many-"]')
      .evaluateAll((nodes) => nodes.map((node) => node.getAttribute('data-testid')))
    check('翻页无重复', new Set(ids).size === ids.length, `${ids.length} 条 / ${new Set(ids).size} 个 id`)
    check(
      '翻页请求带 cursor 与 limit',
      runsCallsFor(many, CONFIG_MANY)[1]?.cursor && runsCallsFor(many, CONFIG_MANY)[1]?.limit === '20',
      JSON.stringify(runsCallsFor(many, CONFIG_MANY)[1]),
    )
    check(
      '到底后「加载更多」消失',
      (await paged.page.locator(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`).count()) === 0,
    )
    await paged.context.close()

    // 10) 加载更多失败：保留已加载记录，只报该页并可重试
    const moreFail = liveState({ [CONFIG_MANY]: manyRuns(Date.now()) }, [CONFIG_MANY])
    const moreFailPage = await openPage(env, moreFail, '/servers/srv-alpha?tab=backups')
    await moreFailPage.page.waitForSelector(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`, { timeout: 15000 })
    moreFail.moreFail = 1
    await moreFailPage.page.click(`[data-testid="db-history-load-more-${CONFIG_MANY}"]`)
    await moreFailPage.page.waitForSelector(`[data-testid="db-history-more-error-${CONFIG_MANY}"]`, { timeout: 15000 })
    check(
      '加载更多失败不清空已加载记录',
      (await moreFailPage.page.locator('[data-testid^="db-run-run-many-"]').count()) === 20,
      `${await moreFailPage.page.locator('[data-testid^="db-run-run-many-"]').count()} 条`,
    )
    await moreFailPage.page.locator(`[data-testid="db-history-more-error-${CONFIG_MANY}"] .ls-btn`).click()
    await moreFailPage.page.waitForFunction(
      () => document.querySelectorAll('[data-testid^="db-run-run-many-"]').length === 40,
      null,
      { timeout: 15000 },
    )
    check('重试后继续追加', (await moreFailPage.page.locator('[data-testid^="db-run-run-many-"]').count()) === 40)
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
