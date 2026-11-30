<template>
  <div class="space-y-4 rounded-lg border border-gray-200 p-4 dark:border-dark-600" data-testid="muse-video-field-mapping">
    <div>
      <label class="input-label mb-0">{{ t('admin.accounts.openai.museVideoMapping.title') }}</label>
      <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.openai.museVideoMapping.hint') }}
      </p>
    </div>

    <section v-for="section in sections" :key="section.kind" :data-testid="`muse-video-${section.kind}-map`">
      <label class="input-label mb-1 block">{{ section.title }}</label>
      <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">{{ section.hint }}</p>
      <div class="space-y-2">
        <div
          v-for="(row, index) in modelValue[section.kind]"
          :key="index"
          class="flex items-center gap-2"
          :data-testid="`muse-video-${section.kind}-row`"
        >
          <div v-if="section.kind !== 'status'" class="min-w-0 flex-1">
            <Select
              v-model="row.from"
              :options="section.kind === 'request' ? requestFieldOptions : responseFieldOptions"
              :placeholder="section.fromPlaceholder"
              :searchable="section.kind === 'request'"
              :creatable="section.kind === 'request'"
              :creatable-prefix="t('admin.accounts.openai.museVideoMapping.customField')"
              :data-testid="`muse-video-${section.kind}-from`"
            >
              <template #selected>
                <span v-if="row.from">{{ row.from }}</span>
                <span v-else class="text-gray-400 dark:text-dark-400">{{ section.fromPlaceholder }}</span>
              </template>
            </Select>
          </div>
          <input
            v-else
            v-model="row.from"
            type="text"
            class="input min-w-0 flex-1"
            :placeholder="section.fromPlaceholder"
            :data-testid="`muse-video-${section.kind}-from`"
          />
          <svg class="h-4 w-4 flex-shrink-0 text-gray-400" fill="none" viewBox="0 0 24 24" stroke="currentColor" aria-hidden="true">
            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M14 5l7 7m0 0l-7 7m7-7H3" />
          </svg>
          <div v-if="section.kind === 'status'" class="min-w-0 flex-1">
            <Select
              v-model="row.to"
              :options="statusOptions"
              :placeholder="section.toPlaceholder"
              :searchable="false"
              :data-testid="`muse-video-${section.kind}-to`"
            >
              <template #selected>
                <span v-if="row.to">{{ row.to }}</span>
                <span v-else class="text-gray-400 dark:text-dark-400">{{ section.toPlaceholder }}</span>
              </template>
            </Select>
          </div>
          <input
            v-else
            v-model="row.to"
            type="text"
            class="input min-w-0 flex-1"
            :placeholder="section.toPlaceholder"
            :data-testid="`muse-video-${section.kind}-to`"
          />
          <button
            type="button"
            class="rounded p-2 text-gray-500 hover:bg-gray-100 hover:text-red-500 dark:text-gray-400 dark:hover:bg-dark-700"
            :title="t('common.delete')"
            :data-testid="`muse-video-${section.kind}-remove`"
            @click="removeRow(section.kind, index)"
          >
            <svg class="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" aria-hidden="true">
              <path
                stroke-linecap="round"
                stroke-linejoin="round"
                stroke-width="2"
                d="M19 7l-.867 12.142A2 2 0 0116.138 21H7.862a2 2 0 01-1.995-1.858L5 7m5 4v6m4-6v6M1 7h22M9 7V4a1 1 0 011-1h4a1 1 0 011 1v3"
              />
            </svg>
          </button>
        </div>
        <button
          type="button"
          class="text-xs font-medium text-primary-600 hover:text-primary-700 dark:text-primary-400 dark:hover:text-primary-300"
          :data-testid="`muse-video-${section.kind}-add`"
          @click="addRow(section.kind)"
        >
          + {{ t('admin.accounts.openai.museVideoMapping.addRow') }}
        </button>
      </div>
    </section>

    <p v-if="errorMessage" class="text-xs text-red-600 dark:text-red-400" data-testid="muse-video-mapping-error">
      {{ errorMessage }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import {
  MUSE_VIDEO_STANDARD_REQUEST_FIELDS,
  MUSE_VIDEO_STANDARD_RESPONSE_FIELDS,
  MUSE_VIDEO_STANDARD_STATUSES,
  validateMuseVideoFieldMapping,
  type MuseVideoFieldMappingState
} from './museVideoFieldMapping'

type MappingKind = keyof MuseVideoFieldMappingState

const props = defineProps<{ modelValue: MuseVideoFieldMappingState }>()
const emit = defineEmits<{ 'update:modelValue': [value: MuseVideoFieldMappingState] }>()
const { t } = useI18n()

const toOptions = (values: readonly string[]) => values.map((value) => ({ value, label: value }))
const requestFieldOptions = toOptions(MUSE_VIDEO_STANDARD_REQUEST_FIELDS)
const responseFieldOptions = toOptions(MUSE_VIDEO_STANDARD_RESPONSE_FIELDS)
const statusOptions = toOptions(MUSE_VIDEO_STANDARD_STATUSES)

const sections = computed(() =>
  (['request', 'response', 'status'] as const).map((kind) => ({
    kind,
    title: t(`admin.accounts.openai.museVideoMapping.${kind}Title`),
    hint: t(`admin.accounts.openai.museVideoMapping.${kind}Hint`),
    fromPlaceholder: t(`admin.accounts.openai.museVideoMapping.${kind}From`),
    toPlaceholder: t(`admin.accounts.openai.museVideoMapping.${kind}To`)
  }))
)

const errorMessage = computed(() => {
  const err = validateMuseVideoFieldMapping(props.modelValue)
  return err ? t(`admin.accounts.openai.museVideoMapping.errors.${err.key}`, { value: err.value }) : ''
})

const update = (kind: MappingKind, rows: MuseVideoFieldMappingState[MappingKind]) => {
  emit('update:modelValue', { ...props.modelValue, [kind]: rows })
}

const addRow = (kind: MappingKind) => {
  update(kind, [...props.modelValue[kind], { from: '', to: '' }])
}

const removeRow = (kind: MappingKind, index: number) => {
  update(
    kind,
    props.modelValue[kind].filter((_, i) => i !== index)
  )
}
</script>
