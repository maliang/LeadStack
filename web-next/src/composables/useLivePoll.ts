import { getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue'
import { t } from '@/i18n'
import { errorMessage } from '@/lib/errors'

/**
 * 轮询调度器：一个「什么时候该轮询」的判定 + 一次 tick，本组合式函数负责其余全部细节。
 *
 * 约定（发布列表 / 发布详情共用同一套语义，避免两处各写一遍定时器）：
 * - `active()` 为假时不排下一轮（发布全部进终态即自然停止）；
 * - 用 setTimeout 串行排队而不是 setInterval：上一轮没结束不会叠加下一轮；
 * - 页面不可见（`document.visibilityState === 'hidden'`）时暂停，切回前台立即补一轮；
 * - 失败不清空数据（由 tick 自己保留），只把错误记到 `pollError` 供页面出重试入口；
 * - 组件卸载时清定时器与监听，不留悬挂请求。
 */

export const LIVE_POLL_INTERVAL = 2500

export interface LivePollApi {
  /** 已排上下一轮（页面上可据此显示「自动刷新中」）。 */
  running: Ref<boolean>
  /** 最近一次轮询失败的信息；成功一轮后自动清空。 */
  pollError: Ref<string | null>
  /** 因页面不可见而暂停。 */
  paused: Ref<boolean>
  /** 立刻补一轮（重试入口 / 切回前台时用）。 */
  kick: () => void
  stop: () => void
}

export interface LivePollOptions {
  /** 该不该轮询：在 getter 里读响应式数据，本组合式函数会自动跟踪变化。 */
  active: () => boolean
  /** 一轮轮询；抛错会被转成 pollError，不会中断后续轮询。 */
  tick: () => Promise<void>
  intervalMs?: number
  /** 失败文案；默认走 common.error。 */
  errorMessageFor?: (caught: unknown) => string
}

export function useLivePoll(options: LivePollOptions): LivePollApi {
  const interval = options.intervalMs ?? LIVE_POLL_INTERVAL
  const running = ref(false)
  const pollError = ref<string | null>(null)
  const paused = ref(false)
  let timer: ReturnType<typeof setTimeout> | null = null
  /** 同一接口的并发请求不叠加：上一轮在飞时直接跳过这一轮。 */
  let inflight = false
  let stopped = false

  function clearTimer(): void {
    if (timer !== null) {
      clearTimeout(timer)
      timer = null
    }
  }

  function schedule(): void {
    clearTimer()
    if (stopped || paused.value || !options.active()) {
      running.value = false
      return
    }
    running.value = true
    timer = setTimeout(() => {
      timer = null
      void round()
    }, interval)
  }

  async function round(): Promise<void> {
    if (stopped) return
    if (paused.value || !options.active()) {
      running.value = false
      return
    }
    if (inflight) {
      // 上一轮还没回来：等它结束后自己排下一轮，这里不叠加。
      schedule()
      return
    }
    inflight = true
    try {
      await options.tick()
      pollError.value = null
    } catch (caught) {
      pollError.value = (options.errorMessageFor ?? ((error) => errorMessage(error, t('common.error'))))(caught)
    } finally {
      inflight = false
      schedule()
    }
  }

  function kick(): void {
    pollError.value = null
    void round()
  }

  function stop(): void {
    stopped = true
    clearTimer()
    running.value = false
  }

  function onVisibilityChange(): void {
    const hidden = typeof document !== 'undefined' && document.visibilityState === 'hidden'
    paused.value = hidden
    if (hidden) {
      clearTimer()
      running.value = false
      return
    }
    // 切回前台立刻补一次，不等下一个周期。
    if (options.active()) void round()
    else schedule()
  }

  if (typeof document !== 'undefined') {
    paused.value = document.visibilityState === 'hidden'
    document.addEventListener('visibilitychange', onVisibilityChange)
  }

  // active() 由假变真（新建发布、重试）时自动起表，由真变假（全部终态）时自动停表。
  const stopWatch = watch(
    () => options.active(),
    (on) => {
      if (on) schedule()
      else {
        clearTimer()
        running.value = false
      }
    },
  )
  if (options.active()) schedule()

  if (getCurrentScope()) {
    onScopeDispose(() => {
      stopWatch()
      if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', onVisibilityChange)
      stop()
    })
  }

  return { running, pollError, paused, kick, stop }
}
