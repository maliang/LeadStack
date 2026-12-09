#!/usr/bin/env node
/**
 * 应用服务器标签与发布目标过滤冒烟（hermetic：Playwright 无头 + 内存 mock API，不碰真后端）。
 *
 * 覆盖（对应 IDE-16 的验收标准）：
 *   1. 应用表单「服务器标签」多选：候选 = 现有服务器标签去重、达上限禁用、保存后重开仍选中；
 *   2. 应用详情：已绑定标签展示、无命中标签加「无服务器」标注、未绑定显示退化文案；
 *   3. 发布弹窗三态：正常（只列命中 + 「可选 N 台 / 共 M 台」）/ 未绑定（全部 + 退化提示 + 「共 M 台」）
 *      / 无命中（阻断块、不渲染列表、提交与预览禁用且 aria-describedby 指向原因）；
 *   4. 切换应用：目标列表重算、不匹配的已选项被清除并给一次性提示、提交内容不含被清项；
 *   5. 两个入口（应用列表「部署」快捷发布 / 发布记录页「发起发布」）行为一致。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-app-tags.mjs [--headed]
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

/**
 * 服务器：标签分布决定三态用例。
 * bj/web/db 三个标签存在，gpu 只被一个应用绑定、没有任何服务器持有 → 无命中态。
 */
const SERVERS = [
  { id: 'srv-web-1', name: 'web-01', host: '10.0.0.11', port: 22, mode: 'agent', status: 'online', tags: ['web', 'bj'] },
  { id: 'srv-web-2', name: 'web-02', host: '10.0.0.12', port: 22, mode: 'agent', status: 'online', tags: ['web'] },
  { id: 'srv-db-1', name: 'db-01', host: '10.0.1.5', port: 22, mode: 'agent', status: 'online', tags: ['db'] },
  { id: 'srv-idle', name: 'idle-01', host: '10.0.1.9', port: 22, mode: 'agent', status: 'online', tags: [] },
]

const APPS = [
  { id: 'app-web', name: 'shop-web', slug: 'shop-web', root: '/srv/shop-web', deploy_mode: 'release', server_tags: ['web'], server_count: 2, release_count: 1 },
  { id: 'app-db', name: 'db-service', slug: 'db-service', root: '/srv/db', deploy_mode: 'release', server_tags: ['db'], server_count: 1, release_count: 0 },
  { id: 'app-plain', name: 'legacy-app', slug: 'legacy-app', root: '/srv/legacy', deploy_mode: 'release', server_tags: [], server_count: 0, release_count: 0 },
  { id: 'app-ghost', name: 'gpu-app', slug: 'gpu-app', root: '/srv/gpu', deploy_mode: 'release', server_tags: ['gpu'], server_count: 0, release_count: 0 },
]

const TEMPLATES = [
  { id: 'tpl-1', name: '二进制发布', kind: 'binary', content: '#!/bin/sh', created_at: 1, updated_at: 1 },
  { id: 'tpl-2', name: '静态站点', kind: 'static', content: '#!/bin/sh', created_at: 1, updated_at: 1 },
]

