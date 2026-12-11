<script setup lang="ts">
import { computed, ref } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import AppModal from '@/components/AppModal.vue'
import CheckFormDialog from '@/components/checks/CheckFormDialog.vue'
import { useCan } from '@/composables/useCan'
import { useI18n } from '@/i18n'
import { api, type CheckItem } from '@/lib/api'
import type { LockedCheckServer } from '@/lib/check-presets'
import { errorMessage } from '@/lib/errors'
import { formatDateTime, formatLatency, formatPercent, formatRelativeTime } from '@/lib/format'
import { pushToast } from '@/lib/toast'
import { availabilityTone, checkStateLabelKey, checkStateTone } from '@/lib/server-detail'

/**
 * 「检测」标签：展示应用到这台服务器的检测项与最近状态，并可直接添加只绑定
 * 当前服务器的检测指标（IDE-37）。
 *
 * 权限（与后端路由一致，不新造权限点）：
 * - `check.read`：缺失时只给说明，页面不会发 `GET /checks`；
 * - `check.write`：缺失时「添加检测指标」入口不渲染并给出所需权限说明；
 *   有权限时保存成功即时刷新列表（列表数据仍由页面持有）。
 *
 * 编辑不在此页做：每行给「去检测页编辑」的明确出口，避免两套表单漂移；
 * 删除走确认弹窗（本单要求至少能删掉刚添加的检测项）。
 *
 * 不提供执行按钮（执行在「检测」页），避免在只读视图里触发副作用。
 */
const props = defineProps<{
  /** 当前服务器：添加检测指标时锁定为唯一绑定目标 */
  server: LockedCheckServer
  checks: CheckItem[]
  loading: boolean
  error: string | null
  /** 刚添加的检测项 id：高亮 2s（计时由页面控制，reduced-motion 下不高亮） */
  highlightId?: string
}>()

const emit = defineEmits<{
  (event: 'reload'): void
  (event: 'saved', check: CheckItem): void
}>()

const { t } = useI18n()
const { can } = useCan()

const canWrite = computed(() => can('check.write'))
const canRead = computed(() => can('check.read'))
/**
 * 只在当前服务器上可删：绑定多台的检测项删除会影响其他服务器，
 * 这种行只给「去检测页」出口，避免单服务器视图里误删全局对象。
 */
function canDelete(check: CheckItem): boolean {
  return canWrite.value && check.server_ids.length <= 1
}

const downCount = computed(() => props.checks.filter((check) => check.state === 'down').length)

/* 新建（锁定当前服务器） ------------------------------------------- */

const formOpen = ref(false)

function openForm(): void {
  if (!canWrite.value) return
  formOpen.value = true
}

function closeForm(): void {
  formOpen.value = false
}

function handleSaved(created: CheckItem): void {
  formOpen.value = false
  pushToast({ tone: 'success', title: t('server.checks.added', { name: created.name }) })
  emit('saved', created)
}

/* 删除 ------------------------------------------------------------- */

const deleteTarget = ref<CheckItem | null>(null)
const deleteBusy = ref(false)
const deleteError = ref<string | null>(null)

function askDelete(check: CheckItem): void {
  if (!canWrite.value) return
  deleteTarget.value = check
  deleteError.value = null
}

function closeDelete(): void {
  if (deleteBusy.value) return
  deleteTarget.value = null
  deleteError.value = null
}

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  deleteError.value = null
  try {
    await api.deleteCheck(target.id)
    deleteTarget.value = null
    pushToast({ tone: 'success', title: t('server.checks.deleted', { name: target.name }) })
    emit('reload')
  } catch (caught) {
    deleteError.value = errorMessage(caught, t('server.checks.deleteFailed'))
  } finally {
    deleteBusy.value = false
  }
}

function availabilityText(value: number | null): string {
  return value === null ? '—' : formatPercent(value, 2)
}

function lastResultText(check: CheckItem): string {
  if (!check.last_result) return t('server.checks.noResult')
  const parts: string[] = []
  if (check.last_result.ts !== null) parts.push(formatRelativeTime(check.last_result.ts))
  if (check.last_result.message) parts.push(check.last_result.message)
  return parts.length > 0 ? parts.join(' · ') : t('server.checks.noResult')
}
</script>

