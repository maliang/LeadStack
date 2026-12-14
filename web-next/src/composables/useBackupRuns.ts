import { getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue'
import { api, type DatabaseBackupRun } from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { t } from '@/i18n'

/**
 * 一个备份配置的执行历史（游标分页：首屏 20 条 + 追加式「加载更多」）。
 *
 * 历史是只读旁路：任何失败都只落到本区的 `error` / `moreError`，
 * 既不清空已加载条目，也不影响配置列表与「立即执行」的结论（错误通道分离）。
 * `server_id` / `config_id` 换成另一条时从头重读，避免旧配置的历史串到新配置上。
 */
export interface BackupRunsApi {
  runs: Ref<DatabaseBackupRun[]>
  /** 首屏加载中（只影响本区，不做整页骨架）。 */
  loading: Ref<boolean>
  /** 首屏是否成功读过一次（区分「空」与「还没读」）。 */
  loaded: Ref<boolean>
  error: Ref<string | null>
  hasMore: Ref<boolean>
  loadingMore: Ref<boolean>
  moreError: Ref<string | null>
  load: () => Promise<void>
  loadMore: () => Promise<void>
}

export function useBackupRuns(options: {
  serverId: () => string
  configId: () => string
  canRead: () => boolean
  pageSize?: number
}): BackupRunsApi {
  const pageSize = options.pageSize ?? 20
  const runs = ref<DatabaseBackupRun[]>([])
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref<string | null>(null)
  const hasMore = ref(false)
  const loadingMore = ref(false)
  const moreError = ref<string | null>(null)
  /** 下一页游标；空串 = 没有下一页（也绝不把空串当 cursor 发出去）。 */
  let cursor = ''
  /** 请求代次：配置切换/重试时丢弃在途响应，避免旧结果覆盖新状态。 */
  let seq = 0

  async function load(): Promise<void> {
    if (!options.canRead()) return
    const mine = (seq += 1)
    loading.value = true
    error.value = null
    moreError.value = null
    try {
      const page = await api.databaseBackupRuns(options.serverId(), options.configId(), { limit: pageSize })
      if (mine !== seq) return
      runs.value = page.items
      cursor = page.page?.next_cursor ?? ''
      hasMore.value = Boolean(page.page?.has_more) && cursor !== ''
      loaded.value = true
    } catch (caught) {
      if (mine !== seq) return
      // 失败保留已加载条目：用户还能看到上一轮的历史，只是多了一条错误提示。
      error.value = errorMessage(caught, t('server.database.history.loadFailed'))
    } finally {
      if (mine === seq) loading.value = false
    }
  }

  /** 追加下一页：只发一次请求；按 id 去重，翻页途中新写入也不会渲染重复行。 */
  async function loadMore(): Promise<void> {
    if (!options.canRead() || !hasMore.value || loadingMore.value || cursor === '') return
    loadingMore.value = true
    moreError.value = null
    try {
      const page = await api.databaseBackupRuns(options.serverId(), options.configId(), {
        limit: pageSize,
        cursor,
      })
      const seen = new Set(runs.value.map((run) => run.id))
      runs.value = runs.value.concat(page.items.filter((run) => !seen.has(run.id)))
      cursor = page.page?.next_cursor ?? ''
      hasMore.value = Boolean(page.page?.has_more) && cursor !== ''
    } catch (caught) {
      // 游标不丢：重试时从同一位置继续，不会跳过一页。
      moreError.value = errorMessage(caught, t('server.database.history.loadMoreFailed'))
    } finally {
      loadingMore.value = false
    }
  }

  if (options.canRead()) void load()
  const stop = watch(
    () => `${options.serverId()}\u0000${options.configId()}\u0000${options.canRead() ? '1' : '0'}`,
    (next) => {
      if (next.endsWith('\u00000')) return
      cursor = ''
      hasMore.value = false
      void load()
    },
  )
  if (getCurrentScope()) onScopeDispose(() => stop())

  return { runs, loading, loaded, error, hasMore, loadingMore, moreError, load, loadMore }
}
