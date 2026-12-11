<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import AppIcon from '@/components/AppIcon.vue'
import { useI18n } from '@/i18n'
import {
  api,
  type DatabaseBackupConfig,
  type DatabaseBackupFile,
  type DatabaseBackupRun,
  type DatabaseBackupRunFile,
  type PageInfo,
  type Server,
} from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { formatBytes, formatDateTime, formatDuration } from '@/lib/format'
import { pushToast } from '@/lib/toast'

/**
 * 数据库备份：一个配置可包含多个 MySQL/MariaDB 库；支持周期自动备份、保留份数、
 * 立即执行与下载历史 SQL。
 *
 * 每个配置卡片下另挂一块「执行历史」（`GET .../runs`，游标分页）。历史是**独立数据通道**：
 * 每块自己的加载/错误/翻页状态，历史接口失败只让该区块报错，配置编辑与「立即执行」
 * 照常可用（表单错误仍走组件顶部的 error 通道）。
 */
const props = defineProps<{
  server: Server
  canWrite: boolean
  /** 是否具备 server.read：缺失时只渲染说明、零请求 */
  canRead: boolean
}>()

const { t } = useI18n()
const configs = ref<DatabaseBackupConfig[]>([])
const files = ref<Record<string, DatabaseBackupFile[]>>({})
const loading = ref(false)
const error = ref<string | null>(null)
const notice = ref<string | null>(null)
const busy = ref(false)

const editingId = ref<string | null>(null)
const form = ref({
  databases: '',
  host: '127.0.0.1',
  port: '3306',
  username: 'root',
  password: '',
  interval: '24',
  retention: '7',
  enabled: true,
})

/** 历史首屏条数：与后端默认页大小一致，显式传 limit 才会拿到 {data,page}。 */
const RUN_PAGE_SIZE = 20

interface RunHistoryState {
  items: DatabaseBackupRun[]
  page: PageInfo | null
  loading: boolean
  error: string | null
  loadingMore: boolean
  moreError: string | null
}

const history = ref<Record<string, RunHistoryState>>({})
/** 未加载过的配置读到这里：只读占位，不在渲染期往 history 里写（避免渲染副作用）。 */
const EMPTY_HISTORY: RunHistoryState = {
  items: [],
  page: null,
  loading: false,
  error: null,
  loadingMore: false,
  moreError: null,
}
/** 失败原因超过单行时的展开状态（按 run id）。 */
const expandedReasons = ref(new Set<string>())
let loaded = false

const formTitle = () =>
  editingId.value ? t('server.database.editTitle') : t('server.database.createTitle')

async function load(): Promise<void> {
  if (!props.canRead) return
  loading.value = true
  error.value = null
  try {
    configs.value = await api.databaseBackupConfigs(props.server.id)
    const entries = await Promise.all(
      configs.value.map(async (cfg) => [cfg.id, await api.databaseBackupFiles(props.server.id, cfg.id)] as const),
    )
    files.value = Object.fromEntries(entries)
  } catch (caught) {
    error.value = errorMessage(caught, t('server.database.loadFailed'))
    return
  } finally {
    loading.value = false
  }
  loaded = true
  // 历史逐配置并行拉首屏；单块失败只落在自己的区块，不升级成整页错误。
  await Promise.all(configs.value.map((cfg) => loadHistory(cfg.id)))
}

/* ---------- 执行历史：每配置独立的加载 / 错误 / 翻页状态 ---------- */

function historyOf(configId: string): RunHistoryState {
  return history.value[configId] ?? EMPTY_HISTORY
}

function ensureHistory(configId: string): RunHistoryState {
  const existing = history.value[configId]
  if (existing) return existing
  history.value[configId] = {
    items: [],
    page: null,
    loading: false,
    error: null,
    loadingMore: false,
    moreError: null,
  }
  return history.value[configId]
}

async function loadHistory(configId: string): Promise<void> {
  if (!props.canRead) return
  const state = ensureHistory(configId)
  state.loading = true
  state.error = null
  state.moreError = null
  try {
    const paged = await api.databaseBackupRuns(props.server.id, configId, { limit: RUN_PAGE_SIZE })
    state.items = paged.items
    state.page = paged.page
  } catch (caught) {
    // 清空条目并只标记本区块：旧数据留着会让人以为"加载成功但没新记录"。
    state.items = []
    state.page = null
    state.error = errorMessage(caught, t('server.database.history.loadFailed'))
  } finally {
    state.loading = false
  }
}

