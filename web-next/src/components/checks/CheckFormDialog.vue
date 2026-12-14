<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref } from 'vue'
import AppSelect from '@/components/AppSelect.vue'
import AppModal from '@/components/AppModal.vue'
import { useCan } from '@/composables/useCan'
import { useI18n } from '@/i18n'
import {
  api,
  type CheckItem,
  type CheckKind,
  type CheckParams,
  type CheckPreset,
  type CheckPresetItem,
  type Server,
} from '@/lib/api'
import { errorMessage } from '@/lib/errors'
import { serverAddress } from '@/lib/format'
import { checkKindLabel } from '@/lib/checks'
import {
  applyPortProbe,
  applyPreset,
  portProbeTarget,
  presetDefaultNameKey,
  presetHintKey,
  presetLabelKey,
  presetPortProbeItems,
} from '@/lib/check-presets'

/**
 * 检测项新建 / 编辑弹窗。
 *
 * 参数按类型分组：tcp/http/ping 共享探测通道，http 追加状态码与关键字，
 * process 追加最小进程数，script 追加期望输出。未展示的 params 键原样保留
 * （编辑时以现有 params 为底），不会把后端存的其它字段抹掉。
 *
 * 目标服务器来自 GET /servers；没有 server.read 权限时只提示「无法选择目标」，
 * 检测项仍可保存（后端允许 server_ids 为空，稍后由有权限的角色补目标）。
 *
 * 锁定模式（服务器详情「安全」tab 入口）：传入 lockedServer 后目标区只读展示
 * 「仅绑定到：{name}（{host}）」，不发 GET /servers，提交恒为 server_ids=[该服务器]。
 */
const props = withDefaults(
  defineProps<{
    check?: CheckItem | null
    lockedServer?: { id: string; name: string; host: string; port: number | null; mode: string } | null
  }>(),
  { check: null, lockedServer: null },
)

const emit = defineEmits<{
  (event: 'close'): void
  (event: 'saved', check: CheckItem): void
}>()

const { t } = useI18n()
const { can } = useCan()

const editing = computed(() => props.check !== null)
/** 锁定模式：目标只能是调用方给的这台服务器。 */
const locked = computed(() => props.lockedServer)
const canPickTargets = computed(() => !locked.value && can('server.read'))
/** 提交用目标列表：锁定模式下恒等于该服务器，不受表单状态影响。 */
const targetServerIds = computed(() => (locked.value ? [locked.value.id] : form.serverIds))
const lockedTargetLabel = computed(() =>
  locked.value
    ? t('server.checks.form.lockedTitle', {
        name: locked.value.name,
        host: serverAddress({ host: locked.value.host, port: locked.value.port }),
      })
    : '',
)
/** SSH 接入 + 进程检测：进程检测在目标机执行，SSH 模式下可能无法执行（设计 V7）。 */
const showSshWarning = computed(
  () => locked.value?.mode === 'ssh' && form.kind === 'process',
)
const supportsProbe = computed(() => ['tcp', 'http', 'ping'].includes(form.kind))

const KINDS: CheckKind[] = ['tcp', 'http', 'ping', 'process', 'script']

const form = reactive({
  name: '',
  kind: 'http' as CheckKind,
  target: '',
  intervalS: '60',
  timeoutS: '5',
  probeVia: 'control' as 'control' | 'agent',
  expectStatus: '',
  keyword: '',
  minCount: '',
  expectStdout: '',
  enabled: true,
  serverIds: [] as string[],
})

const servers = ref<Server[]>([])
const serversState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const serversError = ref<string | null>(null)

/* 预设（IDE-54）：清单来自后端 GET /checks/presets，前端只推导表单值。
 * 预设只填默认值；用户手动改过的目标 / 名称不会被预设覆盖。 */
