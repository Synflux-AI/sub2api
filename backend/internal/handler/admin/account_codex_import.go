package admin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const (
	codexImportClockSkewSeconds int64 = 120
	defaultCodexImportPriority  int   = 1
)

// codexImportModelSyncTimeout 限制单个账号的上游模型同步，避免慢代理拖垮整批导入。
var codexImportModelSyncTimeout = 15 * time.Second

// codexImportTokenRefreshTimeout 限制单个账号导入时用 refresh_token 自动换取 access_token 的超时。
var codexImportTokenRefreshTimeout = 15 * time.Second

type CodexSessionImportRequest struct {
	Content                 string         `json:"content"`
	Contents                []string       `json:"contents"`
	Name                    string         `json:"name"`
	Notes                   *string        `json:"notes"`
	GroupIDs                []int64        `json:"group_ids"`
	ProxyID                 *int64         `json:"proxy_id"`
	Concurrency             *int           `json:"concurrency"`
	Priority                *int           `json:"priority"`
	RateMultiplier          *float64       `json:"rate_multiplier"`
	LoadFactor              *int           `json:"load_factor"`
	ExpiresAt               *int64         `json:"expires_at"`
	AutoPauseOnExpired      *bool          `json:"auto_pause_on_expired"`
	CredentialExtras        map[string]any `json:"credential_extras"`
	Extra                   map[string]any `json:"extra"`
	UpdateExisting          *bool          `json:"update_existing"`
	SkipDefaultGroupBind    *bool          `json:"skip_default_group_bind"`
	ConfirmMixedChannelRisk *bool          `json:"confirm_mixed_channel_risk"`
	// SyncUpstreamModels 为 true 时忽略传入的 model_mapping，入库后经账号代理拉取上游模型写回 model_mapping。
	SyncUpstreamModels *bool `json:"sync_upstream_models"`
	// Schedulable 控制本次新建账号是否立即参与调度；nil 保持默认 true，不影响已存在账号的更新。
	Schedulable *bool `json:"schedulable"`
	// ItemOverrides 按 1-based 条目索引覆盖单条账号的名称、代理或优先级（未覆盖字段继承顶层设置）。
	ItemOverrides []CodexSessionImportItemOverride `json:"item_overrides,omitempty"`
}

// CodexOptionalProxyID 区分单条覆盖中 proxy_id 的三种状态：
// 未提供（Set=false，继承顶层 proxy_id）、显式直连/无代理（Set=true, Value=nil，接受 0 或 null）、
// 指定代理（Set=true, Value=&id，id > 0）。
type CodexOptionalProxyID struct {
	Set   bool
	Value *int64
}

func (p *CodexOptionalProxyID) UnmarshalJSON(data []byte) error {
	p.Set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		p.Value = nil
		return nil
	}
	var id int64
	if err := json.Unmarshal(data, &id); err != nil {
		return err
	}
	if id < 0 {
		return errors.New("proxy_id must be >= 0")
	}
	if id == 0 {
		p.Value = nil
		return nil
	}
	p.Value = &id
	return nil
}

func (p CodexOptionalProxyID) MarshalJSON() ([]byte, error) {
	if !p.Set {
		return []byte("null"), nil
	}
	if p.Value == nil {
		return []byte("0"), nil
	}
	return json.Marshal(*p.Value)
}

func (p CodexOptionalProxyID) IsZero() bool {
	return !p.Set
}

type CodexSessionImportItemOverride struct {
	Index    int                  `json:"index"`
	Name     *string              `json:"name,omitempty"`
	ProxyID  CodexOptionalProxyID `json:"proxy_id,omitzero"`
	Priority *int                 `json:"priority,omitempty"`
}

type CodexSessionImportResult struct {
	Total    int                         `json:"total"`
	Created  int                         `json:"created"`
	Updated  int                         `json:"updated"`
	Skipped  int                         `json:"skipped"`
	Failed   int                         `json:"failed"`
	Items    []CodexSessionImportItem    `json:"items,omitempty"`
	Warnings []CodexSessionImportMessage `json:"warnings,omitempty"`
	Errors   []CodexSessionImportMessage `json:"errors,omitempty"`
}

type CodexSessionImportItem struct {
	Index     int    `json:"index"`
	Name      string `json:"name,omitempty"`
	Action    string `json:"action"`
	AccountID int64  `json:"account_id,omitempty"`
	Message   string `json:"message,omitempty"`
	// 仅 sync_upstream_models=true 时返回：成功写入的上游模型数，或同步失败原因（账号已导入，不回滚）。
	SyncedModelsCount *int   `json:"synced_models_count,omitempty"`
	ModelSyncError    string `json:"model_sync_error,omitempty"`
}

type CodexSessionImportMessage struct {
	Index   int    `json:"index"`
	Name    string `json:"name,omitempty"`
	Message string `json:"message"`
}

type codexImportEntry struct {
	Index int
	Value any
}

type codexImportAccount struct {
	Name               string
	ParsedName         string
	AccessToken        string
	RefreshToken       string
	IDToken            string
	ClientID           string
	Email              string
	AccountID          string
	UserID             string
	PlanType           string
	Organization       string
	AgentRuntimeID     string
	AgentPrivateKey    string
	AgentTaskID        string
	AgentFedRAMP       bool
	IsAgentIdentity    bool
	AccessTokenExpired bool
	Credentials        map[string]any
	Extra              map[string]any
	TokenExpiresAt     *time.Time
	IdentityKeys       []string
	WarningTexts       []string
}

type codexJWTClaims struct {
	Sub           string                       `json:"sub"`
	Name          string                       `json:"name"`
	Email         string                       `json:"email"`
	Exp           int64                        `json:"exp"`
	Iat           int64                        `json:"iat"`
	OpenAIAuth    *codexJWTOpenAIClaims        `json:"https://api.openai.com/auth,omitempty"`
	OpenAIProfile *codexJWTOpenAIProfileClaims `json:"https://api.openai.com/profile,omitempty"`
}

type codexJWTOpenAIProfileClaims struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

type codexJWTOpenAIClaims struct {
	ChatGPTAccountID string                     `json:"chatgpt_account_id"`
	ChatGPTUserID    string                     `json:"chatgpt_user_id"`
	ChatGPTPlanType  string                     `json:"chatgpt_plan_type"`
	UserID           string                     `json:"user_id"`
	POID             string                     `json:"poid"`
	Organizations    []openai.OrganizationClaim `json:"organizations"`
}

type codexAccountIndex struct {
	accountsByKey   map[string][]service.Account
	keysByAccountID map[int64]map[string]struct{}
}

func (h *AccountHandler) ImportCodexSession(c *gin.Context) {
	var req CodexSessionImportRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := service.ValidateOpenAILongContextBillingExtra(service.PlatformOpenAI, req.Extra); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if req.ProxyID != nil && *req.ProxyID < 0 {
		response.BadRequest(c, "proxy_id must be >= 0")
		return
	}
	if err := service.ValidateOpenAIIgnoreDefaultServiceTierDowngradeExtra(service.PlatformOpenAI, req.Extra); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if req.Concurrency != nil && *req.Concurrency < 0 {
		response.BadRequest(c, "concurrency must be >= 0")
		return
	}
	if req.Priority != nil && *req.Priority < 0 {
		response.BadRequest(c, "priority must be >= 0")
		return
	}
	if req.RateMultiplier != nil && *req.RateMultiplier < 0 {
		response.BadRequest(c, "rate_multiplier must be >= 0")
		return
	}
	if req.LoadFactor != nil && *req.LoadFactor > 10000 {
		response.BadRequest(c, "load_factor must be <= 10000")
		return
	}

	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	if len(entries) == 0 {
		response.BadRequest(c, "请输入 accessToken 或 Codex session JSON")
		return
	}
	if _, err := buildCodexItemOverrideMap(req.ItemOverrides, len(entries)); err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	executeAdminIdempotentJSON(c, "admin.accounts.import_codex_session", req, service.DefaultWriteIdempotencyTTL(), func(ctx context.Context) (any, error) {
		return h.importCodexSessions(ctx, req, entries)
	})
}

