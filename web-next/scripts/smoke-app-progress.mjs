#!/usr/bin/env node
/**
 * IDE-33 应用列表两列 + 应用详情统一进度/目标服务器列冒烟（hermetic：Playwright 无头 + 内存 mock）。
 *
 * 覆盖的验收标准（与 issue 一一对应）：
 * 1. 最近发布：有发布 → 版本 / 状态 / 相对时间；无发布（字段为 null）→「暂无发布」；
 *    字段缺失（旧后端）→「—」+「最近发布不可用」，且**不**混成「暂无发布」。
 * 2. 服务器数：绑定标签命中 3 台 → 3 + 「按标签命中」；未绑定标签 → 可见总数 + 「按全部可见服务器计算」；
 *    标签未命中 → 0（合法 0）+「标签未命中任何服务器」；字段缺失 → 「—」+ 加载失败 + 重试，**绝不显示 0**。
 * 3. 应用详情：最新发布卡片与历史表格都用统一进度组件（四态 + 合计），5 台（3 成功 1 失败 1 取消）
 *    渲染 3 / 1 / 0 / 1 且合计 5。
 * 4. 目标服务器列：8 台 → 「8 台」+ 前 3 个名称 + 展开全部；展开后全量 8 台；已删服务器用 ID 兜底。
 * 5. 旧响应兼容：没有 runs_summary / targets 的发布显示「暂无进度数据」/「目标服务器不可用」。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-app-progress.mjs [--headed]
 */
import { mkdirSync } from 'node:fs'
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
/** --shots <dir>：把关键界面截图落盘，作为交付证据（默认不截图）。 */
const SHOT_DIR = flag('shots', '')
const TOKEN = 'smoke-password-smoke-token'
const PASSWORD = 'smoke-servers-password'

const NOW = Date.now()

function makeServers() {
  return [
    { id: 'srv-1', name: 'web-01', host: '10.0.0.11', status: 'online', tags: ['web'] },
    { id: 'srv-2', name: 'web-02', host: '10.0.0.12', status: 'online', tags: ['web'] },
    { id: 'srv-3', name: 'web-03', host: '10.0.0.13', status: 'offline', tags: ['web'] },
  ]
}

/**
 * 四个应用覆盖「两列」的全部状态：
 * - app-web：有发布 + 绑定标签命中 3 台
 * - app-unbound：无发布（字段存在且为 null）+ 未绑定标签（可见总数 5）
 * - app-zero：标签未命中（合法的 0）
 * - app-legacy：旧后端，两个字段都不存在
 */
function makeApps() {
  return [
    {
      id: 'app-web',
      name: 'shop-web',
      slug: 'shop-web',
      root: '/srv/shop-web',
      deploy_mode: 'release',
      server_tags: ['web'],
      server_count: 3,
      release_count: 2,
      last_release: { id: 'rel-1', version: '1.4.2', status: 'success', created_at: NOW - 3_600_000 },
    },
    {
      id: 'app-unbound',
      name: 'api-service',
      slug: 'api-service',
      root: '/srv/api',
      deploy_mode: 'inplace',
      server_tags: [],
      server_count: 5,
      release_count: 0,
      last_release: null,
    },
    {
      id: 'app-zero',
      name: 'gpu-app',
      slug: 'gpu-app',
      root: '/srv/gpu',
      deploy_mode: 'release',
      server_tags: ['gpu'],
      server_count: 0,
      release_count: 1,
      last_release: { id: 'rel-0', version: '0.9.0', status: 'canceled', created_at: NOW - 7_200_000 },
    },
    {
      id: 'app-legacy',
      name: 'legacy-app',
      slug: 'legacy-app',
      root: '/srv/legacy',
      deploy_mode: 'release',
      server_tags: [],
      release_count: 0,
    },
    {
      id: 'app-five',
      name: 'report-web',
      slug: 'report-web',
      root: '/srv/report',
      deploy_mode: 'release',
      server_tags: ['web'],
      server_count: 3,
      release_count: 1,
      last_release: { id: 'rel-3', version: '2.0.0', status: 'failed', created_at: NOW - 1_800_000 },
    },
  ]
}

/**
 * 发布列表（按 app_id 区分）：
 * - app-web 的 rel-1：8 台目标，四态 5/1/1/1（合计 8，与 target_count 一致）
 * - app-web 的 rel-2：旧响应，既没有 runs_summary 也没有 targets，用来断言降级而不是显示 0
 * - app-five 的 rel-3：5 台目标，四态 3/1/0/1（验收里的「5 台」场景，目标 ≤ 3 不出现展开按钮）
 */
