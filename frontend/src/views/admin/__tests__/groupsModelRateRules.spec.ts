import { describe, expect, it } from "vitest";
import {
  computeScaleEffectiveMultiplier,
  formatRateMultiplierNumber,
  modelRateRulesToAPI,
  modelRateRulesToDrafts,
  parseModelRateRuleMultiplier,
  parseModelRateRulePatterns,
  validateModelRateRuleDraft,
  validateModelRateRuleDrafts,
} from "../groupsModelRateRules";

describe("groupsModelRateRules", () => {
  describe("parseModelRateRulePatterns", () => {
    it("splits by English and Chinese commas, trims, collapses wildcards, and deduplicates", () => {
      const result = parseModelRateRulePatterns(
        " *luna* , claude-fable-*，GPT-4o , **luna** , , ",
      );
      expect(result).toEqual({
        patterns: ["*luna*", "claude-fable-*", "GPT-4o"],
        hasPureWildcard: false,
      });
    });

    it("detects pure wildcard tokens like * and ***", () => {
      expect(parseModelRateRulePatterns("*")).toEqual({
        patterns: [],
        hasPureWildcard: true,
      });
      expect(parseModelRateRulePatterns("claude-3-*, ***")).toEqual({
        patterns: ["claude-3-*"],
        hasPureWildcard: true,
      });
    });
  });

  describe("parseModelRateRuleMultiplier", () => {
    it("accepts 0 and positive finite numbers", () => {
      expect(parseModelRateRuleMultiplier(0)).toBe(0);
      expect(parseModelRateRuleMultiplier("0")).toBe(0);
      expect(parseModelRateRuleMultiplier(1.5)).toBe(1.5);
      expect(parseModelRateRuleMultiplier("0.25")).toBe(0.25);
    });

    it("rejects empty, negative, NaN, and Infinity values", () => {
      expect(parseModelRateRuleMultiplier("")).toBeNull();
      expect(parseModelRateRuleMultiplier("   ")).toBeNull();
      expect(parseModelRateRuleMultiplier(null)).toBeNull();
      expect(parseModelRateRuleMultiplier(undefined)).toBeNull();
      expect(parseModelRateRuleMultiplier(-0.01)).toBeNull();
      expect(parseModelRateRuleMultiplier(Number.NaN)).toBeNull();
      expect(parseModelRateRuleMultiplier(Number.POSITIVE_INFINITY)).toBeNull();
    });
  });

  describe("validateModelRateRuleDraft / validateModelRateRuleDrafts", () => {
    it("validates empty models, pure wildcard, and negative multiplier", () => {
      expect(
        validateModelRateRuleDraft({
          id: "1",
          modelsInput: " , ， ",
          mode: "fixed",
          multiplier: 1,
        }),
      ).toEqual({ models: "modelsRequired" });

      expect(
        validateModelRateRuleDraft({
          id: "2",
          modelsInput: "*",
          mode: "scale",
          multiplier: 1.2,
        }),
      ).toEqual({ models: "pureWildcard" });

      expect(
        validateModelRateRuleDraft({
          id: "3",
          modelsInput: "gpt-4o",
          mode: "fixed",
          multiplier: -1,
        }),
      ).toEqual({ multiplier: "multiplierInvalid" });

      expect(
        validateModelRateRuleDrafts([
          { id: "ok", modelsInput: "gpt-4o", mode: "fixed", multiplier: 0 },
          { id: "bad", modelsInput: "*", mode: "scale", multiplier: "" },
        ]),
      ).toEqual({
        bad: { models: "pureWildcard", multiplier: "multiplierInvalid" },
      });
    });
  });

  describe("computeScaleEffectiveMultiplier & formatting", () => {
    it("computes effective multiplier without floating point noise", () => {
      expect(computeScaleEffectiveMultiplier(0.8, 1.5)).toEqual({
        base: "0.8",
        factor: "1.5",
        effective: "1.2",
      });
      expect(computeScaleEffectiveMultiplier(0.1, 0.3)).toEqual({
        base: "0.1",
        factor: "0.3",
        effective: "0.03",
      });
      expect(computeScaleEffectiveMultiplier(0.8, -1)).toBeNull();
      expect(formatRateMultiplierNumber(1.2000000000000002)).toBe("1.2");
    });
  });

  describe("API conversion", () => {
    it("hydrates drafts and serializes back to API format, returning [] when empty", () => {
      const drafts = modelRateRulesToDrafts([
        { models: ["*luna*", "claude-fable-*"], mode: "fixed", multiplier: 0.5 },
        { models: ["gpt-4o*"], mode: "scale", multiplier: 1.5 },
      ]);
      expect(drafts).toHaveLength(2);
      expect(drafts[0].modelsInput).toBe("*luna*, claude-fable-*");

      expect(modelRateRulesToAPI(drafts)).toEqual([
        { models: ["*luna*", "claude-fable-*"], mode: "fixed", multiplier: 0.5 },
        { models: ["gpt-4o*"], mode: "scale", multiplier: 1.5 },
      ]);
      expect(modelRateRulesToAPI([])).toEqual([]);
    });
  });
});