func (h *AccountHandler) importCodexSessions(ctx context.Context, req CodexSessionImportRequest, entries []codexImportEntry) (CodexSessionImportResult, error) {
	result := CodexSessionImportResult{
		Total: len(entries),
		Items: make([]CodexSessionImportItem, 0, len(entries)),
	}

	existingAccounts, err := h.listAccountsFiltered(ctx, service.PlatformOpenAI, service.AccountTypeOAuth, "", "", 0, "", "created_at", "desc", nil)
	if err != nil {
		return result, err
	}
	index := buildCodexAccountIndex(existingAccounts)

	updateExisting := true
	if req.UpdateExisting != nil {
		updateExisting = *req.UpdateExisting
	}
	concurrency := 3
	if req.Concurrency != nil {
		concurrency = *req.Concurrency
	}
	priority := defaultCodexImportPriority
	if req.Priority != nil {
		priority = *req.Priority
	}
	credentialExtras := sanitizeCodexImportCredentialExtras(req.CredentialExtras)
	syncModels := req.SyncUpstreamModels != nil && *req.SyncUpstreamModels
	if syncModels {
		delete(credentialExtras, "model_mapping")
	}
	skipDefaultGroupBind := false
	if req.SkipDefaultGroupBind != nil {
		skipDefaultGroupBind = *req.SkipDefaultGroupBind
	}
	skipMixedChannelCheck := req.ConfirmMixedChannelRisk != nil && *req.ConfirmMixedChannelRisk

	overrideMap, err := buildCodexItemOverrideMap(req.ItemOverrides, len(entries))
	if err != nil {
		return result, err
	}

	seenIdentity := map[string]codexSeenIdentity{}
	proxyURLByID := map[int64]string{}
	resolveProxyURL := func(proxyID *int64) string {
		if proxyID == nil || *proxyID <= 0 {
			return ""
		}
		if cached, ok := proxyURLByID[*proxyID]; ok {
			return cached
		}
		url := h.resolveCodexImportProxyURL(ctx, proxyID)
		proxyURLByID[*proxyID] = url
		return url
	}
	for _, entry := range entries {
		override, hasOverride := overrideMap[entry.Index]
		createProxyID, updateProxyID := resolveCodexItemProxy(req.ProxyID, override, hasOverride)
		createPriority, updatePriority := resolveCodexItemPriority(priority, req.Priority, override, hasOverride)

		item, err := normalizeCodexImportEntry(entry)
		if err != nil {
			result.Failed++
			result.Items = append(result.Items, CodexSessionImportItem{
				Index:   entry.Index,
				Action:  "failed",
				Message: err.Error(),
			})
			result.Errors = append(result.Errors, CodexSessionImportMessage{
				Index:   entry.Index,
				Message: err.Error(),
			})
			continue
		}
		if !item.IsAgentIdentity && item.RefreshToken != "" && (item.AccessToken == "" || item.AccessTokenExpired) {
			h.refreshCodexImportItemIfPossible(ctx, resolveProxyURL(createProxyID), item, entry.Index)
		}
		accountName, updateName := resolveCodexItemName(req.Name, item, entry.Index, len(entries), override, hasOverride)
		effectiveExpiresAt, credentialExpiresAt, autoPauseOnExpired, expiryWarnings, expiryErr := resolveCodexImportExpiry(req, item)
		if expiryErr != nil {
			result.Failed++
			result.Items = append(result.Items, CodexSessionImportItem{
				Index:   entry.Index,
				Name:    accountName,
				Action:  "failed",
				Message: expiryErr.Error(),
			})
			result.Errors = append(result.Errors, CodexSessionImportMessage{
				Index:   entry.Index,
				Name:    accountName,
				Message: expiryErr.Error(),
			})
			continue
		}
		item.WarningTexts = append(item.WarningTexts, expiryWarnings...)
		if credentialExpiresAt != nil {
			item.Credentials["expires_at"] = credentialExpiresAt.Format(time.RFC3339)
		}
		credentials := mergeCodexImportMap(item.Credentials, credentialExtras)
		extra := mergeCodexImportMap(req.Extra, item.Extra)
		for _, warning := range item.WarningTexts {
			result.Warnings = append(result.Warnings, CodexSessionImportMessage{
				Index:   entry.Index,
				Name:    accountName,
				Message: warning,
			})
		}

		if duplicateIndex, ok := firstSeenCodexIdentity(seenIdentity, item.IdentityKeys, item.UserID); ok {
			message := fmt.Sprintf("与第 %d 条导入项重复，已跳过", duplicateIndex)
			result.Skipped++
			result.Items = append(result.Items, CodexSessionImportItem{
				Index:   entry.Index,
				Name:    accountName,
				Action:  "skipped",
				Message: message,
			})
			result.Warnings = append(result.Warnings, CodexSessionImportMessage{
				Index:   entry.Index,
				Name:    accountName,
				Message: message,
			})
			continue
		}
		markCodexIdentitySeen(seenIdentity, item.IdentityKeys, entry.Index, item.UserID)

		existing, matchedKey := index.Find(item.IdentityKeys, item.UserID)
		if existing != nil && updateExisting {
			if strings.HasPrefix(matchedKey, "account:") && item.UserID != "" &&
				codexCredentialString(existing.Credentials, "chatgpt_user_id") == "" {
				result.Warnings = append(result.Warnings, CodexSessionImportMessage{
					Index:   entry.Index,
					Name:    accountName,
					Message: "已有账号未记录 chatgpt_user_id，已按共享的 chatgpt_account_id 匹配并回填，请确认两者属于同一用户",
				})
			}
			preserveExistingRefresh := item.RefreshToken == "" &&
				codexCredentialString(existing.Credentials, "refresh_token") != ""
			if preserveExistingRefresh {
				result.Warnings = append(result.Warnings, CodexSessionImportMessage{
					Index:   entry.Index,
					Name:    accountName,
					Message: "已有账号包含 refresh_token，本次 accessToken-only 导入已保留自动续期凭据",
				})
				effectiveExpiresAt = nil
				autoPauseOnExpired = nil
			}
			mergedCredentials := mergeCodexImportCredentials(existing.Credentials, credentials, item)
			mergedExtra := mergeCodexImportMap(existing.Extra, extra)
			updateInput := &service.UpdateAccountInput{
				Name:               updateName,
				Credentials:        mergedCredentials,
				Extra:              mergedExtra,
				Concurrency:        req.Concurrency,
				Priority:           updatePriority,
				RateMultiplier:     req.RateMultiplier,
				LoadFactor:         req.LoadFactor,
				ExpiresAt:          effectiveExpiresAt,
				AutoPauseOnExpired: autoPauseOnExpired,
			}
			if updateProxyID != nil {
				updateInput.ProxyID = updateProxyID
			}
			if len(req.GroupIDs) > 0 {
				groupIDs := append([]int64(nil), req.GroupIDs...)
				updateInput.GroupIDs = &groupIDs
				updateInput.SkipMixedChannelCheck = skipMixedChannelCheck
			}
			updated, updateErr := h.adminService.UpdateAccount(ctx, existing.ID, updateInput)
			if updateErr != nil {
				result.Failed++
				result.Items = append(result.Items, CodexSessionImportItem{
					Index:   entry.Index,
					Name:    accountName,
					Action:  "failed",
					Message: updateErr.Error(),
				})
				result.Errors = append(result.Errors, CodexSessionImportMessage{
					Index:   entry.Index,
					Name:    accountName,
					Message: updateErr.Error(),
				})
				continue
			}
			if h.tokenCacheInvalidator != nil && updated != nil {
				_ = h.tokenCacheInvalidator.InvalidateToken(ctx, updated)
			}
			result.Updated++
			accountID := existing.ID
			if updated != nil {
				accountID = updated.ID
				index.Add(*updated)
			}
			importItem := CodexSessionImportItem{
				Index:     entry.Index,
				Name:      accountName,
				Action:    "updated",
				AccountID: accountID,
			}
			if syncModels {
				h.applyCodexImportModelSync(ctx, &result, &importItem)
			}
			result.Items = append(result.Items, importItem)
			continue
		}

		account, createErr := h.adminService.CreateAccount(ctx, &service.CreateAccountInput{
			Name:                  accountName,
			Notes:                 req.Notes,
			Platform:              service.PlatformOpenAI,
			Type:                  service.AccountTypeOAuth,
			Credentials:           credentials,
			Extra:                 extra,
			ProxyID:               createProxyID,
			Concurrency:           concurrency,
			Priority:              createPriority,
			RateMultiplier:        req.RateMultiplier,
			LoadFactor:            req.LoadFactor,
			Schedulable:           req.Schedulable,
			GroupIDs:              req.GroupIDs,
			ExpiresAt:             effectiveExpiresAt,
			AutoPauseOnExpired:    autoPauseOnExpired,
			SkipDefaultGroupBind:  skipDefaultGroupBind,
			SkipMixedChannelCheck: skipMixedChannelCheck,
		})
		if createErr != nil {
			result.Failed++
			result.Items = append(result.Items, CodexSessionImportItem{
				Index:   entry.Index,
				Name:    accountName,
				Action:  "failed",
				Message: createErr.Error(),
			})
			result.Errors = append(result.Errors, CodexSessionImportMessage{
				Index:   entry.Index,
				Name:    accountName,
				Message: createErr.Error(),
			})
			continue
		}
		if account != nil {
			index.Add(*account)
		}
		result.Created++
		accountID := int64(0)
		if account != nil {
			accountID = account.ID
		}
		importItem := CodexSessionImportItem{
			Index:     entry.Index,
			Name:      accountName,
			Action:    "created",
			AccountID: accountID,
		}
		if syncModels && accountID > 0 {
			h.applyCodexImportModelSync(ctx, &result, &importItem)
		}
		result.Items = append(result.Items, importItem)
	}

	return result, nil
}

