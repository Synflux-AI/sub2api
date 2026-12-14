import { defineComponent, h } from "vue";
import { flushPromises, mount } from "@vue/test-utils";
import { createPinia } from "pinia";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminGroup } from "@/types";
import GroupsView from "@/views/admin/GroupsView.vue";

const {
  listGroups,
  getModelAllowlistCandidates,
  getUsageSummary,
  getCapacitySummary,
  getLiveCapability,
  createGroup,
  updateGroup,
  getImageCapabilities,
  showError,
} = vi.hoisted(() => ({
  listGroups: vi.fn(),
  getModelAllowlistCandidates: vi.fn(),
  getUsageSummary: vi.fn(),
  getCapacitySummary: vi.fn(),
  getLiveCapability: vi.fn(),
  createGroup: vi.fn(),
  updateGroup: vi.fn(),
  getImageCapabilities: vi.fn(),
  showError: vi.fn(),
}));

vi.mock("@/api/admin", () => ({
  adminAPI: {
    groups: {
      list: listGroups,
      getAll: vi.fn(),
      getModelAllowlistCandidates,
      getUsageSummary,
      getCapacitySummary,
      getLiveCapability,
      create: createGroup,
      update: updateGroup,
      getImageCapabilities,
      delete: vi.fn(),
      duplicate: vi.fn(),
      updateSortOrder: vi.fn(),
    },
    accounts: {
      list: vi.fn(),
      getById: vi.fn(),
    },
  },
}));

vi.mock("@/stores/app", () => ({
  useAppStore: () => ({
    showError,
    showSuccess: vi.fn(),
  }),
}));

vi.mock("@/stores/onboarding", () => ({
  useOnboardingStore: () => ({
    isCurrentStep: vi.fn(() => false),
    nextStep: vi.fn(),
  }),
}));

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
    }),
  };
});

const groupWithRules = {
  id: 7,
  name: "Claude Main",
  description: null,
  platform: "anthropic",
  rate_multiplier: 0.8,
  model_rate_rules: [
    { models: ["*luna*", "claude-fable-*"], mode: "fixed", multiplier: 0.5 },
    { models: ["claude-opus-*"], mode: "scale", multiplier: 1.5 },
  ],
  rpm_limit: 0,
  is_exclusive: false,
  status: "active",
  subscription_type: "standard",
  daily_limit_usd: null,
  weekly_limit_usd: null,
  monthly_limit_usd: null,
  long_context_pricing_enabled: true,
  force_openai_fast: false,
  force_openai_ultrafast: false,
  free_openai_fast: false,
  model_pricing: [],
  profit_control_enabled: false,
  profit_min_margin: 0,
  profit_safety_buffer: 0,
  allow_image_generation: false,
  allow_batch_image_generation: false,
  image_count_billing: false,
  image_rate_independent: false,
  image_rate_multiplier: 1,
  batch_image_discount_multiplier: 0.5,
  batch_image_hold_multiplier: 0.6,
  image_quality_prices: null,
  allow_video_generation: false,
  video_rate_independent: false,
  video_rate_multiplier: 1,
  video_price_480p: null,
  video_price_720p: null,
  video_price_1080p: null,
  web_search_price_per_call: null,
  search_price_per_1k: null,
  audio_realtime_price_per_min: null,
  audio_tts_price_per_million_chars: null,
  audio_stt_price_per_hour: null,
  peak_rate_enabled: false,
  peak_start: "",
  peak_end: "",
  peak_rate_multiplier: 1,
  claude_code_only: false,
  fallback_group_id: null,
  fallback_group_id_on_invalid_request: null,
  codex_cli_only: false,
  allow_live: false,
  require_oauth_only: false,
  require_privacy_set: false,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
} as unknown as AdminGroup;

const DataTableStub = defineComponent({
  name: "DataTable",
  props: {
    data: { type: Array, default: () => [] },
  },
  setup(props, { slots }) {
    return () =>
      h(
        "div",
        (props.data as AdminGroup[]).map((row) =>
          h("div", { key: row.id, "data-group-id": row.id }, [
            slots["cell-rate_multiplier"]?.({
              row,
              value: row.rate_multiplier,
            }),
            slots["cell-actions"]?.({ row }),
          ]),
        ),
      );
  },
});

