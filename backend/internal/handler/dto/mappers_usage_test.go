package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/responseoutcome"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageLogFromService_IncludesOpenAIWSMode(t *testing.T) {
	t.Parallel()

	wsLog := &service.UsageLog{
		RequestID:    "req_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: true,
	}
	httpLog := &service.UsageLog{
		RequestID:    "resp_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: false,
	}

	require.True(t, UsageLogFromService(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromService(httpLog).OpenAIWSMode)
	require.True(t, UsageLogFromServiceAdmin(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromServiceAdmin(httpLog).OpenAIWSMode)
}

func TestUsageLogFromServiceAdmin_IncludesAdminOnlyUserIdentity(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		UserID: 7,
		User: &service.User{
			ID:    7,
			Email: "customer@example.com",
			Notes: "华东客户",
		},
	}

	adminDTO := UsageLogFromServiceAdmin(log)
	require.Equal(t, "customer@example.com", adminDTO.UserEmail)
	require.Equal(t, "华东客户", adminDTO.UserNotes)

	userJSON, err := json.Marshal(UsageLogFromService(log))
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "user_notes")
}

func TestUsageLogFromService_ExposesTraceIDToUserAndAdmin(t *testing.T) {
	t.Parallel()

	traceID := "trace-visible-123"
	log := &service.UsageLog{
		RequestID: "client:billing-id",
		TraceID:   &traceID,
	}

	require.Equal(t, traceID, *UsageLogFromService(log).TraceID)
	require.Equal(t, traceID, *UsageLogFromServiceAdmin(log).TraceID)
	require.Equal(t, "client:billing-id", UsageLogFromService(log).RequestID)
}

func TestUsageLogFromService_ExposesPhaseLatencyToUserAndAdmin(t *testing.T) {
	t.Parallel()

	auth, routing, upstream, response := 7, 19296, 29201, 460
	log := &service.UsageLog{
		RequestID: "req-phase-latency",
		PhaseLatency: service.PhaseLatency{
			AuthLatencyMs:     &auth,
			RoutingLatencyMs:  &routing,
			UpstreamLatencyMs: &upstream,
			ResponseLatencyMs: &response,
		},
	}

	// 用户与管理员都能看到：判断「慢在我们这儿还是慢在上游」不是管理员专属信息。
	for name, dto := range map[string]*UsageLog{"user": UsageLogFromService(log), "admin": &UsageLogFromServiceAdmin(log).UsageLog} {
		require.Equal(t, auth, *dto.AuthLatencyMs, name)
		require.Equal(t, routing, *dto.RoutingLatencyMs, name)
		require.Equal(t, upstream, *dto.UpstreamLatencyMs, name)
		require.Equal(t, response, *dto.ResponseLatencyMs, name)
	}

	// 未插桩的平台路径整组为 null，且字段照常出现在 JSON 里（无 omitempty），
	// 前端据此走「暂无阶段耗时数据」的降级分支，而不是把缺失当成 0。
	absentJSON, err := json.Marshal(UsageLogFromService(&service.UsageLog{RequestID: "req-absent"}))
	require.NoError(t, err)
	require.Contains(t, string(absentJSON), `"auth_latency_ms":null`)
	require.Contains(t, string(absentJSON), `"response_latency_ms":null`)
}

func TestUsageLogFromService_PrefersRequestTypeForLegacyFields(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:    "req_2",
		Model:        "gpt-5.3-codex",
		RequestType:  service.RequestTypeWSV2,
		Stream:       false,
		OpenAIWSMode: false,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "ws_v2", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.OpenAIWSMode)
	require.Equal(t, "ws_v2", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.OpenAIWSMode)
}

func TestUsageCleanupTaskFromService_RequestTypeMapping(t *testing.T) {
	t.Parallel()

	requestType := int16(service.RequestTypeStream)
	task := &service.UsageCleanupTask{
		ID:     1,
		Status: service.UsageCleanupStatusPending,
		Filters: service.UsageCleanupFilters{
			RequestType: &requestType,
		},
	}

	dtoTask := UsageCleanupTaskFromService(task)
	require.NotNil(t, dtoTask)
	require.NotNil(t, dtoTask.Filters.RequestType)
	require.Equal(t, "stream", *dtoTask.Filters.RequestType)
}

func TestRequestTypeStringPtrNil(t *testing.T) {
	t.Parallel()
	require.Nil(t, requestTypeStringPtr(nil))
}

