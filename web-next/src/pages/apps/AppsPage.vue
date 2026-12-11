<script setup lang="ts">
import { computed, ref } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import AppFormDialog from '@/components/deploy/AppFormDialog.vue'
import QuickReleaseDialog from '@/components/deploy/QuickReleaseDialog.vue'
import ConfirmDialog from '@/components/deploy/ConfirmDialog.vue'
import { useApps } from '@/composables/useApps'
import { useCan } from '@/composables/useCan'
import { useServerTagOptions } from '@/composables/useServerTagOptions'
import { useI18n } from '@/i18n'
import type { AppItem, CreateAppPayload, Release } from '@/lib/api'
import {
  appScenario,
  appScenarioLabelKey,
  filterApps,
  releaseStatusLabelKey,
  releaseStatusTone,
} from '@/lib/deploy-domain'
import { formatDateTime, formatRelativeTime } from '@/lib/format'

/**
 * 列表两列的降级判定（IDE-33）。
 *
 * 两列的数据都随应用列表一次返回，因此“拿不到”只有一种成因：后端没给这个字段
 * （旧后端 / 契约未同步）。界面必须显示「—」，不能显示 0 或「暂无发布」——
 * 那会把契约缺失静默掩盖成“这个应用真的没有服务器 / 没有发布”。
 */
function serverCountMissing(app: AppItem): boolean {
  return app.server_count === null
}

function lastReleaseMissing(app: AppItem): boolean {
  return !app.last_release_present
}

/**
 * 应用列表页（挂载在 AppShell 默认 slot → .ls-main__inner）。
 *
 * 数据 owner 是 useApps（列表 + 三态 + 新建/编辑/删除），本页只持
 * 「搜索关键字 / 开了哪个弹窗 / 成功提示」这三项 UI 状态。
 *
 * 权限：无 deploy.read 不发任何列表请求（composable 的 enabled 闸）；
 * 无 deploy.write 时新建/编辑/删除按钮整排不渲染，页面不会发出写请求。
 * 删除必须过二次确认，弹窗里写明应用名与后果。
 */
const { t } = useI18n()
const { can } = useCan()

const canRead = computed(() => can('deploy.read'))
const canWrite = computed(() => can('deploy.write'))

const { apps, state, error, loaded, refresh, create, update, remove, writeBusy, writeError, clearWriteError } = useApps({
  enabled: () => canRead.value,
})

const keyword = ref('')
const visibleApps = computed(() => filterApps(apps.value, keyword.value))
const loading = computed(() => state.value === 'loading')

/**
 * 「服务器数」列头的口径说明是否展开。
 *
 * 用可聚焦按钮 + 行内说明，不只靠 title：触屏点不到 title，键盘也读不到。
 */
const serversHintOpen = ref(false)

/** 服务器数列下方的小字：未绑定标签 / 标签命中 / 标签未命中 三种口径写清楚。 */
function serverCountHint(app: AppItem): string {
  if (app.server_tags.length === 0) return t('apps.servers.allVisible')
  if (app.server_count === 0) return t('apps.servers.tagNoMatch')
  return t('apps.servers.byTags', { tags: app.server_tags.join(', ') })
}

/**
 * 应用表单的「服务器标签」候选：本页是数据 owner，打开表单时按需拉一次（不轮询）。
 * 拉不到时表单会自己露出错误块与重试，不会把已有绑定静默清空。
 */
const {
  tags: tagOptionList,
  loading: tagOptionsLoading,
  loaded: tagOptionsLoaded,
  error: tagOptionsError,
  refresh: refreshTagOptions,
} = useServerTagOptions()

function ensureTagOptions(): void {
  if (tagOptionsLoaded.value || tagOptionsLoading.value) return
  void refreshTagOptions()
}

const dialog = ref<'create' | 'edit' | null>(null)
const editing = ref<AppItem | null>(null)
const deleting = ref<AppItem | null>(null)
const notice = ref('')
const quickReleaseOpen = ref(false)
const quickReleaseAppId = ref('')


