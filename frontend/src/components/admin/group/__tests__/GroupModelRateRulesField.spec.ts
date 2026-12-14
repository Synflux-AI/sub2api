import { defineComponent, h, ref } from "vue";
import { mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";
import GroupModelRateRulesField from "../GroupModelRateRulesField.vue";
import type { ModelRateRuleDraft } from "@/views/admin/groupsModelRateRules";

vi.mock("vue-i18n", () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) => {
      if (key === "admin.groups.modelRateRules.fixedPreview") {
        return `fixed: ×${params?.multiplier}`;
      }
      if (key === "admin.groups.modelRateRules.scalePreview") {
        return `scale: ×${params?.base} → ×${params?.effective}`;
      }
      return key;
    },
  }),
}));

const IconStub = defineComponent({
  name: "Icon",
  render: () => h("span"),
});

describe("GroupModelRateRulesField", () => {
  const mountHost = (initial: ModelRateRuleDraft[], groupRate = 0.8) => {
    const fieldRef = ref<InstanceType<typeof GroupModelRateRulesField> | null>(
      null,
    );
    const rules = ref<ModelRateRuleDraft[]>(initial);
    const Host = defineComponent({
      setup() {
        return () =>
          h(GroupModelRateRulesField, {
            ref: fieldRef,
            modelValue: rules.value,
            groupRateMultiplier: groupRate,
            idPrefix: "test-mrr",
            "onUpdate:modelValue": (val: ModelRateRuleDraft[]) => {
              rules.value = val;
            },
          });
      },
    });
    const wrapper = mount(Host, {
      global: { stubs: { Icon: IconStub } },
    });
    return { wrapper, rules, fieldRef };
  };

  it("adds, edits, switches fixed/scale preview, and removes rules", async () => {
    const { wrapper, rules } = mountHost([], 0.8);

    await wrapper.get('[data-testid="add-model-rate-rule"]').trigger("click");
    expect(rules.value).toHaveLength(1);
    expect(
      wrapper.get('[data-testid="model-rate-rule-preview-0"]').text(),
    ).toBe("fixed: ×1");

    await wrapper
      .get('[data-testid="model-rate-rule-mode-scale-0"]')
      .trigger("click");
    await wrapper
      .get('[data-testid="model-rate-rule-multiplier-0"]')
      .setValue("1.5");
    expect(
      wrapper.get('[data-testid="model-rate-rule-preview-0"]').text(),
    ).toBe("scale: ×0.8 → ×1.2");

    await wrapper
      .get('[data-testid="remove-model-rate-rule-0"]')
      .trigger("click");
    expect(rules.value).toHaveLength(0);
  });

  it("shows validation errors for pure wildcard and negative multiplier", async () => {
    const { wrapper, fieldRef } = mountHost([
      { id: "r1", modelsInput: "*", mode: "fixed", multiplier: -0.5 },
    ]);

    expect(fieldRef.value?.validate()).toBe(false);
    await wrapper.vm.$nextTick();

    const alerts = wrapper.findAll('[role="alert"]').map((el) => el.text());
    expect(alerts).toContain("admin.groups.modelRateRules.errors.pureWildcard");
    expect(alerts).toContain(
      "admin.groups.modelRateRules.errors.multiplierInvalid",
    );
  });
});
