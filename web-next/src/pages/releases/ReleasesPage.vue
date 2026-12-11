<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppSelect from '@/components/AppSelect.vue'
import { RouterLink, useRoute } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import ReleaseFormDialog from '@/components/deploy/ReleaseFormDialog.vue'
import ReleaseProgress from '@/components/deploy/ReleaseProgress.vue'
import ReleaseTargets from '@/components/deploy/ReleaseTargets.vue'
import { useApps } from '@/composables/useApps'
import { useCan } from '@/composables/useCan'
import { useLiveAnnouncer } from '@/composables/useLiveAnnouncer'
import { useReleases } from '@/composables/useReleases'
import { useI18n } from '@/i18n'
import { api, type DeployTemplate, type Release, type Server } from '@/lib/api'
import {
  buildAppNameMap,
  filterReleases,
  releaseAppLabel,
  releaseStatusLabelKey,
  releaseStatusTone,
  releaseTotalTargets,
  resolveReleaseProgress,
  resolveReleaseTargetsSummary,
} from '@/lib/deploy-domain'
import { errorMessage } from '@/lib/errors'
import { formatDateTime, formatRelativeTime } from '@/lib/format'

/**
 * 发布列表页：全量发布单 + 筛选 + 游标分页 + 发起发布（含计划预览）。
 *
 * 数据 owner：useReleases（已加载页 / 三态 / 创建 / 有发布在跑时的自动轮询）；
 * 应用下拉复用 useApps，模板与服务器列表只在打开「发起发布」弹窗时按需拉取。
 *
 * 筛选分两处，因为语义不同：
 * - 应用 / 状态 → **服务端**（`GET /releases?app_id=&status=`）。翻页必须带上同一条件，
 *   否则第 2 页是"另一份数据"，会出现「筛完翻页就空」的假空页；
 * - 关键词 → 客户端（后端没有全文检索），因此只能搜已加载的记录，页面上明确标注。
 */
const route = useRoute()
const { t } = useI18n()
const { can } = useCan()

const canRead = computed(() => can('deploy.read'))
const canWrite = computed(() => can('deploy.write'))

const keyword = ref('')
const statusFilter = ref('')
const appFilter = ref('')

const {
  releases,
  emptyReason,
  state,
  error,
  loaded,
  refreshing,
  refresh,
  create,
  writeBusy,
  writeError,
  clearWriteError,
  live,
  pollError,
  kick,
  hasMore,
  loadingMore,
  moreError,
  loadMore,
} = useReleases({
  enabled: () => canRead.value,
  pageSize: 20,
  filters: () => ({ app_id: appFilter.value, status: statusFilter.value }),
})
const { apps } = useApps({ enabled: () => canRead.value })
/** 列表接口只返回 app_id：复用应用下拉这一次请求建表，绝不按行再拉。 */
const appNames = computed(() => buildAppNameMap(apps.value))

const loading = computed(() => state.value === 'loading')

/**
 * 空态文案按后端的空集归因切换（GET /releases 的 empty_reason）。
 *
 * 默认文案是「还没有发布记录，去发一个」——对受限范围用户是错的引导：他可能连
 * 授权服务器都没有，既发不了也看不到，只会去反复检查权限配置。
 */
const emptyCopy = computed(() => {
  switch (emptyReason.value) {
    case 'scope_empty':
      return {
        title: 'releases.emptyScopeEmptyTitle',
        text: 'releases.emptyScopeEmptyText',
      }
    case 'scope_no_match':
      return {
        title: 'releases.emptyScopeNoMatchTitle',
        text: 'releases.emptyScopeNoMatchText',
      }
    default:
      return { title: 'releases.emptyTitle', text: 'releases.emptyDescription' }
  }
})
/** 范围为空时用户没有可发布目标，不展示「发起发布」按钮（避免点开才发现没服务器）。 */
const canCreateFromEmpty = computed(() => canWrite.value && emptyReason.value !== 'scope_empty')

