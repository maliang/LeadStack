<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import { useI18n } from '@/i18n'
import type { ReleaseRun } from '@/lib/api'
import {
  releaseStatusLabelKey,
  releaseStatusTone,
  releaseTargetLabel,
  releaseTargetNameMissing,
  type ResolvedReleaseTargets,
} from '@/lib/deploy-domain'

/**
 * 统一「目标服务器」组件（折叠摘要 + 行内展开全量）。
 *
 * 两种形态：
 * - `cell`：表格单元格 / 卡片里的折叠态 —— 「N 台」+ 前 3 条（状态点 + 名称 + 状态文字）。
 *   `N ≤ 3` 时不渲染展开按钮（验收：目标 3 台 → 「3 台」+ 3 个名称）。
 * - `panel`：展开行里的全量列表，数据来自发布详情的 runs（列表接口只回前 3 台）。
 *
 * 无名条目（服务器已删除 / 授权范围外）用 server_id 兜底 + 「服务器已删除」徽标，
 * 不可点击——绝不渲染空白，也不伪装成一台正常服务器。
 */
const props = withDefaults(
  defineProps<{
    mode?: 'cell' | 'panel'
    /** 折叠态数据；null = 旧后端没返回 targets（显示「—」，不是「0 台」） */
    targets?: ResolvedReleaseTargets | null
    /** 行内展开状态（cell 形态用） */
    expanded?: boolean
    /** 折叠态是否可以就地展开（false 时折叠只给摘要，全量引导到发布详情） */
    expandable?: boolean
    /** 不可展开时「展开全部」的去向（通常是发布详情页） */
    detailTo?: string
    /** 展开行 id，供 aria-controls 关联 */
    panelId?: string
    /** 展开态全量目标（发布详情的 runs） */
    runs?: readonly ReleaseRun[]
    /** 展开态目标总台数 */
    total?: number
    loading?: boolean
    failed?: boolean
    /** 目标台数与进度合计不一致（展开态顶部提示） */
    inconsistent?: boolean
    /** 重试按钮的无障碍名称上下文（应用名 + 版本），缺失时用通用文案 */
    appLabel?: string
    version?: string
  }>(),
  {
    mode: 'cell',
    targets: null,
    expanded: false,
    expandable: true,
    detailTo: '',
    panelId: '',
    runs: () => [],
    total: 0,
    loading: false,
    failed: false,
    inconsistent: false,
    appLabel: '',
    version: '',
  },
)

const emit = defineEmits<{ toggle: []; retry: [] }>()

const { t } = useI18n()

const count = computed(() => props.targets?.count ?? 0)
const preview = computed(() => props.targets?.preview ?? [])
const truncated = computed(() => props.targets?.truncated ?? false)
const hidden = computed(() => Math.max(0, count.value - preview.value.length))

/** 折叠态整格的读屏文案：台数 + 名称，一次性读完，不用逐条听。 */
const ariaLabel = computed(() =>
  t('release.targets.ariaLabel', {
    count: count.value,
    names: preview.value.map((target) => releaseTargetLabel(target)).join(' '),
  }),
)

const panelTotal = computed(() => (props.total > 0 ? props.total : props.runs.length))

/** 重试按钮的读屏名称：带上应用与版本，列表里多行时才分得清重试的是哪一条。 */
const retryLabel = computed(() =>
  props.appLabel
    ? t('release.targets.retryNamed', { app: props.appLabel, version: props.version })
    : t('common.retry'),
)

/** 无名条目的 title：说明为什么只有 ID（已删除或不在授权范围内），不只给一串 ID。 */
function missingNameHint(serverId: string): string {
  return t('release.targets.deletedHint', { id: serverId })
}
</script>

