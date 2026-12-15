#!/usr/bin/env node
/**
 * IDE-17 真机时间维度验证（测试角色临时工具，非产品代码）：
 * 真实浏览器 + 真实控制端(内嵌前端) + DEV-ONLY devssh，观察发布列表在「不点刷新」下
 * 由 running 自动推进到 成功，并观察终态后不再发轮询请求。
 * 前置：由 ide17_browser_live.sh 启动后端并注入 LEADSTACK_PORT / LEADSTACK_ADMIN_PASS /
 *       LIVE_RELEASE_ID / LIVE_VERSION。所有账号均为本地伪造占位。
 */
import { createRequire } from 'node:module'
import { execFileSync } from 'node:child_process'
import { join } from 'node:path'
const require = createRequire(import.meta.url)

// 先用仓库内 harness 的口径：本地包 → 全局包 → 缓存 chromium；不写死机器路径。
function loadChromium() {
  const candidates = ['playwright']
  try { candidates.push(join(execFileSync('npm', ['root', '-g'], { encoding: 'utf8' }).trim(), 'playwright')) } catch {}
  for (const id of candidates) {
    try { const pw = require(id); if (pw.chromium) return pw.chromium } catch {}
  }
  throw new Error('找不到 playwright —— 环境缺失，不是断言失败')
}

const PORT = process.env.LEADSTACK_PORT
const ADMIN_PASS = process.env.LEADSTACK_ADMIN_PASS
const VERSION = process.env.LIVE_VERSION
const BASE = `http://127.0.0.1:${PORT}`
let PASS = 0, FAIL = 0
const ok = (m) => { console.log('PASS | ' + m); PASS++ }
const no = (m) => { console.log('FAIL | ' + m); FAIL++ }
const ev = (m) => console.log('EV   | ' + m)

const chromium = loadChromium()
const browser = await chromium.launch({ headless: true })
try {
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 } })
  const apiCalls = []
  page.on('request', (req) => {
    if (req.url().includes('/api/v1/releases')) apiCalls.push({ t: Date.now(), url: req.url() })
  })
  const errors = []
  page.on('pageerror', (e) => errors.push(e.message))

  await page.goto(`${BASE}/#/login`, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('#login-username', { timeout: 15000 })
  await page.fill('#login-username', 'admin')
  await page.fill('#login-password', ADMIN_PASS)
  await page.click('#login-submit')
  await page.waitForSelector('.ls-shell', { timeout: 15000 })
  ok('真实浏览器登录真实控制端成功')

  await page.goto(`${BASE}/#/releases`, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('table', { timeout: 15000 })
  // 找到本次发布的版本所在行
  const row = page.locator('tr', { hasText: VERSION }).first()
  await row.waitFor({ timeout: 15000 })
  const badge = row.locator('.ls-badge')
  const first = (await badge.innerText()).trim()
  ev(`首屏状态徽标="${first}" 版本=${VERSION}`)

  // 不点任何刷新：等状态自己推进到「成功」
  let sawRunning = /发布中|运行中|pending|running/i.test(first) || first.includes('发布中')
  let finalText = first
  const deadline = Date.now() + 40000
  while (Date.now() < deadline) {
    await page.waitForTimeout(700)
    finalText = (await badge.innerText()).trim()
    if (/发布中|运行中/.test(finalText)) sawRunning = true
    if (finalText.includes('成功')) break
  }
  ev(`观察结束状态徽标="${finalText}" 期间出现过运行态=${sawRunning}`)
  if (finalText.includes('成功')) ok('不点刷新，发布列表状态自动推进到「成功」（真后端真编排器）')
  else no(`状态未自动推进到成功（实际="${finalText}"）`)

  // 终态后不再轮询：静置 7s，统计终态达成后的 /releases 列表请求增量
  const mark = Date.now()
  const before = apiCalls.filter((c) => c.t <= mark).length
  await page.waitForTimeout(7000)
  const after = apiCalls.length
  ev(`终态静置 7s：/releases 请求数 ${before} → ${after}`)
  // 2.5s 轮询若未停表，7s 内至少 +2；允许 0（完全停止）或极少（收尾请求）
  const delta = after - before
  if (delta <= 1) ok(`终态后轮询停止（7s 内新增请求=${delta}）`)
  else no(`终态后仍在轮询（7s 内新增请求=${delta}）`)

  if (errors.length === 0) ok('浏览器无未捕获异常')
  else no('浏览器出现未捕获异常: ' + errors.slice(0, 3).join(' | '))
  console.log(`\nRESULT: PASS=${PASS} FAIL=${FAIL}`)
  process.exitCode = FAIL === 0 ? 0 : 1
} finally {
  await browser.close()
}
