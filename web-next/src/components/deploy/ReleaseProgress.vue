<script setup lang="ts">
import { computed } from 'vue'
import AppIcon from '@/components/AppIcon.vue'
import { useI18n } from '@/i18n'
import type { Release } from '@/lib/api'
import { releaseProgressPercents, resolveReleaseProgress, type ReleaseStats } from '@/lib/deploy-domain'

/**
 * 统一「发布进度」组件（四态 + 总数）。
 *
 * 一处算、多处读：数字全部来自后端 `runs_summary`（列表）或该次发布的 run 明细
 * （详情），前端不做二次推导，也不在四个页面各写一套渲染。
 *
 * 五态（与设计稿 C1 一致）：
 * - 正常：四态数字 + 合计（+ 分段条）
 * - 空：字段缺失或 total=0 → 「—」+ 说明，**不渲染 0、不渲染条**
 * - 不一致：四态之和不等于 total → 「—」+ 说明 + 重试，不画自相矛盾的条
 * - 加载失败：请求失败（由父级传入）→ 「—」+ 说明 + 重试
 * - 加载中：骨架
 *
 * 可访问性：颜色不是唯一信息通道（标签与数字始终可见），分段条 aria-hidden；
 * 整格给一句完整的 aria-label，数字用 tabular-nums 对齐。
 */
const props = withDefaults(
  defineProps<{
    /** 该次发布；null = 页面还没有数据（骨架由 loading 表达，这里按空态渲染） */
    release?: Pick<Release, 'runs_summary' | 'runs'> | null
    /** compact = 表格单元格 / 卡片；detail = 发布详情与展开形态 */
    variant?: 'compact' | 'detail'
    loading?: boolean
    /** 请求失败（父级判定）：进度本身拿不到，显示「—」+ 重试 */
    failed?: boolean
    /** 重试按钮的无障碍名称上下文（应用名 + 版本），缺失时用通用文案 */
    appLabel?: string
    version?: string
  }>(),
  { release: null, variant: 'compact', loading: false, failed: false, appLabel: '', version: '' },
)

const emit = defineEmits<{ retry: [] }>()

const { t } = useI18n()

const resolved = computed(() => (props.release ? resolveReleaseProgress(props.release) : null))
const counts = computed<ReleaseStats | null>(() => resolved.value?.counts ?? null)

/** 能否正常渲染：有计数、不变量成立、且没有请求失败 */
const renderable = computed(
  () => !props.loading && !props.failed && counts.value !== null && (resolved.value?.consistent ?? false),
)

const percents = computed(() => (counts.value ? releaseProgressPercents(counts.value) : null))

const segments = computed(() => {
  const value = counts.value
  if (!value || value.total <= 0) return []
  return (
    [
      ['success', value.success],
      ['failed', value.failed],
      ['active', value.active],
      ['canceled', value.canceled],
    ] as const
  )
    .filter(([, count]) => count > 0)
    .map(([tone, count]) => ({ tone, count, width: `${(count / value.total) * 100}%` }))
})

const compactNumbers = computed(() => {
  const value = counts.value
  if (!value) return []
  return (
    [
      ['success', value.success],
      ['failed', value.failed],
      ['active', value.active],
      ['canceled', value.canceled],
    ] as const
  ).map(([tone, count]) => ({ tone, count, zero: count === 0 }))
})

const legendItems = computed(() => {
  const value = counts.value
  const pct = percents.value
  if (!value || !pct) return []
  return [
    { tone: 'success' as const, labelKey: 'release.progress.success', count: value.success, percent: pct.success },
    { tone: 'failed' as const, labelKey: 'release.progress.failed', count: value.failed, percent: pct.failed },
    { tone: 'active' as const, labelKey: 'release.progress.active', count: value.active, percent: pct.active },
    { tone: 'canceled' as const, labelKey: 'release.progress.canceled', count: value.canceled, percent: pct.canceled },
  ]
})

