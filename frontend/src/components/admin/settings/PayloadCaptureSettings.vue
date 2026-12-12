<template>
  <div class="card" data-testid="payload-capture-card">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <div class="flex items-center gap-2">
        <Icon name="database" size="md" class="text-primary-500" />
        <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ t('admin.settings.payloadCapture.title') }}
        </h2>
      </div>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t('admin.settings.payloadCapture.description') }}
      </p>
    </div>
    <div class="space-y-5 p-6">
      <div v-if="loading" class="flex items-center gap-2 text-gray-500">
        <div class="h-4 w-4 animate-spin rounded-full border-b-2 border-primary-600"></div>
        {{ t('common.loading') }}
      </div>

      <template v-else-if="response">
        <div
          v-if="!response.stats.spool_dir_ok"
          data-testid="pc-spool-warning"
          class="rounded-lg border border-red-200 bg-red-50 p-4 text-sm text-red-700 dark:border-red-800 dark:bg-red-900/20 dark:text-red-300"
        >
          {{ t('admin.settings.payloadCapture.spoolDirMissing', { dir: response.spool_dir }) }}
        </div>

        <div class="flex items-center justify-between">
          <div>
            <label class="font-medium text-gray-900 dark:text-white">{{
              t('admin.settings.payloadCapture.enabled')
            }}</label>
            <p class="text-sm text-gray-500 dark:text-gray-400">
              {{ t('admin.settings.payloadCapture.enabledHint') }}
            </p>
          </div>
          <Toggle v-model="form.enabled" />
        </div>

        <div class="flex items-center justify-between border-t border-gray-100 pt-4 dark:border-dark-700">
          <div>
            <label class="font-medium text-gray-900 dark:text-white">{{
              t('admin.settings.payloadCapture.headersEnabled')
            }}</label>
            <p class="text-sm text-gray-500 dark:text-gray-400">
              {{ t('admin.settings.payloadCapture.headersEnabledHint') }}
            </p>
          </div>
          <Toggle v-model="form.headers_enabled" data-testid="pc-headers-enabled" />
        </div>

        <div class="flex items-center justify-between border-t border-gray-100 pt-4 dark:border-dark-700">
          <div>
            <label class="font-medium text-gray-900 dark:text-white">{{
              t('admin.settings.payloadCapture.preserveInlineBase64')
            }}</label>
            <p class="text-sm text-gray-500 dark:text-gray-400">
              {{ t('admin.settings.payloadCapture.preserveInlineBase64Hint') }}
            </p>
          </div>
          <Toggle v-model="form.preserve_inline_base64" data-testid="pc-preserve-inline-base64" />
        </div>

        <div v-if="form.headers_enabled">
          <label class="mb-2 block text-sm font-medium text-gray-700 dark:text-gray-300">
            {{ t('admin.settings.payloadCapture.redactHeaders') }}
          </label>
          <input
            v-model="form.redact_headers"
            type="text"
            maxlength="2048"
            data-testid="pc-redact-headers"
            :placeholder="t('admin.settings.payloadCapture.redactHeadersPlaceholder')"
            class="input w-full"
          />
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.settings.payloadCapture.redactHeadersHint') }}
          </p>
        </div>

        <div class="grid grid-cols-1 gap-6 border-t border-gray-100 pt-4 sm:grid-cols-2 dark:border-dark-700">
          <div v-for="f in fields" :key="f.key">
            <label class="mb-2 block text-sm font-medium text-gray-700 dark:text-gray-300">
              {{ t(`admin.settings.payloadCapture.${f.label}`) }}
            </label>
            <div class="flex items-center gap-2">
              <input
                v-model.number="form[f.key]"
                type="number"
                step="1"
                :min="boundMin(f)"
                :max="boundMax(f)"
                :data-testid="f.testid"
                class="input w-40"
              />
              <span class="text-sm text-gray-500 dark:text-gray-400">{{ f.unitLabel }}</span>
            </div>
            <p v-if="f.hint" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
              {{ t(`admin.settings.payloadCapture.${f.hint}`) }}
            </p>
          </div>
        </div>

        <div
          data-testid="pc-stats"
          class="rounded-lg border border-gray-100 p-4 dark:border-dark-700"
        >
          <h3 class="mb-3 text-sm font-medium text-gray-900 dark:text-white">
            {{ t('admin.settings.payloadCapture.statsTitle') }}
          </h3>
          <dl class="grid grid-cols-2 gap-x-6 gap-y-2 text-sm sm:grid-cols-3">
            <div v-for="row in statRows" :key="row.label" class="flex justify-between gap-2">
              <dt class="text-gray-500 dark:text-gray-400">{{ row.label }}</dt>
              <dd class="font-mono text-gray-900 dark:text-white">{{ row.value }}</dd>
            </div>
          </dl>
        </div>

        <div class="flex justify-end border-t border-gray-100 pt-4 dark:border-dark-700">
          <button
            type="button"
            data-testid="pc-save"
            :disabled="saving"
            class="btn btn-primary btn-sm"
            @click="save"
          >
            {{ saving ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import Toggle from '@/components/common/Toggle.vue'
import {
  getPayloadCaptureSettings,
  updatePayloadCaptureSettings
} from '@/api/admin/settings'
import type {
  PayloadCaptureBounds,
  PayloadCaptureResponse,
  PayloadCaptureSettings as Settings
} from '@/api/admin/settings'
import { useAppStore } from '@/stores'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatBytes } from '@/utils/format'

type NumericKey = keyof PayloadCaptureBounds

const KIB = 1024
const MIB = 1048576

interface Field {
  key: NumericKey
  label: string
  testid: string
  factor: number
  unitLabel: string
  hint?: string
}

const fields: Field[] = [
  { key: 'sample_percent', label: 'samplePercent', testid: 'pc-sample-percent', factor: 1, unitLabel: '%' },
  { key: 'max_request_body_bytes', label: 'maxRequestBody', testid: 'pc-max-request-body', factor: KIB, unitLabel: 'KiB' },
  { key: 'max_response_body_bytes', label: 'maxResponseBody', testid: 'pc-max-response-body', factor: KIB, unitLabel: 'KiB' },
  { key: 'memory_max_bytes', label: 'memoryMax', testid: 'pc-memory-max', factor: MIB, unitLabel: 'MiB', hint: 'memoryHint' },
  { key: 'spool_max_total_bytes', label: 'spoolMaxTotal', testid: 'pc-spool-max-total', factor: MIB, unitLabel: 'MiB' },
  { key: 'spool_rotate_bytes', label: 'spoolRotate', testid: 'pc-spool-rotate', factor: MIB, unitLabel: 'MiB' },
  { key: 'spool_max_age_hours', label: 'spoolMaxAge', testid: 'pc-spool-max-age', factor: 1, unitLabel: 'h' },
  { key: 'retention_days', label: 'retentionDays', testid: 'pc-retention-days', factor: 1, unitLabel: 'd', hint: 'retentionHint' }
]

const { t } = useI18n()
const appStore = useAppStore()

const loading = ref(true)
const saving = ref(false)
const response = ref<PayloadCaptureResponse | null>(null)
// 表单值为展示单位（KiB / MiB / 原值），提交时再换算为字节。
const form = reactive<
  Record<NumericKey, number> & {
    enabled: boolean
    headers_enabled: boolean
    redact_headers: string
    preserve_inline_base64: boolean
  }
>({
  enabled: false,
  headers_enabled: true,
  redact_headers: '',
  preserve_inline_base64: false,
  sample_percent: 100,
  max_request_body_bytes: 0,
  max_response_body_bytes: 0,
  memory_max_bytes: 0,
  spool_max_total_bytes: 0,
  spool_max_age_hours: 0,
  spool_rotate_bytes: 0,
  retention_days: 0
})

function boundMin(f: Field): number | undefined {
  const b = response.value?.bounds[f.key]
  return b ? Math.ceil(b.min / f.factor) : undefined
}

function boundMax(f: Field): number | undefined {
  const b = response.value?.bounds[f.key]
  return b ? Math.floor(b.max / f.factor) : undefined
}

function applyResponse(r: PayloadCaptureResponse) {
  response.value = r
  form.enabled = r.settings.enabled
  form.headers_enabled = r.settings.headers_enabled ?? true
  form.redact_headers = r.settings.redact_headers ?? ''
  form.preserve_inline_base64 = r.settings.preserve_inline_base64 ?? false
  for (const f of fields) {
    form[f.key] = r.settings[f.key] / f.factor
  }
}

const statRows = computed(() => {
  const s = response.value?.stats
  if (!s) return []
  const p = 'admin.settings.payloadCapture.'
  const rows = [
    { label: t(p + 'captured'), value: String(s.captured) },
    { label: t(p + 'requestTruncated'), value: String(s.request_truncated) },
    { label: t(p + 'responseTruncated'), value: String(s.response_truncated) },
    ...Object.entries(s.dropped ?? {}).map(([reason, n]) => ({
      label: t(p + 'dropped', { reason }),
      value: String(n)
    })),
    { label: t(p + 'evictedFiles'), value: String(s.spool_evicted_files) },
    { label: t(p + 'expiredFiles'), value: String(s.spool_expired_files) },
    { label: t(p + 'memoryUsed'), value: formatBytes(s.memory_used_bytes) },
    { label: t(p + 'spoolBytes'), value: formatBytes(s.spool_bytes) }
  ]
  return rows
})

async function load() {
  loading.value = true
  try {
    applyResponse(await getPayloadCaptureSettings())
  } catch (error: unknown) {
    appStore.showError(
      extractApiErrorMessage(error, t('admin.settings.payloadCapture.loadFailed'))
    )
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  try {
    const numbers: Record<string, number> = {}
    for (const f of fields) {
      numbers[f.key] = Math.round(form[f.key] * f.factor)
    }
    const payload = {
      enabled: form.enabled,
      headers_enabled: form.headers_enabled,
      redact_headers: form.redact_headers,
      preserve_inline_base64: form.preserve_inline_base64,
      ...numbers
    } as unknown as Settings
    applyResponse(await updatePayloadCaptureSettings(payload))
    appStore.showSuccess(t('admin.settings.payloadCapture.saved'))
  } catch (error: unknown) {
    appStore.showError(
      extractApiErrorMessage(error, t('admin.settings.payloadCapture.saveFailed'))
    )
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
