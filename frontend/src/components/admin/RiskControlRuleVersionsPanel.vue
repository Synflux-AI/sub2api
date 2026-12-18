<template>
  <div class="card" data-test="rule-versions-panel">
    <!-- Compact collapsible overview header -->
    <div class="flex flex-col gap-3 px-5 py-3.5 sm:flex-row sm:items-center sm:justify-between">
      <div class="min-w-0 flex-1">
        <div class="flex flex-wrap items-center gap-2">
          <h2 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('admin.riskControl.ruleVersions.title') }}
          </h2>
          <span
            v-if="activeVersion"
            class="inline-flex items-center gap-1 rounded-md bg-primary-50 px-2 py-0.5 font-mono text-xs font-semibold text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
          >
            <span data-test="active-rule-version">{{ activeVersion }}</span>
            <span
              v-if="activeVersionObj"
              data-test="active-rule-enabled-count"
              class="text-primary-500/80 dark:text-primary-400/80"
            >· {{ countEnabledCategories(activeVersionObj) }}/{{ RULE_CATEGORIES.length }}</span>
          </span>
          <span
            v-if="activeVersionObj"
            class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium"
            :class="activeVersionObj.is_builtin
              ? 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'
              : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'"
          >
            {{ activeVersionObj.is_builtin ? t('admin.riskControl.ruleVersions.builtinBadge') : t('admin.riskControl.ruleVersions.customBadge') }}
          </span>
          <span v-if="versions.length > 0" class="text-xs text-gray-400 dark:text-gray-500">
            {{ t('admin.riskControl.ruleVersions.versionCount', { count: versions.length }) }}
          </span>
        </div>
        <p v-if="activeVersionObj" class="mt-1 truncate text-xs text-gray-500 dark:text-gray-400">
          <span>{{ activeVersionObj.created_at ? formatDateTime(activeVersionObj.created_at) : t('admin.riskControl.ruleVersions.builtinTime') }}</span>
          <span v-if="activeVersionObj.note"> · {{ activeVersionObj.note }}</span>
        </p>
      </div>

      <div class="flex shrink-0 items-center gap-2">
        <button
          type="button"
          class="btn btn-secondary btn-sm inline-flex items-center gap-1.5"
          :disabled="loading"
          :title="t('admin.riskControl.refresh')"
          @click="loadVersions(false)"
        >
          <Icon name="refresh" size="xs" :class="loading ? 'animate-spin' : ''" />
        </button>
        <button
          type="button"
          data-test="toggle-rule-versions-btn"
          class="btn btn-sm inline-flex items-center gap-1.5"
          :class="expanded ? 'btn-secondary' : 'btn-primary'"
          @click="expanded = !expanded"
        >
          <Icon :name="expanded ? 'chevronUp' : 'edit'" size="xs" />
          {{ expanded ? t('admin.riskControl.ruleVersions.collapseBtn') : t('admin.riskControl.ruleVersions.manageBtn') }}
        </button>
      </div>
    </div>

    <!-- Expanded workspace -->
    <div v-if="expanded" class="border-t border-gray-100 px-5 py-4 dark:border-dark-700">
      <!-- Cache-clear failure recovery alert -->
      <div
        v-if="cacheClearError"
        data-test="cache-clear-recovery-alert"
        role="alert"
        class="mb-4 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-800/60 dark:bg-amber-900/20 dark:text-amber-200"
      >
        <p class="font-semibold">{{ t('admin.riskControl.ruleVersions.cacheClearErrorTitle') }}</p>
        <p class="mt-1 leading-5">{{ t('admin.riskControl.ruleVersions.cacheClearErrorHint') }}</p>
        <div class="mt-2.5 flex flex-wrap items-center gap-2">
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :disabled="loading"
            @click="loadVersions(false)"
          >
            {{ t('admin.riskControl.ruleVersions.refreshVersionsBtn') }}
          </button>
          <button
            type="button"
            data-test="manual-clear-hashes-btn"
            class="btn btn-secondary btn-sm"
            :disabled="clearingHashes"
            @click="handleManualClearHashes"
          >
            {{ t('admin.riskControl.ruleVersions.manualClearHashesBtn') }}
          </button>
        </div>
      </div>

      <!-- Sub-tabs -->
      <div class="mb-4 flex items-center gap-2 border-b border-gray-100 pb-2.5 dark:border-dark-700">
        <button
          type="button"
          data-test="rule-tab-editor"
          class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors"
          :class="activeTab === 'editor'
            ? 'bg-primary-50 text-primary-700 dark:bg-primary-900/30 dark:text-primary-300'
            : 'text-gray-500 hover:bg-gray-50 hover:text-gray-900 dark:text-gray-400 dark:hover:bg-dark-700 dark:hover:text-white'"
          @click="activeTab = 'editor'"
        >
          {{ t('admin.riskControl.ruleVersions.tabEditor') }}
        </button>
        <button
          type="button"
          data-test="rule-tab-history"
          class="inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium transition-colors"
          :class="activeTab === 'history'
            ? 'bg-primary-50 text-primary-700 dark:bg-primary-900/30 dark:text-primary-300'
            : 'text-gray-500 hover:bg-gray-50 hover:text-gray-900 dark:text-gray-400 dark:hover:bg-dark-700 dark:hover:text-white'"
          @click="activeTab = 'history'"
        >
          {{ t('admin.riskControl.ruleVersions.tabHistory') }}
          <span class="rounded-full bg-gray-100 px-1.5 py-0.2 text-[11px] text-gray-600 dark:bg-dark-700 dark:text-gray-300">
            {{ versions.length }}
          </span>
        </button>
      </div>

      <!-- TAB 1: Editor & Dry-run -->
      <div v-if="activeTab === 'editor'" class="space-y-4">
        <!-- Base version selector -->
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-2">
            <label class="text-xs font-medium text-gray-600 dark:text-gray-300" for="rule-base-version">
              {{ t('admin.riskControl.ruleVersions.baseVersion') }}
            </label>
            <select
              id="rule-base-version"
              v-model="baseVersionCode"
              data-test="rule-base-select"
              class="input h-8 w-auto min-w-[200px] py-1 text-xs font-mono"
              @change="applyBaseVersion(baseVersionCode)"
            >
              <option v-for="v in versions" :key="v.version_code" :value="v.version_code">
                {{ v.version_code }}{{ v.is_active ? ` (${t('admin.riskControl.ruleVersions.statusActive')})` : '' }}{{ v.is_builtin ? ` [${t('admin.riskControl.ruleVersions.builtinBadge')}]` : '' }}
              </option>
            </select>
            <button
              type="button"
              class="btn btn-secondary btn-sm text-xs"
              @click="applyBaseVersion(baseVersionCode)"
            >
              {{ t('admin.riskControl.ruleVersions.resetToBase') }}
            </button>
          </div>
          <span v-if="draftValidationError" class="text-xs text-red-600 dark:text-red-400">
            {{ draftValidationError }}
          </span>
        </div>

        <!-- Common prefix -->
        <div>
          <div class="mb-1 flex items-center justify-between gap-2">
            <label class="text-xs font-semibold text-gray-700 dark:text-gray-200" for="rule-common-prefix">
              {{ t('admin.riskControl.ruleVersions.commonPrefix') }}
            </label>
            <span
              class="font-mono text-[11px]"
              :class="isOverMax(draftPrefix, MAX_RULE_CHARS) ? 'text-red-600 dark:text-red-400' : 'text-gray-400 dark:text-gray-500'"
            >
              {{ t('admin.riskControl.ruleVersions.charCount', { count: runeLength(draftPrefix), max: MAX_RULE_CHARS }) }}
            </span>
          </div>
          <textarea
            id="rule-common-prefix"
            v-model="draftPrefix"
            data-test="rule-common-prefix"
            rows="2"
            class="input resize-y text-xs leading-5"
            :placeholder="t('admin.riskControl.ruleVersions.commonPrefixPlaceholder')"
          />
        </div>

        <!-- 13 Standard categories -->
        <div>
          <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <p class="text-xs font-semibold text-gray-700 dark:text-gray-200">
                {{ t('admin.riskControl.ruleVersions.categoriesTitle') }}
              </p>
              <span
                data-test="enabled-categories-count"
                class="rounded-full bg-primary-50 px-2 py-0.5 font-mono text-[11px] font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
              >
                {{ t('admin.riskControl.ruleVersions.enabledSummary', { enabled: enabledCount, total: RULE_CATEGORIES.length }) }}
              </span>
            </div>
            <div class="flex flex-wrap items-center gap-1.5">
              <button
                type="button"
                data-test="preset-all-13-btn"
                class="btn btn-secondary btn-sm px-2 py-0.5 text-[11px]"
                @click="applyCategoryPreset(RULE_CATEGORIES)"
              >
                {{ t('admin.riskControl.ruleVersions.presetAll13') }}
              </button>
              <button
                type="button"
                data-test="preset-high-risk-5-btn"
                class="btn btn-secondary btn-sm px-2 py-0.5 text-[11px]"
                @click="applyCategoryPreset(HIGH_RISK_FIVE_CATEGORIES)"
              >
                {{ t('admin.riskControl.ruleVersions.presetHighRisk5') }}
              </button>
            </div>
          </div>
          <div class="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
            <div
              v-for="cat in RULE_CATEGORIES"
              :key="cat"
              :data-test="`rule-card-${cat}`"
              class="rounded-lg border p-2.5 transition-opacity"
              :class="draftEnabledCategories[cat]
                ? 'border-gray-100 bg-gray-50/70 dark:border-dark-700 dark:bg-dark-900/30'
                : 'border-dashed border-gray-200 bg-gray-50/40 opacity-65 dark:border-dark-700 dark:bg-dark-900/15'"
            >
              <div class="flex items-center justify-between gap-2" :class="draftEnabledCategories[cat] ? 'mb-1' : ''">
                <div class="flex min-w-0 items-center gap-1.5">
                  <input
                    :id="`rule-toggle-${cat}`"
                    type="checkbox"
                    :data-test="`rule-toggle-${cat}`"
                    class="rounded border-gray-300"
                    :checked="draftEnabledCategories[cat]"
                    :disabled="draftEnabledCategories[cat] && enabledCount <= 1"
                    :title="draftEnabledCategories[cat] && enabledCount <= 1 ? t('admin.riskControl.ruleVersions.minEnabledTitle') : undefined"
                    @change="toggleCategory(cat, ($event.target as HTMLInputElement).checked)"
                  />
                  <label :for="`rule-cat-${cat}`" class="truncate text-xs font-medium text-gray-800 dark:text-gray-100">
                    {{ categoryLabel(cat) }}
                  </label>
                  <span class="truncate font-mono text-[11px] text-gray-400 dark:text-gray-500">{{ cat }}</span>
                  <span
                    v-if="!draftEnabledCategories[cat]"
                    class="rounded bg-gray-200/80 px-1 py-0.2 text-[10px] font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-400"
                  >
                    {{ t('admin.riskControl.ruleVersions.disabledBadge') }}
                  </span>
                  <span
                    v-if="isCategoryModified(cat)"
                    class="rounded bg-amber-100 px-1 py-0.2 text-[10px] font-medium text-amber-700 dark:bg-amber-900/40 dark:text-amber-300"
                  >
                    {{ t('admin.riskControl.ruleVersions.modifiedTag') }}
                  </span>
                </div>
                <span
                  v-if="draftEnabledCategories[cat]"
                  class="shrink-0 font-mono text-[11px]"
                  :class="isOverOrEmpty(draftRules[cat] ?? '', MAX_RULE_CHARS) ? 'text-red-600 dark:text-red-400' : 'text-gray-400 dark:text-gray-500'"
                >
                  {{ t('admin.riskControl.ruleVersions.charCount', { count: runeLength(draftRules[cat] ?? ''), max: MAX_RULE_CHARS }) }}
                </span>
              </div>
              <textarea
                v-if="draftEnabledCategories[cat]"
                :id="`rule-cat-${cat}`"
                v-model="draftRules[cat]"
                :data-test="`rule-input-${cat}`"
                rows="2"
                class="input resize-y text-xs leading-5"
              />
            </div>
          </div>
        </div>

        <!-- Dry-run comparison -->
        <div class="rounded-lg border border-gray-200 bg-gray-50/60 p-3 dark:border-dark-700 dark:bg-dark-900/30">
          <div class="mb-2 flex items-center justify-between gap-2">
            <p class="text-xs font-semibold text-gray-800 dark:text-gray-100">
              {{ t('admin.riskControl.ruleVersions.dryRunTitle') }}
            </p>
            <button
              type="button"
              data-test="dry-run-compare-btn"
              class="btn btn-secondary btn-sm inline-flex items-center gap-1.5"
              :disabled="dryRunning || !dryRunPrompt.trim() || Boolean(draftRuleContentError)"
              @click="runDryRunCompare"
            >
              <Icon name="beaker" size="xs" :class="dryRunning ? 'animate-pulse' : ''" />
              {{ dryRunning ? t('admin.riskControl.ruleVersions.dryRunning') : t('admin.riskControl.ruleVersions.dryRunBtn') }}
            </button>
          </div>
          <textarea
            v-model="dryRunPrompt"
            data-test="dry-run-prompt"
            rows="2"
            class="input resize-y text-xs"
            :placeholder="t('admin.riskControl.ruleVersions.dryRunPlaceholder')"
          />

          <p
            v-if="dryRunError"
            data-test="dry-run-error"
            role="alert"
            class="mt-2 rounded-md border border-red-200 bg-red-50 px-2.5 py-2 text-xs text-red-700 dark:border-red-800/60 dark:bg-red-900/20 dark:text-red-300"
          >
            {{ dryRunError }}
          </p>

          <!-- Dry-run comparison result -->
          <div v-if="dryRunComparison" data-test="dry-run-result" class="mt-3 space-y-2.5">
            <div class="flex flex-wrap items-center justify-between gap-2 rounded-md bg-white px-3 py-2 text-xs shadow-sm dark:bg-dark-800">
              <div class="flex flex-wrap items-center gap-3">
                <div class="flex items-center gap-1.5">
                  <span class="text-gray-500 dark:text-gray-400">
                    {{ t('admin.riskControl.ruleVersions.dryRunActiveCol') }} ({{ dryRunComparison.activeVersion }}):
                  </span>
                  <span
                    class="rounded-full px-2 py-0.5 text-[11px] font-medium"
                    :class="dryRunComparison.active.flagged ? 'bg-red-50 text-red-700 dark:bg-red-900/20 dark:text-red-300' : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'"
                  >
                    {{ dryRunComparison.active.flagged ? t('admin.riskControl.ruleVersions.dryRunFlagged') : t('admin.riskControl.ruleVersions.dryRunPassed') }}
                  </span>
                </div>
                <span class="text-gray-300 dark:text-dark-600">→</span>
                <div class="flex items-center gap-1.5">
                  <span class="text-gray-500 dark:text-gray-400">
                    {{ t('admin.riskControl.ruleVersions.dryRunDraftCol') }} ({{ dryRunComparison.draftVersion }}):
                  </span>
                  <span
                    class="rounded-full px-2 py-0.5 text-[11px] font-medium"
                    :class="dryRunComparison.draft.flagged ? 'bg-red-50 text-red-700 dark:bg-red-900/20 dark:text-red-300' : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'"
                  >
                    {{ dryRunComparison.draft.flagged ? t('admin.riskControl.ruleVersions.dryRunFlagged') : t('admin.riskControl.ruleVersions.dryRunPassed') }}
                  </span>
                </div>
              </div>
              <div class="flex flex-wrap items-center gap-2">
                <span
                  v-if="dryRunComparison.tokensSummary"
                  data-test="dry-run-tokens-summary"
                  class="rounded-full px-2 py-0.5 font-mono text-[11px] font-medium"
                  :class="dryRunComparison.tokensSummary.delta < 0
                    ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'
                    : dryRunComparison.tokensSummary.delta > 0
                      ? 'bg-amber-50 text-amber-700 dark:bg-amber-900/20 dark:text-amber-300'
                      : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'"
                >
                  {{ t('admin.riskControl.ruleVersions.dryRunTokensLabel') }}: {{ dryRunComparison.tokensSummary.label }}
                </span>
                <span
                  v-if="dryRunComparison.active.flagged !== dryRunComparison.draft.flagged"
                  class="rounded-full bg-amber-100 px-2 py-0.5 text-[11px] font-semibold text-amber-800 dark:bg-amber-900/40 dark:text-amber-200"
                >
                  {{ dryRunComparison.active.flagged
                    ? t('admin.riskControl.ruleVersions.dryRunChangeBlockToPass')
                    : t('admin.riskControl.ruleVersions.dryRunChangePassToBlock') }}
                </span>
              </div>
            </div>

            <div class="overflow-x-auto rounded-md border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800">
              <table class="min-w-[560px] w-full divide-y divide-gray-100 text-xs dark:divide-dark-700">
                <thead class="bg-gray-50 text-left text-[11px] text-gray-500 dark:bg-dark-900/40 dark:text-gray-400">
                  <tr>
                    <th class="px-2.5 py-1.5 font-medium">{{ t('admin.riskControl.ruleVersions.dryRunCategoryCol') }}</th>
                    <th class="px-2.5 py-1.5 text-right font-medium">{{ t('admin.riskControl.ruleVersions.dryRunThresholdCol') }}</th>
                    <th class="px-2.5 py-1.5 text-right font-medium">{{ t('admin.riskControl.ruleVersions.dryRunActiveCol') }}</th>
                    <th class="px-2.5 py-1.5 text-right font-medium">{{ t('admin.riskControl.ruleVersions.dryRunDraftCol') }}</th>
                    <th class="px-2.5 py-1.5 text-right font-medium">{{ t('admin.riskControl.ruleVersions.dryRunDeltaCol') }}</th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
                  <tr
                    v-for="row in dryRunComparison.rows"
                    :key="row.category"
                    :class="row.changed ? 'bg-amber-50/70 dark:bg-amber-900/15' : (!row.activeEnabled && !row.draftEnabled ? 'opacity-60' : '')"
                  >
                    <td class="px-2.5 py-1.5">
                      <span class="font-medium text-gray-800 dark:text-gray-100">{{ categoryLabel(row.category) }}</span>
                      <span class="ml-1 font-mono text-[11px] text-gray-400">{{ row.category }}</span>
                    </td>
                    <td class="px-2.5 py-1.5 text-right font-mono text-gray-500 dark:text-gray-400">
                      {{ formatPct(row.threshold) }}
                    </td>
                    <td
                      class="px-2.5 py-1.5 text-right font-mono"
                      :class="!row.activeEnabled
                        ? 'text-gray-400 dark:text-gray-500'
                        : row.activeHit
                          ? 'font-semibold text-red-600 dark:text-red-400'
                          : 'text-gray-700 dark:text-gray-300'"
                    >
                      {{ row.activeEnabled ? formatPct(row.activeScore) : `${t('admin.riskControl.ruleVersions.dryRunDisabled')} / —` }}
                    </td>
                    <td
                      class="px-2.5 py-1.5 text-right font-mono"
                      :class="!row.draftEnabled
                        ? 'text-gray-400 dark:text-gray-500'
                        : row.draftHit
                          ? 'font-semibold text-red-600 dark:text-red-400'
                          : 'text-gray-700 dark:text-gray-300'"
                    >
                      {{ row.draftEnabled ? formatPct(row.draftScore) : `${t('admin.riskControl.ruleVersions.dryRunDisabled')} / —` }}
                    </td>
                    <td class="px-2.5 py-1.5 text-right font-mono">
                      <span v-if="row.activeEnabled && row.draftEnabled" :class="deltaClass(row.delta)">
                        {{ formatDelta(row.delta) }}
                      </span>
                      <span v-else class="text-gray-400 dark:text-gray-500">—</span>
                      <span
                        v-if="!row.activeHit && row.draftHit"
                        class="ml-1.5 rounded bg-red-100 px-1 py-0.5 text-[10px] font-medium text-red-700 dark:bg-red-900/30 dark:text-red-300"
                      >
                        {{ t('admin.riskControl.ruleVersions.dryRunAddedHit') }}
                      </span>
                      <span
                        v-else-if="row.activeHit && !row.draftHit"
                        class="ml-1.5 rounded bg-emerald-100 px-1 py-0.5 text-[10px] font-medium text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300"
                      >
                        {{ t('admin.riskControl.ruleVersions.dryRunRemovedHit') }}
                      </span>
                      <span
                        v-if="row.activeEnabled && !row.draftEnabled"
                        class="ml-1.5 rounded bg-gray-100 px-1 py-0.5 text-[10px] font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300"
                      >
                        {{ t('admin.riskControl.ruleVersions.dryRunDimDisabled') }}
                      </span>
                      <span
                        v-else-if="!row.activeEnabled && row.draftEnabled"
                        class="ml-1.5 rounded bg-primary-50 px-1 py-0.5 text-[10px] font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
                      >
                        {{ t('admin.riskControl.ruleVersions.dryRunDimEnabled') }}
                      </span>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </div>

        <!-- Publish metadata & action -->
        <div class="rounded-lg border border-gray-200 bg-white p-3 dark:border-dark-700 dark:bg-dark-800/60">
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label class="mb-1 block text-xs font-medium text-gray-700 dark:text-gray-200" for="rule-version-code">
                {{ t('admin.riskControl.ruleVersions.versionCode') }}
              </label>
              <input
                id="rule-version-code"
                v-model.trim="draftVersionCode"
                data-test="rule-version-code"
                type="text"
                maxlength="64"
                class="input h-8 font-mono text-xs"
                :placeholder="t('admin.riskControl.ruleVersions.versionCodePlaceholder')"
              />
            </div>
            <div>
              <div class="mb-1 flex items-center justify-between">
                <label class="text-xs font-medium text-gray-700 dark:text-gray-200" for="rule-version-note">
                  {{ t('admin.riskControl.ruleVersions.note') }}
                </label>
                <span class="font-mono text-[11px] text-gray-400">
                  {{ t('admin.riskControl.ruleVersions.charCount', { count: runeLength(draftNote), max: MAX_NOTE_CHARS }) }}
                </span>
              </div>
              <input
                id="rule-version-note"
                v-model="draftNote"
                data-test="rule-version-note"
                type="text"
                class="input h-8 text-xs"
                :placeholder="t('admin.riskControl.ruleVersions.notePlaceholder')"
              />
            </div>
          </div>

          <div class="mt-3 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div class="flex flex-wrap items-center gap-4 text-xs text-gray-700 dark:text-gray-200">
              <label class="inline-flex cursor-pointer items-center gap-1.5">
                <input v-model="draftActivate" data-test="rule-activate-checkbox" type="checkbox" class="rounded border-gray-300" />
                {{ t('admin.riskControl.ruleVersions.activateNow') }}
              </label>
              <label
                class="inline-flex items-center gap-1.5"
                :class="draftActivate ? 'cursor-pointer' : 'cursor-not-allowed opacity-50'"
              >
                <input
                  v-model="draftClearHashes"
                  data-test="rule-clear-hashes-checkbox"
                  type="checkbox"
                  class="rounded border-gray-300"
                  :disabled="!draftActivate"
                />
                {{ t('admin.riskControl.ruleVersions.clearHashesOnActivate') }}
              </label>
            </div>
            <button
              type="button"
              data-test="publish-rule-version-btn"
              class="btn btn-primary btn-sm shrink-0"
              :disabled="publishing || Boolean(draftValidationError)"
              @click="publishVersion"
            >
              {{ publishing ? t('admin.riskControl.ruleVersions.publishing') : t('admin.riskControl.ruleVersions.publishBtn') }}
            </button>
          </div>
        </div>
      </div>

      <!-- TAB 2: Version history, Diff & Rollback -->
      <div v-else class="space-y-4">
        <div class="overflow-x-auto rounded-lg border border-gray-200 dark:border-dark-700">
          <table data-test="rule-versions-table" class="min-w-[680px] w-full divide-y divide-gray-100 text-xs dark:divide-dark-700">
            <thead class="bg-gray-50 text-left text-[11px] text-gray-500 dark:bg-dark-900/40 dark:text-gray-400">
              <tr>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colVersion') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colStatus') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colEnabledDims') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colNote') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colOperator') }}</th>
                <th class="px-3 py-2 font-medium">{{ t('admin.riskControl.ruleVersions.colTime') }}</th>
                <th class="px-3 py-2 text-right font-medium">{{ t('admin.riskControl.ruleVersions.colActions') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-gray-100 bg-white dark:divide-dark-700 dark:bg-dark-800">
              <tr v-for="v in versions" :key="v.version_code" :data-test="`version-row-${v.version_code}`">
                <td class="whitespace-nowrap px-3 py-2">
                  <span class="font-mono font-semibold text-gray-900 dark:text-white">{{ v.version_code }}</span>
                  <span
                    v-if="v.is_builtin"
                    class="ml-1.5 rounded bg-gray-100 px-1.5 py-0.5 text-[10px] font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300"
                  >
                    {{ t('admin.riskControl.ruleVersions.builtinBadge') }}
                  </span>
                </td>
                <td class="whitespace-nowrap px-3 py-2">
                  <span
                    class="inline-flex rounded-full px-2 py-0.5 text-[11px] font-medium"
                    :class="v.is_active
                      ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'
                      : 'bg-gray-100 text-gray-500 dark:bg-dark-700 dark:text-gray-400'"
                  >
                    {{ v.is_active ? t('admin.riskControl.ruleVersions.statusActive') : t('admin.riskControl.ruleVersions.statusHistory') }}
                  </span>
                </td>
                <td class="whitespace-nowrap px-3 py-2 font-mono text-gray-600 dark:text-gray-300">
                  <span :data-test="`version-dims-${v.version_code}`">
                    {{ countEnabledCategories(v) }}/{{ RULE_CATEGORIES.length }}
                  </span>
                </td>
                <td class="max-w-[220px] truncate px-3 py-2 text-gray-600 dark:text-gray-300" :title="v.note">
                  {{ v.note || '-' }}
                </td>
                <td class="whitespace-nowrap px-3 py-2 text-gray-500 dark:text-gray-400">
                  {{ v.created_by || (v.is_builtin ? t('admin.riskControl.ruleVersions.systemBuiltin') : '-') }}
                </td>
                <td class="whitespace-nowrap px-3 py-2 font-mono text-gray-500 dark:text-gray-400">
                  {{ v.created_at ? formatDateTime(v.created_at) : '-' }}
                </td>
                <td class="whitespace-nowrap px-3 py-2 text-right">
                  <div class="inline-flex items-center gap-1.5">
                    <button
                      v-if="!v.is_active"
                      type="button"
                      :data-test="`diff-btn-${v.version_code}`"
                      class="rounded px-2 py-1 text-xs font-medium text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
                      @click="toggleDiff(v.version_code)"
                    >
                      {{ t('admin.riskControl.ruleVersions.actionDiff') }}
                    </button>
                    <button
                      type="button"
                      :data-test="`load-draft-btn-${v.version_code}`"
                      class="rounded px-2 py-1 text-xs font-medium text-primary-600 hover:bg-primary-50 dark:text-primary-300 dark:hover:bg-primary-900/20"
                      @click="loadAsDraft(v)"
                    >
                      {{ t('admin.riskControl.ruleVersions.actionLoadDraft') }}
                    </button>
                    <button
                      v-if="!v.is_active"
                      type="button"
                      :data-test="`activate-btn-${v.version_code}`"
                      class="rounded px-2 py-1 text-xs font-medium text-amber-700 hover:bg-amber-50 dark:text-amber-300 dark:hover:bg-amber-900/20"
                      @click="openActivateConfirm(v)"
                    >
                      {{ t('admin.riskControl.ruleVersions.actionActivate') }}
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- Rule Diff panel -->
        <div
          v-if="diffTarget && activeVersionObj"
          data-test="rule-diff-panel"
          class="rounded-lg border border-gray-200 bg-gray-50/70 p-3 dark:border-dark-700 dark:bg-dark-900/30"
        >
          <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <p class="text-xs font-semibold text-gray-900 dark:text-white">
                {{ t('admin.riskControl.ruleVersions.diffTitle', { target: diffTarget.version_code, active: activeVersionObj.version_code }) }}
              </p>
              <span class="rounded-full bg-white px-2 py-0.5 text-[11px] font-medium text-gray-600 shadow-sm dark:bg-dark-800 dark:text-gray-300">
                {{ diffChangedCount > 0
                  ? t('admin.riskControl.ruleVersions.diffCount', { count: diffChangedCount })
                  : t('admin.riskControl.ruleVersions.diffNoChanges') }}
              </span>
            </div>
            <div class="flex items-center gap-3">
              <label class="inline-flex cursor-pointer items-center gap-1.5 text-xs text-gray-600 dark:text-gray-300">
                <input v-model="diffOnlyChanged" type="checkbox" class="rounded border-gray-300" />
                {{ t('admin.riskControl.ruleVersions.diffOnlyChanged') }}
              </label>
              <button
                type="button"
                class="rounded p-1 text-gray-400 hover:bg-gray-200/60 hover:text-gray-700 dark:hover:bg-dark-700 dark:hover:text-white"
                @click="diffVersionCode = null"
              >
                <Icon name="x" size="xs" />
              </button>
            </div>
          </div>

          <div v-if="visibleDiffRows.length === 0" class="py-3 text-center text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.riskControl.ruleVersions.diffNoChanges') }}
          </div>
          <div v-else class="space-y-2">
            <div
              v-for="item in visibleDiffRows"
              :key="item.key"
              class="rounded-md border p-2.5 text-xs"
              :class="item.changed
                ? 'border-amber-200 bg-white dark:border-amber-800/50 dark:bg-dark-800'
                : 'border-gray-100 bg-white/70 dark:border-dark-700 dark:bg-dark-800/60'"
            >
              <div class="mb-1.5 flex flex-wrap items-center gap-1.5">
                <p class="font-medium text-gray-800 dark:text-gray-100">
                  {{ item.label }}
                  <span v-if="item.code" class="ml-1 font-mono text-[11px] text-gray-400">{{ item.code }}</span>
                </p>
                <span
                  v-if="item.enabledChanged"
                  class="rounded px-1.5 py-0.5 text-[10px] font-medium"
                  :class="item.targetEnabled
                    ? 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200'
                    : 'bg-gray-200 text-gray-700 dark:bg-dark-700 dark:text-gray-200'"
                >
                  {{ item.targetEnabled
                    ? t('admin.riskControl.ruleVersions.diffDimEnabled')
                    : t('admin.riskControl.ruleVersions.diffDimDisabled') }}
                </span>
              </div>
              <div class="grid grid-cols-1 gap-2 md:grid-cols-2">
                <div class="rounded bg-gray-50 p-2 dark:bg-dark-900/50">
                  <div class="mb-1 flex items-center justify-between gap-2 text-[10px] font-medium text-gray-400">
                    <span>{{ t('admin.riskControl.ruleVersions.diffCurrentLabel', { version: activeVersionObj.version_code }) }}</span>
                    <span
                      v-if="item.code"
                      class="rounded px-1 py-0.2"
                      :class="item.activeEnabled
                        ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'
                        : 'bg-gray-200/80 text-gray-500 dark:bg-dark-700 dark:text-gray-400'"
                    >
                      {{ item.activeEnabled ? t('admin.riskControl.ruleVersions.enabledBadge') : t('admin.riskControl.ruleVersions.disabledBadge') }}
                    </span>
                  </div>
                  <p class="whitespace-pre-wrap break-words text-gray-700 dark:text-gray-300">
                    {{ item.activeText || t('admin.riskControl.ruleVersions.diffEmptyValue') }}
                  </p>
                </div>
                <div
                  class="rounded p-2"
                  :class="item.changed ? 'bg-amber-50/80 dark:bg-amber-900/20' : 'bg-gray-50 dark:bg-dark-900/50'"
                >
                  <div class="mb-1 flex items-center justify-between gap-2 text-[10px] font-medium text-gray-400">
                    <span>{{ t('admin.riskControl.ruleVersions.diffTargetLabel', { version: diffTarget.version_code }) }}</span>
                    <span
                      v-if="item.code"
                      class="rounded px-1 py-0.2"
                      :class="item.targetEnabled
                        ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300'
                        : 'bg-gray-200/80 text-gray-500 dark:bg-dark-700 dark:text-gray-400'"
                    >
                      {{ item.targetEnabled ? t('admin.riskControl.ruleVersions.enabledBadge') : t('admin.riskControl.ruleVersions.disabledBadge') }}
                    </span>
                  </div>
                  <p class="whitespace-pre-wrap break-words text-gray-800 dark:text-gray-100">
                    {{ item.targetText || t('admin.riskControl.ruleVersions.diffEmptyValue') }}
                  </p>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Secondary confirmation modal for rollback / activation -->
    <BaseDialog
      :show="Boolean(confirmTarget)"
      :title="t('admin.riskControl.ruleVersions.confirmTitle')"
      width="narrow"
      @close="closeActivateConfirm"
    >
      <div v-if="confirmTarget" class="space-y-3 text-sm text-gray-700 dark:text-gray-200">
        <p>
          {{ t('admin.riskControl.ruleVersions.confirmBody', { current: activeVersion, target: confirmTarget.version_code }) }}
        </p>
        <p v-if="confirmTarget.is_builtin" class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.riskControl.ruleVersions.confirmBuiltinHint') }}
        </p>
        <p v-if="confirmTarget.note" class="rounded-md bg-gray-50 px-3 py-2 text-xs text-gray-600 dark:bg-dark-900/50 dark:text-gray-300">
          {{ confirmTarget.note }}
        </p>
        <label class="flex cursor-pointer items-center gap-2 pt-1 text-xs text-gray-700 dark:text-gray-200">
          <input
            v-model="confirmClearHashes"
            data-test="confirm-clear-hashes-checkbox"
            type="checkbox"
            class="rounded border-gray-300"
          />
          {{ t('admin.riskControl.ruleVersions.confirmClearHashes') }}
        </label>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="activating" @click="closeActivateConfirm">
            {{ t('common.cancel') }}
          </button>
          <button
            type="button"
            data-test="confirm-activate-btn"
            class="btn btn-primary btn-sm"
            :disabled="activating"
            @click="confirmActivate"
          >
            {{ activating ? t('admin.riskControl.ruleVersions.activating') : t('admin.riskControl.ruleVersions.confirmBtn') }}
          </button>
        </div>
      </template>
    </BaseDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { adminAPI } from '@/api/admin'
import type {
  ContentModerationRuleVersion,
  ContentModerationTestAuditResult,
} from '@/api/admin/riskControl'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime as formatDateTimeValue } from '@/utils/format'

const props = defineProps<{
  thresholds: Record<string, number>
}>()

const emit = defineEmits<{
  (e: 'hashes-cleared'): void
}>()

const RULE_CATEGORIES = [
  'harassment',
  'harassment/threatening',
  'hate',
  'hate/threatening',
  'illicit',
  'illicit/violent',
  'self-harm',
  'self-harm/intent',
  'self-harm/instructions',
  'sexual',
  'sexual/minors',
  'violence',
  'violence/graphic',
] as const

const HIGH_RISK_FIVE_CATEGORIES = [
  'illicit',
  'illicit/violent',
  'self-harm/instructions',
  'sexual/minors',
  'violence/graphic',
] as const

const MAX_RULE_CHARS = 1000
const MAX_NOTE_CHARS = 500
const DEFAULT_BUILTIN_VERSION = 'content-audit-13-zh-v1'
const RESERVED_DRAFT_VERSION = 'draft'
const VERSION_CODE_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$/

const { t } = useI18n()
const appStore = useAppStore()

const expanded = ref(false)
const activeTab = ref<'editor' | 'history'>('editor')
const loading = ref(false)
const publishing = ref(false)
const activating = ref(false)
const dryRunning = ref(false)
const clearingHashes = ref(false)
const cacheClearError = ref(false)

const activeVersion = ref('')
const builtinVersion = ref('')
const versions = ref<ContentModerationRuleVersion[]>([])

const baseVersionCode = ref('')
const draftPrefix = ref('')
const draftRules = reactive<Record<string, string>>(
  Object.fromEntries(RULE_CATEGORIES.map((c) => [c, '']))
)
const draftEnabledCategories = reactive<Record<string, boolean>>(
  Object.fromEntries(RULE_CATEGORIES.map((c) => [c, true]))
)
const draftVersionCode = ref('')
const draftNote = ref('')
const draftActivate = ref(true)
const draftClearHashes = ref(false)
const draftInitialized = ref(false)

const dryRunPrompt = ref('')
const dryRunAudit = ref<ContentModerationTestAuditResult | null>(null)
const dryRunActive = ref<ContentModerationTestAuditResult | null>(null)
const dryRunError = ref('')

const diffVersionCode = ref<string | null>(null)
const diffOnlyChanged = ref(true)

const confirmTarget = ref<ContentModerationRuleVersion | null>(null)
const confirmClearHashes = ref(false)

watch(draftActivate, (val) => {
  if (!val) draftClearHashes.value = false
})

const activeVersionObj = computed(
  () => versions.value.find((v) => v.version_code === activeVersion.value) ?? versions.value.find((v) => v.is_active) ?? null
)

const diffTarget = computed(
  () => (diffVersionCode.value ? versions.value.find((v) => v.version_code === diffVersionCode.value) ?? null : null)
)

function runeLength(value: string): number {
  return [...value].length
}

function isOverMax(value: string, max: number): boolean {
  return runeLength(value.trim()) > max
}

function isOverOrEmpty(value: string, max: number): boolean {
  const trimmed = value.trim()
  return trimmed.length === 0 || runeLength(trimmed) > max
}

function resolveEnabledCategorySet(categories?: string[] | null): Set<string> {
  if (!Array.isArray(categories) || categories.length === 0) {
    return new Set<string>(RULE_CATEGORIES)
  }
  const allowed = new Set<string>(RULE_CATEGORIES)
  const set = new Set<string>()
  for (const cat of categories) {
    if (allowed.has(cat)) set.add(cat)
  }
  return set.size > 0 ? set : new Set<string>(RULE_CATEGORIES)
}

function countEnabledCategories(version: ContentModerationRuleVersion): number {
  return resolveEnabledCategorySet(version.enabled_categories).size
}

const enabledCategoriesList = computed(() =>
  RULE_CATEGORIES.filter((c) => Boolean(draftEnabledCategories[c]))
)

const enabledCount = computed(() => enabledCategoriesList.value.length)

function applyCategoryPreset(categories: readonly string[]) {
  const target = new Set<string>(categories)
  for (const cat of RULE_CATEGORIES) {
    draftEnabledCategories[cat] = target.has(cat)
  }
}

function toggleCategory(category: string, checked: boolean) {
  if (!checked && enabledCount.value <= 1 && draftEnabledCategories[category]) {
    return
  }
  draftEnabledCategories[category] = checked
}

function categoryLabel(category: string): string {
  return t(`admin.riskControl.ruleVersions.categories.${category}`)
}

function isCategoryModified(category: string): boolean {
  if (!activeVersionObj.value) return false
  const activeEnabled = resolveEnabledCategorySet(activeVersionObj.value.enabled_categories).has(category)
  if (Boolean(draftEnabledCategories[category]) !== activeEnabled) return true
  return draftRules[category]?.trim() !== (activeVersionObj.value.rules?.[category] ?? '').trim()
}

const draftRuleContentError = computed(() => {
  if (enabledCount.value === 0) {
    return t('admin.riskControl.ruleVersions.validationMinEnabled')
  }
  if (enabledCategoriesList.value.some((c) => (draftRules[c] ?? '').trim() === '')) {
    return t('admin.riskControl.ruleVersions.validationEmpty')
  }
  if (
    runeLength(draftPrefix.value.trim()) > MAX_RULE_CHARS ||
    RULE_CATEGORIES.some((c) => runeLength((draftRules[c] ?? '').trim()) > MAX_RULE_CHARS)
  ) {
    return t('admin.riskControl.ruleVersions.validationTooLong')
  }
  return ''
})

const draftValidationError = computed(() => {
  if (draftRuleContentError.value) return draftRuleContentError.value
  if (runeLength(draftNote.value.trim()) > MAX_NOTE_CHARS) {
    return t('admin.riskControl.ruleVersions.validationTooLong')
  }
  const code = draftVersionCode.value.trim()
  const effectiveBuiltin = builtinVersion.value || DEFAULT_BUILTIN_VERSION
  if (
    code !== '' &&
    (!VERSION_CODE_RE.test(code) || code === effectiveBuiltin || code === RESERVED_DRAFT_VERSION)
  ) {
    return t('admin.riskControl.ruleVersions.versionCodeInvalid')
  }
  return ''
})

const dryRunComparison = computed(() => {
  if (!dryRunAudit.value || !dryRunActive.value) return null
  const active = dryRunActive.value
  const draft = dryRunAudit.value
  const activeEnabledSet = resolveEnabledCategorySet(active.enabled_categories)
  const draftEnabledSet = resolveEnabledCategorySet(draft.enabled_categories)
  const rows = RULE_CATEGORIES.map((category) => {
    const threshold = draft.thresholds?.[category] ?? active.thresholds?.[category] ?? props.thresholds[category] ?? 0
    const activeEnabled = activeEnabledSet.has(category)
    const draftEnabled = draftEnabledSet.has(category)
    const activeScore = activeEnabled ? (active.category_scores?.[category] ?? 0) : 0
    const draftScore = draftEnabled ? (draft.category_scores?.[category] ?? 0) : 0
    const activeHit = activeEnabled && activeScore >= threshold
    const draftHit = draftEnabled && draftScore >= threshold
    const delta = activeEnabled && draftEnabled ? draftScore - activeScore : 0
    return {
      category,
      threshold,
      activeEnabled,
      draftEnabled,
      activeScore,
      draftScore,
      activeHit,
      draftHit,
      delta,
      changed: activeEnabled !== draftEnabled || activeHit !== draftHit || Math.abs(delta) >= 0.05,
    }
  })
  const activeTokens = active.input_tokens ?? 0
  const draftTokens = draft.input_tokens ?? 0
  let tokensSummary: { label: string; delta: number } | null = null
  if (activeTokens > 0 && draftTokens > 0) {
    const delta = draftTokens - activeTokens
    const pct = Math.round((delta / activeTokens) * 100)
    const sign = pct > 0 ? '+' : ''
    tokensSummary = {
      delta,
      label: `${activeTokens.toLocaleString('en-US')} → ${draftTokens.toLocaleString('en-US')} tokens (${sign}${pct}%)`,
    }
  } else if (draftTokens > 0 || activeTokens > 0) {
    const a = activeTokens > 0 ? activeTokens.toLocaleString('en-US') : '—'
    const d = draftTokens > 0 ? draftTokens.toLocaleString('en-US') : '—'
    tokensSummary = { delta: 0, label: `${a} → ${d} tokens` }
  }
  return {
    active,
    draft,
    activeVersion: active.rules_version || active.engine_meta?.rules_version || activeVersion.value,
    draftVersion: draft.rules_version || draft.engine_meta?.rules_version || 'draft',
    tokensSummary,
    rows,
  }
})

const diffRows = computed(() => {
  if (!diffTarget.value || !activeVersionObj.value) return []
  const active = activeVersionObj.value
  const target = diffTarget.value
  const activeEnabledSet = resolveEnabledCategorySet(active.enabled_categories)
  const targetEnabledSet = resolveEnabledCategorySet(target.enabled_categories)
  const list = [
    {
      key: '__common_prefix__',
      label: t('admin.riskControl.ruleVersions.commonPrefix'),
      code: '',
      activeEnabled: true,
      targetEnabled: true,
      enabledChanged: false,
      activeText: active.common_prefix ?? '',
      targetText: target.common_prefix ?? '',
      changed: (active.common_prefix ?? '').trim() !== (target.common_prefix ?? '').trim(),
    },
    ...RULE_CATEGORIES.map((cat) => {
      const a = active.rules?.[cat] ?? ''
      const b = target.rules?.[cat] ?? ''
      const activeEnabled = activeEnabledSet.has(cat)
      const targetEnabled = targetEnabledSet.has(cat)
      const enabledChanged = activeEnabled !== targetEnabled
      return {
        key: cat,
        label: categoryLabel(cat),
        code: cat,
        activeEnabled,
        targetEnabled,
        enabledChanged,
        activeText: a,
        targetText: b,
        changed: enabledChanged || a.trim() !== b.trim(),
      }
    }),
  ]
  return list
})

const diffChangedCount = computed(() => diffRows.value.filter((r) => r.changed).length)
const visibleDiffRows = computed(() =>
  diffOnlyChanged.value ? diffRows.value.filter((r) => r.changed) : diffRows.value
)

function applyVersionToDraft(version: ContentModerationRuleVersion) {
  baseVersionCode.value = version.version_code
  draftPrefix.value = version.common_prefix ?? ''
  const enabledSet = resolveEnabledCategorySet(version.enabled_categories)
  for (const cat of RULE_CATEGORIES) {
    draftRules[cat] = version.rules?.[cat] ?? ''
    draftEnabledCategories[cat] = enabledSet.has(cat)
  }
  draftInitialized.value = true
}

function applyBaseVersion(code: string) {
  const target = versions.value.find((v) => v.version_code === code)
  if (target) applyVersionToDraft(target)
}

function buildTrimmedRules(): Record<string, string> {
  return Object.fromEntries(RULE_CATEGORIES.map((c) => [c, (draftRules[c] ?? '').trim()]))
}

async function loadVersions(silent = true) {
  loading.value = true
  try {
    const res = await adminAPI.riskControl.listRuleVersions('typesafe')
    activeVersion.value = res.active_version
    builtinVersion.value = res.builtin_version
    versions.value = res.versions ?? []
    cacheClearError.value = false
    if (!draftInitialized.value) {
      const active = versions.value.find((v) => v.version_code === res.active_version) ?? versions.value[0]
      if (active) applyVersionToDraft(active)
    }
    if (diffVersionCode.value && diffVersionCode.value === res.active_version) {
      diffVersionCode.value = null
    }
  } catch (err: unknown) {
    if (!silent) {
      appStore.showError(extractApiErrorMessage(err, t('admin.riskControl.ruleVersions.loadFailed')))
    }
  } finally {
    loading.value = false
  }
}

async function runDryRunCompare() {
  if (dryRunning.value || !dryRunPrompt.value.trim() || draftRuleContentError.value) return
  dryRunning.value = true
  dryRunError.value = ''
  try {
    const res = await adminAPI.riskControl.testAPIKeys({
      engine: 'typesafe',
      prompt: dryRunPrompt.value,
      thresholds: props.thresholds,
      rule_override: {
        common_prefix: draftPrefix.value.trim(),
        rules: buildTrimmedRules(),
        enabled_categories: [...enabledCategoriesList.value],
      },
      compare_with_active: true,
    })
    if (!res.audit_result || !res.active_result) {
      dryRunAudit.value = null
      dryRunActive.value = null
      const itemError = res.items
        ?.map((item) => item.last_error?.trim() || (item as { error?: string }).error?.trim() || '')
        .find((msg) => msg.length > 0)
      const errMsg = itemError || t('admin.riskControl.ruleVersions.dryRunFailed')
      dryRunError.value = errMsg
      appStore.showError(errMsg)
      return
    }
    dryRunAudit.value = res.audit_result
    dryRunActive.value = res.active_result
  } catch (err: unknown) {
    dryRunAudit.value = null
    dryRunActive.value = null
    const errMsg = extractApiErrorMessage(err, t('admin.riskControl.ruleVersions.dryRunFailed'))
    dryRunError.value = errMsg
    appStore.showError(errMsg)
  } finally {
    dryRunning.value = false
  }
}

async function publishVersion() {
  if (publishing.value || draftValidationError.value) return
  publishing.value = true
  cacheClearError.value = false
  const requestedClearHashes = draftActivate.value && draftClearHashes.value
  try {
    const res = await adminAPI.riskControl.createRuleVersion({
      engine: 'typesafe',
      version_code: draftVersionCode.value.trim() || undefined,
      common_prefix: draftPrefix.value.trim(),
      rules: buildTrimmedRules(),
      enabled_categories: [...enabledCategoriesList.value],
      note: draftNote.value.trim() || undefined,
      activate: draftActivate.value,
      clear_flagged_hashes: requestedClearHashes,
    })
    if (draftActivate.value && requestedClearHashes) {
      appStore.showSuccess(
        t('admin.riskControl.ruleVersions.publishActivatedCleared', {
          version: res.version.version_code,
          count: res.cleared_flagged_hashes,
        })
      )
      emit('hashes-cleared')
    } else if (draftActivate.value) {
      appStore.showSuccess(
        t('admin.riskControl.ruleVersions.publishActivatedSuccess', { version: res.version.version_code })
      )
    } else {
      appStore.showSuccess(
        t('admin.riskControl.ruleVersions.publishSuccess', { version: res.version.version_code })
      )
    }
    draftVersionCode.value = ''
    draftNote.value = ''
    draftClearHashes.value = false
    draftInitialized.value = false
    await loadVersions(true)
  } catch (err: unknown) {
    if (requestedClearHashes) {
      cacheClearError.value = true
    }
    appStore.showError(extractApiErrorMessage(err, t('admin.riskControl.ruleVersions.publishFailed')))
  } finally {
    publishing.value = false
  }
}

function toggleDiff(versionCode: string) {
  diffVersionCode.value = diffVersionCode.value === versionCode ? null : versionCode
}

function loadAsDraft(version: ContentModerationRuleVersion) {
  applyVersionToDraft(version)
  activeTab.value = 'editor'
  appStore.showSuccess(t('admin.riskControl.ruleVersions.draftLoaded', { version: version.version_code }))
}

function openActivateConfirm(version: ContentModerationRuleVersion) {
  confirmTarget.value = version
  confirmClearHashes.value = false
}

function closeActivateConfirm() {
  if (activating.value) return
  confirmTarget.value = null
  confirmClearHashes.value = false
}

async function confirmActivate() {
  if (!confirmTarget.value || activating.value) return
  activating.value = true
  cacheClearError.value = false
  const targetCode = confirmTarget.value.version_code
  const requestedClearHashes = confirmClearHashes.value
  try {
    const res = await adminAPI.riskControl.activateRuleVersion(targetCode, {
      engine: 'typesafe',
      clear_flagged_hashes: requestedClearHashes,
    })
    if (requestedClearHashes) {
      appStore.showSuccess(
        t('admin.riskControl.ruleVersions.activateClearedSuccess', {
          version: res.active_version,
          count: res.cleared_flagged_hashes,
        })
      )
      emit('hashes-cleared')
    } else {
      appStore.showSuccess(
        t('admin.riskControl.ruleVersions.activateSuccess', { version: res.active_version })
      )
    }
    confirmTarget.value = null
    confirmClearHashes.value = false
    draftInitialized.value = false
    await loadVersions(true)
  } catch (err: unknown) {
    if (requestedClearHashes) {
      cacheClearError.value = true
      confirmTarget.value = null
      confirmClearHashes.value = false
    }
    appStore.showError(extractApiErrorMessage(err, t('admin.riskControl.ruleVersions.activateFailed')))
  } finally {
    activating.value = false
  }
}

async function handleManualClearHashes() {
  if (clearingHashes.value) return
  clearingHashes.value = true
  try {
    const result = await adminAPI.riskControl.clearFlaggedHashes()
    cacheClearError.value = false
    emit('hashes-cleared')
    appStore.showSuccess(t('admin.riskControl.flaggedHashesCleared', { count: result.deleted }))
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('admin.riskControl.flaggedHashesClearFailed')))
  } finally {
    clearingHashes.value = false
  }
}

function formatPct(score: number): string {
  return `${(Math.max(0, score) * 100).toFixed(1)}%`
}

function formatDelta(delta: number): string {
  const pct = (delta * 100).toFixed(1)
  if (delta > 0.0005) return `+${pct}%`
  if (delta < -0.0005) return `${pct}%`
  return '0.0%'
}

function deltaClass(delta: number): string {
  if (delta >= 0.05) return 'font-semibold text-red-600 dark:text-red-400'
  if (delta <= -0.05) return 'font-semibold text-emerald-600 dark:text-emerald-400'
  return 'text-gray-500 dark:text-gray-400'
}

function formatDateTime(value: string): string {
  return formatDateTimeValue(value)
}

onMounted(() => {
  void loadVersions(true)
})
</script>
