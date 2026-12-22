import { describe, expect, it } from "vitest";

import {
  createImageQualityPriceForm,
  imagePriceQualitiesForPlatform,
  imagePriceTiersForPlatform,
  defaultAllowImageGenerationForPlatform,
  isImagePriceCellEditable,
  serializeImageQualityPriceForm,
  getDefaultVideoPreviewPrice,
  getVideoPricePlaceholder,
  imagePricingPlatforms,
  imagePricingI18nKey,
  supportsImageGenerationTogglePlatform,
  supportsImagePricingPlatform,
  supportsVideoModelOverridesPlatform,
  supportsVideoPricingPlatform,
  videoPricingI18nKey,
} from "../groupsImagePricing";

describe("groups image pricing platform support", () => {
  it("includes Grok image groups", () => {
    expect(supportsImagePricingPlatform("grok")).toBe(true);
    expect(imagePricingPlatforms.has("grok")).toBe(true);
  });

  it("enables video pricing controls for Grok and OpenAI", () => {
    expect(supportsVideoPricingPlatform("grok")).toBe(true);
    expect(supportsVideoPricingPlatform("openai")).toBe(true);
    expect(supportsVideoPricingPlatform("anthropic")).toBe(false);
  });

  it("enables video controls for Volcengine and Composite Seedance groups", () => {
    expect(supportsVideoPricingPlatform("volcengine")).toBe(true);
    expect(supportsVideoPricingPlatform("composite")).toBe(true);
    expect(supportsVideoModelOverridesPlatform("volcengine")).toBe(false);
    expect(supportsVideoModelOverridesPlatform("composite")).toBe(false);
  });

  it("shows only the image toggle for Volcengine groups, without the price matrix", () => {
    expect(supportsImageGenerationTogglePlatform("volcengine")).toBe(true);
    expect(supportsImagePricingPlatform("volcengine")).toBe(false);
    for (const platform of imagePricingPlatforms) {
      expect(supportsImageGenerationTogglePlatform(platform)).toBe(true);
    }
    expect(supportsImageGenerationTogglePlatform("anthropic")).toBe(false);
  });

  it("keeps per-model video overrides for Grok only", () => {
    expect(supportsVideoModelOverridesPlatform("grok")).toBe(true);
    expect(supportsVideoModelOverridesPlatform("openai")).toBe(false);
  });

  it("keeps non-media group platforms out of the image pricing controls", () => {
    expect(supportsImagePricingPlatform("anthropic")).toBe(false);
  });

  it("defaults image generation on for Grok and Gemini-family groups only", () => {
    expect(defaultAllowImageGenerationForPlatform("grok")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("gemini")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("antigravity")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("volcengine")).toBe(true);
    expect(defaultAllowImageGenerationForPlatform("composite")).toBe(false);
    expect(defaultAllowImageGenerationForPlatform("openai")).toBe(false);
  });

  it("includes Composite groups in image pricing controls", () => {
    expect(supportsImagePricingPlatform("composite")).toBe(true);
    expect(imagePricingPlatforms.has("composite")).toBe(true);
  });

  it("keeps image and video pricing copy separate", () => {
    expect(imagePricingI18nKey("grok", "title")).toBe(
      "admin.groups.imagePricing.title",
    );
    expect(videoPricingI18nKey("title")).toBe("admin.groups.videoPricing.title");
    expect(videoPricingI18nKey("description", "grok")).toBe("admin.groups.videoPricing.description");
    expect(videoPricingI18nKey("description", "openai")).toBe("admin.groups.videoPricing.openai.description");
    expect(videoPricingI18nKey("modeHint", "openai")).toBe("admin.groups.videoPricing.openai.modeHint");
    expect(videoPricingI18nKey("title", "openai")).toBe("admin.groups.videoPricing.title");
    expect(videoPricingI18nKey("description", "volcengine")).toBe("admin.groups.videoPricing.volcengine.description");
    expect(videoPricingI18nKey("modeHint", "composite")).toBe("admin.groups.videoPricing.composite.modeHint");
    expect(videoPricingI18nKey("allowVideoGeneration", "volcengine")).toBe("admin.groups.videoPricing.allowVideoGeneration");
    expect(imagePricingI18nKey("volcengine", "description")).toBe("admin.groups.imagePricing.volcengine.description");
    expect(imagePricingI18nKey("volcengine", "modeHint")).toBe("admin.groups.imagePricing.volcengine.modeHint");
    expect(imagePricingI18nKey("volcengine", "allowImageGeneration")).toBe("admin.groups.imagePricing.allowImageGeneration");
    expect(imagePricingI18nKey("openai", "description")).toBe("admin.groups.imagePricing.description");
  });

  it("uses Grok video per-second defaults as placeholders", () => {
    // 视频 placeholder 为每秒单价：480p/720p 取 grok-imagine-video 官方每秒价，
    // 1080p 仅 video-1.5 支持、取 1.5 每秒价。
    expect(getVideoPricePlaceholder("grok", "video_price_480p")).toBe("0.05");
    expect(getVideoPricePlaceholder("grok", "video_price_720p")).toBe("0.07");
    expect(getVideoPricePlaceholder("grok", "video_price_1080p")).toBe("0.25");
  });

  it("has no video default preview price for non-Grok groups", () => {
    expect(getDefaultVideoPreviewPrice("openai", "video_price_480p")).toBeNull();
  });
});