const BaseDialogStub = defineComponent({
  name: "BaseDialog",
  props: {
    show: { type: Boolean, default: false },
    title: { type: String, default: "" },
  },
  setup(props, { slots }) {
    return () =>
      props.show
        ? h("div", { "data-dialog-title": props.title }, [
            slots.default?.(),
            slots.footer?.(),
          ])
        : null;
  },
});

const ValidatingFieldStub = defineComponent({
  name: "ValidatingFieldStub",
  setup(_, { expose }) {
    expose({
      validate: () => true,
      resetValidation: () => {},
    });
    return () => h("div");
  },
});

const mountView = async () => {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia()],
      stubs: {
        AppLayout: { template: "<div><slot /></div>" },
        TablePageLayout: {
          template:
            '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>',
        },
        DataTable: DataTableStub,
        BaseDialog: BaseDialogStub,
        Pagination: true,
        Toggle: true,
        HelpTooltip: true,
        ConfirmDialog: true,
        EmptyState: true,
        Select: true,
        PlatformIcon: true,
        Icon: true,
        GroupI18nField: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        GroupImageQualityPriceMatrix: true,
        GroupCapacityBadge: true,
        ReasoningEffortPolicyFields: ValidatingFieldStub,
        CodexManifestAccountsField: ValidatingFieldStub,
        PricingEntryCard: true,
        VueDraggable: true,
      },
    },
  });
  await flushPromises();
  return wrapper;
};

const clickEditButton = async (
  wrapper: Awaited<ReturnType<typeof mountView>>,
) => {
  const editBtn = wrapper
    .findAll("button")
    .find((btn) => btn.text().includes("common.edit"));
  expect(editBtn).toBeTruthy();
  await editBtn!.trigger("click");
  await flushPromises();
};

describe("GroupsView model_rate_rules", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listGroups.mockResolvedValue({
      items: [groupWithRules],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    });
    getModelAllowlistCandidates.mockResolvedValue([]);
    getUsageSummary.mockResolvedValue([]);
    getCapacitySummary.mockResolvedValue([]);
    getLiveCapability.mockResolvedValue({ supported: false });
    getImageCapabilities.mockResolvedValue({ unlimited: true, capabilities: {} });
    updateGroup.mockResolvedValue(groupWithRules);
  });

  it("renders rule count badge and tooltip in rate_multiplier cell", async () => {
    const wrapper = await mountView();
    const badge = wrapper.get('[data-testid="group-model-rate-rules-badge"]');
    expect(badge.text()).toContain('"count":2');
    expect(badge.attributes("title")).toContain("*luna*, claude-fable-*");
    expect(badge.attributes("title")).toContain("claude-opus-*");
  });

  it("hydrates existing rules on edit and submits explicit [] when all rules are deleted", async () => {
    const wrapper = await mountView();

    await clickEditButton(wrapper);

    expect(
      (
        wrapper.get('[data-testid="model-rate-rule-models-0"]')
          .element as HTMLInputElement
      ).value,
    ).toBe("*luna*, claude-fable-*");
    expect(
      (
        wrapper.get('[data-testid="model-rate-rule-models-1"]')
          .element as HTMLInputElement
      ).value,
    ).toBe("claude-opus-*");

    await wrapper
      .get('[data-testid="remove-model-rate-rule-0"]')
      .trigger("click");
    await wrapper
      .get('[data-testid="remove-model-rate-rule-0"]')
      .trigger("click");

    const editForm = wrapper.get("#edit-group-form");
    await editForm.trigger("submit");
    await flushPromises();

    expect(updateGroup).toHaveBeenCalledTimes(1);
    expect(updateGroup.mock.calls[0][0]).toBe(7);
    expect(updateGroup.mock.calls[0][1].model_rate_rules).toEqual([]);
  });

  it("blocks update submission when a rule contains pure wildcard *", async () => {
    const wrapper = await mountView();

    await clickEditButton(wrapper);

    await wrapper
      .get('[data-testid="model-rate-rule-models-0"]')
      .setValue("*");

    await wrapper.get("#edit-group-form").trigger("submit");
    await flushPromises();

    expect(updateGroup).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith(
      "admin.groups.modelRateRules.errors.invalidRules",
    );
  });
});