const canReadPresets = computed(() => can('check.read'))
const presets = ref<CheckPreset[]>([])
const presetsState = ref<'idle' | 'loading' | 'ready' | 'error'>('idle')
const presetsError = ref<string | null>(null)
const activePresetKey = ref('')
/** 预设自带的参数（如 min_count），作为提交时的参数基底；用户改动仍然优先。 */
const presetParams = ref<CheckParams>({})
/** 选择预设后是否保留了用户已输入的目标 / 名称（行内提示，不静默覆盖）。 */
const presetNotice = ref(false)
const targetTouched = ref(false)
const nameTouched = ref(false)

const activePreset = computed(
  () => presets.value.find((preset) => preset.key === activePresetKey.value) ?? null,
)
/** 「改用端口探测」需要单台服务器地址：预设本身不写死主机地址。 */
const probeHost = computed(() => {
  if (locked.value) return locked.value.host
  if (form.serverIds.length !== 1) return ''
  return servers.value.find((server) => server.id === form.serverIds[0])?.host ?? ''
})
const activePresetProbes = computed(() =>
  activePreset.value && probeHost.value ? presetPortProbeItems(activePreset.value) : [],
)

const busy = ref(false)
const error = ref<string | null>(null)
const fieldErrors = ref<Record<string, string>>({})

const targetPlaceholder = computed(() => {
  if (form.kind === 'http') return 'https://example.com/healthz'
  if (form.kind === 'tcp') return '10.0.0.11:22'
  if (form.kind === 'ping') return '10.0.0.11'
  if (form.kind === 'process') return 'nginx'
  return 'systemctl is-active nginx'
})

function hydrate(check: CheckItem): void {
  form.name = check.name
  form.kind = (KINDS.includes(check.kind as CheckKind) ? check.kind : 'http') as CheckKind
  form.target = check.target
  form.intervalS = String(check.interval_s)
  form.timeoutS = String(check.timeout_s)
  form.probeVia = check.params.probe_via === 'agent' ? 'agent' : 'control'
  form.expectStatus = typeof check.params.expect_status === 'string' ? check.params.expect_status : ''
  form.keyword = typeof check.params.keyword === 'string' ? check.params.keyword : ''
  form.minCount = check.params.min_count === undefined ? '' : String(check.params.min_count)
  form.expectStdout = typeof check.params.expect_stdout === 'string' ? check.params.expect_stdout : ''
  form.enabled = check.enabled
  form.serverIds = [...check.server_ids]
}

async function loadServers(): Promise<void> {
  // 锁定模式目标已定：不发 GET /servers（设计 C7 明确要求零多余请求）
  if (!canPickTargets.value || serversState.value === 'loading' || serversState.value === 'ready') return
  serversState.value = 'loading'
  serversError.value = null
  try {
    servers.value = await api.servers()
    serversState.value = 'ready'
  } catch (caught) {
    serversState.value = 'error'
    serversError.value = errorMessage(caught, t('common.error'))
  }
}

/* 预设：只填默认值，用户改动优先 -------------------------------- */

function presetLabel(preset: CheckPreset): string {
  const key = presetLabelKey(preset.key)
  return key ? t(key) : preset.name
}

function presetHint(preset: CheckPreset): string {
  const key = presetHintKey(preset.key)
  return key ? t(key) : preset.note
}

function presetDefaultName(preset: CheckPreset): string {
  const key = presetDefaultNameKey(preset.key)
  return key ? t(key) : ''
}

async function loadPresets(): Promise<void> {
  // 编辑态不需要预设（kind / target 已定）；无 check.read 时也不请求
  if (editing.value || !canReadPresets.value) return
  if (presetsState.value === 'loading' || presetsState.value === 'ready') return
  presetsState.value = 'loading'
  presetsError.value = null
  try {
    presets.value = await api.checkPresets()
    presetsState.value = 'ready'
  } catch (caught) {
    // 预设拉不到不阻断手填表单：给提示 + 重试即可
    presetsState.value = 'error'
    presetsError.value = errorMessage(caught, t('checks.preset.loadFailed'))
  }
}

