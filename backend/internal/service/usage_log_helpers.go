package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ingresssource"
)

func optionalTrimmedStringPtr(raw string) *string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func usageTraceID(ctx context.Context) *string {
	if ctx == nil {
		return nil
	}
	traceID, _ := ctx.Value(ctxkey.TraceID).(string)
	return optionalTrimmedStringPtr(traceID)
}

func usageIngressSource(ctx context.Context) (*string, *string) {
	return optionalIngressSourcePtr(ingresssource.HostFromContext(ctx)),
		optionalIngressSourcePtr(ingresssource.NodeFromContext(ctx))
}

func optionalIngressSourcePtr(raw string) *string {
	normalized := ingresssource.Normalize(raw)
	if normalized == "" {
		return nil
	}
	return &normalized
}

func optionalSanitizedSessionIDPtr(raw string) *string {
	sanitized := sanitizeSessionID(raw)
	if sanitized == "" {
		return nil
	}
	return &sanitized
}

func usageAgentID(ctx context.Context) *string {
	return optionalSanitizedSessionIDPtr(ClientAgentIDFromContext(ctx))
}

func optionalContentKindPtr(raw string) *string {
	normalized := NormalizeContentKind(raw)
	if normalized == "" {
		return nil
	}
	return &normalized
}

func optionalContentInitiatorPtr(raw string) *string {
	normalized := NormalizeContentInitiator(raw)
	if normalized == "" {
		return nil
	}
	return &normalized
}

func usageContentMeta(ctx context.Context) (*string, *string) {
	meta := ClientContentMetaFromContext(ctx)
	return optionalContentKindPtr(meta.Kind), optionalContentInitiatorPtr(meta.Initiator)
}

func normalizeUsagePromptCacheMetaPtrs(source, hash, retention string) (*string, *string, *string) {
	normHash := NormalizePromptCacheKeyHash(hash)
	normSource := ""
	if normHash != "" {
		normSource = NormalizePromptCacheKeySource(source)
	}
	normRetention := NormalizePromptCacheRetention(retention)
	return optionalTrimmedStringPtr(normSource),
		optionalTrimmedStringPtr(normHash),
		optionalTrimmedStringPtr(normRetention)
}

func optionalStringValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// coalesceRequestedReasoningEffort prefers the client-requested value and falls
// back to the effective/forwarded effort for historical or unmapped rows.
func coalesceRequestedReasoningEffort(requested, forwarded *string) *string {
	if trimmed := optionalStringValue(requested); trimmed != "" {
		return &trimmed
	}
	if trimmed := optionalStringValue(forwarded); trimmed != "" {
		return &trimmed
	}
	return nil
}

func forwardResultBillingModel(requestedModel, upstreamModel string) string {
	if trimmed := strings.TrimSpace(requestedModel); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(upstreamModel)
}

func optionalInt64Ptr(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
