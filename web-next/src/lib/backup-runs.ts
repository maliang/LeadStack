import { t } from '@/i18n'
import type { DatabaseBackupRun, DatabaseBackupRunFile } from './api'
import { formatUptime } from './format'

/**
 * 备份执行历史的展示口径（纯函数，UI 与冒烟共用；不在这里发请求）。
 *
 * 「文件已清理」不是后端 `result` 的一种，而是 success 的一个降级：历史条目
 * 永久保留，磁盘文件被保留策略删掉后 `files[].available` 全为 false。
 * 因此这里单独给出 `pruned` 状态，供 UI 在同一条目上同时标注「成功 + 文件已清理」。
 */

export type BackupRunState = 'success' | 'failed' | 'running' | 'pruned' | 'unknown'

/** 结果四态 + 未知值兜底；`pruned` 只在 success 且所有产物都不可下载时出现。 */
export function backupRunState(run: DatabaseBackupRun): BackupRunState {
  switch (run.result) {
    case 'success':
      return runIsPruned(run) ? 'pruned' : 'success'
    case 'failed':
      return 'failed'
    case 'running':
      return 'running'
    default:
      return 'unknown'
  }
}

/** 该次执行的产物是否已全部被清理（没有任何可下载文件）。 */
export function runIsPruned(run: DatabaseBackupRun): boolean {
  return run.files.length > 0 && run.files.every((file) => !file.available)
}

/** 可下载的产物（仅现存文件可下载）；后端没给 files 时为空。 */
export function availableRunFiles(run: DatabaseBackupRun): DatabaseBackupRunFile[] {
  return run.files.filter((file) => file.available)
}

/** 行内展示的文件名：优先 files（一次执行可能多个库），旧记录退回 file_name。 */
export function runFileNames(run: DatabaseBackupRun): string[] {
  if (run.files.length > 0) return run.files.map((file) => file.name).filter((name) => name !== '')
  return run.file_name ? [run.file_name] : []
}

/** 触发方式：未知值原样展示（后端将来可能扩展），不吞掉信息。 */
export function runTriggerLabel(trigger: string): string {
  switch (trigger) {
    case 'manual':
      return t('server.database.history.trigger.manual')
    case 'scheduled':
      return t('server.database.history.trigger.scheduled')
    default:
      return trigger.trim() === '' ? t('common.na') : trigger
  }
}

/** 结果文案：「文件已清理」是成功条目的附加标注（行内另有灰徽标），不替代成功本身。 */
export function runResultLabel(run: DatabaseBackupRun): string {
  switch (backupRunState(run)) {
    case 'success':
    case 'pruned':
      return t('server.database.history.result.success')
    case 'failed':
      return t('server.database.history.result.failed')
    case 'running':
      return t('server.database.history.result.running')
    default:
      return run.result.trim() === '' ? t('common.na') : run.result
  }
}

/** 结果徽标色调：pruned 沿用成功色（备份本身是成功的），灰徽标另行标注。 */
export function runResultTone(run: DatabaseBackupRun): 'success' | 'danger' | 'warning' | 'muted' {
  switch (backupRunState(run)) {
    case 'success':
    case 'pruned':
      return 'success'
    case 'failed':
      return 'danger'
    case 'running':
      return 'warning'
    default:
      return 'muted'
  }
}

/**
 * 耗时：终态用后端 `duration_ms`；运行中用「已运行 X」（按 started_at 折算）。
 * 起止时间缺失时给「—」，不显示 0。
 */
export function runDurationLabel(run: DatabaseBackupRun, now: number = Date.now()): string {
  if (run.result === 'running') {
    if (!run.started_at || run.started_at > now) return t('common.na')
    return t('server.database.history.runningFor', {
      duration: formatUptime(Math.floor((now - run.started_at) / 1000)),
    })
  }
  if (run.duration_ms === null || run.duration_ms < 0) return t('common.na')
  return formatUptime(Math.floor(run.duration_ms / 1000))
}
