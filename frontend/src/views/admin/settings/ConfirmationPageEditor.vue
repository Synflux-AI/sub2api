<template>
  <section class="card space-y-5 p-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h2 class="text-lg font-semibold">{{ label('name') }}</h2>
      <div class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-secondary btn-sm" :disabled="busy || !page" @click="apply('restore')">
          {{ label('restore') }}
        </button>
        <button type="button" class="btn btn-primary btn-sm" :disabled="busy || !valid" @click="apply('save')">
          {{ label('save') }}
        </button>
      </div>
    </div>
    <div class="flex flex-wrap items-center gap-3">
      <select v-model="language" class="input w-auto" :disabled="busy" :aria-label="t('admin.settings.emailTemplates.locale')">
        <option value="zh">中文</option>
        <option value="en">English</option>
      </select>
      <div class="flex flex-wrap gap-1">
        <button v-for="key in states" :key="key" type="button" class="btn btn-sm"
          :class="state === key ? 'btn-primary' : 'btn-secondary'" :aria-pressed="state === key" @click="state = key">
          {{ label(key) }}
        </button>
      </div>
    </div>
    <div v-if="item" class="grid gap-6 xl:grid-cols-2">
      <fieldset class="min-w-0 space-y-3" :disabled="busy">
        <label class="block"><span class="input-label">{{ label('title') }}</span>
          <input v-model="item.title" class="input" maxlength="100" />
        </label>
        <label class="block"><span class="input-label">{{ label('body') }}</span>
          <textarea v-model="item.body" class="input" rows="3" maxlength="600"></textarea>
        </label>
        <label class="block"><span class="input-label">{{ label('hint') }}</span>
          <textarea v-model="item.hint" class="input" rows="2" maxlength="300"></textarea>
        </label>
        <label v-if="hasButton(state)" class="block"><span class="input-label">{{ label('button') }}</span>
          <input v-model="item.button" class="input" maxlength="48" />
        </label>
        <div class="grid grid-cols-2 gap-3">
          <label><span class="input-label">{{ label('layout') }}</span>
            <select v-model="item.layout" class="input">
              <option value="left">{{ label('left') }}</option>
              <option value="center">{{ label('center') }}</option>
            </select>
          </label>
          <label><span class="input-label">{{ label('style') }}</span>
            <select v-model="item.style" class="input">
              <option value="card">{{ label('card') }}</option>
              <option value="plain">{{ label('plain') }}</option>
            </select>
          </label>
        </div>
      </fieldset>
      <div class="min-w-0">
        <span class="input-label">{{ t('admin.settings.emailTemplates.livePreview') }}</span>
        <p v-if="invalidState" class="text-sm text-amber-700">{{ label(invalidState) }} · {{ label('required') }}</p>
        <button v-else-if="previewFailed" class="btn btn-secondary" type="button" @click="refresh++">{{ label('retry') }}</button>
        <iframe v-else sandbox="" referrerpolicy="no-referrer" :srcdoc="preview" :title="label('name')" class="h-[420px] w-full rounded-lg border border-gray-200" />
      </div>
    </div>
    <p v-else-if="busy">{{ t('common.loading') }}</p>
    <button v-else type="button" class="btn btn-secondary" @click="apply('get')">{{ label('retry') }}</button>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { confirmationPage, type ConfirmationPage, type ConfirmationState } from '@/api/admin/settings'
import { useAppStore } from '@/stores'

const { t, locale } = useI18n()
const app = useAppStore()
const label = (key: string) => t('admin.settings.confirmationPage.' + key)
const language = ref<'zh' | 'en'>(locale.value.startsWith('zh') ? 'zh' : 'en')
const drafts = ref<Partial<Record<'zh' | 'en', ConfirmationPage>>>({})
const states: ConfirmationState[] = ['confirm', 'success', 'expired', 'retry']
const state = ref<ConfirmationState>('confirm')
const page = computed(() => drafts.value[language.value])
const item = computed(() => page.value?.[state.value])
const busy = ref(false)
const preview = ref('')
const refresh = ref(0)
const previewFailed = ref(false)
const hasButton = (key: ConfirmationState) => key === 'confirm' || key === 'retry'
const invalidState = computed(() => states.find(key => {
  const entry = page.value?.[key]
  return !entry?.title.trim() || !entry.body.trim() || (hasButton(key) && !entry.button.trim())
}))
const valid = computed(() => page.value && !invalidState.value)

async function apply(action: 'get' | 'save' | 'restore') {
  if (action === 'restore' && !window.confirm(label('restoreConfirm'))) return
  const lang = language.value
  const api = confirmationPage(lang)
  busy.value = true
  try {
    if (action === 'save') {
      if (!page.value) return
      drafts.value[lang] = await api.save(page.value)
    } else {
      drafts.value[lang] = await api[action]()
    }
    if (action !== 'get') app.showSuccess(label(action === 'save' ? 'saved' : 'restored'))
  } catch {
    app.showError(label('error'))
  } finally {
    busy.value = false
  }
}

watch(language, () => {
  if (!page.value) void apply('get')
}, { immediate: true })

watch([page, state, refresh], (_, __, cleanup) => {
  previewFailed.value = false
  preview.value = ''
  if (!valid.value) return
  let stale = false
  const timer = setTimeout(async () => {
    if (!page.value) return
    try {
      const html = await confirmationPage(language.value).preview(state.value, page.value)
      if (!stale) preview.value = html
    } catch {
      if (!stale) previewFailed.value = true
    }
  }, 300)
  cleanup(() => {
    stale = true
    clearTimeout(timer)
  })
}, { deep: true })
</script>