/** 关键词搜索只在已加载的记录上做（后端无全文检索）；其余筛选由后端完成。 */
const visible = computed(() =>
  filterReleases(releases.value, { keyword: keyword.value, appNames: appNames.value }),
)

/** 状态变更播报：只播变化，不播首屏；最多念两条，避免刷屏。 */
const liveMessage = useLiveAnnouncer<{ id: string; status: string; label: string; version: string }>(
  () =>
    releases.value.map((release: Release) => ({
      id: release.id,
      status: release.status,
      label: releaseAppLabel(release, appNames.value),
      version: release.version,
    })),
  (changed) =>
    changed
      .slice(0, 2)
      .map((entry) =>
        t('live.announceStatus', {
          app: entry.label,
          version: entry.version,
          status: t(releaseStatusLabelKey(entry.status)),
        }),
      )
      .join(t('live.announceSeparator')),
)

/**
 * 目标服务器列的行内展开：列表接口只回前 3 台，全量在该次发布详情的 runs 里。
 * 展开是按需拉一次（按 id 缓存），不随列表预拉，也不影响首屏请求数。
 */
const expandedReleaseId = ref<string | null>(null)
const expandedDetail = ref<Release | null>(null)
const expandedState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const expandedError = ref<string | null>(null)
const detailCache = new Map<string, Release>()

async function toggleTargets(release: Release, force = false): Promise<void> {
  const id = release.id
  if (!force && expandedReleaseId.value === id) {
    expandedReleaseId.value = null
    expandedDetail.value = null
    expandedState.value = 'idle'
    return
  }
  expandedReleaseId.value = id
  expandedError.value = null
  const cached = detailCache.get(id)
  if (cached && !force) {
    expandedDetail.value = cached
    expandedState.value = 'ready'
    return
  }
  expandedDetail.value = cached ?? null
  expandedState.value = 'loading'
  try {
    const detail = await api.release(id)
    detailCache.set(id, detail)
    if (expandedReleaseId.value !== id) return
    expandedDetail.value = detail
    expandedState.value = 'ready'
  } catch (caught) {
    if (expandedReleaseId.value !== id) return
    expandedError.value = errorMessage(caught, t('release.targets.loadFailed'))
    expandedState.value = 'error'
  }
}

/** 目标台数与进度合计对不上时，展开态顶部要提醒（不默默渲染一份矛盾的数据）。 */
function targetsInconsistent(release: Release): boolean {
  const targets = resolveReleaseTargetsSummary(release)
  const progress = resolveReleaseProgress(release)
  if (!targets || !progress.counts) return false
  return targets.count > 0 && targets.count !== progress.counts.total
}

/** 进度来自 run 明细（旧后端没有 runs_summary）时，单元格里要标注来源，不能当成后端口径。 */
function progressFromRuns(release: Release): boolean {
  return resolveReleaseProgress(release).source === 'runs'
}

const dialogOpen = ref(false)
const templateOptions = ref<DeployTemplate[]>([])
const serverOptions = ref<Server[]>([])
const optionsError = ref<string | null>(null)
const optionsLoading = ref(false)
const optionsLoaded = ref(false)
const optionsFailed = ref(false)
const notice = ref('')

/** 发布选项加载（模板 + 服务器）。失败时让弹窗进入可重试的加载失败态。 */
async function loadDialogOptions(): Promise<void> {
  if (optionsLoading.value) return
  clearWriteError()
  optionsError.value = null
  optionsFailed.value = false
  optionsLoading.value = true
  try {
    const [templates, servers] = await Promise.all([api.templates(), api.servers()])
    templateOptions.value = templates
    serverOptions.value = servers
  } catch (caught) {
    optionsFailed.value = true
    optionsError.value = errorMessage(caught, t('apps.releaseForm.optionsFailed'))
  } finally {
    optionsLoading.value = false
    optionsLoaded.value = true
  }
}

