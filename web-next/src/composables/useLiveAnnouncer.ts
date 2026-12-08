import { ref, watch, type Ref } from 'vue'

/**
 * 状态变更播报：把「哪些条目状态变了」翻成一句 `aria-live="polite"` 文本。
 *
 * 只播报变化，不播报首屏（首次拿到数据时只记基线），所以打开页面不会被念一整屏。
 * 同一句文本重复出现时补一个零宽字符，保证读屏仍能感知新的变化。
 */
export interface AnnouncableEntry {
  id: string
  status: string
}

export function useLiveAnnouncer<Entry extends AnnouncableEntry>(
  source: () => Entry[],
  format: (changed: Entry[]) => string,
): Ref<string> {
  const message = ref('')
  const known = new Map<string, string>()
  let primed = false

  watch(
    source,
    (entries) => {
      // 还没有数据时不记基线：否则首屏一次到位的数据会被当成「状态变化」整屏播报。
      if (entries.length === 0) return
      const changed = entries.filter((entry) => known.get(entry.id) !== entry.status)
      for (const entry of entries) known.set(entry.id, entry.status)
      if (!primed) {
        // 首屏只记基线：打开页面不播报整屏历史。
        primed = true
        return
      }
      if (changed.length === 0) return
      const next = format(changed)
      if (next === '') return
      // 同一句重复（如失败→重试→再失败）也换一次文本内容，读屏才会再播一次。
      message.value = next === message.value ? `${next}\u200b` : next
    },
    { immediate: true },
  )

  return message
}