const ariaLabel = computed(() => {
  const value = counts.value
  if (!value || !renderable.value) return t('release.progress.label')
  return t('release.progress.ariaLabel', {
    success: value.success,
    failed: value.failed,
    active: value.active,
    canceled: value.canceled,
    total: value.total,
  })
})

const retryLabel = computed(() =>
  props.appLabel
    ? t('release.progress.retryNamed', { app: props.appLabel, version: props.version })
    : t('common.retry'),
)

/** 占位态文案：失败 / 不一致 / 空 三种原因要说清，用户才知道要不要重试。 */
const placeholderKey = computed(() => {
  if (props.failed) return 'release.progress.loadFailed'
  if (resolved.value && counts.value && !resolved.value.consistent) return 'release.progress.inconsistent'
  return 'release.progress.noData'
})
</script>

<template>
  <div
    v-if="loading"
    class="ls-relprogress ls-relprogress--skeleton"
    :class="`ls-relprogress--${variant}`"
    aria-busy="true"
  >
    <span class="ls-skeleton ls-relprogress__skeleton" />
  </div>

  <div
    v-else-if="renderable && counts"
    class="ls-relprogress"
    :class="`ls-relprogress--${variant}`"
    role="group"
    :aria-label="ariaLabel"
    :title="t('release.progress.canceledHint')"
  >
    <template v-if="variant === 'compact'">
      <p class="ls-relprogress__compact">
        <template v-for="(part, index) in compactNumbers" :key="part.tone">
          <span v-if="index > 0" class="ls-relprogress__sep" aria-hidden="true">/</span>
          <span class="ls-relprogress__num" :class="[`ls-relprogress__num--${part.tone}`, { 'ls-relprogress__num--zero': part.zero }]">
            {{ part.count }}
          </span>
        </template>
      </p>
      <p class="ls-relprogress__total">{{ t('release.progress.total', { count: counts.total }) }}</p>
      <span class="ls-relprogress__bar" aria-hidden="true">
        <span
          v-for="segment in segments"
          :key="segment.tone"
          class="ls-relprogress__seg"
          :class="`ls-relprogress__seg--${segment.tone}`"
          :style="{ width: segment.width }"
        />
      </span>
      <slot />
    </template>

    <template v-else>
      <p class="ls-relprogress__label">{{ t('release.progress.label') }}</p>
      <span class="ls-relprogress__bar ls-relprogress__bar--detail" aria-hidden="true">
        <span
          v-for="segment in segments"
          :key="segment.tone"
          class="ls-relprogress__seg"
          :class="`ls-relprogress__seg--${segment.tone}`"
          :style="{ width: segment.width }"
        />
      </span>
      <ul class="ls-relprogress__legend">
        <li v-for="item in legendItems" :key="item.tone" class="ls-relprogress__legend-item">
          <span class="ls-relprogress__swatch" :class="`ls-relprogress__swatch--${item.tone}`" aria-hidden="true" />
          <span>{{ t('release.progress.legendItem', { label: t(item.labelKey), count: item.count, percent: `${item.percent}%` }) }}</span>
        </li>
      </ul>
      <p class="ls-relprogress__total">{{ t('release.progress.total', { count: counts.total }) }}</p>
      <p class="ls-relprogress__hint">{{ t('release.progress.hint') }}</p>
    </template>
  </div>

  <div v-else class="ls-relprogress ls-relprogress--placeholder" :class="`ls-relprogress--${variant}`">
    <span class="ls-deploy__muted">{{ t('common.na') }}</span>
    <span class="ls-relprogress__placeholder">{{ t(placeholderKey) }}</span>
    <button
      v-if="failed || (resolved && counts && !resolved.consistent)"
      type="button"
      class="ls-btn ls-btn--small"
      :aria-label="retryLabel"
      @click="emit('retry')"
    >
      <AppIcon name="refresh" size="0.875rem" />
      {{ t('common.retry') }}
    </button>
  </div>
</template>
