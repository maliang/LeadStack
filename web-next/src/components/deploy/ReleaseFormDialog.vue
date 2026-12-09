<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import AppSelect from '@/components/AppSelect.vue'
import AppIcon from '@/components/AppIcon.vue'
import { api, type AppItem, type DeployTemplate, type ReleasePreview, type Server } from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import {
  appHasInlineRecipe,
  canaryMaxFor,
  emptyReleaseForm,
  RELEASE_TARGETS_BLOCKED_ID,
  reconcileReleaseTargetIds,
  releasePayloadFromForm,
  resolveReleaseTargets,
  validateReleaseForm,
  type ReleaseFormErrors,
  type ReleaseFormValues,
} from '@/lib/deploy-domain'
import { useI18n } from '@/i18n'
import ModalDialog from './ModalDialog.vue'

/**
 * 发起发布：应用 / 版本 / 模板 / 目标服务器 / 灰度策略，先「预览计划」再提交。
 * 预览是只读请求（POST /releases/preview），失败不阻断修改表单，但提交前必过校验。
 *
 * 目标服务器区按应用的 `server_tags` 三态渲染（未绑定 / 正常 / 无命中），
 * 判据全部在 `resolveReleaseTargets` 纯函数里，两个入口（发布记录页 / 应用内快速发布）共用。
 */
const props = withDefaults(
  defineProps<{
    open: boolean
    apps: AppItem[]
    templates: DeployTemplate[]
    servers: Server[]
    initialAppId?: string
    busy?: boolean
    error?: string | null
    /** 选项加载中：先于一切空态判断，避免把「还没加载」误读成「没有可用服务器」 */
    optionsLoading?: boolean
    /** 选项至少成功拉过一次 */
    optionsLoaded?: boolean
    /** 选项加载失败 */
    optionsFailed?: boolean
  }>(),
  {
    initialAppId: '',
    busy: false,
    error: null,
    optionsLoading: false,
    optionsLoaded: true,
    optionsFailed: false,
  },
)

const emit = defineEmits<{
  (event: 'submit', payload: ReturnType<typeof releasePayloadFromForm>): void
  (event: 'close'): void
  (event: 'retry-options'): void
}>()

const { t } = useI18n()
const form = reactive<ReleaseFormValues>(emptyReleaseForm())
const errors = ref<ReleaseFormErrors>({})
const attempted = ref(false)

const selectedApp = computed(() => props.apps.find((app) => app.id === form.appId) ?? null)

/**
 * 目标服务器三态/计数/阻断的唯一口径。
 * 还没拉过选项时一律算「加载中」：直接当作加载完会把 0 台误报成 T4「没有可用服务器」。
 */
const targets = computed(() =>
  resolveReleaseTargets({
    appId: form.appId,
    appServerTags: selectedApp.value?.server_tags ?? [],
    servers: props.servers,
    optionsLoading: props.optionsLoading || (!props.optionsLoaded && !props.optionsFailed),
    optionsFailed: props.optionsFailed,
  }),
)

/** 标签命中提示里的标签串（中文用顿号，英文用逗号；越出代码用分隔符键） */
const targetTagList = computed(() => targets.value.tags.join(t('apps.releaseForm.targetsTagSeparator')))

/** 切换应用后一次性提示「已清除 n 台」，只在本次重算发生过清理时出现 */
const clearedCount = ref(0)
/** 上一次已结算的 appId：对话框打开时的初始赋值不算「切换应用」 */
let lastAppId = ''
const useInlineRecipe = computed(() => Boolean(selectedApp.value && appHasInlineRecipe(selectedApp.value)))
const isScriptOnly = computed(() => selectedApp.value?.deploy_mode === 'script')
const preview = ref<ReleasePreview | null>(null)
const previewing = ref(false)
const previewError = ref<string | null>(null)
const artifactInput = ref<HTMLInputElement | null>(null)
const artifactUploading = ref(false)
const artifactError = ref<string | null>(null)
const artifactName = ref('')
const advancedOpen = ref(false)