async function openDialog(): Promise<void> {
  dialogOpen.value = true
  await loadDialogOptions()
}

async function submitRelease(payload: Parameters<typeof create>[0]): Promise<void> {
  const created = await create(payload)
  if (!created) return
  dialogOpen.value = false
  notice.value = t('apps.releaseForm.created', {
    app: releaseAppLabel(created, appNames.value),
    version: created.version,
  })
}

onMounted(() => {
  const preset = route.query.app
  if (typeof preset === 'string' && preset !== '' && canWrite.value) {
    appFilter.value = preset
    void openDialog()
  }
})

const statusOptions = [
  { value: '', key: 'common.all' },
  { value: 'pending', key: 'releases.status.pending' },
  { value: 'running', key: 'releases.status.running' },
  { value: 'success', key: 'releases.status.success' },
  { value: 'failed', key: 'releases.status.failed' },
  { value: 'canceled', key: 'releases.status.canceled' },
]

const filtersActive = computed(() => keyword.value !== '' || statusFilter.value !== '' || appFilter.value !== '')

/** 计数文案分三种：搜索中、还有下一页、已经到底。绝不把"已加载"说成"总共"。 */
const countLabel = computed(() => {
  if (keyword.value !== '') {
    return t('releases.searchCount', { shown: visible.value.length, count: releases.value.length })
  }
  if (hasMore.value) return t('releases.loadedCount', { count: releases.value.length })
  return t('releases.totalCount', { count: releases.value.length })
})

function resetFilters(): void {
  keyword.value = ''
  statusFilter.value = ''
  appFilter.value = ''
}
</script>