function openCreate(): void {
  clearWriteError()
  editing.value = null
  dialog.value = 'create'
  ensureTagOptions()
}

function openQuickRelease(app: AppItem): void {
  quickReleaseAppId.value = app.id
  quickReleaseOpen.value = true
}

function onQuickReleaseCreated(release: Release): void {
  notice.value = t('apps.releaseStarted', { version: release.version })
}

function openEdit(app: AppItem): void {
  clearWriteError()
  editing.value = app
  dialog.value = 'edit'
  ensureTagOptions()
}

function openDelete(app: AppItem): void {
  clearWriteError()
  deleting.value = app
}

async function submitApp(payload: CreateAppPayload): Promise<void> {
  const ok = editing.value ? await update(editing.value.id, payload) : await create(payload)
  if (!ok) return
  notice.value = editing.value
    ? t('apps.saved', { name: payload.name })
    : t('apps.created', { name: payload.name })
  dialog.value = null
  editing.value = null
}

async function confirmDelete(): Promise<void> {
  const target = deleting.value
  if (!target) return
  const ok = await remove(target.id)
  if (!ok) return
  notice.value = t('apps.deleted', { name: target.name })
  deleting.value = null
}

const deleteDetails = computed(() => {
  const target = deleting.value
  if (!target) return []
  return [t('apps.deleteDetailName', { name: target.name }), t('apps.deleteDetailImpact', { count: target.release_count ?? 0 })]
})
</script>

