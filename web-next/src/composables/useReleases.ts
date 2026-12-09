import { computed, getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue'
import {
  api,
  type CreateReleasePayload,
  type Release,
  type ReleaseEmptyReason,
} from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { releaseIsActive } from '@/lib/deploy-domain'
import { t } from '@/i18n'
import type { DeployLoadState } from './useApps'
import { useLivePoll, type LivePollApi } from './useLivePoll'

/**
 * 发布单列表的数据 owner：拉取（limit 200）+ 三态 + 发起发布 / 回滚 / 重试 / 中止
 * + 有未进终态的发布时自动轮询。
 * 所有写操作都走同一个 busy/error 通道，页面不再各自维护一套「提交中/失败」。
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
}

export function useReleases(
  options: { enabled?: () => boolean; limit?: number; pollIntervalMs?: number } = {},
): ReleasesApi {
  const enabled = options.enabled ?? (() => true)
  const limit = options.limit ?? 200
  const releases = ref<Release[]>([])
  const emptyReason = ref<ReleaseEmptyReason | null>(null)
  const state = ref<DeployLoadState>('idle')
  const error = ref<string | null>(null)
  const loaded = ref(false)
  const refreshing = ref(false)
  const writeBusy = ref(false)
  const writeError = ref<string | null>(null)
  let inflight: Promise<void> | null = null

  async function load(keep = false): Promise<void> {
    if (!enabled()) return
    if (inflight) return inflight
    if (keep) refreshing.value = true
    else state.value = 'loading'
    error.value = null
    inflight = (async () => {
      try {
        const listing = await api.releaseListing({ limit })
        releases.value = listing.releases
        // 只在列表为空时保留归因：有数据时它没有意义，留着会让下次渲染误用旧原因。
        emptyReason.value = listing.releases.length === 0 ? listing.emptyReason : null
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
  }
}
