<script setup lang="ts">
import { computed, watch } from 'vue'
import AppIcon from '@/components/AppIcon.vue'
import DatabaseBackupRunRow from '@/components/server-detail/DatabaseBackupRunRow.vue'
import { useBackupRuns } from '@/composables/useBackupRuns'
import { useI18n } from '@/i18n'

/**
 * 一个备份配置下的「执行历史」区（展示层）。
 *
 * 状态在 `useBackupRuns` 里（游标分页 + 追加 + 去重），这里只渲染五态：
 * 无权限 / 加载中 / 失败（可重试）/ 空 / 列表 + 「加载更多」。
 * 历史请求的成败只影响本区——配置表单与「立即执行」的通道互不牵连。
 */
const props = defineProps<{
  serverId: string
  configId: string
  /** 配置的库名列表，用于区块 aria-label（同页多个配置要能区分）。 */
  databases: string[]
  /** 读权限（server.read）：缺失时零请求，只给说明。 */
  canRead: boolean
  /** 外部触发重读（执行备份成功后让新记录立刻出现）。 */
  reloadKey?: number
}>()

const { t } = useI18n()

const { runs, loading, loaded, error, hasMore, loadingMore, moreError, load, loadMore } = useBackupRuns({
  serverId: () => props.serverId,
  configId: () => props.configId,
  canRead: () => props.canRead,
  pageSize: 20,
})

const configLabel = computed(() => props.databases.join(', '))

const countLabel = computed(() =>
  hasMore.value
    ? t('server.database.history.loadedCount', { count: runs.value.length })
    : t('server.database.history.loadedAll', { count: runs.value.length }),
)

// 执行备份成功后页码归零重读：否则用户点了「立即执行」看不到新记录。
watch(
  () => props.reloadKey ?? 0,
  (next, prev) => {
    if (next === prev) return
    void load()
  },
)
</script>

<template>
  <section
    class="ls-db-history"
    :aria-label="t('server.database.history.ariaLabel', { config: configLabel })"
    :data-config-id="configId"
    data-testid="db-history"
  >
    <header class="ls-db-history__head">
      <h4 class="ls-db-history__title">
        <AppIcon name="clock" size="0.875rem" />
        {{ t('server.database.history.title') }}
      </h4>
      <p class="ls-field__hint">{{ t('server.database.history.hint') }}</p>
    </header>

    <!-- 无 server.read：不发请求，只给说明（与「发布」tab 同模式）。 -->
    <div
      v-if="!canRead"
      class="ls-banner ls-banner--warning"
      role="status"
      data-testid="db-history-no-permission"
    >
      <div class="ls-banner__body">
        <p class="ls-banner__title">{{ t('server.database.history.needReadTitle') }}</p>
        <p class="ls-banner__text">{{ t('server.database.history.needReadText') }}</p>
      </div>
    </div>

    <div v-else-if="loading" class="ls-db-history__skeleton" role="status" :aria-label="t('common.loading')">
      <span v-for="index in 3" :key="index" class="ls-skeleton ls-db-history__skeletonRow" />
    </div>

    <!-- 历史区块级错误：只在本区，配置表单与「立即执行」不受影响。 -->
    <div v-else-if="error" class="ls-notice ls-notice--error" role="alert" data-testid="db-history-error">
      <div class="ls-notice__body">
        <p class="ls-notice__title">{{ t('server.database.history.loadFailed') }}</p>
        <p class="ls-notice__text">{{ error }}</p>
      </div>
      <button class="ls-btn ls-btn--small" type="button" data-testid="db-history-retry" @click="load()">
        {{ t('common.retry') }}
      </button>
    </div>

    <div v-else-if="loaded && runs.length === 0" class="ls-empty" role="status" data-testid="db-history-empty">
      <AppIcon name="archive" size="1.25rem" />
      <p class="ls-empty__title">{{ t('server.database.history.emptyTitle') }}</p>
      <p class="ls-empty__text">{{ t('server.database.history.emptyText') }}</p>
    </div>

    <template v-else-if="runs.length > 0">
      <div class="ls-table-scroll">
        <table class="ls-table ls-db-history__table" data-testid="db-history-table">
          <thead>
            <tr>
              <th scope="col">{{ t('server.database.history.col.trigger') }}</th>
              <th scope="col">{{ t('server.database.history.col.startedAt') }}</th>
              <th scope="col">{{ t('server.database.history.col.duration') }}</th>
              <th scope="col">{{ t('server.database.history.col.result') }}</th>
              <th scope="col">{{ t('server.database.history.col.file') }}</th>
              <th scope="col">{{ t('server.database.history.col.size') }}</th>
              <th scope="col">{{ t('server.database.history.col.reason') }}</th>
              <th scope="col" class="ls-deploy__actions-col">{{ t('common.actions') }}</th>
            </tr>
          </thead>
          <tbody>
            <DatabaseBackupRunRow
              v-for="run in runs"
              :key="run.id"
              :server-id="serverId"
              :config-id="configId"
              :run="run"
            />
          </tbody>
        </table>
      </div>

      <div class="ls-adminpage__pager ls-db-history__pager">
        <p class="ls-adminpage__pager-info" aria-live="polite" data-testid="db-history-count">
          {{ countLabel }}
        </p>
        <p v-if="moreError" class="ls-inline-error" role="alert" data-testid="db-history-more-error">
          {{ moreError }}
          <button type="button" class="ls-btn ls-btn--small" @click="loadMore()">{{ t('common.retry') }}</button>
        </p>
        <button
          v-if="hasMore"
          class="ls-btn ls-btn--small"
          type="button"
          :disabled="loadingMore"
          :aria-busy="loadingMore"
          data-testid="db-history-load-more"
          @click="loadMore()"
        >
          <span v-if="loadingMore" class="ls-spinner" aria-hidden="true" />
          {{ loadingMore ? t('server.database.history.loadingMore') : t('server.database.history.loadMore') }}
        </button>
      </div>
    </template>
  </section>
</template>

<style scoped>
.ls-db-history {
  margin-top: var(--ls-space-3);
  padding-top: var(--ls-space-2);
  border-top: 1px dashed var(--ls-border);
}

.ls-db-history__head {
  display: flex;
  flex-direction: column;
  gap: 2px;
  margin-bottom: var(--ls-space-2);
}

.ls-db-history__title {
  display: flex;
  align-items: center;
  gap: var(--ls-space-1);
  margin: 0;
  color: var(--ls-text);
  font: 600 var(--ls-text-sm) / 1.4 var(--ls-font-sans);
}

.ls-db-history__table {
  min-width: 56rem;
}

.ls-db-history__pager {
  flex-wrap: wrap;
  margin-top: var(--ls-space-2);
}

.ls-db-history__skeleton {
  display: flex;
  flex-direction: column;
  gap: var(--ls-space-2);
}

.ls-db-history__skeletonRow {
  display: block;
  height: 1.75rem;
  border-radius: var(--ls-radius-sm);
}
</style>
