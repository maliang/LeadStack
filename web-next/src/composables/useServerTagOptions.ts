import { computed, ref, type Ref } from 'vue'
import { api, type Server } from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { t } from '@/i18n'
import { collectTagOptions } from './useServers'

/**
 * 服务器标签候选值的轻量数据 owner（应用表单多选 + 应用详情命中判定共用）。
 *
 * 与 useServers 的区别：这里只拉一次 `GET /servers`，**不轮询、不合并状态快照**——
 * 应用表单/详情只关心 `tags`，多余请求与 10s 轮询都属于服务器页自己的职责。
 * 三个消费方各持一份实例，互不影响失败态：标签候选没拉到不能拖住发布弹窗。
 */
export interface UseServerTagOptions {
  /** 授权范围内的全部服务器（M 的口径） */
  servers: Ref<Server[]>
  /** 候选项：现有服务器标签去重后按字典序（collectTagOptions 唯一实现） */
  tags: Ref<string[]>
  loading: Ref<boolean>
  /** 至少成功拉过一次：区分「还没加载」与「真的没有标签」 */
  loaded: Ref<boolean>
  error: Ref<string | null>
  refresh: () => Promise<void>
}

export function useServerTagOptions(): UseServerTagOptions {
  const servers = ref<Server[]>([])
  const tags = computed(() => collectTagOptions(servers.value))
  const loading = ref(false)
  const loaded = ref(false)
  const error = ref<string | null>(null)
  let inflight: Promise<void> | null = null

  const refresh = (): Promise<void> => {
    if (inflight) return inflight
    loading.value = true
    error.value = null
    inflight = (async () => {
      try {
        servers.value = await api.servers()
        loaded.value = true
      } catch (caught) {
        // 失败不清空已拿到的候选：重试成功后覆盖即可。
        error.value = errorMessage(caught, t('apps.form.serverTagsLoadFailed'))
      } finally {
        loading.value = false
        inflight = null
      }
    })()
    return inflight
  }

  return { servers, tags, loading, loaded, error, refresh }
}
