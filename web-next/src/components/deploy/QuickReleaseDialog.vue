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
const error = ref<string | null>(null)

watch(
  () => props.open,
  async (open) => {
    if (!open) return
    error.value = null
    optionsLoading.value = true
    try {
      const [nextTemplates, nextServers] = await Promise.all([api.templates(), api.servers()])
      templates.value = nextTemplates
      servers.value = nextServers
    } catch (caught) {
      error.value = errorMessage(caught, t('apps.releaseForm.optionsFailed'))
    } finally {
      optionsLoading.value = false
    }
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
    :busy="busy || optionsLoading"
    :error="error"
    @submit="submit"
    @close="emit('close')"
  />
</template>