<template>
  <section class="ls-card" :aria-label="t('server.checks.title')" data-testid="server-checks-tab">
    <header class="ls-card__head">
      <div class="ls-card__heading">
        <h2 class="ls-card__title">
          <AppIcon name="list-checks" size="1rem" />
          {{ t('server.checks.title') }}
        </h2>
        <p class="ls-card__subtitle">{{ t('server.checks.hint') }}</p>
      </div>
      <div class="ls-card__actions">
        <button
          v-if="canWrite"
          class="ls-btn ls-btn--primary ls-btn--small"
          type="button"
          data-testid="server-checks-add"
          @click="openForm"
        >
          <AppIcon name="plus" size="0.875rem" />
          {{ t('server.checks.add') }}
        </button>
        <span v-else class="ls-chip ls-chip--muted" data-testid="server-checks-need-write">
          {{ t('server.checks.needWrite') }}
        </span>
        <span v-if="!canWrite" class="ls-chip ls-chip--muted" :title="t('server.checks.notRunHere')">
          {{ t('server.checks.readOnly') }}
        </span>
        <button
          v-if="canRead"
          class="ls-btn ls-btn--small"
          type="button"
          :disabled="loading"
          @click="emit('reload')"
        >
          <AppIcon name="refresh" size="0.875rem" />
          {{ t('common.refresh') }}
        </button>
      </div>
    </header>

    <p v-if="canWrite" class="ls-field__hint" data-testid="server-checks-add-hint">
      {{ t('server.checks.addHint') }}
    </p>

    <!-- 无 check.read：只给说明（页面据此不发 GET /checks） -->
    <div
      v-if="!canRead"
      class="ls-banner ls-banner--warning"
      role="status"
      data-testid="server-checks-no-permission"
    >
      <div class="ls-banner__body">
        <p class="ls-banner__title">{{ t('server.checks.needReadTitle') }}</p>
        <p class="ls-banner__text">{{ t('server.checks.needRead') }}</p>
      </div>
    </div>

    <div v-else-if="loading" class="ls-checks__loading" role="status">
      <span class="ls-spinner" aria-hidden="true" />
      {{ t('server.checks.loading') }}
    </div>

    <div v-else-if="error" class="ls-notice ls-notice--error" role="alert" data-testid="server-checks-error">
      <div class="ls-notice__body">
        <p class="ls-notice__title">{{ t('server.checks.loadFailed') }}</p>
        <p class="ls-notice__text">{{ error }}</p>
      </div>
      <button class="ls-btn ls-btn--small" type="button" @click="emit('reload')">
        {{ t('common.retry') }}
      </button>
    </div>

    <div v-else-if="checks.length === 0" class="ls-empty" role="status" data-testid="server-checks-empty">
      <AppIcon name="list-checks" size="1.25rem" />
      <p class="ls-empty__title">{{ t('server.checks.empty') }}</p>
      <p class="ls-empty__text">{{ t('server.checks.emptyHint') }}</p>
    </div>

    <template v-else>
      <p v-if="downCount > 0" class="ls-banner ls-banner--warning" role="status">
        <AppIcon name="alert-triangle" size="1rem" />
        <span>{{ t('s.0081', { '0': t('s.0318') }) }} · {{ downCount }}</span>
      </p>

      <ul class="ls-checks">
        <li
          v-for="check in checks"
          :key="check.id"
          class="ls-checks__row"
          :class="{ 'ls-checks__row--highlight': check.id === props.highlightId }"
          data-testid="server-check-row"
          :data-check-id="check.id"
        >
          <div class="ls-checks__main">
            <p class="ls-checks__name" :title="check.name">{{ check.name }}</p>
            <p class="ls-checks__target" :title="check.target">{{ check.target }}</p>
          </div>
          <div class="ls-checks__meta">
            <span class="ls-srv-status" :class="`ls-srv-status--${checkStateTone(check.state)}`">
              <span class="ls-srv-status__dot" aria-hidden="true" />
              {{ t(checkStateLabelKey(check.state)) }}
            </span>
            <span
              class="ls-checks__availability"
              :class="`ls-tone--${availabilityTone(check.availability_24h)}`"
              :title="t('server.checks.colAvailability')"
              >{{ availabilityText(check.availability_24h) }}</span
            >
            <span class="ls-checks__interval" :title="t('server.checks.colInterval')">
              {{ check.interval_s }}s
            </span>
          </div>
          <div class="ls-checks__last" :title="check.last_result?.ts ? formatDateTime(check.last_result.ts) : ''">
            <span class="ls-checks__last-label">{{ t('server.checks.colLast') }}</span>
            <span class="ls-checks__last-text">{{ lastResultText(check) }}</span>
            <span v-if="check.last_result?.latency_ms !== null && check.last_result?.latency_ms !== undefined" class="ls-checks__latency">
              {{ formatLatency(check.last_result.latency_ms) }}
            </span>
          </div>
          <div class="ls-checks__actions">
            <RouterLink
              class="ls-btn ls-btn--small"
              :to="{ path: '/checks' }"
              :title="check.server_ids.length > 1 ? t('server.checks.deleteSharedHint') : t('server.checks.editHint')"
              data-testid="server-check-edit-link"
            >
              {{ t('server.checks.editOnPage') }}
            </RouterLink>
            <button
              v-if="canDelete(check)"
              class="ls-btn ls-btn--small ls-btn--danger"
              type="button"
              :data-testid="`server-check-delete-${check.id}`"
              @click="askDelete(check)"
            >
              <AppIcon name="trash" size="0.75rem" />
              {{ t('common.delete') }}
            </button>
          </div>
        </li>
      </ul>
    </template>

    <CheckFormDialog
      v-if="formOpen"
      :locked-server="props.server"
      @close="closeForm"
      @saved="handleSaved"
    />

    <AppModal
      v-if="deleteTarget"
      :title="t('server.checks.deleteTitle')"
      :description="deleteTarget.name"
      tone="danger"
      size="sm"
      @close="closeDelete"
    >
      <p class="ls-notice__text">{{ t('server.checks.deleteImpact') }}</p>
      <p v-if="deleteError" class="ls-adminpage__form-error" role="alert">{{ deleteError }}</p>
      <template #footer>
        <button
          id="server-check-delete-cancel"
          class="ls-btn"
          type="button"
          :disabled="deleteBusy"
          @click="closeDelete"
        >
          {{ t('common.cancel') }}
        </button>
        <button
          id="server-check-delete-confirm"
          class="ls-btn ls-btn--danger"
          type="button"
          :disabled="deleteBusy"
          :aria-busy="deleteBusy"
          @click="confirmDelete"
        >
          {{ deleteBusy ? t('common.loading') : t('common.delete') }}
        </button>
      </template>
    </AppModal>
  </section>
</template>