function hasMore(state: RunHistoryState): boolean {
  return Boolean(state.page?.has_more && state.page?.next_cursor)
}

async function loadMoreRuns(configId: string): Promise<void> {
  const state = ensureHistory(configId)
  const cursor = state.page?.next_cursor
  if (!props.canRead || !cursor || state.loadingMore) return
  state.loadingMore = true
  state.moreError = null
  try {
    const paged = await api.databaseBackupRuns(props.server.id, configId, {
      limit: RUN_PAGE_SIZE,
      cursor,
    })
    // 偏移游标在并发写入（新记录插到头部）时可能回放同一行，按 id 去重兜底。
    const seen = new Set(state.items.map((item) => item.id))
    state.items = [...state.items, ...paged.items.filter((item) => !seen.has(item.id))]
    state.page = paged.page
  } catch (caught) {
    state.moreError = errorMessage(caught, t('server.database.history.loadMoreFailed'))
  } finally {
    state.loadingMore = false
  }
}

type RunVerdict = 'success' | 'failed' | 'running' | 'pruned' | 'unknown'

/**
 * 结果判定：`result` 是权威；「文件已清理」是成功执行 + 产物全部不在磁盘上的展示降级
 * （后端在读取时 stat 磁盘得出 `available`，所以清理与人工删除都会正确降级）。
 */
function runVerdict(run: DatabaseBackupRun): RunVerdict {
  if (run.result === 'running') return 'running'
  if (run.result === 'failed') return 'failed'
  if (run.result !== 'success') return 'unknown'
  if (run.files.length > 0 && run.files.every((file) => !file.available)) return 'pruned'
  return 'success'
}

function verdictKey(verdict: RunVerdict): string | null {
  return verdict === 'unknown' ? null : `server.database.history.result.${verdict}`
}

/** 结果徽标文案；后端将来新增的结果值原样展示，不套错标签。 */
function verdictLabel(run: DatabaseBackupRun): string {
  const key = verdictKey(runVerdict(run))
  return key ? t(key) : run.result || t('common.na')
}

function verdictClass(verdict: RunVerdict): string {
  if (verdict === 'failed') return 'ls-chip--danger'
  if (verdict === 'running') return 'ls-chip--warn'
  if (verdict === 'pruned' || verdict === 'unknown') return 'ls-chip--muted'
  return 'ls-chip--ok'
}

function triggerKey(trigger: string): string | null {
  if (trigger === 'manual') return 'server.database.history.trigger.manual'
  if (trigger === 'scheduled') return 'server.database.history.trigger.scheduled'
  return null
}

function triggerLabel(run: DatabaseBackupRun): string {
  const key = triggerKey(run.trigger)
  return key ? t(key) : run.trigger || t('common.na')
}

function durationText(run: DatabaseBackupRun): string {
  if (run.duration_ms === null) return t('common.na')
  return formatDuration(Math.round(run.duration_ms / 1000))
}

function runningFor(run: DatabaseBackupRun): string {
  const elapsed = Math.max(0, Date.now() - run.started_at)
  return t('server.database.history.runningFor', { duration: formatDuration(Math.round(elapsed / 1000)) })
}

function hasCleanedFile(run: DatabaseBackupRun): boolean {
  return run.files.some((file) => !file.available)
}

function isReasonExpanded(id: string): boolean {
  return expandedReasons.value.has(id)
}

function toggleReason(id: string): void {
  if (expandedReasons.value.has(id)) expandedReasons.value.delete(id)
  else expandedReasons.value.add(id)
}

/* ---------- 配置编辑 / 执行 / 下载（既有流程，行为不变） ---------- */

function resetForm(): void {
  editingId.value = null
  form.value = { databases: '', host: '127.0.0.1', port: '3306', username: 'root', password: '', interval: '24', retention: '7', enabled: true }
}

function edit(cfg: DatabaseBackupConfig): void {
  editingId.value = cfg.id
  form.value = {
    databases: cfg.databases.join(', '),
    host: cfg.host,
    port: String(cfg.port),
    username: cfg.username,
    password: '',
    interval: String(cfg.interval_hours),
    retention: String(cfg.retention),
    enabled: cfg.enabled,
  }
}

function databaseNames(): string[] {
  return [...new Set(form.value.databases.split(/[\s,;]+/).map((item) => item.trim()).filter(Boolean))]
}

