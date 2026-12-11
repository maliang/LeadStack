import { computed, getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue'
import {
  api,
  type CreateReleasePayload,
  type Release,
  type ReleaseEmptyReason,
  type ReleaseStatus,
} from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { releaseIsActive } from '@/lib/deploy-domain'
import { t } from '@/i18n'
import type { DeployLoadState } from './useApps'
import { useLivePoll, type LivePollApi } from './useLivePoll'

/**
 * 发布单列表的数据 owner：拉取（默认一次性 limit 200 / 可选游标分页）+ 三态
 * + 发起发布 / 回滚 / 重试 / 中止 + 有未进终态的发布时自动轮询。
 * 所有写操作都走同一个 busy/error 通道，页面不再各自维护一套「提交中/失败」。
 *
 * 分页（IDE-34）：只有传了 `pageSize` 才启用。启用后 `releases` 是**已加载的累积列表**，
 * 翻页只追加、不重置；轮询刷新按已加载页数重读一遍，分页位置不跳回第 1 页
 * （否则翻到第 4 页的用户每 3 秒被打回顶部）。
 */

export interface ReleasesApi {
  releases: Ref<Release[]>
  state: Ref<DeployLoadState>
  error: Ref<string | null>
  loaded: Ref<boolean>
  refreshing: Ref<boolean>
  refresh: () => Promise<void>
  create: (payload: CreateReleasePayload) => Promise<Release | null>
  rollback: (releaseId: string, targetReleaseId: string) => Promise<boolean>
  retry: (releaseId: string) => Promise<boolean>
  cancel: (releaseId: string) => Promise<boolean>
  writeBusy: Ref<boolean>
  writeError: Ref<string | null>
  clearWriteError: () => void
  /** 是否还有发布在跑（= 正在自动轮询）。 */
  live: Ref<boolean>
  /** 自动刷新失败的信息；成功一轮后自动清空。 */
  pollError: Ref<string | null>
  /**
   * 空列表的归因（后端空集语义）：null = 无特殊语义，页面的默认空态文案适用；
   * `scope_empty` = 授权范围内没有任何服务器，`scope_no_match` = 范围里没有发布。
   * 只影响空态文案，不影响三态与轮询。
   */
  emptyReason: Ref<ReleaseEmptyReason | null>
  /** 立即补一轮（失败重试入口）。 */
  kick: () => void
  /** 后端说还有下一页（仅分页模式；未分页恒为 false）。 */
  hasMore: Ref<boolean>
  /** 「加载更多」进行中（只锁按钮，不影响首屏三态）。 */
  loadingMore: Ref<boolean>
  /** 「加载更多」失败：只报这一页，已加载的记录不清空。 */
  moreError: Ref<string | null>
  /** 按 `page.next_cursor` 追加下一页。 */
  loadMore: () => Promise<void>
  /** 已加载的页数（首屏 1 页）。 */
  pages: Ref<number>
}

export function useReleases(
  options: {
    enabled?: () => boolean
    /** 未分页模式下的一次性条数（保持既有调用方行为） */
    limit?: number
    /** > 0 时启用游标分页：首屏与每页条数 */
    pageSize?: number
    /** 服务端筛选（应用 / 状态 / 单台服务器）：变化后自动回到第 1 页 */
    filters?: () => { app_id?: string; status?: string; server_id?: string }
    pollIntervalMs?: number
  } = {},
): ReleasesApi {
  const enabled = options.enabled ?? (() => true)
  const pageSize = options.pageSize ?? 0
  const paged = pageSize > 0
  const filters = options.filters ?? ((): { app_id?: string; status?: string; server_id?: string } => ({}))
  const limit = options.limit ?? (paged ? pageSize : 200)
  const releases = ref<Release[]>([])
  const emptyReason = ref<ReleaseEmptyReason | null>(null)
  const state = ref<DeployLoadState>('idle')
  const error = ref<string | null>(null)
  const loaded = ref(false)
  const refreshing = ref(false)
  const writeBusy = ref(false)
  const writeError = ref<string | null>(null)
  const hasMore = ref(false)
  const loadingMore = ref(false)
  const moreError = ref<string | null>(null)
  const pages = ref(1)
  let nextCursor = ''
  let inflight: Promise<void> | null = null

  function fetchPage(cursor: string): ReturnType<typeof api.releaseListing> {
    // 首屏不传 cursor（也绝不传空串）：未分页的旧后端对 cursor 无感，形状仍是 {data:[...]}。
    const active = filters()
    return api.releaseListing({
      app_id: active.app_id || undefined,
      status: (active.status ?? '') as ReleaseStatus | '',
      // 单机过滤（服务器详情「发布」tab）：由后端 SQL 精确过滤，未传时行为不变。
      server_id: active.server_id || undefined,
      limit,
      ...(cursor ? { cursor } : {}),
    })
  }

  /** 分页模式：从头读 `count` 页并合并（刷新用，保证分页位置不跳回第 1 页）。 */
  async function readPages(count: number): Promise<void> {
    const merged: Release[] = []
    const seen = new Set<string>()
    let cursor = ''
    let more = false
    let read = 0
    for (let index = 0; index < count; index += 1) {
      const listing = await fetchPage(cursor)
      // 翻页途中新发布插入会让相邻页出现同一条：按 id 去重，宁可少一条也不重复渲染。
      for (const release of listing.releases) {
        if (seen.has(release.id)) continue
        seen.add(release.id)
        merged.push(release)
      }
      if (index === 0) emptyReason.value = listing.releases.length === 0 ? listing.emptyReason : null
      more = listing.page?.has_more ?? false
      cursor = listing.page?.next_cursor ?? ''
      read += 1
      if (!more || cursor === '') break
    }
    releases.value = merged
    hasMore.value = more
    nextCursor = cursor
    pages.value = Math.max(1, read)
  }

  async function load(keep = false): Promise<void> {
    if (!enabled()) return
    if (inflight) return inflight
    if (keep) refreshing.value = true
    else state.value = 'loading'
    error.value = null
    inflight = (async () => {
      try {
        if (paged) {
          await readPages(keep ? Math.max(1, pages.value) : 1)
        } else {
          const listing = await fetchPage('')
          releases.value = listing.releases
          // 只在列表为空时保留归因：有数据时它没有意义，留着会让下次渲染误用旧原因。
          emptyReason.value = listing.releases.length === 0 ? listing.emptyReason : null
          hasMore.value = false
        }
        state.value = 'ready'
        loaded.value = true
      } catch (caught) {
        const message = errorMessage(caught, t('common.error'))
        // 已有数据不清空：保留上一轮结果，错误交给轮询通道（pollError + 重试入口）。
        if (loaded.value) throw new Error(message)
        error.value = message
        state.value = 'error'
      } finally {
        refreshing.value = false
        inflight = null
      }
    })()
    return inflight
  }

  /** 手动刷新：失败不抛给模板，统一落到 pollError（下一步轮询成功会自动清掉）。 */
  async function refresh(): Promise<void> {
    try {
      await load(true)
      poll.pollError.value = null
    } catch (caught) {
      poll.pollError.value = errorMessage(caught, t('common.error'))
    }
  }

  /** 追加下一页：只发一次请求，失败只标记这一页（已加载记录保持可读）。 */
  async function loadMore(): Promise<void> {
    if (!paged || !hasMore.value || loadingMore.value || nextCursor === '') return
    loadingMore.value = true
    moreError.value = null
    try {
      const listing = await fetchPage(nextCursor)
      const seen = new Set(releases.value.map((release) => release.id))
      releases.value = releases.value.concat(listing.releases.filter((release) => !seen.has(release.id)))
      hasMore.value = listing.page?.has_more ?? false
      nextCursor = listing.page?.next_cursor ?? ''
      pages.value += 1
    } catch (caught) {
      moreError.value = errorMessage(caught, t('common.error'))
    } finally {
      loadingMore.value = false
    }
  }

  async function write<T>(action: () => Promise<T>): Promise<T | null> {
    writeBusy.value = true
    writeError.value = null
    try {
      const result = await action()
      // 写完立刻刷新一次；失败由轮询通道重试，不覆盖写操作的成败结论。
      await load(true).catch(() => undefined)
      return result
    } catch (caught) {
      writeError.value = errorMessage(caught, t('common.error'))
      return null
    } finally {
      writeBusy.value = false
    }
  }

  /** 只要列表里还有 pending/running 的发布就轮询；全部进终态后自动停表。 */
  const hasActive = computed(() => releases.value.some(releaseIsActive))
  const poll: LivePollApi = useLivePoll({
    active: () => enabled() && loaded.value && hasActive.value,
    tick: () => load(true),
    intervalMs: options.pollIntervalMs,
    errorMessageFor: (caught) => errorMessage(caught, t('common.error')),
  })

  if (enabled()) void load()
  const stop = watch(enabled, (allowed) => {
    if (allowed && !loaded.value) void load()
  })
  if (getCurrentScope()) onScopeDispose(() => stop())

  if (paged) {
    // 服务端筛选变化（应用 / 状态）：成员与顺序都由后端决定，必须回到第 1 页重读，
    // 否则会在旧游标上叠加新条件，出现「第 2 页空」这种假空页。
    const stopFilters = watch(
      () => [filters().app_id ?? '', filters().status ?? '', filters().server_id ?? ''].join('\u0000'),
      () => {
        pages.value = 1
        nextCursor = ''
        hasMore.value = false
        moreError.value = null
        emptyReason.value = null
        // 有在途请求时先等它收尾：`load` 会短路在 inflight 上，直接调用会让新筛选
        // 被丢掉，页面停在上一份结果（用户看到「点了筛选没反应」）。
        void (async () => {
          if (inflight) await inflight.catch(() => undefined)
          await refresh()
        })()
      },
    )
    if (getCurrentScope()) onScopeDispose(() => stopFilters())
  }

  return {
    releases,
    emptyReason,
    state,
    error,
    loaded,
    refreshing,
    refresh,
    create: (payload) => write(async () => (await api.createRelease(payload)).release),
    rollback: (releaseId, targetReleaseId) =>
      write(async () => {
        await api.rollbackRelease(releaseId, { target_release_id: targetReleaseId })
        return true
      }).then((result) => result === true),
    retry: (releaseId) =>
      write(async () => {
        await api.retryRelease(releaseId)
        return true
      }).then((result) => result === true),
    cancel: (releaseId) =>
      write(async () => {
        await api.cancelRelease(releaseId)
        return true
      }).then((result) => result === true),
    writeBusy,
    writeError,
    clearWriteError: () => {
      writeError.value = null
    },
    live: poll.running,
    pollError: poll.pollError,
    kick: poll.kick,
    hasMore,
    loadingMore,
    moreError,
    loadMore,
    pages,
  }
}