function makeReleases() {
  return [
    {
      id: 'rel-1',
      app_id: 'app-web',
      app_name: 'shop-web',
      version: '1.4.2',
      status: 'success',
      created_at: NOW - 3_600_000,
      runs: [],
      runs_summary: { success: 5, failed: 1, active: 1, canceled: 1, total: 8 },
      targets: {
        target_count: 8,
        servers: [
          { server_id: 'srv-1', server_name: 'web-01', status: 'success' },
          { server_id: 'srv-2', server_name: 'web-02', status: 'failed' },
          { server_id: 'srv-3', server_name: '', status: 'canceled' },
        ],
      },
    },
    {
      id: 'rel-2',
      app_id: 'app-web',
      app_name: 'shop-web',
      version: '1.4.1',
      status: 'failed',
      created_at: NOW - 86_400_000,
      runs: [],
    },
    {
      id: 'rel-3',
      app_id: 'app-five',
      app_name: 'report-web',
      version: '2.0.0',
      status: 'failed',
      created_at: NOW - 1_800_000,
      runs: [],
      runs_summary: { success: 3, failed: 1, active: 0, canceled: 1, total: 5 },
      targets: {
        target_count: 3,
        servers: [
          { server_id: 'srv-1', server_name: 'web-01', status: 'success' },
          { server_id: 'srv-2', server_name: 'web-02', status: 'failed' },
          { server_id: 'srv-3', server_name: 'web-03', status: 'canceled' },
        ],
      },
    },
  ]
}

/** 发布详情（展开行用）：rel-1 全量 8 台（第 3 台模拟已删除），rel-3 全量 5 台。 */
function makeReleaseDetail(id) {
  if (id === 'rel-3') {
    const statuses = ['success', 'success', 'success', 'failed', 'canceled']
    return {
      id: 'rel-3',
      app_id: 'app-five',
      app_name: 'report-web',
      version: '2.0.0',
      status: 'failed',
      created_at: NOW - 1_800_000,
      runs_summary: { success: 3, failed: 1, active: 0, canceled: 1, total: 5 },
      targets: { target_count: 5, servers: [] },
      runs: statuses.map((status, index) => ({
        id: `run3-${index + 1}`,
        release_id: 'rel-3',
        server_id: `srv-${index + 1}`,
        server_name: `web-0${index + 1}`,
        status,
        failed_step: status === 'failed' ? 'healthcheck' : null,
      })),
    }
  }
  const statuses = ['success', 'success', 'canceled', 'success', 'success', 'failed', 'running', 'success']
  return {
    id: 'rel-1',
    app_id: 'app-web',
    app_name: 'shop-web',
    version: '1.4.2',
    status: 'success',
    created_at: NOW - 3_600_000,
    runs_summary: { success: 5, failed: 1, active: 1, canceled: 1, total: 8 },
    targets: { target_count: 8, servers: [] },
    runs: statuses.map((status, index) => ({
      id: `run-${index + 1}`,
      release_id: 'rel-1',
      server_id: `srv-${index + 1}`,
      // 第 3 台模拟“服务器已删除”：名称缺失，界面必须用 ID 兜底
      server_name: index === 2 ? null : `web-0${index + 1}`,
      status,
      failed_step: status === 'failed' ? 'restart' : null,
    })),
  }
}

