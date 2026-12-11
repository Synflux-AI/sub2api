<template>
  <BaseDialog :show="show" :title="t('admin.accounts.codexJsonImport.title')" width="normal" @close="handleClose">
    <div v-if="result" class="space-y-3" data-testid="codex-import-result">
      <p class="text-sm text-gray-700 dark:text-dark-200">
        {{ t('admin.accounts.codexJsonImport.resultSummary', result) }}
      </p>
      <ul class="divide-y divide-gray-100 rounded-lg border border-gray-200 dark:divide-dark-700 dark:border-dark-700">
        <li v-for="item in result.items || []" :key="item.index" class="flex items-center gap-3 px-3 py-2">
          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-2">
              <span class="truncate text-sm font-medium text-gray-900 dark:text-white">{{ item.name || `#${item.index}` }}</span>
              <span class="shrink-0 rounded px-1.5 py-0.5 text-xs" :class="actionClass(item.action)">
                {{ t(`admin.accounts.codexJsonImport.actions.${item.action}`) }}
              </span>
            </div>
            <p v-if="item.model_sync_error" class="mt-0.5 text-xs text-amber-600 dark:text-amber-400">{{ item.model_sync_error }}</p>
            <p v-else-if="item.synced_models_count !== undefined" class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
              {{ t('admin.accounts.codexJsonImport.syncedModels', { count: item.synced_models_count }) }}
            </p>
            <p
              v-else-if="item.message"
              class="mt-0.5 text-xs"
              :class="item.action === 'failed' ? 'text-red-600 dark:text-red-400' : 'text-gray-500 dark:text-dark-400'"
            >
              {{ item.message }}
            </p>
          </div>
          <button
            v-if="item.account_id && (item.action === 'created' || item.action === 'updated')"
            type="button"
            class="btn btn-secondary btn-sm shrink-0"
            @click="emit('edit', item.account_id)"
          >
            {{ t('admin.accounts.editAccount') }}
          </button>
        </li>
      </ul>
      <ul v-if="otherWarnings.length" class="space-y-1 text-xs text-amber-600 dark:text-amber-400" data-testid="codex-import-warnings">
        <li v-for="(warning, idx) in otherWarnings" :key="idx">#{{ warning.index }} {{ warning.name }}：{{ warning.message }}</li>
      </ul>
    </div>

    <form v-else id="codex-json-import-form" class="space-y-4" @submit.prevent="handleImport">
      <div>
        <div
          class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-dashed px-4 py-3 transition-colors"
          :class="dragActive ? 'border-primary-400 bg-primary-50/70 dark:bg-primary-900/20' : 'border-gray-300 bg-gray-50 dark:border-dark-600 dark:bg-dark-800'"
          @dragover.prevent="dragActive = true"
          @dragleave.prevent="dragActive = false"
          @drop.prevent="handleDrop"
        >
          <div class="min-w-0 text-sm text-gray-700 dark:text-dark-200">
            <div class="truncate">{{ fileName || t('admin.accounts.codexJsonImport.dropHint') }}</div>
            <div v-if="preview.error" class="text-xs text-red-600 dark:text-red-400">
              {{ t('admin.accounts.codexJsonImport.parseError', { error: preview.error }) }}
            </div>
            <div v-else-if="preview.count > 0" class="text-xs text-gray-500 dark:text-dark-400" data-testid="codex-import-count">
              {{ t('admin.accounts.codexJsonImport.parsedCount', { count: preview.count }) }}
            </div>
          </div>
          <div class="flex shrink-0 gap-2">
            <button type="button" class="btn btn-secondary btn-sm" @click="showPaste = !showPaste">
              {{ t('admin.accounts.codexJsonImport.paste') }}
            </button>
            <button type="button" class="btn btn-secondary btn-sm" @click="fileInput?.click()">
              {{ t('common.chooseFile') }}
            </button>
          </div>
        </div>
        <input ref="fileInput" type="file" class="hidden" accept=".json,application/json" multiple @change="handleFileChange" />
        <textarea
          v-if="showPaste"
          v-model="content"
          rows="4"
          class="input mt-2 font-mono text-xs"
          :placeholder="t('admin.accounts.codexJsonImport.pastePlaceholder')"
          @input="fileName = ''"
        />
      </div>

      <div
        v-if="!preview.error && preview.count === 1 && singlePreviewItem"
        class="rounded-lg border border-primary-200 bg-primary-50/60 px-3.5 py-2.5 dark:border-primary-800/60 dark:bg-primary-900/20"
        data-testid="codex-import-preview"
      >
        <div class="mb-1.5 text-xs font-medium text-primary-700 dark:text-primary-300">
          {{ t('admin.accounts.codexJsonImport.previewTitle') }}
        </div>
        <div class="grid grid-cols-1 gap-2 text-xs sm:grid-cols-2">
          <div class="min-w-0">
            <span class="text-gray-500 dark:text-dark-400">{{ t('admin.accounts.codexJsonImport.previewName') }}：</span>
            <span class="break-all font-medium text-gray-900 dark:text-white" data-testid="codex-import-preview-name">
              {{ singlePreviewItem.name || t('admin.accounts.codexJsonImport.notProvided') }}
            </span>
            <button
              v-if="singlePreviewItem.name && name !== singlePreviewItem.name"
              type="button"
              class="ml-1.5 text-primary-600 hover:underline dark:text-primary-400"
              data-testid="codex-import-use-name"
              @click="applyAccountName(singlePreviewItem.name)"
            >
              {{ t('admin.accounts.codexJsonImport.useAsAccountName') }}
            </button>
          </div>
          <div class="min-w-0">
            <span class="text-gray-500 dark:text-dark-400">{{ t('admin.accounts.codexJsonImport.previewEmail') }}：</span>
            <span class="break-all font-medium text-gray-900 dark:text-white" data-testid="codex-import-preview-email">
              {{ singlePreviewItem.email || t('admin.accounts.codexJsonImport.notProvided') }}
            </span>
            <button
              v-if="singlePreviewItem.email && name !== singlePreviewItem.email"
              type="button"
              class="ml-1.5 text-primary-600 hover:underline dark:text-primary-400"
              data-testid="codex-import-use-email"
              @click="applyAccountName(singlePreviewItem.email)"
            >
              {{ t('admin.accounts.codexJsonImport.useAsAccountName') }}
            </button>
          </div>
        </div>
      </div>

      <div
        v-else-if="!preview.error && preview.count > 1"
        class="rounded-lg border border-primary-200 bg-primary-50/40 dark:border-primary-800/60 dark:bg-primary-900/15"
        data-testid="codex-import-preview"
      >
        <div class="border-b border-primary-100 px-3.5 py-2 text-xs font-medium text-primary-700 dark:border-primary-800/50 dark:text-primary-300">
          {{ t('admin.accounts.codexJsonImport.previewListTitle', { count: preview.count }) }}
        </div>
        <ul
          class="max-h-40 divide-y divide-gray-100 overflow-y-auto px-3.5 py-1 text-xs dark:divide-dark-700"
          data-testid="codex-import-preview-list"
        >
          <li
            v-for="item in preview.items"
            :key="item.index"
            class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5 py-1.5"
            data-testid="codex-import-preview-item"
          >
            <div class="flex min-w-0 items-center gap-2">
              <span class="shrink-0 font-mono text-gray-400 dark:text-dark-400">#{{ item.index }}</span>
              <span class="truncate font-medium text-gray-900 dark:text-white">
                {{ item.name || item.suggestedName || t('admin.accounts.codexJsonImport.notProvided') }}
              </span>
            </div>
            <span class="truncate text-gray-500 dark:text-dark-300">
              {{ item.email || t('admin.accounts.codexJsonImport.notProvided') }}
            </span>
          </li>
        </ul>
      </div>

      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div>
          <label class="input-label">
            {{ preview.count > 1 ? t('admin.accounts.codexJsonImport.namePrefix') : t('admin.accounts.accountName') }}
          </label>
          <input
            v-model="name"
            type="text"
            class="input"
            :placeholder="preview.count > 1 ? t('admin.accounts.codexJsonImport.namePrefixPlaceholder') : (singlePreviewItem?.suggestedName || '')"
          />
        </div>
        <div>
          <label class="input-label">{{ t('admin.accounts.proxy') }}</label>
          <ProxySelector v-model="prefs.proxy_id" :proxies="proxies" />
        </div>
        <div>
          <label class="input-label">{{ t('admin.accounts.concurrency') }}</label>
          <input
            v-model.number="prefs.concurrency"
            type="number"
            min="1"
            step="1"
            class="input"
            data-testid="codex-import-concurrency"
          />
        </div>
        <div>
          <label class="input-label">{{ t('admin.accounts.openai.codexFingerprintMode') }}</label>
          <Select v-model="prefs.codex_fingerprint_mode" :options="fingerprintOptions" />
        </div>
      </div>

      <div>
        <div class="flex items-center justify-between gap-3">
          <div class="text-sm text-gray-700 dark:text-dark-200">
            {{ t('admin.accounts.codexJsonImport.syncModels') }}
            <p class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.codexJsonImport.syncModelsHint') }}</p>
          </div>
          <Toggle v-model="prefs.sync_upstream_models" />
        </div>
        <ModelWhitelistSelector
          v-if="!prefs.sync_upstream_models"
          v-model="manualModels"
          class="mt-2"
          platform="openai"
          :show-sync-button="false"
        />
      </div>

      <GroupSelector v-model="prefs.group_ids" :groups="groups" platform="openai" />
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <template v-if="result">
          <button type="button" class="btn btn-secondary" @click="resetInput">
            {{ t('admin.accounts.codexJsonImport.continue') }}
          </button>
          <button type="button" class="btn btn-primary" @click="handleClose">
            {{ t('admin.accounts.codexJsonImport.done') }}
          </button>
        </template>
        <template v-else>
          <button type="button" class="btn btn-secondary" :disabled="importing" @click="handleClose">
            {{ t('common.cancel') }}
          </button>
          <button
            type="submit"
            form="codex-json-import-form"
            class="btn btn-primary"
            :disabled="importing || preview.count === 0 || !!preview.error"
          >
            {{ importing ? t('admin.accounts.codexJsonImport.importing') : t('admin.accounts.codexJsonImport.submit') }}
          </button>
        </template>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ProxySelector from '@/components/common/ProxySelector.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import ModelWhitelistSelector from '@/components/account/ModelWhitelistSelector.vue'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { previewCodexImport } from '@/utils/codexImportPreview'