// applyCodexImportModelSync 在账号入库后同步上游模型；失败只记录到 item 和 warnings，不回滚已导入账号。
func (h *AccountHandler) applyCodexImportModelSync(ctx context.Context, result *CodexSessionImportResult, item *CodexSessionImportItem) {
	count, err := h.syncCodexImportModels(ctx, item.AccountID)
	if err != nil {
		item.ModelSyncError = "同步上游模型失败：" + err.Error()
		result.Warnings = append(result.Warnings, CodexSessionImportMessage{
			Index:   item.Index,
			Name:    item.Name,
			Message: item.ModelSyncError + "，账号已导入，可在编辑账号中重试",
		})
		return
	}
	item.SyncedModelsCount = &count
}

// syncCodexImportModels 复用 sync-upstream 逻辑（走账号已绑定的代理），把上游模型写成 {m: m} 的 model_mapping。
func (h *AccountHandler) syncCodexImportModels(ctx context.Context, accountID int64) (int, error) {
	syncFn := h.codexImportModelSync
	if syncFn == nil {
		if h.accountTestService == nil {
			return 0, errors.New("模型同步服务未配置")
		}
		syncFn = h.accountTestService.SyncUpstreamModelCatalog
	}
	// 重新读取以带出 Proxy，否则同步请求不会走刚绑定的代理。
	account, err := h.adminService.GetAccount(ctx, accountID)
	if err != nil || account == nil {
		return 0, errors.New("读取已导入账号失败")
	}
	syncCtx, cancel := context.WithTimeout(ctx, codexImportModelSyncTimeout)
	catalog, err := syncFn(syncCtx, account)
	cancel()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, fmt.Errorf("上游请求超时（%s）", codexImportModelSyncTimeout)
		}
		var syncErr *service.UpstreamModelSyncError
		if errors.As(err, &syncErr) {
			return 0, errors.New(syncErr.SafeMessage())
		}
		return 0, errors.New("上游请求失败")
	}
	if catalog == nil || len(catalog.Models) == 0 {
		return 0, errors.New("上游未返回任何模型")
	}
	mapping := make(map[string]any, len(catalog.Models))
	for _, model := range catalog.Models {
		mapping[model] = model
	}
	// 同步过程可能刷新 token，写回前再读一次最新凭据。
	latest, err := h.adminService.GetAccount(ctx, accountID)
	if err != nil || latest == nil {
		return 0, errors.New("读取已导入账号失败")
	}
	credentials := mergeCodexImportMap(latest.Credentials, map[string]any{"model_mapping": mapping})
	if _, err := h.adminService.UpdateAccount(ctx, accountID, &service.UpdateAccountInput{Credentials: credentials}); err != nil {
		return 0, fmt.Errorf("写入模型列表失败：%w", err)
	}
	return len(mapping), nil
}

func (h *AccountHandler) resolveCodexImportProxyURL(ctx context.Context, proxyID *int64) string {
	if proxyID == nil || *proxyID <= 0 || h.adminService == nil {
		return ""
	}
	proxy, err := h.adminService.GetProxy(ctx, *proxyID)
	if err != nil || proxy == nil {
		return ""
	}
	return proxy.URL()
}

// refreshCodexImportItemIfPossible 在导入仅含 refresh_token 或 access_token 已过期时，尝试用
// refresh_token 换取最新凭据；刷新失败不阻断导入，保留 refresh_token 并记录提示。
func (h *AccountHandler) refreshCodexImportItemIfPossible(ctx context.Context, proxyURL string, item *codexImportAccount, index int) {
	if item == nil || strings.TrimSpace(item.RefreshToken) == "" {
		return
	}
	refreshFn := h.codexImportTokenRefresh
	if refreshFn == nil && h.openaiOAuthService != nil {
		refreshFn = h.openaiOAuthService.RefreshTokenWithClientID
	}
	clientID := strings.TrimSpace(item.ClientID)
	if clientID == "" {
		clientID = openai.ClientID
	}
	if refreshFn == nil {
		if item.AccessToken == "" && item.TokenExpiresAt == nil {
			expiredAt := time.Now().UTC().Add(-time.Minute)
			item.TokenExpiresAt = &expiredAt
			item.Credentials["expires_at"] = expiredAt.Format(time.RFC3339)
		}
		return
	}

	refreshCtx, cancel := context.WithTimeout(ctx, codexImportTokenRefreshTimeout)
	tokenInfo, err := refreshFn(refreshCtx, item.RefreshToken, proxyURL, clientID)
	cancel()
	if err != nil || tokenInfo == nil || strings.TrimSpace(tokenInfo.AccessToken) == "" {
		reason := "上游未返回有效 access_token"
		if err != nil {
			reason = err.Error()
		}
		item.WarningTexts = append(item.WarningTexts, fmt.Sprintf("access_token 缺失或已过期，导入时自动刷新失败（%s），已保留 refresh_token，可在配置代理后手动刷新", reason))
		if item.TokenExpiresAt == nil {
			expiredAt := time.Now().UTC().Add(-time.Minute)
			item.TokenExpiresAt = &expiredAt
			item.Credentials["expires_at"] = expiredAt.Format(time.RFC3339)
		}
		return
	}

	item.AccessToken = strings.TrimSpace(tokenInfo.AccessToken)
	item.AccessTokenExpired = false
	item.Credentials["access_token"] = item.AccessToken
	if rt := strings.TrimSpace(tokenInfo.RefreshToken); rt != "" {
		item.RefreshToken = rt
		item.Credentials["refresh_token"] = rt
	}
	if cid := strings.TrimSpace(tokenInfo.ClientID); cid != "" {
		item.ClientID = cid
		item.Credentials["client_id"] = cid
	}
	if idToken := strings.TrimSpace(tokenInfo.IDToken); idToken != "" {
		item.IDToken = idToken
		item.Credentials["id_token"] = idToken
		_ = enrichCodexImportAccountFromJWT(item, idToken, false, time.Now().UTC())
	}
	_ = enrichCodexImportAccountFromJWT(item, item.AccessToken, false, time.Now().UTC())
	if tokenInfo.ExpiresAt > 0 {
		expiresAt := time.Unix(tokenInfo.ExpiresAt, 0).UTC()
		item.TokenExpiresAt = &expiresAt
		item.Credentials["expires_at"] = expiresAt.Format(time.RFC3339)
	}
	if item.Email == "" && strings.TrimSpace(tokenInfo.Email) != "" {
		item.Email = strings.TrimSpace(tokenInfo.Email)
	}
	if item.AccountID == "" && strings.TrimSpace(tokenInfo.ChatGPTAccountID) != "" {
		item.AccountID = strings.TrimSpace(tokenInfo.ChatGPTAccountID)
	}
	if item.UserID == "" && strings.TrimSpace(tokenInfo.ChatGPTUserID) != "" {
		item.UserID = strings.TrimSpace(tokenInfo.ChatGPTUserID)
	}
	if item.PlanType == "" && strings.TrimSpace(tokenInfo.PlanType) != "" {
		item.PlanType = strings.TrimSpace(tokenInfo.PlanType)
	}
	if item.Organization == "" && strings.TrimSpace(tokenInfo.OrganizationID) != "" {
		item.Organization = strings.TrimSpace(tokenInfo.OrganizationID)
	}
	setCodexCredentialIfNotEmpty(item.Credentials, "email", item.Email)
	setCodexCredentialIfNotEmpty(item.Credentials, "chatgpt_account_id", item.AccountID)
	setCodexCredentialIfNotEmpty(item.Credentials, "chatgpt_user_id", item.UserID)
	setCodexCredentialIfNotEmpty(item.Credentials, "organization_id", item.Organization)
	setCodexCredentialIfNotEmpty(item.Credentials, "plan_type", item.PlanType)
	item.Extra["access_token_sha256"] = codexTokenFingerprint(item.AccessToken)
	item.IdentityKeys = buildCodexImportIdentityKeys(item.AccountID, item.UserID, item.Email, item.AccessToken, item.RefreshToken)
	item.Name = buildCodexImportAccountName(item, index)
}

