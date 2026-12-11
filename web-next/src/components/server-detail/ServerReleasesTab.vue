<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import AppIcon from '@/components/AppIcon.vue'
import ReleaseProgress from '@/components/deploy/ReleaseProgress.vue'
import { useReleases } from '@/composables/useReleases'
import { useI18n } from '@/i18n'
import { api, type Release } from '@/lib/api'
import { formatDateTime, formatRelativeTime } from '@/lib/format'
import {
  releaseAppLabel,
  releaseStatusLabelKey,
  releaseStatusTone,
  serverRunFromTargets,
  serverRunNeedsLookup,
  type ServerRunStatus,
} from '@/lib/deploy-domain'

/**
 * 服务器详情「发布」tab：这台机器参与过的发布（按时间倒序）。
 *
 * 数据由本组件自己持有（`useReleases` + 服务端 `?server_id=` 过滤），
 * 不挂进页面的主数据加载流程：tab 不打开就不发请求，切走即停。
 *
 * 三态与"本机状态"的取法：
 * - 列表接口只回前 3 台目标（`targets`），本机在摘要里就直接读；
 * - 本机被摘要截掉（`target_count > 3`）时，按需为**该行**补一次
 *   `GET /releases/{id}/runs`（串行、按 id 缓存、卸载即停），绝不按行预拉；
 * - `targets` 缺失（旧后端）时不补请求，本机状态给「—」+ 说明，
 *   等后端升级后自动恢复，避免一页 20 行变成 20 个额外请求。
 */
const props = defineProps<{
  /** 当前服务器 ID（来自路由参数，由页面传入） */
  serverId: string
  /** 是否具备 deploy.read：缺失时只渲染说明、零请求（与 logs tab 同模式） */
  canRead: boolean
}>()

const { t } = useI18n()

const {
  releases,
  state,
  error,
  refresh,
  refreshing,
  emptyReason,
  pollError,
  kick,
  hasMore,
  loadingMore,
  moreError,
  loadMore,
} = useReleases({
  enabled: () => props.canRead,
  pageSize: 20,
  filters: () => ({ server_id: props.serverId }),
})

const loading = computed(() => state.value === 'loading')
const failed = computed(() => state.value === 'error')

/**
 * 空态文案按后端 `empty_reason` 切换。
 *
 * 带 `server_id` 时后端不归因（范围外与"确实没发布"逐字节一致，防泄露），
 * 唯一还会出现的是 `scope_empty`：账号一台服务器都没授权，那台机器的事实与
 * 用户无关，说明"授权范围内暂无发布"才是对的引导。
 */
const emptyCopy = computed(() =>
  emptyReason.value === 'scope_empty'
    ? { title: 'server.releases.emptyScopeTitle', text: 'server.releases.emptyScopeText' }
    : { title: 'server.releases.emptyTitle', text: 'server.releases.emptyText' },
)

const countLabel = computed(() =>
  hasMore.value
    ? t('releases.loadedCount', { count: releases.value.length })
    : t('releases.totalCount', { count: releases.value.length }),
)

/* 本机状态：摘要优先，缺失时按需补一次 run 明细 ---------------------- */

const runCache = ref(new Map<string, ServerRunStatus | null>())
/** 已经查过（含查不到）的行：不再重复请求，也不再显示加载态。 */
const attempted = ref(new Set<string>())
const pending = new Set<string>()
const queue: string[] = []
let draining = false
let disposed = false

/** 拿到「本机这一次」的 run 状态；拿不到返回 null（界面给「—」）。 */
function runStatus(release: Release): ServerRunStatus | null {
  return serverRunFromTargets(release, props.serverId) ?? runCache.value.get(release.id) ?? null
}

/** 该行是否正在补查（用于骨架行，不用"未知"误导用户）。 */
function runPending(release: Release): boolean {
  if (runStatus(release) !== null) return false
  if (attempted.value.has(release.id)) return false
  return pending.has(release.id) || serverRunNeedsLookup(release, props.serverId)
}

/**
 * 串行补查：一次只发一个请求，避免一页 20 行同时打后端。
 * 组件卸载（切 tab / 换服务器）后停止排空，不再写回状态。
 */