import { parsePositiveConcurrency } from '@/utils/concurrency'
import type { AdminGroup, CodexSessionImportResult, Proxy } from '@/types'

type FingerprintMode = 'off' | 'device' | 'session' | 'full'
interface ImportPrefs {
  proxy_id: number | null
  concurrency: number
  codex_fingerprint_mode: FingerprintMode
  group_ids: number[]
  sync_upstream_models: boolean
}

const PREFS_KEY = 'codex-json-import-prefs'
const DEFAULT_PREFS: ImportPrefs = {
  proxy_id: null,
  concurrency: 60,
  codex_fingerprint_mode: 'device',
  group_ids: [],
  sync_upstream_models: true
}

const props = defineProps<{ show: boolean; proxies: Proxy[]; groups: AdminGroup[] }>()
const emit = defineEmits<{ close: []; imported: []; edit: [accountId: number] }>()

const { t } = useI18n()
const appStore = useAppStore()

const fileInput = ref<HTMLInputElement | null>(null)
const content = ref('')
const fileName = ref('')
const showPaste = ref(false)
const dragActive = ref(false)
const name = ref('')
const manualModels = ref<string[]>([])
const importing = ref(false)
const result = ref<CodexSessionImportResult | null>(null)
const prefs = reactive<ImportPrefs>({ ...DEFAULT_PREFS })

