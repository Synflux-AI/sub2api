<template>
  <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-600">
    <div class="flex items-start justify-between gap-3">
      <div class="min-w-0">
        <label class="input-label mb-0">
          {{ t("admin.groups.modelRateRules.title") }}
        </label>
        <p class="input-hint mb-0">
          {{ t("admin.groups.modelRateRules.hint") }}
        </p>
      </div>
      <button
        type="button"
        class="inline-flex min-h-9 shrink-0 items-center gap-1 rounded-lg px-2.5 text-sm font-medium text-primary-600 transition-colors hover:bg-primary-50 hover:text-primary-700 focus:outline-none focus:ring-2 focus:ring-primary-500/30 dark:text-primary-400 dark:hover:bg-primary-900/20 dark:hover:text-primary-300"
        data-testid="add-model-rate-rule"
        @click="addRule"
      >
        <Icon name="plus" size="sm" />
        {{ t("admin.groups.modelRateRules.addRule") }}
      </button>
    </div>

    <div v-if="modelValue.length > 0" class="mt-3 space-y-2.5">
      <div
        v-for="(rule, index) in modelValue"
        :key="rule.id"
        class="space-y-2 rounded-lg border border-gray-200 bg-gray-50/40 p-3 dark:border-dark-600 dark:bg-dark-800/40"
        :data-testid="`model-rate-rule-row-${index}`"
      >
        <div
          class="grid grid-cols-1 items-start gap-2.5 sm:grid-cols-[minmax(0,1fr)_auto_6.5rem_2.25rem]"
        >
          <div>
            <label :for="`${idPrefix}-${rule.id}-models`" class="input-label">
              {{ t("admin.groups.modelRateRules.modelsLabel") }}
            </label>
            <input
              :id="`${idPrefix}-${rule.id}-models`"
              :value="rule.modelsInput"
              type="text"
              autocomplete="off"
              class="input"
              :class="{
                'border-red-500 focus:border-red-500 focus:ring-red-500/30 dark:border-red-500':
                  showValidation && !!rowErrors(rule.id).models,
              }"
              :placeholder="t('admin.groups.modelRateRules.modelsPlaceholder')"
              :aria-label="t('admin.groups.modelRateRules.modelsLabel')"
              :data-testid="`model-rate-rule-models-${index}`"
              @input="onModelsInput(rule.id, $event)"
            />
            <p
              v-if="showValidation && rowErrors(rule.id).models"
              class="mt-1 text-xs text-red-600 dark:text-red-400"
              role="alert"
            >
              {{ t(`admin.groups.modelRateRules.errors.${rowErrors(rule.id).models}`) }}
            </p>
          </div>

          <div>
            <span class="input-label">
              {{ t("admin.groups.modelRateRules.modeLabel") }}
            </span>
            <div
              class="inline-flex h-10 w-full rounded-lg border border-gray-200 bg-white p-0.5 sm:w-auto dark:border-dark-600 dark:bg-dark-900"
              role="group"
              :aria-label="t('admin.groups.modelRateRules.modeLabel')"
            >
              <button
                type="button"
                class="flex-1 rounded-md px-2.5 text-xs font-medium transition-colors sm:flex-initial"
                :class="
                  rule.mode === 'fixed'
                    ? 'bg-primary-600 text-white shadow-sm'
                    : 'text-gray-600 hover:text-gray-900 dark:text-gray-300 dark:hover:text-white'
                "
                :aria-pressed="rule.mode === 'fixed'"
                :data-testid="`model-rate-rule-mode-fixed-${index}`"
                @click="updateRule(rule.id, { mode: 'fixed' })"
              >
                {{ t("admin.groups.modelRateRules.modeFixed") }}
              </button>
              <button
                type="button"
                class="flex-1 rounded-md px-2.5 text-xs font-medium transition-colors sm:flex-initial"
                :class="
                  rule.mode === 'scale'
                    ? 'bg-primary-600 text-white shadow-sm'
                    : 'text-gray-600 hover:text-gray-900 dark:text-gray-300 dark:hover:text-white'
                "
                :aria-pressed="rule.mode === 'scale'"
                :data-testid="`model-rate-rule-mode-scale-${index}`"
                @click="updateRule(rule.id, { mode: 'scale' })"
              >
                {{ t("admin.groups.modelRateRules.modeScale") }}
              </button>
            </div>
          </div>

          <div>
            <label :for="`${idPrefix}-${rule.id}-multiplier`" class="input-label">
              {{
                rule.mode === "scale"
                  ? t("admin.groups.modelRateRules.factorLabel")
                  : t("admin.groups.modelRateRules.multiplierLabel")
              }}
            </label>
            <input
              :id="`${idPrefix}-${rule.id}-multiplier`"
              :value="rule.multiplier ?? ''"
              type="number"
              min="0"
              step="0.01"
              class="input"
              :class="{
                'border-red-500 focus:border-red-500 focus:ring-red-500/30 dark:border-red-500':
                  showValidation && !!rowErrors(rule.id).multiplier,
              }"
              :aria-label="
                rule.mode === 'scale'
                  ? t('admin.groups.modelRateRules.factorLabel')
                  : t('admin.groups.modelRateRules.multiplierLabel')
              "
              :data-testid="`model-rate-rule-multiplier-${index}`"
              @input="onMultiplierInput(rule.id, $event)"
            />
            <p
              v-if="showValidation && rowErrors(rule.id).multiplier"
              class="mt-1 text-xs text-red-600 dark:text-red-400"
              role="alert"
            >
              {{ t(`admin.groups.modelRateRules.errors.${rowErrors(rule.id).multiplier}`) }}
            </p>
          </div>

          <div class="flex justify-end sm:pt-6">
            <button
              type="button"
              class="flex h-10 w-9 items-center justify-center rounded-lg text-gray-400 transition-colors hover:bg-red-50 hover:text-red-500 focus:outline-none focus:ring-2 focus:ring-red-500/30 dark:hover:bg-red-900/20 dark:hover:text-red-400"
              :title="t('admin.groups.modelRateRules.removeRule')"
              :aria-label="t('admin.groups.modelRateRules.removeRule')"
              :data-testid="`remove-model-rate-rule-${index}`"
              @click="removeRule(rule.id)"
            >
              <Icon name="trash" size="sm" />
            </button>
          </div>
        </div>

        <p
          v-if="previewText(rule)"
          class="text-xs text-gray-500 dark:text-gray-400"
          :data-testid="`model-rate-rule-preview-${index}`"
        >
          {{ previewText(rule) }}
        </p>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import { useI18n } from "vue-i18n";
