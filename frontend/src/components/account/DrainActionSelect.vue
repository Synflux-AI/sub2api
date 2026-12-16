<template>
  <div class="mt-2 flex flex-wrap items-center gap-2 text-xs">
    <span v-if="unlimited" class="text-gray-500">{{ t('admin.accounts.drainManual') }}</span>
    <template v-else>
      <span class="text-gray-500">{{ t('admin.accounts.drainAfter') }}</span>
      <button
        v-for="action in actions"
        :key="action"
        type="button"
        :aria-pressed="model === action"
        class="rounded-md border px-2.5 py-1"
        :class="model === action
          ? 'border-amber-500 bg-amber-50 font-medium text-amber-700'
          : 'border-gray-200 text-gray-600 hover:bg-gray-50 dark:border-dark-600 dark:text-gray-300'"
        @click="model = action"
      >
        {{ t(action === 'resume' ? 'admin.accounts.drainResume' : 'admin.accounts.drainPause') }}
      </button>
    </template>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { DrainAfterAction } from '@/types'

defineProps<{ unlimited: boolean }>()
const model = defineModel<DrainAfterAction>({ required: true })
const actions = ['resume', 'pause'] as const
const { t } = useI18n()
</script>
