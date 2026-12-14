import { t } from '../i18n'
import { pushToast } from './toast'
/**
 * 控制端 REST 客户端。
 *
 * 契约见 docs/ARCHITECTURE.md 第 3 节：
 *   - 成功：{"data": ...}；失败：{"error":{"code","message"}}
 *   - 除 /auth/login 外均需 Authorization: Bearer <jwt>
 *   - 所有路径前缀 /api/v1（/healthz 除外）
 *   - 时间戳统一为 Unix 毫秒
 *
 * 开发态由 vite.config.ts 把 /api 代理到 http://127.0.0.1:8080；
 * 生产态与 API 同源（Go 二进制同一端口提供）。
 */

const API_PREFIX = '/api/v1'
const TOKEN_STORAGE_KEY = 'leadstack.token'

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  /** 后端 error.details（登录限流剩余次数、retry_after_s 等） */
  readonly details: Record<string, unknown> | null
  /**
   * 后端 error.request_id（与响应头 X-Request-Id 同值，无中间件时为空串 → 归一为 null）。
   * 用途：T-13 的 errorMessage 在错误提示后追加「请求编号 xxx」（i18n 键 errors.requestId），
   * 用户报障时可直接用它去后端日志里定位那一次请求。
   */
  readonly requestId: string | null

  constructor(
    status: number,
    code: string,
    message: string,
    details: Record<string, unknown> | null = null,
    requestId: string | null = null,
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
    this.requestId = requestId
  }
}

/**
 * 从错误信封/响应头里取 request_id：优先 body 的 error.request_id（T-05 起所有错误体都带），
 * 再退回响应头 X-Request-Id；都没有（或为空串）时返回 null，调用方不必再判空字符串。
 */
function pickRequestId(envelope: ErrorEnvelope | null, response: Response): string | null {
  const fromBody = envelope?.error?.request_id
  const candidate =
    typeof fromBody === 'string' && fromBody.trim() !== ''
      ? fromBody
      : (response.headers.get('X-Request-Id') ?? '')
  const trimmed = candidate.trim()
  return trimmed === '' ? null : trimmed
}

/* ------------------------------------------------------------------ */
/* 登录态存储                                                          */
/* ------------------------------------------------------------------ */

export function getToken(): string | null {
  try {
    return window.localStorage.getItem(TOKEN_STORAGE_KEY)
  } catch {
    return null
  }
}

export function setToken(token: string): void {
  try {
    window.localStorage.setItem(TOKEN_STORAGE_KEY, token)
  } catch {
    /* 隐私模式下忽略，内存态仍可用 */
  }
}

export function clearToken(): void {
  try {
    window.localStorage.removeItem(TOKEN_STORAGE_KEY)
  } catch {
    /* ignore */
  }
}

type UnauthorizedHandler = () => void
let unauthorizedHandler: UnauthorizedHandler | null = null

/** 任意请求收到 401 时触发（登录接口除外），用于自动登出。 */
export function onUnauthorized(handler: UnauthorizedHandler): () => void {
  unauthorizedHandler = handler
  return () => {
    if (unauthorizedHandler === handler) unauthorizedHandler = null
  }
}

/* ------------------------------------------------------------------ */
/* 基础请求                                                            */
/* ------------------------------------------------------------------ */

interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  body?: unknown
  auth?: boolean
  signal?: AbortSignal
  /** 返回完整信封（用于分页 page 字段） */
  rawPayload?: boolean
  /**
   * body 是 FormData 时置 true：不设 Content-Type（必须由浏览器生成带 boundary 的值，
   * 手写 application/json 或 application/x-www-form-urlencoded 都会让后端解析 multipart 失败），
   * 且 body 原样透传而不 JSON.stringify。
   */
  formData?: boolean
  /** 高频轮询等场景由调用方自行展示错误时，禁止再弹全局 5xx toast。 */
  suppressServerErrorToast?: boolean
}

interface ErrorEnvelope {
  error?: {
    code?: string
    message?: string
    details?: Record<string, unknown> | null
    /** 后端统一错误体的请求编号（T-05），与响应头 X-Request-Id 一致 */
    request_id?: string
  }
}