async function save(): Promise<void> {
  if (!props.canWrite || busy.value) return
  const names = databaseNames()
  if (names.length === 0) {
    error.value = t('server.database.nameRequired')
    return
  }
  if (!editingId.value && form.value.password === '') {
    error.value = t('server.database.passwordRequired')
    return
  }
  busy.value = true
  error.value = null
  try {
    await api.saveDatabaseBackupConfig(props.server.id, {
      id: editingId.value ?? undefined,
      databases: names,
      host: form.value.host.trim(),
      port: Number(form.value.port),
      username: form.value.username.trim(),
      password: form.value.password || undefined,
      interval_hours: Number(form.value.interval),
      retention: Number(form.value.retention),
      enabled: form.value.enabled,
    })
    notice.value = t('server.database.saved')
    pushToast({ tone: 'success', title: notice.value })
    resetForm()
    await load()
  } catch (caught) {
    error.value = errorMessage(caught, t('server.database.failed'))
  } finally {
    busy.value = false
  }
}

async function remove(cfg: DatabaseBackupConfig): Promise<void> {
  if (!props.canWrite || busy.value) return
  busy.value = true
  error.value = null
  try {
    await api.deleteDatabaseBackupConfig(props.server.id, cfg.id)
    if (editingId.value === cfg.id) resetForm()
    delete history.value[cfg.id]
    await load()
  } catch (caught) {
    error.value = errorMessage(caught, t('server.database.failed'))
  } finally {
    busy.value = false
  }
}

async function runNow(cfg: DatabaseBackupConfig): Promise<void> {
  if (!props.canWrite || busy.value) return
  busy.value = true
  error.value = null
  try {
    const result = await api.runDatabaseBackupConfig(props.server.id, cfg.id)
    notice.value = t('server.database.done', { name: result.files.join(', '), size: '' })
    // 执行是同步的：重读配置/现存文件，历史也回到第一页（新记录在最上面）。
    await load()
  } catch (caught) {
    error.value = errorMessage(caught, t('server.database.failed'))
  } finally {
    busy.value = false
  }
}

async function downloadFile(cfg: DatabaseBackupConfig, name: string): Promise<void> {
  try {
    const result = await api.downloadDatabaseBackupFile(props.server.id, cfg.id, name)
    const url = URL.createObjectURL(result.blob)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = result.filename
    document.body.appendChild(anchor)
    anchor.click()
    anchor.remove()
    setTimeout(() => URL.revokeObjectURL(url), 10_000)
  } catch (caught) {
    error.value = errorMessage(caught, t('server.database.failed'))
  }
}

async function download(cfg: DatabaseBackupConfig, file: DatabaseBackupFile): Promise<void> {
  await downloadFile(cfg, file.name)
}

async function downloadRunFile(cfg: DatabaseBackupConfig, file: DatabaseBackupRunFile): Promise<void> {
  if (!file.available) return
  await downloadFile(cfg, file.name)
}

function historyAriaLabel(cfg: DatabaseBackupConfig): string {
  return t('server.database.history.ariaLabel', { config: cfg.databases.join(', ') })
}

onMounted(() => {
  void load()
})

// 权限可能在页面挂载后才到位（会话刷新）；到了再补一次首屏，权限撤掉则不再发请求。
watch(
  () => props.canRead,
  (allowed) => {
    if (allowed && !loaded) void load()
  },
)
</script>