func parseCodexSessionImportEntries(req CodexSessionImportRequest) ([]codexImportEntry, error) {
	contents := make([]string, 0, 1+len(req.Contents))
	if strings.TrimSpace(req.Content) != "" {
		contents = append(contents, req.Content)
	}
	for _, content := range req.Contents {
		if strings.TrimSpace(content) != "" {
			contents = append(contents, content)
		}
	}

	var entries []codexImportEntry
	for _, content := range contents {
		values, err := parseCodexSessionImportContent(content)
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			entries = append(entries, codexImportEntry{
				Index: len(entries) + 1,
				Value: value,
			})
		}
	}
	return entries, nil
}

func trimCodexImportContent(content string) string {
	trimmed := strings.TrimSpace(content)
	trimmed = strings.TrimPrefix(trimmed, "\ufeff")
	return strings.TrimSpace(trimmed)
}

func parseCodexSessionImportContent(content string) ([]any, error) {
	trimmed := trimCodexImportContent(content)
	if trimmed == "" {
		return nil, nil
	}

	if looksLikeJSON(trimmed) {
		values, err := decodeCodexJSONStream(trimmed)
		if err != nil {
			if strings.Contains(trimmed, "\n") {
				if lineValues, lineErr := parseCodexSessionImportLines(trimmed); lineErr == nil {
					return lineValues, nil
				}
			}
			return nil, fmt.Errorf("JSON 解析失败: %w", err)
		}
		return flattenCodexImportValues(values), nil
	}

	return parseCodexSessionImportLines(trimmed)
}

func parseCodexSessionImportLines(content string) ([]any, error) {
	values := make([]any, 0)
	for _, line := range strings.Split(content, "\n") {
		line = trimCodexImportContent(line)
		if line == "" {
			continue
		}
		if looksLikeJSON(line) {
			lineValues, err := decodeCodexJSONStream(line)
			if err != nil {
				return nil, fmt.Errorf("第 %d 行 JSON 解析失败: %w", len(values)+1, err)
			}
			values = append(values, flattenCodexImportValues(lineValues)...)
			continue
		}
		values = append(values, line)
	}
	return values, nil
}

func decodeCodexJSONStream(content string) ([]any, error) {
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	values := make([]any, 0, 1)
	for {
		var value any
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return nil, errors.New("空 JSON 内容")
	}
	return values, nil
}

func hasDirectCodexCredentialFields(obj map[string]any) bool {
	directKeys := []string{
		"access_token", "accessToken", "token",
		"refresh_token", "refreshToken", "rt",
		"id_token", "idToken",
		"tokens", "credentials",
		"agent_identity", "agentIdentity",
		"auth_mode", "authMode",
	}
	for _, key := range directKeys {
		if value, ok := obj[key]; ok && value != nil {
			return true
		}
	}
	return false
}

// unwrapCodexImportContainer 兼容 sub2api 导出格式（{accounts: [...]}、{data: {accounts: [...]}}）
// 及常见列表包装（{items: [...]}），仅在对象自身不含直接凭据字段时展开。
func unwrapCodexImportContainer(obj map[string]any) ([]any, bool) {
	if hasDirectCodexCredentialFields(obj) {
		return nil, false
	}
	for _, key := range []string{"accounts", "items"} {
		if raw, ok := obj[key]; ok {
			if arr, ok := raw.([]any); ok {
				return arr, true
			}
		}
	}
	if dataRaw, ok := obj["data"]; ok {
		if arr, ok := dataRaw.([]any); ok {
			return arr, true
		}
		if dataObj, ok := dataRaw.(map[string]any); ok {
			if accountsRaw, ok := dataObj["accounts"]; ok {
				if arr, ok := accountsRaw.([]any); ok {
					return arr, true
				}
			}
		}
	}
	return nil, false
}

func flattenCodexImportValues(values []any) []any {
	out := make([]any, 0, len(values))
	var appendValue func(any)
	appendValue = func(value any) {
		if arr, ok := value.([]any); ok {
			for _, item := range arr {
				appendValue(item)
			}
			return
		}
		if obj, ok := value.(map[string]any); ok {
			if unwrapped, ok := unwrapCodexImportContainer(obj); ok {
				for _, item := range unwrapped {
					appendValue(item)
				}
				return
			}
		}
		out = append(out, value)
	}
	for _, value := range values {
		appendValue(value)
	}
	return out
}

