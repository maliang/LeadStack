<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import AppModal from '@/components/AppModal.vue'
import CheckFormDialog from '@/components/checks/CheckFormDialog.vue'
import { useI18n } from '@/i18n'
import { api, type CheckItem } from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { formatDateTime, formatLatency, formatRelativeTime, formatPercent } from '@/lib/format'
import { availabilityTone, checkStateLabelKey, checkStateTone } from '@/lib/server-detail'

/**
 * 「安全」标签里的检测指标：展示应用到这台服务器的检测项与最近状态。
 *
 * 三种权限态（设计 V7）：
 * - 有 `check.write`：头部出现「添加检测指标」，表单锁定当前服务器；保存后重拉列表并高亮新条目。
 * - 无 `check.write`：入口不渲染，给出所需权限说明；列表照常只读。
 * - 无 `check.read`：只给说明，页面不发 /checks 请求（拉取由 ServerDetailPage 统一 gate）。
 *
 * 编辑不在本页做（多目标/参数改动的入口在「安全」页，即 ChecksPage），行内只给跳转提示。
 * 删除只在「只绑定这台服务器」的检测项上开放：否则会连带删掉别的服务器在用的检测项。
 */
const props = defineProps<{
  serverId: string
  serverName: string
  serverHost: string
  serverPort: number | null
  serverMode: string
  checks: CheckItem[]
  loading: boolean
  error: string | null
  canRead: boolean
  canWrite: boolean
}>()

const emit = defineEmits<{ (event: 'reload'): void }>()

const { t } = useI18n()

const downCount = computed(() => props.checks.filter((check) => check.state === 'down').length)

/* 添加检测指标 ------------------------------------------------------ */

const formOpen = ref(false)
/** 刚添加的条目标记，用于 2s 高亮（reduced-motion 下样式自动免动画）。 */
const recentId = ref('')
let highlightTimer: ReturnType<typeof setTimeout> | null = null

/**
 * 操作结果就地提示（添加 / 删除），不用全局 toast：
 * 本页的反馈必须紧贴列表，用户要在同一屏内看到「刚加的那条」。
 */
const notice = ref('')
let noticeTimer: ReturnType<typeof setTimeout> | null = null

function showNotice(message: string): void {
  notice.value = message
  if (noticeTimer !== null) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => {
    notice.value = ''
    noticeTimer = null
  }, 6000)
}

const lockedServer = computed(() => ({
  id: props.serverId,
  name: props.serverName,
  host: props.serverHost,
  port: props.serverPort,
  mode: props.serverMode,
}))

function openForm(): void {
  if (!props.canWrite) return
  formOpen.value = true
}

function closeForm(): void {
  formOpen.value = false
}

function onSaved(saved: CheckItem): void {
  formOpen.value = false
  recentId.value = saved.id
  if (highlightTimer !== null) clearTimeout(highlightTimer)
  highlightTimer = setTimeout(() => {
    recentId.value = ''
    highlightTimer = null
  }, 2000)
  showNotice(t('server.checks.added', { name: saved.name }))
  emit('reload')
}

/* 删除 -------------------------------------------------------------- */

const deleteTarget = ref<CheckItem | null>(null)
const deleteBusy = ref(false)
const deleteError = ref<string | null>(null)

/**
 * 只允许删「只绑定本机」的检测项。
 * 共享检测项（server_ids 超过 1 台）删掉会连带删掉别的服务器在用的检测，
 * 这种情况引导去「安全」页处理（那里能看到全部目标服务器）。
 */
function canDelete(check: CheckItem): boolean {
  const ids = check.server_ids ?? []
  return props.canWrite && ids.length === 1 && ids[0] === props.serverId
}

function isShared(check: CheckItem): boolean {
  return props.canWrite && (check.server_ids ?? []).length > 1
}

function askDelete(check: CheckItem): void {
  if (!canDelete(check)) return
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
    showNotice(t('server.checks.deleted', { name: target.name }))
    emit('reload')
  } catch (caught) {
    deleteError.value = errorMessage(caught, t('server.checks.deleteFailed'))
  } finally {
    deleteBusy.value = false
  }
}

onBeforeUnmount(() => {
  if (highlightTimer !== null) clearTimeout(highlightTimer)
  if (noticeTimer !== null) clearTimeout(noticeTimer)
  highlightTimer = null
  noticeTimer = null
})