<template>
  <section class="ls-deploy" aria-labelledby="apps-title">
    <header class="ls-deploy__head">
      <div>
        <h1 id="apps-title" class="ls-deploy__title">{{ t('apps.title') }}</h1>
        <p class="ls-deploy__subtitle">{{ t('apps.description') }}</p>
      </div>
      <div class="ls-deploy__actions">
        <RouterLink class="ls-btn" to="/templates">{{ t('apps.presets') }}</RouterLink>
        <button id="apps-refresh" type="button" class="ls-btn" :disabled="state === 'loading'" @click="refresh">
          <AppIcon name="refresh" size="1rem" />
          {{ t('common.refresh') }}
        </button>
        <button v-if="canWrite" id="apps-new" type="button" class="ls-btn ls-btn--primary" @click="openCreate">
          <AppIcon name="plus" size="1rem" />
          {{ t('apps.new') }}
        </button>
      </div>
    </header>

    <div v-if="!canRead" class="ls-notice" role="status">
      <p class="ls-notice__title">{{ t('apps.noPermissionTitle') }}</p>
      <p class="ls-notice__text">{{ t('apps.noPermissionText') }}</p>
    </div>

    <div v-if="error && loaded" class="ls-notice ls-notice--error" role="alert">
      <p class="ls-notice__title">{{ t('apps.loadFailed') }}</p>
      <p class="ls-notice__text">{{ error }}</p>
      <button type="button" class="ls-notice__action" @click="refresh">{{ t('common.retry') }}</button>
    </div>

    <p v-if="notice" class="ls-ok-hint" role="status">{{ notice }}</p>

    <div class="ls-deploy__bar">
      <label class="ls-field ls-deploy__search" for="apps-search">
        <span class="ls-visually-hidden">{{ t('common.search') }}</span>
        <input
          id="apps-search"
          v-model="keyword"
          class="ls-input"
          type="search"
          :placeholder="t('apps.searchPlaceholder')"
          :aria-label="t('common.search')"
        />
      </label>
      <p class="ls-deploy__count" aria-live="polite">
        {{ t('apps.count', { shown: visibleApps.length, total: apps.length }) }}
      </p>
    </div>

    <div v-if="loading && !loaded" class="ls-deploy__skeleton" aria-busy="true">
      <div v-for="n in 3" :key="n" class="ls-skeleton ls-deploy__skeleton-row" />
    </div>

    <div v-else-if="error && !loaded" class="ls-notice ls-notice--error" role="alert">
      <p class="ls-notice__title">{{ t('apps.loadFailed') }}</p>
      <p class="ls-notice__text">{{ error }}</p>
      <button type="button" class="ls-notice__action" @click="refresh">{{ t('common.retry') }}</button>
    </div>

    <div v-else-if="apps.length === 0" class="ls-empty">
      <p class="ls-empty__title">{{ t('apps.emptyTitle') }}</p>
      <p class="ls-empty__text">{{ t('apps.emptyText') }}</p>
      <button v-if="canWrite" type="button" class="ls-btn ls-btn--primary" @click="openCreate">
        {{ t('apps.new') }}
      </button>
    </div>

    <div v-else-if="visibleApps.length === 0" class="ls-empty">
      <p class="ls-empty__title">{{ t('apps.noMatchTitle') }}</p>
      <p class="ls-empty__text">{{ t('apps.noMatchText', { keyword }) }}</p>
      <button type="button" class="ls-btn" @click="keyword = ''">{{ t('apps.clearSearch') }}</button>
    </div>

    <div v-else class="ls-deploy__scroll">
      <table class="ls-deploy__table">
        <caption class="ls-visually-hidden">{{ t('apps.tableCaption') }}</caption>
        <thead>
          <tr>
            <th scope="col">{{ t('apps.col.name') }}</th>
            <th scope="col">{{ t('apps.col.scenario') }}</th>
            <th scope="col">{{ t('apps.col.target') }}</th>
            <th scope="col">{{ t('apps.col.lastRelease') }}</th>
            <th scope="col" class="ls-deploy__num">
              <span class="ls-deploy__col-head">
                {{ t('apps.col.servers') }}
                <button
                  type="button"
                  class="ls-deploy__col-info"
                  :aria-label="t('apps.col.serversHint')"
                  :aria-expanded="serversHintOpen"
                  aria-controls="apps-servers-how-counted"
                  @click="serversHintOpen = !serversHintOpen"
                >
                  <AppIcon name="info" size="0.875rem" />
                </button>
              </span>
            </th>
            <th scope="col" class="ls-deploy__actions-col ls-deploy__actions-col--apps">{{ t('common.actions') }}</th>
          </tr>
          <!-- 口径说明写在这里而不是 title：键盘与触屏都要能读到「怎么算出来的」 -->
          <tr v-if="serversHintOpen" class="ls-deploy__hint-row">
            <td id="apps-servers-how-counted" colspan="6">{{ t('apps.servers.howCounted') }}</td>
          </tr>
        </thead>
        <tbody>
          <tr v-for="app in visibleApps" :key="app.id" class="ls-deploy__row" :data-app-id="app.id">
            <td>
              <RouterLink class="ls-deploy__name" :to="`/apps/${encodeURIComponent(app.id)}`">
                {{ app.name }}
              </RouterLink>
              <span class="ls-deploy__slug">{{ app.slug }}</span>
              <!-- 生效探测地址由后端算（含端口回退），列表直接展示，不自己拼 -->
              <span
                v-if="app.healthcheck_target?.url"
                class="ls-deploy__slug"
                data-testid="apps-health-target"
              >
                {{ t('apps.healthTargetShort', { url: app.healthcheck_target.url }) }}
                <span v-if="app.healthcheck_target.on_target" class="ls-badge ls-badge--muted">
                  {{ t('apps.probe.onTarget') }}
                </span>
              </span>
            </td>
            <td>{{ t(appScenarioLabelKey(appScenario(app))) }}</td>
            <td class="ls-deploy__mono" :title="app.target_dir || app.root || ''">{{ app.target_dir || app.root || t('common.na') }}</td>
            <td data-testid="apps-last-release">
              <template v-if="app.last_release">
                <span
                  class="ls-badge"
                  :class="`ls-badge--${releaseStatusTone(app.last_release.status)}`"
                >
                  v{{ app.last_release.version }} · {{ t(releaseStatusLabelKey(app.last_release.status)) }}
                </span>
                <span
                  v-if="app.last_release.created_at"
                  class="ls-deploy__ago"
                  :title="formatDateTime(app.last_release.created_at)"
                >
                  {{ formatRelativeTime(app.last_release.created_at) }}
                </span>
              </template>
              <!-- 字段缺失（旧后端）≠ 真的没发布：前者是「—」+ 不可用，后者是「暂无发布」 -->
              <template v-else-if="lastReleaseMissing(app)">
                <span class="ls-deploy__muted">{{ t('common.na') }}</span>
                <span class="ls-deploy__ago">{{ t('apps.lastRelease.unavailable') }}</span>
                <button
                  type="button"
                  class="ls-deploy__retry"
                  :aria-label="t('apps.lastRelease.retryNamed', { name: app.name })"
                  @click="refresh"
                >
                  <AppIcon name="refresh" size="0.875rem" />
                </button>
              </template>
              <span v-else class="ls-deploy__muted">{{ t('apps.noRelease') }}</span>
            </td>
            <td class="ls-deploy__num" data-testid="apps-server-count">
              <!-- 牜不兜底成 0：数字拿不到就显示「—」+ 重试 -->
              <template v-if="serverCountMissing(app)">
                <span class="ls-deploy__muted">{{ t('common.na') }}</span>
                <span class="ls-deploy__ago">{{ t('apps.servers.loadFailed') }}</span>
                <button
                  type="button"
                  class="ls-deploy__retry"
                  :aria-label="t('apps.servers.retryNamed', { name: app.name })"
                  @click="refresh"
                >
                  <AppIcon name="refresh" size="0.875rem" />
                </button>
              </template>
              <template v-else>
                <span class="ls-deploy__count-num">{{ app.server_count }}</span>
                <span class="ls-deploy__ago">{{ serverCountHint(app) }}</span>
              </template>
            </td>
            <td class="ls-deploy__actions-col ls-deploy__actions-col--apps">
              <div v-if="canWrite" class="ls-deploy__row-actions">
                <button
                  type="button"
                  class="ls-btn ls-btn--small ls-btn--primary"
                  @click="openQuickRelease(app)"
                >
                  {{ t('apps.deployNow') }}
                </button>
                <button
                  type="button"
                  class="ls-btn ls-btn--small"
                  :aria-label="t('apps.editNamed', { name: app.name })"
                  @click="openEdit(app)"
                >
                  {{ t('common.edit') }}
                </button>
                <button
                  type="button"
                  class="ls-btn ls-btn--small ls-btn--danger"
                  :aria-label="t('apps.deleteNamed', { name: app.name })"
                  @click="openDelete(app)"
                >
                  {{ t('common.delete') }}
                </button>
              </div>
              <span v-else class="ls-deploy__muted">{{ t('apps.readOnly') }}</span>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <AppFormDialog
      :open="dialog !== null"
      :app="editing"
      :busy="writeBusy"
      :error="writeError"
      :tag-options="tagOptionList"
      :tag-options-loading="tagOptionsLoading"
      :tag-options-error="tagOptionsError"
      @submit="submitApp"
      @retry-tags="refreshTagOptions"
      @close="dialog = null"
    />
    <QuickReleaseDialog
      :open="quickReleaseOpen"
      :apps="apps"
      :initial-app-id="quickReleaseAppId"
      @created="onQuickReleaseCreated"
      @close="quickReleaseOpen = false"
    />
    <ConfirmDialog
      :open="deleting !== null"
      :title="t('apps.deleteTitle')"
      :description="t('apps.deleteDescription')"
      :details="deleteDetails"
      :confirm-label="t('apps.deleteConfirm')"
      :busy="writeBusy"
      :error="writeError"
      test-id="app-delete-dialog"
      @confirm="confirmDelete"
      @close="deleting = null"
    />
  </section>
</template>