func normalizeCodexImportEntry(entry codexImportEntry) (*codexImportAccount, error) {
	now := time.Now().UTC()
	item := &codexImportAccount{
		Credentials: map[string]any{},
		Extra: map[string]any{
			"import_source": "codex_session",
			"imported_at":   now.Format(time.RFC3339),
		},
	}

	switch raw := entry.Value.(type) {
	case string:
		item.AccessToken = strings.TrimSpace(raw)
	case map[string]any:
		if platform := firstCodexString(raw, []string{"platform"}); platform != "" {
			lowerPlatform := strings.ToLower(platform)
			if lowerPlatform != service.PlatformOpenAI && lowerPlatform != "codex" {
				return nil, fmt.Errorf("不支持的非 OpenAI/Codex 账号平台: %s", platform)
			}
		}
		if accountType := firstCodexString(raw, []string{"type"}); accountType != "" {
			switch strings.ToLower(accountType) {
			case service.AccountTypeAPIKey, "api_key", service.AccountTypeUpstream, service.AccountTypeSetupToken, "setup_token":
				return nil, fmt.Errorf("不支持的非 OAuth 账号类型: %s", accountType)
			}
		}
		agentIdentity, ok := firstCodexMap(raw, []string{"agent_identity"}, []string{"agentIdentity"})
		authMode := firstCodexString(raw,
			[]string{"auth_mode"},
			[]string{"authMode"},
			[]string{"credentials", "auth_mode"},
			[]string{"credentials", "authMode"},
		)
		if ok || strings.EqualFold(authMode, service.OpenAIAuthModeAgentIdentity) {
			if !ok {
				if credMap, hasCred := firstCodexMap(raw, []string{"credentials"}); hasCred &&
					strings.EqualFold(firstCodexString(credMap, []string{"auth_mode"}, []string{"authMode"}), service.OpenAIAuthModeAgentIdentity) {
					agentIdentity = credMap
				} else {
					agentIdentity = raw
				}
			}
			item.IsAgentIdentity = true
			item.AgentRuntimeID = firstCodexString(agentIdentity, []string{"agent_runtime_id"}, []string{"agentRuntimeId"})
			item.AgentPrivateKey = firstCodexString(agentIdentity, []string{"agent_private_key"}, []string{"agentPrivateKey"})
			item.AgentTaskID = firstCodexString(agentIdentity, []string{"task_id"}, []string{"taskId"})
			item.AccountID = firstCodexString(agentIdentity, []string{"chatgpt_account_id"}, []string{"chatgptAccountId"}, []string{"account_id"}, []string{"accountId"})
			item.UserID = firstCodexString(agentIdentity, []string{"chatgpt_user_id"}, []string{"chatgptUserId"})
			item.Email = firstCodexString(agentIdentity, []string{"email"})
			item.PlanType = firstCodexString(agentIdentity, []string{"plan_type"}, []string{"planType"})
			item.AgentFedRAMP = firstCodexBool(agentIdentity, []string{"chatgpt_account_is_fedramp"}, []string{"chatgptAccountIsFedramp"})
			item.ParsedName = firstCodexString(raw, []string{"name"}, []string{"user", "name"}, []string{"account", "name"}, []string{"account_name"}, []string{"accountName"})
			if item.AgentRuntimeID == "" || item.AgentPrivateKey == "" || item.AccountID == "" || item.UserID == "" {
				return nil, errors.New("agent identity 缺少必要字段")
			}
			if err := service.ValidateOpenAIAgentIdentityPrivateKey(item.AgentPrivateKey); err != nil {
				return nil, errors.New("agent identity private key 格式无效")
			}
			item.Credentials["auth_mode"] = service.OpenAIAuthModeAgentIdentity
			item.Credentials["agent_runtime_id"] = item.AgentRuntimeID
			item.Credentials["agent_private_key"] = item.AgentPrivateKey
			item.Credentials["chatgpt_account_id"] = item.AccountID
			item.Credentials["chatgpt_user_id"] = item.UserID
			item.Credentials["chatgpt_account_is_fedramp"] = item.AgentFedRAMP
			setCodexCredentialIfNotEmpty(item.Credentials, "task_id", item.AgentTaskID)
			setCodexCredentialIfNotEmpty(item.Credentials, "email", item.Email)
			setCodexCredentialIfNotEmpty(item.Credentials, "plan_type", item.PlanType)
			if item.AgentTaskID == "" {
				item.WarningTexts = append(item.WarningTexts, "未包含 task_id，首次请求会使用现有 runtime 注册新 task")
			}
			item.IdentityKeys = buildCodexAgentIdentityKeys(item.AccountID)
			item.Name = buildCodexImportAccountName(item, entry.Index)
			return item, nil
		}
		item.AccessToken = firstCodexString(raw,
			[]string{"tokens", "access_token"},
			[]string{"tokens", "accessToken"},
			[]string{"credentials", "access_token"},
			[]string{"credentials", "accessToken"},
			[]string{"auth", "access_token"},
			[]string{"auth", "accessToken"},
			[]string{"session", "access_token"},
			[]string{"session", "accessToken"},
			[]string{"access_token"},
			[]string{"accessToken"},
			[]string{"token"},
		)
		item.RefreshToken = firstCodexString(raw,
			[]string{"tokens", "refresh_token"},
			[]string{"tokens", "refreshToken"},
			[]string{"tokens", "rt"},
			[]string{"credentials", "refresh_token"},
			[]string{"credentials", "refreshToken"},
			[]string{"credentials", "rt"},
			[]string{"auth", "refresh_token"},
			[]string{"auth", "refreshToken"},
			[]string{"session", "refresh_token"},
			[]string{"session", "refreshToken"},
			[]string{"refresh_token"},
			[]string{"refreshToken"},
			[]string{"rt"},
		)
		item.IDToken = firstCodexString(raw,
			[]string{"tokens", "id_token"},
			[]string{"tokens", "idToken"},
			[]string{"credentials", "id_token"},
			[]string{"credentials", "idToken"},
			[]string{"auth", "id_token"},
			[]string{"auth", "idToken"},
			[]string{"session", "id_token"},
			[]string{"session", "idToken"},
			[]string{"id_token"},
			[]string{"idToken"},
		)
		item.ClientID = firstCodexString(raw,
			[]string{"tokens", "client_id"},
			[]string{"tokens", "clientId"},
			[]string{"credentials", "client_id"},
			[]string{"credentials", "clientId"},
			[]string{"client_id"},
			[]string{"clientId"},
		)
		item.Email = firstCodexString(raw,
			[]string{"email"},
			[]string{"user", "email"},
			[]string{"account", "email"},
			[]string{"tokens", "email"},
			[]string{"credentials", "email"},
			[]string{"auth", "email"},
		)
		item.AccountID = firstCodexString(raw,
			[]string{"chatgpt_account_id"},
			[]string{"chatgptAccountId"},
			[]string{"account_id"},
			[]string{"accountId"},
			[]string{"tokens", "chatgpt_account_id"},
			[]string{"tokens", "chatgptAccountId"},
			[]string{"tokens", "account_id"},
			[]string{"tokens", "accountId"},
			[]string{"credentials", "chatgpt_account_id"},
			[]string{"credentials", "chatgptAccountId"},
			[]string{"credentials", "account_id"},
			[]string{"credentials", "accountId"},
			[]string{"account", "id"},
			[]string{"account", "account_id"},
			[]string{"account", "chatgpt_account_id"},
		)
		item.UserID = firstCodexString(raw,
			[]string{"chatgpt_user_id"},
			[]string{"chatgptUserId"},
			[]string{"user_id"},
			[]string{"userId"},
			[]string{"user", "id"},
			[]string{"tokens", "chatgpt_user_id"},
			[]string{"tokens", "chatgptUserId"},
			[]string{"tokens", "user_id"},
			[]string{"tokens", "userId"},
			[]string{"credentials", "chatgpt_user_id"},
			[]string{"credentials", "chatgptUserId"},
			[]string{"credentials", "user_id"},
			[]string{"credentials", "userId"},
		)
		item.PlanType = firstCodexString(raw,
			[]string{"plan_type"},
			[]string{"planType"},
			[]string{"account", "plan_type"},
			[]string{"account", "planType"},
			[]string{"tokens", "plan_type"},
			[]string{"tokens", "planType"},
			[]string{"credentials", "plan_type"},
			[]string{"credentials", "planType"},
		)
		item.Organization = firstCodexString(raw,
			[]string{"organization_id"},
			[]string{"organizationId"},
			[]string{"org_id"},
			[]string{"orgId"},
			[]string{"tokens", "organization_id"},
			[]string{"tokens", "organizationId"},
			[]string{"credentials", "organization_id"},
			[]string{"credentials", "organizationId"},
		)
		item.ParsedName = firstCodexString(raw,
			[]string{"name"},
			[]string{"user", "name"},
			[]string{"account", "name"},
			[]string{"account_name"},
			[]string{"accountName"},
		)
		authProvider := firstCodexString(raw, []string{"auth_provider"}, []string{"authProvider"})
		if authProvider != "" {
			item.Extra["auth_provider"] = authProvider
		}
		if sessionToken := firstCodexString(raw, []string{"session_token"}, []string{"sessionToken"}); sessionToken != "" {
			item.Extra["session_token_present"] = true
			item.WarningTexts = append(item.WarningTexts, "sessionToken 已忽略，不会作为 OAuth refresh_token 存储")
		}
		if sessionExpiresAt, ok := codexTimeAt(raw, []string{"expires"}); ok {
			item.Extra["session_expires_at"] = sessionExpiresAt.Format(time.RFC3339)
		}
		if tokenExpiresAt, ok := firstCodexTime(raw,
			[]string{"tokens", "expires_at"},
			[]string{"tokens", "expiresAt"},
			[]string{"tokens", "expired"},
			[]string{"credentials", "expires_at"},
			[]string{"credentials", "expiresAt"},
			[]string{"credentials", "expired"},
			[]string{"expires_at"},
			[]string{"expiresAt"},
			[]string{"expired"},
		); ok {
			if tokenExpiresAt.Unix() <= now.Unix()-codexImportClockSkewSeconds {
				if item.RefreshToken == "" {
					return nil, fmt.Errorf("access_token 已过期: %s", tokenExpiresAt.Format(time.RFC3339))
				}
				item.AccessTokenExpired = true
			}
			item.TokenExpiresAt = &tokenExpiresAt
			item.Credentials["expires_at"] = tokenExpiresAt.Format(time.RFC3339)
		}
		copyCodexExtraString(raw, item.Extra, "user_image", []string{"user", "image"})
		copyCodexExtraString(raw, item.Extra, "user_picture", []string{"user", "picture"})
		copyCodexExtraString(raw, item.Extra, "account_structure", []string{"account", "structure"})
		copyCodexExtraString(raw, item.Extra, "account_residency_region", []string{"account", "residencyRegion"})
		copyCodexExtraString(raw, item.Extra, "compute_residency", []string{"account", "computeResidency"})
	default:
		return nil, fmt.Errorf("第 %d 条格式不支持", entry.Index)
	}

	if item.IsAgentIdentity {
		return item, nil
	}
	if item.AccessToken == "" && item.RefreshToken == "" {
		return nil, errors.New("缺少 accessToken/access_token 或 refresh_token")
	}
	if item.AccessToken != "" {
		item.Credentials["access_token"] = item.AccessToken
	}
	if item.RefreshToken != "" {
		item.Credentials["refresh_token"] = item.RefreshToken
		clientID := item.ClientID
		if clientID == "" {
			clientID = openai.ClientID
		}
		item.Credentials["client_id"] = clientID
	}
	if item.IDToken != "" {
		item.Credentials["id_token"] = item.IDToken
		_ = enrichCodexImportAccountFromJWT(item, item.IDToken, false, now)
	}
	if item.AccessToken != "" {
		if err := enrichCodexImportAccountFromJWT(item, item.AccessToken, true, now); err != nil {
			return nil, err
		}
		if _, ok := item.Credentials["expires_at"]; !ok {
			item.WarningTexts = append(item.WarningTexts, "无法从 accessToken 解析过期时间，导入后需自行确认令牌有效性")
		}
	}
	if item.RefreshToken == "" {
		item.WarningTexts = append(item.WarningTexts, "未包含 refresh_token，accessToken 过期后无法自动续期")
	}

	setCodexCredentialIfNotEmpty(item.Credentials, "email", item.Email)
	setCodexCredentialIfNotEmpty(item.Credentials, "chatgpt_account_id", item.AccountID)
	setCodexCredentialIfNotEmpty(item.Credentials, "chatgpt_user_id", item.UserID)
	setCodexCredentialIfNotEmpty(item.Credentials, "organization_id", item.Organization)
	setCodexCredentialIfNotEmpty(item.Credentials, "plan_type", item.PlanType)

	if item.AccessToken != "" {
		fingerprint := codexTokenFingerprint(item.AccessToken)
		item.Extra["access_token_sha256"] = fingerprint
	}
	item.IdentityKeys = buildCodexImportIdentityKeys(item.AccountID, item.UserID, item.Email, item.AccessToken, item.RefreshToken)
	item.Name = buildCodexImportAccountName(item, entry.Index)

	return item, nil
}

