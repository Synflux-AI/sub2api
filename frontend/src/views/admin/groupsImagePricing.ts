export const imagePricingPlatforms = new Set([
  "antigravity",
  "composite",
  "gemini",
  "grok",
  "openai",
]);

export const supportsImagePricingPlatform = (platform: string): boolean =>
  imagePricingPlatforms.has(platform);

// 与后端 DefaultAllowImageGenerationForPlatform 一致：这些平台新建分组默认允许生图。
const imageGenerationDefaultPlatforms = new Set(["antigravity", "gemini", "grok"]);

export const defaultAllowImageGenerationForPlatform = (platform: string): boolean =>
  imageGenerationDefaultPlatforms.has(platform);

// OpenAI 分组的 /v1/videos 同样按分组每秒价计费（calculateOpenAIVideoCost），与 Grok 共用这一块。
export const supportsVideoPricingPlatform = (platform: string): boolean =>
  platform === "grok" || platform === "openai";

// 「按模型覆盖视频价格」只列 Grok 视频模型族；OpenAI 分组按模型定价用分组逐模型定价的「视频（按秒）」。
export const supportsVideoModelOverridesPlatform = (platform: string): boolean =>
  platform === "grok";

export const imagePricingI18nKey = (_platform: string, key: string): string =>
  `admin.groups.imagePricing.${key}`;

// 说明与计费提示里的默认价、1-15 秒时长只对 Grok 成立，OpenAI 分组用自己的文案。
const openAIVideoPricingKeys = new Set(["description", "modeHint"]);

export const videoPricingI18nKey = (key: string, platform = "grok"): string =>
  platform === "openai" && openAIVideoPricingKeys.has(key)
    ? `admin.groups.videoPricing.openai.${key}`
    : `admin.groups.videoPricing.${key}`;

type ImagePricingTierKey = "image_price_1k" | "image_price_2k" | "image_price_4k";
type VideoPricingTierKey =
  | "video_price_480p"
  | "video_price_720p"
  | "video_price_1080p";

const defaultImagePricePlaceholders: Record<
  string,
  Record<ImagePricingTierKey, string>
> = {
  default: {
    image_price_1k: "0.134",
    image_price_2k: "0.201",
    image_price_4k: "0.268",
  },
  grok: {
    image_price_1k: "0.02",
    image_price_2k: "0.02",
    image_price_4k: "0.02",
  },
};

// 视频价为每秒单价（USD/s）。480p/720p 取 grok-imagine-video（文生视频实际走该模型）的
// 官方每秒价；1080p 仅 grok-imagine-video-1.5 图生视频支持，取 1.5 的每秒价。
const defaultVideoPricePlaceholders: Record<
  string,
  Record<VideoPricingTierKey, string>
> = {
  grok: {
    video_price_480p: "0.05",
    video_price_720p: "0.07",
    video_price_1080p: "0.25",
  },
};

export const getImagePricePlaceholder = (
  platform: string,
  tier: ImagePricingTierKey,
): string => {
  const card = defaultImagePricePlaceholders[platform] ?? defaultImagePricePlaceholders.default;
  return card[tier];
};

export const getVideoPricePlaceholder = (
  platform: string,
  tier: VideoPricingTierKey,
): string => {
  const card = defaultVideoPricePlaceholders[platform];
  return card?.[tier] ?? "";
};

export const getDefaultImagePreviewPrice = (
  platform: string,
  tier: ImagePricingTierKey,
): number | null => {
  const placeholder = getImagePricePlaceholder(platform, tier);
  if (placeholder === "") {
    return null;
  }
  const value = Number(placeholder);
  return Number.isFinite(value) ? value : null;
};

export const getDefaultVideoPreviewPrice = (
  platform: string,
  tier: VideoPricingTierKey,
): number | null => {
  const placeholder = getVideoPricePlaceholder(platform, tier);
  if (placeholder === "") {
    return null;
  }
  const value = Number(placeholder);
  return Number.isFinite(value) ? value : null;
};