func TestUsageLogFromService_IncludesServiceTierForUserAndAdmin(t *testing.T) {
	t.Parallel()

	serviceTier := "priority"
	inboundEndpoint := "/v1/chat/completions"
	upstreamEndpoint := "/v1/responses"
	log := &service.UsageLog{
		RequestID:             "req_3",
		Model:                 "gpt-5.4",
		ServiceTier:           &serviceTier,
		InboundEndpoint:       &inboundEndpoint,
		UpstreamEndpoint:      &upstreamEndpoint,
		AccountRateMultiplier: f64Ptr(1.5),
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.NotNil(t, userDTO.ServiceTier)
	require.Equal(t, serviceTier, *userDTO.ServiceTier)
	require.NotNil(t, userDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *userDTO.InboundEndpoint)
	require.Nil(t, userDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.ServiceTier)
	require.Equal(t, serviceTier, *adminDTO.ServiceTier)
	require.NotNil(t, adminDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *adminDTO.InboundEndpoint)
	require.NotNil(t, adminDTO.UpstreamEndpoint)
	require.Equal(t, upstreamEndpoint, *adminDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.AccountRateMultiplier)
	require.InDelta(t, 1.5, *adminDTO.AccountRateMultiplier, 1e-12)
}

func TestUsageLogFromService_UsesRequestedModelAndKeepsUpstreamAdminOnly(t *testing.T) {
	t.Parallel()

	upstreamModel := "claude-sonnet-4-20250514"
	upstreamResponseModel := "claude-sonnet-4-20250513"
	upstreamModelMismatch := true
	log := &service.UsageLog{
		RequestID:             "req_4",
		Model:                 upstreamModel,
		RequestedModel:        "claude-sonnet-4",
		UpstreamModel:         &upstreamModel,
		UpstreamResponseModel: &upstreamResponseModel,
		UpstreamModelMismatch: &upstreamModelMismatch,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-sonnet-4", userDTO.Model)
	require.Equal(t, "claude-sonnet-4", adminDTO.Model)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "upstream_model")
	require.NotContains(t, string(userJSON), "upstream_response_model")
	require.NotContains(t, string(userJSON), "upstream_model_mismatch")

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"upstream_model":"claude-sonnet-4-20250514"`)
	require.Contains(t, string(adminJSON), `"upstream_response_model":"claude-sonnet-4-20250513"`)
	require.Contains(t, string(adminJSON), `"upstream_model_mismatch":true`)
}

func TestUsageLogFromService_KeepsUserBillingAndIPWithoutAdminCostFields(t *testing.T) {
	t.Parallel()

	ipAddress := "203.0.113.10"
	accountRateMultiplier := 1.5
	accountStatsCost := 0.21
	log := &service.UsageLog{
		RequestID:             "req_user_visible_billing",
		Model:                 "gpt-5.4",
		InputCost:             0.01,
		OutputCost:            0.02,
		CacheCreationCost:     0.03,
		CacheReadCost:         0.04,
		TotalCost:             0.10,
		ActualCost:            0.08,
		RateMultiplier:        0.8,
		IPAddress:             &ipAddress,
		AccountRateMultiplier: &accountRateMultiplier,
		AccountStatsCost:      &accountStatsCost,
	}

	userDTO := UsageLogFromService(log)
	require.Equal(t, 0.01, userDTO.InputCost)
	require.Equal(t, 0.02, userDTO.OutputCost)
	require.Equal(t, 0.03, userDTO.CacheCreationCost)
	require.Equal(t, 0.04, userDTO.CacheReadCost)
	require.Equal(t, 0.10, userDTO.TotalCost)
	require.Equal(t, 0.08, userDTO.ActualCost)
	require.Equal(t, 0.8, userDTO.RateMultiplier)
	require.NotNil(t, userDTO.IPAddress)
	require.Equal(t, ipAddress, *userDTO.IPAddress)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "account_rate_multiplier")
	require.NotContains(t, string(userJSON), "account_stats_cost")
	require.NotContains(t, string(userJSON), "account_cost")
}

func TestUsageLogFromService_FallsBackToLegacyModelWhenRequestedModelMissing(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID: "req_legacy",
		Model:     "claude-3",
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-3", userDTO.Model)
	require.Equal(t, "claude-3", adminDTO.Model)
}

func TestUsageLogFromService_IncludesImageBillingMetadataForUserAndAdmin(t *testing.T) {
	t.Parallel()

	imageSize := "4K"
	inputSize := "1024x1024"
	outputSize := "3840x2160"
	source := "output"
	responseFormat := "url"
	log := &service.UsageLog{
		RequestID:           "req_image_metadata",
		Model:               "gpt-image-2",
		ImageCount:          2,
		ImageSize:           &imageSize,
		ImageInputSize:      &inputSize,
		ImageOutputSize:     &outputSize,
		ImageSizeSource:     &source,
		ImageSizeBreakdown:  map[string]int{"4K": 2},
		ImageResponseFormat: &responseFormat,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	for _, got := range []*UsageLog{userDTO, &adminDTO.UsageLog} {
		require.Equal(t, 2, got.ImageCount)
		require.NotNil(t, got.ImageSize)
		require.Equal(t, imageSize, *got.ImageSize)
		require.NotNil(t, got.ImageInputSize)
		require.Equal(t, inputSize, *got.ImageInputSize)
		require.NotNil(t, got.ImageOutputSize)
		require.Equal(t, outputSize, *got.ImageOutputSize)
		require.NotNil(t, got.ImageSizeSource)
		require.Equal(t, source, *got.ImageSizeSource)
		require.Equal(t, map[string]int{"4K": 2}, got.ImageSizeBreakdown)
		require.NotNil(t, got.ImageResponseFormat)
		require.Equal(t, responseFormat, *got.ImageResponseFormat)
	}
}

func TestUsageLogFromService_PreservesHistoricalMissingImageSize(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:  "req_legacy_image_missing_size",
		Model:      "gpt-image-2",
		ImageCount: 1,
		ImageSize:  nil,
	}

	dto := UsageLogFromService(log)
	require.Equal(t, 1, dto.ImageCount)
	require.Nil(t, dto.ImageSize)
	require.Nil(t, dto.ImageInputSize)
	require.Nil(t, dto.ImageOutputSize)
	require.Nil(t, dto.ImageSizeSource)
	require.Nil(t, dto.ImageSizeBreakdown)
	require.Nil(t, dto.ImageResponseFormat)

	body, err := json.Marshal(dto)
	require.NoError(t, err)
	require.Contains(t, string(body), `"image_size":null`)
	require.NotContains(t, string(body), `"image_size":"2K"`)
	require.NotContains(t, string(body), `"image_response_format"`)
}

func f64Ptr(value float64) *float64 {
	return &value
}

func TestUsageLogFromService_PreservesNativeCompactionAndStream(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:          "resp_compaction",
		Model:              "gpt-5.6-sol",
		RequestType:        service.RequestTypeStream,
		Stream:             true,
		NativeCompactionV2: true,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)
	require.Equal(t, "stream", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.NativeCompactionV2)
	require.Equal(t, "stream", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.NativeCompactionV2)
}

func TestUsageLogFromService_UsersSeeRequestedReasoningEffortOnly(t *testing.T) {
	t.Parallel()

	requested := "max"
	forwarded := "xhigh"
	log := &service.UsageLog{
		RequestID:                "req_effort",
		Model:                    "gpt-5.4",
		ReasoningEffort:          &forwarded,
		RequestedReasoningEffort: &requested,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.NotNil(t, userDTO.ReasoningEffort)
	require.Equal(t, requested, *userDTO.ReasoningEffort)
	require.NotNil(t, adminDTO.ReasoningEffort)
	require.Equal(t, requested, *adminDTO.ReasoningEffort)
	require.NotNil(t, adminDTO.UpstreamReasoningEffort)
	require.Equal(t, forwarded, *adminDTO.UpstreamReasoningEffort)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"reasoning_effort":"max"`)
	require.NotContains(t, string(userJSON), "upstream_reasoning_effort")
	require.NotContains(t, string(userJSON), "requested_reasoning_effort")

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"reasoning_effort":"max"`)
	require.Contains(t, string(adminJSON), `"upstream_reasoning_effort":"xhigh"`)
}

func TestUsageLogFromService_OmitsUpstreamReasoningEffortWhenUnmapped(t *testing.T) {
	t.Parallel()

	effort := "high"
	log := &service.UsageLog{
		RequestID:                "req_effort_same",
		Model:                    "gpt-5.4",
		ReasoningEffort:          &effort,
		RequestedReasoningEffort: &effort,
	}

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.ReasoningEffort)
	require.Equal(t, effort, *adminDTO.ReasoningEffort)
	require.Nil(t, adminDTO.UpstreamReasoningEffort)

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.NotContains(t, string(adminJSON), "upstream_reasoning_effort")

	// Persistent mode: omitted upstream_reasoning_effort when unmapped, preserved when downgraded
	persistent := "persistent"
	samePersistent := UsageLogFromServiceAdmin(&service.UsageLog{
		RequestID:                "req_persistent_same",
		Model:                    "gpt-6.3-astra",
		ReasoningEffort:          &persistent,
		RequestedReasoningEffort: &persistent,
	})
	require.NotNil(t, samePersistent.ReasoningEffort)
	require.Equal(t, "persistent", *samePersistent.ReasoningEffort)
	require.Nil(t, samePersistent.UpstreamReasoningEffort)

	downgradedPersistent := UsageLogFromServiceAdmin(&service.UsageLog{
		RequestID:                "req_persistent_capped",
		Model:                    "gpt-6.3-astra",
		ReasoningEffort:          &effort,
		RequestedReasoningEffort: &persistent,
	})
	require.NotNil(t, downgradedPersistent.ReasoningEffort)
	require.Equal(t, "persistent", *downgradedPersistent.ReasoningEffort)
	require.NotNil(t, downgradedPersistent.UpstreamReasoningEffort)
	require.Equal(t, "high", *downgradedPersistent.UpstreamReasoningEffort)

	// Distinct non-ceiling values ("none" vs "persistent") must not collide as equal
	none := "none"
	distinctNonCeiling := UsageLogFromServiceAdmin(&service.UsageLog{
		RequestID:                "req_none_vs_persistent",
		Model:                    "gpt-6.3-astra",
		ReasoningEffort:          &persistent,
		RequestedReasoningEffort: &none,
	})
	require.NotNil(t, distinctNonCeiling.UpstreamReasoningEffort)
	require.Equal(t, "persistent", *distinctNonCeiling.UpstreamReasoningEffort)
}

func TestUsageLogFromService_FinishReasonVisibleOutcomeAdminOnly(t *testing.T) {
	t.Parallel()

	reason := "refusal"
	log := &service.UsageLog{
		RequestID:    "req_refusal",
		Model:        "claude-x",
		FinishReason: &reason,
		ResponseOutcome: &responseoutcome.Outcome{
			Protocol:   responseoutcome.ProtocolAnthropicMessages,
			StopReason: "refusal",
			ErrorType:  "internal_upstream_detail",
			Refusal:    true,
			Terminal:   true,
		},
	}

	userJSON, err := json.Marshal(UsageLogFromService(log))
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"finish_reason":"refusal"`)
	require.NotContains(t, string(userJSON), "response_outcome", "raw upstream facts are admin-only")
	require.NotContains(t, string(userJSON), "internal_upstream_detail")

	adminJSON, err := json.Marshal(UsageLogFromServiceAdmin(log))
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"finish_reason":"refusal"`)
	require.Contains(t, string(adminJSON), `"response_outcome":{"protocol":"anthropic_messages"`)

	legacyJSON, err := json.Marshal(UsageLogFromService(&service.UsageLog{RequestID: "req_legacy"}))
	require.NoError(t, err)
	require.NotContains(t, string(legacyJSON), "finish_reason", "historical rows omit the field instead of defaulting to stop")
}

func TestUsageLogApplyResponseModel(t *testing.T) {
	t.Parallel()

	strPtr := func(s string) *string { return &s }

	cases := []struct {
		name string
		log  service.UsageLog
		want *string
	}{
		{
			name: "prefers upstream response model and hides mapping chain",
			log: service.UsageLog{
				Model:                 "claude-sonnet-4-5",
				RequestedModel:        "claude-sonnet-4-5",
				UpstreamModel:         strPtr("mid-model"),
				UpstreamResponseModel: strPtr("final-model-20260101"),
				ModelMappingChain:     strPtr("claude-sonnet-4-5→mid-model→final-model"),
			},
			want: strPtr("final-model-20260101"),
		},
		{
			name: "falls back to upstream model",
			log: service.UsageLog{
				Model:          "gpt-5",
				RequestedModel: "gpt-5",
				UpstreamModel:  strPtr("gpt-5-mini"),
			},
			want: strPtr("gpt-5-mini"),
		},
		{
			name: "falls back to billing model when requested differs",
			log: service.UsageLog{
				Model:          "gpt-5-mini",
				RequestedModel: "gpt-5",
			},
			want: strPtr("gpt-5-mini"),
		},
		{
			name: "omitted when final equals requested",
			log: service.UsageLog{
				Model:                 "gpt-5",
				RequestedModel:        "gpt-5",
				UpstreamResponseModel: strPtr(" gpt-5 "),
			},
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := UsageLogFromService(&tc.log)
			require.Nil(t, out.ResponseModel, "response_model must be opt-in")

			out.ApplyResponseModel(&tc.log)
			require.Equal(t, tc.want, out.ResponseModel)

			raw, err := json.Marshal(out)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "model_mapping_chain")
			require.NotContains(t, string(raw), "upstream_model")
		})
	}
}

func TestUsageLogFromService_KeepsModerationSummaryAdminOnly(t *testing.T) {
	t.Parallel()

	status := service.ModerationUsageStatusErrorBypass
	score := 0.48
	category := "harassment"
	tokens := 512
	modErr := "typesafe API status 429"
	log := &service.UsageLog{
		RequestID:                 "req_mod_boundary",
		Model:                     "gpt-5.4",
		ModerationStatus:          &status,
		ModerationHighestScore:    &score,
		ModerationHighestCategory: &category,
		ModerationInputTokens:     &tokens,
		ModerationError:           &modErr,
	}

	userJSON, err := json.Marshal(UsageLogFromService(log))
	require.NoError(t, err)
	for _, field := range []string{
		"moderation_status",
		"moderation_highest_score",
		"moderation_highest_category",
		"moderation_input_tokens",
		"moderation_error",
	} {
		require.NotContains(t, string(userJSON), field, "regular user DTO must never expose %s", field)
	}

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.ModerationStatus)
	require.Equal(t, status, *adminDTO.ModerationStatus)
	require.NotNil(t, adminDTO.ModerationHighestScore)
	require.InDelta(t, score, *adminDTO.ModerationHighestScore, 1e-9)
	require.NotNil(t, adminDTO.ModerationHighestCategory)
	require.Equal(t, category, *adminDTO.ModerationHighestCategory)
	require.NotNil(t, adminDTO.ModerationInputTokens)
	require.Equal(t, tokens, *adminDTO.ModerationInputTokens)
	require.NotNil(t, adminDTO.ModerationError)
	require.Equal(t, modErr, *adminDTO.ModerationError)

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"moderation_status":"error_bypass"`)
	require.Contains(t, string(adminJSON), `"moderation_highest_score":0.48`)
	require.Contains(t, string(adminJSON), `"moderation_highest_category":"harassment"`)
	require.Contains(t, string(adminJSON), `"moderation_input_tokens":512`)
	require.Contains(t, string(adminJSON), `"moderation_error":"typesafe API status 429"`)
}