func enrichCodexImportAccountFromJWT(item *codexImportAccount, token string, validateExpiry bool, now time.Time) error {
	claims, err := decodeCodexJWTClaims(token)
	if err != nil {
		if validateExpiry {
			item.WarningTexts = append(item.WarningTexts, "accessToken 不是可解析 JWT，无法校验过期时间和账号身份")
		}
		return nil
	}
	if validateExpiry && claims.Exp > 0 {
		if now.Unix() > claims.Exp+codexImportClockSkewSeconds {
			if item.RefreshToken == "" {
				return fmt.Errorf("access_token 已过期: %s", time.Unix(claims.Exp, 0).UTC().Format(time.RFC3339))
			}
			item.AccessTokenExpired = true
		}
		expiresAt := time.Unix(claims.Exp, 0).UTC()
		item.TokenExpiresAt = &expiresAt
		item.Credentials["expires_at"] = expiresAt.Format(time.RFC3339)
	}
	if item.ParsedName == "" {
		if name := strings.TrimSpace(claims.Name); name != "" {
			item.ParsedName = name
		} else if claims.OpenAIProfile != nil && strings.TrimSpace(claims.OpenAIProfile.Name) != "" {
			item.ParsedName = strings.TrimSpace(claims.OpenAIProfile.Name)
		}
	}
	if item.Email == "" {
		if email := strings.TrimSpace(claims.Email); email != "" {
			item.Email = email
		} else if claims.OpenAIProfile != nil && strings.TrimSpace(claims.OpenAIProfile.Email) != "" {
			item.Email = strings.TrimSpace(claims.OpenAIProfile.Email)
		}
	}
	if claims.OpenAIAuth == nil {
		if item.UserID == "" {
			item.UserID = strings.TrimSpace(claims.Sub)
		}
		return nil
	}
	if item.AccountID == "" {
		item.AccountID = strings.TrimSpace(claims.OpenAIAuth.ChatGPTAccountID)
	}
	if item.UserID == "" {
		item.UserID = strings.TrimSpace(claims.OpenAIAuth.ChatGPTUserID)
	}
	if item.UserID == "" {
		item.UserID = strings.TrimSpace(claims.OpenAIAuth.UserID)
	}
	if item.PlanType == "" {
		item.PlanType = strings.TrimSpace(claims.OpenAIAuth.ChatGPTPlanType)
	}
	if item.Organization == "" {
		item.Organization = strings.TrimSpace(claims.OpenAIAuth.POID)
	}
	if item.Organization == "" {
		for _, org := range claims.OpenAIAuth.Organizations {
			if org.IsDefault {
				item.Organization = org.ID
				break
			}
		}
	}
	if item.Organization == "" && len(claims.OpenAIAuth.Organizations) > 0 {
		item.Organization = claims.OpenAIAuth.Organizations[0].ID
	}
	if item.UserID == "" {
		item.UserID = strings.TrimSpace(claims.Sub)
	}
	return nil
}

func decodeCodexJWTClaims(token string) (*codexJWTClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid JWT format")
	}
	payload, err := decodeCodexJWTSegment(parts[1])
	if err != nil {
		return nil, err
	}
	var claims codexJWTClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return &claims, nil
}

