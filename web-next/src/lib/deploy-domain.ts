import type { AppItem, CreateAppPayload, HealthcheckProbe, Release, ReleaseStatus, Server } from './api'

/**
 * 发布域纯函数：筛选、状态映射、表单校验。
 *
 * 页面与对话框只调用这里的函数，不在模板里各写一套
 * 「状态 → 文案 / 颜色」映射，也不在事件处理里散落校验规则，
 * 这样同一份口径能被冒烟脚本与后续单测直接断言。
 */

/** 应用表单值（全部是字符串，方便直接绑 input）。 */
export type AppScenario = 'command' | 'inplace' | 'release' | 'compose' | 'systemd' | 'baota'

export interface AppFormValues {
  name: string
  slug: string
  root: string
  description: string
  /** 服务器标签（只从现有服务器标签里选，不自由输入；空 = 未绑定） */
  serverTags: string[]
  scenario: AppScenario
  deployMode: string
  healthcheckPath: string
  healthcheckPort: string
  /** 探测位置三选一（迁移 0021）；清空语义 = 选 server（后端 null/空串也回到 server） */
  healthcheckProbe: HealthcheckProbe
  /** 自定义探测主机（仅 probe=custom 时参与校验与提交；切走时保留，方便切回） */
  healthcheckProbeHost: string
  restartCmd: string
  envJson: string
  /** inplace: 接管既有目录 */
  targetDir: string
  /** inplace: 同步时保留的路径 */
  keepPaths: string
  /** 首版初始化脚本 */
  initScript: string
  /** 失败/健康检查失败时回滚脚本 */
  rollbackScript: string
  /** 自定义脚本模式的完整更新脚本 */
  deployScript: string
  /** 内联方案类型 */
  deployTemplateKind: 'binary' | 'compose' | 'systemd'
  /** 内联方案内容 */
  deployTemplateContent: string
  /** 宝塔站点 */
  siteName: string
  sitePort: string
  siteType: 'static' | 'php'
}

export type AppFormErrors = Partial<Record<keyof AppFormValues, string>>

export function emptyAppForm(): AppFormValues {
  return {
    name: '',
    slug: '',
    root: '',
    description: '',
    scenario: 'release',
    deployMode: 'release',
    healthcheckPath: '',
    healthcheckPort: '',
    healthcheckProbe: 'server',
    healthcheckProbeHost: '',
    restartCmd: '',
    envJson: '',
    targetDir: '',
    keepPaths: '',
    initScript: '',
    rollbackScript: '',
    deployScript: '',
    deployTemplateKind: 'binary',
    deployTemplateContent: '',
    serverTags: [],
    siteName: '',
    sitePort: '',
    siteType: 'static',
  }
}

/** 从应用数据反推用户可理解的部署场景。 */
export function appScenario(app: AppItem): AppScenario {
  if (app.provider === 'baota') return 'baota'
  if (app.deploy_mode === 'script') return 'command'
  if (app.deploy_mode === 'inplace') return 'inplace'
  if (app.deploy_template_kind === 'compose') return 'compose'
  if (app.deploy_template_kind === 'systemd') return 'systemd'
  return 'release'
}

/** 应用是否已有内联方案；旧应用没有时会回退到发布时选择模板。 */
export function appHasInlineRecipe(app: AppItem): boolean {
  if (app.provider === 'baota') return true
  if (app.deploy_mode === 'inplace') return true
  if (app.deploy_mode === 'script') return Boolean(app.deploy_script?.trim())
  return Boolean(app.deploy_template_kind)
}