<template>
  <section class="ls-deploy" aria-labelledby="releases-title">
    <header class="ls-deploy__head">
      <div>
        <h1 id="releases-title" class="ls-deploy__title">{{ t('releases.title') }}</h1>
        <p class="ls-deploy__subtitle">{{ t('releases.description') }}</p>
      </div>
      <div class="ls-deploy__actions">
        <span v-if="live" class="ls-live" data-testid="releases-live">
          <span class="ls-live__dot" aria-hidden="true" />
          {{ t('live.updating') }}
        </span>
        <button id="releases-refresh" type="button" class="ls-btn" :disabled="loading || refreshing" @click="refresh">
          <AppIcon name="refresh" size="1rem" />
          {{ t('common.refresh') }}
        </button>
        <button v-if="canWrite" id="releases-new" type="button" class="ls-btn ls-btn--primary" @click="openDialog">
          <AppIcon name="play" size="1rem" />
          {{ t('releases.newRelease') }}
        </button>
      </div>
    </header>

    <div v-if="!canRead" class="ls-notice" role="status">
      <p class="ls-notice__title">{{ t('releases.noPermissionTitle') }}</p>
      <p class="ls-notice__text">{{ t('releases.noPermissionText') }}</p>
    </div>

    <div v-if="pollError" class="ls-notice ls-notice--error" role="alert" data-testid="releases-poll-error">
      <p class="ls-notice__title">{{ t('live.pollFailed') }}</p>
      <p class="ls-notice__text">{{ pollError }}</p>
      <button type="button" class="ls-notice__action" @click="kick">{{ t('common.retry') }}</button>
    </div>

    <p class="ls-visually-hidden" aria-live="polite" data-testid="releases-live-announcer">{{ liveMessage }}</p>

    <p v-if="notice" class="ls-ok-hint" role="status">{{ notice }}</p>

    <div class="ls-deploy__bar">
      <label class="ls-field ls-deploy__search" for="releases-search">
        <span class="ls-visually-hidden">{{ t('common.search') }}</span>
        <input
          id="releases-search"
          v-model="keyword"
          class="ls-input"
          type="search"
          :placeholder="t('releases.searchPlaceholder')"
          :aria-label="t('common.search')"
        />
      </label>
      <label class="ls-field ls-deploy__select" for="releases-status">
        <span class="ls-visually-hidden">{{ t('common.status') }}</span>
        <AppSelect id="releases-status" v-model="statusFilter" class="ls-input">
          <option v-for="option in statusOptions" :key="option.value" :value="option.value">
            {{ t(option.key) }}
          </option>
        </AppSelect>
      </label>
      <label class="ls-field ls-deploy__select" for="releases-app">
        <span class="ls-visually-hidden">{{ t('releases.app') }}</span>
        <AppSelect id="releases-app" v-model="appFilter" class="ls-input">
          <option value="">{{ t('releases.allApps') }}</option>
          <option v-for="app in apps" :key="app.id" :value="app.id">{{ app.name }}</option>
        </AppSelect>
      </label>
      <button v-if="filtersActive" id="releases-filter-reset" type="button" class="ls-btn ls-btn--small" @click="resetFilters">
        {{ t('releases.clearFilters') }}
      </button>
      <p class="ls-deploy__count" aria-live="polite" data-testid="releases-count">{{ countLabel }}</p>
    </div>

    <p v-if="keyword !== '' && hasMore" class="ls-deploy__muted" data-testid="releases-search-scope">
      {{ t('releases.searchScopeHint', { count: releases.length }) }}
    </p>

    <div v-if="loading && !loaded" class="ls-deploy__skeleton" aria-busy="true">
      <div v-for="n in 3" :key="n" class="ls-skeleton ls-deploy__skeleton-row" />
    </div>

    <div v-else-if="error && !loaded" class="ls-notice ls-notice--error" role="alert">
      <p class="ls-notice__title">{{ t('releases.loadFailed') }}</p>
      <p class="ls-notice__text">{{ error }}</p>
      <button type="button" class="ls-notice__action" @click="refresh">{{ t('common.retry') }}</button>
    </div>

    <div v-else-if="releases.length === 0" class="ls-empty">
      <p class="ls-empty__title">{{ t(emptyCopy.title) }}</p>
      <p class="ls-empty__text">{{ t(emptyCopy.text) }}</p>
      <button v-if="canCreateFromEmpty" type="button" class="ls-btn ls-btn--primary" @click="openDialog">
        {{ t('releases.newRelease') }}
      </button>
    </div>

    <div v-else-if="visible.length === 0" class="ls-empty">
      <p class="ls-empty__title">{{ t('releases.noMatchTitle') }}</p>
      <p class="ls-empty__text">{{ t('releases.noMatchText') }}</p>
      <button type="button" class="ls-btn" @click="resetFilters">{{ t('releases.clearFilters') }}</button>
    </div>

    <template v-else>
      <div class="ls-deploy__scroll">
        <table class="ls-deploy__table">
          <caption class="ls-visually-hidden">{{ t('releases.tableCaption') }}</caption>
          <thead>
            <tr>
              <th scope="col">{{ t('releases.app') }}</th>
              <th scope="col">{{ t('releases.version') }}</th>
              <th scope="col">{{ t('common.status') }}</th>
              <th scope="col">{{ t('releases.progress') }}</th>
              <th scope="col">{{ t('release.targets.label') }}</th>
              <th scope="col">{{ t('releases.createdAt') }}</th>
              <th scope="col" class="ls-deploy__actions-col">{{ t('common.actions') }}</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="release in visible" :key="release.id">
              <tr class="ls-deploy__row" :data-release-id="release.id">
                <td>
                  <RouterLink class="ls-deploy__name" :to="`/apps/${encodeURIComponent(release.app_id)}`">
                    {{ releaseAppLabel(release, appNames) }}
                  </RouterLink>
                </td>
                <td class="ls-deploy__mono">v{{ release.version }}</td>
                <td>
                  <span class="ls-badge" :class="`ls-badge--${releaseStatusTone(release.status)}`">
                    {{ t(releaseStatusLabelKey(release.status)) }}
                  </span>
                </td>
                <td class="ls-deploy__progress">
                  <!-- 四态 + 总数与发布详情、应用详情同组件同口径（不在这里自行折算） -->
                  <ReleaseProgress
                    variant="compact"
                    :release="release"
                    :app-label="releaseAppLabel(release, appNames)"
                    :version="release.version"
                    @retry="refresh"
                  >
                    <span
                      v-if="progressFromRuns(release)"
                      class="ls-badge ls-badge--muted"
                      :title="t('release.progress.sourceRunsHint')"
                    >
                      {{ t('release.progress.sourceRuns') }}
                    </span>
                    <span v-if="release.strategy === 'canary'" class="ls-badge ls-badge--muted">
                      {{ t('release.canaryBadge', { count: release.canary_count ?? 0, total: releaseTotalTargets(release) }) }}
                    </span>
                  </ReleaseProgress>
                </td>
                <td>
                  <ReleaseTargets
                    mode="cell"
                    :targets="resolveReleaseTargetsSummary(release)"
                    :expanded="expandedReleaseId === release.id"
                    :panel-id="`release-targets-${release.id}`"
                    :app-label="releaseAppLabel(release, appNames)"
                    :version="release.version"
                    @toggle="toggleTargets(release)"
                  />
                </td>
                <td>
                  <span :title="formatDateTime(release.created_at)">{{ formatRelativeTime(release.created_at) }}</span>
                </td>
                <td class="ls-deploy__actions-col">
                  <RouterLink class="ls-btn ls-btn--small" :to="`/releases/${encodeURIComponent(release.id)}`">
                    {{ t('common.details') }}
                  </RouterLink>
                </td>
              </tr>
              <tr
                v-if="expandedReleaseId === release.id"
                :id="`release-targets-${release.id}`"
                class="ls-deploy__row--targets"
              >
                <td colspan="7">
                  <ReleaseTargets
                    mode="panel"
                    :runs="expandedDetail?.runs ?? []"
                    :total="expandedDetail?.runs.length || (resolveReleaseTargetsSummary(release)?.count ?? 0)"
                    :loading="expandedState === 'loading'"
                    :failed="expandedState === 'error'"
                    :inconsistent="targetsInconsistent(release)"
                    :app-label="releaseAppLabel(release, appNames)"
                    :version="release.version"
                    @toggle="toggleTargets(release)"
                    @retry="toggleTargets(release, true)"
                  />
                  <p v-if="expandedError" class="ls-inline-error" role="alert">{{ expandedError }}</p>
                </td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>

      <div v-if="hasMore" class="ls-adminpage__pager">
        <p v-if="moreError" class="ls-inline-error" role="alert" data-testid="releases-more-error">
          {{ moreError }}
          <button type="button" class="ls-btn ls-btn--small" @click="loadMore">{{ t('common.retry') }}</button>
        </p>
        <button
          id="releases-load-more"
          type="button"
          class="ls-btn ls-btn--small"
          :disabled="loadingMore"
          :aria-busy="loadingMore"
          @click="loadMore"
        >
          <span v-if="loadingMore" class="ls-spinner" aria-hidden="true" />
          {{ loadingMore ? t('releases.loadingMore') : t('releases.loadMore') }}
        </button>
      </div>
    </template>

    <p v-if="optionsError" class="ls-inline-error" role="alert">{{ optionsError }}</p>

    <ReleaseFormDialog
      :open="dialogOpen"
      :apps="apps"
      :templates="templateOptions"
      :servers="serverOptions"
      :initial-app-id="typeof route.query.app === 'string' ? route.query.app : ''"
      :busy="writeBusy"
      :error="writeError"
      :options-loading="optionsLoading"
      :options-loaded="optionsLoaded"
      :options-failed="optionsFailed"
      @submit="submitRelease"
      @retry-options="loadDialogOptions"
      @close="dialogOpen = false"
    />
  </section>
</template>
