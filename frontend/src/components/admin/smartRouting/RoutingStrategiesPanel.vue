<template>
  <div class="space-y-4">
    <div class="flex flex-wrap items-center gap-3">
      <div class="min-w-0 flex-1">
        <h2 class="text-sm text-gray-500 dark:text-dark-400">
          {{ t('admin.routingStrategies.description') }}
        </h2>
      </div>
      <div class="grid w-full grid-cols-[auto_1fr_1fr] gap-2 sm:flex sm:w-auto sm:flex-wrap sm:items-center sm:justify-end">
        <button @click="loadStrategies" :disabled="loading" class="btn btn-secondary px-3 sm:px-4" :title="t('common.refresh')">
          <Icon name="refresh" size="md" :class="loading ? 'animate-spin' : ''" />
        </button>
        <button @click="openTester" class="btn btn-secondary">
          {{ t('admin.routingStrategies.tester') }}
        </button>
        <button @click="openCreateDialog" class="btn btn-primary">
          <Icon name="plus" size="md" class="mr-1" />
          {{ t('admin.routingStrategies.create') }}
        </button>
      </div>
    </div>

    <div class="card overflow-hidden">
        <DataTable :columns="columns" :data="strategies" :loading="loading">
          <template #cell-name="{ row }">
            <div class="min-w-0">
              <div class="truncate font-medium text-gray-900 dark:text-white">{{ row.name }}</div>
              <div v-if="row.description" class="mt-0.5 truncate text-xs text-gray-500 dark:text-dark-400">
                {{ row.description }}
              </div>
              <div class="mt-0.5 text-xs text-gray-400">#{{ row.id }}</div>
            </div>
          </template>

          <template #cell-scope="{ row }">
            <div class="text-sm text-gray-600 dark:text-gray-300">
              <div>{{ row.platform ? row.platform : t('admin.routingStrategies.anyPlatform') }}</div>
              <div class="text-xs text-gray-400" :title="groupsLabel(row.group_ids)">{{ groupsScopeText(row.group_ids) }}</div>
            </div>
          </template>

          <template #cell-conditions="{ row }">
            <span class="break-all text-sm text-gray-600 dark:text-gray-300">{{ conditionsSummary(row) }}</span>
          </template>

          <template #cell-action="{ row }">
            <span :class="['badge', row.action === 'restrict' ? 'badge-warning' : 'badge-gray']">
              {{ row.action === 'restrict' ? t('admin.routingStrategies.actionRestrict') : t('admin.routingStrategies.actionPrefer') }}
            </span>
          </template>

          <template #cell-accounts="{ row }">
            <span class="break-words text-sm text-gray-600 dark:text-gray-300">{{ accountsSummary(row.account_ids) }}</span>
          </template>

          <template #cell-enabled="{ row }">
            <span :class="['badge', row.enabled ? 'badge-success' : 'badge-gray']">
              {{ row.enabled ? t('admin.routingStrategies.enabled') : t('admin.routingStrategies.disabled') }}
            </span>
          </template>

          <template #cell-actions="{ row }">
            <div class="flex items-center justify-end space-x-1">
              <button
                @click="openEditDialog(row)"
                class="rounded-lg p-1.5 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-700 dark:hover:bg-dark-600 dark:hover:text-gray-300"
                :title="t('common.edit')"
              >
                <Icon name="edit" size="sm" />
              </button>
              <button
                @click="handleDelete(row)"
                class="rounded-lg p-1.5 text-gray-500 transition-colors hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20 dark:hover:text-red-400"
                :title="t('common.delete')"
              >
                <Icon name="trash" size="sm" />
              </button>
            </div>
          </template>

          <template #empty>
            <EmptyState
              :title="t('admin.routingStrategies.empty')"
              :action-text="t('admin.routingStrategies.create')"
              @action="openCreateDialog"
            />
          </template>
        </DataTable>
    </div>

    <!-- Create/Edit Dialog -->
    <BaseDialog
      :show="showEditDialog"
      :title="isEditing ? t('admin.routingStrategies.edit') : t('admin.routingStrategies.create')"
      width="extra-wide"
      @close="closeEdit"
    >
      <form id="routing-strategy-form" @submit.prevent="handleSave" class="space-y-4">
        <div class="grid grid-cols-1 gap-4 md:grid-cols-2">
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.name') }}</label>
            <input v-model="form.name" type="text" class="input" required />
          </div>
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.priority') }}</label>
            <input v-model.number="form.priority" type="number" min="0" class="input" />
            <p class="input-hint">{{ t('admin.routingStrategies.priorityHint') }}</p>
          </div>
        </div>

        <div>
          <label class="input-label">{{ t('admin.routingStrategies.strategyDescription') }}</label>
          <input v-model="form.description" type="text" class="input" />
        </div>

        <div class="grid grid-cols-1 gap-4 md:grid-cols-3">
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.platform') }}</label>
            <Select
              :model-value="form.platform"
              :options="platformOptions"
              @update:model-value="(v) => onPlatformChange(v as string)"
            />
          </div>
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.group') }}</label>
            <MultiSelect
              v-model="form.group_ids"
              :options="groupOptions"
              :exclusive-empty-label="t('admin.routingStrategies.globalScope')"
              :no-results-text="t('common.noOptionsFound')"
              :aria-label="t('admin.routingStrategies.group')"
              :search-placeholder="t('common.searchPlaceholder')"
              searchable
            />
            <p class="input-hint">{{ t('admin.routingStrategies.groupHint') }}</p>
          </div>
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.action') }}</label>
            <Select v-model="form.action" :options="actionOptions" />
          </div>
        </div>


        <!-- Conditions -->
        <div>
          <div class="mb-2 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
            <label class="input-label mb-0">{{ t('admin.routingStrategies.conditions') }}</label>
            <div class="grid grid-cols-[minmax(0,1fr)_auto] gap-2 sm:flex sm:items-center">
              <Select v-model="form.match_mode" :options="matchModeOptions" class="w-full sm:w-44" />
              <button type="button" @click="addCondition" class="btn btn-secondary btn-sm">
                <Icon name="plus" size="sm" class="mr-1" />
                {{ t('admin.routingStrategies.addCondition') }}
              </button>
            </div>
          </div>

          <p v-if="form.conditions.length === 0" class="input-hint">
            {{ t('admin.routingStrategies.noConditions') }}
          </p>

          <div
            v-for="(cond, idx) in form.conditions"
            :key="idx"
            class="mb-2 grid grid-cols-1 gap-2 rounded-lg border border-gray-200 p-2 dark:border-dark-700 sm:grid-cols-12 sm:items-center sm:border-0 sm:p-0"
          >
            <Select
              :model-value="cond.type"
              :options="conditionTypeOptions"
              class="sm:col-span-3"
              @update:model-value="(v) => onConditionTypeChange(idx, v as string)"
            />
            <Select
              v-if="cond.type !== 'client'"
              v-model="cond.op"
              :options="opOptionsFor(cond.type)"
              class="sm:col-span-3"
            />
            <Select
              v-if="cond.type === 'client'"
              v-model="cond.value"
              :options="clientOptions"
              class="sm:col-span-8"
            />
            <input
              v-else
              v-model="cond.value"
              type="text"
              class="input sm:col-span-5"
              :placeholder="conditionValuePlaceholder(cond.type)"
            />
            <button
              type="button"
              @click="removeCondition(idx)"
              class="flex h-10 w-10 items-center justify-center justify-self-end rounded-lg p-1.5 text-gray-500 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20 sm:col-span-1 sm:h-auto sm:w-auto sm:justify-self-stretch"
              :title="t('common.delete')"
            >
              <Icon name="trash" size="sm" />
            </button>
          </div>
        </div>

        <!-- Target accounts -->
        <div>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <label class="input-label mb-0">{{ t('admin.routingStrategies.accounts') }}</label>
              <span
                :class="[
                  'badge text-xs',
                  form.account_ids.length > 0 ? 'badge-primary' : 'badge-gray'
                ]"
              >
                {{ t('admin.routingStrategies.selectedAccountsCount', { count: form.account_ids.length }) }}
              </span>
            </div>
            <button
              type="button"
              data-testid="selected-only-toggle"
              :aria-pressed="showSelectedAccountsOnly"
              @click="showSelectedAccountsOnly = !showSelectedAccountsOnly"
              :class="[
                'inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-xs font-medium transition-colors',
                showSelectedAccountsOnly
                  ? 'border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-400 dark:bg-primary-900/30 dark:text-primary-300'
                  : 'border-gray-200 bg-white text-gray-600 hover:bg-gray-50 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-300 dark:hover:bg-dark-700'
              ]"
            >
              <span>{{ t('admin.routingStrategies.selectedOnly') }}</span>
              <span class="font-mono text-[11px] opacity-80">({{ form.account_ids.length }})</span>
            </button>
          </div>
          <p class="input-hint mt-1">{{ t('admin.routingStrategies.accountsHint') }}</p>

          <!-- Search & Status Filter -->
          <div class="mt-2 flex flex-col gap-2 sm:flex-row sm:items-center">
            <SearchInput
              v-model="accountSearch"
              :placeholder="t('admin.accounts.searchAccounts')"
              class="min-w-0 flex-1"
            />
            <Select
              v-model="accountStatusFilter"
              data-testid="account-status-filter"
              :options="accountStatusOptions"
              :aria-label="t('admin.accounts.columns.status')"
              class="w-full sm:w-44"
            />
          </div>

          <p class="input-hint mt-1.5">{{ t('admin.routingStrategies.accountPriorityHint') }}</p>

          <!-- Account List Table -->
          <div class="mt-2 overflow-hidden rounded-lg border border-gray-200 dark:border-dark-600">
            <div class="max-h-72 overflow-auto">
              <table
                data-testid="target-accounts-table"
                class="min-w-full divide-y divide-gray-200 text-sm dark:divide-dark-700"
              >
                <thead class="sticky top-0 z-10 bg-gray-50 text-xs font-medium text-gray-500 dark:bg-dark-800 dark:text-dark-400">
                  <tr>
                    <th scope="col" class="w-10 px-3 py-2.5 text-center">
                      <input
                        type="checkbox"
                        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
                        :checked="allFilteredSelected"
                        :indeterminate.prop="someFilteredSelected"
                        :disabled="filteredAccounts.length === 0"
                        :aria-label="t('admin.routingStrategies.selectAllVisible')"
                        @change="toggleAllFilteredAccounts"
                      />
                    </th>
                    <th scope="col" class="px-3 py-2.5 text-left font-medium">
                      {{ t('admin.accounts.columns.name') }}
                    </th>
                    <th scope="col" class="w-20 whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {{ t('admin.accounts.columns.id') }}
                    </th>
                    <th scope="col" class="whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {{ t('admin.accounts.columns.platformType') }}
                    </th>
                    <th scope="col" class="whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {{ t('admin.accounts.columns.capacity') }}
                    </th>
                    <th scope="col" class="whitespace-nowrap px-3 py-2.5 text-left font-medium">
                      {{ t('admin.accounts.columns.status') }}
                    </th>
                    <th scope="col" class="w-28 whitespace-nowrap px-3 py-2.5 text-right font-medium">
                      {{ t('admin.routingStrategies.accountPriorityLabel') }}
                    </th>
                  </tr>
                </thead>
                <tbody class="divide-y divide-gray-100 bg-white dark:divide-dark-700/60 dark:bg-dark-900/40">
                  <tr
                    v-for="acc in filteredAccounts"
                    :key="acc.id"
                    data-testid="target-account-row"
                    :class="[
                      'cursor-pointer transition-colors hover:bg-gray-50 dark:hover:bg-dark-700/60',
                      selectedAccountIdSet.has(acc.id) && 'bg-primary-50/50 dark:bg-primary-900/15'
                    ]"
                    @click="toggleAccount(acc.id)"
                  >
                    <td class="px-3 py-2 text-center" @click.stop>
                      <input
                        type="checkbox"
                        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
                        :checked="selectedAccountIdSet.has(acc.id)"
                        :aria-label="acc.name"
                        @change="toggleAccount(acc.id)"
                      />
                    </td>
                    <td class="max-w-[220px] px-3 py-2">
                      <div class="truncate font-medium text-gray-900 dark:text-white" :title="acc.name">
                        {{ acc.name }}
                      </div>
                    </td>
                    <td class="whitespace-nowrap px-3 py-2">
                      <span class="font-mono text-xs text-gray-500 dark:text-gray-400">#{{ acc.id }}</span>
                    </td>
                    <td class="whitespace-nowrap px-3 py-2">
                      <PlatformTypeBadge :platform="acc.platform" :type="acc.type" />
                    </td>
                    <td class="whitespace-nowrap px-3 py-2">
                      <CapacityBadge
                        v-if="acc.concurrency > 0"
                        :color-class="accountConcurrencyClass(acc)"
                        :current="acc.current_concurrency || 0"
                        :max="acc.concurrency"
                      >
                        <svg class="h-2.5 w-2.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2">
                          <path
                            stroke-linecap="round"
                            stroke-linejoin="round"
                            d="M3.75 6A2.25 2.25 0 016 3.75h2.25A2.25 2.25 0 0110.5 6v2.25a2.25 2.25 0 01-2.25 2.25H6a2.25 2.25 0 01-2.25-2.25V6zM3.75 15.75A2.25 2.25 0 016 13.5h2.25a2.25 2.25 0 012.25 2.25V18a2.25 2.25 0 01-2.25 2.25H6A2.25 2.25 0 013.75 18v-2.25zM13.5 6a2.25 2.25 0 012.25-2.25H18A2.25 2.25 0 0120.25 6v2.25A2.25 2.25 0 0118 10.5h-2.25a2.25 2.25 0 01-2.25-2.25V6zM13.5 15.75a2.25 2.25 0 012.25-2.25H18a2.25 2.25 0 012.25 2.25V18A2.25 2.25 0 0118 20.25h-2.25A2.25 2.25 0 0113.5 18v-2.25z"
                          />
                        </svg>
                      </CapacityBadge>
                      <span v-else class="text-xs text-gray-400 dark:text-dark-500">—</span>
                    </td>
                    <td class="whitespace-nowrap px-3 py-2">
                      <AccountStatusIndicator v-if="acc.status" :account="acc" />
                      <span v-else class="text-xs text-gray-400 dark:text-dark-500">—</span>
                    </td>
                    <td class="whitespace-nowrap px-3 py-2 text-right" @click.stop>
                      <input
                        v-if="selectedAccountIdSet.has(acc.id)"
                        type="number"
                        min="0"
                        class="input ml-auto h-7 w-16 px-2 py-0 text-right text-sm"
                        :title="t('admin.routingStrategies.accountPriorityHint')"
                        :value="getAccountPriority(acc.id)"
                        @input="setAccountPriority(acc.id, ($event.target as HTMLInputElement).value)"
                      />
                      <span v-else class="text-xs text-gray-400 dark:text-dark-500">—</span>
                    </td>
                  </tr>
                  <tr v-if="filteredAccounts.length === 0">
                    <td colspan="7" class="px-4 py-8 text-center text-sm text-gray-400 dark:text-dark-400">
                      {{ t('empty.noData') }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2 border-t border-gray-200 bg-gray-50/70 px-3 py-2 text-xs text-gray-500 dark:border-dark-700 dark:bg-dark-800/60 dark:text-dark-400">
              <span>
                {{
                  t('admin.routingStrategies.showingAccountsCount', {
                    visible: filteredAccounts.length,
                    total: platformAccounts.length
                  })
                }}
              </span>
              <button
                v-if="hasActiveAccountFilters"
                type="button"
                data-testid="reset-account-filters"
                class="font-medium text-primary-600 hover:text-primary-700 dark:text-primary-400 dark:hover:text-primary-300"
                @click="resetAccountFilters"
              >
                {{ t('admin.routingStrategies.resetAccountFilters') }}
              </button>
            </div>
          </div>
        </div>

        <div class="flex items-center gap-2">
          <Toggle v-model="form.enabled" />
          <span class="text-sm text-gray-700 dark:text-gray-300">{{ t('admin.routingStrategies.enabled') }}</span>
        </div>
      </form>

      <template #footer>
        <div class="grid w-full grid-cols-2 gap-2 sm:flex sm:justify-end sm:gap-3">
          <button type="button" @click="closeEdit" class="btn btn-secondary w-full sm:w-auto">{{ t('common.cancel') }}</button>
          <button type="submit" form="routing-strategy-form" :disabled="saving" class="btn btn-primary w-full sm:w-auto">
            {{ saving ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </template>
    </BaseDialog>

    <!-- Tester Dialog -->
    <BaseDialog :show="showTester" :title="t('admin.routingStrategies.testerTitle')" @close="showTester = false">
      <form id="routing-tester-form" @submit.prevent="runTest" class="space-y-4">
        <div class="grid grid-cols-1 gap-4 md:grid-cols-2">
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.platform') }}</label>
            <Select v-model="testForm.platform" :options="platformOptions" />
          </div>
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.group') }}</label>
            <Select v-model="testForm.group_id" :options="testGroupOptions" />
          </div>
        </div>
        <div>
          <label class="input-label">{{ t('admin.routingStrategies.testModel') }}</label>
          <input v-model="testForm.model" type="text" class="input" placeholder="claude-opus-4-20250514" />
        </div>
        <div class="grid grid-cols-1 gap-4 md:grid-cols-2">
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.testClient') }}</label>
            <Select v-model="testForm.client" :options="clientOptions" />
          </div>
          <div>
            <label class="input-label">{{ t('admin.routingStrategies.testUserAgent') }}</label>
            <input v-model="testForm.user_agent" type="text" class="input" placeholder="claude-cli/2.1.0" />
          </div>
        </div>

        <div v-if="testResult" class="rounded-lg border border-gray-200 p-3 text-sm dark:border-dark-600">
          <p v-if="!testResult.matched" class="text-gray-500">{{ t('admin.routingStrategies.testNoMatch') }}</p>
          <template v-else>
            <p class="font-medium text-gray-900 dark:text-white">
              {{ t('admin.routingStrategies.testMatched', { name: testResult.strategy_name, id: testResult.strategy_id }) }}
            </p>
            <p class="mt-1 text-gray-600 dark:text-gray-300">
              {{ t('admin.routingStrategies.testResultAction') }}:
              {{ testResult.action === 'restrict' ? t('admin.routingStrategies.actionRestrict') : t('admin.routingStrategies.actionPrefer') }}
            </p>
            <p class="mt-1 text-gray-600 dark:text-gray-300">
              {{ t('admin.routingStrategies.testResultAccounts') }}: {{ accountsSummary(testResult.account_ids) }}
            </p>
          </template>
        </div>
      </form>

      <template #footer>
        <div class="grid w-full grid-cols-2 gap-2 sm:flex sm:justify-end sm:gap-3">
          <button type="button" @click="showTester = false" class="btn btn-secondary w-full sm:w-auto">{{ t('common.cancel') }}</button>
          <button type="submit" form="routing-tester-form" :disabled="testing" class="btn btn-primary w-full sm:w-auto">
            {{ t('admin.routingStrategies.runTest') }}
          </button>
        </div>
      </template>
    </BaseDialog>

    <!-- Delete Confirmation -->
    <ConfirmDialog
      :show="showDeleteDialog"
      :title="t('common.delete')"
      :message="deleteMessage"
      :confirm-text="t('common.delete')"
      :cancel-text="t('common.cancel')"
      danger
      @confirm="confirmDelete"
      @cancel="showDeleteDialog = false"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import type {
  Account,
  AdminGroup,
  RoutingStrategy,
  RoutingCondition,
  RoutingConditionType,
  SaveRoutingStrategyRequest,
  TestRoutingStrategyResult
} from '@/types'
import type { Column } from '@/components/common/types'

import DataTable from '@/components/common/DataTable.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Select from '@/components/common/Select.vue'
import MultiSelect from '@/components/common/MultiSelect.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import PlatformTypeBadge from '@/components/common/PlatformTypeBadge.vue'
import AccountStatusIndicator from '@/components/account/AccountStatusIndicator.vue'
import CapacityBadge from '@/components/account/CapacityBadge.vue'
import Toggle from '@/components/common/Toggle.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Icon from '@/components/icons/Icon.vue'
import { matchesAccountStatusFilter, type AccountStatusFilterValue } from '@/utils/accountStatusFilter'

const { t } = useI18n()
const appStore = useAppStore()

const strategies = ref<RoutingStrategy[]>([])
const loading = ref(false)
const groups = ref<AdminGroup[]>([])
const accounts = ref<Account[]>([])

const columns = computed<Column[]>(() => [
  { key: 'name', label: t('admin.routingStrategies.name') },
  { key: 'scope', label: t('admin.routingStrategies.platform') },
  { key: 'conditions', label: t('admin.routingStrategies.conditions') },
  { key: 'action', label: t('admin.routingStrategies.action') },
  { key: 'accounts', label: t('admin.routingStrategies.accounts') },
  { key: 'priority', label: t('admin.routingStrategies.priority') },
  { key: 'enabled', label: t('admin.routingStrategies.enabled') },
  { key: 'actions', label: t('common.actions') }
])

const platformOptions = computed(() => [
  { value: '', label: t('admin.routingStrategies.anyPlatform') },
  { value: 'anthropic', label: 'anthropic' },
  { value: 'openai', label: 'openai' },
  { value: 'gemini', label: 'gemini' },
  { value: 'antigravity', label: 'antigravity' }
])

// 分组多选可选项：按 form.platform 过滤（非空时取同 platform 或 composite），
// 规则参照 GroupSelector.vue:101。互斥的「全局」项由 MultiSelect 组件自己渲染，不放进 options。
const groupOptions = computed(() => {
  const list = form.platform
    ? groups.value.filter((g) => g.platform === form.platform || g.platform === 'composite')
    : groups.value
  return list.map((g) => ({ value: g.id, label: g.name }))
})

// dry-run 表单保持单选，需要「全局」项表示未分组请求，因此单独维护一份含 value: null 的选项。
const testGroupOptions = computed(() => [
  { value: null as number | null, label: t('admin.routingStrategies.globalScope') },
  ...groups.value.map((g) => ({ value: g.id, label: g.name }))
])

const actionOptions = computed(() => [
  { value: 'restrict', label: t('admin.routingStrategies.actionRestrict') },
  { value: 'prefer', label: t('admin.routingStrategies.actionPrefer') }
])

const matchModeOptions = computed(() => [
  { value: 'all', label: t('admin.routingStrategies.matchAll') },
  { value: 'any', label: t('admin.routingStrategies.matchAny') }
])

const conditionTypeOptions = computed(() => [
  { value: 'model', label: t('admin.routingStrategies.typeModel') },
  { value: 'client', label: t('admin.routingStrategies.typeClient') },
  { value: 'user_agent', label: t('admin.routingStrategies.typeUserAgent') }
])

const clientOptions = computed(() => [
  { value: 'claude_code', label: t('admin.routingStrategies.clientClaudeCode') },
  { value: 'codex', label: t('admin.routingStrategies.clientCodex') },
  { value: 'other', label: t('admin.routingStrategies.clientOther') },
  { value: 'any', label: t('admin.routingStrategies.clientAny') }
])

function opOptionsFor(type: RoutingConditionType) {
  if (type === 'user_agent') {
    return [
      { value: 'contains', label: t('admin.routingStrategies.opContains') },
      { value: 'regex', label: t('admin.routingStrategies.opRegex') }
    ]
  }
  // model
  return [
    { value: 'wildcard', label: t('admin.routingStrategies.opWildcard') },
    { value: 'exact', label: t('admin.routingStrategies.opExact') },
    { value: 'regex', label: t('admin.routingStrategies.opRegex') }
  ]
}

function conditionValuePlaceholder(type: RoutingConditionType) {
  if (type === 'model') return 'claude-opus-*'
  if (type === 'user_agent') return 'claude-cli'
  return ''
}

function resolveGroupName(groupId: number): string {
  const g = groups.value.find((x) => x.id === groupId)
  return g ? g.name : `#${groupId}`
}

// 完整分组清单：空 → 全局；否则名称拼接（查不到名字的显示 #id）。用作折叠文案的 title。
function groupsLabel(groupIds: number[]): string {
  if (!groupIds || groupIds.length === 0) return t('admin.routingStrategies.globalScope')
  return groupIds.map(resolveGroupName).join('、')
}

// 列表作用域列展示文案：超过两个分组时折叠成「ccmax、codex +2」，完整清单交给 title（见 groupsLabel）。
function groupsScopeText(groupIds: number[]): string {
  if (!groupIds || groupIds.length === 0) return t('admin.routingStrategies.globalScope')
  const names = groupIds.map(resolveGroupName)
  if (names.length <= 2) return names.join('、')
  const visible = names.slice(0, 2).join('、')
  return `${visible} ${t('admin.routingStrategies.groupsMore', { count: names.length - 2 })}`
}

function conditionsSummary(row: RoutingStrategy) {
  if (!row.conditions || row.conditions.length === 0) return t('admin.routingStrategies.noConditions')
  return row.conditions
    .map((c) => {
      if (c.type === 'client') return `client=${c.value}`
      return `${c.type}:${c.op || ''} ${c.value}`.trim()
    })
    .join(row.match_mode === 'any' ? ' | ' : ' & ')
}

function accountsSummary(ids: number[]) {
  if (!ids || ids.length === 0) return '-'
  const names = ids.map((id) => {
    const a = accounts.value.find((x) => x.id === id)
    return a ? a.name : `#${id}`
  })
  return names.join(', ')
}

// 读取某账号在策略内的优先级（默认 1）。account_priorities 与 account_ids 按下标对齐。
function getAccountPriority(id: number): number {
  const idx = form.account_ids.indexOf(id)
  if (idx === -1) return 1
  return form.account_priorities[idx] ?? 1
}

// 设置某账号的优先级（数值越小越优先；相同数值为同一优先级，再按负载 / LRU 选择）。
function setAccountPriority(id: number, value: string) {
  const idx = form.account_ids.indexOf(id)
  if (idx === -1) return
  let n = parseInt(value, 10)
  if (isNaN(n) || n < 0) n = 0
  form.account_priorities[idx] = n
}

const accountSearch = ref('')
const accountStatusFilter = ref<AccountStatusFilterValue>('')
const showSelectedAccountsOnly = ref(false)

const accountStatusOptions = computed(() => [
  { value: '', label: t('admin.accounts.allStatus') },
  { value: 'active', label: t('admin.accounts.status.active') },
  { value: 'inactive', label: t('admin.accounts.status.inactive') },
  { value: 'error', label: t('admin.accounts.status.error') },
  { value: 'rate_limited', label: t('admin.accounts.status.rateLimited') },
  { value: 'temp_unschedulable', label: t('admin.accounts.status.tempUnschedulable') },
  { value: 'unschedulable', label: t('admin.accounts.status.unschedulable') }
])

const selectedAccountIdSet = computed(() => new Set(form.account_ids))

const platformAccounts = computed(() => {
  if (!form.platform) return accounts.value
  return accounts.value.filter((a) => a.platform === form.platform)
})

const filteredAccounts = computed(() => {
  const q = accountSearch.value.trim().toLowerCase()
  const qNoHash = q.startsWith('#') ? q.slice(1) : q
  const nowMs = Date.now()
  return platformAccounts.value.filter((a) => {
    if (showSelectedAccountsOnly.value && !selectedAccountIdSet.value.has(a.id)) return false
    if (!matchesAccountStatusFilter(a, accountStatusFilter.value, nowMs)) return false
    if (q && !a.name.toLowerCase().includes(q) && !String(a.id).includes(qNoHash || q)) return false
    return true
  })
})

const hasActiveAccountFilters = computed(
  () => Boolean(accountSearch.value.trim() || accountStatusFilter.value || showSelectedAccountsOnly.value)
)

const allFilteredSelected = computed(
  () =>
    filteredAccounts.value.length > 0 &&
    filteredAccounts.value.every((a) => selectedAccountIdSet.value.has(a.id))
)

const someFilteredSelected = computed(
  () =>
    !allFilteredSelected.value &&
    filteredAccounts.value.some((a) => selectedAccountIdSet.value.has(a.id))
)

function resetAccountFilters() {
  accountSearch.value = ''
  accountStatusFilter.value = ''
  showSelectedAccountsOnly.value = false
}

function accountConcurrencyClass(acc: Account): string {
  const current = acc.current_concurrency || 0
  const max = acc.concurrency || 0
  if (max > 0 && current >= max) return 'bg-red-100 text-red-700 dark:bg-red-900/30 dark:text-red-400'
  if (current > 0) return 'bg-yellow-100 text-yellow-700 dark:bg-yellow-900/30 dark:text-yellow-400'
  return 'bg-gray-100 text-gray-600 dark:bg-gray-800 dark:text-gray-400'
}

async function loadStrategies() {
  try {
    loading.value = true
    strategies.value = await adminAPI.routingStrategies.list()
  } catch (error: any) {
    console.error('Error loading routing strategies:', error)
    appStore.showError(error.response?.data?.detail || t('admin.routingStrategies.loadFailed'))
  } finally {
    loading.value = false
  }
}

async function loadGroups() {
  try {
    groups.value = (await adminAPI.groups.getAll()) || []
  } catch (error) {
    console.error('Error loading groups:', error)
  }
}

async function loadAccounts() {
  try {
    const res = await adminAPI.accounts.list(1, 500)
    accounts.value = res.items || []
  } catch (error) {
    console.error('Error loading accounts:', error)
  }
}

// ===== Create/Edit =====
const showEditDialog = ref(false)
const saving = ref(false)
const editing = ref<RoutingStrategy | null>(null)
const isEditing = computed(() => !!editing.value)

const form = reactive<{
  name: string
  description: string
  enabled: boolean
  priority: number
  platform: string
  group_ids: number[]
  match_mode: 'all' | 'any'
  conditions: RoutingCondition[]
  action: 'restrict' | 'prefer'
  account_ids: number[]
  account_priorities: number[]
}>({
  name: '',
  description: '',
  enabled: true,
  priority: 100,
  platform: 'anthropic',
  group_ids: [],
  match_mode: 'all',
  conditions: [],
  action: 'restrict',
  account_ids: [],
  account_priorities: []
})

function resetForm() {
  form.name = ''
  form.description = ''
  form.enabled = true
  form.priority = 100
  form.platform = 'anthropic'
  form.group_ids = []
  form.match_mode = 'all'
  form.conditions = []
  form.action = 'restrict'
  form.account_ids = []
  form.account_priorities = []
  resetAccountFilters()
}

// 仅在「用户手动改 platform」时剔除分组，绝不用 watch(() => form.platform)：
// resetForm() / openEditDialog() 也会写 form.platform，watcher 会在程序化回填之后跑，
// 把刚填进去的 group_ids 一起剔掉；group_ids 变空 = 全局生效（restrict 会命中所有分组），是事故。
//
// 剔除范围也必须收窄：只丢掉「能在 groups 里查到、但在新 platform 下不可选」的分组。
// groups 里查不到的悬空 ID（分组被软删除、或分组列表加载失败导致 groups 为空）一律原样保留——
// 设计决策是「悬空 ID 不清理、悬空即自然失效」，静默清理会把策略升级成全局。
function onPlatformChange(value: string) {
  form.platform = value
  const allowed = new Set(groupOptions.value.map((o) => o.value))
  const known = new Set(groups.value.map((g) => g.id))
  form.group_ids = form.group_ids.filter((id) => !known.has(id) || allowed.has(id))
}

function openCreateDialog() {
  editing.value = null
  resetForm()
  showEditDialog.value = true
}

function openEditDialog(row: RoutingStrategy) {
  editing.value = row
  form.name = row.name
  form.description = row.description || ''
  form.enabled = row.enabled
  form.priority = row.priority
  form.platform = row.platform || ''
  form.group_ids = [...(row.group_ids || [])]
  form.match_mode = row.match_mode || 'all'
  form.conditions = (row.conditions || []).map((c) => ({ ...c }))
  form.action = row.action || 'restrict'
  form.account_ids = [...(row.account_ids || [])]
  // 与 account_ids 对齐补齐优先级（缺失默认 1）
  form.account_priorities = form.account_ids.map((_, i) => row.account_priorities?.[i] ?? 1)
  resetAccountFilters()
  showEditDialog.value = true
}

function closeEdit() {
  showEditDialog.value = false
  editing.value = null
}

function addCondition() {
  form.conditions.push({ type: 'model', op: 'wildcard', value: '' })
}

function removeCondition(idx: number) {
  form.conditions.splice(idx, 1)
}

function onConditionTypeChange(idx: number, type: string) {
  const c = form.conditions[idx]
  c.type = type as RoutingConditionType
  if (type === 'client') {
    c.op = ''
    c.value = 'claude_code'
  } else if (type === 'user_agent') {
    c.op = 'contains'
    c.value = ''
  } else {
    c.op = 'wildcard'
    c.value = ''
  }
}

function toggleAccount(id: number) {
  const i = form.account_ids.indexOf(id)
  if (i === -1) {
    form.account_ids.push(id)
    form.account_priorities.push(1) // 默认优先级 1
  } else {
    form.account_ids.splice(i, 1)
    form.account_priorities.splice(i, 1) // 保持与 account_ids 对齐
  }
}

function toggleAllFilteredAccounts() {
  if (filteredAccounts.value.length === 0) return
  const visibleIds = new Set(filteredAccounts.value.map((a) => a.id))
  if (allFilteredSelected.value) {
    const nextIds: number[] = []
    const nextPriorities: number[] = []
    form.account_ids.forEach((id, idx) => {
      if (!visibleIds.has(id)) {
        nextIds.push(id)
        nextPriorities.push(form.account_priorities[idx] ?? 1)
      }
    })
    form.account_ids = nextIds
    form.account_priorities = nextPriorities
  } else {
    for (const acc of filteredAccounts.value) {
      if (!selectedAccountIdSet.value.has(acc.id)) {
        form.account_ids.push(acc.id)
        form.account_priorities.push(1)
      }
    }
  }
}

function buildPayload(): SaveRoutingStrategyRequest {
  return {
    name: form.name.trim(),
    description: form.description.trim(),
    enabled: form.enabled,
    priority: form.priority,
    platform: form.platform,
    group_ids: form.group_ids,
    match_mode: form.match_mode,
    conditions: form.conditions.map((c) => ({
      type: c.type,
      op: c.type === 'client' ? '' : c.op,
      value: c.value.trim()
    })),
    action: form.action,
    account_ids: form.account_ids,
    account_priorities: form.account_priorities
  }
}

async function handleSave() {
  if (!form.name.trim()) {
    appStore.showError(t('admin.routingStrategies.nameRequired'))
    return
  }
  if (form.account_ids.length === 0) {
    appStore.showError(t('admin.routingStrategies.accountsRequired'))
    return
  }
  for (const c of form.conditions) {
    if (c.type !== 'client' && !c.value.trim()) {
      appStore.showError(t('admin.routingStrategies.valueRequired'))
      return
    }
  }

  saving.value = true
  try {
    const payload = buildPayload()
    if (editing.value) {
      await adminAPI.routingStrategies.update(editing.value.id, payload)
      appStore.showSuccess(t('admin.routingStrategies.updated'))
    } else {
      await adminAPI.routingStrategies.create(payload)
      appStore.showSuccess(t('admin.routingStrategies.created'))
    }
    showEditDialog.value = false
    editing.value = null
    await loadStrategies()
  } catch (error: any) {
    console.error('Failed to save routing strategy:', error)
    appStore.showError(error.response?.data?.detail || t('admin.routingStrategies.saveFailed'))
  } finally {
    saving.value = false
  }
}

// ===== Delete =====
const showDeleteDialog = ref(false)
const deleting = ref<RoutingStrategy | null>(null)
const deleteMessage = computed(() =>
  deleting.value ? t('admin.routingStrategies.deleteConfirm', { name: deleting.value.name }) : ''
)

function handleDelete(row: RoutingStrategy) {
  deleting.value = row
  showDeleteDialog.value = true
}

async function confirmDelete() {
  if (!deleting.value) return
  try {
    await adminAPI.routingStrategies.delete(deleting.value.id)
    appStore.showSuccess(t('admin.routingStrategies.deleted'))
    showDeleteDialog.value = false
    deleting.value = null
    await loadStrategies()
  } catch (error: any) {
    console.error('Failed to delete routing strategy:', error)
    appStore.showError(error.response?.data?.detail || t('admin.routingStrategies.saveFailed'))
  }
}

// ===== Tester =====
const showTester = ref(false)
const testing = ref(false)
const testResult = ref<TestRoutingStrategyResult | null>(null)
const testForm = reactive<{
  platform: string
  group_id: number | null
  model: string
  client: string
  user_agent: string
}>({
  platform: 'anthropic',
  group_id: null,
  model: '',
  client: 'claude_code',
  user_agent: ''
})

function openTester() {
  testResult.value = null
  showTester.value = true
}

async function runTest() {
  testing.value = true
  try {
    testResult.value = await adminAPI.routingStrategies.test({
      platform: testForm.platform,
      group_id: testForm.group_id,
      model: testForm.model.trim(),
      client: testForm.client,
      user_agent: testForm.user_agent.trim()
    })
  } catch (error: any) {
    console.error('Failed to test routing strategy:', error)
    appStore.showError(error.response?.data?.detail || t('admin.routingStrategies.loadFailed'))
  } finally {
    testing.value = false
  }
}

onMounted(async () => {
  await Promise.all([loadGroups(), loadAccounts()])
  await loadStrategies()
})
</script>