/* 展示 -------------------------------------------------------------- */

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
  <section class="ls-card" :aria-label="t('server.checks.title')">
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
          id="server-checks-add"
          class="ls-btn ls-btn--primary ls-btn--small"
          type="button"
          data-testid="checks-add"
          @click="openForm"
        >
          <AppIcon name="plus" size="0.875rem" />
          {{ t('server.checks.add') }}
        </button>
        <span v-else class="ls-chip ls-chip--muted" data-testid="checks-read-only">{{ t('server.checks.readOnly') }}</span>
        <button class="ls-btn ls-btn--small" type="button" :disabled="loading" @click="emit('reload')">
          <AppIcon name="refresh" size="0.875rem" />
          {{ t('common.refresh') }}
        </button>
      </div>
    </header>

    <p v-if="canWrite" class="ls-checks__note" data-testid="checks-add-hint">{{ t('server.checks.addHint') }}</p>
    <p v-else class="ls-checks__note" data-testid="checks-need-write">{{ t('server.checks.needWrite') }}</p>

    <p v-if="notice" class="ls-checks__notice" role="status" data-testid="checks-notice">{{ notice }}</p>

    <!-- 无 check.read：只给说明，且页面不会发 /checks（拉取在 ServerDetailPage 里 gate） -->
    <div v-if="!canRead" class="ls-notice" role="alert" data-testid="checks-need-read">
      <div class="ls-notice__body">
        <p class="ls-notice__title">{{ t('server.checks.needReadTitle') }}</p>
        <p class="ls-notice__text">{{ t('server.checks.needReadHint') }}</p>
      </div>
    </div>

    <div v-else-if="loading" class="ls-checks__loading" role="status">
      <span class="ls-spinner" aria-hidden="true" />
      {{ t('server.checks.loading') }}
    </div>

    <div v-else-if="error" class="ls-notice ls-notice--error" role="alert">
      <div class="ls-notice__body">
        <p class="ls-notice__title">{{ t('server.checks.loadFailed') }}</p>
        <p class="ls-notice__text">{{ error }}</p>
      </div>
      <button class="ls-btn ls-btn--small" type="button" @click="emit('reload')">
        {{ t('common.retry') }}
      </button>
    </div>

    <div v-else-if="checks.length === 0" class="ls-empty" role="status">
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
          :class="{ 'ls-checks__row--new': recentId === check.id }"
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
          <!-- 本页不提供编辑：给去「安全」页的入口；删除只对只绑定本机的检测项开放 -->
          <div v-if="canWrite" class="ls-checks__actions">
            <RouterLink
              class="ls-btn ls-btn--small ls-checks__action"
              :to="{ name: 'checks' }"
              :title="t('server.checks.editOnChecksPageHint')"
              :aria-label="t('server.checks.editOnChecksPage')"
              data-testid="checks-edit-link"
            >
              {{ t('server.checks.editOnChecksPage') }}
            </RouterLink>
            <button
              v-if="canDelete(check)"
              class="ls-btn ls-btn--small ls-btn--danger ls-checks__action"
              type="button"
              :title="t('server.checks.deleteAction')"
              :aria-label="t('server.checks.deleteAria', { name: check.name })"
              :data-testid="`checks-delete-${check.id}`"
              @click="askDelete(check)"
            >
              <AppIcon name="trash" size="0.875rem" />
              {{ t('server.checks.deleteAction') }}
            </button>
            <span v-else-if="isShared(check)" class="ls-checks__shared" :title="t('server.checks.sharedDeleteHint')">
              {{ t('server.checks.sharedDeleteHint') }}
            </span>
          </div>
        </li>
      </ul>
    </template>

    <CheckFormDialog
      v-if="formOpen"
      :locked-server="lockedServer"
      @close="closeForm"
      @saved="onSaved"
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
          id="checks-delete-cancel"
          class="ls-btn"
          type="button"
          :disabled="deleteBusy"
          @click="closeDelete"
        >
          {{ t('common.cancel') }}
        </button>
        <button
          id="checks-delete-confirm"
          class="ls-btn ls-btn--danger"
          type="button"
          :disabled="deleteBusy"
          :aria-busy="deleteBusy"
          @click="confirmDelete"
        >
          <span v-if="deleteBusy" class="ls-spinner" aria-hidden="true" />
          {{ t('server.checks.deleteAction') }}
        </button>
      </template>
    </AppModal>
  </section>
</template>