func TestUsageLogFromService_KeepsIngressSourceAdminOnly(t *testing.T) {
	t.Parallel()

	host := "edge.example.com"
	node := "edge-node-1"
	log := &service.UsageLog{
		RequestID:   "req_ingress_boundary",
		Model:       "gpt-5.4",
		IngressHost: &host,
		IngressNode: &node,
	}

	userJSON, err := json.Marshal(UsageLogFromService(log))
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "ingress_host")
	require.NotContains(t, string(userJSON), "ingress_node")

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.IngressHost)
	require.Equal(t, host, *adminDTO.IngressHost)
	require.NotNil(t, adminDTO.IngressNode)
	require.Equal(t, node, *adminDTO.IngressNode)

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"ingress_host":"edge.example.com"`)
	require.Contains(t, string(adminJSON), `"ingress_node":"edge-node-1"`)
}

func TestUsageLogFromService_ExposesSessionAndAgentToUserAndAdmin(t *testing.T) {
	t.Parallel()

	sessionID := "sess-public-1"
	agentID := "agent-public-1"
	log := &service.UsageLog{
		RequestID: "req_session_agent_dto",
		Model:     "gpt-5.4",
		SessionID: &sessionID,
		AgentID:   &agentID,
	}

	userDTO := UsageLogFromService(log)
	require.NotNil(t, userDTO.SessionID)
	require.Equal(t, sessionID, *userDTO.SessionID)
	require.NotNil(t, userDTO.AgentID)
	require.Equal(t, agentID, *userDTO.AgentID)
	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"session_id":"sess-public-1"`)
	require.Contains(t, string(userJSON), `"agent_id":"agent-public-1"`)

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.SessionID)
	require.Equal(t, sessionID, *adminDTO.SessionID)
	require.NotNil(t, adminDTO.AgentID)
	require.Equal(t, agentID, *adminDTO.AgentID)
	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"session_id":"sess-public-1"`)
	require.Contains(t, string(adminJSON), `"agent_id":"agent-public-1"`)

	emptyJSON, err := json.Marshal(UsageLogFromService(&service.UsageLog{RequestID: "req_empty", Model: "gpt-5.4"}))
	require.NoError(t, err)
	require.NotContains(t, string(emptyJSON), `"session_id"`)
	require.NotContains(t, string(emptyJSON), `"agent_id"`)
}

func TestUsageLogFromService_ExposesContentKindToUserAndAdmin(t *testing.T) {
	t.Parallel()

	kind := service.ContentKindBoth
	initiator := service.ContentInitiatorSubagent
	log := &service.UsageLog{
		RequestID:        "req_content_kind_dto",
		Model:            "gpt-5.4",
		ContentKind:      &kind,
		ContentInitiator: &initiator,
	}

	userDTO := UsageLogFromService(log)
	require.NotNil(t, userDTO.ContentKind)
	require.Equal(t, kind, *userDTO.ContentKind)
	require.NotNil(t, userDTO.ContentInitiator)
	require.Equal(t, initiator, *userDTO.ContentInitiator)
	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"content_kind":"both"`)
	require.Contains(t, string(userJSON), `"content_initiator":"subagent"`)

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.ContentKind)
	require.Equal(t, kind, *adminDTO.ContentKind)
	require.NotNil(t, adminDTO.ContentInitiator)
	require.Equal(t, initiator, *adminDTO.ContentInitiator)
	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"content_kind":"both"`)
	require.Contains(t, string(adminJSON), `"content_initiator":"subagent"`)

	emptyJSON, err := json.Marshal(UsageLogFromService(&service.UsageLog{RequestID: "req_empty_kind", Model: "gpt-5.4"}))
	require.NoError(t, err)
	require.NotContains(t, string(emptyJSON), `"content_kind"`)
	require.NotContains(t, string(emptyJSON), `"content_initiator"`)
}

func TestUsageLogFromService_ExposesPromptCacheMetaToUserAndAdmin(t *testing.T) {
	t.Parallel()

	source := service.PromptCacheKeySourceClient
	hash := "0123456789abcdef"
	retention := "in_memory"
	log := &service.UsageLog{
		RequestID:            "req_prompt_cache_dto",
		Model:                "gpt-5.4",
		PromptCacheKeySource: &source,
		PromptCacheKeyHash:   &hash,
		PromptCacheRetention: &retention,
	}

	userDTO := UsageLogFromService(log)
	require.NotNil(t, userDTO.PromptCacheKeySource)
	require.Equal(t, source, *userDTO.PromptCacheKeySource)
	require.NotNil(t, userDTO.PromptCacheKeyHash)
	require.Equal(t, hash, *userDTO.PromptCacheKeyHash)
	require.NotNil(t, userDTO.PromptCacheRetention)
	require.Equal(t, retention, *userDTO.PromptCacheRetention)
	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), `"prompt_cache_key_source":"client"`)
	require.Contains(t, string(userJSON), `"prompt_cache_key_hash":"0123456789abcdef"`)
	require.Contains(t, string(userJSON), `"prompt_cache_retention":"in_memory"`)

	adminDTO := UsageLogFromServiceAdmin(log)
	require.NotNil(t, adminDTO.PromptCacheKeySource)
	require.Equal(t, source, *adminDTO.PromptCacheKeySource)
	require.NotNil(t, adminDTO.PromptCacheKeyHash)
	require.Equal(t, hash, *adminDTO.PromptCacheKeyHash)
	require.NotNil(t, adminDTO.PromptCacheRetention)
	require.Equal(t, retention, *adminDTO.PromptCacheRetention)
	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"prompt_cache_key_source":"client"`)
	require.Contains(t, string(adminJSON), `"prompt_cache_key_hash":"0123456789abcdef"`)
	require.Contains(t, string(adminJSON), `"prompt_cache_retention":"in_memory"`)

	emptyJSON, err := json.Marshal(UsageLogFromService(&service.UsageLog{RequestID: "req_empty_prompt_cache", Model: "gpt-5.4"}))
	require.NoError(t, err)
	require.NotContains(t, string(emptyJSON), `"prompt_cache_key_source"`)
	require.NotContains(t, string(emptyJSON), `"prompt_cache_key_hash"`)
	require.NotContains(t, string(emptyJSON), `"prompt_cache_retention"`)
}
