<script setup lang="ts">
import { ref, watch } from 'vue'
import ReleaseFormDialog from '@/components/deploy/ReleaseFormDialog.vue'
import { api, type AppItem, type CreateReleasePayload, type DeployTemplate, type Release, type Server } from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { useI18n } from '@/i18n'

/** 从应用页直接发起发布：在本页加载选项并创建，不跳转到发布记录页。 */
const props = defineProps<{
  open: boolean
  apps: AppItem[]
  initialAppId: string
}>()

const emit = defineEmits<{
  (event: 'created', release: Release): void
  (event: 'close'): void
}>()

const { t } = useI18n()
const templates = ref<DeployTemplate[]>([])
const servers = ref<Server[]>([])
const busy = ref(false)
const optionsLoading = ref(false)
const optionsLoaded = ref(false)
const optionsFailed = ref(false)
const error = ref<string | null>(null)

/**
 * 拉发布选项（模板 + 服务器）。失败时把 optionsFailed 置位，让发布弹窗进入
 * 「目标服务器列表加载失败 + 重试」态，而不是把空列表误判成「没有可用服务器」。
 */
async function loadOptions(): Promise<void> {
  if (optionsLoading.value) return
  error.value = null
  optionsFailed.value = false
  optionsLoading.value = true
  try {
    const [nextTemplates, nextServers] = await Promise.all([api.templates(), api.servers()])
    templates.value = nextTemplates
    servers.value = nextServers
  } catch (caught) {
    optionsFailed.value = true
    error.value = errorMessage(caught, t('apps.releaseForm.optionsFailed'))
  } finally {
    optionsLoading.value = false
    optionsLoaded.value = true
  }
}

watch(
  () => props.open,
  (open) => {
    if (!open) return
    void loadOptions()
  },
)

async function submit(payload: CreateReleasePayload): Promise<void> {
  if (busy.value) return
  busy.value = true
  error.value = null
  try {
    const created = await api.createRelease(payload)
    emit('created', created.release)
    emit('close')
  } catch (caught) {
    error.value = errorMessage(caught, t('apps.releaseForm.createFailed'))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ReleaseFormDialog
    :open="open"
    :apps="apps"
    :templates="templates"
    :servers="servers"
    :initial-app-id="initialAppId"
    :busy="busy"
    :error="error"
    :options-loading="optionsLoading"
    :options-loaded="optionsLoaded"
    :options-failed="optionsFailed"
    @submit="submit"
    @retry-options="loadOptions"
    @close="emit('close')"
  />
</template>