// 模型同步失败已显示在对应条目里，这里只补充其余提示（过期自动暂停、保留 refresh_token 等）。
const otherWarnings = computed(() =>
  (result.value?.warnings || []).filter((warning) => !warning.message.startsWith('同步上游模型失败'))
)
const preview = computed(() => previewCodexImport(content.value))
const singlePreviewItem = computed(() => (preview.value.count === 1 ? preview.value.items[0] || null : null))
const fingerprintOptions = computed(() =>
  (['device', 'off', 'session', 'full'] as const).map((value) => ({
    value,
    label: t(`admin.accounts.openai.codexFingerprint${value.charAt(0).toUpperCase()}${value.slice(1)}`)
  }))
)

// 名称只在用户没手改时跟随解析结果：单条预填，多条清空（作为可选前缀）。
let autoName = ''
watch(preview, (next) => {
  if (name.value !== autoName) return
  autoName = next.count === 1 ? next.names[0] || '' : ''
  name.value = autoName
})

const applyAccountName = (value: string) => {
  name.value = value
}

const loadPrefs = () => {
  let saved: Partial<ImportPrefs> = {}
  try {
    const parsed = JSON.parse(localStorage.getItem(PREFS_KEY) || '{}')
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      saved = parsed
    }
  } catch {
    // 损坏的缓存直接用默认值
  }
  Object.assign(prefs, DEFAULT_PREFS, saved)
  prefs.concurrency = parsePositiveConcurrency(saved.concurrency) ?? DEFAULT_PREFS.concurrency
  dropStaleIds()
}

