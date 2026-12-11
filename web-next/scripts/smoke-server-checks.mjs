#!/usr/bin/env node
/**
 * 服务器详情「安全」tab 添加检测指标冒烟（hermetic：Playwright 无头 + 内存 mock API）。
 *
 * 覆盖 IDE-37：
 *   1. 入口：「添加检测指标」只在有 check.write 时渲染，否则给权限说明且零写请求；
 *      无 check.read 时给说明且不发 GET /checks；
 *   2. 锁定服务器：表单只读显示当前服务器，提交 server_ids=[当前服务器]，
 *      且锁定模式不发 GET /servers；
 *   3. 预设来自 GET /checks/presets：选 nginx 自动填 process + nginx + min_count；
 *      手动改过的目标再点预设不会被覆盖（保留用户输入并给行内提示）；
 *      「改用端口探测」用当前服务器地址 + 预设端口拼 target（不写死地址）；
 *      自定义应用要求填进程名（空则行内校验错误，不发请求）；
 *   4. 保存后列表即时刷新并高亮新条目；删除走确认弹窗并即时刷新；
 *      编辑出口指向「检测」页；
 *   5. 320px 无页面级横向滚动，无未捕获异常。
 *
 * 用法：pnpm --dir web-next run build && node web-next/scripts/smoke-server-checks.mjs [--headed]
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
const TOKEN = '{{SECRET_ch5cks00}}'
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

/** 与后端 GET /checks/presets 完全同形（IDE-32 契约）。 */
const PRESETS = [
  {
    key: 'nginx',
    name: 'Nginx',
    name_en: 'Nginx',
    note: '检测 Nginx 主进程；80/443 端口检测可选（目标地址取当前服务器地址）',
    checks: [
      {
        kind: 'process',
        target: 'nginx',
        timeout_s: 5,
        params: { min_count: 1 },
        target_from_server: false,
        requires_target: false,
        optional: false,
        note: 'Nginx master/worker 进程',
      },
      {
        kind: 'tcp',
        target: '',
        timeout_s: 5,
        params: {},
        port: 80,
        target_from_server: true,
        requires_target: false,
        optional: true,
        note: 'HTTP 端口（可选）',
      },
      {
        kind: 'tcp',
        target: '',
        timeout_s: 5,
        params: {},
        port: 443,
        target_from_server: true,
        requires_target: false,
        optional: true,
        note: 'HTTPS 端口（可选）',
      },
    ],
  },
  {
    key: 'mysql',
    name: 'MySQL',
    name_en: 'MySQL',
    note: '检测 MySQL/MariaDB 主进程；3306 端口检测可选',
    checks: [
      {
        kind: 'process',
        target: 'mysqld',
        timeout_s: 5,
        params: { min_count: 1 },
        target_from_server: false,
        requires_target: false,
        optional: false,
        alternatives: ['mysqld', 'mysql', 'mariadbd'],
        note: '数据库主进程',
      },
      {
        kind: 'tcp',
        target: '',
        timeout_s: 5,
        params: {},
        port: 3306,
        target_from_server: true,
        requires_target: false,
        optional: true,
        note: '数据库端口（可选）',
      },
    ],
  },
  {
    key: 'redis',
    name: 'Redis',
    name_en: 'Redis',
    note: '检测 Redis 服务进程；6379 端口检测可选',
    checks: [
      {
        kind: 'process',
        target: 'redis-server',
        timeout_s: 5,
        params: { min_count: 1 },
        target_from_server: false,
        requires_target: false,
        optional: false,
        alternatives: ['redis-server', 'redis'],
        note: 'Redis 服务进程',
      },
      {
        kind: 'tcp',
        target: '',
        timeout_s: 5,
        params: {},
        port: 6379,
        target_from_server: true,
        requires_target: false,
        optional: true,
        note: '缓存端口（可选）',
      },
    ],
  },
  {
    key: 'custom-app',
    name: '自定义应用',
    name_en: 'Custom app',
    note: '按进程名检测任意应用；进程名必填',
    checks: [
      {
        kind: 'process',
        target: '',
        timeout_s: 5,
        params: { min_count: 1 },
        target_from_server: false,
        requires_target: true,
        optional: false,
        note: '填写进程名',
      },
    ],
  },
]