function selectPreset(preset: CheckPreset): void {
  const result = applyPreset(
    preset,
    { name: form.name, kind: form.kind, target: form.target, minCount: form.minCount },
    { target: targetTouched.value, name: nameTouched.value },
    presetDefaultName(preset),
  )
  if (!result) return
  activePresetKey.value = preset.key
  form.kind = result.draft.kind
  form.target = result.draft.target
  form.name = result.draft.name
  form.minCount = result.draft.minCount
  form.timeoutS = result.timeoutS
  presetParams.value = result.params
  presetNotice.value = result.keptTarget || result.keptName
  if (result.requiresTarget) {
    void nextTick(() => document.getElementById('check-form-target')?.focus())
  }
}

function portProbeLabel(item: CheckPresetItem): string {
  return t('checks.preset.usePortProbe', {
    target: portProbeTarget(probeHost.value, item.port ?? 0),
  })
}

function usePortProbe(item: CheckPresetItem): void {
  const result = applyPortProbe(item, probeHost.value, {
    name: form.name,
    kind: form.kind,
    target: form.target,
    minCount: form.minCount,
  })
  if (!result) return
  form.kind = result.draft.kind
  form.target = result.draft.target
  form.minCount = result.draft.minCount
  form.timeoutS = result.timeoutS
  presetParams.value = result.params
  presetNotice.value = false
}

/** 只解除预设关联：表单里已有值（可能是用户输入）一律保留。 */
function clearPreset(): void {
  activePresetKey.value = ''
  presetParams.value = {}
  presetNotice.value = false
}

/** 用户手动编辑后：标记为已改过，并撤掉「已保留」提示（它只对刚选预设的那一刻有意义）。 */
function markNameTouched(): void {
  nameTouched.value = true
  presetNotice.value = false
}

function markTargetTouched(): void {
  targetTouched.value = true
  presetNotice.value = false
}

function toggleServer(id: string): void {
  form.serverIds = form.serverIds.includes(id)
    ? form.serverIds.filter((item) => item !== id)
    : [...form.serverIds, id]
}

function buildParams(): CheckParams {
  const params: CheckParams = { ...(props.check?.params ?? {}), ...presetParams.value }
  if (supportsProbe.value) params.probe_via = form.probeVia
  else delete params.probe_via
  if (form.kind === 'http') {
    if (form.expectStatus.trim()) params.expect_status = form.expectStatus.trim()
    else delete params.expect_status
    if (form.keyword.trim()) params.keyword = form.keyword.trim()
    else delete params.keyword
  }
  if (form.kind === 'process') {
    const value = Number(form.minCount)
    if (Number.isInteger(value) && value > 0) params.min_count = value
    else delete params.min_count
  }
  if (form.kind === 'script') {
    if (form.expectStdout.trim()) params.expect_stdout = form.expectStdout.trim()
    else delete params.expect_stdout
  }
  return params
}

function validate(): boolean {
  const next: Record<string, string> = {}
  if (form.name.trim() === '') next.name = t('checks.form.errorName')
  if (form.target.trim() === '') next.target = t('checks.form.errorTarget')
  const interval = Number(form.intervalS)
  if (!Number.isInteger(interval) || interval < 5) next.interval = t('checks.form.errorInterval')
  const timeout = Number(form.timeoutS)
  if (!Number.isInteger(timeout) || timeout < 1) next.timeout = t('checks.form.errorTimeout')
  if (timeout >= interval) next.timeout = t('checks.form.errorTimeoutOrder')
  fieldErrors.value = next
  return Object.keys(next).length === 0
}

