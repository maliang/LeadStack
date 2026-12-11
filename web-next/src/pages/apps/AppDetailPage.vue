<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import AppFormDialog from '@/components/deploy/AppFormDialog.vue'
import QuickReleaseDialog from '@/components/deploy/QuickReleaseDialog.vue'
import ReleaseProgress from '@/components/deploy/ReleaseProgress.vue'
import ReleaseTargets from '@/components/deploy/ReleaseTargets.vue'
import RollbackDialog from '@/components/deploy/RollbackDialog.vue'
import { useCan } from '@/composables/useCan'
import { useServerTagOptions } from '@/composables/useServerTagOptions'
import { useI18n } from '@/i18n'
import { api, type AppItem, type CreateAppPayload, type Release } from '@/lib/api'
import {
  appScenario,
  appScenarioLabelKey,
  healthcheckProbeLabelKey,
  releaseDurationSeconds,
  releaseStatusLabelKey,
  releaseStatusTone,
  releaseTargetServers,
  resolveReleaseTargetsSummary,
  resolveReleaseProgress,
} from '@/lib/deploy-domain'
import { errorMessage } from '@/lib/errors'
import { formatDateTime, formatRelativeTime } from '@/lib/format'

/**
 * 应用详情页：应用档案 + 最近发布 + 回滚/编辑入口。
 * 本页是详情与发布列表的唯一数据 owner（一次读取、刷新按钮重拉）；
 * 回滚弹窗自己拉 rollback-targets，提交后由本页重拉发布列表。
 */
const route = useRoute()
const { t } = useI18n()
const { can } = useCan()

const canRead = computed(() => can('deploy.read'))
const canWrite = computed(() => can('deploy.write'))
const appId = computed(() => String(route.params.id ?? ''))

/** 生效探测地址由后端计算（含端口回退），页面只读展示，不自己拼。 */
const healthTarget = computed(() => app.value?.healthcheck_target ?? null)

const app = ref<AppItem | null>(null)
const releases = ref<Release[]>([])
const state = ref<'loading' | 'ready' | 'error'>('loading')
const error = ref<string | null>(null)
const loaded = ref(false)
const refreshing = ref(false)
const notFound = ref(false)

const editing = ref(false)
const quickReleaseOpen = ref(false)
const rollbackOpen = ref(false)
const actionBusy = ref(false)
const actionError = ref<string | null>(null)
const notice = ref('')

const title = computed(() => app.value?.name || appId.value)
// 发布列表读不到时（例如发布都在授权范围外）至少还能显示应用表示里的最近一条，
// 但那份摘要不带进度聚合，进度会走「暂无进度数据」占位而不是 0。
const latest = computed<Release | null>(() => releases.value[0] ?? app.value?.last_release ?? null)

/**
 * 目标服务器列的行内展开：列表接口只回前 3 台，全量在该次发布详情的 runs 里。
 * 展开是**按需**拉一次（按发布 id 缓存），不随列表预拉，也不影向首屏请求数。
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

/**
 * 服务器标签命中情况：详情页额外拉一次 `GET /servers`（本页是这次请求的 owner）。
 * 拿不到时保持 null，界面显示「无法核对」+ 重试——绝不把「拉不到」误报成「无服务器」。
 */
const {
  servers: tagServers,
  tags: tagOptionList,
  loading: tagOptionsLoading,
  loaded: tagOptionsLoaded,
  error: tagOptionsError,
  refresh: refreshTagOptions,
} = useServerTagOptions()

const appServerTags = computed(() => app.value?.server_tags ?? [])

/** 已绑定的标签中，有服务器持有的那些（OR 语义下，任一服务器持该标签即算命中） */
const tagHits = computed<Set<string> | null>(() => {
  if (!tagOptionsLoaded.value && tagOptionsError.value) return null
  const hits = new Set<string>()
  for (const server of releaseTargetServers(tagServers.value, appServerTags.value)) {
    for (const tag of server.tags) {
      if (appServerTags.value.includes(tag)) hits.add(tag)
    }
  }
  return hits
})

/** 命中情况无法核对（拉服务器列表失败）——与「标签下真的没服务器」是两回事 */
const tagHitsUnknown = computed(() => tagHits.value === null)

function tagHasServers(tag: string): boolean {
  return tagHits.value?.has(tag) ?? false
}