func decodeCodexJWTSegment(segment string) ([]byte, error) {
	if decoded, err := base64.RawURLEncoding.DecodeString(segment); err == nil {
		return decoded, nil
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(segment); err == nil {
		return decoded, nil
	}
	padded := segment
	if rem := len(padded) % 4; rem > 0 {
		padded += strings.Repeat("=", 4-rem)
	}
	if decoded, err := base64.URLEncoding.DecodeString(padded); err == nil {
		return decoded, nil
	}
	return base64.StdEncoding.DecodeString(padded)
}

func buildCodexImportAccountName(item *codexImportAccount, index int) string {
	for _, candidate := range []string{item.Email, item.ParsedName, item.AccountID, item.UserID} {
		candidate = strings.TrimSpace(candidate)
		if candidate != "" {
			return candidate
		}
	}
	return fmt.Sprintf("Codex 导入账号 %d", index)
}

func buildCodexItemOverrideMap(overrides []CodexSessionImportItemOverride, total int) (map[int]CodexSessionImportItemOverride, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	result := make(map[int]CodexSessionImportItemOverride, len(overrides))
	for _, item := range overrides {
		if item.Index < 1 || item.Index > total {
			return nil, fmt.Errorf("item_overrides index %d out of range [1, %d]", item.Index, total)
		}
		if _, exists := result[item.Index]; exists {
			return nil, fmt.Errorf("duplicate item_overrides index: %d", item.Index)
		}
		if item.Priority != nil && *item.Priority < 0 {
			return nil, fmt.Errorf("item_overrides[%d].priority must be >= 0", item.Index)
		}
		if item.ProxyID.Set && item.ProxyID.Value != nil && *item.ProxyID.Value < 0 {
			return nil, fmt.Errorf("item_overrides[%d].proxy_id must be >= 0", item.Index)
		}
		result[item.Index] = item
	}
	return result, nil
}

func resolveCodexItemProxy(reqProxyID *int64, override CodexSessionImportItemOverride, hasOverride bool) (createProxyID *int64, updateProxyID *int64) {
	if hasOverride && override.ProxyID.Set {
		if override.ProxyID.Value == nil || *override.ProxyID.Value <= 0 {
			zero := int64(0)
			return nil, &zero
		}
		id := *override.ProxyID.Value
		return &id, &id
	}
	if reqProxyID == nil {
		return nil, nil
	}
	if *reqProxyID <= 0 {
		zero := int64(0)
		return nil, &zero
	}
	id := *reqProxyID
	return &id, &id
}

func resolveCodexItemPriority(defaultCreate int, defaultUpdate *int, override CodexSessionImportItemOverride, hasOverride bool) (createPriority int, updatePriority *int) {
	if hasOverride && override.Priority != nil {
		p := *override.Priority
		return p, &p
	}
	return defaultCreate, defaultUpdate
}

func resolveCodexItemName(base string, item *codexImportAccount, index, total int, override CodexSessionImportItemOverride, hasOverride bool) (accountName string, updateName string) {
	if hasOverride && override.Name != nil {
		if trimmed := strings.TrimSpace(*override.Name); trimmed != "" {
			return trimmed, trimmed
		}
	}
	return buildCodexCreateAccountName(base, item, index, total), ""
}

func buildCodexCreateAccountName(base string, item *codexImportAccount, index, total int) string {
	base = strings.TrimSpace(base)
	if base == "" {
		if item == nil {
			return fmt.Sprintf("Codex 导入账号 %d", index)
		}
		return item.Name
	}
	if total > 1 {
		return fmt.Sprintf("%s #%d", base, index)
	}
	return base
}

func resolveCodexImportExpiry(req CodexSessionImportRequest, item *codexImportAccount) (*int64, *time.Time, *bool, []string, error) {
	if item == nil {
		return nil, nil, nil, nil, errors.New("导入项为空")
	}
	// Agent Identity has no OAuth access-token lifetime. Its runtime/task
	// lifecycle is handled by the upstream task recovery path, so it must not
	// be rejected or auto-paused by the OAuth import expiry policy.
	if item.IsAgentIdentity {
		return nil, nil, nil, nil, nil
	}

	var requestExpiresAt *time.Time
	if req.ExpiresAt != nil && *req.ExpiresAt > 0 {
		t := time.Unix(*req.ExpiresAt, 0).UTC()
		requestExpiresAt = &t
	}

	var accountExpiresAt *time.Time
	var credentialExpiresAt *time.Time
	warnings := make([]string, 0, 2)
	if item.RefreshToken == "" {
		if item.TokenExpiresAt != nil {
			tokenExpiresAt := item.TokenExpiresAt.UTC()
			accountExpiresAt = &tokenExpiresAt
			credentialExpiresAt = &tokenExpiresAt
		}
		if requestExpiresAt != nil {
			accountExpiresAt = earlierCodexTime(accountExpiresAt, requestExpiresAt)
			credentialExpiresAt = earlierCodexTime(credentialExpiresAt, requestExpiresAt)
		}
		if accountExpiresAt == nil {
			return nil, nil, nil, nil, errors.New("未包含 refresh_token，且无法解析 accessToken 过期时间；请在第一步设置过期时间后再导入")
		}
		if accountExpiresAt.Unix() <= time.Now().UTC().Unix()-codexImportClockSkewSeconds {
			return nil, nil, nil, nil, fmt.Errorf("过期时间已过期: %s", accountExpiresAt.Format(time.RFC3339))
		}
		warnings = append(warnings, "未包含 refresh_token，已按 accessToken/账号过期时间设置自动停止调度")
		if req.AutoPauseOnExpired != nil && !*req.AutoPauseOnExpired {
			warnings = append(warnings, "未包含 refresh_token，已强制开启过期自动暂停")
		}
		autoPause := true
		expiresAtUnix := accountExpiresAt.Unix()
		return &expiresAtUnix, credentialExpiresAt, &autoPause, warnings, nil
	}

	if requestExpiresAt != nil {
		accountExpiresAt = requestExpiresAt
	}
	if item.TokenExpiresAt != nil {
		tokenExpiresAt := item.TokenExpiresAt.UTC()
		credentialExpiresAt = &tokenExpiresAt
	}
	var expiresAtUnix *int64
	if accountExpiresAt != nil {
		v := accountExpiresAt.Unix()
		expiresAtUnix = &v
	}
	return expiresAtUnix, credentialExpiresAt, req.AutoPauseOnExpired, warnings, nil
}

func earlierCodexTime(current, candidate *time.Time) *time.Time {
	if candidate == nil {
		return current
	}
	if current == nil || candidate.Before(*current) {
		t := candidate.UTC()
		return &t
	}
	t := current.UTC()
	return &t
}

func sanitizeCodexImportCredentialExtras(input map[string]any) map[string]any {
	if len(input) == 0 {
		return nil
	}
	protected := map[string]struct{}{
		"access_token":               {},
		"refresh_token":              {},
		"id_token":                   {},
		"expires_at":                 {},
		"email":                      {},
		"chatgpt_account_id":         {},
		"chatgpt_user_id":            {},
		"organization_id":            {},
		"plan_type":                  {},
		"client_id":                  {},
		"auth_mode":                  {},
		"openai_auth_mode":           {},
		"token_type":                 {},
		"chatgpt_account_is_fedramp": {},
		"agent_runtime_id":           {},
		"agent_private_key":          {},
		"task_id":                    {},
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		normalizedKey := strings.TrimSpace(key)
		if normalizedKey == "" {
			continue
		}
		if _, ok := protected[strings.ToLower(normalizedKey)]; ok {
			continue
		}
		out[normalizedKey] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildCodexImportIdentityKeys 生成导入条目的匹配键。refresh_token 缺失时
// Codex session 只能作为 accessToken-only 凭据使用，此时以 access token
// 指纹作为唯一稳定身份，避免同 workspace 下共享的 account/user 标识误合并。
func buildCodexImportIdentityKeys(accountID, userID, email, accessToken, refreshToken string) []string {
	accessToken = strings.TrimSpace(accessToken)
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" && accessToken != "" {
		return []string{"access:" + codexTokenFingerprint(accessToken)}
	}
	keys := buildCodexStoredIdentityKeys(accountID, userID, email, accessToken)
	if len(keys) == 0 && refreshToken != "" {
		return []string{"refresh:" + codexTokenFingerprint(refreshToken)}
	}
	return keys
}

func buildCodexAgentIdentityKeys(accountID string) []string {
	// Agent Identity credentials belonging to the same ChatGPT account are
	// intentionally merged, while the same user may own multiple accounts.
	// Do not use user/email/runtime as fallback keys here: user_id is shared
	// across Team workspaces and runtime_id changes when a new runtime is
	// registered for the same account.
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil
	}
	return []string{"account:" + accountID}
}

// buildCodexStoredIdentityKeys 生成存量账号索引键，按 workspace/account
// 和 user 组合隔离身份，避免同一用户在不同 workspace 的账号误合并。
func buildCodexStoredIdentityKeys(accountID, userID, email, accessToken string) []string {
	keys := make([]string, 0, 3)
	accountID = strings.TrimSpace(accountID)
	userID = strings.TrimSpace(userID)
	accessToken = strings.TrimSpace(accessToken)
	if accountID != "" && userID != "" {
		keys = append(keys, "account_user:"+codexCompositeIdentityKey(accountID, userID))
	} else if userID != "" {
		keys = append(keys, "user:"+userID)
	}
	if accountID == "" && userID == "" {
		if email = strings.ToLower(strings.TrimSpace(email)); email != "" {
			keys = append(keys, "email:"+email)
		}
	}
	if accessToken != "" {
		keys = append(keys, "access:"+codexTokenFingerprint(accessToken))
	}
	if accountID != "" {
		keys = append(keys, "account:"+accountID)
	}
	return keys
}

func codexCompositeIdentityKey(accountID, userID string) string {
	return fmt.Sprintf("%d:%s%d:%s", len(accountID), accountID, len(userID), userID)
}

func buildCodexAccountIndex(accounts []service.Account) *codexAccountIndex {
	index := &codexAccountIndex{
		accountsByKey:   map[string][]service.Account{},
		keysByAccountID: map[int64]map[string]struct{}{},
	}
	for _, account := range accounts {
		index.Add(account)
	}
	return index
}

func (i *codexAccountIndex) Add(account service.Account) {
	if i == nil {
		return
	}
	if i.accountsByKey == nil {
		i.accountsByKey = map[string][]service.Account{}
	}
	if i.keysByAccountID == nil {
		i.keysByAccountID = map[int64]map[string]struct{}{}
	}
	keys := buildCodexStoredIdentityKeys(
		codexCredentialString(account.Credentials, "chatgpt_account_id"),
		codexCredentialString(account.Credentials, "chatgpt_user_id"),
		codexCredentialString(account.Credentials, "email"),
		codexCredentialString(account.Credentials, "access_token"),
	)
	orderedKeys := make([]string, 0, len(keys)+1)
	accountKeys := make(map[string]struct{}, len(keys)+1)
	for _, key := range keys {
		if _, exists := accountKeys[key]; exists {
			continue
		}
		accountKeys[key] = struct{}{}
		orderedKeys = append(orderedKeys, key)
	}
	if runtimeID := codexCredentialString(account.Credentials, "agent_runtime_id"); runtimeID != "" {
		key := "agent:" + runtimeID
		if _, exists := accountKeys[key]; !exists {
			accountKeys[key] = struct{}{}
			orderedKeys = append(orderedKeys, key)
		}
	}

	previousKeys := i.keysByAccountID[account.ID]
	for key := range previousKeys {
		if _, retained := accountKeys[key]; retained {
			i.accountsByKey[key] = upsertCodexAccount(i.accountsByKey[key], account)
			continue
		}
		i.removeFromKey(key, account.ID)
	}
	for _, key := range orderedKeys {
		if _, retained := previousKeys[key]; retained {
			continue
		}
		i.accountsByKey[key] = append(i.accountsByKey[key], account)
	}

	if len(accountKeys) > 0 {
		i.keysByAccountID[account.ID] = accountKeys
		return
	}
	delete(i.keysByAccountID, account.ID)
}

func (i *codexAccountIndex) removeFromKey(key string, accountID int64) {
	accounts := i.accountsByKey[key]
	kept := accounts[:0]
	for _, account := range accounts {
		if account.ID != accountID {
			kept = append(kept, account)
		}
	}
	if len(kept) == 0 {
		delete(i.accountsByKey, key)
		return
	}
	i.accountsByKey[key] = kept
}

// upsertCodexAccount keeps all candidates for shared keys while replacing an
// existing account in place so ambiguous legacy matches retain their order.
func upsertCodexAccount(accounts []service.Account, account service.Account) []service.Account {
	for idx := range accounts {
		if accounts[idx].ID == account.ID {
			accounts[idx] = account
			return accounts
		}
	}
	return append(accounts, account)
}

// Find 返回第一个通过跨用户校验的候选账号及其命中的匹配键。
func (i *codexAccountIndex) Find(keys []string, userID string) (*service.Account, string) {
	if i == nil {
		return nil, ""
	}
	for _, key := range keys {
		for _, account := range i.accountsByKey[key] {
			if codexIdentityConflicts(key, userID, codexCredentialString(account.Credentials, "chatgpt_user_id")) {
				continue
			}
			return &account, key
		}
	}
	return nil, ""
}

// codexIdentityConflicts 判断 account: 键的命中是否把同一 ChatGPT 团队的两个
// 不同成员误连到一起：双方都携带 user id 且不相等时视为冲突。存量索引侧
// 仍保留 account 键，任一侧缺少 user id 时允许匹配，使含 refresh_token
// 的常规导入和 accessToken-only 账号升级为完整 OAuth 时仍能更新原账号。
func codexIdentityConflicts(key, userID, storedUserID string) bool {
	if !strings.HasPrefix(key, "account:") {
		return false
	}
	userID = strings.TrimSpace(userID)
	storedUserID = strings.TrimSpace(storedUserID)
	return userID != "" && storedUserID != "" && userID != storedUserID
}

type codexSeenIdentity struct {
	index  int
	userID string
}

func firstSeenCodexIdentity(seen map[string]codexSeenIdentity, keys []string, userID string) (int, bool) {
	for _, key := range keys {
		entry, ok := seen[key]
		if !ok {
			continue
		}
		if codexIdentityConflicts(key, userID, entry.userID) {
			continue
		}
		return entry.index, true
	}
	return 0, false
}

func markCodexIdentitySeen(seen map[string]codexSeenIdentity, keys []string, index int, userID string) {
	for _, key := range keys {
		seen[key] = codexSeenIdentity{index: index, userID: userID}
	}
}

func mergeCodexImportMap(existing, incoming map[string]any) map[string]any {
	out := make(map[string]any, len(existing)+len(incoming))
	for k, v := range existing {
		out[k] = v
	}
	for k, v := range incoming {
		out[k] = v
	}
	return out
}

func mergeCodexImportCredentials(existing, incoming map[string]any, item *codexImportAccount) map[string]any {
	out := mergeCodexImportMap(existing, incoming)
	if item == nil {
		return out
	}
	if strings.TrimSpace(item.RefreshToken) == "" {
		if codexCredentialString(existing, "refresh_token") == "" {
			delete(out, "refresh_token")
			delete(out, "client_id")
		} else {
			out["refresh_token"] = existing["refresh_token"]
			if clientID, ok := existing["client_id"]; ok {
				out["client_id"] = clientID
			}
		}
	}
	if strings.TrimSpace(item.IDToken) == "" {
		delete(out, "id_token")
	}
	return out
}

func codexCredentialString(credentials map[string]any, key string) string {
	if credentials == nil {
		return ""
	}
	return codexStringValue(credentials[key])
}

func codexTokenFingerprint(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

func looksLikeJSON(content string) bool {
	if content == "" {
		return false
	}
	switch content[0] {
	case '{', '[':
		return true
	default:
		return false
	}
}

func firstCodexString(obj map[string]any, paths ...[]string) string {
	for _, path := range paths {
		if value, ok := codexPathValue(obj, path); ok {
			if str := codexStringValue(value); str != "" {
				return str
			}
		}
	}
	return ""
}

func firstCodexMap(obj map[string]any, paths ...[]string) (map[string]any, bool) {
	for _, path := range paths {
		value, ok := codexPathValue(obj, path)
		if !ok || value == nil {
			continue
		}
		if mapped, ok := value.(map[string]any); ok {
			return mapped, true
		}
	}
	return nil, false
}

func firstCodexBool(obj map[string]any, paths ...[]string) bool {
	for _, path := range paths {
		value, ok := codexPathValue(obj, path)
		if !ok {
			continue
		}
		switch value := value.(type) {
		case bool:
			return value
		case string:
			parsed, err := strconv.ParseBool(strings.TrimSpace(value))
			if err == nil {
				return parsed
			}
		}
	}
	return false
}

func copyCodexExtraString(obj map[string]any, extra map[string]any, key string, path []string) {
	value := firstCodexString(obj, path)
	if value != "" {
		extra[key] = value
	}
}

func firstCodexTime(obj map[string]any, paths ...[]string) (time.Time, bool) {
	for _, path := range paths {
		if value, ok := codexTimeAt(obj, path); ok {
			return value, true
		}
	}
	return time.Time{}, false
}

func codexTimeAt(obj map[string]any, path []string) (time.Time, bool) {
	value, ok := codexPathValue(obj, path)
	if !ok {
		return time.Time{}, false
	}
	return parseCodexTimeValue(value)
}

func codexPathValue(obj map[string]any, path []string) (any, bool) {
	var current any = obj
	for _, key := range path {
		currentObj, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		value, ok := currentObj[key]
		if !ok {
			return nil, false
		}
		current = value
	}
	return current, true
}

func codexStringValue(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case float64:
		return strings.TrimSpace(strconv.FormatFloat(v, 'f', -1, 64))
	case float32:
		return strings.TrimSpace(strconv.FormatFloat(float64(v), 'f', -1, 32))
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	default:
		return ""
	}
}

func setCodexCredentialIfNotEmpty(credentials map[string]any, key, value string) {
	value = strings.TrimSpace(value)
	if value != "" {
		credentials[key] = value
	}
}

func parseCodexTimeValue(value any) (time.Time, bool) {
	switch v := value.(type) {
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return time.Time{}, false
		}
		if parsed, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return parsed.UTC(), true
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return codexUnixTime(n), true
		}
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return codexUnixTime(n), true
		}
		if f, err := v.Float64(); err == nil {
			return codexUnixTime(int64(f)), true
		}
	case float64:
		return codexUnixTime(int64(v)), true
	case int:
		return codexUnixTime(int64(v)), true
	case int64:
		return codexUnixTime(v), true
	}
	return time.Time{}, false
}

func codexUnixTime(value int64) time.Time {
	if value > 1_000_000_000_000 {
		return time.UnixMilli(value).UTC()
	}
	return time.Unix(value, 0).UTC()
}