function mockUser(state) {
  return {
    id: 'user-smoke',
    username: 'admin',
    role: 'admin',
    role_name: '管理员',
    permissions: state.permissions ?? ['deploy.read', 'deploy.write', 'server.read'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

/** 假后端：只覆盖本页需要的端点，其他一律 404，避免静默放过。 */
async function installMockApi(context, state) {
  await context.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const method = request.method()
    const path = url.pathname
    const json = (status, body) =>
      route.fulfill({ status, contentType: 'application/json; charset=utf-8', body: JSON.stringify(body) })

    if (path === '/api/v1/auth/login' && method === 'POST') return json(200, { token: TOKEN, user: mockUser(state) })
    if (path === '/api/v1/auth/me' && method === 'GET') return json(200, { data: mockUser(state) })
    if (path === '/api/v1/auth/logout' && method === 'POST') return route.fulfill({ status: 204, body: '' })

    if (path === '/api/v1/apps' && method === 'GET') return json(200, { data: state.apps })
    if (path === '/api/v1/servers' && method === 'GET') return json(200, { data: makeServers() })

    if (path === '/api/v1/releases' && method === 'GET') {
      const appId = url.searchParams.get('app_id')
      state.releaseListCalls += 1
      if (appId === 'app-web') return json(200, { data: makeReleases().filter((r) => r.app_id === 'app-web') })
      if (appId === 'app-five') return json(200, { data: makeReleases().filter((r) => r.app_id === 'app-five') })
      return json(200, { data: [] })
    }

    const releaseDetail = /^\/api\/v1\/releases\/([^/]+)$/.exec(path)
    if (releaseDetail && method === 'GET') {
      const id = decodeURIComponent(releaseDetail[1])
      state.releaseDetailCalls += 1
      if (id === 'rel-1' || id === 'rel-3') return json(200, { data: makeReleaseDetail(id) })
      return json(404, { error: { code: 'not_found' } })
    }

    const appDetail = /^\/api\/v1\/apps\/([^/]+)$/.exec(path)
    if (appDetail && method === 'GET') {
      const found = state.apps.find((item) => item.id === decodeURIComponent(appDetail[1]))
      return found ? json(200, { data: found }) : json(404, { error: { code: 'not_found' } })
    }

    return json(404, { error: { code: 'not_found', message: `mock api 未覆盖 ${method} ${path}` } })
  })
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
  const state = { apps: makeApps(), permissions: null, releaseListCalls: 0, releaseDetailCalls: 0 }

  try {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(context, state)
    const page = await context.newPage()
    page.on('pageerror', (error) => pageErrors.push(error.message))
    const calls = watchApiCalls(page)

    const shoot = async (name) => {
      if (SHOT_DIR === true || SHOT_DIR === '') return
      mkdirSync(resolve(SHOT_DIR), { recursive: true })
      await page.screenshot({ path: resolve(SHOT_DIR, `${name}.png`), fullPage: true })
    }

    await login(page, base, { password: PASSWORD })
    await page.goto(`${base}/#/apps`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('.ls-deploy__row[data-app-id="app-web"]', { timeout: 15000 })

    // ---- 1) 最近发布列 ----
    const webLastRelease = await page.locator('.ls-deploy__row[data-app-id="app-web"] [data-testid="apps-last-release"]').innerText()
    check('最近发布显示版本', webLastRelease.includes('1.4.2'), webLastRelease.replace(/\s+/g, ' '))
    check('最近发布显示状态', webLastRelease.includes('成功'), webLastRelease.replace(/\s+/g, ' '))
    check('最近发布显示相对时间', /小时|分钟|天|刚刚/.test(webLastRelease), webLastRelease.replace(/\s+/g, ' '))

    const unboundLastRelease = await page
      .locator('.ls-deploy__row[data-app-id="app-unbound"] [data-testid="apps-last-release"]')
      .innerText()
    check('字段为 null 显示暂无发布', unboundLastRelease.includes('暂无发布'), unboundLastRelease.replace(/\s+/g, ' '))

    const legacyLastRelease = await page
      .locator('.ls-deploy__row[data-app-id="app-legacy"] [data-testid="apps-last-release"]')
      .innerText()
    check(
      '字段缺失显示 — + 最近发布不可用',
      legacyLastRelease.includes('—') && legacyLastRelease.includes('最近发布不可用'),
      legacyLastRelease.replace(/\s+/g, ' '),
    )
    check('字段缺失不混成暂无发布', !legacyLastRelease.includes('暂无发布'), legacyLastRelease.replace(/\s+/g, ' '))

    await shoot('01-apps-list')

    // ---- 2) 服务器数列 ----
    const webServers = await page.locator('.ls-deploy__row[data-app-id="app-web"] [data-testid="apps-server-count"]').innerText()
    check('标签命中 3 台显示 3', /(^|\D)3(\D|$)/.test(webServers), webServers.replace(/\s+/g, ' '))
    check('绑定标签给出命中口径', webServers.includes('按标签命中'), webServers.replace(/\s+/g, ' '))

    const unboundServers = await page
      .locator('.ls-deploy__row[data-app-id="app-unbound"] [data-testid="apps-server-count"]')
      .innerText()
    check('未绑定标签显示可见总数 5', /(^|\D)5(\D|$)/.test(unboundServers), unboundServers.replace(/\s+/g, ' '))
    check('未绑定标签说明按全部可见服务器计算', unboundServers.includes('按全部可见服务器计算'), unboundServers.replace(/\s+/g, ' '))

    const zeroServers = await page.locator('.ls-deploy__row[data-app-id="app-zero"] [data-testid="apps-server-count"]').innerText()
    check('标签未命中的 0 是合法 0', /(^|\D)0(\D|$)/.test(zeroServers), zeroServers.replace(/\s+/g, ' '))
    check('标签未命中给出说明', zeroServers.includes('标签未命中'), zeroServers.replace(/\s+/g, ' '))

    const legacyServers = await page
      .locator('.ls-deploy__row[data-app-id="app-legacy"] [data-testid="apps-server-count"]')
      .innerText()
    check(
      '字段缺失显示 — 而不是 0',
      legacyServers.includes('—') && !/(^|\D)0(\D|$)/.test(legacyServers),
      legacyServers.replace(/\s+/g, ' '),
    )
    check('字段缺失给出加载失败说明', legacyServers.includes('服务器数加载失败'), legacyServers.replace(/\s+/g, ' '))
    const legacyRetry = page.locator(
      '.ls-deploy__row[data-app-id="app-legacy"] [data-testid="apps-server-count"] .ls-deploy__retry',
    )
    check('字段缺失给行内重试入口', (await legacyRetry.count()) === 1)
    check(
      '重试按钮带上下文的 aria-label',
      (await legacyRetry.getAttribute('aria-label'))?.includes('legacy-app') === true,
      (await legacyRetry.getAttribute('aria-label')) ?? '',
    )

    // ---- 3) 服务器数列头的口径说明（键盘/触屏可达，不只靠 title） ----
    const hintButton = page.locator('.ls-deploy__col-info')
    check('列头 info 按钮初始未展开', (await hintButton.getAttribute('aria-expanded')) === 'false')
    await hintButton.click()
    await page.waitForSelector('#apps-servers-how-counted', { timeout: 3000 })
    check('点开列头 info 展开口径说明', (await page.locator('#apps-servers-how-counted').innerText()).includes('口径'))
    check('展开后 aria-expanded=true', (await hintButton.getAttribute('aria-expanded')) === 'true')
    await hintButton.click()
    await page.waitForTimeout(100)
    check('再点收起口径说明', (await page.locator('#apps-servers-how-counted').count()) === 0)

    await hintButton.click()
    await page.waitForSelector('#apps-servers-how-counted', { timeout: 3000 })
    await shoot('02-apps-servers-count-hint')
    await hintButton.click()

    // ---- 4) 应用详情（5 台 / 3 成功 1 失败 1 取消）：统一进度 + 目标服务器 ≤ 3 不出现展开 ----
    await page.goto(`${base}/#/apps/app-five`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#app-detail-title', { timeout: 15000 })
    await page.waitForSelector('.ls-relprogress--compact', { timeout: 15000 })

    const fiveCard = await page.locator('.ls-card .ls-relprogress--compact').first().innerText()
    check('5 台发布卡片渲染四态 3 / 1 / 0 / 1', /3\s*\/\s*1\s*\/\s*0\s*\/\s*1/.test(fiveCard), fiveCard.replace(/\s+/g, ' '))
    check('5 台发布卡片合计 共 5 台', fiveCard.includes('共 5 台'), fiveCard.replace(/\s+/g, ' '))

    const fiveRow = page.locator('.ls-deploy__row').first()
    const fiveRowProgress = await fiveRow.locator('.ls-relprogress--compact').innerText()
    check(
      '历史表格进度与卡片同口径',
      /3\s*\/\s*1\s*\/\s*0\s*\/\s*1/.test(fiveRowProgress) && fiveRowProgress.includes('共 5 台'),
      fiveRowProgress.replace(/\s+/g, ' '),
    )
    const fiveTargets = await fiveRow.locator('.ls-reltargets').innerText()
    check('目标 3 台显示「3 台」+ 3 个名称', fiveTargets.includes('3 台') && ['web-01', 'web-02', 'web-03'].every((n) => fiveTargets.includes(n)), fiveTargets.replace(/\s+/g, ' '))
    check('目标 ≤ 3 台不出现展开按钮', (await fiveRow.locator('.ls-reltargets__toggle').count()) === 0)

    await shoot('03-app-detail-progress-five')

    // ---- 5) 目标 8 台：折叠 + 行内展开全量；旧响应降级 ----
    await page.goto(`${base}/#/apps/app-web`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#app-detail-title', { timeout: 15000 })
    await page.waitForSelector('.ls-deploy__row .ls-relprogress--compact', { timeout: 15000 })

    const tableRows = page.locator('.ls-deploy__row')
    const firstRowProgress = await tableRows.first().locator('.ls-relprogress--compact').innerText()
    check('8 台发布四态 5 / 1 / 1 / 1', /5\s*\/\s*1\s*\/\s*1\s*\/\s*1/.test(firstRowProgress), firstRowProgress.replace(/\s+/g, ' '))
    check('8 台发布合计 共 8 台', firstRowProgress.includes('共 8 台'), firstRowProgress.replace(/\s+/g, ' '))

    const secondRowText = (await tableRows.nth(1).innerText()).replace(/\s+/g, ' ')
    check(
      '旧响应无 runs_summary 时降级为暂无进度数据',
      secondRowText.includes('暂无进度数据') && !secondRowText.includes('0 / 0 / 0'),
      secondRowText.slice(0, 120),
    )
    check('旧响应无 targets 时显示目标服务器不可用', secondRowText.includes('目标服务器不可用'), secondRowText.slice(0, 120))

    const firstTargets = await tableRows.first().locator('.ls-reltargets').innerText()
    check('目标服务器显示 8 台', firstTargets.includes('8 台'), firstTargets.replace(/\s+/g, ' '))
    check('目标服务器显示前 3 个名称', ['web-01', 'web-02'].every((name) => firstTargets.includes(name)), firstTargets.replace(/\s+/g, ' '))
    check('折叠态提示还有 5 台', firstTargets.includes('还有 5 台'), firstTargets.replace(/\s+/g, ' '))
    check('折叠态给展开按钮', (await tableRows.first().locator('.ls-reltargets__toggle').count()) === 1)

    // 展开：按需拉一次发布详情，展示全量 8 台
    await tableRows.first().locator('.ls-reltargets__toggle').click()
    await page.waitForSelector('.ls-reltargets--expanded .ls-reltargets__item--expanded', { timeout: 10000 })
    const panel = page.locator('.ls-reltargets--expanded')
    check('展开后标题为共 8 台目标服务器', (await panel.innerText()).includes('共 8 台目标服务器'))
    check('展开后全量 8 条', (await panel.locator('.ls-reltargets__item--expanded').count()) === 8)
    check('展开只拉一次发布详情', state.releaseDetailCalls === 1, `${state.releaseDetailCalls} 次`)
    const expandedText = (await panel.innerText()).replace(/\s+/g, ' ')
    check('已删除服务器用 ID 兜底', expandedText.includes('srv-3') && expandedText.includes('服务器已删除'), expandedText.slice(0, 160))
    check('失败条目显示失败步骤', expandedText.includes('失败步骤'), expandedText.slice(0, 160))
    await shoot('04-app-detail-targets-expanded')
    check('目标台数与进度一致时不提示不一致', !expandedText.includes('不一致'), expandedText.slice(0, 160))

    await panel.locator('.ls-reltargets__head .ls-btn').click()
    await page.waitForSelector('.ls-reltargets--expanded', { state: 'detached', timeout: 5000 })
    check('收起后展开行消失', (await page.locator('.ls-reltargets--expanded').count()) === 0)

    // 展开第二次命中缓存：不再发请求
    await tableRows.first().locator('.ls-reltargets__toggle').click()
    await page.waitForSelector('.ls-reltargets--expanded .ls-reltargets__item--expanded', { timeout: 5000 })
    check('二次展开命中缓存不发请求', state.releaseDetailCalls === 1, `${state.releaseDetailCalls} 次`)

    // 6) 320px：新增列不能把页面撑出横向滚动（宽表仍由容器内滚承接）
    await page.setViewportSize({ width: 320, height: 800 })
    await page.waitForTimeout(250)
    const narrow = await page.evaluate(() => {
      const doc = document.documentElement
      const scrollBox = document.querySelector('.ls-deploy__scroll')
      return {
        overflow: doc.scrollWidth - window.innerWidth,
        scrollBox: scrollBox ? scrollBox.scrollWidth > scrollBox.clientWidth : false,
      }
    })
    check('详情页 320px 无横向滚动', narrow.overflow <= 1, `溢出 ${narrow.overflow}px`)
    check('详情页 320px 宽表由容器内滚承接', narrow.scrollBox)
    await page.setViewportSize({ width: 1280, height: 900 })

    check('详情页无未捕获异常', pageErrors.length === 0, pageErrors.join(' | '))
  } finally {
    await browser.close()
    await new Promise((done) => server.close(done))
  }

  finish()
  if (pageErrors.length > 0) console.error(`  页面未捕获异常：${pageErrors.join(' | ')}`)
}

await run()