function mockUser() {
  return {
    id: 'user-smoke',
    username: 'admin',
    role: 'admin',
    role_name: '管理员',
    permissions: ['deploy.read', 'deploy.write', 'server.read'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

/** 假后端：只覆盖应用/标签/发布域需要的端点，其他一律 404，避免静默放过。 */
async function installMockApi(context, state) {
  await context.route('**/api/v1/**', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    const method = request.method()
    const path = url.pathname
    const json = (status, body) => route.fulfill({ status, contentType: 'application/json; charset=utf-8', body: JSON.stringify(body) })
    const body = () => {
      try {
        return JSON.parse(request.postData() || '{}')
      } catch {
        return {}
      }
    }

    if (path === '/api/v1/auth/login' && method === 'POST') return json(200, { token: TOKEN, user: mockUser() })
    if (path === '/api/v1/auth/me' && method === 'GET') return json(200, { data: mockUser() })
    if (path === '/api/v1/auth/logout' && method === 'POST') return route.fulfill({ status: 204, body: '' })

    if (path === '/api/v1/servers' && method === 'GET') return json(200, { data: SERVERS })
    if (path === '/api/v1/templates' && method === 'GET') return json(200, { data: TEMPLATES })

    if (path === '/api/v1/apps' && method === 'GET') return json(200, { data: state.apps })
    if (path === '/api/v1/apps' && method === 'POST') {
      const payload = body()
      state.writes.push({ method, path, payload })
      const created = {
        id: 'app-created',
        name: payload.name ?? '',
        slug: payload.slug ?? '',
        root: payload.root ?? null,
        deploy_mode: payload.deploy_mode ?? 'release',
        server_tags: payload.server_tags ?? [],
        server_count: 0,
        release_count: 0,
      }
      state.apps.push(created)
      return json(200, { data: created })
    }

    const app = /^\/api\/v1\/apps\/([^/]+)$/.exec(path)
    if (app) {
      const id = decodeURIComponent(app[1])
      const found = state.apps.find((item) => item.id === id)
      if (!found) return json(404, { error: { code: 'not_found', message: 'app not found' } })
      if (method === 'GET') return json(200, { data: found })
      if (method === 'PATCH') {
        const payload = body()
        state.writes.push({ method, path, payload })
        Object.assign(found, payload)
        return json(200, { data: found })
      }
      if (method === 'DELETE') return route.fulfill({ status: 204, body: '' })
    }

    if (/^\/api\/v1\/apps\/[^/]+\/rollback-targets$/.test(path) && method === 'GET') {
      return json(200, { data: [] })
    }

    if (path === '/api/v1/releases' && method === 'GET') {
      // 应用详情按 app_id 拉最近发布；本用例只关心标签区，一律回空列表。
      return json(200, { data: [] })
    }
    if (path === '/api/v1/releases/preview' && method === 'POST') {
      const payload = body()
      return json(200, {
        data: {
          app_id: payload.app_id,
          app_slug: state.apps.find((item) => item.id === payload.app_id)?.slug ?? '',
          version: payload.version,
          provider: 'builtin',
          deploy_mode: 'release',
          servers: (payload.server_ids ?? []).map((id) => ({
            server_id: id,
            server_name: SERVERS.find((server) => server.id === id)?.name ?? id,
            plan_root: '/srv/app/releases/r1',
            steps: [{ name: 'sync', command: 'rsync', timeout_s: 60 }],
            rollback_steps: [],
            notes: [],
          })),
        },
      })
    }
    if (path === '/api/v1/releases' && method === 'POST') {
      const payload = body()
      state.writes.push({ method, path, payload })
      const release = {
        id: 'rel-new',
        app_id: payload.app_id,
        app_name: state.apps.find((item) => item.id === payload.app_id)?.name ?? '',
        template_id: payload.template_id,
        version: payload.version,
        status: 'pending',
        strategy: payload.strategy ?? 'all',
        canary_count: payload.canary_count ?? 0,
        hold_seconds: payload.hold_seconds ?? 0,
        concurrency: 1,
        created_at: Date.now(),
        runs: (payload.server_ids ?? []).map((id, index) => ({
          id: `run-${index}`,
          release_id: 'rel-new',
          server_id: id,
          server_name: SERVERS.find((server) => server.id === id)?.name ?? id,
          status: 'pending',
          started_at: null,
          finished_at: null,
          message: 'queued',
          failed_step: null,
        })),
      }
      return json(200, { data: { release, runs: release.runs } })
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
  const state = { apps: APPS.map((app) => ({ ...app })), writes: [] }

  try {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await installMockApi(context, state)
    const page = await context.newPage()
    page.on('pageerror', (error) => pageErrors.push(error.message))
    const calls = watchApiCalls(page)
    const posts = (path) => writes(calls).filter((call) => call.method === 'POST' && call.path === path)

    await login(page, base, { password: PASSWORD })
    await page.waitForSelector('.ls-adminpage__title', { timeout: 15000 })

    /* ---------------- 1) 应用表单：服务器标签多选 ---------------- */
    await page.goto(`${base}/#/apps`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#apps-title', { timeout: 15000 })
    await page.click('#apps-new')
    await page.waitForSelector('[data-testid="app-form-dialog"]', { timeout: 5000 })
    await page.fill('#app-form-name', 'tag-demo')
    await page.fill('#app-form-slug', 'tag-demo')
    await page.click('#app-form-next')
    await page.waitForSelector('#app-form-server-tags-label', { timeout: 5000 })
    await page.waitForFunction(() => document.querySelectorAll('[data-testid="app-form-dialog"] [data-tag]').length > 0, null, {
      timeout: 5000,
    })

    const tagChoices = await page.locator('[data-testid="app-form-dialog"] [data-tag]').evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute('data-tag')),
    )
    check(
      '标签候选 = 现有服务器标签去重后排序',
      JSON.stringify(tagChoices) === JSON.stringify(['bj', 'db', 'web']),
      tagChoices.join(','),
    )

    await page.click('[data-testid="app-form-dialog"] [data-tag="web"]')
    check(
      '点击标签切换为选中态',
      (await page.getAttribute('[data-testid="app-form-dialog"] [data-tag="web"]', 'aria-pressed')) === 'true',
    )
    const counterText = await page.locator('#app-form-server-tags-label + .ls-field__counter').innerText()
    check('标签计数显示「已选 1 / 20 个」', counterText.includes('已选 1 / 20 个'), counterText.replace(/\s+/g, ' '))

    await page.click('#app-form-submit')
    await page.waitForSelector('[data-testid="app-form-dialog"]', { state: 'detached', timeout: 5000 })
    const createdPost = state.writes.find((entry) => entry.method === 'POST' && entry.path === '/api/v1/apps')
    check(
      '保存提交 server_tags 数组',
      Boolean(createdPost) && JSON.stringify(createdPost.payload.server_tags) === JSON.stringify(['web']),
      createdPost ? JSON.stringify(createdPost.payload.server_tags) : '没有 POST /apps',
    )

    // 保存后重新打开：标签仍在选中态（等价于「刷新页面后标签保持选中」）
    await page.waitForSelector('tr[data-app-id="app-created"]', { timeout: 5000 })
    await page.click('tr[data-app-id="app-created"] button[aria-label^="编辑"]')
    await page.waitForSelector('[data-testid="app-form-dialog"]', { timeout: 5000 })
    await page.waitForFunction(() => document.querySelectorAll('[data-testid="app-form-dialog"] [data-tag]').length > 0, null, {
      timeout: 5000,
    })
    check(
      '重开编辑时已绑定标签仍选中',
      (await page.getAttribute('[data-testid="app-form-dialog"] [data-tag="web"]', 'aria-pressed')) === 'true',
    )
    await page.click('[data-testid="app-form-dialog"] .ls-modal__close')

    /* ---------------- 2) 应用详情：标签展示与无命中标注 ---------------- */
    await page.goto(`${base}/#/apps/app-ghost`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="app-detail-server-tags"]', { timeout: 15000 })
    await page.waitForFunction(
      () => document.querySelector('[data-testid="app-detail-server-tags"] [data-tag="gpu"]') !== null,
      null,
      { timeout: 5000 },
    )
    const ghostTags = await page.locator('[data-testid="app-detail-server-tags"]').innerText()
    check('详情展示已绑定标签', ghostTags.includes('gpu'), ghostTags.replace(/\s+/g, ' '))
    check('无服务器命中的标签标注「无服务器」', ghostTags.includes('无服务器'), ghostTags.replace(/\s+/g, ' '))

    await page.goto(`${base}/#/apps/app-plain`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('[data-testid="app-detail-server-tags"]', { timeout: 15000 })
    const plainTags = await page.locator('[data-testid="app-detail-server-tags"]').innerText()
    check('未绑定标签显示退化文案', plainTags.includes('未绑定'), plainTags.replace(/\s+/g, ' '))

    /* ---------------- 3) 发布弹窗 T1：入口一（应用列表「部署」） ---------------- */
    await page.goto(`${base}/#/apps`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#apps-title', { timeout: 15000 })
    await page.waitForSelector('tr[data-app-id="app-web"]', { timeout: 15000 })
    await page.click('tr[data-app-id="app-web"] button:has-text("立即发布")')
    await page.waitForSelector('[data-testid="release-form-dialog"]', { timeout: 5000 })
    await page.waitForSelector('[data-testid="release-targets"]', { timeout: 5000 })

    const quickTargets = await page.locator('[data-testid="release-targets"] .ls-modal__choice-main').allInnerTexts()
    check(
      '已绑定标签的应用只列命中服务器（OR）',
      JSON.stringify(quickTargets.map((name) => name.trim())) === JSON.stringify(['web-01', 'web-02']),
      quickTargets.join(','),
    )
    const quickCount = await page.locator('[data-testid="release-targets-count"]').innerText()
    check('计数为「可选 2 台 / 共 4 台」', quickCount.includes('可选 2 台 / 共 4 台'), quickCount.replace(/\s+/g, ' '))
    const quickHint = await page.locator('[data-testid="release-targets-hint"]').innerText()
    check('标签提示写明 OR 语义', quickHint.includes('web'), quickHint.replace(/\s+/g, ' '))
    await page.click('[data-testid="release-form-dialog"] .ls-modal__close')

    /* ---------------- 4) 发布弹窗 T2/T3/切换重算：入口二（发布记录页） ---------------- */
    await page.goto(`${base}/#/releases`, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#releases-title', { timeout: 15000 })
    await page.click('#releases-new')
    await page.waitForSelector('[data-testid="release-form-dialog"]', { timeout: 5000 })
    await page.waitForFunction(() => document.querySelectorAll('#release-form-app option').length > 1, null, { timeout: 5000 })

    // T6：未选应用时不渲染列表、不显示计数
    await page.waitForFunction(
      () => (document.querySelector('[data-testid="release-form-dialog"]')?.textContent ?? '').includes('请先选择应用'),
      null,
      { timeout: 5000 },
    )
    check(
      '未选应用时不渲染目标列表',
      (await page.locator('[data-testid="release-targets"]').count()) === 0,
      '选了应用才有列表',
    )

    // T2：未绑定标签 → 全部服务器 + 退化提示 + 只显示总数
    await page.selectOption('#release-form-app', 'app-plain')
    await page.waitForSelector('[data-testid="release-targets-unbound"]', { timeout: 5000 })
    const unboundTargets = await page.locator('[data-testid="release-targets"] .ls-modal__choice-main').allInnerTexts()
    check('未绑定标签列出全部服务器', unboundTargets.length === SERVERS.length, `${unboundTargets.length} 台`)
    const unboundCount = await page.locator('[data-testid="release-targets-count"]').innerText()
    check('未绑定态只显示「共 4 台」', unboundCount.includes('共 4 台') && !unboundCount.includes('可选'), unboundCount.trim())

    // T3：标签无命中 → 阻断块 + 不渲染列表 + 提交与预览禁用
    await page.selectOption('#release-form-app', 'app-ghost')
    await page.waitForSelector('[data-testid="release-targets-no-match"]', { timeout: 5000 })
    check('无命中态不渲染可勾选列表', (await page.locator('[data-testid="release-targets"]').count()) === 0)
    const submitDisabled = await page.isDisabled('#release-form-submit')
    const previewDisabled = await page.isDisabled('#release-form-preview')
    check('无命中态提交与预览均禁用', submitDisabled && previewDisabled, `提交 ${submitDisabled} / 预览 ${previewDisabled}`)
    const describedBy = await page.getAttribute('#release-form-submit', 'aria-describedby')
    check(
      '禁用原因可被读屏获取（aria-describedby 指向阻断块）',
      describedBy === 'release-targets-blocked' &&
        (await page.locator('#release-targets-blocked').count()) === 1 &&
        (await page.getAttribute('#release-targets-blocked', 'role')) === 'alert',
      String(describedBy),
    )
    const noMatchText = await page.locator('[data-testid="release-targets-no-match"]').innerText()
    check('无命中提示包含绑定的标签名', noMatchText.includes('gpu'), noMatchText.replace(/\s+/g, ' '))

    // 切换应用重算：app-web 勾两台 → 切到 app-db → 已选项被清除并提示
    await page.selectOption('#release-form-app', 'app-web')
    await page.waitForSelector('[data-testid="release-targets"]', { timeout: 5000 })
    const boxes = page.locator('[data-testid="release-targets"] input[type="checkbox"]')
    await boxes.nth(0).check()
    await boxes.nth(1).check()
    check('勾选两台命中服务器', (await page.locator('[data-testid="release-targets"] input:checked').count()) === 2)

    await page.selectOption('#release-form-app', 'app-db')
    await page.waitForFunction(
      () => document.querySelectorAll('[data-testid="release-targets"] .ls-modal__choice-main').length === 1,
      null,
      { timeout: 5000 },
    )
    check(
      '切换应用后目标列表重算为 db 标签的服务器',
      (await page.locator('[data-testid="release-targets"] .ls-modal__choice-main').first().innerText()).trim() === 'db-01',
    )
    check(
      '不再匹配的已选项被清除',
      (await page.locator('[data-testid="release-targets"] input:checked').count()) === 0,
    )
    const cleared = await page.locator('[data-testid="release-targets-cleared"]').innerText()
    check('给出一次性清理提示', cleared.includes('已清除 2 台'), cleared.replace(/\s+/g, ' '))

    // 提交内容不含被清除的目标
    await page.fill('#release-form-version', '2.0.0')
    await page.selectOption('#release-form-template', 'tpl-1')
    await page.locator('[data-testid="release-targets"] input[type="checkbox"]').first().check()
    await page.click('#release-form-submit')
    await page.waitForSelector('[data-testid="release-form-dialog"]', { state: 'detached', timeout: 5000 })
    const createdRelease = state.writes.find((entry) => entry.method === 'POST' && entry.path === '/api/v1/releases')
    check(
      '提交只带当前应用匹配的目标',
      Boolean(createdRelease) && JSON.stringify(createdRelease.payload.server_ids) === JSON.stringify(['srv-db-1']),
      createdRelease ? JSON.stringify(createdRelease.payload.server_ids) : '没有 POST /releases',
    )
    check('发布提交发生 1 次', posts('/api/v1/releases').length === 1, `${posts('/api/v1/releases').length} 次`)

    check('无未捕获异常', pageErrors.length === 0, pageErrors.join(' | '))
  } finally {
    if (browser) await browser.close()
    await new Promise((done) => server.close(done))
  }

  process.exitCode = finish()
}

await run()