export function appFormFromItem(app: AppItem): AppFormValues {
  return {
    name: app.name,
    slug: app.slug,
    root: app.root ?? '',
    description: app.description ?? '',
    scenario: appScenario(app),
    deployMode: app.deploy_mode || 'release',
    healthcheckPath: app.healthcheck_path ?? '',
    healthcheckPort: app.healthcheck_port === null ? '' : String(app.healthcheck_port),
    healthcheckProbe: app.healthcheck_probe ?? 'server',
    healthcheckProbeHost: app.healthcheck_probe_host ?? '',
    restartCmd: app.restart_cmd ?? '',
    envJson: app.env_json ?? '',
    targetDir: app.target_dir ?? '',
    keepPaths: app.keep_paths ?? '',
    initScript: app.init_script ?? '',
    rollbackScript: app.rollback_script ?? '',
    deployScript: app.deploy_script ?? '',
    deployTemplateKind: (app.deploy_template_kind as 'binary' | 'compose' | 'systemd') || 'binary',
    deployTemplateContent: app.deploy_template_content ?? '',
    serverTags: [...(app.server_tags ?? [])],
    siteName: app.site_name ?? '',
    sitePort: app.site_port === null ? '' : String(app.site_port),
    siteType: (app.site_type as 'static' | 'php') || 'static',
  }
}

const SLUG_PATTERN = /^[a-z0-9][a-z0-9-]{0,62}$/

/** 必填与格式校验：返回 i18n 键（页面用 t() 渲染），空对象表示通过。 */
export function validateAppForm(values: AppFormValues): AppFormErrors {
  const errors: AppFormErrors = {}
  const name = values.name.trim()
  const slug = values.slug.trim()
  if (name === '') errors.name = 'apps.form.nameRequired'
  else if (name.length > 64) errors.name = 'apps.form.nameTooLong'
  if (slug === '') errors.slug = 'apps.form.slugRequired'
  else if (!SLUG_PATTERN.test(slug.toLowerCase())) errors.slug = 'apps.form.slugInvalid'
  if (values.scenario === 'command' && values.deployScript.trim() === '') {
    errors.deployScript = 'apps.form.deployScriptRequired'
  }
  if (values.scenario === 'inplace' && values.root.trim() === '') {
    errors.root = 'apps.form.targetDirRequired'
  }
  if ((values.scenario === 'compose' || values.scenario === 'systemd') && values.deployTemplateContent.trim() === '') {
    errors.deployTemplateContent = 'apps.form.templateContentRequired'
  }
  const probeHostError = healthcheckProbeHostErrorKey(values)
  if (probeHostError) errors.healthcheckProbeHost = probeHostError
  return errors
}

/* ------------------------------ 健康检查探测位置 ------------------------------ */

export const HEALTHCHECK_PROBES: readonly HealthcheckProbe[] = ['server', 'loopback', 'custom']

/** 探测位置文案键（三选一按钮与只读展示共用一份）。 */
export function healthcheckProbeLabelKey(probe: string | null | undefined): string {
  return probe === 'loopback' || probe === 'custom' ? `apps.probe.${probe}` : 'apps.probe.server'
}

/** 探测位置的说明键：告诉用户「探测从哪台机器发起」。 */
export function healthcheckProbeHintKey(probe: string | null | undefined): string {
  return probe === 'loopback' || probe === 'custom' ? `apps.probe.hint.${probe}` : 'apps.probe.hint.server'
}

/** IPv6 字面量：用 URL 解析器判合法（`[]` 内不允许再带端口/路径）。 */
function isIPv6Literal(host: string): boolean {
  if (!host.includes(':')) return false
  try {
    // 方括号包住的 IPv6 是唯一能让 URL 解析器接受的字面量形式。
    const parsed = new URL(`http://[${host}]/`)
    return parsed.hostname.startsWith('[') && parsed.port === ''
  } catch {
    return false
  }
}

/** 主机名 / 点分 IPv4（与后端 probeHostPattern 同口径）。 */
const PROBE_HOST_PATTERN = /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$/
const PROBE_HOST_MAX = 253

/**
 * 自定义探测主机校验（保存前就给出**具体**原因，不等后端 400 才报「保存失败」）。
 *
 * 规则与后端 normalizeProbeHost 逐条对齐：只接受主机名 / IPv4 / 方括号 IPv6，
 * 协议、路径、查询串、端口、用户名、空白一律拒绝并说明原因。
 * 返回 i18n 键；通过（或当前不是 custom）返回 null。
 */