<template>
  <!-- 折叠态：表格单元格 / 卡片 -->
  <div v-if="mode === 'cell'" class="ls-reltargets">
    <div v-if="loading" class="ls-reltargets__list" aria-busy="true">
      <span class="ls-skeleton ls-reltargets__skeleton" />
    </div>

    <template v-else-if="failed">
      <p class="ls-reltargets__placeholder">
        <span class="ls-deploy__muted">{{ t('common.na') }}</span>
        <span>{{ t('release.targets.loadFailed') }}</span>
      </p>
      <button
        type="button"
        class="ls-btn ls-btn--small"
        :aria-label="retryLabel"
        @click="emit('retry')"
      >
        <AppIcon name="refresh" size="0.875rem" />
        {{ t('common.retry') }}
      </button>
    </template>

    <template v-else-if="!targets">
      <p class="ls-reltargets__placeholder">
        <span class="ls-deploy__muted">{{ t('common.na') }}</span>
        <span>{{ t('release.targets.unavailable') }}</span>
      </p>
    </template>

    <template v-else-if="count === 0">
      <p class="ls-reltargets__placeholder ls-deploy__muted">{{ t('release.targets.empty') }}</p>
    </template>

    <template v-else>
      <p class="ls-reltargets__count" :aria-label="ariaLabel">
        {{ t('release.targets.count', { count }) }}
      </p>
      <ul class="ls-reltargets__list">
        <li v-for="target in preview" :key="target.server_id" class="ls-reltargets__item">
          <span
            class="ls-srv-status"
            :class="`ls-srv-status--${releaseStatusTone(target.status)}`"
          >
            <span class="ls-srv-status__dot" aria-hidden="true" />
            {{ t(releaseStatusLabelKey(target.status)) }}
          </span>
          <span
            class="ls-reltargets__name"
            :class="{ 'ls-reltargets__name--id': releaseTargetNameMissing(target) }"
            :title="releaseTargetNameMissing(target) ? missingNameHint(target.server_id) : releaseTargetLabel(target)"
          >
            {{ releaseTargetLabel(target) }}
          </span>
        </li>
      </ul>
      <p v-if="truncated" class="ls-reltargets__more">
        {{ t('release.targets.more', { count: hidden }) }}
      </p>
      <button
        v-if="truncated && expandable"
        type="button"
        class="ls-btn ls-btn--small ls-reltargets__toggle"
        :aria-expanded="expanded"
        :aria-controls="panelId || undefined"
        @click="emit('toggle')"
      >
        {{ expanded ? t('common.collapse') : t('release.targets.expand', { count }) }}
      </button>
      <RouterLink
        v-else-if="truncated && detailTo"
        class="ls-btn ls-btn--small ls-reltargets__toggle"
        :to="detailTo"
      >
        {{ t('release.targets.expand', { count }) }}
      </RouterLink>
    </template>
  </div>

  <!-- 展开态：全量目标服务器（数据来自发布详情的 runs） -->
  <div v-else class="ls-reltargets ls-reltargets--expanded">
    <div class="ls-reltargets__head">
      <p class="ls-reltargets__count">{{ t('release.targets.expandedTitle', { count: panelTotal }) }}</p>
      <button type="button" class="ls-btn ls-btn--small" :aria-expanded="true" @click="emit('toggle')">
        {{ t('common.collapse') }}
      </button>
    </div>

    <p v-if="inconsistent" class="ls-inline-error" role="status">
      {{ t('release.targets.inconsistent') }}
    </p>

    <div v-if="loading" class="ls-reltargets__list" aria-busy="true">
      <span class="ls-skeleton ls-reltargets__skeleton" />
    </div>

    <template v-else-if="failed">
      <p class="ls-reltargets__placeholder">
        <span class="ls-deploy__muted">{{ t('common.na') }}</span>
        <span>{{ t('release.targets.loadFailed') }}</span>
      </p>
      <button type="button" class="ls-btn ls-btn--small" :aria-label="retryLabel" @click="emit('retry')">
        <AppIcon name="refresh" size="0.875rem" />
        {{ t('common.retry') }}
      </button>
    </template>

    <p v-else-if="runs.length === 0" class="ls-reltargets__placeholder ls-deploy__muted">
      {{ t('release.targets.empty') }}
    </p>

    <ul v-else class="ls-reltargets__list ls-reltargets__list--expanded">
      <li v-for="run in runs" :key="run.id" class="ls-reltargets__item ls-reltargets__item--expanded">
        <span class="ls-srv-status" :class="`ls-srv-status--${releaseStatusTone(run.status)}`">
          <span class="ls-srv-status__dot" aria-hidden="true" />
          {{ t(releaseStatusLabelKey(run.status)) }}
        </span>
        <span
          class="ls-reltargets__name"
          :class="{ 'ls-reltargets__name--id': !run.server_name }"
          :title="run.server_name ? releaseTargetLabel({ server_id: run.server_id, server_name: run.server_name }) : missingNameHint(run.server_id)"
        >
          {{ releaseTargetLabel({ server_id: run.server_id, server_name: run.server_name ?? '' }) }}
        </span>
        <span v-if="!run.server_name" class="ls-badge ls-badge--muted">
          {{ t('release.targets.deleted') }}
        </span>
        <span v-if="run.failed_step" class="ls-reltargets__step">
          {{ t('release.targets.failedStep', { step: run.failed_step }) }}
        </span>
        <RouterLink
          v-if="run.server_name"
          class="ls-btn ls-btn--small"
          :to="`/servers/${encodeURIComponent(run.server_id)}`"
        >
          {{ t('release.targets.openServer') }}
        </RouterLink>
      </li>
    </ul>
  </div>
</template>