<template>
  <section id="server-database-backup" class="ls-card" :aria-label="t('server.database.title')">
    <header class="ls-card__head">
      <div class="ls-card__heading">
        <h2 class="ls-card__title">
          <AppIcon name="archive" size="1rem" />
          {{ t('server.database.title') }}
        </h2>
        <p class="ls-card__subtitle">{{ t('server.database.hint', { host: server.host }) }}</p>
      </div>
    </header>

    <!-- 无 server.read：只给说明，不发任何请求（配置与历史都读不到）。 -->
    <div v-if="!canRead" class="ls-banner ls-banner--warning" role="status" data-testid="db-backup-no-read">
      <div class="ls-banner__body">
        <p class="ls-banner__title">{{ t('server.database.history.needReadTitle') }}</p>
        <p class="ls-banner__text">{{ t('server.database.history.needReadText') }}</p>
      </div>
    </div>

    <template v-else>
      <!-- 有读无写：历史与下载可用，配置编辑/执行只给权限说明。 -->
      <div v-if="!canWrite" class="ls-banner ls-banner--warning" role="status" data-testid="db-backup-readonly">
        <div class="ls-banner__body">
          <p class="ls-banner__title">{{ t('server.database.noPermission') }}</p>
          <p class="ls-banner__text">{{ t('server.database.history.readOnly') }}</p>
        </div>
      </div>

      <p v-if="error" class="ls-inline-error" role="alert">{{ error }}</p>
      <p v-if="notice" class="ls-ok-hint" role="status">{{ notice }}</p>
      <p v-if="loading" class="ls-field__hint">{{ t('common.loading') }}</p>

      <div v-if="canWrite" class="ls-adminpage__form">
        <h3 class="ls-card__title">{{ formTitle() }}</h3>
        <div class="ls-form__row">
          <label class="ls-field" for="db-backup-databases">
            <span class="ls-field__label">{{ t('server.database.databases') }}</span>
            <input id="db-backup-databases" v-model="form.databases" class="ls-input" type="text" :placeholder="t('server.database.databasesPlaceholder')" />
            <span class="ls-field__hint">{{ t('server.database.databasesHint') }}</span>
          </label>
          <label class="ls-field" for="db-backup-interval">
            <span class="ls-field__label">{{ t('server.database.interval') }}</span>
            <input id="db-backup-interval" v-model="form.interval" class="ls-input" type="number" min="1" max="720" />
            <span class="ls-field__hint">{{ t('server.database.intervalHint') }}</span>
          </label>
        </div>
        <div class="ls-form__row">
          <label class="ls-field" for="db-backup-host">
            <span class="ls-field__label">{{ t('server.database.host') }}</span>
            <input id="db-backup-host" v-model="form.host" class="ls-input" type="text" />
          </label>
          <label class="ls-field" for="db-backup-port">
            <span class="ls-field__label">{{ t('server.database.port') }}</span>
            <input id="db-backup-port" v-model="form.port" class="ls-input" type="number" min="1" max="65535" />
          </label>
        </div>
        <div class="ls-form__row">
          <label class="ls-field" for="db-backup-user">
            <span class="ls-field__label">{{ t('server.database.user') }}</span>
            <input id="db-backup-user" v-model="form.username" class="ls-input" type="text" autocomplete="username" />
          </label>
          <label class="ls-field" for="db-backup-password">
            <span class="ls-field__label">{{ t('server.database.password') }}</span>
            <input id="db-backup-password" v-model="form.password" class="ls-input" type="password" autocomplete="current-password" :placeholder="editingId ? t('server.database.passwordKeep') : ''" />
          </label>
        </div>
        <div class="ls-form__row">
          <label class="ls-field" for="db-backup-retention">
            <span class="ls-field__label">{{ t('server.database.retention') }}</span>
            <input id="db-backup-retention" v-model="form.retention" class="ls-input" type="number" min="1" max="365" />
          </label>
          <label class="ls-field ls-check">
            <input v-model="form.enabled" type="checkbox" />
            <span>{{ t('server.database.enabled') }}</span>
          </label>
        </div>
        <div class="ls-form__actions">
          <button id="db-backup-submit" class="ls-btn ls-btn--primary" type="button" :disabled="busy" :aria-busy="busy" @click="save">
            <span v-if="busy" class="ls-spinner" aria-hidden="true" />
            <AppIcon v-else name="archive" size="0.875rem" />
            {{ editingId ? t('common.save') : t('server.database.create') }}
          </button>
          <button v-if="editingId" class="ls-btn" type="button" @click="resetForm">{{ t('common.cancel') }}</button>
        </div>
      </div>

      <div v-if="configs.length > 0" class="ls-db-backups">
        <article v-for="cfg in configs" :key="cfg.id" class="ls-db-backup" :data-config-id="cfg.id">
          <header class="ls-db-backup__head">
            <strong>{{ cfg.databases.join(', ') }}</strong>
            <span class="ls-chip" :class="cfg.enabled ? 'ls-chip--ok' : 'ls-chip--muted'">
              {{ cfg.enabled ? t('server.database.enabledOn') : t('server.database.enabledOff') }}
            </span>
            <span class="ls-field__hint">{{ t('server.database.every', { hours: cfg.interval_hours, keep: cfg.retention }) }}</span>
            <span class="ls-db-backup__actions">
              <button class="ls-btn ls-btn--small" type="button" :disabled="busy || !canWrite" @click="runNow(cfg)">{{ t('server.database.run') }}</button>
              <button class="ls-btn ls-btn--small" type="button" :disabled="!canWrite" @click="edit(cfg)">{{ t('common.edit') }}</button>
              <button class="ls-btn ls-btn--small ls-btn--danger" type="button" :disabled="!canWrite" @click="remove(cfg)">{{ t('common.delete') }}</button>
            </span>
          </header>
          <p class="ls-field__hint">
            {{ t('server.database.lastRun', { time: cfg.last_run_at ? formatDateTime(cfg.last_run_at) : t('common.na'), next: cfg.next_run_at ? formatDateTime(cfg.next_run_at) : t('common.na') }) }}
          </p>
          <p v-if="cfg.last_error" class="ls-inline-error">{{ cfg.last_error }}</p>
          <ul v-if="files[cfg.id]?.length" class="ls-db-backup__files">
            <li v-for="file in files[cfg.id]" :key="file.name">
              <button class="ls-btn ls-btn--small" type="button" @click="download(cfg, file)">
                <AppIcon name="download" size="0.75rem" />
                {{ file.name }} · {{ formatBytes(file.size) }}
              </button>
            </li>
          </ul>

          <!-- 执行历史：独立区块，加载失败不影响上面的配置编辑与「立即执行」。 -->
          <section class="ls-dbhistory" :aria-label="historyAriaLabel(cfg)" :data-testid="`db-history-${cfg.id}`">
            <header class="ls-dbhistory__head">
              <div class="ls-dbhistory__heading">
                <h4 class="ls-dbhistory__title">{{ t('server.database.history.title') }}</h4>
                <p class="ls-field__hint">{{ t('server.database.history.hint') }}</p>
              </div>
            </header>

            <p v-if="historyOf(cfg.id).loading" class="ls-field__hint" role="status" :data-testid="`db-history-loading-${cfg.id}`">
              {{ t('common.loading') }}
            </p>

            <div
              v-else-if="historyOf(cfg.id).error"
              class="ls-notice ls-notice--error"
              role="alert"
              :data-testid="`db-history-error-${cfg.id}`"
            >
              <div class="ls-notice__body">
                <p class="ls-notice__title">{{ t('server.database.history.loadFailed') }}</p>
                <p class="ls-notice__text">{{ historyOf(cfg.id).error }}</p>
              </div>
              <button class="ls-btn ls-btn--small" type="button" @click="loadHistory(cfg.id)">
                {{ t('common.retry') }}
              </button>
            </div>

            <div
              v-else-if="historyOf(cfg.id).items.length === 0"
              class="ls-dbhistory__empty"
              role="status"
              :data-testid="`db-history-empty-${cfg.id}`"
            >
              <p class="ls-dbhistory__emptyTitle">{{ t('server.database.history.emptyTitle') }}</p>
              <p class="ls-field__hint">{{ t('server.database.history.emptyText') }}</p>
              <button v-if="canWrite" class="ls-btn ls-btn--small" type="button" :disabled="busy" @click="runNow(cfg)">
                {{ t('server.database.run') }}
              </button>
            </div>

            <template v-else>
              <div class="ls-dbhistory__scroll">
                <table class="ls-dbhistory__table">
                  <thead>
                    <tr>
                      <th scope="col">{{ t('server.database.history.col.trigger') }}</th>
                      <th scope="col">{{ t('server.database.history.col.startedAt') }}</th>
                      <th scope="col">{{ t('server.database.history.col.finishedAt') }}</th>
                      <th scope="col">{{ t('server.database.history.col.duration') }}</th>
                      <th scope="col">{{ t('server.database.history.col.result') }}</th>
                      <th scope="col">{{ t('server.database.history.col.file') }}</th>
                      <th scope="col">{{ t('server.database.history.col.size') }}</th>
                      <th scope="col">{{ t('server.database.history.col.reason') }}</th>
                    </tr>
                  </thead>
                  <tbody>
                    <tr
                      v-for="run in historyOf(cfg.id).items"
                      :key="run.id"
                      class="ls-dbhistory__row"
                      :data-testid="`db-run-${run.id}`"
                      :data-run-result="runVerdict(run)"
                    >
                      <td class="ls-dbhistory__cell" :data-label="t('server.database.history.col.trigger')">
                        <span class="ls-chip ls-chip--muted">{{ triggerLabel(run) }}</span>
                      </td>
                      <td class="ls-dbhistory__cell ls-dbhistory__time" :data-label="t('server.database.history.col.startedAt')">
                        {{ formatDateTime(run.started_at) }}
                      </td>
                      <td class="ls-dbhistory__cell ls-dbhistory__time" :data-label="t('server.database.history.col.finishedAt')">
                        {{ run.finished_at ? formatDateTime(run.finished_at) : t('common.na') }}
                      </td>
                      <td class="ls-dbhistory__cell" :data-label="t('server.database.history.col.duration')">
                        <span v-if="runVerdict(run) === 'running'" class="ls-dbhistory__running">
                          <span class="ls-spinner" aria-hidden="true" />
                          {{ runningFor(run) }}
                        </span>
                        <span v-else>{{ durationText(run) }}</span>
                      </td>
                      <td class="ls-dbhistory__cell" :data-label="t('server.database.history.col.result')">
                        <span class="ls-chip" :class="verdictClass(runVerdict(run))">
                          {{ verdictLabel(run) }}
                        </span>
                      </td>
                      <td class="ls-dbhistory__cell" :data-label="t('server.database.history.col.file')">
                        <ul v-if="run.files.length > 0" class="ls-dbhistory__files">
                          <li v-for="file in run.files" :key="file.name" class="ls-dbhistory__file">
                            <span class="ls-dbhistory__fileName">{{ file.name }}</span>
                            <button
                              v-if="file.available"
                              class="ls-btn ls-btn--small"
                              type="button"
                              :aria-label="`${t('server.database.history.download')} ${file.name}`"
                              @click="downloadRunFile(cfg, file)"
                            >
                              {{ t('server.database.history.download') }}
                            </button>
                            <template v-else>
                              <button
                                class="ls-btn ls-btn--small"
                                type="button"
                                disabled
                                aria-disabled="true"
                                :aria-label="t('server.database.history.downloadDisabled')"
                                :title="t('server.database.history.fileCleanedHint')"
                              >
                                {{ t('server.database.history.download') }}
                              </button>
                              <span class="ls-chip ls-chip--muted">{{ t('server.database.history.fileCleaned') }}</span>
                            </template>
                          </li>
                        </ul>
                        <span v-else class="ls-dbhistory__muted">{{ run.file_name || t('common.na') }}</span>
                        <p v-if="hasCleanedFile(run)" class="ls-field__hint ls-dbhistory__cleanedHint">
                          {{ t('server.database.history.fileCleanedHint') }}
                        </p>
                      </td>
                      <td class="ls-dbhistory__cell" :data-label="t('server.database.history.col.size')">
                        {{ run.size_bytes > 0 ? formatBytes(run.size_bytes) : t('common.na') }}
                      </td>
                      <td class="ls-dbhistory__cell ls-dbhistory__reasonCell" :data-label="t('server.database.history.col.reason')">
                        <template v-if="run.error">
                          <p
                            class="ls-dbhistory__reason"
                            :class="{ 'ls-dbhistory__reason--collapsed': !isReasonExpanded(run.id) }"
                          >
                            {{ run.error }}
                          </p>
                          <button
                            class="ls-btn ls-btn--small"
                            type="button"
                            :aria-expanded="isReasonExpanded(run.id)"
                            @click="toggleReason(run.id)"
                          >
                            {{ isReasonExpanded(run.id) ? t('server.database.history.reasonCollapse') : t('server.database.history.reasonExpand') }}
                          </button>
                        </template>
                        <span v-else class="ls-dbhistory__muted">{{ t('common.na') }}</span>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>

              <div v-if="hasMore(historyOf(cfg.id)) || historyOf(cfg.id).moreError" class="ls-adminpage__pager ls-dbhistory__pager">
                <p
                  v-if="historyOf(cfg.id).moreError"
                  class="ls-inline-error"
                  role="alert"
                  :data-testid="`db-history-more-error-${cfg.id}`"
                >
                  {{ historyOf(cfg.id).moreError }}
                  <button type="button" class="ls-btn ls-btn--small" @click="loadMoreRuns(cfg.id)">{{ t('common.retry') }}</button>
                </p>
                <button
                  v-if="hasMore(historyOf(cfg.id))"
                  type="button"
                  class="ls-btn ls-btn--small"
                  :disabled="historyOf(cfg.id).loadingMore"
                  :aria-busy="historyOf(cfg.id).loadingMore"
                  :data-testid="`db-history-load-more-${cfg.id}`"
                  @click="loadMoreRuns(cfg.id)"
                >
                  <span v-if="historyOf(cfg.id).loadingMore" class="ls-spinner" aria-hidden="true" />
                  {{ historyOf(cfg.id).loadingMore ? t('server.database.history.loadingMore') : t('server.database.history.loadMore') }}
                </button>
              </div>
            </template>
          </section>
        </article>
      </div>
    </template>
  </section>
</template>