async function load(keep = false): Promise<void> {
  if (!canRead.value || !appId.value) return
  if (keep) refreshing.value = true
  else state.value = 'loading'
  error.value = null
  notFound.value = false
  try {
    const [detail, list] = await Promise.all([
      api.app(appId.value),
      api.releases({ app_id: appId.value, limit: 50 }),
    ])
    app.value = detail
    releases.value = list
    state.value = 'ready'
    loaded.value = true
  } catch (caught) {
    const message = errorMessage(caught, t('appDetail.loadFailed'))
    notFound.value = /404|not found|不存在/i.test(message)
    error.value = message
    state.value = 'error'
  } finally {
    refreshing.value = false
  }
}

onMounted(() => {
  void load()
  if (canRead.value) void refreshTagOptions()
})
watch(appId, () => {
  app.value = null
  releases.value = []
  void load()
  void refreshTagOptions()
})

async function submitEdit(payload: CreateAppPayload): Promise<void> {
  if (!app.value) return
  actionBusy.value = true
  actionError.value = null
  try {
    app.value = await api.updateApp(app.value.id, payload)
    editing.value = false
    notice.value = t('apps.saved', { name: payload.name })
  } catch (caught) {
    actionError.value = errorMessage(caught, t('common.error'))
  } finally {
    actionBusy.value = false
  }
}

function openQuickRelease(): void {
  if (!app.value) return
  quickReleaseOpen.value = true
}

async function onQuickReleaseCreated(release: Release): Promise<void> {
  notice.value = t('apps.releaseStarted', { version: release.version })
  quickReleaseOpen.value = false
  await load(true)
}

async function submitRollback(targetReleaseId: string): Promise<void> {
  const release = latest.value
  if (!release) return
  actionBusy.value = true
  actionError.value = null
  try {
    await api.rollbackRelease(release.id, { target_release_id: targetReleaseId })
    rollbackOpen.value = false
    notice.value = t('appDetail.rollbackDone')
    await load(true)
  } catch (caught) {
    actionError.value = errorMessage(caught, t('appDetail.rollbackFailed'))
  } finally {
    actionBusy.value = false
  }
}

</script>