function autoVersion(): string {
  const now = new Date()
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}${pad(now.getSeconds())}`
}

watch(
  () => props.open,
  (open) => {
    if (!open) return
    Object.assign(form, emptyReleaseForm(props.initialAppId))
    form.version = autoVersion()
    errors.value = {}
    attempted.value = false
    preview.value = null
    previewError.value = null
    artifactError.value = null
    artifactName.value = ''
    artifactUploading.value = false
    advancedOpen.value = false
    clearedCount.value = 0
    lastAppId = form.appId
    if (artifactInput.value) artifactInput.value.value = ''
  },
  { immediate: true },
)

/**
 * 切换应用时目标列表重算，并把已勾选但不匹配的服务器清掉——
 * 不能带着隐性越界目标提交（后端的标签校验会直接 400）。
 */
watch(
  () => form.appId,
  (next) => {
    if (next === lastAppId) return
    lastAppId = next
    const nextIds = reconcileReleaseTargetIds(form.serverIds, targets.value.available)
    if (nextIds.removed > 0) form.serverIds = nextIds.ids
    clearedCount.value = nextIds.removed
    if (form.serverIds.length < 2 && form.strategy === 'canary') form.strategy = 'all'
    // 应用变了，旧预览结果不再对应新目标
    preview.value = null
    previewError.value = null
  },
)

const canaryMax = computed(() => canaryMaxFor(form.serverIds.length))
const canaryDisabled = computed(() => form.serverIds.length < 2)

function toggleServer(id: string): void {
  const index = form.serverIds.indexOf(id)
  if (index === -1) form.serverIds.push(id)
  else form.serverIds.splice(index, 1)
  if (form.serverIds.length < 2 && form.strategy === 'canary') form.strategy = 'all'
}

function pickArtifact(): void {
  artifactInput.value?.click()
}

async function onArtifactFile(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || artifactUploading.value) return
  artifactUploading.value = true
  artifactError.value = null
  try {
    const artifact = await api.uploadArtifact(file)
    form.artifactId = artifact.id
    artifactName.value = `${file.name} · ${(file.size / 1024 / 1024).toFixed(1)} MiB`
  } catch (caught) {
    artifactError.value = errorMessage(caught, t('apps.releaseForm.artifactUploadFailed'))
  } finally {
    artifactUploading.value = false
  }
}

function formErrors(): ReturnType<typeof validateReleaseForm> {
  const found = validateReleaseForm(form)
  if (!useInlineRecipe.value && form.templateId.trim() === '') {
    found.templateId = 'apps.releaseForm.templateRequired'
  }
  return found
}

function previewPayload(): { app_id: string; template_id: string; version: string; artifact_id?: string; server_ids: string[] } {
  return {
    app_id: form.appId.trim(),
    template_id: form.templateId.trim(),
    version: form.version.trim(),
    artifact_id: form.artifactId.trim() || undefined,
    server_ids: form.serverIds.slice(),
  }
}

async function runPreview(): Promise<void> {
  previewError.value = null
  const found = formErrors()
  errors.value = found
  attempted.value = true
  if (targets.value.blocked) return
  if (found.appId || found.version || found.templateId || found.serverIds) return
  previewing.value = true
  try {
    preview.value = await api.previewRelease(previewPayload())
  } catch (caught) {
    preview.value = null
    previewError.value = errorMessage(caught, t('apps.releaseForm.previewFailed'))
  } finally {
    previewing.value = false
  }
}

function submit(): void {
  if (targets.value.blocked) return
  attempted.value = true
  const found = formErrors()
  errors.value = found
  if (Object.keys(found).length > 0) return
  emit('submit', releasePayloadFromForm(form))
}
</script>

<template>
  <ModalDialog
    :open="open"
    :title="t('apps.releaseForm.title')"
    :description="t('apps.releaseForm.description')"
    test-id="release-form-dialog"
    @close="emit('close')"
  >
    <form class="ls-form" novalidate @submit.prevent="submit">
      <label class="ls-field" for="release-form-app">
        <span class="ls-field__label">{{ t('apps.releaseForm.app') }}</span>
        <AppSelect id="release-form-app" v-model="form.appId" class="ls-input">
          <option value="">{{ t('apps.releaseForm.appPlaceholder') }}</option>
          <option v-for="app in apps" :key="app.id" :value="app.id">{{ app.name }}</option>
        </AppSelect>
        <span v-if="errors.appId" class="ls-field__error" role="alert">{{ t(errors.appId) }}</span>
      </label>
      <div class="ls-form__row">
        <label class="ls-field" for="release-form-version">
          <span class="ls-field__label">{{ t('apps.releaseForm.version') }}</span>
          <input id="release-form-version" v-model="form.version" class="ls-input" type="text" autocomplete="off" />
          <span v-if="errors.version" class="ls-field__error" role="alert">{{ t(errors.version) }}</span>
        </label>
        <div v-if="useInlineRecipe" class="ls-field">
          <span class="ls-field__label">{{ t('apps.releaseForm.template') }}</span>
          <p class="ls-field__hint">{{ t('apps.releaseForm.inlineRecipeHint') }}</p>
        </div>
        <label v-else class="ls-field" for="release-form-template">
          <span class="ls-field__label">{{ t('apps.releaseForm.template') }}</span>
          <AppSelect id="release-form-template" v-model="form.templateId" class="ls-input">
            <option value="">{{ t('apps.releaseForm.templatePlaceholder') }}</option>
            <option v-for="template in templates" :key="template.id" :value="template.id">
              {{ template.name }}（{{ template.kind }}）
            </option>
          </AppSelect>
          <span v-if="errors.templateId" class="ls-field__error" role="alert">{{ t(errors.templateId) }}</span>
        </label>
      </div>
      <label v-if="!isScriptOnly" class="ls-field" for="release-form-artifact">
        <span class="ls-field__label">{{ t('apps.releaseForm.artifact') }}</span>
        <div class="ls-inline-actions">
          <input id="release-form-artifact" v-model="form.artifactId" class="ls-input" type="text" autocomplete="off" />
          <button id="release-form-artifact-upload" class="ls-btn" type="button" :disabled="artifactUploading" :aria-busy="artifactUploading" @click="pickArtifact">
            <span v-if="artifactUploading" class="ls-spinner" aria-hidden="true" />
            <AppIcon v-else name="plus" size="0.875rem" />
            {{ artifactUploading ? t('apps.releaseForm.artifactUploading') : t('apps.releaseForm.artifactUpload') }}
          </button>
          <input ref="artifactInput" class="ls-srv-files__file" type="file" @change="onArtifactFile" />
        </div>
        <span v-if="artifactName" class="ls-field__hint">{{ artifactName }}</span>
        <span v-if="artifactError" class="ls-field__error" role="alert">{{ artifactError }}</span>
        <span v-else class="ls-field__hint">{{ t('apps.releaseForm.artifactHint') }}</span>
      </label>

      <fieldset class="ls-form__group">
        <legend class="ls-field__label">{{ t('apps.releaseForm.targets') }}</legend>

        <!-- T1 正常态：只列命中服务器 -->
        <p v-if="targets.state === 'matched'" class="ls-field__hint" data-testid="release-targets-hint">
          {{ t('apps.releaseForm.targetsTagHint', { tags: targetTagList }) }}
        </p>
        <!-- T6 未选应用 -->
        <p v-else-if="targets.state === 'no-app'" class="ls-field__hint">{{ t('apps.releaseForm.targetsPickApp') }}</p>
        <!-- T5 选项加载中 -->
        <div
          v-else-if="targets.state === 'loading'"
          class="ls-modal__choices ls-modal__choices--scroll"
          aria-busy="true"
          data-testid="release-targets-loading"
        >
          <div v-for="n in 3" :key="n" class="ls-skeleton ls-release-form__skeleton" />
        </div>
        <!-- T7 选项加载失败 -->
        <div
          v-else-if="targets.state === 'load-failed'"
          :id="RELEASE_TARGETS_BLOCKED_ID"
          class="ls-notice ls-notice--error"
          role="alert"
          data-testid="release-targets-load-failed"
        >
          <p class="ls-notice__title">{{ t('apps.releaseForm.targetsLoadFailedTitle') }}</p>
          <p class="ls-notice__text">{{ error || t('apps.releaseForm.optionsFailed') }}</p>
          <button type="button" class="ls-notice__action" @click="emit('retry-options')">
            {{ t('common.retry') }}
          </button>
        </div>
        <!-- T4 授权范围内没有服务器（与 T3 成因不同，文案必须分开） -->
        <div
          v-else-if="targets.state === 'no-servers'"
          :id="RELEASE_TARGETS_BLOCKED_ID"
          class="ls-banner ls-banner--warning"
          role="alert"
          data-testid="release-targets-no-servers"
        >
          <AppIcon name="alert-triangle" size="1rem" />
          <div class="ls-banner__body">
            <p class="ls-banner__title">{{ t('apps.releaseForm.targetsNoServersTitle') }}</p>
            <p class="ls-banner__text">{{ t('apps.releaseForm.targetsNoServersText') }}</p>
          </div>
        </div>
        <!-- T2 未绑定标签：退化到全部服务器 -->
        <div v-else-if="targets.state === 'unbound'" class="ls-notice" role="status" data-testid="release-targets-unbound">
          <p class="ls-notice__title">{{ t('apps.releaseForm.targetsUnboundTitle') }}</p>
          <p class="ls-notice__text">{{ t('apps.releaseForm.targetsUnboundText') }}</p>
        </div>
        <!-- T3 标签无命中 -->
        <div
          v-else
          :id="RELEASE_TARGETS_BLOCKED_ID"
          class="ls-banner ls-banner--warning"
          role="alert"
          data-testid="release-targets-no-match"
        >
          <AppIcon name="alert-triangle" size="1rem" />
          <div class="ls-banner__body">
            <p class="ls-banner__title">{{ t('apps.releaseForm.targetsNoMatchTitle') }}</p>
            <p class="ls-banner__text">{{ t('apps.releaseForm.targetsNoMatchText', { tags: targetTagList }) }}</p>
          </div>
        </div>

        <ul
          v-if="targets.state === 'matched' || targets.state === 'unbound'"
          class="ls-modal__choices ls-modal__choices--scroll"
          data-testid="release-targets"
        >
          <li v-for="server in targets.available" :key="server.id">
            <label class="ls-modal__choice">
              <input
                type="checkbox"
                :checked="form.serverIds.includes(server.id)"
                :value="server.id"
                @change="toggleServer(server.id)"
              />
              <span class="ls-modal__choice-main">{{ server.name }}</span>
              <span class="ls-modal__choice-meta">{{ server.host }}</span>
            </label>
          </li>
        </ul>

        <p
          v-if="targets.state === 'matched'"
          class="ls-deploy__count"
          aria-live="polite"
          data-testid="release-targets-count"
        >
          {{ t('apps.releaseForm.targetsCount', { available: targets.hitCount, total: targets.total }) }}
        </p>
        <p
          v-else-if="targets.state === 'unbound'"
          class="ls-deploy__count"
          aria-live="polite"
          data-testid="release-targets-count"
        >
          {{ t('apps.releaseForm.targetsTotalOnly', { total: targets.total }) }}
        </p>
        <p v-if="targets.state === 'matched' && targets.hitCount < targets.total" class="ls-field__hint">
          {{ t('apps.releaseForm.targetsCountHint') }}
        </p>
        <p v-if="clearedCount > 0" class="ls-field__hint" role="status" data-testid="release-targets-cleared">
          {{ t('apps.releaseForm.targetsCleared', { count: clearedCount }) }}
        </p>
        <span v-if="errors.serverIds" class="ls-field__error" role="alert">{{ t(errors.serverIds) }}</span>
      </fieldset>

      <button
        id="release-form-advanced"
        class="ls-btn ls-btn--small ls-release-form__advanced"
        type="button"
        :aria-expanded="advancedOpen"
        @click="advancedOpen = !advancedOpen"
      >
        {{ advancedOpen ? t('apps.releaseForm.hideAdvanced') : t('apps.releaseForm.advanced') }}
      </button>
      <fieldset v-if="advancedOpen" class="ls-form__group">
        <legend class="ls-field__label">{{ t('release.strategy') }}</legend>
        <label class="ls-modal__choice">
          <input v-model="form.strategy" type="radio" value="all" name="release-strategy" />
          <span class="ls-modal__choice-main">{{ t('release.strategyAll') }}</span>
        </label>
        <label class="ls-modal__choice">
          <input
            v-model="form.strategy"
            type="radio"
            value="canary"
            name="release-strategy"
            :disabled="canaryDisabled"
          />
          <span class="ls-modal__choice-main">{{ t('release.strategyCanary') }}</span>
          <span class="ls-modal__choice-meta">
            {{ canaryDisabled ? t('release.canaryDisabled') : t('release.canaryCount') + ' ' + canaryMax }}
          </span>
        </label>
        <div v-if="form.strategy === 'canary'" class="ls-form__row">
          <label class="ls-field" for="release-form-canary">
            <span class="ls-field__label">{{ t('release.canaryCount') }}</span>
            <input id="release-form-canary" v-model="form.canaryCount" class="ls-input" type="number" min="1" />
            <span v-if="errors.canaryCount" class="ls-field__error" role="alert">{{ t(errors.canaryCount) }}</span>
          </label>
          <label class="ls-field" for="release-form-hold">
            <span class="ls-field__label">{{ t('release.holdMinutes') }}</span>
            <input id="release-form-hold" v-model="form.holdMinutes" class="ls-input" type="number" min="0" />
            <span v-if="errors.holdMinutes" class="ls-field__error" role="alert">{{ t(errors.holdMinutes) }}</span>
          </label>
        </div>
      </fieldset>

      <div class="ls-form__actions">
        <button
          id="release-form-preview"
          type="button"
          class="ls-btn"
          :disabled="previewing || targets.blocked"
          :aria-describedby="targets.blocked ? RELEASE_TARGETS_BLOCKED_ID : undefined"
          @click="runPreview"
        >
          {{ previewing ? t('common.loading') : t('release.preview') }}
        </button>
      </div>
      <div v-if="previewError" class="ls-inline-error" role="alert">{{ previewError }}</div>
      <div v-else-if="preview" class="ls-preview" data-testid="release-preview">
        <p class="ls-preview__title">
          {{ t('release.previewTitle') }} · v{{ preview.version }} · {{ preview.servers.length }}
        </p>
        <ul class="ls-preview__servers">
          <li v-for="plan in preview.servers" :key="plan.server_id" class="ls-preview__server">
            <span class="ls-preview__name">{{ plan.server_name }}</span>
            <span class="ls-preview__steps">{{ t('apps.releaseForm.stepCount', { count: plan.steps.length }) }}</span>
          </li>
        </ul>
      </div>
      <p v-if="error" class="ls-inline-error" role="alert">{{ error }}</p>
      <p v-if="attempted && Object.keys(errors).length > 0" class="ls-inline-error" role="alert">
        {{ t('apps.releaseForm.invalid') }}
      </p>
    </form>
    <template #footer>
      <button type="button" class="ls-btn" :disabled="busy" @click="emit('close')">{{ t('common.cancel') }}</button>
      <button
        id="release-form-submit"
        type="button"
        class="ls-btn ls-btn--primary"
        :disabled="busy || targets.blocked"
        :aria-busy="busy"
        :aria-describedby="targets.blocked ? RELEASE_TARGETS_BLOCKED_ID : undefined"
        @click="submit"
      >
        {{ busy ? t('common.loading') : t('apps.releaseForm.submit') }}
      </button>
    </template>
  </ModalDialog>
</template>