describe("group image size × quality price matrix helpers", () => {
  it("builds an 18-cell form with null for missing cells", () => {
    const form = createImageQualityPriceForm({ "1K": { auto: 0.04 }, "4K": { max: 0.3 } });
    expect(form["1K"].auto).toBe(0.04);
    expect(form["1K"].low).toBeNull();
    expect(form["2K"]).toEqual({ auto: null, low: null, medium: null, high: null, xhigh: null, max: null });
    expect(form["4K"].max).toBe(0.3);
  });

  it("serializes only filled cells and reports invalid ones", () => {
    const form = createImageQualityPriceForm();
    form["1K"].auto = "0.04";
    form["2K"].low = 0;
    form["2K"].high = "";
    form["4K"].max = "-1";
    expect(serializeImageQualityPriceForm(form)).toEqual({
      prices: { "1K": { auto: 0.04 }, "2K": { low: 0 } },
      invalidCells: ["4K/max"],
    });
    expect(serializeImageQualityPriceForm(createImageQualityPriceForm()).prices).toEqual({});
  });

  it("treats missing or unlimited capabilities as fully editable", () => {
    expect(isImagePriceCellEditable(null, "4K", "max")).toBe(true);
    expect(isImagePriceCellEditable({ unlimited: true, capabilities: {} }, "4K", "max")).toBe(true);
    const restricted = { unlimited: false, capabilities: { "1K": ["auto" as const] } };
    expect(isImagePriceCellEditable(restricted, "1K", "auto")).toBe(true);
    expect(isImagePriceCellEditable(restricted, "1K", "low")).toBe(false);
    expect(isImagePriceCellEditable(restricted, "2K", "auto")).toBe(false);
  });
});

describe('imagePriceQualitiesForPlatform', () => {
  it('uses the full quality matrix only for OpenAI and composite groups', () => {
    expect(imagePriceQualitiesForPlatform('openai')).toEqual(['auto', 'low', 'medium', 'high', 'xhigh', 'max'])
    expect(imagePriceQualitiesForPlatform('composite')).toHaveLength(6)
    for (const platform of ['gemini', 'antigravity', 'grok']) {
      expect(imagePriceQualitiesForPlatform(platform)).toEqual(['auto'])
    }
  })
})

describe('imagePriceTiersForPlatform', () => {
  it('adds 8K only for gemini groups and round-trips 8K prices', () => {
    expect(imagePriceTiersForPlatform('gemini')).toEqual(['1K', '2K', '4K', '8K'])
    for (const platform of ['openai', 'composite', 'antigravity', 'grok']) {
      expect(imagePriceTiersForPlatform(platform)).toEqual(['1K', '2K', '4K'])
    }
    const form = createImageQualityPriceForm({ '8K': { auto: 0.5 } })
    expect(serializeImageQualityPriceForm(form).prices).toEqual({ '8K': { auto: 0.5 } })
  })
})