import Icon from "@/components/icons/Icon.vue";
import {
  computeScaleEffectiveMultiplier,
  createEmptyModelRateRuleDraft,
  formatRateMultiplierNumber,
  parseModelRateRuleMultiplier,
  validateModelRateRuleDrafts,
  type ModelRateRuleDraft,
  type ModelRateRuleRowError,
} from "@/views/admin/groupsModelRateRules";

const props = defineProps<{
  modelValue: ModelRateRuleDraft[];
  groupRateMultiplier: number | string | null;
  idPrefix: string;
}>();

const emit = defineEmits<{
  "update:modelValue": [value: ModelRateRuleDraft[]];
}>();

const { t } = useI18n();
const showValidation = ref(false);

const errorsById = computed(() => validateModelRateRuleDrafts(props.modelValue));

const rowErrors = (id: string): ModelRateRuleRowError =>
  errorsById.value[id] ?? {};

const addRule = () => {
  emit("update:modelValue", [
    ...props.modelValue,
    createEmptyModelRateRuleDraft(),
  ]);
};

const removeRule = (id: string) => {
  emit(
    "update:modelValue",
    props.modelValue.filter((item) => item.id !== id),
  );
};

const updateRule = (id: string, patch: Partial<ModelRateRuleDraft>) => {
  emit(
    "update:modelValue",
    props.modelValue.map((item) =>
      item.id === id ? { ...item, ...patch } : item,
    ),
  );
};

const onModelsInput = (id: string, event: Event) => {
  const target = event.target as HTMLInputElement;
  updateRule(id, { modelsInput: target.value });
};

const onMultiplierInput = (id: string, event: Event) => {
  const target = event.target as HTMLInputElement;
  const raw = target.value;
  if (raw === "") {
    updateRule(id, { multiplier: "" });
    return;
  }
  const num = Number(raw);
  updateRule(id, { multiplier: Number.isFinite(num) ? num : raw });
};

const previewText = (rule: ModelRateRuleDraft): string => {
  if (rule.mode === "scale") {
    const preview = computeScaleEffectiveMultiplier(
      props.groupRateMultiplier,
      rule.multiplier,
    );
    if (!preview) return "";
    return t("admin.groups.modelRateRules.scalePreview", { ...preview });
  }
  const parsed = parseModelRateRuleMultiplier(rule.multiplier);
  if (parsed === null) return "";
  return t("admin.groups.modelRateRules.fixedPreview", {
    multiplier: formatRateMultiplierNumber(parsed),
  });
};

const validate = (): boolean => {
  showValidation.value = true;
  return Object.keys(errorsById.value).length === 0;
};

const resetValidation = () => {
  showValidation.value = false;
};

defineExpose({
  validate,
  resetValidation,
});
</script>