export function healthcheckProbeHostErrorKey(
  values: Pick<AppFormValues, 'healthcheckProbe' | 'healthcheckProbeHost'>,
): string | null {
  if (values.healthcheckProbe !== 'custom') return null
  const host = values.healthcheckProbeHost.trim()
  if (host === '') return 'apps.form.probeHostRequired'
  if (/\s/.test(host)) return 'apps.form.probeHostWhitespace'
  if (host.includes('://')) return 'apps.form.probeHostScheme'
  if (/[/?#]/.test(host)) return 'apps.form.probeHostPath'
  if (host.includes('@')) return 'apps.form.probeHostUser'
  if (host.startsWith('[')) {
    if (!host.endsWith(']')) return 'apps.form.probeHostIpv6Bracket'
    const inner = host.slice(1, -1)
    // 方括号里只能是 IPv6；[1.2.3.4] 这种写法后端也会拒绝。
    if (!isIPv6Literal(inner)) return 'apps.form.probeHostIpv6Invalid'
    return null
  }
  if (host.includes(':')) {
    return isIPv6Literal(host) ? 'apps.form.probeHostIpv6NoBracket' : 'apps.form.probeHostPort'
  }
  if (host.length > PROBE_HOST_MAX || !PROBE_HOST_PATTERN.test(host)) return 'apps.form.probeHostInvalid'
  return null
}

export function appPayloadFromForm(values: AppFormValues): CreateAppPayload {
  const base: CreateAppPayload = {
    name: values.name.trim(),
    slug: values.slug.trim().toLowerCase(),
    description: values.description.trim() || undefined,
    healthcheck_path: values.healthcheckPath.trim() || null,
    healthcheck_port: parseHealthcheckPort(values.healthcheckPort),
    // 三选一总是显式下发当前选择：缺键等于「不改」，会让界面上切回默认静默丢失。
    healthcheck_probe: values.healthcheckProbe,
    // custom 才带主机；非 custom 缺键 = 后端保留原值（切回来不用重填）。
    ...(values.healthcheckProbe === 'custom'
      ? { healthcheck_probe_host: values.healthcheckProbeHost.trim() }
      : {}),
    env_json: values.envJson.trim() || null,
    // 总是携带完整数组（所见即所存）：PATCH 缺键等于「不改」，会让界面上的改动静默丢失。
    server_tags: [...values.serverTags],
  }
  if (values.scenario === 'command') {
    return {
      ...base,
      root: values.root.trim() || undefined,
      deploy_mode: 'script',
      deploy_script: values.deployScript.trim() || null,
      rollback_script: values.rollbackScript.trim() || null,
      deploy_template_kind: 'binary',
      deploy_template_content: null,
    }
  }
  if (values.scenario === 'inplace') {
    return {
      ...base,
      deploy_mode: 'inplace',
      root: values.root.trim() || undefined,
      target_dir: values.root.trim() || null,
      keep_paths: values.keepPaths.trim() || null,
      restart_cmd: values.restartCmd.trim() || null,
      init_script: values.initScript.trim() || null,
      deploy_template_kind: 'binary',
      deploy_template_content: null,
    }
  }
  if (values.scenario === 'baota') {
    return {
      ...base,
      provider: 'baota',
      site_name: values.siteName.trim() || undefined,
      site_port: String(values.sitePort ?? '').trim() ? Number(values.sitePort) : undefined,
      site_type: values.siteType,
      deploy_mode: 'release',
      root: values.root.trim() || undefined,
    }
  }
  const kind = values.scenario === 'compose' ? 'compose' : values.scenario === 'systemd' ? 'systemd' : 'binary'
  return {
    ...base,
    deploy_mode: 'release',
    root: values.root.trim() || undefined,
    restart_cmd: values.scenario === 'release' ? values.restartCmd.trim() || null : null,
    deploy_template_kind: values.deployTemplateContent.trim() ? kind : null,
    deploy_template_content: values.deployTemplateContent.trim() || null,
  }
}

/**
 * 健康检查端口：空 → null（清空该字段，后端落 NULL）；0 → 0（后端兼容旧契约，同样视为清除）；
 * 非数字或越界 → 交给后端 400，这里不静默改值。
 */
export function parseHealthcheckPort(raw: string | number | null | undefined): number | null {
  const text = String(raw ?? '').trim()
  if (text === '') return null
  const value = Number(text)
  if (!Number.isInteger(value)) return null
  return value
}

/** 应用搜索文本：名称 / 标识 / 根目录 / 描述，任一命中即可。 */
export function appSearchText(app: AppItem): string {
  return [app.name, app.slug, app.root ?? '', app.description ?? ''].join(' ').toLowerCase()
}

export function filterApps(apps: readonly AppItem[], keyword: string): AppItem[] {
  const needle = keyword.trim().toLowerCase()
  if (needle === '') return apps.slice()
  return apps.filter((app) => appSearchText(app).includes(needle))
}

export function appScenarioLabelKey(scenario: AppScenario): string {
  return `apps.scenario.${scenario}`
}

export function deployModeLabelKey(mode: string | null | undefined): string {
  if (mode === 'inplace') return 'apps.mode.inplace'
  if (mode === 'script') return 'apps.mode.script'
  return 'apps.mode.release'
}

/* ------------------------------ 发布单 ------------------------------ */

export const RELEASE_STATUSES: ReleaseStatus[] = ['pending', 'running', 'success', 'failed', 'canceled']

/** 状态文案键；未知状态回退到 pending 的文案，不把原始枚举塞给用户。 */
export function releaseStatusLabelKey(status: string | null | undefined): string {
  return RELEASE_STATUSES.includes(status as ReleaseStatus)
    ? `releases.status.${status}`
    : 'releases.status.pending'
}

/** 未进终态的状态：只要还有这些状态，页面就该继续自动刷新。 */
export const ACTIVE_RELEASE_STATUSES: ReleaseStatus[] = ['pending', 'running']

/** 单条状态是否还会继续变化（终态 success/failed/canceled 为 false）。 */
export function releaseStatusIsActive(status: string | null | undefined): boolean {
  return ACTIVE_RELEASE_STATUSES.includes(status as ReleaseStatus)
}

/**
 * 这条发布是否还需要轮询：状态未进终态，或任一服务器 run 仍在跑。
 * 列表页「有任意一条为真就轮询」、详情页「本条为真就轮询」都用这一个口径。
 */
export function releaseIsActive(release: Release): boolean {
  if (releaseStatusIsActive(release.status)) return true
  return (release.runs ?? []).some((run) => releaseStatusIsActive(run.status))
}

/** 状态 → 语义色调（颜色只有这三档 + 中性，避免同义异色）。 */
export function releaseStatusTone(status: string | null | undefined): 'success' | 'danger' | 'warning' | 'muted' {
  if (status === 'success') return 'success'
  if (status === 'failed') return 'danger'
  if (status === 'running' || status === 'pending') return 'warning'
  return 'muted'
}

export interface ReleaseStats {
  success: number
  failed: number
  active: number
  canceled: number
  total: number
}

export function releaseStats(release: Release): ReleaseStats {
  const runs = release.runs ?? []
  let success = 0
  let failed = 0
  let active = 0
  let canceled = 0
  for (const run of runs) {
    if (run.status === 'success') success += 1
    else if (run.status === 'failed') failed += 1
    else if (run.status === 'canceled') canceled += 1
    else active += 1
  }
  return { success, failed, active, canceled, total: runs.length }
}

/** app_id → 应用名：列表页一次拉取应用列表后建表复用，避免每行发一次请求。 */
export function buildAppNameMap(apps: readonly AppItem[]): Map<string, string> {
  const map = new Map<string, string>()
  for (const app of apps) map.set(app.id, app.name)
  return map
}

/**
 * 发布单的应用名：优先 release 自带的 app_name；
 * 后端只返回 app_id（旧后端）时用应用列表映射出的名字兜底；
 * 映射不到（应用列表不可读或应用已删）再用 app_slug，最后回退 app_id。
 */
export function releaseAppLabel(release: Release, appNames?: ReadonlyMap<string, string> | null): string {
  return release.app_name || appNames?.get(release.app_id) || release.app_slug || release.app_id
}

/** 发布时长（秒）；未开始 / 未结束返回 null，由调用方显示占位符。 */
export function releaseDurationSeconds(release: Release): number | null {
  if (!release.started_at || !release.finished_at) return null
  return Math.max(0, Math.round((release.finished_at - release.started_at) / 1000))
}

export function releaseSearchText(release: Release, appNames?: ReadonlyMap<string, string> | null): string {
  return [releaseAppLabel(release, appNames), release.version, release.id].join(' ').toLowerCase()
}

export function filterReleases(
  releases: readonly Release[],
  filters: {
    keyword?: string
    appId?: string
    status?: string
    /** 关键词要按界面显示的应用名匹配，所以搜索也需要同一张 app_id → 名称表。 */
    appNames?: ReadonlyMap<string, string> | null
  } = {},
): Release[] {
  const needle = (filters.keyword ?? '').trim().toLowerCase()
  return releases.filter((release) => {
    if (filters.appId && release.app_id !== filters.appId) return false
    if (filters.status && release.status !== filters.status) return false
    if (needle !== '' && !releaseSearchText(release, filters.appNames).includes(needle)) return false
    return true
  })
}

/** 灰度先发台数的上限：至少给剩余批次留一台。 */
export function canaryMaxFor(serverCount: number): number {
  return Math.max(1, serverCount - 1)
}

/* ------------------------------ 发布表单 ------------------------------ */

export interface ReleaseFormValues {
  appId: string
  version: string
  templateId: string
  artifactId: string
  serverIds: string[]
  strategy: 'all' | 'canary'
  canaryCount: string
  holdMinutes: string
}

export type ReleaseFormErrors = Partial<Record<keyof ReleaseFormValues, string>>

export function emptyReleaseForm(appId = ''): ReleaseFormValues {
  return {
    appId,
    version: '',
    templateId: '',
    artifactId: '',
    serverIds: [],
    strategy: 'all',
    canaryCount: '1',
    holdMinutes: '0',
  }
}

const VERSION_PATTERN = /^\d+(\.\d+){0,3}([-+][0-9A-Za-z.-]+)?$/

export function validateReleaseForm(values: ReleaseFormValues): ReleaseFormErrors {
  const errors: ReleaseFormErrors = {}
  if (values.appId.trim() === '') errors.appId = 'apps.releaseForm.appRequired'
  if (values.version.trim() === '') errors.version = 'apps.releaseForm.versionRequired'
  else if (!VERSION_PATTERN.test(values.version.trim())) errors.version = 'apps.releaseForm.versionInvalid'
  if (values.serverIds.length === 0) errors.serverIds = 'apps.releaseForm.serversRequired'
  if (values.strategy === 'canary') {
    if (values.serverIds.length < 2) errors.canaryCount = 'release.canaryNeedTwo'
    else {
      const max = canaryMaxFor(values.serverIds.length)
      const count = Number(values.canaryCount)
      if (!Number.isInteger(count) || count < 1 || count > max) errors.canaryCount = 'release.canaryCountInvalid'
    }
    if (values.strategy === 'canary') {
      const hold = Number(values.holdMinutes)
      if (!Number.isInteger(hold) || hold < 0 || hold > 60) errors.holdMinutes = 'release.canaryHoldInvalid'
    }
  }
  return errors
}

export function releasePayloadFromForm(values: ReleaseFormValues): {
  app_id: string
  template_id: string
  version: string
  artifact_id: string
  server_ids: string[]
  strategy?: 'all' | 'canary'
  canary_count?: number
  hold_seconds?: number
} {
  const payload = {
    app_id: values.appId.trim(),
    template_id: values.templateId.trim(),
    version: values.version.trim(),
    artifact_id: values.artifactId.trim(),
    server_ids: values.serverIds.slice(),
  }
  if (values.strategy !== 'canary') return payload
  return {
    ...payload,
    strategy: 'canary',
    canary_count: Number(values.canaryCount),
    hold_seconds: Number(values.holdMinutes) * 60,
  }
}

/* ------------------------------ 应用标签 / 发布目标 ------------------------------ */

/** 应用可绑定的标签数量上限（与后端 normalizeAppServerTags 一致）。 */
export const APP_SERVER_TAGS_MAX = 20

/** 单个标签的长度上限（与后端一致，仅做「达上限禁用 + 计数」提示）。 */
export const APP_SERVER_TAG_LENGTH_MAX = 40

/** 阻断块 id：提交/预览按钮 disabled 时用 aria-describedby 指向它。 */
export const RELEASE_TARGETS_BLOCKED_ID = 'release-targets-blocked'

/** 目标服务器区的状态机取值（顺序即判据顺序）。 */
export type ReleaseTargetState =
  | 'no-app'
  | 'loading'
  | 'load-failed'
  | 'no-servers'
  | 'unbound'
  | 'no-match'
  | 'matched'

export interface ReleaseTargets {
  state: ReleaseTargetState
  /** 应用绑定的标签（已去空去重） */
  tags: string[]
  /** M：当前账号授权范围内的全部服务器数 */
  total: number
  /** 可选（命中）服务器；unbound 态等于全部服务器 */
  available: Server[]
  /** N：命中数 */
  hitCount: number
  /** 是否阻断提交与预览 */
  blocked: boolean
  /** 阻断原因块的 id（非阻断态为 null） */
  blockedId: string | null
}

/** 单台服务器是否命中应用标签：多标签 OR，未绑定标签一律命中。 */
export function matchesAppServerTags(server: Pick<Server, 'tags'>, tags: readonly string[]): boolean {
  if (tags.length === 0) return true
  return server.tags.some((tag) => tags.includes(tag))
}

/** 按应用标签筛出可选目标（OR 语义）。 */
export function releaseTargetServers(servers: readonly Server[], tags: readonly string[]): Server[] {
  return servers.filter((server) => matchesAppServerTags(server, tags))
}

export interface ReleaseTargetsInput {
  /** 已选应用 id；空串 = 还没选应用 */
  appId: string
  /** 已选应用的 server_tags；字段缺失按未绑定处理 */
  appServerTags?: readonly string[] | null
  /** 当前账号授权范围内的全部服务器（M） */
  servers: readonly Server[]
  /** 选项加载中：先于一切空态判断，避免把「还没加载」误读成「没有可用服务器」 */
  optionsLoading?: boolean
  /** 选项加载失败 */
  optionsFailed?: boolean
}

/**
 * 发布弹窗目标区的三态判定（唯一口径，两个入口共用本函数）：
 *
 * no-app → loading → load-failed → no-servers(M=0) → unbound → no-match → matched
 *
 * `M === 0` 必须早于 unbound/no-match：受限账号看到的应是「授权范围内没有服务器」，
 * 而不是被误导去改标签。
 */
export function resolveReleaseTargets(input: ReleaseTargetsInput): ReleaseTargets {
  const tags = [...new Set((input.appServerTags ?? []).filter((tag) => tag.trim() !== ''))]
  const servers = input.servers
  const total = servers.length
  const available = releaseTargetServers(servers, tags)
  const base = { tags, total, available, hitCount: available.length }
  const blocking = (state: ReleaseTargetState): ReleaseTargets => ({
    ...base,
    state,
    blocked: true,
    blockedId: RELEASE_TARGETS_BLOCKED_ID,
  })

  if (input.appId.trim() === '') return { ...base, state: 'no-app', blocked: false, blockedId: null }
  if (input.optionsLoading) return { ...base, state: 'loading', blocked: true, blockedId: null }
  if (input.optionsFailed) return blocking('load-failed')
  if (total === 0) return blocking('no-servers')
  if (tags.length === 0) return { ...base, state: 'unbound', blocked: false, blockedId: null }
  if (available.length === 0) return blocking('no-match')
  return { ...base, state: 'matched', blocked: false, blockedId: null }
}

/**
 * 切换应用后收敛已勾选目标：只保留新应用仍可选中的服务器。
 * 返回值里带上被清掉的台数，供界面给一次性提示（不能带着隐性越界目标提交）。
 */
export function reconcileReleaseTargetIds(
  serverIds: readonly string[],
  available: readonly Server[],
): { ids: string[]; removed: number } {
  const allowed = new Set(available.map((server) => server.id))
  const ids = serverIds.filter((id) => allowed.has(id))
  return { ids, removed: serverIds.length - ids.length }
}