<template>
  <section class="ls-deploy" aria-labelledby="app-detail-title">
    <RouterLink class="ls-deploy__back" to="/apps">
      <AppIcon name="chevron-right" size="0.875rem" />
      {{ t('appDetail.back') }}
    </RouterLink>

    <header class="ls-deploy__head">
      <div class="ls-deploy__heading">
        <h1 id="app-detail-title" class="ls-deploy__title">{{ title }}</h1>
        <p class="ls-deploy__subtitle">
          <span class="ls-deploy__mono">{{ app?.slug || appId }}</span>
          <span v-if="app"> · {{ t(appScenarioLabelKey(appScenario(app))) }}</span>
        </p>
      </div>
      <div class="ls-deploy__actions">
        <button type="button" class="ls-btn" :disabled="refreshing" @click="load(true)">
          <AppIcon name="refresh" size="1rem" />
          {{ t('common.refresh') }}
        </button>
        <button v-if="canWrite && app" type="button" class="ls-btn" @click="editing = true">
          {{ t('common.edit') }}
        </button>
        <button
          v-if="canWrite && app"
          type="button"
          class="ls-btn ls-btn--primary"
          @click="openQuickRelease"
        >
          <AppIcon name="play" size="1rem" />
          {{ t('appDetail.releaseNew') }}
        </button>
      </div>
    </header>

    <div v-if="!canRead" class="ls-notice" role="status">
      <p class="ls-notice__title">{{ t('apps.noPermissionTitle') }}</p>
      <p class="ls-notice__text">{{ t('apps.noPermissionText') }}</p>
    </div>

    <p v-if="notice" class="ls-ok-hint" role="status">{{ notice }}</p>

    <div v-if="state === 'loading' && !loaded" class="ls-skeleton ls-deploy__skeleton-row" aria-busy="true" />

    <div v-else-if="error && !loaded" class="ls-notice ls-notice--error" role="alert">
      <p class="ls-notice__title">{{ notFound ? t('appDetail.notFoundTitle') : t('appDetail.loadFailed') }}</p>
      <p class="ls-notice__text">{{ error }}</p>
      <button type="button" class="ls-notice__action" @click="load()">{{ t('common.retry') }}</button>
    </div>

    <template v-else-if="app">
      <div v-if="error" class="ls-notice ls-notice--error" role="alert">
        <p class="ls-notice__text">{{ error }}</p>
        <button type="button" class="ls-notice__action" @click="load(true)">{{ t('common.retry') }}</button>
      </div>

      <div class="ls-deploy__grid">
        <article class="ls-card">
          <header class="ls-card__head">
            <div class="ls-card__heading">
              <h2 class="ls-card__title">{{ t('appDetail.profile') }}</h2>
            </div>
          </header>
          <dl class="ls-kv">
            <div class="ls-kv__row">
              <dt>{{ t('apps.form.scenario') }}</dt>
              <dd class="ls-kv__value">{{ t(appScenarioLabelKey(appScenario(app))) }}</dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('apps.form.serverTags') }}</dt>
              <dd class="ls-kv__value" data-testid="app-detail-server-tags">
                <span v-if="appServerTags.length === 0" class="ls-deploy__muted">
                  {{ t('appDetail.serverTagsUnbound') }}
                </span>
                <span v-else-if="tagOptionsLoading && !tagOptionsLoaded" class="ls-deploy__muted">
                  {{ t('common.loading') }}
                </span>
                <template v-else-if="tagHitsUnknown">
                  <span class="ls-deploy__muted">{{ t('appDetail.serverTagsUnknown') }}</span>
                  <button type="button" class="ls-btn ls-btn--small" @click="refreshTagOptions()">
                    {{ t('common.retry') }}
                  </button>
                </template>
                <span v-else class="ls-chip-group">
                  <span
                    v-for="tag in appServerTags"
                    :key="tag"
                    class="ls-chip"
                    :class="{ 'ls-chip--warn': !tagHasServers(tag) }"
                    :data-tag="tag"
                  >
                    {{ tag }}
                    <span v-if="!tagHasServers(tag)" class="ls-badge ls-badge--warning">
                      {{ t('appDetail.serverTagsNoServers') }}
                    </span>
                  </span>
                </span>
              </dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ app.deploy_mode === 'inplace' ? t('apps.form.targetDir') : t('apps.form.root') }}</dt>
              <dd class="ls-kv__value ls-deploy__mono">{{ app.target_dir || app.root || t('common.na') }}</dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('appDetail.healthcheckProbe') }}</dt>
              <dd class="ls-kv__value" data-testid="app-detail-health-probe">
                {{ t(healthcheckProbeLabelKey(app.healthcheck_probe)) }}
                <span v-if="healthTarget" class="ls-badge ls-badge--muted">
                  {{ healthTarget.on_target ? t('apps.probe.onTarget') : t('apps.probe.fromControl') }}
                </span>
              </dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('appDetail.healthcheckTarget') }}</dt>
              <dd class="ls-kv__value ls-deploy__mono" data-testid="app-detail-health-target">
                <template v-if="healthTarget?.url">{{ healthTarget.url }}</template>
                <span v-else class="ls-deploy__muted">{{ t('appDetail.healthcheckTargetUnset') }}</span>
              </dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('appDetail.healthcheck') }}</dt>
              <dd class="ls-kv__value ls-deploy__mono">{{ app.healthcheck_path || t('common.none') }}</dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('appDetail.restart') }}</dt>
              <dd class="ls-kv__value ls-deploy__mono">{{ app.restart_cmd || t('common.none') }}</dd>
            </div>
            <div class="ls-kv__row">
              <dt>{{ t('apps.form.note') }}</dt>
              <dd class="ls-kv__value">{{ app.description || t('common.none') }}</dd>
            </div>
          </dl>
        </article>

        <article v-if="latest" class="ls-card">
          <header class="ls-card__head">
            <div class="ls-card__heading">
              <h2 class="ls-card__title">
                {{ t('appDetail.latest') }}
                <span class="ls-badge" :class="`ls-badge--${releaseStatusTone(latest.status)}`">
                  {{ t(releaseStatusLabelKey(latest.status)) }}
                </span>
              </h2>
              <p class="ls-card__subtitle">
                v{{ latest.version }} · {{ formatDateTime(latest.created_at) }}
              </p>
            </div>
          </header>
          <ReleaseProgress
            v-if="latest"
            variant="compact"
            :release="latest"
            :app-label="title"
            :version="latest.version"
            @retry="load(true)"
          />
          <p v-if="releaseDurationSeconds(latest) !== null" class="ls-card__note">
            {{ t('appDetail.duration', { seconds: releaseDurationSeconds(latest) ?? 0 }) }}
          </p>
          <!-- 卡片里只给摘要；全量目标服务器在发布详情，不给卡片再发一次请求 -->
          <ReleaseTargets
            v-if="latest"
            mode="cell"
            :targets="resolveReleaseTargetsSummary(latest)"
            :expandable="false"
            :detail-to="`/releases/${encodeURIComponent(latest.id)}`"
            :app-label="title"
            :version="latest.version"
          />
          <div class="ls-card__actions">
            <RouterLink class="ls-btn ls-btn--small" :to="`/releases/${encodeURIComponent(latest.id)}`">
              {{ t('common.details') }}
            </RouterLink>
            <button
              v-if="canWrite"
              type="button"
              class="ls-btn ls-btn--small ls-btn--danger"
              @click="rollbackOpen = true"
            >
              {{ t('release.rollbackToTarget') }}
            </button>
          </div>
        </article>
      </div>

      <article class="ls-card">
        <header class="ls-card__head">
          <div class="ls-card__heading">
            <h2 class="ls-card__title">{{ t('appDetail.releases') }}</h2>
            <p class="ls-card__subtitle">{{ t('appDetail.releasesHint') }}</p>
          </div>
        </header>
        <div v-if="releases.length === 0" class="ls-empty">
          <p class="ls-empty__title">{{ t('releases.emptyTitle') }}</p>
          <p class="ls-empty__text">{{ t('releases.emptyDescription') }}</p>
        </div>
        <div v-else class="ls-deploy__scroll">
          <table class="ls-deploy__table">
            <thead>
              <tr>
                <th scope="col">{{ t('releases.version') }}</th>
                <th scope="col">{{ t('common.status') }}</th>
                <th scope="col">{{ t('releases.progress') }}</th>
                <th scope="col">{{ t('release.targets.label') }}</th>
                <th scope="col">{{ t('releases.createdAt') }}</th>
                <th scope="col" class="ls-deploy__actions-col">{{ t('common.actions') }}</th>
              </tr>
            </thead>
            <tbody>
              <template v-for="release in releases" :key="release.id">
                <tr class="ls-deploy__row">
                  <td class="ls-deploy__mono">v{{ release.version }}</td>
                  <td>
                    <span class="ls-badge" :class="`ls-badge--${releaseStatusTone(release.status)}`">
                      {{ t(releaseStatusLabelKey(release.status)) }}
                    </span>
                  </td>
                  <td>
                    <!-- 四态 + 总数与发布列表同组件同口径（不在这里自行折算） -->
                    <ReleaseProgress
                      variant="compact"
                      :release="release"
                      :app-label="title"
                      :version="release.version"
                      @retry="load(true)"
                    />
                  </td>
                  <td>
                    <ReleaseTargets
                      mode="cell"
                      :targets="resolveReleaseTargetsSummary(release)"
                      :expanded="expandedReleaseId === release.id"
                      :panel-id="`app-release-targets-${release.id}`"
                      :app-label="title"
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
                  :id="`app-release-targets-${release.id}`"
                  class="ls-deploy__row--targets"
                >
                  <td colspan="6">
                    <ReleaseTargets
                      mode="panel"
                      :runs="expandedDetail?.runs ?? []"
                      :total="expandedDetail?.runs.length || (resolveReleaseTargetsSummary(release)?.count ?? 0)"
                      :loading="expandedState === 'loading'"
                      :failed="expandedState === 'error'"
                      :inconsistent="targetsInconsistent(release)"
                      :app-label="title"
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
      </article>
    </template>

    <AppFormDialog
      v-if="app"
      :open="editing"
      :app="app"
      :busy="actionBusy"
      :error="actionError"
      :tag-options="tagOptionList"
      :tag-options-loading="tagOptionsLoading"
      :tag-options-error="tagOptionsError"
      @submit="submitEdit"
      @retry-tags="refreshTagOptions"
      @close="editing = false"
    />
    <QuickReleaseDialog
      :open="quickReleaseOpen"
      :apps="app ? [app] : []"
      :initial-app-id="appId"
      @created="onQuickReleaseCreated"
      @close="quickReleaseOpen = false"
    />
    <RollbackDialog
      :open="rollbackOpen"
      :app-id="appId"
      :app-name="title"
      :busy="actionBusy"
      :error="actionError"
      @submit="submitRollback"
      @close="rollbackOpen = false"
    />
  </section>
</template>