/** 现有的两条检测项：都只绑定 srv-alpha。 */
function initialChecks() {
  return [
    {
      id: 'chk-nginx',
      name: 'nginx 主进程',
      kind: 'process',
      target: 'nginx',
      interval_s: 60,
      timeout_s: 5,
      params: { min_count: 1 },
      enabled: true,
      created_at: Date.now() - 86_400_000,
      server_ids: ['srv-alpha'],
      state: 'up',
      availability_24h: 99.98,
      last_result: { id: 1, check_id: 'chk-nginx', server_id: 'srv-alpha', ts: Date.now() - 60_000, ok: true, latency_ms: 12, status_code: null, message: '' },
    },
    {
      id: 'chk-ssh',
      name: 'SSH 端口',
      kind: 'tcp',
      target: '10.0.0.11:22',
      interval_s: 120,
      timeout_s: 5,
      params: {},
      enabled: true,
      created_at: Date.now() - 172_800_000,
      server_ids: ['srv-alpha'],
      state: 'down',
      availability_24h: 95.5,
      last_result: { id: 2, check_id: 'chk-ssh', server_id: 'srv-alpha', ts: Date.now() - 120_000, ok: false, latency_ms: 8000, status_code: null, message: 'connection refused' },
    },
  ]
}

function mockUser(state) {
  return {
    id: 'user-smoke',
    username: 'admin',
    role: 'admin',
    role_name: '管理员',
    permissions: state.permissions ?? ['server.read', 'check.read', 'check.write'],
    scope: { mode: 'all', group_ids: [], server_ids: [] },
  }
}

function liveState(checks) {
  return {
    checks,
    permissions: null,
    presetsFail: false,
    serverMode: 'agent',
    /** 每次 GET /checks 的次数（断言保存 / 删除后的重拉）。 */
    checkListCalls: 0,
    /** 锁定模式不该发 GET /servers。 */
    serverListCalls: 0,
    /** 提交上来的检测项（断言 server_ids 与目标）。 */
    created: [],
    deleted: [],
    seq: 0,
  }
}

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
    if (path === '/api/v1/servers' && method === 'GET') {
      state.serverListCalls += 1
      return json(200, { data: [{ ...SERVER, mode: state.serverMode }] })
    }
    if (path === '/api/v1/servers/srv-alpha' && method === 'GET') {
      return json(200, { data: { ...SERVER, mode: state.serverMode } })
    }
    if (/^\/api\/v1\/servers\/[^/]+\/metrics$/.test(path) && method === 'GET') {
      return json(200, { data: { series: [], step: 'raw' } })
    }

    if (path === '/api/v1/checks/presets' && method === 'GET') {
      if (!(state.permissions ?? ['check.read']).includes('check.read')) {
        return json(403, { error: { code: 'forbidden', message: 'missing check.read' } })
      }
      if (state.presetsFail) return json(500, { error: { code: 'internal', message: 'mock 500' } })
      return json(200, { data: PRESETS })
    }

    if (path === '/api/v1/checks' && method === 'GET') {
      state.checkListCalls += 1
      return json(200, { data: state.checks })
    }

    if (path === '/api/v1/checks' && method === 'POST') {
      const body = request.postDataJSON() ?? {}
      state.seq += 1
      const created = {
        id: `chk-new-${state.seq}`,
        name: body.name,
        kind: body.kind,
        target: body.target,
        interval_s: body.interval_s,
        timeout_s: body.timeout_s,
        params: body.params ?? {},
        enabled: true,
        created_at: Date.now(),
        server_ids: body.server_ids ?? [],
        state: 'unknown',
        availability_24h: null,
        last_result: null,
      }
      state.created.push(body)
      state.checks = [created, ...state.checks]
      return json(201, { data: created })
    }

    const deleteMatch = /^\/api\/v1\/checks\/([^/]+)$/.exec(path)
    if (deleteMatch && method === 'DELETE') {
      const id = decodeURIComponent(deleteMatch[1])
      state.deleted.push(id)
      state.checks = state.checks.filter((item) => item.id !== id)
      return route.fulfill({ status: 204, body: '' })
    }

    return json(404, { error: { code: 'not_found', message: `mock 未覆盖 ${method} ${path}` } })
  })
}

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

async function pageOverflow(page) {
  return page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
}

