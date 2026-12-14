<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from '@/i18n'
import { api, type DatabaseBackupRun } from '@/lib/api'
import {
  availableRunFiles,
  backupRunState,
  runDurationLabel,
  runFileNames,
  runIsPruned,
  runResultLabel,
  runResultTone,
  runTriggerLabel,
} from '@/lib/backup-runs'
import { errorMessage } from '@/lib/errors'
import { formatBytes, formatDateTime } from '@/lib/format'

/**
 * 备份执行历史的一行（一次执行）。
 *
 * 只负责渲染与下载：状态与分页由 `DatabaseBackupHistory` + `useBackupRuns` 持有。
 * 文件是否可下载完全看后端按磁盘现状算出的 `files[].available`——保守到「不可下载
 * 就明说」（`disabled` + `aria-disabled` + 可见说明），不提供会 404 的按钮。
 */
const props = defineProps<{
  serverId: string
  configId: string
  run: DatabaseBackupRun
}>()

const { t } = useI18n()

const reasonOpen = ref(false)
const downloading = ref<string | null>(null)
const downloadError = ref<string | null>(null)

const state = () => backupRunState(props.run)

function download(fileName: string): void {
  if (downloading.value) return
  downloading.value = fileName
  downloadError.value = null
  void (async () => {
    try {
      const result = await api.downloadDatabaseBackupFile(props.serverId, props.configId, fileName)
      const url = URL.createObjectURL(result.blob)
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = result.filename
      document.body.appendChild(anchor)
      anchor.click()
      anchor.remove()
      setTimeout(() => URL.revokeObjectURL(url), 10_000)
    } catch (caught) {
      // 下载失败只落在本行：不改变历史列表，也不升级成配置区错误。
      downloadError.value = errorMessage(caught, t('server.database.failed'))
    } finally {
      downloading.value = null
    }
  })()
}
</script>

<template>
  <tr
    class="ls-db-run"
    data-testid="db-history-row"
    :data-run-id="run.id"
    :data-run-state="state()"
  >
    <td>{{ runTriggerLabel(run.trigger) }}</td>
    <td class="ls-db-run__time">
      <span>{{ formatDateTime(run.started_at) }}</span>
      <span class="ls-db-run__timeEnd">{{ formatDateTime(run.finished_at) }}</span>
    </td>
    <td class="ls-db-run__duration">
      <span
        v-if="run.result === 'running'"
        class="ls-spinner ls-db-run__spinner"
        aria-hidden="true"
      />
      {{ runDurationLabel(run) }}
    </td>
    <td>
      <span class="ls-badge" :class="`ls-badge--${runResultTone(run)}`">{{ runResultLabel(run) }}</span>
      <span
        v-if="runIsPruned(run)"
        class="ls-badge ls-badge--muted ls-db-run__pruned"
        :title="t('server.database.history.fileCleanedHint')"
      >
        {{ t('server.database.history.result.pruned') }}
      </span>
    </td>
    <td class="ls-db-run__files">
      <template v-if="runFileNames(run).length > 0">
        <span
          v-for="name in runFileNames(run)"
          :key="name"
          class="ls-db-run__file"
          :class="{ 'ls-db-run__file--gone': runIsPruned(run) }"
        >
          {{ name }}
        </span>
      </template>
      <span v-else class="ls-deploy__muted">{{ t('common.na') }}</span>
    </td>
    <td class="ls-db-run__size">{{ run.size_bytes > 0 ? formatBytes(run.size_bytes) : t('common.na') }}</td>
    <td class="ls-db-run__reasonCell">
      <template v-if="run.error">
        <p class="ls-db-run__reason" :class="{ 'ls-db-run__reason--open': reasonOpen }">{{ run.error }}</p>
        <button
          class="ls-btn ls-btn--small ls-db-run__reasonToggle"
          type="button"
          :aria-expanded="reasonOpen"
          :data-testid="`db-history-reason-${run.id}`"
          @click="reasonOpen = !reasonOpen"
        >
          {{ reasonOpen ? t('server.database.history.reasonCollapse') : t('server.database.history.reasonExpand') }}
        </button>
      </template>
      <span v-else class="ls-deploy__muted">{{ t('common.na') }}</span>
    </td>
    <td class="ls-db-run__actions">
      <template v-if="availableRunFiles(run).length > 0">
        <button
          v-for="file in availableRunFiles(run)"
          :key="file.name"
          class="ls-btn ls-btn--small"
          type="button"
          :disabled="downloading !== null"
          :aria-busy="downloading === file.name"
          :aria-label="t('server.database.history.downloadNamed', { name: file.name })"
          data-testid="db-history-download"
          @click="download(file.name)"
        >
          {{ t('server.database.history.download') }}
        </button>
      </template>
      <template v-else-if="run.files.length > 0">
        <button
          class="ls-btn ls-btn--small"
          type="button"
          disabled
          aria-disabled="true"
          :title="t('server.database.history.fileCleanedHint')"
          :aria-label="t('server.database.history.downloadDisabled')"
          data-testid="db-history-download-disabled"
        >
          {{ t('server.database.history.download') }}
        </button>
        <span class="ls-field__hint ls-db-run__cleanedHint">
          {{ t('server.database.history.fileCleaned') }}
        </span>
      </template>
      <span v-else class="ls-deploy__muted">{{ t('common.na') }}</span>
      <p v-if="downloadError" class="ls-inline-error" role="alert">{{ downloadError }}</p>
    </td>
  </tr>
</template>

<style scoped>
.ls-db-run__time {
  display: flex;
  flex-direction: column;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.ls-db-run__timeEnd {
  color: var(--ls-text-subtle);
  font-size: var(--ls-text-2xs);
}

.ls-db-run__duration {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.ls-db-run__spinner {
  margin-right: var(--ls-space-1);
}

.ls-db-run__pruned {
  margin-left: var(--ls-space-1);
}

.ls-db-run__files {
  display: flex;
  flex-direction: column;
  gap: 2px;
  overflow-wrap: anywhere;
}

.ls-db-run__file--gone {
  color: var(--ls-text-subtle);
  text-decoration: line-through;
}

.ls-db-run__size {
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

/* 失败原因默认单行截断：整段 mysqldump 报错会把表格撑爆。 */
.ls-db-run__reason {
  display: -webkit-box;
  margin: 0;
  overflow: hidden;
  overflow-wrap: anywhere;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 1;
  line-clamp: 1;
}

.ls-db-run__reason--open {
  display: block;
  overflow: visible;
  -webkit-line-clamp: unset;
  line-clamp: unset;
}

.ls-db-run__reasonToggle {
  margin-top: 2px;
}

.ls-db-run__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--ls-space-1);
}

.ls-db-run__cleanedHint {
  display: inline;
}
</style>