async function submit(): Promise<void> {
  if (busy.value) return
  error.value = null
  if (!validate()) return
  busy.value = true
  const params = buildParams()
  try {
    if (props.check) {
      const saved = await api.updateCheck(props.check.id, {
        name: form.name.trim(),
        target: form.target.trim(),
        interval_s: Number(form.intervalS),
        timeout_s: Number(form.timeoutS),
        params,
        enabled: form.enabled,
      })
      const currentIds = [...props.check.server_ids].sort().join(',')
      const nextIds = [...targetServerIds.value].sort().join(',')
      if (currentIds !== nextIds) await api.setCheckTargets(props.check.id, targetServerIds.value)
      emit('saved', saved)
      return
    }
    const created = await api.createCheck({
      name: form.name.trim(),
      kind: form.kind,
      target: form.target.trim(),
      interval_s: Number(form.intervalS),
      timeout_s: Number(form.timeoutS),
      params,
      server_ids: targetServerIds.value,
    })
    emit('saved', created)
  } catch (caught) {
    error.value = errorMessage(caught, t('checks.form.saveFailed'))
  } finally {
    busy.value = false
  }
}

onMounted(() => {
  if (props.check) hydrate(props.check)
  else if (props.lockedServer) form.serverIds = [props.lockedServer.id]
  void loadServers()
  void loadPresets()
})
</script>