async function drain(): Promise<void> {
  if (draining) return
  draining = true
  try {
    while (queue.length > 0 && !disposed) {
      const id = queue.shift() as string
      try {
        const runs = await api.releaseRuns(id)
        if (disposed) return
        const run = runs.find((item) => item.server_id === props.serverId) ?? null
        runCache.value.set(id, run ? { status: run.status, failedStep: run.failed_step } : null)
      } catch {
        if (disposed) return
        // 单行补查失败不升级成整页错误：该行给「—」，其余行照常可读。
        runCache.value.set(id, null)
      } finally {
        pending.delete(id)
        attempted.value.add(id)
      }
    }
  } finally {
    draining = false
  }
}

function ensureRunStatuses(): void {
  for (const release of releases.value) {
    if (attempted.value.has(release.id) || pending.has(release.id)) continue
    if (runStatus(release) !== null) continue
    if (!serverRunNeedsLookup(release, props.serverId)) continue
    pending.add(release.id)
    queue.push(release.id)
  }
  void drain()
}

watch(releases, ensureRunStatuses, { immediate: true })

// 换服务器时清空：组件通常随 tab 卸载，这里只是兜底（避免旧机器的状态串到新机器）。
watch(
  () => props.serverId,
  () => {
    runCache.value = new Map()
    attempted.value = new Set()
    pending.clear()
    queue.length = 0
  },
)

onBeforeUnmount(() => {
  disposed = true
  queue.length = 0
})

/** 失败步骤摘要：只在真有失败步骤时展示，没有就不占位。 */
function failedStepText(run: ServerRunStatus | null): string {
  return run?.failedStep ? t('server.releases.failedStep', { step: run.failedStep }) : ''
}

function statusTitle(release: Release): string {
  const run = runStatus(release)
  if (run) return failedStepText(run) || t(releaseStatusLabelKey(run.status))
  return t('server.releases.thisServerUnknown')
}
</script>