const inputValue = (page, selector) => page.locator(selector).inputValue()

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
    // 1) 主路径：深链进「安全」tab，列表与入口
    const state = liveState(initialChecks())
    const main = await openPage(env, state, '/servers/srv-alpha?tab=checks')
    await main.page.waitForSelector('[data-testid="server-checks-tab"]', { timeout: 15000 })
    check(
      '深链 ?tab=checks 定位到安全 tab',
      (await main.page.locator('#server-tab-checks').getAttribute('aria-selected')) === 'true',
    )
    await main.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-check-row"]').length === 2,
      null,
      { timeout: 15000 },
    )
    check('列表渲染这台服务器的 2 条检测项', (await main.page.locator('[data-testid="server-check-row"]').count()) === 2)
    check('深链只拉一次检测列表', state.checkListCalls === 1, `${state.checkListCalls} 次`)
    check('有 check.write 时渲染「添加检测指标」', (await main.page.locator('[data-testid="server-checks-add"]').count()) === 1)
    check(
      '入口旁说明只绑定这台服务器',
      (await main.page.locator('[data-testid="server-checks-add-hint"]').innerText()).includes('只会绑定到这台服务器'),
    )
    check(
      '每行给出「去检测页编辑」出口',
      (await main.page.locator('[data-testid="server-check-edit-link"]').first().getAttribute('href')) === '#/checks',
      String(await main.page.locator('[data-testid="server-check-edit-link"]').first().getAttribute('href')),
    )

    // 2) 打开表单：预设 + 锁定服务器，不发 GET /servers
    const serverListBefore = state.serverListCalls
    await main.page.click('[data-testid="server-checks-add"]')
    await main.page.waitForSelector('[data-testid="check-form"]', { timeout: 15000 })
    await main.page.waitForSelector('[data-testid="check-form-preset-nginx"]', { timeout: 15000 })
    check('预设清单有 4 个入口', (await main.page.locator('[data-testid^="check-form-preset-"]').count()) >= 4)
    const lockedText = await main.page.locator('[data-testid="check-form-locked-server"]').innerText()
    check('锁定服务器显示名称与地址', lockedText.includes('alpha-node') && lockedText.includes('10.0.0.11'), lockedText.replace(/\s+/g, ' '))
    check('锁定模式不发 GET /servers', state.serverListCalls === serverListBefore, `${state.serverListCalls - serverListBefore} 次`)
    check('锁定模式没有多选服务器列表', (await main.page.locator('.ls-check-form__servers').count()) === 0)

    // 3) nginx 预设自动填 process + nginx + min_count + 默认名称
    await main.page.click('[data-testid="check-form-preset-nginx"]')
    await main.page.waitForTimeout(150)
    check('nginx 预设填默认名称', (await inputValue(main.page, '#check-form-name')) === 'nginx 进程', await inputValue(main.page, '#check-form-name'))
    check('nginx 预设填类型 process', (await inputValue(main.page, '#check-form-kind')) === 'process')
    check('nginx 预设填目标 nginx', (await inputValue(main.page, '#check-form-target')) === 'nginx')
    check('nginx 预设填最小进程数 1', (await inputValue(main.page, '#check-form-min-count')) === '1')
    check(
      '预设 chip 有 aria-pressed 选中态',
      (await main.page.locator('[data-testid="check-form-preset-nginx"]').getAttribute('aria-pressed')) === 'true',
    )

    // 4) 手动改 target 后保存：提交用户输入 + server_ids=[当前服务器]
    await main.page.fill('#check-form-target', 'nginx-custom')
    await main.page.click('#check-form-submit')
    await main.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-check-row"]').length === 3,
      null,
      { timeout: 15000 },
    )
    const posted = state.created[0] ?? {}
    check('保存后提交一条检测项', state.created.length === 1, `${state.created.length} 条`)
    check('提交的 target 是用户输入（不被预设覆盖）', posted.target === 'nginx-custom', String(posted.target))
    check('提交的 kind 来自预设', posted.kind === 'process', String(posted.kind))
    check('只绑定当前服务器', JSON.stringify(posted.server_ids) === '["srv-alpha"]', JSON.stringify(posted.server_ids))
    check('提交参数含 min_count', posted.params && posted.params.min_count === 1, JSON.stringify(posted.params))
    check('保存后即时重拉列表', state.checkListCalls === 2, `${state.checkListCalls} 次`)
    const addedRow = main.page.locator('[data-check-id="chk-new-1"]')
    check('新条目出现在列表里', (await addedRow.count()) === 1)
    check(
      '新条目高亮提示',
      String(await addedRow.getAttribute('class')).includes('ls-checks__row--highlight'),
      String(await addedRow.getAttribute('class')),
    )
    check('保存后弹窗关闭', (await main.page.locator('[data-testid="check-form"]').count()) === 0)

    // 5) 已输入的目标不被预设覆盖（行内提示）
    await main.page.click('[data-testid="server-checks-add"]')
    await main.page.waitForSelector('[data-testid="check-form-preset-mysql"]', { timeout: 15000 })
    await main.page.fill('#check-form-target', 'my-own-app')
    await main.page.click('[data-testid="check-form-preset-mysql"]')
    await main.page.waitForTimeout(150)
    check('预设不覆盖用户已输入的目标', (await inputValue(main.page, '#check-form-target')) === 'my-own-app', await inputValue(main.page, '#check-form-target'))
    check(
      '保留用户输入时给行内提示',
      (await main.page.locator('[data-testid="check-form-preset-kept"]').count()) === 1,
    )

    // 6) 端口探测：地址取当前服务器 + 预设端口
    await main.page.click('[data-testid="check-form-port-probe-3306"]')
    await main.page.waitForTimeout(150)
    check('端口探测切到 tcp', (await inputValue(main.page, '#check-form-kind')) === 'tcp')
    check('端口探测目标用服务器地址 + 端口', (await inputValue(main.page, '#check-form-target')) === '10.0.0.11:3306', await inputValue(main.page, '#check-form-target'))
    await main.page.click('#check-form-cancel')

    // 7) 自定义应用：进程名必填，空提交只给行内校验错误、不发请求
    const createdBefore = state.created.length
    await main.page.click('[data-testid="server-checks-add"]')
    await main.page.waitForSelector('[data-testid="check-form-preset-custom-app"]', { timeout: 15000 })
    await main.page.click('[data-testid="check-form-preset-custom-app"]')
    await main.page.waitForTimeout(150)
    check('自定义应用预设不预填目标', (await inputValue(main.page, '#check-form-target')) === '')
    check('自定义应用预填类型 process', (await inputValue(main.page, '#check-form-kind')) === 'process')
    await main.page.fill('#check-form-name', 'java 应用')
    await main.page.click('#check-form-submit')
    await main.page.waitForTimeout(200)
    check('进程名必填：空目标给出校验错误', (await main.page.locator('#check-form-target + .ls-field__error, .ls-field__error').count()) > 0)
    check('校验失败不发 POST', state.created.length === createdBefore, `${state.created.length - createdBefore} 次`)
    await main.page.locator('input#check-form-target').focus()
    check('自定义应用预设聚焦到目标输入框', await main.page.evaluate(() => document.activeElement?.id === 'check-form-target'))
    await main.page.click('#check-form-cancel')

    // 8) 删除：确认弹窗 → DELETE → 即时刷新
    await main.page.click('[data-testid="server-check-delete-chk-nginx"]')
    await main.page.waitForSelector('#server-check-delete-confirm', { timeout: 10000 })
    await main.page.click('#server-check-delete-confirm')
    await main.page.waitForFunction(
      () => !document.querySelector('[data-check-id="chk-nginx"]'),
      null,
      { timeout: 15000 },
    )
    check('删除发出 DELETE 请求', state.deleted.join(',') === 'chk-nginx', state.deleted.join(','))
    check('删除后列表即时刷新', (await main.page.locator('[data-testid="server-check-row"]').count()) === 2)
    check('删除后已删条目消失', (await main.page.locator('[data-check-id="chk-nginx"]').count()) === 0)

    // 9) 绑定多台的检测项：不在单机视图里删（避免误删其他服务器共用的检测项）
    const sharedState = liveState([
      { ...initialChecks()[0], id: 'chk-shared', name: '共享 nginx', server_ids: ['srv-alpha', 'srv-beta'] },
    ])
    const shared = await openPage(env, sharedState, '/servers/srv-alpha?tab=checks')
    await shared.page.waitForSelector('[data-testid="server-check-row"]', { timeout: 15000 })
    check('多机绑定的检测项不渲染删除按钮', (await shared.page.locator('[data-testid^="server-check-delete-"]').count()) === 0)
    check(
      '多机绑定的检测项编辑出口提示去检测页删除',
      String(await shared.page.locator('[data-testid="server-check-edit-link"]').getAttribute('title')).includes('多台服务器'),
      String(await shared.page.locator('[data-testid="server-check-edit-link"]').getAttribute('title')),
    )
    await shared.context.close()

    // 10) 320px：不制造页面级横向滚动
    await main.page.setViewportSize({ width: 320, height: 720 })
    await main.page.waitForTimeout(200)
    const overflow = await pageOverflow(main.page)
    check('320px 安全 tab 无页面级横向滚动', overflow <= 0, `溢出 ${overflow}px`)
    await main.page.setViewportSize({ width: 1280, height: 900 })
    await main.context.close()

    // 10) 无 check.write：入口不渲染 + 权限说明 + 零写请求
    const noWrite = liveState(initialChecks())
    noWrite.permissions = ['server.read', 'check.read']
    const denied = await openPage(env, noWrite, '/servers/srv-alpha?tab=checks')
    await denied.page.waitForSelector('[data-testid="server-checks-tab"]', { timeout: 15000 })
    await denied.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-check-row"]').length === 2,
      null,
      { timeout: 15000 },
    )
    check('无 check.write 时入口不渲染', (await denied.page.locator('[data-testid="server-checks-add"]').count()) === 0)
    check(
      '无 check.write 时给出所需权限说明',
      (await denied.page.locator('[data-testid="server-checks-need-write"]').innerText()).includes('check.write'),
      await denied.page.locator('[data-testid="server-checks-need-write"]').innerText(),
    )
    check('无 check.write 时不渲染删除按钮', (await denied.page.locator('[data-testid^="server-check-delete-"]').count()) === 0)
    check('无 check.write 时零写请求', writes(denied.calls).length === 0, `${writes(denied.calls).length} 次`)
    await denied.context.close()

    // 11) 无 check.read：只给说明、零检测请求
    const noRead = liveState(initialChecks())
    noRead.permissions = ['server.read', 'server.write']
    const blind = await openPage(env, noRead, '/servers/srv-alpha?tab=checks')
    await blind.page.waitForSelector('[data-testid="server-checks-no-permission"]', { timeout: 15000 })
    check(
      '无 check.read 时给出权限说明',
      (await blind.page.locator('[data-testid="server-checks-no-permission"]').innerText()).includes('check.read'),
    )
    check('无 check.read 时不发 GET /checks', noRead.checkListCalls === 0, `${noRead.checkListCalls} 次`)
    check('无 check.read 时不渲染列表 / 入口', (await blind.page.locator('[data-testid="server-checks-add"]').count()) === 0 && (await blind.page.locator('[data-testid="server-check-row"]').count()) === 0)
    await blind.context.close()

    // 12) SSH 接入 + 进程预设 → 告警；切端口探测后消失
    const sshState = liveState(initialChecks())
    sshState.serverMode = 'ssh'
    const ssh = await openPage(env, sshState, '/servers/srv-alpha?tab=checks')
    await ssh.page.waitForSelector('[data-testid="server-checks-add"]', { timeout: 15000 })
    await ssh.page.click('[data-testid="server-checks-add"]')
    await ssh.page.waitForSelector('[data-testid="check-form-preset-nginx"]', { timeout: 15000 })
    await ssh.page.click('[data-testid="check-form-preset-nginx"]')
    await ssh.page.waitForSelector('[data-testid="check-form-ssh-warning"]', { timeout: 5000 })
    check('SSH 接入 + 进程预设给出告警', (await ssh.page.locator('[data-testid="check-form-ssh-warning"]').count()) === 1)
    await ssh.page.click('[data-testid="check-form-port-probe-80"]')
    await ssh.page.waitForTimeout(150)
    check('端口探测后 SSH 进程告警消失', (await ssh.page.locator('[data-testid="check-form-ssh-warning"]').count()) === 0)
    await ssh.context.close()

    // 13) 预设接口失败：表单仍可手填（给出错误 + 重试，不阻断保存）
    const presetsDown = liveState(initialChecks())
    presetsDown.presetsFail = true
    const degraded = await openPage(env, presetsDown, '/servers/srv-alpha?tab=checks')
    await degraded.page.waitForSelector('[data-testid="server-checks-add"]', { timeout: 15000 })
    await degraded.page.click('[data-testid="server-checks-add"]')
    await degraded.page.waitForSelector('[data-testid="check-form-presets-error"]', { timeout: 15000 })
    await degraded.page.fill('#check-form-name', '手填检测项')
    await degraded.page.fill('#check-form-target', 'nginx')
    await degraded.page.click('#check-form-submit')
    await degraded.page.waitForFunction(
      () => document.querySelectorAll('[data-testid="server-check-row"]').length === 3,
      null,
      { timeout: 15000 },
    )
    check('预设拉取失败不阻断手填保存', presetsDown.created.length === 1, `${presetsDown.created.length} 条`)
    check('手填保存仍只绑定当前服务器', JSON.stringify(presetsDown.created[0]?.server_ids) === '["srv-alpha"]')
    await degraded.context.close()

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
