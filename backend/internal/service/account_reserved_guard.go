package service

import "context"

// 保留用户名单的终检（兜底）。
//
// 各调度入口已经在列账号、按 ID 取账号的地方按名单过滤（见 account_reserved_users.go）。
// 这里在每个对外的选号入口出口再查一次：选中的账号不允许当前用户使用时，释放已占的槽位，
// 按「无可用账号」返回，并打 Warn——出现这条日志说明某个列账号的入口漏了过滤。
// handler 拿到的账号全部来自这些入口，所以不需要在每个 handler 里重复检查。

func reservedGuardAccount(ctx context.Context, account *Account, entry string) (*Account, error) {
	if account != nil && ReservedAccountGuardLatest(ctx, account, nil, entry) {
		return nil, ErrNoAvailableAccounts
	}
	return account, nil
}

func reservedGuardSelection(ctx context.Context, selection *AccountSelectionResult, entry string) bool {
	if selection == nil || selection.Account == nil {
		return false
	}
	if !ReservedAccountGuardLatest(ctx, selection.Account, nil, entry) {
		return false
	}
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	return true
}

func (s *GatewayService) SelectAccountForModelWithExclusions(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*Account, error) {
	account, err := s.selectUnguardedAccountForModelWithExclusions(ctx, groupID, sessionHash, requestedModel, excludedIDs)
	if err != nil {
		return account, err
	}
	return reservedGuardAccount(ctx, account, "gateway.select_for_model")
}

func (s *GatewayService) SelectAccountWithLoadAwareness(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}, metadataUserID string, sub2apiUserID int64) (*AccountSelectionResult, error) {
	selection, err := s.selectUnguardedAccountWithLoadAwareness(ctx, groupID, sessionHash, requestedModel, excludedIDs, metadataUserID, sub2apiUserID)
	if err != nil {
		return selection, err
	}
	if reservedGuardSelection(ctx, selection, "gateway.select_load_aware") {
		return nil, ErrNoAvailableAccounts
	}
	return selection, nil
}

func (s *GeminiMessagesCompatService) SelectAccountForModelWithExclusions(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*Account, error) {
	account, err := s.selectUnguardedAccountForModelWithExclusions(ctx, groupID, sessionHash, requestedModel, excludedIDs)
	if err != nil {
		return account, err
	}
	return reservedGuardAccount(ctx, account, "gemini.select_for_model")
}

func (s *GeminiMessagesCompatService) SelectAccountForModelsEndpoints(ctx context.Context, groupID *int64) (*Account, error) {
	account, err := s.selectUnguardedAccountForModelsEndpoints(ctx, groupID)
	if err != nil {
		return account, err
	}
	return reservedGuardAccount(ctx, account, "gemini.select_models_endpoints")
}

func (s *OpenAIGatewayService) SelectAccountWithScheduler(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport,
	requireCompact bool,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	selection, decision, err := s.selectUnguardedAccountWithScheduler(ctx, groupID, previousResponseID, sessionHash, requestedModel, excludedIDs, requiredTransport, requireCompact)
	if err == nil && reservedGuardSelection(ctx, selection, "openai.select_with_scheduler") {
		return nil, decision, ErrNoAvailableAccounts
	}
	return selection, decision, err
}

func (s *OpenAIGatewayService) SelectAccountWithSchedulerForCapability(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport,
	requiredCapability OpenAIEndpointCapability,
	requireCompact bool,
	previousResponseCanMove bool,
	useUpstreamTokenCost bool,
	platformOverride ...string,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	selection, decision, err := s.selectUnguardedAccountWithSchedulerForCapability(ctx, groupID, previousResponseID, sessionHash, requestedModel, excludedIDs, requiredTransport, requiredCapability, requireCompact, previousResponseCanMove, useUpstreamTokenCost, platformOverride...)
	if err == nil && reservedGuardSelection(ctx, selection, "openai.select_for_capability") {
		return nil, decision, ErrNoAvailableAccounts
	}
	return selection, decision, err
}

func (s *OpenAIGatewayService) SelectAccountWithSchedulerForImages(
	ctx context.Context,
	groupID *int64,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredCapability OpenAIImagesCapability,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	selection, decision, err := s.selectUnguardedAccountWithSchedulerForImages(ctx, groupID, sessionHash, requestedModel, excludedIDs, requiredCapability)
	if err == nil && reservedGuardSelection(ctx, selection, "openai.select_for_images") {
		return nil, decision, ErrNoAvailableAccounts
	}
	return selection, decision, err
}

func (s *OpenAIGatewayService) SelectAccountForModelWithExclusions(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*Account, error) {
	account, err := s.selectUnguardedAccountForModelWithExclusions(ctx, groupID, sessionHash, requestedModel, excludedIDs)
	if err != nil {
		return account, err
	}
	return reservedGuardAccount(ctx, account, "openai.select_for_model")
}

func (s *OpenAIGatewayService) SelectAccountForTokenCount(
	ctx context.Context,
	groupID *int64,
	sessionHash string,
	requestedModel string,
	requiredCapability OpenAIEndpointCapability,
	platform string,
) (*Account, error) {
	account, err := s.selectUnguardedAccountForTokenCount(ctx, groupID, sessionHash, requestedModel, requiredCapability, platform)
	if err != nil {
		return account, err
	}
	return reservedGuardAccount(ctx, account, "openai.select_for_token_count")
}

func (s *OpenAIGatewayService) SelectAccountWithLoadAwareness(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*AccountSelectionResult, error) {
	selection, err := s.selectUnguardedAccountWithLoadAwareness(ctx, groupID, sessionHash, requestedModel, excludedIDs)
	if err != nil {
		return selection, err
	}
	if reservedGuardSelection(ctx, selection, "openai.select_load_aware") {
		return nil, ErrNoAvailableAccounts
	}
	return selection, nil
}

// SelectMediaVideoRequestAccount 只放行任务绑定账号。requiredCapability 为空时按通用
// OpenAI 兼容账号校验；volcengine 账号不承接空能力（避免进入文本入口），因此 Seedance
// 查询 / 删除 / 下载必须传入 Seedance 能力。
func (s *OpenAIGatewayService) SelectMediaVideoRequestAccount(
	ctx context.Context, groupID *int64, sessionHash string, accountID int64, requestedModel, platform string,
	requiredCapability OpenAIEndpointCapability,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	selection, decision, err := s.selectUnguardedMediaVideoRequestAccount(ctx, groupID, sessionHash, accountID, requestedModel, platform, requiredCapability)
	if err == nil && reservedGuardSelection(ctx, selection, "openai.select_media_video") {
		return nil, decision, ErrNoAvailableAccounts
	}
	return selection, decision, err
}

func (s *OpenAIGatewayService) SelectAccountByPreviousResponseID(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requireCompact bool,
) (*AccountSelectionResult, error) {
	selection, err := s.selectUnguardedAccountByPreviousResponseID(ctx, groupID, previousResponseID, requestedModel, excludedIDs, requireCompact)
	if err != nil {
		return selection, err
	}
	if reservedGuardSelection(ctx, selection, "openai.select_by_previous_response") {
		// 与「未命中」同样返回 (nil, nil)，调用方回落到常规调度（常规调度会按名单过滤）。
		return nil, nil
	}
	return selection, nil
}