<template>
  <section class="ls-card" :aria-label="t('server.releases.title')" data-testid="server-releases-tab">
    <header class="ls-card__head">
      <div class="ls-card__heading">
        <h2 class="ls-card__title">
          <AppIcon name="clock" size="1rem" />
          {{ t('server.releases.title') }}
        </h2>
        <p class="ls-card__subtitle">{{ t('server.releases.hint') }}</p>
      </div>
      <div v-if="canRead" class="ls-card__actions">
        <span class="ls-adminpage__pager-info" data-testid="server-releases-count">{{ countLabel }}</span>
        <button
          class="ls-btn ls-btn--small"
          type="button"
          :disabled="refreshing || loading"
          @click="refresh()"
        >
          <AppIcon name="refresh" size="0.875rem" />
          {{ t('common.refresh') }}
        </button>
      </div>
    </header>

    <!-- 无 deploy.read：只给说明，不挂载数据层（useReleases 的 enabled 为 false，零请求）。 -->
    <div v-if="!canRead" class="ls-banner ls-banner--warning" role="status" data-testid="server-releases-no-permission">
      <div class="ls-banner__body">
        <p class="ls-banner__title">{{ t('server.releases.noPermissionTitle') }}</p>
        <p class="ls-banner__text">{{ t('server.releases.noPermissionText') }}</p>
      </div>
    </div>

    <div v-else-if="loading" class="ls-srvrel__skeleton" role="status" :aria-label="t('common.loading')">
      <span v-for="index in 4" :key="index" class="ls-skeleton ls-srvrel__skeletonRow" />
    </div>

    <div v-else-if="failed" class="ls-notice ls-notice--error" role="alert" data-testid="server-releases-error">
      <div class="ls-notice__body">
        <p class="ls-notice__title">{{ t('server.releases.loadFailed') }}</p>
        <p class="ls-notice__text">{{ error }}</p>
      </div>
      <button class="ls-btn ls-btn--small" type="button" @click="refresh()">
        {{ t('common.retry') }}
      </button>
    </div>

    <div v-else-if="releases.length === 0" class="ls-empty" role="status" data-testid="server-releases-empty">
      <AppIcon name="play" size="1.25rem" />
      <p class="ls-empty__title">{{ t(emptyCopy.title) }}</p>
      <p class="ls-empty__text">{{ t(emptyCopy.text) }}</p>
    </div>

    <template v-else>
      <p v-if="pollError" class="ls-inline-error" role="alert" data-testid="server-releases-poll-error">
        {{ pollError }}
        <button type="button" class="ls-btn ls-btn--small" @click="kick()">{{ t('common.retry') }}</button>
      </p>

      <div class="ls-deploy__scroll">
        <table class="ls-deploy__table" data-testid="server-releases-table">
          <thead>
            <tr>
              <th scope="col">{{ t('server.releases.col.app') }}</th>
              <th scope="col">{{ t('server.releases.col.version') }}</th>
              <th scope="col">{{ t('server.releases.col.thisServer') }}</th>
              <th scope="col">{{ t('server.releases.col.progress') }}</th>
              <th scope="col">{{ t('server.releases.col.time') }}</th>
              <th scope="col" class="ls-deploy__actions-col">{{ t('common.actions') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="release in releases"
              :key="release.id"
              class="ls-deploy__row"
              data-testid="server-release-row"
              :data-release-id="release.id"
            >
              <td>
                <RouterLink
                  v-if="release.app_id"
                  class="ls-deploy__name"
                  :to="`/apps/${encodeURIComponent(release.app_id)}`"
                  :title="releaseAppLabel(release)"
                >
                  {{ releaseAppLabel(release) }}
                </RouterLink>
                <span v-else class="ls-deploy__muted">{{ t('common.na') }}</span>
              </td>
              <td class="ls-srvrel__version">{{ release.version }}</td>
              <td data-testid="server-release-status">
                <span v-if="runPending(release)" class="ls-skeleton ls-srvrel__statusSkeleton" aria-hidden="true" />
                <template v-else-if="runStatus(release)">
                  <span
                    class="ls-srv-status"
                    :class="`ls-srv-status--${releaseStatusTone(runStatus(release)?.status)}`"
                    :title="statusTitle(release)"
                  >
                    <span class="ls-srv-status__dot" aria-hidden="true" />
                    {{ t(releaseStatusLabelKey(runStatus(release)?.status)) }}
                  </span>
                  <span v-if="failedStepText(runStatus(release))" class="ls-srvrel__failedStep">
                    {{ failedStepText(runStatus(release)) }}
                  </span>
                </template>
                <span v-else class="ls-deploy__muted" :title="t('server.releases.thisServerUnknown')">
                  {{ t('common.na') }}
                </span>
              </td>
              <td>
                <ReleaseProgress :release="release" />
              </td>
              <td>
                <span :title="formatDateTime(release.created_at)">{{ formatRelativeTime(release.created_at) }}</span>
              </td>
              <td class="ls-deploy__actions-col">
                <RouterLink
                  class="ls-btn ls-btn--small"
                  :to="`/releases/${encodeURIComponent(release.id)}`"
                  :data-testid="`server-release-link-${release.id}`"
                >
                  {{ t('common.details') }}
                </RouterLink>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div v-if="hasMore || moreError" class="ls-adminpage__pager">
        <p v-if="moreError" class="ls-inline-error" role="alert" data-testid="server-releases-more-error">
          {{ moreError }}
          <button type="button" class="ls-btn ls-btn--small" @click="loadMore()">{{ t('common.retry') }}</button>
        </p>
        <button
          v-if="hasMore"
          id="server-releases-load-more"
          type="button"
          class="ls-btn ls-btn--small"
          :disabled="loadingMore"
          :aria-busy="loadingMore"
          data-testid="server-releases-load-more"
          @click="loadMore()"
        >
          <span v-if="loadingMore" class="ls-spinner" aria-hidden="true" />
          {{ loadingMore ? t('releases.loadingMore') : t('releases.loadMore') }}
        </button>
      </div>
    </template>
  </section>
</template>

<style scoped>
.ls-srvrel__version {
  font-family: var(--ls-font-mono);
  font-variant-numeric: tabular-nums;
}

/* 失败步骤是「本机状态」的补充，不与状态徽标抢视线。 */
.ls-srvrel__failedStep {
  display: block;
  margin-top: 2px;
  color: var(--ls-text-subtle);
  font-size: var(--ls-text-2xs);
  overflow-wrap: anywhere;
}

.ls-srvrel__skeleton {
  display: flex;
  flex-direction: column;
  gap: var(--ls-space-2);
}

.ls-srvrel__skeletonRow {
  display: block;
  height: 2rem;
  border-radius: var(--ls-radius-sm);
}

.ls-srvrel__statusSkeleton {
  display: inline-block;
  width: 4.5rem;
  height: 1.25rem;
  border-radius: var(--ls-radius-sm);
}
</style>