async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { method = 'GET', body, auth = true, signal, formData = false } = options
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (body !== undefined && !formData) headers['Content-Type'] = 'application/json'
  const token = getToken()
  if (auth && token) headers.Authorization = `Bearer ${token}`

  let response: Response
  try {
    response = await fetch(`${API_PREFIX}${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : formData ? (body as FormData) : JSON.stringify(body),
      signal,
    })
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error
    throw new ApiError(0, 'network_error', t('s.0578'))
  }

  const text = await response.text()
  let payload: unknown = null
  if (text) {
    try {
      payload = JSON.parse(text)
    } catch {
      payload = null
    }
  }

  if (!response.ok) {
    const envelope = payload as ErrorEnvelope | null
    const apiError = new ApiError(
      response.status,
      envelope?.error?.code ?? 'http_error',
      envelope?.error?.message ?? t('s.0579', { '0': response.status }),
      toRecord(envelope?.error?.details),
      pickRequestId(envelope, response),
    )
    // 5xx 是服务端自身故障：页面内联提示容易被后续操作清掉，且用户需要请求编号去查日志，
    // 所以统一再弹一个常驻提示（4xx 属于表单/权限问题，交给各页内联展示，避免重复打扰）。
    if (response.status >= 500 && !options.suppressServerErrorToast) {
      pushToast({ tone: 'error', title: t('errors.serverError'), message: apiError.message, requestId: apiError.requestId })
    }
    if (response.status === 401 && auth) {
      clearToken()
      unauthorizedHandler?.()
    }
    throw apiError
  }

  if (options.rawPayload) return payload as T
  if (payload !== null && typeof payload === 'object' && 'data' in payload) {
    return (payload as { data: T }).data
  }
  return payload as T
}

/** 分页接口：显式传 limit 时返回 {data:[...], page:{...}}；不传时仍是数组。 */
async function requestPaged<T>(
  path: string,
  normalize: (raw: unknown) => T,
): Promise<Paged<T>> {
  const payload = await request<unknown>(path, { rawPayload: true })
  const record = toRecord(payload)
  const dataField = record?.data
  const dataRecord = toRecord(dataField)
  const itemsRaw = Array.isArray(payload)
    ? payload
    : Array.isArray(dataField)
      ? dataField
      : dataRecord
        ? extractList(dataRecord, ['logs', 'items', 'entries', 'runs'])
        : []
  const page = toPageInfo(record?.page) ?? toPageInfo(dataRecord?.page)
  return { items: itemsRaw.map(normalize), page }
}

/** 分页元信息归一（`page` 可能与 `data` 同级，也可能在 `data.page`）；缺失返回 null。 */
function toPageInfo(input: unknown): PageInfo | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    next_cursor: toText(raw.next_cursor ?? raw.nextCursor),
    has_more: toBool(raw.has_more ?? raw.hasMore),
  }
}

/**
 * multipart 上传（制品上传用）：信封与 401 处理完全复用 request，只是把 body 换成 FormData。
 * 早期这里是一份 fetch 的复制品，加 formData 选项后没有理由再养两份错误处理。
 */
async function requestMultipart<T>(
  path: string,
  form: FormData,
  options: { auth?: boolean } = {},
): Promise<T> {
  return request<T>(path, { method: 'POST', body: form, formData: true, auth: options.auth })
}

/**
 * POST /system/update/upload —— 用本地二进制升级控制端（multipart：file、allow_major）。
 *
 * 为什么不用 request()：fetch 读不到上传进度（fetch 的 Request.upload 没有 progress 事件），
 * 而离线升级包几十 MB，没有百分比用户只会以为界面卡死。这里用 XMLHttpRequest 的
 * upload.onprogress 拿百分比，错误信封 / 401 处理 / request_id 提取与 request() 逐条对齐。
 * 取消（signal.abort 或调用方自己的 controller.abort）以 AbortError 拒绝——调用方据此
 * 弹「已取消上传」并且**不进入轮询**，否则会把一个没提交的 job 当成进行中的升级。
 */
export function uploadUpdate(
  file: File,
  options: { allowMajor?: boolean; onProgress?: (pct: number) => void; signal?: AbortSignal } = {},
): Promise<{ job_id: string | null; status: UpdateStatus }> {
  const { allowMajor = false, onProgress, signal } = options
  return new Promise((resolve, reject) => {
    const abortError = () => new DOMException('upload aborted', 'AbortError')
    if (signal?.aborted) {
      reject(abortError())
      return
    }

    const form = new FormData()
    form.append('file', file, file.name)
    // 后端只认字符串 "true"（t6：字段 allow_major 可选 "true"），false 时也要显式给值。
    form.append('allow_major', allowMajor ? 'true' : 'false')

    const xhr = new XMLHttpRequest()
    xhr.open('POST', `${API_PREFIX}/system/update/upload`, true)
    xhr.setRequestHeader('Accept', 'application/json')
    const token = getToken()
    if (token) xhr.setRequestHeader('Authorization', `Bearer ${token}`)

    let settled = false
    const onAbort = () => xhr.abort()
    /** 终态只结算一次：abort 之后 onerror/onload 仍可能补发事件。 */
    const settle = (fn: () => void) => {
      if (settled) return
      settled = true
      signal?.removeEventListener('abort', onAbort)
      fn()
    }

    xhr.upload.onprogress = (event: ProgressEvent) => {
      if (!event.lengthComputable || event.total <= 0) return
      const pct = Math.round((event.loaded / event.total) * 100)
      onProgress?.(Math.max(0, Math.min(100, pct)))
    }

    xhr.onerror = () => settle(() => reject(new ApiError(0, 'network_error', t('s.0578'))))
    xhr.ontimeout = () => settle(() => reject(new ApiError(0, 'network_error', t('s.0578'))))
    xhr.onabort = () => settle(() => reject(abortError()))

    xhr.onload = () => {
      const text = xhr.responseText
      let payload: unknown = null
      if (text) {
        try {
          payload = JSON.parse(text)
        } catch {
          payload = null
        }
      }

      if (xhr.status < 200 || xhr.status >= 300) {
        const envelope = payload as ErrorEnvelope | null
        const headerId = (xhr.getResponseHeader('X-Request-Id') ?? '').trim()
        const bodyId = (envelope?.error?.request_id ?? '').trim()
        const apiError = new ApiError(
          xhr.status,
          envelope?.error?.code ?? 'http_error',
          envelope?.error?.message ?? t('s.0579', { '0': xhr.status }),
          toRecord(envelope?.error?.details),
          (bodyId !== '' ? bodyId : headerId) || null,
        )
        settle(() => {
          if (xhr.status === 401) {
            clearToken()
            unauthorizedHandler?.()
          }
          reject(apiError)
        })
        return
      }

      settle(() => {
        // 202 的 data 是 {job_id, status:{...}}（与 /system/update/apply 完全同形）；
        // 老版本若直接返回 job 快照也能读，交 normalizeUpdateStatus 拆这层。
        const envelope = toRecord(payload) ?? {}
        const data = toRecord(envelope.data) ?? envelope
        resolve({ job_id: toText(data.job_id ?? data.jobId), status: normalizeUpdateStatus(data) })
      })
    }

    signal?.addEventListener('abort', onAbort)
    xhr.send(form)
  })
}

/* ------------------------------------------------------------------ */
/* 数据类型（字段名严格对齐契约第 3 节）                                 */
/* ------------------------------------------------------------------ */

export type ServerStatus = 'online' | 'offline' | 'unknown'

export type ScopeMode = 'all' | 'groups' | 'servers'

export interface RoleScope {
  mode: ScopeMode
  group_ids: string[]
  server_ids: string[]
}

export interface User {
  id: string
  username: string
  role: string
  role_name: string | null
  /** 用户资料（迁移 0016） */
  display_name: string
  phone: string
  notes: string
  permissions: string[]
  scope: RoleScope
}

export interface LoginResult {
  token: string
  user: User
}

export type NetworkSource = 'settings' | 'env' | 'default' | string

export interface NetworkConfig {
  /** 配置值（未配置时为空） */
  listen: string | null
  listen_source: NetworkSource
  /** 当前进程实际监听地址 */
  active_listen: string
  public_url: string | null
  public_url_source: NetworkSource
  default_ssh_port: number
  default_ssh_port_source: NetworkSource
  /** 启动回退原因（空串表示未回退） */
  fallback_reason: string | null
  restart_required: boolean
}

export interface NetworkUpdatePayload {
  listen?: string
  public_url?: string
  default_ssh_port?: number
}

export interface UpdateAsset {
  os: string
  arch: string
  url: string
  size_bytes: number
  /** 资产文件名（控制端产物可能不带；agent 产物一般带，如 leadstack-agent_0.1.3_linux_amd64.tar.gz） */
  name?: string
  /** 另一镜像源的同名资产（GitHub ↔ Gitee）；控制端/agent 下载失败时自动重试 */
  fallback_url?: string
  /**
   * 资产 sha256。控制端自升级产物（assets）通常不返回；
   * agent 升级产物（agent_assets）必带 —— T-14 的升级弹窗要用它预填 sha256 输入框。
   */
  sha256?: string
}

export interface UpdateInfo {
  current: string
  latest: string | null
  has_update: boolean
  published_at: number | null
  release_url: string | null
  notes: string | null
  /** 该版本包含数据库迁移 */
  schema_changed: boolean
  assets: UpdateAsset[]
  /**
   * agent 产物清单（后端 UpdateInfo.agent_assets，按 os/arch 区分）。
   * 用途：T-14 服务器详情页「升级 Agent」弹窗按 server.os/server.arch 预填 version/url/sha256。
   * 老版本控制端不返回该字段，故为可选。
   */
  agent_assets?: UpdateAsset[]
  /** 当前平台/架构是否有可用产物（Windows 上恒为 false：不支持替换运行中的可执行文件） */
  upgradable: boolean
  /** 不能一键升级时的原因（如 Windows 平台限制），空表示无 */
  upgrade_note: string | null
  checked_at: number | null
  /** 检查失败原因（空表示成功）；失败时保留上次数据 */
  error: string | null
  /** 服务端是否允许自升级（LEADSTACK_UPGRADE_ENABLED） */
  upgrade_enabled: boolean
  /** 自动检查间隔（服务端配置，可能缺省） */
  check_interval: string | null
}

export type UpdatePhase =
  | 'idle'
  | 'downloading'
  | 'backing_up'
  | 'replacing'
  | 'restarting'
  | 'success'
  | 'failed'
  | 'rolled_back'
  // 服务端停滞看门狗判定的失败终态（internal/api/update_apply.go:244）。
  // 它是终态，必须与 failed 一样让面板停止轮询，否则界面会永远转圈。
  | 'stalled'
  | string

/**
 * 一条升级历史（internal/api/update_types.go: UpgradeHistoryEntry）。
 * history[0] 是最新一条；自升级重启后内存 job 丢失时，它是判定终态的唯一持久化证据。
 */
export interface UpdateHistoryEntry {
  ts: number
  outcome: string
  from_version: string
  target_version: string
  reason?: string
}

/** 落盘的在途升级状态；成功路径上 state.json 会被清掉，所以经常缺省。 */
export interface UpdatePendingState {
  target_version: string
  from_version: string
}

export interface UpdateStatus {
  job_id: string | null
  phase: UpdatePhase
  /** 后端 job.done：失败时 phase 仍是失败发生阶段（如 swap），必须靠它收口。 */
  done: boolean
  target_version: string | null
  current_version: string | null
  message: string | null
  error: string | null
  rolled_back: boolean
  backup_file: string | null
  progress: number | null
  started_at: number | null
  finished_at: number | null
  /** 服务端半程停滞预警（阶段耗时 × 2 > 停滞超时，见 update_types.go:30）。 */
  stalled: boolean
  /** 进入当前阶段的毫秒时间戳；0/undefined 表示服务端未提供。 */
  phase_started_at: number | null
  /** 当前阶段已耗时（秒），由服务端在 state 锁内算好，前端不自己拿时间戳猜。 */
  phase_elapsed_s: number | null
  /** 升级历史（最新在前）。重启后无 job 时靠它判定 success/rollback。 */
  history?: UpdateHistoryEntry[]
  /** 在途升级状态；成功路径上通常已被清掉（后端只在该文件存在时返回）。 */
  pending_state?: UpdatePendingState | null
}

export interface HealthInfo {
  status: string
  version: string
  uptime_s: number
}

export interface SystemInfo {
  version: string
  uptime_s: number
  server_count: number
  online_count: number
  /** 协作：首次安装向导是否需要引导 */
  needs_setup?: boolean
}

/** 列表/详情里附带的最新指标快照（契约 3.1，map[string]float64）。 */
export interface MetricsSummary {
  cpu_pct: number | null
  mem_used_pct: number | null
  mem_used_bytes: number | null
  disk_used_pct: number | null
  load1: number | null
  uptime_s: number | null
}

/** 主机信息（契约 8.3 hostinfo.Info / 第 10 节 host_info）。 */
export interface HostInfo {
  hostname: string | null
  os: string | null
  /** 发行版标识，如 ubuntu / debian / centos（旧 agent 可能没有） */
  os_id?: string | null
  /** 发行版名称，如 CentOS / Debian / Ubuntu */
  os_name: string | null
  os_version: string | null
  kernel: string | null
  arch: string | null
  cpu_model: string | null
  cpu_cores: number | null
  mem_total_bytes: number | null
  disk_total_bytes: number | null
  disk_used_bytes: number | null
  uptime_s: number | null
  timezone: string | null
  docker: boolean
  docker_version: string | null
  ip_addrs: string[]
  collected_at: number | null
}

export interface Server {
  id: string
  name: string
  host: string
  port: number | null
  mode: string
  status: ServerStatus
  last_seen_at: number | null
  agent_version: string | null
  os: string | null
  arch: string | null
  kernel: string | null
  tags: string[]
  metrics_summary: MetricsSummary | null
  created_at: number | null
  /** 纳管 扩展字段（契约第 10 节） */
  group: string | null
  /** 授权分组（契约第 55.4 节） */
  group_ids: string[]
  group_names: string[]
  /** 绑定的宝塔面板凭据（contract §57） */
  panel_credential_id: string | null
  credential_id: string | null
  last_error: string | null
  host_info: HostInfo | null
  /** 服务器登录脚本（迁移 0013）；空串表示未配置一键登录 */
  login_script: string
  /** 运维备注（详情接口专属，列表不返回） */
  notes: string
  /** 自定义字段（详情接口专属整包对象，列表不返回） */
  custom_fields: Record<string, string>
}

/**
 * GET /servers/{id}/access 的返回体（契约第 10 节）。
 *
 * 这是唯一回显 SSH 明文密码的接口：服务端每次读取都会写一条 `server.access` 审计，
 * 因此前端只在卡片挂载/手动重试时读取一次，禁止放进轮询。
 */
/** GET /servers/status 的轻量快照：列表高频轮询只合并这些字段。 */
export interface ServerStatusSnapshot {
  id: string
  status: ServerStatus
  last_seen_at: number | null
  agent_version: string | null
  last_error: string | null
  metrics_summary: MetricsSummary | null
}

export interface ServerAccess {
  server_id: string
  name: string
  host: string
  port: number | null
  username: string
  password: string
  /** 凭证类型：password / key（key 无密码时 password 为空串） */
  auth_type: string
}

/**
 * GET /servers/{id}/panel 的返回体：服务器绑定的面板入口。
 *
 * 与 ServerAccess 的区别：这里只有面板地址与鉴权方式，绝不返回凭证 api_key；
 * 面板地址本身含安全入口路径（等同口令），服务端写 `server.panel` 审计。
 */
export interface ServerPanel {
  server_id: string
  panel_url: string
  /** 面板鉴权方式：baota（宝塔面板）等，取后端返回原值 */
  auth_type: string
}

export type CredentialKind = 'password' | 'key' | 'baota' | string

/** 凭证对外元数据：接口绝不返回密钥内容。 */
export interface Credential {
  id: string
  name: string
  kind: CredentialKind | string
  username: string
  fingerprint: string | null
  created_at: number | null
  server_count: number
  /** 宝塔面板地址（kind=baota） */
  panel_url: string | null
  /** 是否跳过面板证书校验 */
  insecure_skip_verify: boolean
}

export interface CreateCredentialPayload {
  name: string
  kind: CredentialKind
  username?: string
  password?: string
  private_key?: string
  passphrase?: string
  /** kind=baota：面板地址，如 https://1.2.3.4:8888 */
  panel_url?: string
  /** kind=baota：面板 API 密钥 */
  api_key?: string
  /** kind=baota：跳过面板证书校验（自签证书时使用） */
  insecure_skip_verify?: boolean
}

export interface SecurityFinding {
  id: string
  level: 'critical' | 'high' | 'medium' | 'low' | 'ok' | string
  title: string
  detail: string
  recommendation?: string
}

export interface SecurityAudit {
  server_id: string
  score: number
  checked_at: number
  findings: SecurityFinding[]
}

export interface DatabaseBackupConfig {
  id: string
  server_id: string
  databases: string[]
  host: string
  port: number
  username: string
  interval_hours: number
  retention: number
  enabled: boolean
  last_run_at: number | null
  next_run_at: number
  last_error: string | null
  created_at: number
  updated_at: number
}

export interface DatabaseBackupFile {
  name: string
  size: number
  mod_time: number
}

/** 一次备份执行里的单个产物文件（`available` 由后端按磁盘现状计算，不是落库快照）。 */
export interface DatabaseBackupRunFile {
  name: string
  size_bytes: number
  available: boolean
}

/** 一次备份执行历史（`GET /servers/{id}/database-backups/{configID}/runs`）。 */
export interface DatabaseBackupRun {
  id: string
  config_id: string
  server_id: string
  /** manual | scheduled；后端将来可能扩展，未知值原样展示。 */
  trigger: string
  started_at: number
  finished_at: number | null
  /** 起止时间派生的耗时；执行中（result=running）为 null。 */
  duration_ms: number | null
  /** success | failed | running */
  result: string
  file_name: string | null
  /** 该次执行产出的总大小（多个库时是合计）。 */
  size_bytes: number
  /**
   * 产物清单：下载可行性看每条的 `available`（后端读时 stat 磁盘，清理后为 false）。
   * 没有整体级「可下载」布尔值——一次执行可能产出多个文件，粒度只能到文件。
   */
  files: DatabaseBackupRunFile[]
  error: string | null
  created_at: number
}

export interface DatabaseBackupRunFilters {
  limit?: number
  cursor?: string | null
}

export interface SaveDatabaseBackupConfigPayload {
  id?: string
  databases: string[]
  host: string
  port: number
  username: string
  password?: string
  interval_hours: number
  retention: number
  enabled: boolean
}

export interface TestConnectionResult {
  ok: boolean
  latency_ms: number | null
  ssh_banner: string | null
  host_key_fingerprint: string | null
  error?: string | null
}

export interface MetricPoint {
  ts: number
  value: number
}

export interface MetricSeries {
  metric: string
  points: MetricPoint[]
}

export type MetricsStep = 'raw' | '1m' | '1h'

export interface MetricsResponse {
  series: MetricSeries[]
  step: string
}

export type BatchAction =
  | 'test-connection'
  | 'refresh-host-info'
  | 'add-tags'
  | 'set-group'
  | 'delete'

export interface BatchResultItem {
  id: string
  ok: boolean
  error?: string | null
}

export interface BatchResponse {
  results: BatchResultItem[]
  summary: { ok: number; failed: number }
}

export interface GroupSummary {
  name: string
  count: number
}

/** GET /servers 过滤参数（契约第 10 节）。 */
export interface ServerFilters {
  group?: string
  tag?: string
  status?: ServerStatus
  mode?: string
}

export interface EnrollToken {
  id: string
  token?: string
  note?: string | null
  expires_at: number
  used_at?: number | null
}

export interface InstallScript {
  command: string
}

/* ------------------------------------------------------------------ */
/* 检测：检测（契约第 13/15 节）                                          */
/* ------------------------------------------------------------------ */

export type CheckKind = 'tcp' | 'http' | 'ping' | 'process' | 'script'

/** 状态口径（契约第 15 节）：连续失败 ≥ fail_threshold 才算 down，无结果为 unknown。 */
export type CheckState = 'up' | 'down' | 'unknown'

export interface CheckParams {
  /** http */
  expect_status?: string
  keyword?: string
  method?: string
  insecure?: boolean
  /** tcp */
  timeout_ms?: number
  /** process */
  min_count?: number
  user?: string
  /** script */
  exit_zero_ok?: boolean
  expect_stdout?: string
  /** 状态判定：连续失败次数阈值，默认 3 */
  fail_threshold?: number
  /** 探测通道：control=控制端直连（默认）；agent=由目标机 agent 代检（仅 tcp/http/ping） */
  probe_via?: 'control' | 'agent' | string
  /** 兼容后端可能多带的字段 */
  [key: string]: unknown
}

export interface CheckResult {
  id: number | null
  check_id: string
  server_id: string
  /** 后端在结果里可能带上服务器名（omitempty），用于时间线提示 */
  server_name?: string | null
  ts: number | null
  ok: boolean
  latency_ms: number | null
  status_code: number | null
  message: string | null
}

export interface CheckItem {
  id: string
  name: string
  kind: CheckKind | string
  target: string
  interval_s: number
  timeout_s: number
  params: CheckParams
  enabled: boolean
  created_at: number | null
  server_ids: string[]
  server_count: number
  state: CheckState
  /** 24 小时可用率，百分比 0-100；null 表示暂无数据 */
  availability_24h: number | null
  last_result: CheckResult | null
}

export interface CheckSummary {
  total: number
  up: number
  down: number
  unknown: number
  checks: CheckItem[]
}

/**
 * 检测项预设（`GET /checks/presets`，契约在 docs/ARCHITECTURE.md §15.2，IDE-32）。
 *
 * 预设只给默认值、全部可改；`target_from_server=true` 表示预设不含主机地址，
 * 由前端用「服务器地址 + port」拼出 target。
 */
export interface CheckPresetItem {
  kind: CheckKind | string
  target: string
  timeout_s: number
  params: CheckParams
  port?: number
  target_from_server: boolean
  requires_target: boolean
  optional: boolean
  alternatives?: string[]
  note: string
}

export interface CheckPreset {
  key: string
  name: string
  name_en: string
  note: string
  checks: CheckPresetItem[]
}

export interface CreateCheckPayload {
  name: string
  kind: CheckKind
  target: string
  interval_s: number
  timeout_s: number
  params?: CheckParams
  server_ids?: string[]
}

export interface UpdateCheckPayload {
  name?: string
  target?: string
  interval_s?: number
  timeout_s?: number
  params?: CheckParams
  enabled?: boolean
}

export interface RunCheckResultItem {
  server_id: string
  ok: boolean
  latency_ms: number | null
  message: string | null
}

export interface RunCheckResponse {
  results: RunCheckResultItem[]
  summary: { ok: number; failed: number }
}

export interface CheckResultsQuery {
  server_id?: string
  from?: number
  to?: number
  limit?: number
}

/* ------------------------------------------------------------------ */
/* 部署：批量部署（契约第 23/24/26/27 节）                                */
/* ------------------------------------------------------------------ */

export type ReleaseStatus = 'pending' | 'running' | 'success' | 'failed' | 'canceled'
export type TemplateKind = 'compose' | 'systemd' | 'binary'
export type ArtifactKind = 'url' | 'upload' | 'image'

export type AppProvider = 'builtin' | 'baota' | string
export type DeployMode = 'release' | 'inplace' | 'script'

export interface DiscoverSuggested {
  deploy_mode?: DeployMode | string
  target_dir?: string
  restart_cmd?: string
  healthcheck_port?: number
  root?: string
}

export interface DiscoverCandidate {
  kind: 'systemd' | 'docker' | 'site' | string
  name: string
  detail: string
  suggested: DiscoverSuggested
}

export interface DiscoverResult {
  server_id: string
  candidates: DiscoverCandidate[]
  raw: Record<string, string>
}
export type BaotaSiteType = 'static' | 'php' | string

/**
 * 健康检查探测位置（后端迁移 0021）：server=服务器地址 / loopback=本机回环 / custom=自定义主机。
 * 缺失或未知值一律按 server 处理（与后端 normalizeHealthProbeMode 同口径）。
 */
export type HealthcheckProbe = 'server' | 'loopback' | 'custom'

/**
 * 后端计算的「生效探测地址」（只读）。界面直接展示 `url`，不自己拼地址、不自己做端口回退。
 * 显示与发布时的真实探测共用后端同一份解析结果。
 */
export interface HealthcheckTarget {
  probe: HealthcheckProbe
  host: string
  /** 已解析端口（healthcheck_port 为空时已回退 site_port；都为空为 0） */
  port: number
  path: string
  /** 实际请求地址；缺路径或端口（server 模式还缺目标服务器）时为空串 */
  url: string
  /** true = 由目标机发出（loopback / custom）；false = 控制端直连（server） */
  on_target: boolean
}

export interface AppItem {
  id: string
  name: string
  slug: string
  root: string | null
  description: string | null
  created_at: number | null
  /** 部署方式：内置 SSH/Agent 或宝塔面板 */
  provider: AppProvider
  /** 宝塔站点名（provider=baota） */
  site_name: string | null
  /** 宝塔站点端口 */
  site_port: number | null
  /** 宝塔站点类型 static/php */
  site_type: BaotaSiteType | null
  /** 发布后健康检查路径 */
  healthcheck_path: string | null
  /** 部署模式：release=多版本目录原子切换；inplace=接管既有目录 */
  deploy_mode: DeployMode | string
  /** inplace 接管目录（绝对路径） */
  target_dir: string | null
  /** 部署后重启命令 */
  restart_cmd: string | null
  /** 首版初始化脚本（每台服务器首次成功部署执行一次） */
  init_script: string | null
  /** 失败/健康检查不通过时执行的回滚脚本（script 模式） */
  rollback_script: string | null
  /** 自定义脚本模式的完整更新脚本（内联方案） */
  deploy_script?: string | null
  /** 内联制品/Compose/Systemd 方案类型 */
  deploy_template_kind?: TemplateKind | string | null
  /** 内联制品/Compose/Systemd 方案内容 */
  deploy_template_content?: string | null
  /** 环境变量 JSON 字符串 */
  env_json: string | null
  /** inplace 同步时保留的相对路径（逗号分隔） */
  keep_paths: string | null
  /** 健康检查端口；留空（null）即清除，后端仍兼容旧契约的 0 */
  healthcheck_port: number | null
  /** 探测位置（迁移 0021）；旧后端不返回时按默认 server 处理 */
  healthcheck_probe: HealthcheckProbe
  /** 自定义探测主机（仅 probe=custom 生效；IPv6 已带方括号） */
  healthcheck_probe_host: string | null
  /** 只读：生效探测地址（后端解析，界面只展示） */
  healthcheck_target: HealthcheckTarget | null
  /** 环境变量键名：受限角色读不到值，后端只回键名 */
  env_keys: string[]
  /** 键名列表是否被截断（后端 env_keys_truncated） */
  env_keys_truncated: boolean
  /** 敏感字段已被后端收敛（当前角色无权限读值） */
  redacted: boolean
  /** 后端可能聚合出的统计；缺失时前端用 releases 列表本地折算 */
  release_count: number
  /**
   * 服务器数：后端按「绑定标签命中（OR）/ 未绑定=可见服务器总数」口径计算。
   * **null = 响应里没有这个字段**（旧后端）：界面必须显示「—」+ 重试，
   * 不能兜底成 0——「没有服务器」与「拿不到数字」是两回事。
   */
  server_count: number | null
  /**
   * 应用绑定的服务器标签（迁移 0020）：多标签为 OR，目标服务器持任一标签即匹配。
   * 空数组 = 未绑定，发布范围为全部服务器；字段缺失一律按空数组处理。
   */
  server_tags: string[]
  /** 最新一次发布的摘要；null = 确实没有发布（或旧后端没给，见 last_release_present） */
  last_release: Release | null
  /**
   * 响应里是否出现过 `last_release` 字段。
   *
   * 用来区分两种“空”：字段存在但为 null = 这个应用确实还没发布（显示「暂无发布」）；
   * 字段缺失 = 后端太旧（显示「—」+「最近发布不可用」）。合并成一种会把契约缺失
   * 静默掩盖成“没发布”，这正是本次要修的缺陷。
   */
  last_release_present: boolean
}

export interface DeployTemplate {
  id: string
  name: string
  kind: TemplateKind | string
  content: string
  created_at: number | null
  updated_at: number | null
}

export interface Artifact {
  id: string
  kind: ArtifactKind | string
  location: string
  sha256: string | null
  size_bytes: number
  created_at: number | null
}

export interface ReleaseRun {
  id: string
  release_id: string
  server_id: string
  server_name: string | null
  status: ReleaseStatus
  exit_code: number | null
  message: string | null
  failed_step: string | null
  prev_release_id: string | null
  started_at: number | null
  finished_at: number | null
}

/**
 * 一次发布的目标服务器执行结果聚合（后端 `runs_summary`）。
 *
 * 五段之和恒等于 `total`：pending/running 归入 `active`，success / failed / canceled
 * 各自独立成段。取消态必须单列——它既不是“还在跑”，也不是用户眼里的失败。
 */
export interface ReleaseRunsSummary {
  success: number
  failed: number
  active: number
  canceled: number
  total: number
}

/**
 * 目标服务器摘要里的一条（列表只回前 3 台）。
 *
 * `server_name` 为空串有两种含义：服务器已删除，或该服务器在调用者授权范围外
 * （后端只收窄名称、不收窄计数）。两种情况都只能显示 ID + 降级说明。
 */
export interface ReleaseTargetPreview {
  server_id: string
  server_name: string
  status: ReleaseStatus
}

/** 目标服务器摘要：总数 + 前几台（全量在发布详情的 runs 里）。 */
export interface ReleaseTargets {
  target_count: number
  servers: ReleaseTargetPreview[]
}

export interface Release {
  id: string
  app_id: string
  /** 列表/详情自带的应用名（旧后端可能不返回） */
  app_name?: string | null
  app_slug?: string | null
  template_id: string
  template_name: string | null
  version: string
  artifact_id: string | null
  status: ReleaseStatus
  created_by: string | null
  created_at: number | null
  started_at: number | null
  finished_at: number | null
  concurrency: number
  /** 发布策略：all=全量；canary=灰度 */
  strategy: 'all' | 'canary' | string
  canary_count: number | null
  /** 灰度观察期（秒） */
  hold_seconds: number | null
  runs: ReleaseRun[]
  /**
   * 列表接口附加的四态进度聚合；**null = 旧后端没给这个字段**。
   *
   * 有它就以它为准（同一份事实一处算、多处读）；没有时界面降级为「—」+ 说明，
   * 或用 `runs` 逐条统计并标注来源，绝不静默显示 0/0/0。
   */
  runs_summary: ReleaseRunsSummary | null
  /** 列表接口附加的目标服务器摘要；null = 旧后端没给这个字段。 */
  targets: ReleaseTargets | null
}

export interface ReleaseLogEntry {
  seq: number
  ts: number | null
  stream: string
  chunk: string
}

/** 模板渲染预览的可用占位符（契约第 26 节）。 */
export const TEMPLATE_PLACEHOLDERS: { name: string; description: string }[] = [
  { name: 'APP_SLUG', description: t('s.0580') },
  { name: 'VERSION', description: t('s.0581') },
  { name: 'RELEASE_ID', description: t('s.0582') },
  { name: 'ROOT', description: t('s.0246') },
  { name: 'RELEASE_DIR', description: '<ROOT>/releases/<RELEASE_ID>' },
  { name: 'ARTIFACT_URL', description: t('s.0470') },
  { name: 'ARTIFACT_SHA256', description: t('s.0583') },
  { name: 'PREV_RELEASE_ID', description: t('s.0584') },
]

export interface CreateAppPayload {
  name: string
  slug: string
  root?: string
  description?: string
  provider?: AppProvider
  site_name?: string
  site_port?: number
  site_type?: BaotaSiteType | null
  healthcheck_path?: string | null
  deploy_mode?: DeployMode
  target_dir?: string | null
  restart_cmd?: string | null
  init_script?: string | null
  rollback_script?: string | null
  deploy_script?: string | null
  deploy_template_kind?: TemplateKind | null
  deploy_template_content?: string | null
  env_json?: string | null
  keep_paths?: string | null
  healthcheck_port?: number | null
  /**
   * 探测位置。PATCH 三态：缺键 = 不改；显式 null / 空串 = 清空（回到 server）；有值 = 设值。
   * 表单是三选一，所以总是显式带上当前选择。
   */
  healthcheck_probe?: HealthcheckProbe | null
  /**
   * 自定义主机。只在 probe=custom 时携带：非 custom 时缺键（后端保留原值，切回 custom 可复用），
   * 与后端「切走不删、只忽略」的语义一致。
   */
  healthcheck_probe_host?: string | null
  /**
   * 服务器标签。PATCH 三态：缺键 = 不改；[] = 清空；非空 = 整体覆盖。
   * 表单总是带上完整数组（所见即所存），避免「先保存后静默丢标签」。
   */
  server_tags?: string[]
}

export interface CreateTemplatePayload {
  name: string
  kind: TemplateKind
  content: string
}

export interface CreateReleasePayload {
  app_id: string
  template_id: string
  version: string
  artifact_id: string
  server_ids: string[]
  concurrency?: number
  strategy?: 'all' | 'canary'
  canary_count?: number
  hold_seconds?: number
}

export interface RollbackTarget {
  release_id: string
  version: string
  created_at: number | null
  finished_at: number | null
  server_ids: string[]
}

export interface DiagnoseCheck {
  id: string
  title: string
  status: 'pass' | 'warn' | 'fail' | string
  detail: string
}

export interface DiagnoseRecommendation {
  deploy_mode: string
  target_dir: string
  restart_cmd?: string
  keep_paths?: string
  healthcheck_port?: number
  script?: string
}

export interface DiagnoseResult {
  server_id: string
  name: string
  kind: string
  target_dir: string
  checks: DiagnoseCheck[]
  recommendation: DiagnoseRecommendation
}

export interface CreateReleaseResponse {
  release: Release
  runs: ReleaseRun[]
}

export interface PreviewStep {
  name: string
  command: string
  timeout_s: number | null
  secret: boolean
  ignore_failure: boolean
}

export interface PreviewServerPlan {
  server_id: string
  server_name: string
  plan_root: string | null
  steps: PreviewStep[]
  rollback_steps: PreviewStep[]
  notes: string[]
}

export interface ReleasePreview {
  app_id: string
  app_slug: string
  version: string
  provider: string
  deploy_mode: string
  servers: PreviewServerPlan[]
}

export interface DeployPresetTemplate {
  name: string
  kind: string
  content: string
}

export interface DeployPresetDefaults {
  deploy_mode?: string
  keep_paths?: string
  healthcheck_path?: string
  provider?: string
  site_type?: string
  site_port?: number
}

export interface DeployPreset {
  key: string
  name: string
  description: string
  template: DeployPresetTemplate
  hints: string[]
  defaults: DeployPresetDefaults
}

export interface ReleaseFilters {
  app_id?: string
  status?: ReleaseStatus | ''
  /**
   * 只看这一台服务器参与过的发布（服务器详情「发布」tab 的数据源）。
   *
   * 与「授权范围」是两回事：后端用精确 `EXISTS` 过滤，范围外的服务器直接回与
   * 「确实没有发布」逐字节一致的空列表（不 403/404、不带 empty_reason），
   * 前端按自己的空态文案渲染即可。
   */
  server_id?: string
  limit?: number
  /** 不透明游标（后端编解码）；只在翻页时传，首屏不传。 */
  cursor?: string
}

/**
 * 发布列表空集原因（后端只在「受限范围 + 空列表」时于响应顶层下发）。
 *
 * - `scope_empty`：当前账号的授权范围内一台服务器都没有；
 * - `scope_no_match`：授权范围内有服务器，但没有发布以它们为目标。
 *
 * 目的是把这两种情况与「全局账号确实还没发过版本」区分开，让页面给出带解释的空态，
 * 而不是一片空白（否则用户会去反复检查权限配置）。
 */
export type ReleaseEmptyReason = 'scope_empty' | 'scope_no_match'

export interface ReleaseListing {
  releases: Release[]
  /** null = 无特殊语义（全局范围无记录，或调用方自带筛选条件）。 */
  emptyReason: ReleaseEmptyReason | null
  /** 分页元信息；null = 没走分页（未传 limit/cursor 的旧响应）。 */
  page: PageInfo | null
}


/* ------------------------------------------------------------------ */
/* 备份与恢复（契约第 30/31/33 节）                                    */
/* ------------------------------------------------------------------ */

export interface BackupInfo {
  name: string
  size_bytes: number
  created_at: number | null
  includes_artifacts: boolean
  schema_version: number | null
  /** 归档文件本身的 sha256；列表里通常只给前缀或完整值 */
  sha256: string | null
}

export interface BackupManifestFile {
  name: string
  size_bytes: number
  sha256: string | null
}

export interface BackupManifest {
  format_version: number | null
  app_version: string | null
  schema_version: number | null
  created_at: number | null
  includes_artifacts: boolean
  files: BackupManifestFile[]
}

export interface BackupVerifyResult {
  ok: boolean
  manifest: BackupManifest | null
  error: string | null
}

export interface BackupSettings {
  enabled: boolean
  /** Go duration 字符串，如 6h / 12h / 24h / 30m */
  interval: string
  /** 保留份数 */
  retention: number
  include_artifacts: boolean
}

export interface RestoreStagedResult {
  restart_required: boolean
  /** 暂存归档文件名（后端字段可能是 archive_name 或 source） */
  archive_name: string | null
  uploaded_at: number | null
  size_bytes: number | null
  schema_version: number | null
  sha256: string | null
  /** 暂存目录（后端可能不返回） */
  staged_path: string | null
}

export interface BackupDownload {
  blob: Blob
  filename: string
}

/**
 * GET /system/backup/restore-status（任务 T-12：备份页「已暂存」卡片轮询用）。
 * pending=true 表示归档已暂存、等控制端重启后自动应用；
 * 归档 sha256 后端只回前 8 位（archive_sha256_prefix），正好用于「恢复已完成（归档 xxxxxxxx）」。
 */
export interface SystemRestoreStatus {
  pending: boolean
  /** 暂存来源（upload=页面上传归档，auto=自动备份目录里的暂存文件），可能缺省 */
  source?: string
  schema_version?: number
  /** 归档 sha256 前 8 位 */
  archive_sha256_prefix?: string
  /** 暂存时间（unix 秒） */
  staged_at?: number
  /** 暂存归档校验通过时间（unix 秒） */
  verified_at?: number
  /** 后端补充说明（可能缺省，前端不必直接展示） */
  hint?: string
}

/** 归一化 restore-status：pending 缺省按 false（后端无暂存时只返回 {pending:false}）。 */
export function normalizeSystemRestoreStatus(input: unknown): SystemRestoreStatus {
  const raw = toRecord(input) ?? {}
  return {
    pending: toBool(raw.pending),
    source: toText(raw.source) ?? undefined,
    schema_version: toNumber(raw.schema_version) ?? undefined,
    archive_sha256_prefix: toText(raw.archive_sha256_prefix) ?? undefined,
    staged_at: toNumber(raw.staged_at) ?? undefined,
    verified_at: toNumber(raw.verified_at) ?? undefined,
    hint: toText(raw.hint) ?? undefined,
  }
}

/**
 * POST /servers/{id}/agent-upgrade（单台）与 POST /agents/upgrade（批量）的请求体，
 * 对应后端 upgradeRequest{version,url,sha256,server_ids}。
 * 这些字段就是 T-14 弹窗里要填的三项，可从 UpdateInfo.agent_assets 按 server.os/arch 预填。
 */
export interface AgentUpgradePayload {
  /** 目标 agent 版本号，如 0.1.4 */
  version: string
  /** agent 产物的下载地址（必须是 agent 归档，填成控制端归档会被后端拒绝） */
  url: string
  /** 产物 sha256（后端强制校验） */
  sha256: string
  /** 仅批量接口使用；单台接口忽略该字段 */
  server_ids?: string[]
}

/** agent 升级下发结果：HTTP 202 只代表指令已排队，不代表 agent 已升级成功。 */
export interface AgentUpgradeResult {
  server_id: string
  ok: boolean
  /** ok=false 时的原因（agent 离线、范围校验拒绝等） */
  error: string | null
}

/** 归一化 agent 升级结果（后端 upgradeResult{server_id,ok,error}）。 */
export function normalizeAgentUpgradeResult(input: unknown): AgentUpgradeResult {
  const raw = toRecord(input) ?? {}
  return {
    server_id: toText(raw.server_id) ?? '',
    ok: toBool(raw.ok),
    error: toText(raw.error),
  }
}


/* ------------------------------------------------------------------ */
/* 运维与协作：审计 / 用户 / API Token / 定时任务 / 导入 / 终端 / 文件 / 日志 */
/* ------------------------------------------------------------------ */

export interface PageInfo {
  next_cursor: string | null
  has_more: boolean
}

export interface Paged<T> {
  items: T[]
  page: PageInfo | null
}

export interface AuditLogEntry {
  id: number
  ts: number | null
  actor: string
  actor_role: string | null
  action: string
  resource_type: string | null
  resource_id: string | null
  method: string | null
  path: string | null
  status_code: number | null
  ip: string | null
  user_agent: string | null
  detail: string | null
}

export interface AuditFilters {
  actor?: string
  action?: string
  resource_type?: string
  from?: number
  to?: number
  limit?: number
  cursor?: string
}

export type UserRole = 'admin' | 'operator' | 'viewer'

export interface Permission {
  key: string
  name: string
  description: string
  /** true = 仅内置管理员可拥有，自定义角色不可授予 */
  admin_only: boolean
}

export interface Role {
  key: string
  name: string
  description: string
  builtin: boolean
  permissions: string[]
  scope: RoleScope
  user_count: number
  created_at: number | null
  updated_at: number | null
}

export interface RolePayload {
  name: string
  description: string
  permissions: string[]
  scope: RoleScope
}

export interface ServerGroup {
  id: string
  name: string
  description: string
  member_count: number
  created_at: number | null
  updated_at: number | null
}

export interface ManagedUser {
  id: string
  username: string
  role: string
  role_name: string | null
  display_name: string
  phone: string
  notes: string
  disabled: boolean
  locked: boolean
  locked_until: number | null
  failed_attempts: number
  created_at: number | null
  updated_at: number | null
}

export interface ApiToken {
  id: string
  name: string
  role: UserRole | string
  created_by: string | null
  created_at: number | null
  last_used_at: number | null
  expires_at: number | null
  revoked_at: number | null
}

export interface CreatedApiToken extends ApiToken {
  /** 明文只在创建响应出现一次 */
  token: string | null
}

export interface ScheduledTask {
  id: string
  name: string
  cron: string
  command: string
  timeout_s: number
  enabled: boolean
  concurrency: number
  created_at: number | null
  last_run_at: number | null
  next_run_at: number | null
  server_ids: string[]
}

export interface ScheduledTaskPayload {
  name: string
  cron: string
  command: string
  timeout_s: number
  enabled: boolean
  concurrency: number
  server_ids: string[]
}

export type ScheduledRunStatus = 'success' | 'failed' | 'running' | 'pending' | 'canceled' | string

export interface ScheduledTaskRun {
  id: number
  task_id: string
  server_id: string
  ts: number | null
  status: ScheduledRunStatus
  exit_code: number | null
  duration_ms: number | null
  stdout: string | null
  stderr: string | null
  message: string | null
}

export interface ImportServersPayload {
  text: string
  default_port: number
  credential_id: string
  group?: string
  tags?: string[]
  mode: 'agent' | 'ssh'
}

export interface ImportServersResult {
  total: number
  created: { host: string; server_id: string }[]
  failed: { host: string; error: string }[]
}

export interface TerminalTicket {
  ticket: string
  expires_in: number
}

export interface RemoteFileEntry {
  name: string
  is_dir: boolean
  size: number
  mod_time: number | null
  mode: string | null
}

export interface RemoteFileDownload {
  blob: Blob
  filename: string
}

export interface RemoteProcess {
  pid: number
  user: string | null
  cpu_pct: number | null
  mem_pct: number | null
  rss_kb: number | null
  command: string
}

export interface RemotePort {
  proto: string
  local: string
  pid: number | null
  process: string | null
}

export interface ServerLogsResult {
  lines: string[]
  truncated: boolean
  /** 实际读取的日志源：绝对路径，或 `journal`（systemd journal）。 */
  path: string
}

/* ------------------------------------------------------------------ */
/* 告警：告警（契约第 18/20 节）                                          */
/* ------------------------------------------------------------------ */

export type AlertSeverity = 'critical' | 'warning' | 'info'
export type AlertSource = 'check' | 'server' | 'metric'
export type AlertStatus = 'firing' | 'resolved' | 'acked'
export type AlertComparator = '>' | '>=' | '<' | '<='

export type ChannelKind =
  | 'webhook'
  | 'email'
  | 'dingtalk'
  | 'wecom'
  | 'feishu'
  | 'telegram'
  | 'slack'

/** 规则（契约 19.1 Rule）。 */
export interface AlertRule {
  id: string
  name: string
  enabled: boolean
  source: AlertSource
  check_ids: string[]
  server_ids: string[]
  groups: string[]
  tags: string[]
  metric: string | null
  comparator: AlertComparator | string | null
  threshold: number | null
  for_duration_s: number
  severity: AlertSeverity
  dedup_window_s: number
  channel_ids: string[]
  silence_until: number | null
  created_at: number | null
}

export interface AlertRulePayload {
  name: string
  enabled: boolean
  source: AlertSource
  check_ids?: string[]
  server_ids?: string[]
  groups?: string[]
  tags?: string[]
  metric?: string
  comparator?: string
  threshold?: number
  for_duration_s: number
  severity: AlertSeverity
  dedup_window_s: number
  channel_ids: string[]
}

/** 渠道（契约 19.2 Channel）。config 由后端脱敏返回，密钥字段不会是明文。 */
export interface AlertChannel {
  id: string
  name: string
  kind: ChannelKind | string
  enabled: boolean
  config: Record<string, unknown>
  last_error: string | null
  last_ok_at: number | null
  created_at: number | null
}

export interface AlertChannelPayload {
  name: string
  kind: ChannelKind
  enabled: boolean
  config: Record<string, unknown>
}

export interface ChannelTestResult {
  ok: boolean
  error: string | null
}

/** 告警事件轨迹（契约 21：alert_events）。 */
export interface AlertEvent {
  id: number | null
  kind: string
  ts: number | null
  detail: string | null
}

export interface AlertItem {
  id: string
  rule_id: string
  dedup_key: string
  server_id: string | null
  check_id: string | null
  status: AlertStatus
  severity: AlertSeverity
  title: string
  message: string | null
  value: number | null
  started_at: number | null
  updated_at: number | null
  resolved_at: number | null
  acked_at: number | null
  acked_by: string | null
  notify_count: number
  last_notify_at: number | null
  silence_until: number | null
  /** 列表/详情可能带出规则名与服务器名，缺失时前端用本地列表补 */
  rule_name: string | null
  server_name: string | null
  check_name: string | null
  events: AlertEvent[]
}

export interface AlertSummary {
  firing: number
  acked: number
  resolved_24h: number
  by_severity: { critical: number; warning: number; info: number }
}

export interface AlertFilters {
  status?: AlertStatus | ''
  severity?: AlertSeverity | ''
  rule_id?: string
  server_id?: string
  from?: number
  to?: number
  limit?: number
}

/* ------------------------------------------------------------------ */
/* 响应归一化：后端并行开发中，字段可能多给/少给，UI 要稳                */
/* ------------------------------------------------------------------ */

type RawRecord = Record<string, unknown>

function toRecord(value: unknown): RawRecord | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? (value as RawRecord)
    : null
}

function toNumber(value: unknown): number | null {
  if (typeof value === 'number' && Number.isFinite(value)) return value
  if (typeof value === 'string' && value.trim() !== '') {
    const parsed = Number(value)
    if (Number.isFinite(parsed)) return parsed
  }
  return null
}

function toText(value: unknown): string | null {
  return typeof value === 'string' && value.trim() !== '' ? value : null
}

// 指标 key 以协议点分命名为准（契约 3.1），同时兼容 基础 期间出现过的下划线别名。
export const METRIC_KEYS = {
  cpu: ['cpu.pct', 'cpu_pct', 'cpu', 'cpu_percent'],
  mem: ['mem.used_pct', 'mem_used_pct', 'mem.pct', 'mem_pct', 'mem', 'mem_percent', 'memory_used_pct'],
  memBytes: ['mem.used_bytes', 'mem_used_bytes'],
  disk: ['disk.used.pct', 'disk.used_pct', 'disk_used_pct', 'disk.pct', 'disk_pct', 'disk', 'disk_percent'],
  load: ['load.1', 'load1', 'load'],
  uptime: ['uptime_s', 'uptime'],
  netRx: ['net.rx_bytes', 'net_rx_bytes'],
  netTx: ['net.tx_bytes', 'net_tx_bytes'],
  proc: ['proc.count', 'proc_count'],
} as const

/** 兼容 {cpu_pct:..} / {"cpu.pct":..} / [{metric,value,ts}] 三种形态。 */
function normalizeMetrics(input: unknown): MetricsSummary | null {
  const raw = toRecord(input)
  if (!raw) return null

  // 形如 {samples:[{metric:"cpu.pct", value:12.3, ts:...}]}
  if (Array.isArray(raw.samples)) {
    const byMetric: RawRecord = {}
    for (const sample of raw.samples) {
      const item = toRecord(sample)
      if (!item) continue
      const metric = toText(item.metric)
      const value = toNumber(item.value)
      if (metric && value !== null) byMetric[metric] = value
    }
    return normalizeMetrics(byMetric)
  }

  const pick = (keys: readonly string[]): number | null => {
    for (const key of keys) {
      const value = toNumber(raw[key])
      if (value !== null) return value
    }
    return null
  }

  const metrics: MetricsSummary = {
    cpu_pct: pick(METRIC_KEYS.cpu),
    mem_used_pct: pick(METRIC_KEYS.mem),
    mem_used_bytes: pick(METRIC_KEYS.memBytes),
    disk_used_pct: pick(METRIC_KEYS.disk),
    load1: pick(METRIC_KEYS.load),
    uptime_s: pick(METRIC_KEYS.uptime),
  }
  const hasAny = Object.values(metrics).some((value) => value !== null)
  return hasAny ? metrics : null
}

function normalizeTags(value: unknown): string[] {
  if (Array.isArray(value)) {
    return value.filter((tag): tag is string => typeof tag === 'string' && tag.trim() !== '')
  }
  if (typeof value === 'string' && value.trim() !== '') {
    try {
      return normalizeTags(JSON.parse(value))
    } catch {
      return value
        .split(',')
        .map((tag) => tag.trim())
        .filter(Boolean)
    }
  }
  return []
}

function normalizeStatus(value: unknown, lastSeenAt: number | null): ServerStatus {
  if (value === 'online' || value === 'offline' || value === 'unknown') return value
  if (lastSeenAt === null) return 'unknown'
  return Date.now() - lastSeenAt <= 45_000 ? 'online' : 'offline'
}

function normalizeHostInfo(input: unknown): HostInfo | null {
  const raw = toRecord(input)
  if (!raw) return null
  const ipAddrs = Array.isArray(raw.ip_addrs)
    ? raw.ip_addrs.filter((ip): ip is string => typeof ip === 'string' && ip.trim() !== '')
    : []
  return {
    hostname: toText(raw.hostname),
    os: toText(raw.os),
    os_name: toText(raw.os_name),
    os_version: toText(raw.os_version),
    kernel: toText(raw.kernel),
    arch: toText(raw.arch),
    cpu_model: toText(raw.cpu_model),
    cpu_cores: toNumber(raw.cpu_cores),
    mem_total_bytes: toNumber(raw.mem_total_bytes),
    disk_total_bytes: toNumber(raw.disk_total_bytes),
    disk_used_bytes: toNumber(raw.disk_used_bytes),
    uptime_s: toNumber(raw.uptime_s),
    timezone: toText(raw.timezone),
    docker: raw.docker === true,
    docker_version: toText(raw.docker_version),
    ip_addrs: ipAddrs,
    collected_at: toNumber(raw.collected_at),
  }
}

function normalizeMetricSeries(input: unknown): MetricSeries {
  const raw = toRecord(input) ?? {}
  const points = Array.isArray(raw.points)
    ? raw.points
        .map((point) => {
          const record = toRecord(point)
          if (!record) return null
          const ts = toNumber(record.ts)
          const value = toNumber(record.value)
          if (ts === null || value === null) return null
          return { ts, value }
        })
        .filter((point): point is MetricPoint => point !== null)
    : []
  return { metric: toText(raw.metric) ?? '', points }
}

/* ---------------------- 检测 检测：归一化 ---------------------- */

function toBool(value: unknown, fallback = false): boolean {
  if (typeof value === 'boolean') return value
  if (typeof value === 'number') return value !== 0
  if (typeof value === 'string') {
    const lowered = value.trim().toLowerCase()
    if (['true', '1', 'yes', 'on'].includes(lowered)) return true
    if (['false', '0', 'no', 'off'].includes(lowered)) return false
  }
  return fallback
}

function extractList(input: unknown, keys: string[]): unknown[] {
  if (Array.isArray(input)) return input
  const raw = toRecord(input)
  if (!raw) return []
  for (const key of keys) {
    const value = raw[key]
    if (Array.isArray(value)) return value
  }
  return []
}

/**
 * GET /releases 的唯一实现：`releases()` 只要数组，`releaseListing()` 还要空集原因。
 *
 * 用 rawPayload 是为了拿到与 `data` 同级的 `empty_reason`——`request()` 默认只
 * 解包 `data`，会把归因字段丢掉。形状兼容：不传 limit 时后端仍是 `{data:[...]}`，
 * 传 limit 时是 `{data:[...],page:{...}}`，两种情况都能读。
 */
function fetchReleaseListing(filters: ReleaseFilters): Promise<ReleaseListing> {
  const params = new URLSearchParams()
  if (filters.app_id) params.set('app_id', filters.app_id)
  if (filters.status) params.set('status', filters.status)
  // 单机过滤（服务器详情「发布」tab）：空值不传，全局列表形状与条数零回归。
  if (filters.server_id) params.set('server_id', filters.server_id)
  if (filters.limit) params.set('limit', String(filters.limit))
  // cursor 只在翻页时传：首屏不传，旧后端仍是 {data:[...]}，不需要兼容分支。
  if (filters.cursor) params.set('cursor', filters.cursor)
  const suffix = params.toString() ? `?${params.toString()}` : ''
  return request<unknown>(`/releases${suffix}`, { rawPayload: true }).then((raw) => {
    const record = toRecord(raw)
    const reason = record?.empty_reason
    const data = record?.data
    const items = Array.isArray(raw)
      ? raw
      : Array.isArray(data)
        ? data
        : extractList(raw, ['releases', 'items'])
    return {
      releases: items.map(normalizeRelease),
      emptyReason:
        reason === 'scope_empty' || reason === 'scope_no_match'
          ? (reason as ReleaseEmptyReason)
          : null,
      page: toPageInfo(record?.page) ?? toPageInfo(toRecord(data)?.page),
    }
  })
}

function normalizeParams(value: unknown): CheckParams {
  if (typeof value === 'string' && value.trim() !== '') {
    try {
      return normalizeParams(JSON.parse(value))
    } catch {
      return {}
    }
  }
  const raw = toRecord(value)
  return raw ? (raw as CheckParams) : {}
}

function normalizeCheckResult(input: unknown): CheckResult | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    id: toNumber(raw.id),
    check_id: toText(raw.check_id) ?? '',
    server_id: toText(raw.server_id) ?? '',
    server_name: toText(raw.server_name),
    ts: toNumber(raw.ts),
    ok: toBool(raw.ok),
    latency_ms: toNumber(raw.latency_ms ?? raw.latency),
    status_code: toNumber(raw.status_code ?? raw.code),
    message: toText(raw.message),
  }
}

function normalizeCheckState(value: unknown, lastResult: CheckResult | null, params: CheckParams): CheckState {
  if (value === 'up' || value === 'down' || value === 'unknown') return value
  if (lastResult === null) return 'unknown'
  if (lastResult.ok) return 'up'
  const threshold = toNumber(params.fail_threshold) ?? 3
  // 后端未给状态时：只有明确给出连续失败次数且达到阈值才判 down，否则保持 up（避免误报）
  const raw = toRecord(value)
  if (raw) {
    const consecutive = toNumber(raw.consecutive_fail ?? raw.consecutive_failures)
    if (consecutive !== null) return consecutive >= threshold ? 'down' : 'up'
  }
  return threshold <= 1 ? 'down' : 'up'
}

export function normalizeCheck(input: unknown): CheckItem {
  const raw = toRecord(input) ?? {}
  const params = normalizeParams(raw.params ?? raw.params_json)
  const lastResult =
    normalizeCheckResult(raw.last_result ?? raw.latest_result ?? raw.last) ?? null

  const serverIdsRaw = Array.isArray(raw.server_ids)
    ? raw.server_ids
    : Array.isArray(raw.serverIds)
      ? raw.serverIds
      : Array.isArray(raw.targets)
        ? raw.targets
        : []
  const server_ids = serverIdsRaw
    .map((item) => (typeof item === 'string' ? item : (toText(toRecord(item)?.server_id) ?? '')))
    .filter((id) => id !== '')

  // 契约（第 15 节）与后端实现中 availability_24h 均为百分比 0-100。
  const rawAvailability =
    toNumber(raw.availability_24h ?? raw.uptime_24h ?? raw.availability ?? raw.uptime_pct) ?? null
  const availability_24h =
    rawAvailability === null ? null : Math.max(0, Math.min(100, rawAvailability))

  const serverCount =
    toNumber(raw.server_count ?? raw.target_count ?? raw.serverCount) ?? server_ids.length

  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0585'),
    kind: toText(raw.kind) ?? 'tcp',
    target: toText(raw.target) ?? '',
    interval_s: toNumber(raw.interval_s) ?? 30,
    timeout_s: toNumber(raw.timeout_s) ?? 10,
    params,
    enabled: toBool(raw.enabled, true),
    created_at: toNumber(raw.created_at),
    server_ids,
    server_count: serverCount,
    state: normalizeCheckState(raw.state ?? raw.status, lastResult, params),
    availability_24h:
      availability_24h === null ? null : Math.max(0, Math.min(100, availability_24h)),
    last_result: lastResult,
  }
}

export function normalizeCheckSummary(input: unknown): CheckSummary {
  const raw = toRecord(input) ?? {}
  const checks = extractList(input, ['checks', 'items']).map(normalizeCheck)
  const derived = {
    up: checks.filter((check) => check.state === 'up').length,
    down: checks.filter((check) => check.state === 'down').length,
    unknown: checks.filter((check) => check.state === 'unknown').length,
  }
  return {
    total: toNumber(raw.total) ?? checks.length,
    up: toNumber(raw.up) ?? derived.up,
    down: toNumber(raw.down) ?? derived.down,
    unknown: toNumber(raw.unknown) ?? derived.unknown,
    checks,
  }
}

export function normalizeCheckPresetItem(input: unknown): CheckPresetItem {
  const raw = toRecord(input) ?? {}
  const alternatives = Array.isArray(raw.alternatives)
    ? raw.alternatives.map((item) => toText(item) ?? '').filter((item) => item !== '')
    : undefined
  return {
    kind: toText(raw.kind) ?? 'process',
    target: toText(raw.target) ?? '',
    timeout_s: toNumber(raw.timeout_s) ?? 5,
    params: normalizeParams(raw.params ?? raw.params_json),
    port: toNumber(raw.port) ?? undefined,
    target_from_server: toBool(raw.target_from_server),
    requires_target: toBool(raw.requires_target),
    optional: toBool(raw.optional),
    alternatives,
    note: toText(raw.note) ?? '',
  }
}

/** 预设清单归一：缺字段按安全默认值补，清单顺序沿用后端（即 UI 展示顺序）。 */
export function normalizeCheckPresets(input: unknown): CheckPreset[] {
  return extractList(input, ['presets', 'items']).map((item) => {
    const raw = toRecord(item) ?? {}
    const checks = Array.isArray(raw.checks)
      ? raw.checks.map(normalizeCheckPresetItem)
      : []
    return {
      key: toText(raw.key) ?? '',
      name: toText(raw.name) ?? '',
      name_en: toText(raw.name_en) ?? '',
      note: toText(raw.note) ?? '',
      checks,
    }
  })
}

export function normalizeRunCheckResponse(input: unknown): RunCheckResponse {
  const items = extractList(input, ['results', 'items']).map((item) => {
    const raw = toRecord(item) ?? {}
    return {
      server_id: toText(raw.server_id) ?? '',
      ok: toBool(raw.ok),
      latency_ms: toNumber(raw.latency_ms ?? raw.latency),
      message: toText(raw.message ?? raw.error),
    }
  })
  const raw = toRecord(input)
  const summaryRaw = toRecord(raw?.summary)
  const ok = summaryRaw ? (toNumber(summaryRaw.ok) ?? 0) : items.filter((item) => item.ok).length
  const failed = summaryRaw
    ? (toNumber(summaryRaw.failed) ?? 0)
    : items.filter((item) => !item.ok).length
  return { results: items, summary: { ok, failed } }
}

export function normalizeCheckResults(input: unknown): CheckResult[] {
  return extractList(input, ['results', 'items', 'timeline'])
    .map(normalizeCheckResult)
    .filter((item): item is CheckResult => item !== null)
}

/**
 * 归一化一条备份执行历史。
 *
 * `duration_ms` 缺失但起止时间齐全时本地补算：这一步只影响展示文案，
 * 不改变「执行中/已完成」的判定（判定只看 `result` 与 `finished_at`）。
 */
function normalizeDatabaseBackupRun(input: unknown): DatabaseBackupRun {
  const entry = toRecord(input) ?? {}
  const startedAt = toNumber(entry.started_at) ?? 0
  const finishedAt = toNumber(entry.finished_at)
  const duration = toNumber(entry.duration_ms)
  const files = Array.isArray(entry.files)
    ? entry.files.map((item) => {
        const file = toRecord(item) ?? {}
        return {
          name: toText(file.name) ?? '',
          size_bytes: toNumber(file.size_bytes) ?? 0,
          available: toBool(file.available),
        }
      })
    : []
  return {
    id: toText(entry.id) ?? '',
    config_id: toText(entry.config_id) ?? '',
    server_id: toText(entry.server_id) ?? '',
    trigger: toText(entry.trigger) ?? '',
    started_at: startedAt,
    finished_at: finishedAt,
    duration_ms:
      duration ?? (finishedAt !== null && startedAt > 0 && finishedAt >= startedAt ? finishedAt - startedAt : null),
    result: toText(entry.result) ?? '',
    file_name: toText(entry.file_name),
    size_bytes: toNumber(entry.size_bytes) ?? 0,
    files,
    error: toText(entry.error),
    created_at: toNumber(entry.created_at) ?? startedAt,
  }
}

/* ---------------------- 告警 告警：归一化 ---------------------- */

function toStringArray(value: unknown): string[] {
  if (Array.isArray(value)) {
    return value
      .map((item) => {
        if (typeof item === 'string') return item
        const record = toRecord(item)
        if (!record) return ''
        return toText(record.id) ?? toText(record.name) ?? ''
      })
      .filter((item) => item !== '')
  }
  if (typeof value === 'string' && value.trim() !== '') {
    try {
      return toStringArray(JSON.parse(value))
    } catch {
      return value
        .split(',')
        .map((item) => item.trim())
        .filter(Boolean)
    }
  }
  return []
}

/**
 * 后端对渠道密钥类字段做脱敏（如 `***abcd`、`xxxx`）；命中即视为「已配置」，
 * 编辑时留空表示不修改，绝不把脱敏串当真实值回传。
 */
export function isMaskedValue(value: unknown): boolean {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  if (trimmed === '') return false
  return /(\*{2,}|x{3,}|X{3,}|•{2,}|ｘ{3,})/.test(trimmed) || trimmed === '[redacted]'
}

export function normalizeAlertRule(input: unknown): AlertRule {
  const raw = toRecord(input) ?? {}
  const severity = toText(raw.severity)
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0586'),
    enabled: toBool(raw.enabled, true),
    source: (toText(raw.source) as AlertSource) ?? 'check',
    check_ids: toStringArray(raw.check_ids),
    server_ids: toStringArray(raw.server_ids),
    groups: toStringArray(raw.groups),
    tags: toStringArray(raw.tags),
    metric: toText(raw.metric),
    comparator: toText(raw.comparator),
    threshold: toNumber(raw.threshold),
    for_duration_s: toNumber(raw.for_duration_s) ?? 0,
    severity:
      severity === 'critical' || severity === 'warning' || severity === 'info'
        ? severity
        : 'warning',
    dedup_window_s: toNumber(raw.dedup_window_s) ?? 300,
    channel_ids: toStringArray(raw.channel_ids),
    silence_until: toNumber(raw.silence_until),
    created_at: toNumber(raw.created_at),
  }
}

export function normalizeAlertChannel(input: unknown): AlertChannel {
  const raw = toRecord(input) ?? {}
  let config: Record<string, unknown> = {}
  if (typeof raw.config === 'string' && raw.config.trim() !== '') {
    try {
      const parsed = JSON.parse(raw.config)
      const record = toRecord(parsed)
      if (record) config = record
    } catch {
      config = {}
    }
  } else {
    config = toRecord(raw.config) ?? {}
  }
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0587'),
    kind: toText(raw.kind) ?? 'webhook',
    enabled: toBool(raw.enabled, true),
    config,
    last_error: toText(raw.last_error),
    last_ok_at: toNumber(raw.last_ok_at),
    created_at: toNumber(raw.created_at),
  }
}

export function normalizeAlertEvent(input: unknown): AlertEvent | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    id: toNumber(raw.id),
    kind: toText(raw.kind) ?? 'event',
    ts: toNumber(raw.ts),
    detail: toText(raw.detail ?? raw.message),
  }
}

export function normalizeAlert(input: unknown): AlertItem {
  const raw = toRecord(input) ?? {}
  const status = toText(raw.status)
  const severity = toText(raw.severity)
  const events = extractList(raw.events, ['events', 'items'])
    .map(normalizeAlertEvent)
    .filter((event): event is AlertEvent => event !== null)
    .sort((a, b) => (a.ts ?? 0) - (b.ts ?? 0))
  return {
    id: String(raw.id ?? ''),
    rule_id: toText(raw.rule_id) ?? '',
    dedup_key: toText(raw.dedup_key) ?? '',
    server_id: toText(raw.server_id),
    check_id: toText(raw.check_id),
    status: status === 'firing' || status === 'resolved' || status === 'acked' ? status : 'firing',
    severity:
      severity === 'critical' || severity === 'warning' || severity === 'info'
        ? severity
        : 'warning',
    title: toText(raw.title) ?? t('s.0588'),
    message: toText(raw.message),
    value: toNumber(raw.value),
    started_at: toNumber(raw.started_at),
    updated_at: toNumber(raw.updated_at),
    resolved_at: toNumber(raw.resolved_at),
    acked_at: toNumber(raw.acked_at),
    acked_by: toText(raw.acked_by),
    notify_count: toNumber(raw.notify_count) ?? 0,
    last_notify_at: toNumber(raw.last_notify_at),
    silence_until: toNumber(raw.silence_until),
    rule_name: toText(raw.rule_name),
    server_name: toText(raw.server_name),
    check_name: toText(raw.check_name),
    events,
  }
}

export function normalizeAlertSummary(input: unknown): AlertSummary {
  const raw = toRecord(input) ?? {}
  const bySeverity = toRecord(raw.by_severity) ?? {}
  return {
    firing: toNumber(raw.firing) ?? 0,
    acked: toNumber(raw.acked) ?? 0,
    resolved_24h: toNumber(raw.resolved_24h ?? raw.resolved24h) ?? 0,
    by_severity: {
      critical: toNumber(bySeverity.critical) ?? 0,
      warning: toNumber(bySeverity.warning) ?? 0,
      info: toNumber(bySeverity.info) ?? 0,
    },
  }
}

/* ---------------------- 部署 部署：归一化 ---------------------- */

function normalizeReleaseStatus(value: unknown): ReleaseStatus {
  switch (value) {
    case 'pending':
    case 'running':
    case 'success':
    case 'failed':
    case 'canceled':
      return value
    case 'queued':
      return 'pending'
    case 'cancelled':
      return 'canceled'
    default:
      return 'pending'
  }
}

export function normalizeReleaseRun(input: unknown): ReleaseRun {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    release_id: toText(raw.release_id) ?? '',
    server_id: toText(raw.server_id) ?? '',
    server_name: toText(raw.server_name),
    status: normalizeReleaseStatus(raw.status),
    exit_code: toNumber(raw.exit_code),
    message: toText(raw.message),
    failed_step: toText(raw.failed_step),
    prev_release_id: toText(raw.prev_release_id),
    started_at: toNumber(raw.started_at),
    finished_at: toNumber(raw.finished_at),
  }
}

export function normalizeRelease(input: unknown): Release {
  const raw = toRecord(input) ?? {}
  const runs = extractList(raw.runs, ['runs', 'items']).map(normalizeReleaseRun)
  return {
    id: String(raw.id ?? ''),
    app_id: toText(raw.app_id) ?? '',
    app_name: toText(raw.app_name),
    app_slug: toText(raw.app_slug),
    template_id: toText(raw.template_id) ?? '',
    template_name: toText(raw.template_name),
    version: toText(raw.version) ?? '—',
    artifact_id: toText(raw.artifact_id),
    status: normalizeReleaseStatus(raw.status),
    created_by: toText(raw.created_by),
    created_at: toNumber(raw.created_at),
    started_at: toNumber(raw.started_at),
    finished_at: toNumber(raw.finished_at),
    concurrency: toNumber(raw.concurrency) ?? 4,
    strategy: toText(raw.strategy) ?? 'all',
    canary_count: toNumber(raw.canary_count),
    hold_seconds: toNumber(raw.hold_seconds),
    runs,
    runs_summary: normalizeRunsSummary(raw.runs_summary),
    targets: normalizeReleaseTargets(raw.targets),
  }
}

/**
 * 四态进度聚合归一：字段缺失（旧后端）返回 null，而不是全 0。
 *
 * 全 0 会被界面当成「一次发布打了 0 台」，与真正的「拿不到进度」混淆；
 * 缺失时调用方必须走降级分支（占位 + 说明）。
 */
export function normalizeRunsSummary(input: unknown): ReleaseRunsSummary | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    success: toNumber(raw.success) ?? 0,
    failed: toNumber(raw.failed) ?? 0,
    active: toNumber(raw.active) ?? 0,
    canceled: toNumber(raw.canceled) ?? 0,
    total: toNumber(raw.total) ?? 0,
  }
}

/** 目标服务器摘要归一：字段缺失返回 null（调用方降级），`servers` 恒为数组。 */
export function normalizeReleaseTargets(input: unknown): ReleaseTargets | null {
  const raw = toRecord(input)
  if (!raw) return null
  const count = toNumber(raw.target_count)
  return {
    target_count: count ?? 0,
    servers: extractList(raw.servers, ['servers', 'items']).map(normalizeReleaseTargetPreview),
  }
}

function normalizeReleaseTargetPreview(input: unknown): ReleaseTargetPreview {
  const raw = toRecord(input) ?? {}
  return {
    server_id: toText(raw.server_id) ?? '',
    // 空串是合法值（服务器已删除 / 范围外），不能 fallback 成别的东西。
    server_name: typeof raw.server_name === 'string' ? raw.server_name : '',
    status: normalizeReleaseStatus(raw.status),
  }
}

/** 探测位置归一：未知/缺失一律 server（与后端 normalizeHealthProbeMode 同口径）。 */
export function normalizeHealthcheckProbe(value: unknown): HealthcheckProbe {
  const text = typeof value === 'string' ? value.trim().toLowerCase() : ''
  return text === 'loopback' || text === 'custom' ? text : 'server'
}

/**
 * 只读生效探测地址归一。字段缺失（旧后端）返回 null：界面据此不展示地址，
 * 也不退回到前端自己拼地址（口径不一致会误导用户）。
 */
export function normalizeHealthcheckTarget(input: unknown): HealthcheckTarget | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    probe: normalizeHealthcheckProbe(raw.probe),
    host: toText(raw.host) ?? '',
    port: toNumber(raw.port) ?? 0,
    path: toText(raw.path) ?? '',
    url: toText(raw.url) ?? '',
    on_target: raw.on_target === true,
  }
}

export function normalizeApp(input: unknown): AppItem {
  const raw = toRecord(input) ?? {}
  const lastReleaseRaw = raw.last_release ?? raw.latest_release
  const lastRelease = lastReleaseRaw ? normalizeRelease(lastReleaseRaw) : null
  // 字段是否存在必须单独记：`null` 是「确实没发布」，`undefined` 是「后端没这个字段」。
  const lastReleasePresent = Object.hasOwn(raw, 'last_release') || Object.hasOwn(raw, 'latest_release')
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0589'),
    slug: toText(raw.slug) ?? '',
    root: toText(raw.root),
    description: toText(raw.description),
    created_at: toNumber(raw.created_at),
    provider: toText(raw.provider) ?? 'builtin',
    site_name: toText(raw.site_name),
    site_port: toNumber(raw.site_port),
    site_type: toText(raw.site_type),
    healthcheck_path: toText(raw.healthcheck_path),
    deploy_mode: toText(raw.deploy_mode) ?? 'release',
    target_dir: toText(raw.target_dir),
    restart_cmd: toText(raw.restart_cmd),
    init_script: typeof raw.init_script === 'string' ? raw.init_script : null,
    rollback_script: typeof raw.rollback_script === 'string' ? raw.rollback_script : null,
    deploy_script: typeof raw.deploy_script === 'string' ? raw.deploy_script : null,
    deploy_template_kind: toText(raw.deploy_template_kind),
    deploy_template_content: typeof raw.deploy_template_content === 'string' ? raw.deploy_template_content : null,
    env_json: typeof raw.env_json === 'string' ? raw.env_json : null,
    keep_paths: toText(raw.keep_paths),
    healthcheck_port: toNumber(raw.healthcheck_port),
    healthcheck_probe: normalizeHealthcheckProbe(raw.healthcheck_probe),
    healthcheck_probe_host: toText(raw.healthcheck_probe_host),
    healthcheck_target: normalizeHealthcheckTarget(raw.healthcheck_target),
    env_keys: Array.isArray(raw.env_keys)
      ? raw.env_keys.filter((key): key is string => typeof key === 'string')
      : [],
    env_keys_truncated: raw.env_keys_truncated === true,
    redacted: raw.redacted === true,
    release_count: toNumber(raw.release_count ?? raw.releases_count) ?? 0,
    // 缺失 / null 一律 null（界面显示「—」+ 重试）：绝不兜底成 0。
    server_count: toNumber(raw.server_count ?? raw.target_count),
    // 字段缺失/为 null 一律按「未绑定」处理；不能把 null 传给 .length
    server_tags: Array.isArray(raw.server_tags)
      ? raw.server_tags.filter((tag): tag is string => typeof tag === 'string' && tag !== '')
      : [],
    last_release: lastRelease,
    last_release_present: lastReleasePresent,
  }
}

export function normalizeTemplate(input: unknown): DeployTemplate {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0590'),
    kind: toText(raw.kind) ?? 'binary',
    content: typeof raw.content === 'string' ? raw.content : '',
    created_at: toNumber(raw.created_at),
    updated_at: toNumber(raw.updated_at),
  }
}

export function normalizeArtifact(input: unknown): Artifact {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    kind: toText(raw.kind) ?? 'url',
    location: toText(raw.location ?? raw.url) ?? '',
    sha256: toText(raw.sha256),
    size_bytes: toNumber(raw.size_bytes) ?? 0,
    created_at: toNumber(raw.created_at),
  }
}

export function normalizeReleaseLogs(input: unknown): ReleaseLogEntry[] {
  return extractList(input, ['logs', 'items', 'entries'])
    .map((item) => {
      const raw = toRecord(item)
      if (!raw) return null
      const seq = toNumber(raw.seq)
      if (seq === null) return null
      return {
        seq,
        ts: toNumber(raw.ts),
        stream: toText(raw.stream) ?? 'stdout',
        chunk: typeof raw.chunk === 'string' ? raw.chunk : String(raw.chunk ?? ''),
      }
    })
    .filter((item): item is ReleaseLogEntry => item !== null)
    .sort((a, b) => a.seq - b.seq)
}

/* ---------------------- 备份：归一化 ---------------------- */

export function normalizeBackupInfo(input: unknown): BackupInfo {
  const raw = toRecord(input) ?? {}
  return {
    name: toText(raw.name) ?? '',
    size_bytes: toNumber(raw.size_bytes) ?? 0,
    created_at: toNumber(raw.created_at),
    includes_artifacts: toBool(raw.includes_artifacts),
    schema_version: toNumber(raw.schema_version),
    sha256: toText(raw.sha256),
  }
}

export function normalizeBackupManifest(input: unknown): BackupManifest | null {
  const raw = toRecord(input)
  if (!raw) return null
  return {
    format_version: toNumber(raw.format_version),
    app_version: toText(raw.app_version),
    schema_version: toNumber(raw.schema_version),
    created_at: toNumber(raw.created_at),
    includes_artifacts: toBool(raw.includes_artifacts),
    files: extractList(raw.files, ['files']).map((item) => {
      const file = toRecord(item) ?? {}
      return {
        name: toText(file.name) ?? '',
        size_bytes: toNumber(file.size_bytes) ?? 0,
        sha256: toText(file.sha256),
      }
    }),
  }
}

export function normalizeBackupSettings(input: unknown): BackupSettings {
  const raw = toRecord(input) ?? {}
  return {
    enabled: toBool(raw.enabled, false),
    interval: toText(raw.interval) ?? '24h',
    retention: toNumber(raw.retention) ?? 7,
    include_artifacts: toBool(raw.include_artifacts, false),
  }
}

export function normalizeBackupVerifyResult(input: unknown): BackupVerifyResult {
  const raw = toRecord(input) ?? {}
  return {
    ok: toBool(raw.ok, false),
    manifest: normalizeBackupManifest(raw.manifest),
    error: toText(raw.error ?? raw.message),
  }
}

export function normalizeRestoreStagedResult(input: unknown): RestoreStagedResult {
  const raw = toRecord(input) ?? {}
  const staged = toRecord(raw.staged) ?? {}
  return {
    restart_required: toBool(raw.restart_required, true),
    archive_name: toText(staged.archive_name ?? staged.source ?? raw.archive_name),
    uploaded_at: toNumber(staged.uploaded_at ?? staged.created_at ?? raw.uploaded_at),
    size_bytes: toNumber(staged.size_bytes ?? raw.size_bytes),
    schema_version: toNumber(staged.schema_version ?? raw.schema_version),
    sha256: toText(staged.archive_sha256 ?? raw.sha256),
    staged_path: toText(raw.staged_path ?? raw.staged_to),
  }
}

/* ---------------------- 运维与协作：归一化 ---------------------- */

export function normalizeAuditLog(input: unknown): AuditLogEntry {
  const raw = toRecord(input) ?? {}
  return {
    id: toNumber(raw.id) ?? 0,
    ts: toNumber(raw.ts),
    actor: toText(raw.actor) ?? '—',
    actor_role: toText(raw.actor_role),
    action: toText(raw.action) ?? '—',
    resource_type: toText(raw.resource_type),
    resource_id: toText(raw.resource_id),
    method: toText(raw.method),
    path: toText(raw.path),
    status_code: toNumber(raw.status_code),
    ip: toText(raw.ip),
    user_agent: toText(raw.user_agent),
    detail: typeof raw.detail === 'string' ? raw.detail : null,
  }
}

export function normalizeRoleScope(input: unknown): RoleScope {
  const raw = toRecord(input) ?? {}
  const modeRaw = toText(raw.mode)
  const mode: ScopeMode = modeRaw === 'groups' || modeRaw === 'servers' ? modeRaw : 'all'
  return {
    mode,
    group_ids: toStringArray(raw.group_ids ?? raw.groupIds),
    server_ids: toStringArray(raw.server_ids ?? raw.serverIds),
  }
}

export function normalizeUser(input: unknown): User {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    username: toText(raw.username) ?? '',
    role: toText(raw.role) ?? 'viewer',
    role_name: toText(raw.role_name ?? raw.roleName),
    display_name: toText(raw.display_name) ?? '',
    phone: toText(raw.phone) ?? '',
    notes: toText(raw.notes) ?? '',
    permissions: toStringArray(raw.permissions),
    scope: normalizeRoleScope(raw.scope),
  }
}

export function normalizePermission(input: unknown): Permission {
  const raw = toRecord(input) ?? {}
  return {
    key: toText(raw.key) ?? '',
    name: toText(raw.name) ?? toText(raw.key) ?? '',
    description: toText(raw.description) ?? '',
    admin_only: toBool(raw.admin_only),
  }
}

export function normalizeRole(input: unknown): Role {
  const raw = toRecord(input) ?? {}
  return {
    key: toText(raw.key) ?? '',
    name: toText(raw.name) ?? '',
    description: toText(raw.description) ?? '',
    builtin: toBool(raw.builtin),
    permissions: toStringArray(raw.permissions),
    scope: normalizeRoleScope(raw.scope),
    user_count: toNumber(raw.user_count) ?? 0,
    created_at: toNumber(raw.created_at),
    updated_at: toNumber(raw.updated_at),
  }
}

export function normalizeServerGroup(input: unknown): ServerGroup {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? '',
    description: toText(raw.description) ?? '',
    member_count: toNumber(raw.member_count) ?? 0,
    created_at: toNumber(raw.created_at),
    updated_at: toNumber(raw.updated_at),
  }
}

export function normalizeManagedUser(input: unknown): ManagedUser {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    username: toText(raw.username) ?? '',
    role: toText(raw.role) ?? 'viewer',
    role_name: toText(raw.role_name ?? raw.roleName),
    display_name: toText(raw.display_name) ?? '',
    phone: toText(raw.phone) ?? '',
    notes: toText(raw.notes) ?? '',
    disabled: toBool(raw.disabled),
    locked: toBool(raw.locked),
    locked_until: toNumber(raw.locked_until),
    failed_attempts: toNumber(raw.failed_attempts) ?? 0,
    created_at: toNumber(raw.created_at),
    updated_at: toNumber(raw.updated_at),
  }
}

export function normalizeApiToken(input: unknown): CreatedApiToken {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? '',
    role: toText(raw.role) ?? 'viewer',
    created_by: toText(raw.created_by),
    created_at: toNumber(raw.created_at),
    last_used_at: toNumber(raw.last_used_at),
    expires_at: toNumber(raw.expires_at),
    revoked_at: toNumber(raw.revoked_at),
    token: toText(raw.token),
  }
}

export function normalizeScheduledTask(input: unknown): ScheduledTask {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? '',
    cron: toText(raw.cron) ?? '',
    command: toText(raw.command) ?? '',
    timeout_s: toNumber(raw.timeout_s) ?? 60,
    enabled: toBool(raw.enabled, true),
    concurrency: toNumber(raw.concurrency) ?? 4,
    created_at: toNumber(raw.created_at),
    last_run_at: toNumber(raw.last_run_at),
    next_run_at: toNumber(raw.next_run_at),
    server_ids: toStringArray(raw.server_ids ?? raw.servers ?? raw.targets),
  }
}

export function normalizeScheduledTaskRun(input: unknown): ScheduledTaskRun {
  const raw = toRecord(input) ?? {}
  return {
    id: toNumber(raw.id) ?? 0,
    task_id: toText(raw.task_id) ?? '',
    server_id: toText(raw.server_id) ?? '',
    ts: toNumber(raw.ts),
    status: toText(raw.status) ?? 'pending',
    exit_code: toNumber(raw.exit_code),
    duration_ms: toNumber(raw.duration_ms),
    stdout: typeof raw.stdout === 'string' ? raw.stdout : null,
    stderr: typeof raw.stderr === 'string' ? raw.stderr : null,
    message: toText(raw.message),
  }
}

export function normalizeNetworkConfig(input: unknown): NetworkConfig {
  const raw = toRecord(input) ?? {}
  return {
    listen: toText(raw.listen),
    listen_source: toText(raw.listen_source) ?? 'default',
    active_listen: toText(raw.active_listen) ?? '',
    public_url: toText(raw.public_url),
    public_url_source: toText(raw.public_url_source) ?? 'default',
    default_ssh_port: toNumber(raw.default_ssh_port) ?? 22,
    default_ssh_port_source: toText(raw.default_ssh_port_source) ?? 'default',
    fallback_reason: toText(raw.fallback_reason),
    restart_required: toBool(raw.restart_required),
  }
}

/** 归一化单条升级产物（控制端 assets 与 agent_assets 共用同一形状）。 */
function normalizeUpdateAsset(item: unknown): UpdateAsset {
  const asset = toRecord(item) ?? {}
  return {
    os: toText(asset.os) ?? '',
    arch: toText(asset.arch) ?? '',
    url: toText(asset.url) ?? '',
    size_bytes: toNumber(asset.size_bytes) ?? 0,
    name: toText(asset.name) ?? undefined,
    fallback_url: toText(asset.fallback_url) ?? undefined,
    sha256: toText(asset.sha256) ?? undefined,
  }
}

export function normalizeUpdateInfo(input: unknown): UpdateInfo {
  const raw = toRecord(input) ?? {}
  // agent_assets 在老版本控制端上不存在：缺省时保留 undefined（而不是空数组），
  // 让 T-14 能区分「后端没这个字段」和「后端返回了空清单」两种提示。
  const agentAssetsRaw = raw.agent_assets
  return {
    current: toText(raw.current) ?? '',
    latest: toText(raw.latest),
    has_update: toBool(raw.has_update),
    published_at: toNumber(raw.published_at),
    release_url: toText(raw.release_url),
    notes: typeof raw.notes === 'string' ? raw.notes : null,
    schema_changed: toBool(raw.schema_changed),
    assets: extractList(raw.assets, ['assets']).map(normalizeUpdateAsset),
    agent_assets:
      agentAssetsRaw === undefined || agentAssetsRaw === null
        ? undefined
        : extractList(agentAssetsRaw, ['agent_assets']).map(normalizeUpdateAsset),
    upgradable: toBool(raw.upgradable, true),
    upgrade_note: toText(raw.upgrade_note),
    checked_at: toNumber(raw.checked_at),
    error: toText(raw.error),
    upgrade_enabled: toBool(raw.upgrade_enabled, true),
    check_interval: toText(raw.check_interval),
  }
}

function normalizeUpdatePhase(value: unknown): UpdatePhase {
  const phase = String(value ?? '').toLowerCase().replace(/-/g, '_')
  const map: Record<string, UpdatePhase> = {
    download: 'downloading',
    downloading: 'downloading',
    backup: 'backing_up',
    backing_up: 'backing_up',
    replace: 'replacing',
    replacing: 'replacing',
    restart: 'restarting',
    restarting: 'restarting',
    success: 'success',
    succeeded: 'success',
    done: 'success',
    failed: 'failed',
    failure: 'failed',
    rollback: 'rolled_back',
    rolled_back: 'rolled_back',
    stalled: 'stalled',
  }
  return map[phase] ?? (phase === '' ? 'idle' : phase)
}

function normalizeUpdateHistory(input: unknown): UpdateHistoryEntry | null {
  const raw = toRecord(input)
  if (!raw) return null
  const outcome = toText(raw.outcome)
  const target = toText(raw.target_version)
  // outcome/target 缺一就失去判定价值；丢掉比留一条半残记录更安全。
  if (!outcome || !target) return null
  const reason = toText(raw.reason)
  return {
    ts: toNumber(raw.ts) ?? 0,
    outcome,
    from_version: toText(raw.from_version) ?? '',
    target_version: target,
    ...(reason ? { reason } : {}),
  }
}

export function normalizeUpdateStatus(input: unknown): UpdateStatus {
  const payload = toRecord(input) ?? {}
  // 后端有两种形状，job 快照的字段不一定在顶层：
  //  - GET /system/update/status → {current_version, running, job:{job_id,phase,…}, pending_state, history}
  //    （internal/api/update_apply.go: handleUpdateStatus 里 payload["job"] = job）
  //  - POST /system/update/{apply,upload} 的 202 → {job_id, status:{job_id,phase,…}}
  // 不先拆这一层时 phase 恒为空 → 归一成 idle，进度面板永远停在第一步（真实缺陷，非理论问题）。
  const raw = toRecord(payload.job) ?? toRecord(payload.status) ?? payload
  let phase = normalizeUpdatePhase(raw.phase ?? raw.stage ?? raw.state)
  const done = toBool(raw.done)
  // 失败时后端保留失败发生阶段（phase=swap/replacing）并置 done=true；只按 phase
  // 判终态会永远轮询「正在替换二进制」，这正是用户看到的卡死。done 后收口到终态。
  if (done && phase !== 'success' && phase !== 'failed' && phase !== 'rolled_back' && phase !== 'stalled') {
    phase = toBool(raw.rolled_back)
      ? 'rolled_back'
      : toText(raw.error)
        ? 'failed'
        : 'success'
  }
  // history / pending_state 只存在于 GET /status 的顶层；202 响应（{job_id,status:{…}}）里没有。
  const history = extractList(payload.history ?? raw.history, ['history'])
    .map(normalizeUpdateHistory)
    .filter((entry): entry is UpdateHistoryEntry => entry !== null)
  const pendingRaw = toRecord(payload.pending_state ?? raw.pending_state)
  const pendingTarget = toText(pendingRaw?.target_version)
  return {
    job_id: toText(raw.job_id ?? raw.jobId),
    phase,
    done,
    target_version: toText(raw.target_version),
    current_version: toText(raw.current_version) ?? toText(payload.current_version),
    message: toText(raw.message),
    error: toText(raw.error),
    rolled_back: toBool(raw.rolled_back ?? raw.rollback),
    backup_file: toText(raw.backup_file),
    progress: toNumber(raw.progress),
    started_at: toNumber(raw.started_at),
    finished_at: toNumber(raw.finished_at),
    // 后端 stalled 是派生布尔；phase 已是 stalled 时即使缺字段也要按停滞处理。
    stalled: toBool(raw.stalled) || phase === 'stalled',
    phase_started_at: toNumber(raw.phase_started_at),
    phase_elapsed_s: toNumber(raw.phase_elapsed_s),
    history,
    pending_state: pendingTarget
      ? { target_version: pendingTarget, from_version: toText(pendingRaw?.from_version) ?? '' }
      : null,
  }
}

export function normalizeCredential(input: unknown): Credential {
  const raw = toRecord(input) ?? {}
  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0591'),
    kind: toText(raw.kind) ?? 'password',
    username: toText(raw.username) ?? '',
    fingerprint: toText(raw.fingerprint),
    created_at: toNumber(raw.created_at),
    server_count: toNumber(raw.server_count) ?? 0,
    panel_url: toText(raw.panel_url),
    insecure_skip_verify: toBool(raw.insecure_skip_verify),
  }
}

export function normalizeServer(input: unknown): Server {
  const raw = toRecord(input) ?? {}
  const lastSeenAt = toNumber(raw.last_seen_at)
  const flatMetrics = normalizeMetrics(raw)
  const metrics =
    normalizeMetrics(raw.metrics_summary) ??
    normalizeMetrics(raw.metrics) ??
    normalizeMetrics(raw.latest_metrics) ??
    flatMetrics

  return {
    id: String(raw.id ?? ''),
    name: toText(raw.name) ?? t('s.0592'),
    host: toText(raw.host) ?? '—',
    port: toNumber(raw.port),
    mode: toText(raw.mode) ?? 'agent',
    status: normalizeStatus(raw.status, lastSeenAt),
    last_seen_at: lastSeenAt,
    agent_version: toText(raw.agent_version),
    os: toText(raw.os),
    arch: toText(raw.arch),
    kernel: toText(raw.kernel),
    tags: normalizeTags(raw.tags),
    metrics_summary: metrics,
    created_at: toNumber(raw.created_at),
    group: toText(raw.group),
    group_ids: toStringArray(raw.group_ids ?? raw.groupIds),
    group_names: toStringArray(raw.group_names ?? raw.groupNames),
    panel_credential_id: toText(raw.panel_credential_id),
    credential_id: toText(raw.credential_id),
    last_error: toText(raw.last_error),
    host_info: normalizeHostInfo(raw.host_info),
    login_script: toText(raw.login_script) ?? '',
    notes: toText(raw.notes) ?? '',
    custom_fields: normalizeCustomFields(raw.custom_fields),
  }
}

/** 逐字段解包服务器档案的 custom_fields：非对象/缺字段降级为空对象，只保留字符串值。 */
export function normalizeCustomFields(input: unknown): Record<string, string> {
  const raw = toRecord(input)
  if (!raw) return {}
  const fields: Record<string, string> = {}
  for (const [key, value] of Object.entries(raw)) {
    if (key.trim() === '') continue
    fields[key] = typeof value === 'string' ? value : value === null || value === undefined ? '' : String(value)
  }
  return fields
}

/** 逐字段解包登录信息：缺字段一律降级为空串/空端口，不把原始信封交给界面。 */
export function normalizeServerAccess(input: unknown): ServerAccess {
  const raw = toRecord(input) ?? {}
  return {
    server_id: toText(raw.server_id) ?? '',
    name: toText(raw.name) ?? '',
    host: toText(raw.host) ?? '',
    port: toNumber(raw.port),
    username: toText(raw.username) ?? '',
    password: toText(raw.password) ?? '',
    auth_type: toText(raw.auth_type) ?? '',
  }
}

/** 逐字段解包面板入口：缺字段降级为空串，界面据此决定按钮是否可用。 */
export function normalizeServerPanel(input: unknown): ServerPanel {
  const raw = toRecord(input) ?? {}
  return {
    server_id: toText(raw.server_id) ?? '',
    panel_url: toText(raw.panel_url) ?? '',
    auth_type: toText(raw.auth_type) ?? '',
  }
}

/**
 * 服务器访问账号（迁移 0015）：一台服务器可保存多条登录信息。
 *
 * 列表/详情不含密码：`has_password` 只表示是否已保存，明文密码走
 * `GET /servers/{id}/accounts/{aid}/secret`（服务端每次写审计）。
 */
export interface ServerAccount {
  id: string
  server_id: string
  name: string
  address: string
  username: string
  note: string
  custom_fields: Record<string, string>
  login_script: string
  has_password: boolean
  has_login_script: boolean
  created_at: number | null
  updated_at: number | null
}

export interface CreateServerAccountPayload {
  name: string
  address?: string
  username?: string
  password?: string
  note?: string
  custom_fields?: Record<string, string>
  login_script?: string
}

export interface UpdateServerAccountPayload {
  name?: string
  address?: string
  username?: string
  /** 传空串表示清空密码；不传表示保持不变 */
  password?: string
  note?: string
  custom_fields?: Record<string, string>
  login_script?: string
}

export interface ServerAccountLoginResult extends ServerLoginResult {
  account_id: string
}

function normalizeServerAccount(input: unknown): ServerAccount {
  const raw = toRecord(input) ?? {}
  return {
    id: toText(raw.id) ?? '',
    server_id: toText(raw.server_id) ?? '',
    name: toText(raw.name) ?? '',
    address: toText(raw.address) ?? '',
    username: toText(raw.username) ?? '',
    note: toText(raw.note) ?? '',
    custom_fields: normalizeCustomFields(raw.custom_fields),
    login_script: toText(raw.login_script) ?? '',
    has_password: toBool(raw.has_password),
    has_login_script: toBool(raw.has_login_script),
    created_at: toNumber(raw.created_at),
    updated_at: toNumber(raw.updated_at),
  }
}

/** 账号执行结果在同一份 payload 上多带 account_id。 */
function normalizeServerAccountLogin(input: unknown): ServerAccountLoginResult {
  const base = normalizeServerLogin(input)
  const raw = toRecord(input) ?? {}
  return { ...base, account_id: toText(raw.account_id) ?? '' }
}

/**
 * POST /servers/{id}/login 的返回体：服务端在目标机执行登录脚本，把 stdout 解析成三选一。
 *
 * 前端按「哪个字段非空」分派：url → 新标签打开；terminal → 跳到终端并预置命令；否则展示 output。
 */
export interface ServerLoginResult {
  server_id: string
  url: string
  terminal: string
  output: string
}

/** 逐字段解包登录脚本结果：缺字段降级为空串，界面据此选分派方式。 */
export function normalizeServerLogin(input: unknown): ServerLoginResult {
  const raw = toRecord(input) ?? {}
  return {
    server_id: toText(raw.server_id) ?? '',
    url: toText(raw.url) ?? '',
    terminal: toText(raw.terminal) ?? '',
    output: toText(raw.output) ?? '',
  }
}

/* ------------------------------------------------------------------ */
/* 业务接口                                                            */
/* ------------------------------------------------------------------ */

/** 列表接口契约未包含指标，若后端未附带则回退拉详情取 metrics_summary。 */
async function fetchServers(filters: ServerFilters = {}): Promise<Server[]> {
  const query = new URLSearchParams()
  if (filters.group) query.set('group', filters.group)
  if (filters.tag) query.set('tag', filters.tag)
  if (filters.status) query.set('status', filters.status)
  if (filters.mode) query.set('mode', filters.mode)
  const suffix = query.toString() ? `?${query.toString()}` : ''

  const raw = await request<unknown>(`/servers${suffix}`)
  const list = Array.isArray(raw) ? raw.map(normalizeServer) : []

  // 最多补拉 20 台，避免对控制端造成请求风暴（纳管 列表已带指标，通常不触发）。
  const missing = list
    .filter((server) => server.id !== '' && server.metrics_summary === null)
    .slice(0, 20)

  if (missing.length > 0) {
    const details = await Promise.allSettled(
      missing.map((server) => request<unknown>(`/servers/${encodeURIComponent(server.id)}`)),
    )
    const byId = new Map<string, Server>()
    for (const result of details) {
      if (result.status !== 'fulfilled') continue
      const detail = normalizeServer(result.value)
      if (detail.id !== '') byId.set(detail.id, detail)
    }
    return list.map((server) => {
      const detail = byId.get(server.id)
      if (!detail) return server
      return {
        ...server,
        metrics_summary: server.metrics_summary ?? detail.metrics_summary,
        tags: server.tags.length > 0 ? server.tags : detail.tags,
      }
    })
  }

  return list
}

export interface UpdateServerPayload {
  name?: string
  host?: string
  port?: number
  tags?: string[]
  group?: string | null
  /** 服务器自己的 SSH 凭证（空串解绑） */
  credential_id?: string | null
  /** 整包替换；缺省表示不改（契约第 55.4 节） */
  group_ids?: string[]
  panel_credential_id?: string | null
  /** 服务器登录脚本（空串清除）；只在用户显式编辑时提交，避免误清 */
  login_script?: string
  /** 运维备注（≤2000 字，空串清除）；PATCH 响应不回显，保存后需重新读详情 */
  notes?: string
  /** 自定义字段整包替换（空对象清空）：≤32 键 / 键 ≤40 字 / 值 ≤200 字 */
  custom_fields?: Record<string, string>
}

/** POST /servers 请求体（纳管 扩展字段，契约第 10 节）。 */
export interface CreateServerPayload {
  name: string
  host: string
  port: number
  mode: 'agent' | 'ssh'
  credential_id?: string
  group?: string
  group_ids?: string[]
  panel_credential_id?: string | null
  tags?: string[]
  host_key_policy?: 'insecure' | 'accept-new' | 'strict'
}

export interface CreateEnrollTokenPayload {
  note: string
  ttl_s: number
  /** 先添加服务器再接入时，把令牌预绑定到这台服务器。 */
  server_id?: string
}

export interface InstallScriptPayload {
  token: string
  server_url: string
}

export interface LocalServerPayload {
  name?: string
  server_url?: string
  ttl_s?: number
}

export interface LocalServerResult {
  server: Server
  /** 一次性明文令牌，仅创建时返回 */
  token: string
  expires_at: number | null
  command: string
  /** true=本次新建；false=复用已有的本机 agent 服务器（server.id 不变），只重新签发令牌 */
  created: boolean
}

export interface PasswordCredentialInput {
  name: string
  kind: 'password'
  username: string
  password: string
}

export interface KeyCredentialInput {
  name: string
  kind: 'key'
  username: string
  private_key: string
  passphrase?: string
}

export interface BaotaCredentialInput {
  name: string
  kind: 'baota'
  panel_url: string
  api_key: string
  insecure_skip_verify?: boolean
}

export type CreateCredentialInput =
  | PasswordCredentialInput
  | KeyCredentialInput
  | BaotaCredentialInput

export interface MetricsQuery {
  from: number
  to: number
  step: MetricsStep
}

export interface BatchPayload {
  ids: string[]
  action: BatchAction
  params?: Record<string, unknown>
}

export const api = {
  login(username: string, password: string): Promise<LoginResult> {
    return request<unknown>('/auth/login', {
      method: 'POST',
      body: { username, password },
      auth: false,
    }).then((raw) => {
      const record = toRecord(raw) ?? {}
      const userRaw = toRecord(record.user) ?? record
      return {
        token: toText(record.token) ?? '',
        user: normalizeUser(userRaw),
      }
    })
  },

  logout(): Promise<unknown> {
    return request<unknown>('/auth/logout', { method: 'POST' })
  },

  me(): Promise<User> {
    return request<unknown>('/auth/me').then(normalizeUser)
  },

  /** GET /system/update —— 检查更新（缓存） */
  checkForUpdate(): Promise<UpdateInfo> {
    return request<unknown>('/system/update').then(normalizeUpdateInfo)
  },

  /** POST /system/update/check —— 强制刷新检查 */
  refreshUpdateCheck(): Promise<UpdateInfo> {
    return request<unknown>('/system/update/check', { method: 'POST' }).then(normalizeUpdateInfo)
  },

  /** POST /system/update/apply —— 触发升级（自动备份 + 失败回退） */
  applyUpdate(payload: { version: string; allow_major?: boolean }): Promise<{ job_id: string | null }> {
    return request<unknown>('/system/update/apply', { method: 'POST', body: payload }).then((raw) => {
      const record = toRecord(raw) ?? {}
      return { job_id: toText(record.job_id ?? record.jobId) }
    })
  },

  /** GET /system/update/status —— 升级进度（2s 轮询；重启窗口需可中断） */
  updateStatus(options?: { signal?: AbortSignal }): Promise<UpdateStatus> {
    return request<unknown>('/system/update/status', {
      signal: options?.signal,
      // 升级重启窗口的 502 由轮询状态机自己处理，避免每 2 秒弹一次全局错误。
      suppressServerErrorToast: true,
    }).then(normalizeUpdateStatus)
  },

  /**
   * POST /system/update/upload —— 用本地二进制升级（离线/受限网络场景）。
   * 202 后与 applyUpdate 同形，前端拿 job_id + status 直接切到既有 job phase 轮询。
   */
  uploadUpdate(
    file: File,
    options?: { allowMajor?: boolean; onProgress?: (pct: number) => void; signal?: AbortSignal },
  ): Promise<{ job_id: string | null; status: UpdateStatus }> {
    return uploadUpdate(file, options)
  },

  /** GET /healthz —— 不经过 /api/v1，用于升级重启期间探测服务恢复 */
  async health(): Promise<HealthInfo> {
    let response: Response
    try {
      response = await fetch('/healthz', { headers: { Accept: 'application/json' } })
    } catch {
      throw new ApiError(0, 'network_error', 'healthz unreachable')
    }
    if (!response.ok) throw new ApiError(response.status, 'health_failed', `HTTP ${response.status}`)
    const payload = (await response.json()) as unknown
    const raw = toRecord(payload)
    const data = toRecord(raw?.data) ?? raw
    return {
      status: toText(data?.status) ?? 'ok',
      version: toText(data?.version) ?? '',
      uptime_s: toNumber(data?.uptime_s) ?? 0,
    }
  },

  /** GET /system/network —— 监听地址/对外地址/默认 SSH 端口（契约 §49） */
  network(): Promise<NetworkConfig> {
    return request<unknown>('/system/network').then(normalizeNetworkConfig)
  },

  updateNetwork(payload: NetworkUpdatePayload): Promise<NetworkConfig> {
    return request<unknown>('/system/network', { method: 'PUT', body: payload }).then(
      normalizeNetworkConfig,
    )
  },

  resetNetwork(): Promise<NetworkConfig> {
    return request<unknown>('/system/network/reset', { method: 'POST' }).then(
      normalizeNetworkConfig,
    )
  },

  /* ---------------------- 权限 / 角色 / 分组（契约 §52–§55） ---------------------- */

  permissions(): Promise<Permission[]> {
    return request<unknown>('/permissions').then((raw) =>
      extractList(raw, ['permissions', 'items']).map(normalizePermission),
    )
  },

  roles(): Promise<Role[]> {
    return request<unknown>('/roles').then((raw) =>
      extractList(raw, ['roles', 'items']).map(normalizeRole),
    )
  },

  createRole(payload: RolePayload): Promise<Role> {
    return request<unknown>('/roles', { method: 'POST', body: payload }).then(normalizeRole)
  },

  updateRole(key: string, payload: Partial<RolePayload>): Promise<Role> {
    return request<unknown>(`/roles/${encodeURIComponent(key)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeRole)
  },

  deleteRole(key: string): Promise<unknown> {
    return request<unknown>(`/roles/${encodeURIComponent(key)}`, { method: 'DELETE' })
  },

  serverGroups(): Promise<ServerGroup[]> {
    return request<unknown>('/server-groups').then((raw) =>
      extractList(raw, ['groups', 'items']).map(normalizeServerGroup),
    )
  },

  createServerGroup(payload: { name: string; description: string }): Promise<ServerGroup> {
    return request<unknown>('/server-groups', { method: 'POST', body: payload }).then(
      normalizeServerGroup,
    )
  },

  updateServerGroup(
    id: string,
    payload: { name?: string; description?: string },
  ): Promise<ServerGroup> {
    return request<unknown>(`/server-groups/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeServerGroup)
  },

  deleteServerGroup(id: string): Promise<unknown> {
    return request<unknown>(`/server-groups/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** 整包替换分组成员 */
  setServerGroupMembers(id: string, serverIds: string[]): Promise<unknown> {
    return request<unknown>(`/server-groups/${encodeURIComponent(id)}/servers`, {
      method: 'PUT',
      body: { server_ids: serverIds },
    })
  },

  serverGroupServers(id: string): Promise<Server[]> {
    return request<unknown>(`/server-groups/${encodeURIComponent(id)}/servers`).then((raw) => {
      const list = Array.isArray(raw) ? raw : extractList(raw, ['servers', 'items'])
      return list.map(normalizeServer)
    })
  },

  /** POST /servers/{id}/discover —— 接管已有应用（server.read） */
  discoverServer(serverId: string): Promise<DiscoverResult> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/discover`, {
      method: 'POST',
    }).then((raw) => {
      const record = toRecord(raw) ?? {}
      const rawMap: Record<string, string> = {}
      const rawRecord = toRecord(record.raw)
      if (rawRecord) {
        for (const [key, value] of Object.entries(rawRecord)) {
          rawMap[key] = typeof value === 'string' ? value : JSON.stringify(value)
        }
      }
      return {
        server_id: toText(record.server_id) ?? serverId,
        candidates: extractList(record.candidates, ['candidates']).map((item) => {
          const candidate = toRecord(item) ?? {}
          const suggested = toRecord(candidate.suggested) ?? {}
          return {
            kind: toText(candidate.kind) ?? 'site',
            name: toText(candidate.name) ?? '',
            detail: toText(candidate.detail) ?? '',
            suggested: {
              deploy_mode: toText(suggested.deploy_mode) ?? undefined,
              target_dir: toText(suggested.target_dir) ?? undefined,
              restart_cmd: toText(suggested.restart_cmd) ?? undefined,
              healthcheck_port: toNumber(suggested.healthcheck_port) ?? undefined,
              root: toText(suggested.root) ?? undefined,
            },
          }
        }),
        raw: rawMap,
      }
    })
  },

  unlockUser(id: string): Promise<unknown> {
    return request<unknown>(`/users/${encodeURIComponent(id)}/unlock`, { method: 'POST' })
  },

  systemInfo(): Promise<SystemInfo> {
    return request<SystemInfo>('/system/info')
  },

  servers(filters?: ServerFilters): Promise<Server[]> {
    return fetchServers(filters)
  },

  /** POST /servers/local —— 一键接入本机（admin-only enroll.manage） */
  createLocalServer(payload?: LocalServerPayload): Promise<LocalServerResult> {
    return request<unknown>('/servers/local', { method: 'POST', body: payload ?? {} }).then(
      (raw) => {
        const record = toRecord(raw) ?? {}
        return {
          server: normalizeServer(record.server),
          token: toText(record.token) ?? '',
          expires_at: toNumber(record.expires_at),
          command: toText(record.command) ?? '',
          created: toBool(record.created),
        }
      },
    )
  },

  createServer(payload: CreateServerPayload): Promise<Server> {
    return request<unknown>('/servers', { method: 'POST', body: payload }).then(normalizeServer)
  },

  /** GET /servers/status —— 轻量状态快照，供大量服务器列表高频轮询 */
  serverStatuses(): Promise<ServerStatusSnapshot[]> {
    return request<unknown>('/servers/status').then((raw) => {
      const list = Array.isArray(raw) ? raw : extractList(raw, ['servers', 'items'])
      return list.map((item) => {
        const entry = toRecord(item) ?? {}
        const lastSeenAt = toNumber(entry.last_seen_at)
        return {
          id: toText(entry.id) ?? '',
          status: normalizeStatus(entry.status, lastSeenAt),
          last_seen_at: lastSeenAt,
          agent_version: toText(entry.agent_version),
          last_error: toText(entry.last_error),
          metrics_summary: normalizeMetrics(entry.metrics_summary) ?? normalizeMetrics(entry),
        }
      })
    })
  },

  server(id: string): Promise<Server> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}`).then(normalizeServer)
  },

  /**
   * GET /servers/{id}/access —— 登录信息（名称/地址/端口/用户名/密码明文）。
   * 服务端每次调用写 `server.access` 审计：只允许挂载/手动重试时调用，不要轮询。
   */
  serverAccess(id: string): Promise<ServerAccess> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}/access`).then(normalizeServerAccess)
  },

  /**
   * GET /servers/{id}/panel —— 服务器绑定的面板入口地址（不含 api_key）。
   * 未绑定面板凭证 / 凭证不是宝塔 / cipher 未启用时后端返回 409 / 503，界面按 errorMessage 展示。
   */
  serverPanel(id: string): Promise<ServerPanel> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}/panel`).then(normalizeServerPanel)
  },

  databaseBackupConfigs(serverId: string): Promise<DatabaseBackupConfig[]> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/database-backups`).then((raw) => {
      const list = Array.isArray(raw) ? raw : extractList(raw, ['configs', 'items'])
      return list.map((item) => {
        const entry = toRecord(item) ?? {}
        return {
          id: toText(entry.id) ?? '',
          server_id: toText(entry.server_id) ?? '',
          databases: toStringArray(entry.databases),
          host: toText(entry.host) ?? '',
          port: toNumber(entry.port) ?? 3306,
          username: toText(entry.username) ?? '',
          interval_hours: toNumber(entry.interval_hours) ?? 24,
          retention: toNumber(entry.retention) ?? 7,
          enabled: toBool(entry.enabled, true),
          last_run_at: toNumber(entry.last_run_at),
          next_run_at: toNumber(entry.next_run_at) ?? 0,
          last_error: toText(entry.last_error),
          created_at: toNumber(entry.created_at) ?? 0,
          updated_at: toNumber(entry.updated_at) ?? 0,
        }
      })
    })
  },

  saveDatabaseBackupConfig(
    serverId: string,
    payload: SaveDatabaseBackupConfigPayload,
  ): Promise<DatabaseBackupConfig> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/database-backups`, {
      method: 'POST',
      body: payload,
    }).then((raw) => {
      const entry = toRecord(raw) ?? {}
      return {
        id: toText(entry.id) ?? '',
        server_id: toText(entry.server_id) ?? '',
        databases: toStringArray(entry.databases),
        host: toText(entry.host) ?? '',
        port: toNumber(entry.port) ?? 3306,
        username: toText(entry.username) ?? '',
        interval_hours: toNumber(entry.interval_hours) ?? 24,
        retention: toNumber(entry.retention) ?? 7,
        enabled: toBool(entry.enabled, true),
        last_run_at: toNumber(entry.last_run_at),
        next_run_at: toNumber(entry.next_run_at) ?? 0,
        last_error: toText(entry.last_error),
        created_at: toNumber(entry.created_at) ?? 0,
        updated_at: toNumber(entry.updated_at) ?? 0,
      }
    })
  },

  deleteDatabaseBackupConfig(serverId: string, configId: string): Promise<unknown> {
    return request(`/servers/${encodeURIComponent(serverId)}/database-backups/${encodeURIComponent(configId)}`, { method: 'DELETE' })
  },

  runDatabaseBackupConfig(serverId: string, configId: string): Promise<{ files: string[] }> {
    return request<{ files: string[] }>(`/servers/${encodeURIComponent(serverId)}/database-backups/${encodeURIComponent(configId)}/run`, { method: 'POST' })
  },

  /**
   * GET /servers/{id}/database-backups/{configID}/runs —— 备份执行历史（游标分页）。
   *
   * 必须显式带 `limit`：后端只在分页参数存在时返回 `{data,page}`，否则退化成数组。
   * 失败语义：4xx/5xx 一律 reject `ApiError`（带 status/code/requestId），与配置列表
   * 请求是两条独立的 Promise，调用方只需在历史区自己 try/catch，不会连带清空配置列表。
   */
  databaseBackupRuns(
    serverId: string,
    configId: string,
    filters: DatabaseBackupRunFilters = {},
  ): Promise<Paged<DatabaseBackupRun>> {
    const params = new URLSearchParams()
    if (filters.limit) params.set('limit', String(filters.limit))
    if (filters.cursor) params.set('cursor', filters.cursor)
    const suffix = params.toString() ? `?${params.toString()}` : ''
    return requestPaged(
      `/servers/${encodeURIComponent(serverId)}/database-backups/${encodeURIComponent(configId)}/runs${suffix}`,
      normalizeDatabaseBackupRun,
    )
  },

  databaseBackupFiles(serverId: string, configId: string): Promise<DatabaseBackupFile[]> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/database-backups/${encodeURIComponent(configId)}/files`).then((raw) => {
      const list = Array.isArray(raw) ? raw : extractList(raw, ['files', 'items'])
      return list.map((item) => {
        const entry = toRecord(item) ?? {}
        return { name: toText(entry.name) ?? '', size: toNumber(entry.size) ?? 0, mod_time: toNumber(entry.mod_time) ?? 0 }
      })
    })
  },

  async downloadDatabaseBackupFile(serverId: string, configId: string, name: string): Promise<{ blob: Blob; filename: string }> {
    const token = getToken()
    const response = await fetch(`${API_PREFIX}/servers/${encodeURIComponent(serverId)}/database-backups/${encodeURIComponent(configId)}/files/${encodeURIComponent(name)}`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (!response.ok) throw new ApiError(response.status, 'download_failed', t('s.0593', { '0': response.status }))
    return { blob: await response.blob(), filename: name }
  },

  /** POST /servers/{id}/security/audit —— agent/SSH 只读安全基线体检 */
  securityAudit(id: string): Promise<SecurityAudit> {
    return request<SecurityAudit>(`/servers/${encodeURIComponent(id)}/security/audit`, { method: 'POST' })
  },

  /** POST /servers/{id}/security/harden —— 低风险基础加固（需 server.write） */
  securityHarden(id: string): Promise<{ server_id: string; changed: string[] }> {
    return request<{ server_id: string; changed: string[] }>(
      `/servers/${encodeURIComponent(id)}/security/harden`,
      { method: 'POST' },
    )
  },

  /** POST /servers/{id}/panel-login —— 生成一次性宝塔登录地址（120 秒内有效） */
  serverPanelLogin(id: string): Promise<{
    url: string
    expires_in: number
    insecure_skip_verify?: boolean
  }> {
    return request(`/servers/${encodeURIComponent(id)}/panel-login`, { method: 'POST' })
  },

  serverAccounts(id: string): Promise<ServerAccount[]> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}/accounts`).then((raw) =>
      Array.isArray(raw) ? raw.map(normalizeServerAccount) : [],
    )
  },

  createServerAccount(serverId: string, payload: CreateServerAccountPayload): Promise<ServerAccount> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/accounts`, {
      method: 'POST',
      body: payload,
    }).then(normalizeServerAccount)
  },

  updateServerAccount(
    serverId: string,
    accountId: string,
    payload: UpdateServerAccountPayload,
  ): Promise<ServerAccount> {
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/accounts/${encodeURIComponent(accountId)}`,
      { method: 'PATCH', body: payload },
    ).then(normalizeServerAccount)
  },

  deleteServerAccount(serverId: string, accountId: string): Promise<unknown> {
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/accounts/${encodeURIComponent(accountId)}`,
      { method: 'DELETE' },
    )
  },

  /** 明文密码只在用户点「显示/复制」时读取，服务端写审计。 */
  serverAccountSecret(serverId: string, accountId: string): Promise<string> {
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/accounts/${encodeURIComponent(accountId)}/secret`,
    ).then((raw) => toText(toRecord(raw)?.password) ?? '')
  },

  serverAccountLogin(serverId: string, accountId: string): Promise<ServerAccountLoginResult> {
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/accounts/${encodeURIComponent(accountId)}/login`,
      { method: 'POST' },
    ).then(normalizeServerAccountLogin)
  },

  /** 执行该服务器配置的登录脚本（POST，非幂等只读：服务端会在目标机跑一次命令）。 */
  serverLogin(id: string): Promise<ServerLoginResult> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}/login`, { method: 'POST' }).then(
      normalizeServerLogin,
    )
  },

  updateServer(id: string, payload: UpdateServerPayload): Promise<Server> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeServer)
  },

  deleteServer(id: string): Promise<unknown> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** 契约第 10 节：POST /servers/{id}/test-connection */
  testConnection(id: string): Promise<TestConnectionResult> {
    return request<TestConnectionResult>(`/servers/${encodeURIComponent(id)}/test-connection`, {
      method: 'POST',
    })
  },

  /** 契约第 10 节：POST /servers/{id}/refresh-host-info → {host_info:{...}}（request 已解外层 data） */
  refreshHostInfo(id: string): Promise<HostInfo | null> {
    return request<unknown>(`/servers/${encodeURIComponent(id)}/refresh-host-info`, {
      method: 'POST',
      // 后端返回 {data:{host_info:{...}}}，request() 解开 data 后拿到 {host_info:{...}}；
      // 同时兼容旧形状（直接返回 host_info 平铺），两种都归一。
    }).then((raw) => normalizeHostInfo(toRecord(raw)?.host_info ?? raw))
  },

  /** 契约第 10 节：POST /servers/batch → 逐台结果 + 汇总 */
  batch(payload: BatchPayload): Promise<BatchResponse> {
    return request<BatchResponse>('/servers/batch', { method: 'POST', body: payload })
  },

  /** 契约第 10 节：GET /servers/{id}/metrics?from&to&step */
  metrics(id: string, query: MetricsQuery): Promise<MetricsResponse> {
    const params = new URLSearchParams({
      from: String(query.from),
      to: String(query.to),
      step: query.step,
    })
    return request<MetricsResponse>(
      `/servers/${encodeURIComponent(id)}/metrics?${params.toString()}`,
    ).then((raw) => ({
      series: Array.isArray(raw?.series) ? raw.series.map(normalizeMetricSeries) : [],
      step: typeof raw?.step === 'string' && raw.step !== '' ? raw.step : query.step,
    }))
  },

  /** 契约第 10 节：GET /groups —— 由 servers 聚合出的分组与数量 */
  groups(): Promise<GroupSummary[]> {
    return request<unknown>('/groups').then((raw) =>
      Array.isArray(raw)
        ? raw
            .map((item) => {
              const record = toRecord(item)
              if (!record) return null
              return {
                name: toText(record.name) ?? '',
                count: toNumber(record.count) ?? 0,
              }
            })
            .filter((group): group is GroupSummary => group !== null && group.name !== '')
        : [],
    )
  },

  /** 契约第 10 节：凭证接口绝不返回密钥内容 */
  credentials(): Promise<Credential[]> {
    return request<unknown>('/credentials').then((raw) =>
      Array.isArray(raw) ? raw.map(normalizeCredential) : [],
    )
  },

  createCredential(payload: CreateCredentialInput): Promise<Credential> {
    return request<unknown>('/credentials', { method: 'POST', body: payload }).then(
      normalizeCredential,
    )
  },

  updateCredential(
    id: string,
    payload: Partial<Omit<CreateCredentialPayload, 'kind'>>,
  ): Promise<Credential> {
    return request<unknown>(`/credentials/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeCredential)
  },

  /** POST /credentials/{id}/test —— 仅宝塔凭据支持 */
  testCredential(id: string): Promise<{ ok: boolean; message: string }> {
    return request<unknown>(`/credentials/${encodeURIComponent(id)}/test`, {
      method: 'POST',
    }).then((raw) => {
      const record = toRecord(raw) ?? {}
      return {
        ok: toBool(record.ok),
        message: toText(record.message) ?? '',
      }
    })
  },

  deleteCredential(id: string): Promise<unknown> {
    return request<unknown>(`/credentials/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  enrollTokens(): Promise<EnrollToken[]> {
    return request<EnrollToken[]>('/enroll-tokens')
  },

  createEnrollToken(payload: CreateEnrollTokenPayload): Promise<EnrollToken> {
    return request<EnrollToken>('/enroll-tokens', { method: 'POST', body: payload })
  },

  installScript(payload: InstallScriptPayload): Promise<InstallScript> {
    return request<InstallScript>('/agent/install-script', { method: 'POST', body: payload })
  },

  /* ---------------------- 检测：检测（契约第 15 节） ---------------------- */

  /** GET /checks —— 含目标服务器数、最近结果、当前状态、24h 可用率 */
  checks(): Promise<CheckItem[]> {
    return request<unknown>('/checks').then((raw) =>
      extractList(raw, ['checks', 'items']).map(normalizeCheck),
    )
  },

  check(id: string): Promise<CheckItem> {
    return request<unknown>(`/checks/${encodeURIComponent(id)}`).then(normalizeCheck)
  },

  /** GET /checks/presets —— 预设清单（只读，权限 check.read；不可用时前端降级为手填） */
  checkPresets(): Promise<CheckPreset[]> {
    return request<unknown>('/checks/presets').then(normalizeCheckPresets)
  },

  createCheck(payload: CreateCheckPayload): Promise<CheckItem> {
    return request<unknown>('/checks', { method: 'POST', body: payload }).then(normalizeCheck)
  },

  updateCheck(id: string, payload: UpdateCheckPayload): Promise<CheckItem> {
    return request<unknown>(`/checks/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeCheck)
  },

  deleteCheck(id: string): Promise<unknown> {
    return request<unknown>(`/checks/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** POST /checks/{id}/targets —— 覆盖式设置适用服务器 */
  setCheckTargets(id: string, serverIds: string[]): Promise<unknown> {
    return request<unknown>(`/checks/${encodeURIComponent(id)}/targets`, {
      method: 'POST',
      body: { server_ids: serverIds },
    })
  },

  /** POST /checks/{id}/run —— 立即对全部目标执行一次，返回逐台结果 */
  runCheck(id: string): Promise<RunCheckResponse> {
    return request<unknown>(`/checks/${encodeURIComponent(id)}/run`, { method: 'POST' }).then(
      normalizeRunCheckResponse,
    )
  },

  /** GET /checks/{id}/results —— 结果时间线（默认最近 100 条） */
  checkResults(id: string, query: CheckResultsQuery = {}): Promise<CheckResult[]> {
    const params = new URLSearchParams()
    if (query.server_id) params.set('server_id', query.server_id)
    if (query.from) params.set('from', String(query.from))
    if (query.to) params.set('to', String(query.to))
    params.set('limit', String(query.limit ?? 100))
    return request<unknown>(
      `/checks/${encodeURIComponent(id)}/results?${params.toString()}`,
    ).then(normalizeCheckResults)
  },

  /** GET /checks/summary —— 总览页检测概览 */
  checksSummary(): Promise<CheckSummary> {
    return request<unknown>('/checks/summary').then(normalizeCheckSummary)
  },

  /** GET /servers/{id}/checks —— 该服务器适用的检测项 + 最近结果 + 状态 */
  serverChecks(serverId: string): Promise<CheckItem[]> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/checks`).then((raw) =>
      extractList(raw, ['checks', 'items']).map(normalizeCheck),
    )
  },

  /* ---------------------- 告警：告警（契约第 20 节） ---------------------- */

  alertRules(): Promise<AlertRule[]> {
    return request<unknown>('/alert-rules').then((raw) =>
      extractList(raw, ['rules', 'items']).map(normalizeAlertRule),
    )
  },

  createAlertRule(payload: AlertRulePayload): Promise<AlertRule> {
    return request<unknown>('/alert-rules', { method: 'POST', body: payload }).then(
      normalizeAlertRule,
    )
  },

  updateAlertRule(id: string, payload: Partial<AlertRulePayload>): Promise<AlertRule> {
    return request<unknown>(`/alert-rules/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeAlertRule)
  },

  deleteAlertRule(id: string): Promise<unknown> {
    return request<unknown>(`/alert-rules/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** POST /alert-rules/{id}/silence —— 临时静默（只写 silence_until） */
  silenceAlertRule(id: string, durationS: number): Promise<AlertRule> {
    return request<unknown>(`/alert-rules/${encodeURIComponent(id)}/silence`, {
      method: 'POST',
      body: { duration_s: durationS },
    }).then(normalizeAlertRule)
  },

  alertChannels(): Promise<AlertChannel[]> {
    return request<unknown>('/alert-channels').then((raw) =>
      extractList(raw, ['channels', 'items']).map(normalizeAlertChannel),
    )
  },

  createAlertChannel(payload: AlertChannelPayload): Promise<AlertChannel> {
    return request<unknown>('/alert-channels', { method: 'POST', body: payload }).then(
      normalizeAlertChannel,
    )
  },

  updateAlertChannel(
    id: string,
    payload: Partial<AlertChannelPayload>,
  ): Promise<AlertChannel> {
    return request<unknown>(`/alert-channels/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeAlertChannel)
  },

  deleteAlertChannel(id: string): Promise<unknown> {
    return request<unknown>(`/alert-channels/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** POST /alert-channels/{id}/test —— 真实发送一条测试消息，返回失败原因 */
  testAlertChannel(id: string): Promise<ChannelTestResult> {
    return request<unknown>(`/alert-channels/${encodeURIComponent(id)}/test`, {
      method: 'POST',
    }).then((raw) => {
      const record = toRecord(raw)
      return {
        ok: toBool(record?.ok, false),
        error: toText(record?.error ?? record?.message),
      }
    })
  },

  /** GET /alerts?status=&severity=&rule_id=&server_id=&from=&to=&limit= */
  alerts(filters: AlertFilters = {}): Promise<AlertItem[]> {
    const params = new URLSearchParams()
    if (filters.status) params.set('status', filters.status)
    if (filters.severity) params.set('severity', filters.severity)
    if (filters.rule_id) params.set('rule_id', filters.rule_id)
    if (filters.server_id) params.set('server_id', filters.server_id)
    if (filters.from) params.set('from', String(filters.from))
    if (filters.to) params.set('to', String(filters.to))
    if (filters.limit) params.set('limit', String(filters.limit))
    const suffix = params.toString() ? `?${params.toString()}` : ''
    return request<unknown>(`/alerts${suffix}`).then((raw) =>
      extractList(raw, ['alerts', 'items']).map(normalizeAlert),
    )
  },

  /** GET /alerts/{id} —— 详情 + events 状态轨迹 */
  alert(id: string): Promise<AlertItem> {
    return request<unknown>(`/alerts/${encodeURIComponent(id)}`).then(normalizeAlert)
  },

  /** POST /alerts/{id}/ack —— 人工确认 */
  ackAlert(id: string): Promise<AlertItem> {
    return request<unknown>(`/alerts/${encodeURIComponent(id)}/ack`, { method: 'POST' }).then(
      normalizeAlert,
    )
  },

  alertsSummary(): Promise<AlertSummary> {
    return request<unknown>('/alerts/summary').then(normalizeAlertSummary)
  },

  /* ---------------------- 部署：批量部署（契约第 27 节） ---------------------- */

  apps(): Promise<AppItem[]> {
    return request<unknown>('/apps').then((raw) =>
      extractList(raw, ['apps', 'items']).map(normalizeApp),
    )
  },

  app(id: string): Promise<AppItem> {
    return request<unknown>(`/apps/${encodeURIComponent(id)}`).then(normalizeApp)
  },

  createApp(payload: CreateAppPayload): Promise<AppItem> {
    return request<unknown>('/apps', { method: 'POST', body: payload }).then(normalizeApp)
  },

  updateApp(id: string, payload: Partial<CreateAppPayload>): Promise<AppItem> {
    return request<unknown>(`/apps/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeApp)
  },

  deleteApp(id: string): Promise<unknown> {
    return request<unknown>(`/apps/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  templates(): Promise<DeployTemplate[]> {
    return request<unknown>('/templates').then((raw) =>
      extractList(raw, ['templates', 'items']).map(normalizeTemplate),
    )
  },

  template(id: string): Promise<DeployTemplate> {
    return request<unknown>(`/templates/${encodeURIComponent(id)}`).then(normalizeTemplate)
  },

  createTemplate(payload: CreateTemplatePayload): Promise<DeployTemplate> {
    return request<unknown>('/templates', { method: 'POST', body: payload }).then(normalizeTemplate)
  },

  updateTemplate(id: string, payload: Partial<CreateTemplatePayload>): Promise<DeployTemplate> {
    return request<unknown>(`/templates/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeTemplate)
  },

  deleteTemplate(id: string): Promise<unknown> {
    return request<unknown>(`/templates/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  /** POST /templates/{id}/render —— 只做占位符替换预览，不执行任何命令 */
  renderTemplate(id: string, vars: Record<string, string>): Promise<string> {
    return request<unknown>(`/templates/${encodeURIComponent(id)}/render`, {
      method: 'POST',
      body: { vars },
    }).then((raw) => toText(toRecord(raw)?.content) ?? '')
  },

  /** POST /artifacts（multipart）—— 上传制品 */
  uploadArtifact(file: File): Promise<Artifact> {
    const form = new FormData()
    form.append('file', file, file.name)
    return requestMultipart<unknown>('/artifacts', form).then(normalizeArtifact)
  },

  /**
   * POST /artifacts —— 登记 URL 制品。
   * 后端要求必须带 64 位十六进制 sha256（目标机下载后校验，校验不过不切换 current），缺失会 400。
   */
  registerUrlArtifact(url: string, sha256: string, sizeBytes?: number): Promise<Artifact> {
    return request<unknown>('/artifacts', {
      method: 'POST',
      body: {
        kind: 'url',
        url,
        sha256: sha256.trim().toLowerCase(),
        size_bytes: sizeBytes,
      },
    }).then(normalizeArtifact)
  },

  releases(filters: ReleaseFilters = {}): Promise<Release[]> {
    return fetchReleaseListing(filters).then((listing) => listing.releases)
  },

  /**
   * GET /releases —— 与 `releases()` 同源，额外带出空集原因（`empty_reason`）。
   *
   * 后端在空列表且能归因时于响应顶层附加该字段；`request()` 默认只解包 `data`，
   * 会把同级的 `empty_reason` 丢掉，所以这里必须走 rawPayload 自己取。
   */
  releaseListing(filters: ReleaseFilters = {}): Promise<ReleaseListing> {
    return fetchReleaseListing(filters)
  },

  /** POST /releases/preview —— 只读发布计划预览 */
  previewRelease(payload: {
    app_id: string
    template_id: string
    version: string
    artifact_id?: string
    server_ids: string[]
  }): Promise<ReleasePreview> {
    return request<unknown>('/releases/preview', { method: 'POST', body: payload }).then((raw) => {
      const record = toRecord(raw) ?? {}
      return {
        app_id: toText(record.app_id) ?? '',
        app_slug: toText(record.app_slug) ?? '',
        version: toText(record.version) ?? '',
        provider: toText(record.provider) ?? 'builtin',
        deploy_mode: toText(record.deploy_mode) ?? 'release',
        servers: extractList(record.servers, ['servers']).map((item) => {
          const plan = toRecord(item) ?? {}
          const normalizeSteps = (value: unknown): PreviewStep[] =>
            extractList(value, ['steps']).map((stepRaw) => {
              const step = toRecord(stepRaw) ?? {}
              return {
                name: toText(step.name) ?? '',
                command: typeof step.command === 'string' ? step.command : '',
                timeout_s: toNumber(step.timeout_s),
                secret: toBool(step.secret),
                ignore_failure: toBool(step.ignore_failure),
              }
            })
          return {
            server_id: toText(plan.server_id) ?? '',
            server_name: toText(plan.server_name) ?? '',
            plan_root: toText(plan.plan_root),
            steps: normalizeSteps(plan.steps),
            rollback_steps: normalizeSteps(plan.rollback_steps),
            notes: extractList(plan.notes, ['notes']).map((note) => String(note)),
          }
        }),
      }
    })
  },

  /** GET /deploy/presets —— 内置部署预设 */
  listDeployPresets(): Promise<DeployPreset[]> {
    return request<unknown>('/deploy/presets').then((raw) =>
      extractList(raw, ['presets', 'items']).map((item) => {
        const preset = toRecord(item) ?? {}
        const template = toRecord(preset.template) ?? {}
        const defaults = toRecord(preset.defaults) ?? {}
        return {
          key: toText(preset.key) ?? '',
          name: toText(preset.name) ?? '',
          description: toText(preset.description) ?? '',
          template: {
            name: toText(template.name) ?? '',
            kind: toText(template.kind) ?? 'binary',
            content: typeof template.content === 'string' ? template.content : '',
          },
          hints: extractList(preset.hints, ['hints']).map((hint) => String(hint)),
          defaults: {
            deploy_mode: toText(defaults.deploy_mode) ?? undefined,
            keep_paths: toText(defaults.keep_paths) ?? undefined,
            healthcheck_path: toText(defaults.healthcheck_path) ?? undefined,
            provider: toText(defaults.provider) ?? undefined,
            site_type: toText(defaults.site_type) ?? undefined,
            site_port: toNumber(defaults.site_port) ?? undefined,
          },
        }
      }),
    )
  },

  createRelease(payload: CreateReleasePayload): Promise<CreateReleaseResponse> {
    return request<unknown>('/releases', { method: 'POST', body: payload }).then((raw) => {
      const record = toRecord(raw) ?? {}
      const releaseRaw = record.release ?? raw
      return {
        release: normalizeRelease(releaseRaw),
        runs: extractList(record.runs, ['runs']).map(normalizeReleaseRun),
      }
    })
  },

  /** GET /releases/{id} → {release, runs}；这里拍平成带 runs 的 Release */
  release(id: string): Promise<Release> {
    return request<unknown>(`/releases/${encodeURIComponent(id)}`).then((raw) => {
      const record = toRecord(raw) ?? {}
      const release = normalizeRelease(record.release ?? raw)
      const runs = extractList(record.runs, ['runs']).map(normalizeReleaseRun)
      return runs.length > 0 ? { ...release, runs } : release
    })
  },

  releaseRuns(id: string): Promise<ReleaseRun[]> {
    return request<unknown>(`/releases/${encodeURIComponent(id)}/runs`).then((raw) =>
      extractList(raw, ['runs', 'items']).map(normalizeReleaseRun),
    )
  },

  /** GET /releases/{id}/runs/{serverID}/logs?after_seq= —— 断点续读增量日志 */
  releaseLogs(
    id: string,
    serverId: string,
    afterSeq: number,
    limit?: number,
  ): Promise<ReleaseLogEntry[]> {
    const params = new URLSearchParams({ after_seq: String(afterSeq) })
    // 后端默认每页 1000 条并支持 limit：续读时显式给页大小，才能判断「还有没有下一页」。
    if (limit && limit > 0) params.set('limit', String(limit))
    return request<unknown>(
      `/releases/${encodeURIComponent(id)}/runs/${encodeURIComponent(serverId)}/logs?${params.toString()}`,
    ).then(normalizeReleaseLogs)
  },

  /** POST /releases/{id}/retry —— 只重跑 failed 的 run */
  retryRelease(id: string): Promise<CreateReleaseResponse> {
    return request<unknown>(`/releases/${encodeURIComponent(id)}/retry`, { method: 'POST' }).then(
      (raw) => {
        const record = toRecord(raw) ?? {}
        return {
          release: normalizeRelease(record.release ?? raw),
          runs: extractList(record.runs, ['runs']).map(normalizeReleaseRun),
        }
      },
    )
  },

  /** GET /apps/{appID}/rollback-targets —— 可回滚的成功版本 */
  rollbackTargets(appId: string, serverId?: string): Promise<RollbackTarget[]> {
    const suffix = serverId ? `?server_id=${encodeURIComponent(serverId)}` : ''
    return request<unknown>(`/apps/${encodeURIComponent(appId)}/rollback-targets${suffix}`).then(
      (raw) =>
        extractList(raw, ['targets', 'items']).map((item) => {
          const target = toRecord(item) ?? {}
          return {
            release_id: toText(target.release_id) ?? '',
            version: toText(target.version) ?? '',
            created_at: toNumber(target.created_at),
            finished_at: toNumber(target.finished_at),
            server_ids: toStringArray(target.server_ids),
          }
        }),
    )
  },

  /** POST /releases/{id}/rollback —— 回滚；带 target_release_id 回滚到指定版本 */
  rollbackRelease(
    id: string,
    payload?: { server_ids?: string[]; target_release_id?: string },
  ): Promise<unknown> {
    return request<unknown>(`/releases/${encodeURIComponent(id)}/rollback`, {
      method: 'POST',
      body: payload ?? {},
    })
  },

  /** POST /servers/{id}/diagnose —— 接管前体检 */
  diagnoseServer(
    serverId: string,
    payload: { kind: string; name: string; target_dir: string },
  ): Promise<DiagnoseResult> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/diagnose`, {
      method: 'POST',
      body: payload,
    }).then((raw) => {
      const record = toRecord(raw) ?? {}
      const recommendation = toRecord(record.recommendation) ?? {}
      return {
        server_id: toText(record.server_id) ?? serverId,
        name: toText(record.name) ?? payload.name,
        kind: toText(record.kind) ?? payload.kind,
        target_dir: toText(record.target_dir) ?? payload.target_dir,
        checks: extractList(record.checks, ['checks']).map((item) => {
          const check = toRecord(item) ?? {}
          return {
            id: toText(check.id) ?? '',
            title: toText(check.title) ?? '',
            status: toText(check.status) ?? 'warn',
            detail: toText(check.detail) ?? '',
          }
        }),
        recommendation: {
          deploy_mode: toText(recommendation.deploy_mode) ?? 'inplace',
          target_dir: toText(recommendation.target_dir) ?? payload.target_dir,
          restart_cmd: toText(recommendation.restart_cmd) ?? undefined,
          keep_paths: toText(recommendation.keep_paths) ?? undefined,
          healthcheck_port: toNumber(recommendation.healthcheck_port) ?? undefined,
          script: toText(recommendation.script) ?? undefined,
        },
      }
    })
  },

  /** POST /releases/{id}/cancel —— 取消仍在 pending/running 的 run */
  cancelRelease(id: string): Promise<unknown> {
    return request<unknown>(`/releases/${encodeURIComponent(id)}/cancel`, { method: 'POST' })
  },

  /* ---------------------- 备份与恢复（契约第 33 节） ---------------------- */

  backups(): Promise<BackupInfo[]> {
    return request<unknown>('/backups').then((raw) =>
      extractList(raw, ['backups', 'items']).map(normalizeBackupInfo),
    )
  },

  /** POST /backups → 201 + Info（在线备份，不阻塞写入过久） */
  createBackup(includeArtifacts: boolean): Promise<BackupInfo> {
    return request<unknown>('/backups', {
      method: 'POST',
      body: { include_artifacts: includeArtifacts },
    }).then(normalizeBackupInfo)
  },

  /** GET /backups/{name}/download —— 带鉴权下载，返回 Blob（前端再触发保存） */
  async downloadBackup(name: string): Promise<BackupDownload> {
    const token = getToken()
    const response = await fetch(`${API_PREFIX}/backups/${encodeURIComponent(name)}/download`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
    })
    if (!response.ok) {
      let message = t('s.0593', { '0': response.status })
      try {
        const payload = (await response.json()) as ErrorEnvelope
        if (payload?.error?.message) message = payload.error.message
      } catch {
        /* ignore */
      }
      if (response.status === 401) {
        clearToken()
        unauthorizedHandler?.()
      }
      throw new ApiError(response.status, 'download_failed', message)
    }
    const disposition = response.headers.get('Content-Disposition') ?? ''
    const match = /filename\*?=(?:UTF-8''|")?([^";]+)/i.exec(disposition)
    const filename = match ? decodeURIComponent(match[1].replace(/"/g, '')) : name
    return { blob: await response.blob(), filename }
  },

  /** POST /backups/{name}/verify → {ok, manifest}；失败为 400 + 可读原因 */
  verifyBackup(name: string): Promise<BackupVerifyResult> {
    return request<unknown>(`/backups/${encodeURIComponent(name)}/verify`, {
      method: 'POST',
    }).then(normalizeBackupVerifyResult)
  },

  deleteBackup(name: string): Promise<unknown> {
    return request<unknown>(`/backups/${encodeURIComponent(name)}`, { method: 'DELETE' })
  },

  /** POST /backups/restore（multipart 上传归档）→ 202 {restart_required:true} */
  restoreBackup(file: File): Promise<RestoreStagedResult> {
    const form = new FormData()
    form.append('file', file, file.name)
    return requestMultipart<unknown>('/backups/restore', form).then(normalizeRestoreStagedResult)
  },

  backupSettings(): Promise<BackupSettings> {
    return request<unknown>('/backup-settings').then(normalizeBackupSettings)
  },

  updateBackupSettings(payload: Partial<BackupSettings>): Promise<BackupSettings> {
    return request<unknown>('/backup-settings', { method: 'PATCH', body: payload }).then(
      normalizeBackupSettings,
    )
  },

  /**
   * GET /system/backup/restore-status → 暂存恢复状态（需 backup.restore 权限 + 全局范围）。
   * 任务 T-12：备份页挂载后每 5s 轮询一次；pending 由 true 变 false 即视为「恢复已完成」。
   */
  systemRestoreStatus(): Promise<SystemRestoreStatus> {
    return request<unknown>('/system/backup/restore-status').then(normalizeSystemRestoreStatus)
  },

  /* ---------------------- agent 升级（任务 T-14） ---------------------- */

  /**
   * POST /servers/{id}/agent-upgrade → 202 {server_id,ok,error?}（指令已排队，非升级成功）。
   * 权限 agent.upgrade + 服务器须在角色范围内；越界返回 404 + code=not_found。
   */
  agentUpgrade(serverId: string, payload: AgentUpgradePayload): Promise<AgentUpgradeResult> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/agent-upgrade`, {
      method: 'POST',
      body: payload,
    }).then(normalizeAgentUpgradeResult)
  },

  /**
   * POST /agents/upgrade（批量）→ 202 结果列表；请求体必须带 server_ids。
   * T-14 只用单台接口，这里保留给「批量升级 agent」场景。
   */
  batchAgentUpgrade(
    payload: AgentUpgradePayload & { server_ids: string[] },
  ): Promise<AgentUpgradeResult[]> {
    return request<unknown>('/agents/upgrade', { method: 'POST', body: payload }).then((raw) =>
      extractList(raw, ['results', 'items']).map(normalizeAgentUpgradeResult),
    )
  },

  /* ---------------------- 运维与协作：运维增强（契约第 36–45 节） ---------------------- */

  auditLogs(filters: AuditFilters = {}): Promise<Paged<AuditLogEntry>> {
    const params = new URLSearchParams()
    if (filters.actor) params.set('actor', filters.actor)
    if (filters.action) params.set('action', filters.action)
    if (filters.resource_type) params.set('resource_type', filters.resource_type)
    if (filters.from) params.set('from', String(filters.from))
    if (filters.to) params.set('to', String(filters.to))
    if (filters.limit) params.set('limit', String(filters.limit))
    if (filters.cursor) params.set('cursor', filters.cursor)
    const suffix = params.toString() ? `?${params.toString()}` : ''
    return requestPaged(`/audit-logs${suffix}`, normalizeAuditLog)
  },

  users(): Promise<ManagedUser[]> {
    return request<unknown>('/users').then((raw) =>
      extractList(raw, ['users', 'items']).map(normalizeManagedUser),
    )
  },

  createUser(payload: {
    username: string
    password: string
    role: string
    display_name?: string
    phone?: string
    notes?: string
  }): Promise<ManagedUser> {
    return request<unknown>('/users', { method: 'POST', body: payload }).then(normalizeManagedUser)
  },

  updateUser(
    id: string,
    payload: {
      role?: string
      disabled?: boolean
      password?: string
      display_name?: string
      phone?: string
      notes?: string
    },
  ): Promise<ManagedUser> {
    return request<unknown>(`/users/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeManagedUser)
  },

  deleteUser(id: string): Promise<unknown> {
    return request<unknown>(`/users/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  changeMyPassword(payload: { old_password: string; new_password: string }): Promise<unknown> {
    return request<unknown>('/users/me/password', { method: 'POST', body: payload })
  },

  updateMyProfile(payload: {
    display_name?: string
    phone?: string
    notes?: string
  }): Promise<User> {
    return request<unknown>('/users/me', { method: 'PATCH', body: payload }).then(normalizeUser)
  },

  apiTokens(): Promise<ApiToken[]> {
    return request<unknown>('/api-tokens').then((raw) =>
      extractList(raw, ['tokens', 'items']).map(normalizeApiToken),
    )
  },

  createApiToken(payload: {
    name: string
    role: UserRole
    expires_in?: string
  }): Promise<CreatedApiToken> {
    return request<unknown>('/api-tokens', { method: 'POST', body: payload }).then(normalizeApiToken)
  },

  deleteApiToken(id: string): Promise<unknown> {
    return request<unknown>(`/api-tokens/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  scheduledTasks(): Promise<ScheduledTask[]> {
    return request<unknown>('/scheduled-tasks').then((raw) =>
      extractList(raw, ['tasks', 'items']).map(normalizeScheduledTask),
    )
  },

  createScheduledTask(payload: ScheduledTaskPayload): Promise<ScheduledTask> {
    return request<unknown>('/scheduled-tasks', { method: 'POST', body: payload }).then(
      normalizeScheduledTask,
    )
  },

  updateScheduledTask(
    id: string,
    payload: Partial<ScheduledTaskPayload>,
  ): Promise<ScheduledTask> {
    return request<unknown>(`/scheduled-tasks/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: payload,
    }).then(normalizeScheduledTask)
  },

  deleteScheduledTask(id: string): Promise<unknown> {
    return request<unknown>(`/scheduled-tasks/${encodeURIComponent(id)}`, { method: 'DELETE' })
  },

  runScheduledTask(id: string): Promise<unknown> {
    return request<unknown>(`/scheduled-tasks/${encodeURIComponent(id)}/run`, { method: 'POST' })
  },

  scheduledTaskRuns(id: string, limit = 50): Promise<ScheduledTaskRun[]> {
    return request<unknown>(
      `/scheduled-tasks/${encodeURIComponent(id)}/runs?limit=${limit}`,
    ).then((raw) => extractList(raw, ['runs', 'items']).map(normalizeScheduledTaskRun))
  },

  importServers(payload: ImportServersPayload): Promise<ImportServersResult> {
    return request<unknown>('/servers/import', { method: 'POST', body: payload }).then((raw) => {
      const record = toRecord(raw) ?? {}
      return {
        total: toNumber(record.total) ?? 0,
        created: extractList(record.created, ['created']).map((item) => {
          const entry = toRecord(item) ?? {}
          return {
            host: toText(entry.host) ?? '',
            server_id: toText(entry.server_id ?? entry.id) ?? '',
          }
        }),
        failed: extractList(record.failed, ['failed']).map((item) => {
          const entry = toRecord(item) ?? {}
          return { host: toText(entry.host) ?? '', error: toText(entry.error) ?? t('s.0301') }
        }),
      }
    })
  },

  /** POST /servers/{id}/terminal-ticket —— 一次性 ticket（60s，避免 JWT 进 URL） */
  createTerminalTicket(serverId: string): Promise<TerminalTicket> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/terminal-ticket`, {
      method: 'POST',
    }).then((raw) => {
      const record = toRecord(raw) ?? {}
      return {
        ticket: toText(record.ticket) ?? '',
        expires_in: toNumber(record.expires_in) ?? 60,
      }
    })
  },

  listFiles(serverId: string, path: string): Promise<RemoteFileEntry[]> {
    const params = new URLSearchParams({ path })
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/files?${params.toString()}`,
    ).then((raw) =>
      extractList(raw, ['entries', 'items']).map((item) => {
        const entry = toRecord(item) ?? {}
        return {
          name: toText(entry.name) ?? '',
          is_dir: toBool(entry.is_dir),
          size: toNumber(entry.size) ?? 0,
          mod_time: toNumber(entry.mod_time),
          mode: toText(entry.mode),
        }
      }),
    )
  },

  async downloadServerFile(serverId: string, path: string): Promise<RemoteFileDownload> {
    const token = getToken()
    const params = new URLSearchParams({ path })
    const response = await fetch(
      `${API_PREFIX}/servers/${encodeURIComponent(serverId)}/files/download?${params.toString()}`,
      { headers: token ? { Authorization: `Bearer ${token}` } : {} },
    )
    if (!response.ok) {
      let message = t('s.0593', { '0': response.status })
      try {
        const payload = (await response.json()) as ErrorEnvelope
        if (payload?.error?.message) message = payload.error.message
      } catch {
        /* ignore */
      }
      if (response.status === 401) {
        clearToken()
        unauthorizedHandler?.()
      }
      throw new ApiError(response.status, 'download_failed', message)
    }
    const disposition = response.headers.get('Content-Disposition') ?? ''
    const match = /filename\*?=(?:UTF-8''|")?([^";]+)/i.exec(disposition)
    const filename = match
      ? decodeURIComponent(match[1].replace(/"/g, ''))
      : path.split('/').pop() || 'download'
    return { blob: await response.blob(), filename }
  },

  /** POST /servers/{id}/database/backup —— 目标机 mysqldump，返回 SQL 附件 */
  async backupServerDatabase(
    serverId: string,
    payload: { engine: 'mysql'; host: string; port: number; user: string; password: string; database: string },
  ): Promise<RemoteFileDownload> {
    const token = getToken()
    const response = await fetch(`${API_PREFIX}/servers/${encodeURIComponent(serverId)}/database/backup`, {
      method: 'POST',
      headers: {
        Accept: 'application/sql',
        'Content-Type': 'application/json',
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
      body: JSON.stringify(payload),
    })
    if (!response.ok) {
      let message = t('s.0593', { '0': response.status })
      try {
        const body = (await response.json()) as ErrorEnvelope
        if (body?.error?.message) message = body.error.message
      } catch {
        /* ignore */
      }
      if (response.status === 401) {
        clearToken()
        unauthorizedHandler?.()
      }
      throw new ApiError(response.status, 'database_backup_failed', message)
    }
    const disposition = response.headers.get('Content-Disposition') ?? ''
    const match = /filename\*?=(?:UTF-8''|")?([^";]+)/i.exec(disposition)
    const filename = match ? decodeURIComponent(match[1].replace(/"/g, '')) : 'database-backup.sql'
    return { blob: await response.blob(), filename }
  },

  uploadServerFile(
    serverId: string,
    path: string,
    file: File,
  ): Promise<{ ok: boolean; bytes: number }> {
    const form = new FormData()
    form.append('path', path)
    form.append('file', file, file.name)
    return requestMultipart<unknown>(
      `/servers/${encodeURIComponent(serverId)}/files/upload`,
      form,
    ).then((raw) => {
      const record = toRecord(raw) ?? {}
      return { ok: toBool(record.ok, true), bytes: toNumber(record.bytes) ?? file.size }
    })
  },

  deleteServerFile(serverId: string, path: string): Promise<unknown> {
    const params = new URLSearchParams({ path })
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/files?${params.toString()}`,
      { method: 'DELETE' },
    )
  },

  serverLogs(
    serverId: string,
    query: { path: string; lines?: number; grep?: string },
  ): Promise<ServerLogsResult> {
    const params = new URLSearchParams({ path: query.path })
    if (query.lines) params.set('lines', String(query.lines))
    if (query.grep) params.set('grep', query.grep)
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/logs?${params.toString()}`,
    ).then((raw) => {
      const record = toRecord(raw) ?? {}
      return {
        lines: extractList(raw, ['lines']).map((line) => String(line)),
        truncated: toBool(record.truncated),
        path: toText(record.path) ?? '',
      }
    })
  },

  serverProcesses(
    serverId: string,
    query: { sort?: string; limit?: number } = {},
  ): Promise<RemoteProcess[]> {
    const params = new URLSearchParams()
    if (query.sort) params.set('sort', query.sort)
    if (query.limit) params.set('limit', String(query.limit))
    const suffix = params.toString() ? `?${params.toString()}` : ''
    return request<unknown>(
      `/servers/${encodeURIComponent(serverId)}/processes${suffix}`,
    ).then((raw) =>
      extractList(raw, ['processes', 'items']).map((item) => {
        const entry = toRecord(item) ?? {}
        return {
          pid: toNumber(entry.pid) ?? 0,
          user: toText(entry.user),
          cpu_pct: toNumber(entry.cpu_pct),
          mem_pct: toNumber(entry.mem_pct),
          rss_kb: toNumber(entry.rss_kb),
          command: toText(entry.command) ?? '',
        }
      }),
    )
  },

  serverPorts(serverId: string): Promise<RemotePort[]> {
    return request<unknown>(`/servers/${encodeURIComponent(serverId)}/ports`).then((raw) =>
      extractList(raw, ['ports', 'items']).map((item) => {
        const entry = toRecord(item) ?? {}
        return {
          proto: toText(entry.proto) ?? '',
          local: toText(entry.local) ?? '',
          pid: toNumber(entry.pid),
          process: toText(entry.process),
        }
      }),
    )
  },
}