<template>
  <AppModal
    :title="editing ? t('checks.form.editTitle') : t('checks.form.createTitle')"
    :description="editing ? t('checks.form.editHint', { name: props.check?.name ?? '' }) : t('checks.form.createHint')"
    size="lg"
    @close="emit('close')"
  >
    <form id="check-form" class="ls-check-form" novalidate data-testid="check-form" @submit.prevent="submit">
      <p v-if="showSshWarning" class="ls-banner ls-banner--warning" role="status" data-testid="check-form-ssh-warning">
        <span>{{ t('checks.preset.sshWarning') }}</span>
      </p>
      <!-- 预设（仅新建）：只填默认值，用户输入优先；清单来自 GET /checks/presets -->
      <section v-if="!editing" class="ls-check-form__presets" aria-labelledby="check-form-preset-label">
        <div class="ls-check-form__presets-head">
          <span id="check-form-preset-label" class="ls-field__label">{{ t('checks.preset.label') }}</span>
          <button
            v-if="activePresetKey"
            type="button"
            class="ls-btn ls-btn--small"
            data-testid="check-form-preset-clear"
            @click="clearPreset"
          >
            {{ t('checks.preset.clear') }}
          </button>
        </div>
        <p class="ls-field__hint">{{ t('checks.preset.hint') }}</p>
        <div
          v-if="presetsState === 'ready' && presets.length > 0"
          class="ls-check-form__chips"
          role="group"
          :aria-label="t('checks.preset.label')"
        >
          <button
            v-for="preset in presets"
            :key="preset.key"
            type="button"
            class="ls-chip ls-chip--button"
            :class="{ 'ls-chip--active': activePresetKey === preset.key }"
            :aria-pressed="activePresetKey === preset.key"
            :title="presetHint(preset)"
            :data-testid="`check-form-preset-${preset.key}`"
            @click="selectPreset(preset)"
          >
            {{ presetLabel(preset) }}
          </button>
        </div>
        <p v-else-if="presetsState === 'loading'" class="ls-field__hint" role="status">
          {{ t('checks.preset.loading') }}
        </p>
        <p
          v-else-if="presetsState === 'error'"
          class="ls-inline-error"
          role="alert"
          data-testid="check-form-presets-error"
        >
          {{ presetsError }}
          <button class="ls-btn ls-btn--small" type="button" @click="loadPresets">
            {{ t('common.retry') }}
          </button>
        </p>
        <p
          v-else-if="presetsState === 'ready'"
          class="ls-field__hint"
          data-testid="check-form-presets-unavailable"
        >
          {{ t('checks.preset.unavailable') }}
        </p>
        <p v-if="activePreset" class="ls-field__hint" data-testid="check-form-preset-hint">
          {{ presetHint(activePreset) }}
        </p>
        <p
          v-if="presetNotice"
          class="ls-field__hint"
          role="status"
          data-testid="check-form-preset-kept"
        >
          {{ t('checks.preset.kept') }}
        </p>
        <div v-if="activePreset && activePresetProbes.length > 0" class="ls-check-form__probes">
          <button
            v-for="item in activePresetProbes"
            :key="`probe-${item.port}`"
            type="button"
            class="ls-btn ls-btn--small"
            :data-testid="`check-form-port-probe-${item.port}`"
            @click="usePortProbe(item)"
          >
            {{ portProbeLabel(item) }}
          </button>
          <p class="ls-field__hint">{{ t('checks.preset.portProbeHint') }}</p>
        </div>
      </section>

      <div class="ls-form__row">
        <label class="ls-field" for="check-form-name">
          <span class="ls-field__label">{{ t('checks.form.name') }}</span>
          <input
            id="check-form-name"
            v-model="form.name"
            class="ls-input"
            type="text"
            autocomplete="off"
            data-autofocus
            data-testid="check-form-name"
            :aria-invalid="Boolean(fieldErrors.name)"
            @input="markNameTouched"
          />
          <span v-if="fieldErrors.name" class="ls-field__error" role="alert">{{ fieldErrors.name }}</span>
        </label>

        <label class="ls-field" for="check-form-kind">
          <span class="ls-field__label">{{ t('checks.form.kind') }}</span>
          <AppSelect id="check-form-kind" v-model="form.kind" class="ls-input" :disabled="editing">
            <option v-for="kind in KINDS" :key="kind" :value="kind">{{ checkKindLabel(kind) }}</option>
          </AppSelect>
          <span v-if="editing" class="ls-field__hint">{{ t('checks.form.kindLocked') }}</span>
        </label>
      </div>

      <label class="ls-field" for="check-form-target">
        <span class="ls-field__label">{{ t('checks.form.target') }}</span>
        <input
          id="check-form-target"
          v-model="form.target"
          class="ls-input"
          type="text"
          autocomplete="off"
          spellcheck="false"
          data-testid="check-form-target"
          :placeholder="targetPlaceholder"
          :aria-invalid="Boolean(fieldErrors.target)"
          @input="markTargetTouched"
        />
        <span class="ls-field__hint">{{ t(`checks.form.targetHint.${form.kind}`) }}</span>
        <span v-if="fieldErrors.target" class="ls-field__error" role="alert">{{ fieldErrors.target }}</span>
      </label>

      <div class="ls-form__row">
        <label class="ls-field" for="check-form-interval">
          <span class="ls-field__label">{{ t('checks.form.interval') }}</span>
          <input
            id="check-form-interval"
            v-model="form.intervalS"
            class="ls-input"
            type="number"
            min="5"
            inputmode="numeric"
            :aria-invalid="Boolean(fieldErrors.interval)"
          />
          <span v-if="fieldErrors.interval" class="ls-field__error" role="alert">{{ fieldErrors.interval }}</span>
        </label>
        <label class="ls-field" for="check-form-timeout">
          <span class="ls-field__label">{{ t('checks.form.timeout') }}</span>
          <input
            id="check-form-timeout"
            v-model="form.timeoutS"
            class="ls-input"
            type="number"
            min="1"
            inputmode="numeric"
            :aria-invalid="Boolean(fieldErrors.timeout)"
          />
          <span v-if="fieldErrors.timeout" class="ls-field__error" role="alert">{{ fieldErrors.timeout }}</span>
        </label>
      </div>

      <label v-if="supportsProbe" class="ls-field" for="check-form-probe">
        <span class="ls-field__label">{{ t('checks.probeChannel') }}</span>
        <AppSelect id="check-form-probe" v-model="form.probeVia" class="ls-input">
          <option value="control">{{ t('checks.probeControl') }}</option>
          <option value="agent">{{ t('checks.probeAgent') }}</option>
        </AppSelect>
        <span class="ls-field__hint">
          {{ form.probeVia === 'agent' ? t('checks.probeAgentNote') : t('checks.probeControlHint') }}
        </span>
      </label>

      <div v-if="form.kind === 'http'" class="ls-form__row">
        <label class="ls-field" for="check-form-status">
          <span class="ls-field__label">{{ t('checks.form.expectStatus') }}</span>
          <input
            id="check-form-status"
            v-model="form.expectStatus"
            class="ls-input"
            type="text"
            inputmode="numeric"
            placeholder="200"
            autocomplete="off"
          />
        </label>
        <label class="ls-field" for="check-form-keyword">
          <span class="ls-field__label">{{ t('checks.form.keyword') }}</span>
          <input
            id="check-form-keyword"
            v-model="form.keyword"
            class="ls-input"
            type="text"
            autocomplete="off"
          />
        </label>
      </div>

      <label v-else-if="form.kind === 'process'" class="ls-field" for="check-form-min-count">
        <span class="ls-field__label">{{ t('checks.form.minCount') }}</span>
        <input
          id="check-form-min-count"
          v-model="form.minCount"
          class="ls-input"
          type="number"
          min="1"
          inputmode="numeric"
          placeholder="1"
        />
      </label>

      <label v-else-if="form.kind === 'script'" class="ls-field" for="check-form-expect-stdout">
        <span class="ls-field__label">{{ t('checks.form.expectStdout') }}</span>
        <input
          id="check-form-expect-stdout"
          v-model="form.expectStdout"
          class="ls-input"
          type="text"
          autocomplete="off"
        />
        <span class="ls-field__hint">{{ t('checks.form.expectStdoutHint') }}</span>
      </label>

      <label v-if="editing" class="ls-check-form__toggle">
        <input v-model="form.enabled" type="checkbox" />
        <span>{{ t('checks.form.enabled') }}</span>
      </label>

      <!-- 锁定模式：只读展示「仅绑定到：{name}（{host}）」，不发 GET /servers -->
      <fieldset v-if="locked" class="ls-adminpage__fieldset" data-testid="check-form-locked-target">
        <legend class="ls-field__label">{{ t('checks.form.targets') }}</legend>
        <p class="ls-check-form__locked">{{ lockedTargetLabel }}</p>
        <p class="ls-field__hint">{{ t('server.checks.form.lockedHint') }}</p>
      </fieldset>

      <fieldset v-else class="ls-adminpage__fieldset">
        <legend class="ls-field__label">{{ t('checks.form.targets') }}</legend>
        <p v-if="!canPickTargets" class="ls-field__hint">{{ t('checks.form.targetsNoPermission') }}</p>
        <p v-else-if="serversState === 'loading'" class="ls-field__hint">{{ t('common.loading') }}</p>
        <p v-else-if="serversState === 'error'" class="ls-inline-error" role="alert">
          {{ serversError }}
          <button class="ls-btn ls-btn--small" type="button" @click="loadServers">
            {{ t('common.retry') }}
          </button>
        </p>
        <p v-else-if="servers.length === 0" class="ls-field__hint">{{ t('checks.form.noServers') }}</p>
        <div v-else class="ls-check-form__servers">
          <label v-for="server in servers" :key="server.id" class="ls-check-form__server">
            <input
              type="checkbox"
              :checked="form.serverIds.includes(server.id)"
              @change="toggleServer(server.id)"
            />
            <span>{{ server.name }}</span>
            <span class="ls-adminpage__meta">{{ server.host }}</span>
          </label>
        </div>
      </fieldset>

      <p v-if="error" id="check-form-error" class="ls-adminpage__form-error" role="alert">{{ error }}</p>
    </form>

    <template #footer>
      <button id="check-form-cancel" class="ls-btn" type="button" :disabled="busy" @click="emit('close')">
        {{ t('common.cancel') }}
      </button>
      <button
        id="check-form-submit"
        class="ls-btn ls-btn--primary"
        type="submit"
        form="check-form"
        :disabled="busy"
        :aria-busy="busy"
      >
        <span v-if="busy" class="ls-spinner" aria-hidden="true" />
        {{ busy ? t('common.loading') : editing ? t('common.save') : t('checks.form.createAction') }}
      </button>
    </template>
  </AppModal>
</template>
