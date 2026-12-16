<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.codexJsonImport.title')"
    :width="isBatch ? 'wide' : 'normal'"
    @close="handleClose"
  >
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

      <div class="grid grid-cols-1 gap-3.5 sm:grid-cols-3">
        <div v-if="!isBatch" class="sm:col-span-3">
          <label class="input-label">{{ t('admin.accounts.accountName') }}</label>
          <input
            v-model="name"
            type="text"
            class="input"
            :placeholder="singlePreviewItem?.suggestedName || ''"
          />
        </div>
        <div v-if="!isBatch" class="sm:col-span-3">
          <label class="input-label">{{ t('admin.accounts.proxy') }}</label>
          <ProxySelector
            v-model="singleProxyId"
            :proxies="proxies"
            wrap-labels
            data-testid="codex-import-single-proxy"
          />
        </div>
        <div>
          <label class="input-label">{{ t('admin.accounts.openai.codexFingerprintMode') }}</label>
          <Select v-model="prefs.codex_fingerprint_mode" :options="fingerprintOptions" />
        </div>
        <div>
          <label class="input-label">
            {{ isBatch ? t('admin.accounts.codexJsonImport.defaultPriority') : t('admin.accounts.priority') }}
          </label>
          <input
            v-model="priorityInput"
            type="number"
            min="0"
            step="1"
            class="input"
            :class="priorityError ? 'border-red-400 focus:border-red-500 focus:ring-red-500/20 dark:border-red-500' : ''"
            data-testid="codex-import-priority"
          />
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
      </div>

      <div
        v-if="isBatch"
        class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-700"
        data-testid="codex-import-batch-table"
      >
        <div class="border-b border-gray-200 bg-gray-50 px-3 py-2 text-xs font-medium text-gray-700 dark:border-dark-700 dark:bg-dark-800 dark:text-dark-200">
          {{ t('admin.accounts.codexJsonImport.batchConfigTitle', { count: itemConfigs.length }) }}
        </div>
        <div class="max-h-64 overflow-x-auto overflow-y-auto">
          <table class="w-full table-fixed border-collapse text-xs max-sm:block">
            <thead class="sticky top-0 z-10 border-b border-gray-200 bg-gray-50/95 text-left text-gray-500 backdrop-blur-sm max-sm:sr-only dark:border-dark-700 dark:bg-dark-800/95 dark:text-dark-400">
              <tr>
                <th class="w-10 px-2.5 py-2 font-medium">#</th>
                <th class="px-2 py-2 font-medium">{{ t('admin.accounts.accountName') }}</th>
                <th class="w-1/2 px-2 py-2 font-medium">{{ t('admin.accounts.proxy') }}</th>
                <th class="w-24 px-2.5 py-2 font-medium">{{ t('admin.accounts.priority') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 bg-white max-sm:block dark:divide-dark-700 dark:bg-dark-900/40">
              <tr
                v-for="row in itemConfigs"
                :key="row.index"
                class="hover:bg-gray-50/70 max-sm:grid max-sm:grid-cols-[auto_minmax(0,1fr)_5rem] max-sm:items-end dark:hover:bg-dark-800/40"
                data-testid="codex-import-preview-item"
              >
                <td class="px-2.5 py-1.5 font-mono text-gray-400 max-sm:pb-3.5 dark:text-dark-400">
                  #{{ row.index }}
                </td>
                <td class="px-2 py-1.5">
                  <span class="sm:hidden">{{ t('admin.accounts.accountName') }}</span>
                  <input
                    :value="row.name"
                    type="text"
                    class="input h-8 w-full px-2.5 py-1 text-xs"
                    :placeholder="row.suggestedName || t('admin.accounts.codexJsonImport.autoNamePlaceholder')"
                    :title="row.email || row.rawName || ''"
                    :data-testid="`codex-import-item-name-${row.index}`"
                    @input="handleItemNameInput(row, ($event.target as HTMLInputElement).value)"
                  />
                </td>
                <td class="px-2 py-1.5 max-sm:order-last max-sm:col-span-full">
                  <span class="sm:hidden">{{ t('admin.accounts.proxy') }}</span>
                  <ProxySelector
                    :model-value="row.proxyId"
                    :proxies="proxies"
                    size="sm"
                    wrap-labels
                    :dropdown-min-width="560"
                    :data-testid="`codex-import-item-proxy-${row.index}`"
                    @update:model-value="handleItemProxyChange(row, $event)"
                  />
                </td>
                <td class="px-2.5 py-1.5">
                  <span class="sm:hidden">{{ t('admin.accounts.priority') }}</span>
                  <input
                    :value="row.priorityInput"
                    type="number"
                    min="0"
                    step="1"
                    class="input h-8 w-full px-2 py-1 text-xs tabular-nums"
                    :class="invalidPriorityIndexes.has(row.index) ? 'border-red-400 focus:border-red-500 focus:ring-red-500/20 dark:border-red-500' : ''"
                    :data-testid="`codex-import-item-priority-${row.index}`"
                    @input="handleItemPriorityInput(row, ($event.target as HTMLInputElement).value)"
                  />
                </td>
              </tr>
            </tbody>
          </table>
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

      <div class="flex items-center justify-between gap-3">
        <div class="text-sm text-gray-700 dark:text-dark-200">
          {{ t('admin.accounts.codexJsonImport.startScheduling') }}
          <p class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.codexJsonImport.startSchedulingHint') }}</p>
        </div>
        <Toggle v-model="prefs.schedulable" data-testid="codex-import-schedulable" />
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
import { parseNonNegativePriority, previewCodexImport } from '@/utils/codexImportPreview'
import { parsePositiveConcurrency } from '@/utils/concurrency'
import type { AdminGroup, CodexSessionImportItemOverride, CodexSessionImportResult, Proxy } from '@/types'

type FingerprintMode = 'off' | 'device' | 'session' | 'full'

interface ImportPrefs {
  concurrency: number
  priority: number
  codex_fingerprint_mode: FingerprintMode
  group_ids: number[]
  sync_upstream_models: boolean
  schedulable: boolean
}

interface BatchItemConfig {
  index: number
  rawName: string
  email: string
  suggestedName: string
  name: string
  nameTouched: boolean
  proxyId: number | null
  priorityInput: string
  priorityTouched: boolean
}

const PREFS_KEY = 'codex-json-import-prefs'
const PREFS_VERSION = 2
const LEGACY_DEFAULT_PRIORITY = 50
const FINGERPRINT_MODES = new Set<FingerprintMode>(['off', 'device', 'session', 'full'])
const DEFAULT_PREFS: ImportPrefs = {
  concurrency: 60,
  priority: 1,
  codex_fingerprint_mode: 'device',
  group_ids: [],
  sync_upstream_models: true,
  schedulable: false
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
const singleProxyId = ref<number | null>(null)
const priorityInput = ref(String(DEFAULT_PREFS.priority))
const priorityError = ref(false)
const itemConfigs = ref<BatchItemConfig[]>([])
const invalidPriorityIndexes = reactive(new Set<number>())
const manualModels = ref<string[]>([])
const importing = ref(false)
const result = ref<CodexSessionImportResult | null>(null)
const prefs = reactive<ImportPrefs>({ ...DEFAULT_PREFS })

// 模型同步失败已显示在对应条目里，这里只补充其余提示（过期自动暂停、保留 refresh_token 等）。
const otherWarnings = computed(() =>
  (result.value?.warnings || []).filter((warning) => !warning.message.startsWith('同步上游模型失败'))
)
const preview = computed(() => previewCodexImport(content.value))
const isBatch = computed(() => !preview.value.error && preview.value.count > 1)
const singlePreviewItem = computed(() => (preview.value.count === 1 ? preview.value.items[0] || null : null))
const fingerprintOptions = computed(() =>
  (['device', 'off', 'session', 'full'] as const).map((value) => ({
    value,
    label: t(`admin.accounts.openai.codexFingerprint${value.charAt(0).toUpperCase()}${value.slice(1)}`)
  }))
)

// 单条模式在用户没手改时跟随解析建议名（优先 email）；多条模式重建逐条配置行。
let autoName = ''
watch(preview, (next) => {
  invalidPriorityIndexes.clear()
  if (!next.error && next.count > 1) {
    singleProxyId.value = null
    itemConfigs.value = next.items.map((item) => ({
      index: item.index,
      rawName: item.name,
      email: item.email,
      suggestedName: item.suggestedName,
      name: item.suggestedName,
      nameTouched: false,
      proxyId: null,
      priorityInput: priorityInput.value,
      priorityTouched: false
    }))
  } else {
    itemConfigs.value = []
  }
  if (name.value !== autoName) return
  autoName = next.count === 1 ? next.names[0] || '' : ''
  name.value = autoName
})

watch(priorityInput, (next) => {
  priorityError.value = false
  for (const row of itemConfigs.value) {
    if (!row.priorityTouched) {
      row.priorityInput = next
      invalidPriorityIndexes.delete(row.index)
    }
  }
})

const applyAccountName = (value: string) => {
  name.value = value
}

const handleItemNameInput = (row: BatchItemConfig, value: string) => {
  row.name = value
  row.nameTouched = true
}

const handleItemProxyChange = (row: BatchItemConfig, value: number | null) => {
  row.proxyId = typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : null
}

const handleItemPriorityInput = (row: BatchItemConfig, value: string) => {
  row.priorityInput = value
  row.priorityTouched = true
  invalidPriorityIndexes.delete(row.index)
}

const loadPrefs = () => {
  let saved: Partial<ImportPrefs> & { prefs_version?: number } = {}
  try {
    const parsed = JSON.parse(localStorage.getItem(PREFS_KEY) || '{}')
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      saved = parsed
    }
  } catch {
    // 损坏的缓存直接用默认值
  }
  const savedPriority = parseNonNegativePriority(saved.priority)
  const isLegacyDefaultPriority = saved.prefs_version !== PREFS_VERSION && savedPriority === LEGACY_DEFAULT_PRIORITY
  prefs.concurrency = parsePositiveConcurrency(saved.concurrency) ?? DEFAULT_PREFS.concurrency
  prefs.priority = isLegacyDefaultPriority ? DEFAULT_PREFS.priority : (savedPriority ?? DEFAULT_PREFS.priority)
  prefs.codex_fingerprint_mode =
    typeof saved.codex_fingerprint_mode === 'string' && FINGERPRINT_MODES.has(saved.codex_fingerprint_mode as FingerprintMode)
      ? (saved.codex_fingerprint_mode as FingerprintMode)
      : DEFAULT_PREFS.codex_fingerprint_mode
  prefs.group_ids = Array.isArray(saved.group_ids)
    ? saved.group_ids.filter((id): id is number => typeof id === 'number' && Number.isInteger(id) && id > 0)
    : []
  prefs.sync_upstream_models =
    typeof saved.sync_upstream_models === 'boolean' ? saved.sync_upstream_models : DEFAULT_PREFS.sync_upstream_models
  prefs.schedulable =
    typeof saved.schedulable === 'boolean' ? saved.schedulable : DEFAULT_PREFS.schedulable
  priorityInput.value = String(prefs.priority)
  priorityError.value = false
  dropStaleIds()
}

// ponytail: 列表为空时视为尚未加载，不过滤；真的零代理时残留 ID 由后端校验拒绝。
const dropStaleIds = () => {
  if (props.proxies.length) {
    if (singleProxyId.value !== null && !props.proxies.some((proxy) => proxy.id === singleProxyId.value)) {
      singleProxyId.value = null
    }
    for (const row of itemConfigs.value) {
      if (row.proxyId !== null && !props.proxies.some((proxy) => proxy.id === row.proxyId)) {
        row.proxyId = null
      }
    }
  }
  if (props.groups.length) prefs.group_ids = (prefs.group_ids || []).filter((id) => props.groups.some((group) => group.id === id))
}

const resetInput = () => {
  content.value = ''
  fileName.value = ''
  name.value = ''
  autoName = ''
  singleProxyId.value = null
  itemConfigs.value = []
  priorityError.value = false
  invalidPriorityIndexes.clear()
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
    .map((text) => text.trim().replace(/^\uFEFF/, '').trim())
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
  const validPriority = parseNonNegativePriority(priorityInput.value)
  if (validPriority === null) {
    priorityError.value = true
    appStore.showError(t('admin.accounts.codexJsonImport.priorityInvalid'))
    return
  }
  priorityError.value = false
  invalidPriorityIndexes.clear()

  const itemOverrides: CodexSessionImportItemOverride[] = []
  if (isBatch.value) {
    let firstInvalidIndex: number | null = null
    for (const row of itemConfigs.value) {
      const override: CodexSessionImportItemOverride = {
        index: row.index,
        proxy_id: row.proxyId ?? 0
      }
      if (row.nameTouched && row.name.trim()) {
        override.name = row.name.trim()
      }
      if (row.priorityTouched) {
        const rowPriority = parseNonNegativePriority(row.priorityInput)
        if (rowPriority === null) {
          invalidPriorityIndexes.add(row.index)
          if (firstInvalidIndex === null) firstInvalidIndex = row.index
          continue
        }
        override.priority = rowPriority
      }
      itemOverrides.push(override)
    }
    if (firstInvalidIndex !== null) {
      appStore.showError(t('admin.accounts.codexJsonImport.itemPriorityInvalid', { index: firstInvalidIndex }))
      return
    }
  } else {
    itemOverrides.push({
      index: 1,
      proxy_id: singleProxyId.value ?? 0
    })
  }

  prefs.concurrency = validConcurrency
  prefs.priority = validPriority
  priorityInput.value = String(validPriority)
  try {
    localStorage.setItem(PREFS_KEY, JSON.stringify({ ...prefs, prefs_version: PREFS_VERSION }))
  } catch {
    // 忽略存储不可用
  }
  const modelMapping = Object.fromEntries(manualModels.value.map((model) => [model, model]))
  importing.value = true
  try {
    result.value = await adminAPI.accounts.importCodexSession(
      {
        content: content.value.trim(),
        name: isBatch.value ? '' : name.value.trim(),
        priority: prefs.priority,
        concurrency: prefs.concurrency,
        group_ids: prefs.group_ids,
        extra: { codex_fingerprint_mode: prefs.codex_fingerprint_mode },
        credential_extras: !prefs.sync_upstream_models && manualModels.value.length > 0 ? { model_mapping: modelMapping } : undefined,
        sync_upstream_models: prefs.sync_upstream_models,
        schedulable: prefs.schedulable,
        update_existing: true,
        item_overrides: itemOverrides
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