// ponytail: 列表为空时视为尚未加载，不过滤；真的零代理时残留 ID 由后端校验拒绝。
const dropStaleIds = () => {
  if (props.proxies.length && prefs.proxy_id !== null && !props.proxies.some((proxy) => proxy.id === prefs.proxy_id)) prefs.proxy_id = null
  if (props.groups.length) prefs.group_ids = (prefs.group_ids || []).filter((id) => props.groups.some((group) => group.id === id))
}

const resetInput = () => {
  content.value = ''
  fileName.value = ''
  name.value = ''
  autoName = ''
  manualModels.value = []
  result.value = null
  if (fileInput.value) fileInput.value.value = ''
}

watch(
  () => props.show,
  (open) => {
    if (!open) return
    resetInput()
    loadPrefs()
  }
)
// 代理和分组列表晚于弹窗到达时再过滤一次失效 ID。
watch([() => props.proxies, () => props.groups], dropStaleIds)

const readFiles = async (fileList?: FileList | File[] | null) => {
  const files = Array.from(fileList || [])
  if (files.length === 0) return
  name.value = ''
  autoName = ''
  fileName.value =
    files.length === 1 ? files[0].name : t('admin.accounts.selectedCount', { count: files.length })
  const texts = await Promise.all(files.map((file) => file.text()))
  content.value = texts
    .map((text) => text.trim())
    .filter(Boolean)
    .join('\n')
}
const handleFileChange = async (event: Event) => {
  const input = event.target as HTMLInputElement
  try {
    await readFiles(input.files)
  } finally {
    input.value = '' // 允许改过粘贴框后再次选择同一文件
  }
}
const handleDrop = (event: DragEvent) => {
  dragActive.value = false
  void readFiles(event.dataTransfer?.files)
}

const actionClass = (action: string) =>
  ({
    created: 'bg-green-50 text-green-700 dark:bg-green-900/30 dark:text-green-300',
    updated: 'bg-blue-50 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300',
    skipped: 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-dark-300',
    failed: 'bg-red-50 text-red-700 dark:bg-red-900/30 dark:text-red-300'
  })[action] || ''

const handleImport = async () => {
  if (preview.value.count === 0 || importing.value) return
  const validConcurrency = parsePositiveConcurrency(prefs.concurrency)
  if (validConcurrency === null) {
    appStore.showError(t('admin.accounts.concurrencyInvalid'))
    return
  }
  prefs.concurrency = validConcurrency
  localStorage.setItem(PREFS_KEY, JSON.stringify(prefs))
  const modelMapping = Object.fromEntries(manualModels.value.map((model) => [model, model]))
  importing.value = true
  try {
    result.value = await adminAPI.accounts.importCodexSession(
      {
        content: content.value.trim(),
        name: name.value.trim(),
        proxy_id: prefs.proxy_id,
        concurrency: prefs.concurrency,
        group_ids: prefs.group_ids,
        extra: { codex_fingerprint_mode: prefs.codex_fingerprint_mode },
        credential_extras: !prefs.sync_upstream_models && manualModels.value.length > 0 ? { model_mapping: modelMapping } : undefined,
        sync_upstream_models: prefs.sync_upstream_models,
        update_existing: true
      },
      { itemCount: preview.value.count }
    )
    if (result.value.created + result.value.updated > 0) emit('imported')
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('admin.accounts.codexJsonImport.failed')))
  } finally {
    importing.value = false
  }
}

const handleClose = () => {
  if (importing.value) return
  emit('close')
}
</script>
