import type { CheckKind, CheckParams, CheckPreset, CheckPresetItem } from './api'

/**
 * 检测项预设的纯函数（IDE-54）。
 *
 * 预设清单由后端 `GET /checks/presets` 下发（IDE-32 契约），这里不持有清单副本、
 * 不发请求、不依赖 i18n：只负责「选中预设后表单该填什么」以及「哪些用户输入不能被覆盖」。
 *
 * 硬约束（issue 验收标准，设计稿 F7 与此冲突时以验收标准为准）：
 *   用户已经改过的目标 / 名称，再选预设时保留用户输入，只给行内提示。
 */

/** 表单里由预设影响的字段；间隔 / 启用不在其中。 */
export interface PresetFormDraft {
  name: string
  kind: CheckKind
  target: string
  minCount: string
}

/** 用户是否已经手动改过某个字段：改过就保留，预设不覆盖。 */
export interface PresetTouched {
  target: boolean
  name: boolean
}

export interface PresetApplyResult {
  /** 新表单值（未改动的部分取旧值） */
  draft: PresetFormDraft
  /** 预设给出的默认超时秒数（仍可改） */
  timeoutS: string
  /** 预设自带的参数（如 min_count），作为提交时的参数基底 */
  params: CheckParams
  /** 目标被用户改过而保留：给行内提示，不静默覆盖 */
  keptTarget: boolean
  /** 名称被用户改过而保留 */
  keptName: boolean
  /** 自定义应用：进程名必填，需要把焦点放到目标输入框 */
  requiresTarget: boolean
}

/** 已知预设 → i18n 文案键后缀；未知预设回落到后端下发的 name / note。 */
const KNOWN_PRESET_KEYS: Record<string, string> = {
  nginx: 'nginx',
  mysql: 'mysql',
  redis: 'redis',
  'custom-app': 'custom',
}

function knownSuffix(key: string): string | null {
  return KNOWN_PRESET_KEYS[key] ?? null
}

/** 预设标题的 i18n 键；未知预设返回 null，由调用方用后端 `name`。 */
export function presetLabelKey(key: string): string | null {
  const suffix = knownSuffix(key)
  return suffix ? `checks.preset.${suffix}` : null
}

/** 预设说明的 i18n 键；未知预设返回 null（用后端 `note`）。 */
export function presetHintKey(key: string): string | null {
  const suffix = knownSuffix(key)
  return suffix ? `checks.preset.hint.${suffix}` : null
}

/** 预设默认名称的 i18n 键；自定义应用没有默认名（返回 null，由用户填）。 */
export function presetDefaultNameKey(key: string): string | null {
  const suffix = knownSuffix(key)
  if (!suffix || suffix === 'custom') return null
  return `checks.preset.name.${suffix}`
}

/**
 * 预设的主检查项：第一条必须填的项（进程检测）。
 * 端口探测是可选项，不在这里自动选中——它需要单台服务器地址，由用户显式点击。
 */
export function presetPrimaryItem(preset: CheckPreset): CheckPresetItem | null {
  const required = preset.checks.filter((item) => !item.optional && !item.target_from_server)
  if (required.length > 0) return required[0]
  const optional = preset.checks.filter((item) => !item.optional)
  if (optional.length > 0) return optional[0]
  return preset.checks[0] ?? null
}

/** 「改用端口探测」可用的项：tcp 且端口由预设给出、地址由服务器数据拼。 */
export function presetPortProbeItems(preset: CheckPreset): CheckPresetItem[] {
  return preset.checks.filter(
    (item) => item.target_from_server && typeof item.port === 'number' && item.port > 0,
  )
}

/** 端口探测目标：`host:port`（主机地址来自服务器数据，预设不写死地址）。 */
export function portProbeTarget(host: string, port: number): string {
  const cleanHost = host.trim()
  if (cleanHost === '' || !Number.isInteger(port) || port <= 0) return ''
  return `${cleanHost}:${port}`
}

function asKind(value: string | undefined, fallback: CheckKind): CheckKind {
  if (
    value === 'tcp' ||
    value === 'http' ||
    value === 'ping' ||
    value === 'process' ||
    value === 'script'
  ) {
    return value
  }
  return fallback
}

function minCountText(params: CheckParams): string {
  const value = params.min_count
  return typeof value === 'number' && Number.isFinite(value) ? String(value) : ''
}

/**
 * 应用一个预设：填类型 / 目标 / 最小进程数 / 默认名称 / 超时与参数。
 *
 * 保留规则：
 * - 目标被用户改过且非空 → 保留用户值，`keptTarget=true`；
 * - 名称被用户改过且非空 → 保留用户值，`keptName=true`；
 * - 类型 / 超时 / 参数始终来自预设（这是预设的语义，用户可再改）。
 */
export function applyPreset(
  preset: CheckPreset,
  current: PresetFormDraft,
  touched: PresetTouched,
  defaultName: string,
): PresetApplyResult | null {
  const item = presetPrimaryItem(preset)
  if (!item) return null
  const kind = asKind(item.kind, 'process')
  const wantedTarget = item.target.trim()
  const keepTarget = touched.target && current.target.trim() !== ''
  const keepName = touched.name && current.name.trim() !== ''
  return {
    draft: {
      name: keepName ? current.name : defaultName,
      kind,
      target: keepTarget ? current.target : wantedTarget,
      minCount: kind === 'process' ? minCountText(item.params) : '',
    },
    timeoutS: String(item.timeout_s > 0 ? item.timeout_s : 5),
    params: { ...item.params },
    keptTarget: keepTarget,
    keptName: keepName,
    requiresTarget: item.requires_target,
  }
}

export interface PortProbeApplyResult {
  draft: PresetFormDraft
  timeoutS: string
  params: CheckParams
}

/**
 * 「改用端口探测」：切 tcp，目标 = 服务器地址 + 预设端口。
 * 地址未知时返回 null，调用方据此不渲染 / 不启用该入口。
 */
export function applyPortProbe(
  item: CheckPresetItem,
  host: string,
  current: PresetFormDraft,
): PortProbeApplyResult | null {
  const port = typeof item.port === 'number' ? item.port : 0
  const target = portProbeTarget(host, port)
  if (target === '') return null
  return {
    draft: {
      name: current.name,
      kind: 'tcp',
      target,
      minCount: '',
    },
    timeoutS: String(item.timeout_s > 0 ? item.timeout_s : 5),
    // 端口探测不需要进程参数
    params: {},
  }
}
