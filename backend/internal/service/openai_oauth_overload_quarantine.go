package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/gin-gonic/gin"
)

const (
	// OpenAIOAuthOverloadActionShadow logs structured diagnostics and sends
	// optional shadow Lark notifications without mutating account scheduling state.
	OpenAIOAuthOverloadActionShadow = "shadow"
	// OpenAIOAuthOverloadActionDisableSchedulable sets schedulable=false, writes
	// codex_quarantine_* metadata into account extra, evicts scheduling caches,
	// and sends optional Lark notifications.
	OpenAIOAuthOverloadActionDisableSchedulable = "disable_schedulable"

	openAIOAuthOverloadQuarantineCacheTTL  = 30 * time.Second
	openAIOAuthOverloadQuarantineErrorTTL  = 5 * time.Second
	openAIOAuthOverloadQuarantineDBTimeout = 2 * time.Second
	openAIOAuthOverloadAsyncOpTimeout      = 10 * time.Second
	openAIOAuthOverloadUsageQueryTimeout   = 1500 * time.Millisecond
	// Short wave debounce for disable_schedulable so concurrent in-flight
	// overload storms do not trigger duplicate DB writes, decoupled from
	// alert_cooldown_minutes (which throttles Lark alerts and shadow logs).
	openAIOAuthOverloadDisableWaveDebounce = 2 * time.Minute

	openAIOAuthSameAccountRetryMaxLimit     = 20
	openAIOAuthOverloadMinWindowSeconds     = 10
	openAIOAuthOverloadMaxWindowSeconds     = 3600
	openAIOAuthOverloadMinSamplesLimit      = 1
	openAIOAuthOverloadMaxSamplesLimit      = 10000
	openAIOAuthOverloadMaxConsecutiveLimit  = 1000
	openAIOAuthOverloadMinQuarantineHours   = 1
	openAIOAuthOverloadMaxQuarantineHours   = 720
	openAIOAuthOverloadMinAlertCooldownMins = 1
	openAIOAuthOverloadMaxAlertCooldownMins = 1440
	openAIOAuthOverloadMaxExcludePatterns   = 50
	openAIOAuthOverloadMaxPatternLen        = 128

	// Account extra keys written when disable_schedulable triggers.
	ExtraKeyCodexQuarantineUntil  = "codex_quarantine_until"
	ExtraKeyCodexQuarantineReason = "codex_quarantine_reason"
	ExtraKeyCodexQuarantineCount  = "codex_quarantine_count"

	openAIOAuthOverloadSignalCapacityShed           = "capacity_shed"
	openAIOAuthOverloadSignalRouteRateLimitExceeded = "route_rate_limit_exceeded"
)

// ErrOpenAIOAuthOverloadQuarantineSettingsInvalid marks admin validation errors
// so HTTP handlers return 400 while unexpected storage failures stay 5xx.
var ErrOpenAIOAuthOverloadQuarantineSettingsInvalid = errors.New("invalid openai oauth overload quarantine settings")

// OpenAIOAuthOverloadQuarantineSettings configures:
//   - Feature A: capacity-shed same-account retry cap & sticky-escape feedback
//   - Feature B: pure in-process sliding-window overload quarantine + Lark alert
type OpenAIOAuthOverloadQuarantineSettings struct {
	// Feature A (effective for platform=="openai" && type=="oauth" only):
	//   -1 = legacy default behavior (100% backward compatible)
	//    0 = disable same-account retry, failover immediately
	//   >=1 = max same-account retries per account
	OAuthSameAccountRetryMax      int  `json:"oauth_same_account_retry_max"`
	FeedStickyEscape              bool `json:"feed_sticky_escape"`
	IncludeRouteRateLimitExceeded bool `json:"include_route_rate_limit_exceeded"`

	// Feature B (pure in-process sliding-window quarantine):
	Enabled                  bool     `json:"enabled"`
	WindowSeconds            int      `json:"window_seconds"`
	MinSamples               int      `json:"min_samples"`
	OverloadRateThreshold    float64  `json:"overload_rate_threshold"`
	ConsecutiveOverloadLimit int      `json:"consecutive_overload_limit"`
	ExcludeModelPatterns     []string `json:"exclude_model_patterns"`
	QuarantineHours          int      `json:"quarantine_hours"`
	Action                   string   `json:"action"`
	NotifyLarkEnabled        bool     `json:"notify_lark_enabled"`
	NotifyLarkWebhookURL     string   `json:"notify_lark_webhook_url"`
	AlertCooldownMinutes     int      `json:"alert_cooldown_minutes"`
}

// DefaultOpenAIOAuthOverloadQuarantineSettings returns backward-compatible defaults.
func DefaultOpenAIOAuthOverloadQuarantineSettings() *OpenAIOAuthOverloadQuarantineSettings {
	return &OpenAIOAuthOverloadQuarantineSettings{
		OAuthSameAccountRetryMax:      -1,
		FeedStickyEscape:              false,
		IncludeRouteRateLimitExceeded: true,
		Enabled:                       false,
		WindowSeconds:                 180,
		MinSamples:                    20,
		OverloadRateThreshold:         0.20,
		ConsecutiveOverloadLimit:      0,
		ExcludeModelPatterns:          []string{"luna"},
		QuarantineHours:               36,
		Action:                        OpenAIOAuthOverloadActionShadow,
		NotifyLarkEnabled:             true,
		NotifyLarkWebhookURL:          "",
		AlertCooldownMinutes:          30,
	}
}

func cloneOpenAIOAuthOverloadQuarantineSettings(in *OpenAIOAuthOverloadQuarantineSettings) *OpenAIOAuthOverloadQuarantineSettings {
	if in == nil {
		return DefaultOpenAIOAuthOverloadQuarantineSettings()
	}
	out := *in
	if in.ExcludeModelPatterns != nil {
		out.ExcludeModelPatterns = append([]string(nil), in.ExcludeModelPatterns...)
	} else {
		out.ExcludeModelPatterns = []string{}
	}
	return &out
}

func normalizeOpenAIOAuthOverloadQuarantineSettings(settings *OpenAIOAuthOverloadQuarantineSettings) {
	if settings == nil {
		return
	}
	settings.Action = strings.ToLower(strings.TrimSpace(settings.Action))
	if settings.Action == "" {
		settings.Action = OpenAIOAuthOverloadActionShadow
	}
	settings.NotifyLarkWebhookURL = strings.TrimSpace(settings.NotifyLarkWebhookURL)
	if settings.ExcludeModelPatterns == nil {
		settings.ExcludeModelPatterns = []string{}
	} else {
		cleaned := make([]string, 0, len(settings.ExcludeModelPatterns))
		seen := make(map[string]struct{}, len(settings.ExcludeModelPatterns))
		for _, raw := range settings.ExcludeModelPatterns {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			cleaned = append(cleaned, trimmed)
		}
		settings.ExcludeModelPatterns = cleaned
	}
}

// MaskLarkWebhookURL masks the secret token segment of a Lark webhook URL for
// safe admin display and logging. Never returns the raw secret token.
func MaskLarkWebhookURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "****"
	}
	// Strip userinfo, query, fragment unconditionally.
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath == "" {
		return fmt.Sprintf("%s://%s/****", parsed.Scheme, parsed.Host)
	}
	lastSlash := strings.LastIndex(cleanPath, "/")
	prefix := cleanPath[:lastSlash+1]
	token := cleanPath[lastSlash+1:]
	maskedToken := maskSecretToken(token)
	return fmt.Sprintf("%s://%s%s%s", parsed.Scheme, parsed.Host, prefix, maskedToken)
}

func maskSecretToken(token string) string {
	r := []rune(token)
	if len(r) <= 12 {
		return "****"
	}
	return string(r[:4]) + "****" + string(r[len(r)-4:])
}

// ValidateLarkWebhookURL validates a custom Lark webhook URL against HTTPS and
// SSRF safety rules (no http://, no userinfo, no localhost/private/link-local/
// cloud-metadata hostnames or IPs).
func ValidateLarkWebhookURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("%w: notify_lark_webhook_url must be a valid https URL", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: notify_lark_webhook_url must not contain credentials", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	rawHostname := parsed.Hostname()
	if strings.Contains(parsed.Host, "%") || strings.Contains(rawHostname, "%") {
		return "", fmt.Errorf("%w: notify_lark_webhook_url host is not allowed", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	host := strings.TrimRight(strings.ToLower(strings.TrimSpace(rawHostname)), ".")
	if host == "" || isBlockedHostname(host) || urlvalidator.IsBlockedHost(host) {
		return "", fmt.Errorf("%w: notify_lark_webhook_url host is not allowed", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	if ip := net.ParseIP(host); ip != nil && isPrivateIP(ip) {
		return "", fmt.Errorf("%w: notify_lark_webhook_url host is not allowed", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	validated, err := urlvalidator.ValidateHTTPSURL(trimmed, urlvalidator.ValidationOptions{
		AllowPrivate: false,
	})
	if err != nil {
		return "", fmt.Errorf("%w: notify_lark_webhook_url is invalid: %v", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid, err)
	}
	return validated, nil
}

func validateOpenAIOAuthOverloadQuarantineSettings(settings *OpenAIOAuthOverloadQuarantineSettings) error {
	if settings == nil {
		return fmt.Errorf("%w: settings cannot be nil", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrOpenAIOAuthOverloadQuarantineSettingsInvalid}, args...)...)
	}

	if settings.OAuthSameAccountRetryMax < -1 || settings.OAuthSameAccountRetryMax > openAIOAuthSameAccountRetryMaxLimit {
		return invalid("oauth_same_account_retry_max must be between -1 and %d", openAIOAuthSameAccountRetryMaxLimit)
	}
	if settings.WindowSeconds < openAIOAuthOverloadMinWindowSeconds || settings.WindowSeconds > openAIOAuthOverloadMaxWindowSeconds {
		return invalid("window_seconds must be between %d and %d", openAIOAuthOverloadMinWindowSeconds, openAIOAuthOverloadMaxWindowSeconds)
	}
	if settings.MinSamples < openAIOAuthOverloadMinSamplesLimit || settings.MinSamples > openAIOAuthOverloadMaxSamplesLimit {
		return invalid("min_samples must be between %d and %d", openAIOAuthOverloadMinSamplesLimit, openAIOAuthOverloadMaxSamplesLimit)
	}
	if math.IsNaN(settings.OverloadRateThreshold) || math.IsInf(settings.OverloadRateThreshold, 0) ||
		settings.OverloadRateThreshold <= 0 || settings.OverloadRateThreshold > 1 {
		return invalid("overload_rate_threshold must be in (0, 1]")
	}
	if settings.ConsecutiveOverloadLimit < 0 || settings.ConsecutiveOverloadLimit > openAIOAuthOverloadMaxConsecutiveLimit {
		return invalid("consecutive_overload_limit must be between 0 and %d", openAIOAuthOverloadMaxConsecutiveLimit)
	}
	if len(settings.ExcludeModelPatterns) > openAIOAuthOverloadMaxExcludePatterns {
		return invalid("exclude_model_patterns cannot exceed %d entries", openAIOAuthOverloadMaxExcludePatterns)
	}
	for i, pattern := range settings.ExcludeModelPatterns {
		if len(pattern) > openAIOAuthOverloadMaxPatternLen {
			return invalid("exclude_model_patterns[%d] exceeds max length %d", i, openAIOAuthOverloadMaxPatternLen)
		}
	}
	if settings.QuarantineHours < openAIOAuthOverloadMinQuarantineHours || settings.QuarantineHours > openAIOAuthOverloadMaxQuarantineHours {
		return invalid("quarantine_hours must be between %d and %d", openAIOAuthOverloadMinQuarantineHours, openAIOAuthOverloadMaxQuarantineHours)
	}
	switch settings.Action {
	case OpenAIOAuthOverloadActionShadow, OpenAIOAuthOverloadActionDisableSchedulable:
	default:
		return invalid("action must be %q or %q", OpenAIOAuthOverloadActionShadow, OpenAIOAuthOverloadActionDisableSchedulable)
	}
	if settings.AlertCooldownMinutes < openAIOAuthOverloadMinAlertCooldownMins || settings.AlertCooldownMinutes > openAIOAuthOverloadMaxAlertCooldownMins {
		return invalid("alert_cooldown_minutes must be between %d and %d", openAIOAuthOverloadMinAlertCooldownMins, openAIOAuthOverloadMaxAlertCooldownMins)
	}
	if settings.NotifyLarkWebhookURL != "" {
		validated, err := ValidateLarkWebhookURL(settings.NotifyLarkWebhookURL)
		if err != nil {
			return err
		}
		settings.NotifyLarkWebhookURL = validated
	}
	return nil
}

type cachedOpenAIOAuthOverloadQuarantineSettings struct {
	settings  OpenAIOAuthOverloadQuarantineSettings
	expiresAt int64
}

func (s *SettingService) storeOpenAIOAuthOverloadQuarantineCache(settings OpenAIOAuthOverloadQuarantineSettings, ttl time.Duration) {
	if s == nil {
		return
	}
	cloned := cloneOpenAIOAuthOverloadQuarantineSettings(&settings)
	s.openAIOAuthOverloadQuarantineCache.Store(&cachedOpenAIOAuthOverloadQuarantineSettings{
		settings:  *cloned,
		expiresAt: time.Now().Add(ttl).UnixNano(),
	})
}

func (s *SettingService) reloadOpenAIOAuthOverloadQuarantineSettings(ctx context.Context) {
	if s == nil || s.settingRepo == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIOAuthOverloadQuarantineDBTimeout)
	defer cancel()
	settings, err := s.GetOpenAIOAuthOverloadQuarantineSettings(dbCtx)
	if err != nil {
		slog.Warn("failed to reload openai oauth overload quarantine settings", "error", err)
		return
	}
	s.storeOpenAIOAuthOverloadQuarantineCache(*settings, openAIOAuthOverloadQuarantineCacheTTL)
}

// GetOpenAIOAuthOverloadQuarantineSettings reads raw settings from DB (uncached, for admin API).
func (s *SettingService) GetOpenAIOAuthOverloadQuarantineSettings(ctx context.Context) (*OpenAIOAuthOverloadQuarantineSettings, error) {
	if s == nil || s.settingRepo == nil {
		return DefaultOpenAIOAuthOverloadQuarantineSettings(), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyOpenAIOAuthOverloadQuarantineSettings)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return DefaultOpenAIOAuthOverloadQuarantineSettings(), nil
		}
		return nil, fmt.Errorf("get openai oauth overload quarantine settings: %w", err)
	}
	if strings.TrimSpace(value) == "" {
		return DefaultOpenAIOAuthOverloadQuarantineSettings(), nil
	}

	settings := DefaultOpenAIOAuthOverloadQuarantineSettings()
	if err := json.Unmarshal([]byte(value), settings); err != nil {
		slog.Warn("failed to unmarshal openai oauth overload quarantine settings, falling back to defaults",
			"error", err,
			"key", SettingKeyOpenAIOAuthOverloadQuarantineSettings,
		)
		return DefaultOpenAIOAuthOverloadQuarantineSettings(), nil
	}
	normalizeOpenAIOAuthOverloadQuarantineSettings(settings)
	if err := validateOpenAIOAuthOverloadQuarantineSettings(settings); err != nil {
		slog.Warn("stored openai oauth overload quarantine settings invalid, falling back to defaults",
			"error", err,
			"key", SettingKeyOpenAIOAuthOverloadQuarantineSettings,
		)
		return DefaultOpenAIOAuthOverloadQuarantineSettings(), nil
	}
	return settings, nil
}

// SetOpenAIOAuthOverloadQuarantineSettings validates, preserves unchanged masked
// webhook URLs, persists JSON into settings, and hot-reloads the in-process cache.
func (s *SettingService) SetOpenAIOAuthOverloadQuarantineSettings(ctx context.Context, settings *OpenAIOAuthOverloadQuarantineSettings) error {
	if s == nil || s.settingRepo == nil {
		return fmt.Errorf("setting repository not initialized")
	}
	if settings == nil {
		return fmt.Errorf("%w: settings cannot be nil", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	candidate := cloneOpenAIOAuthOverloadQuarantineSettings(settings)
	normalizeOpenAIOAuthOverloadQuarantineSettings(candidate)

	// Support preserving an unchanged masked webhook URL submitted by the admin UI.
	if candidate.NotifyLarkWebhookURL != "" && strings.Contains(candidate.NotifyLarkWebhookURL, "****") {
		existing, err := s.GetOpenAIOAuthOverloadQuarantineSettings(ctx)
		if err != nil {
			return err
		}
		if existing.NotifyLarkWebhookURL != "" && candidate.NotifyLarkWebhookURL == MaskLarkWebhookURL(existing.NotifyLarkWebhookURL) {
			candidate.NotifyLarkWebhookURL = existing.NotifyLarkWebhookURL
		} else {
			return fmt.Errorf("%w: notify_lark_webhook_url contains invalid mask placeholder", ErrOpenAIOAuthOverloadQuarantineSettingsInvalid)
		}
	}

	if err := validateOpenAIOAuthOverloadQuarantineSettings(candidate); err != nil {
		return err
	}

	data, err := json.Marshal(candidate)
	if err != nil {
		return fmt.Errorf("marshal openai oauth overload quarantine settings: %w", err)
	}
	if err := s.settingRepo.Set(ctx, SettingKeyOpenAIOAuthOverloadQuarantineSettings, string(data)); err != nil {
		return err
	}
	s.storeOpenAIOAuthOverloadQuarantineCache(*candidate, openAIOAuthOverloadQuarantineCacheTTL)
	s.publishSettingsUpdated(ctx)
	return nil
}

// GetOpenAIOAuthOverloadQuarantineSettingsCached returns the hot-reloaded in-process
// settings snapshot for request hot paths. Never returns an error; falls back to
// prior cached settings or defaults on DB errors.
func (s *SettingService) GetOpenAIOAuthOverloadQuarantineSettingsCached(ctx context.Context) OpenAIOAuthOverloadQuarantineSettings {
	if s == nil || s.settingRepo == nil {
		return *DefaultOpenAIOAuthOverloadQuarantineSettings()
	}
	if cached, ok := s.openAIOAuthOverloadQuarantineCache.Load().(*cachedOpenAIOAuthOverloadQuarantineSettings); ok &&
		cached != nil && time.Now().UnixNano() < cached.expiresAt {
		return *cloneOpenAIOAuthOverloadQuarantineSettings(&cached.settings)
	}

	result, _, _ := s.openAIOAuthOverloadQuarantineSF.Do(SettingKeyOpenAIOAuthOverloadQuarantineSettings, func() (any, error) {
		if cached, ok := s.openAIOAuthOverloadQuarantineCache.Load().(*cachedOpenAIOAuthOverloadQuarantineSettings); ok &&
			cached != nil && time.Now().UnixNano() < cached.expiresAt {
			return *cloneOpenAIOAuthOverloadQuarantineSettings(&cached.settings), nil
		}
		if ctx == nil {
			ctx = context.Background()
		}
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIOAuthOverloadQuarantineDBTimeout)
		defer cancel()
		loaded, err := s.GetOpenAIOAuthOverloadQuarantineSettings(dbCtx)
		if err != nil {
			slog.Warn("failed to get openai oauth overload quarantine settings", "error", err)
			fallback := *DefaultOpenAIOAuthOverloadQuarantineSettings()
			if prior, ok := s.openAIOAuthOverloadQuarantineCache.Load().(*cachedOpenAIOAuthOverloadQuarantineSettings); ok && prior != nil {
				fallback = *cloneOpenAIOAuthOverloadQuarantineSettings(&prior.settings)
			}
			s.storeOpenAIOAuthOverloadQuarantineCache(fallback, openAIOAuthOverloadQuarantineErrorTTL)
			return fallback, nil
		}
		s.storeOpenAIOAuthOverloadQuarantineCache(*loaded, openAIOAuthOverloadQuarantineCacheTTL)
		return *cloneOpenAIOAuthOverloadQuarantineSettings(loaded), nil
	})
	if settings, ok := result.(OpenAIOAuthOverloadQuarantineSettings); ok {
		return settings
	}
	return *DefaultOpenAIOAuthOverloadQuarantineSettings()
}

// GetOpsLarkNotificationConfig reads the global ops_lark_notification_config setting
// for reuse when a feature does not specify a dedicated custom webhook URL.
func (s *SettingService) GetOpsLarkNotificationConfig(ctx context.Context) (*OpsLarkNotificationConfig, error) {
	defaultCfg := defaultOpsLarkNotificationConfig()
	if s == nil || s.settingRepo == nil {
		return defaultCfg, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyOpsLarkNotificationConfig)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaultCfg, nil
		}
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return defaultCfg, nil
	}
	cfg := defaultOpsLarkNotificationConfig()
	if err := json.Unmarshal([]byte(raw), cfg); err != nil {
		return defaultCfg, nil
	}
	normalizeOpsLarkNotificationConfig(cfg)
	return cfg, nil
}

// =============================================================================
// Strict OpenAI OAuth scope & model exclusion helpers
// =============================================================================

func isStrictOpenAIOAuthAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformOpenAI && account.Type == AccountTypeOAuth
}

func matchesOpenAIOverloadExcludePatterns(patterns []string, models ...string) bool {
	if len(patterns) == 0 {
		return false
	}
	for _, rawModel := range models {
		model := strings.ToLower(strings.TrimSpace(rawModel))
		if model == "" {
			continue
		}
		for _, rawPattern := range patterns {
			pattern := strings.ToLower(strings.TrimSpace(rawPattern))
			if pattern == "" {
				continue
			}
			if strings.Contains(model, pattern) {
				return true
			}
		}
	}
	return false
}

// openAIRequestedModelContextKey stores the client-requested model on ctx so
// error side-effect hooks (which only receive canonicalModel) can also check
// exclude_model_patterns against the original requested model.
type openAIRequestedModelContextKey struct{}

const openAIRequestedModelGinKey = "_openai_requested_model"

func withOpenAIRequestedModel(ctx context.Context, requestedModel string) context.Context {
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, openAIRequestedModelContextKey{}, model)
}

type openAIOAuthAttemptScheduleState struct {
	reportedAccountID atomic.Int64
}

type openAIOAuthAttemptScheduleStateContextKey struct{}

const openAIOAuthAttemptScheduleStateGinKey = "openai_oauth_attempt_schedule_state"

func ensureOpenAIOAuthAttemptScheduleState(c *gin.Context) *openAIOAuthAttemptScheduleState {
	if c == nil {
		return nil
	}
	if existing, ok := c.Get(openAIOAuthAttemptScheduleStateGinKey); ok {
		if st, ok := existing.(*openAIOAuthAttemptScheduleState); ok && st != nil {
			if c.Request != nil {
				if cur, ok := c.Request.Context().Value(openAIOAuthAttemptScheduleStateContextKey{}).(*openAIOAuthAttemptScheduleState); !ok || cur != st {
					c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), openAIOAuthAttemptScheduleStateContextKey{}, st))
				}
			}
			return st
		}
	}
	st := &openAIOAuthAttemptScheduleState{}
	c.Set(openAIOAuthAttemptScheduleStateGinKey, st)
	if c.Request != nil {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), openAIOAuthAttemptScheduleStateContextKey{}, st))
	}
	return st
}

// ResetOpenAIOAuthAttemptScheduleFailure initializes (if needed) and clears the
// per-attempt schedule-failure deduplication marker on the Gin context so each
// forwarding attempt / WS turn starts clean and never suppresses failure reports
// after switching accounts or advancing to the next attempt.
func ResetOpenAIOAuthAttemptScheduleFailure(c *gin.Context) {
	if st := ensureOpenAIOAuthAttemptScheduleState(c); st != nil {
		st.reportedAccountID.Store(0)
	}
}

// WithOpenAIOAuthAttemptScheduleTracker attaches the Gin context's per-attempt
// schedule-failure deduplication state to ctx when ctx does not already carry it.
func WithOpenAIOAuthAttemptScheduleTracker(ctx context.Context, c *gin.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if cur, ok := ctx.Value(openAIOAuthAttemptScheduleStateContextKey{}).(*openAIOAuthAttemptScheduleState); ok && cur != nil {
		return ctx
	}
	if st := ensureOpenAIOAuthAttemptScheduleState(c); st != nil {
		return context.WithValue(ctx, openAIOAuthAttemptScheduleStateContextKey{}, st)
	}
	return ctx
}

func openAIOAuthAttemptScheduleStateFromContext(ctx context.Context) *openAIOAuthAttemptScheduleState {
	if ctx == nil {
		return nil
	}
	if st, ok := ctx.Value(openAIOAuthAttemptScheduleStateContextKey{}).(*openAIOAuthAttemptScheduleState); ok && st != nil {
		return st
	}
	return nil
}

func markOpenAIOAuthScheduleFailureReported(ctx context.Context, accountID int64) {
	if accountID <= 0 {
		return
	}
	if st := openAIOAuthAttemptScheduleStateFromContext(ctx); st != nil {
		st.reportedAccountID.Store(accountID)
	}
}

func consumeOpenAIOAuthScheduleFailureReported(ctx context.Context, accountID int64) bool {
	if accountID <= 0 {
		return false
	}
	if st := openAIOAuthAttemptScheduleStateFromContext(ctx); st != nil {
		return st.reportedAccountID.CompareAndSwap(accountID, 0)
	}
	return false
}

func clearOpenAIOAuthScheduleFailureReported(ctx context.Context) {
	if st := openAIOAuthAttemptScheduleStateFromContext(ctx); st != nil {
		st.reportedAccountID.Store(0)
	}
}

func setOpenAIRequestedModelOnGinContext(c *gin.Context, requestedModel string) {
	if c == nil {
		return
	}
	ensureOpenAIOAuthAttemptScheduleState(c)
	if model := strings.TrimSpace(requestedModel); model != "" {
		c.Set(openAIRequestedModelGinKey, model)
	}
}

func setOpenAIRequestedModelOnContext(ctx context.Context, c *gin.Context, requestedModel string) context.Context {
	ctx = WithOpenAIOAuthAttemptScheduleTracker(ctx, c)
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return ctx
	}
	if c != nil {
		c.Set(openAIRequestedModelGinKey, model)
	}
	return withOpenAIRequestedModel(ctx, model)
}

func openAIRequestedModelFromGinContext(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if value, ok := c.Get(openAIRequestedModelGinKey); ok {
		if model, ok := value.(string); ok {
			return strings.TrimSpace(model)
		}
	}
	return ""
}

func openAIRequestedModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if model, ok := ctx.Value(openAIRequestedModelContextKey{}).(string); ok {
		return strings.TrimSpace(model)
	}
	return ""
}

// =============================================================================
// Pure in-process sliding-window overload quarantine tracker
// =============================================================================

type openAIOAuthOverloadSample struct {
	ts             time.Time
	overloaded     bool
	routeRateLimit bool
}

type openAIOAuthOverloadAccountState struct {
	mu                   sync.Mutex
	samples              []openAIOAuthOverloadSample
	head                 int
	overloadedCount      int
	routeRateLimitCount  int
	consecutiveOverloads int
	lastAlertAt          time.Time
	lastQuarantineAt     time.Time
	inFlightQuarantine   bool
}

func (st *openAIOAuthOverloadAccountState) pruneLocked(cutoff time.Time) {
	for st.head < len(st.samples) && st.samples[st.head].ts.Before(cutoff) {
		if st.samples[st.head].overloaded {
			st.overloadedCount--
		}
		if st.samples[st.head].routeRateLimit {
			st.routeRateLimitCount--
		}
		st.head++
	}
	if st.overloadedCount < 0 {
		st.overloadedCount = 0
	}
	if st.routeRateLimitCount < 0 {
		st.routeRateLimitCount = 0
	}
	if st.head == len(st.samples) {
		st.samples = st.samples[:0]
		st.head = 0
		return
	}
	// Compact backing slice periodically so long-lived accounts never leak memory.
	if st.head >= 64 && st.head*2 >= len(st.samples) {
		remaining := len(st.samples) - st.head
		copy(st.samples[:remaining], st.samples[st.head:])
		st.samples = st.samples[:remaining]
		st.head = 0
	}
}

func (st *openAIOAuthOverloadAccountState) appendLocked(ts time.Time, overloaded bool, routeRateLimit bool, window time.Duration) (total int, overloadedCount int, routeRateLimitCount int) {
	st.pruneLocked(ts.Add(-window))
	st.samples = append(st.samples, openAIOAuthOverloadSample{
		ts:             ts,
		overloaded:     overloaded,
		routeRateLimit: overloaded && routeRateLimit,
	})
	if overloaded {
		st.overloadedCount++
		if routeRateLimit {
			st.routeRateLimitCount++
		}
	}
	return len(st.samples) - st.head, st.overloadedCount, st.routeRateLimitCount
}

func (st *openAIOAuthOverloadAccountState) resetWindowLocked() {
	st.samples = st.samples[:0]
	st.head = 0
	st.overloadedCount = 0
	st.routeRateLimitCount = 0
	st.consecutiveOverloads = 0
}

type openAIOAuthOverloadTriggerDecision struct {
	triggered           bool
	action              string
	triggerMode         string // "overload_rate", "consecutive_overloads", "overload_rate+consecutive"
	overloadedCount     int
	routeRateLimitCount int
	totalSamples        int
	overloadRate        float64
	consecutiveCount    int
	windowSeconds       int
	quarantineUntil     time.Time
	sendLark            bool
}

type accountTodayAndWindowStatsReader interface {
	GetAccountTodayAndWindowStats(ctx context.Context, accountID int64, todayStart, windowStart time.Time) (*usagestats.AccountStats, *usagestats.AccountStats, error)
}

type openAIOAuthOverloadQuarantineTracker struct {
	states            sync.Map // int64(accountID) -> *openAIOAuthOverloadAccountState
	nowFunc           func() time.Time
	usageQueryTimeout time.Duration
	asyncWG           sync.WaitGroup
}

func newOpenAIOAuthOverloadQuarantineTracker() *openAIOAuthOverloadQuarantineTracker {
	return &openAIOAuthOverloadQuarantineTracker{
		nowFunc: time.Now,
	}
}

func (t *openAIOAuthOverloadQuarantineTracker) now() time.Time {
	if t != nil && t.nowFunc != nil {
		return t.nowFunc()
	}
	return time.Now()
}

func (t *openAIOAuthOverloadQuarantineTracker) usageQueryTimeoutDuration() time.Duration {
	if t != nil && t.usageQueryTimeout > 0 {
		return t.usageQueryTimeout
	}
	return openAIOAuthOverloadUsageQueryTimeout
}

func (t *openAIOAuthOverloadQuarantineTracker) stateFor(accountID int64) *openAIOAuthOverloadAccountState {
	if existing, ok := t.states.Load(accountID); ok {
		if st, ok := existing.(*openAIOAuthOverloadAccountState); ok && st != nil {
			return st
		}
	}
	fresh := &openAIOAuthOverloadAccountState{}
	actual, _ := t.states.LoadOrStore(accountID, fresh)
	if st, ok := actual.(*openAIOAuthOverloadAccountState); ok && st != nil {
		return st
	}
	return fresh
}

func (t *openAIOAuthOverloadQuarantineTracker) recordSuccess(accountID int64, settings OpenAIOAuthOverloadQuarantineSettings) {
	if t == nil || accountID <= 0 || !settings.Enabled {
		return
	}
	window := time.Duration(settings.WindowSeconds) * time.Second
	if window <= 0 {
		window = 180 * time.Second
	}
	st := t.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()
	now := t.now()
	st.appendLocked(now, false, false, window)
	st.consecutiveOverloads = 0
}

func (t *openAIOAuthOverloadQuarantineTracker) recordOverload(accountID int64, settings OpenAIOAuthOverloadQuarantineSettings, signal string) openAIOAuthOverloadTriggerDecision {
	if t == nil || accountID <= 0 || !settings.Enabled {
		return openAIOAuthOverloadTriggerDecision{}
	}
	window := time.Duration(settings.WindowSeconds) * time.Second
	if window <= 0 {
		window = 180 * time.Second
	}
	cooldown := time.Duration(settings.AlertCooldownMinutes) * time.Minute
	if cooldown <= 0 {
		cooldown = 30 * time.Minute
	}
	quarantineDur := time.Duration(settings.QuarantineHours) * time.Hour
	if quarantineDur <= 0 {
		quarantineDur = 36 * time.Hour
	}

	st := t.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()
	now := t.now()

	isRouteRateLimit := signal == openAIOAuthOverloadSignalRouteRateLimitExceeded
	total, overloaded, routeRateLimitCount := st.appendLocked(now, true, isRouteRateLimit, window)
	st.consecutiveOverloads++

	rate := 0.0
	if total > 0 {
		rate = float64(overloaded) / float64(total)
	}

	rateTriggered := total >= settings.MinSamples && rate >= settings.OverloadRateThreshold
	consecutiveTriggered := settings.ConsecutiveOverloadLimit > 0 && st.consecutiveOverloads >= settings.ConsecutiveOverloadLimit
	if !rateTriggered && !consecutiveTriggered {
		return openAIOAuthOverloadTriggerDecision{}
	}

	triggerMode := "overload_rate"
	switch {
	case rateTriggered && consecutiveTriggered:
		triggerMode = "overload_rate+consecutive"
	case consecutiveTriggered:
		triggerMode = "consecutive_overloads"
	}

	action := settings.Action
	if action != OpenAIOAuthOverloadActionDisableSchedulable {
		action = OpenAIOAuthOverloadActionShadow
	}

	if action == OpenAIOAuthOverloadActionShadow {
		if !st.lastAlertAt.IsZero() && now.Sub(st.lastAlertAt) < cooldown {
			return openAIOAuthOverloadTriggerDecision{}
		}
		st.lastAlertAt = now
		return openAIOAuthOverloadTriggerDecision{
			triggered:           true,
			action:              action,
			triggerMode:         triggerMode,
			overloadedCount:     overloaded,
			routeRateLimitCount: routeRateLimitCount,
			totalSamples:        total,
			overloadRate:        rate,
			consecutiveCount:    st.consecutiveOverloads,
			windowSeconds:       settings.WindowSeconds,
			quarantineUntil:     now.UTC().Add(quarantineDur),
			sendLark:            settings.NotifyLarkEnabled,
		}
	}

	// disable_schedulable mode: serialize quarantine execution per account and
	// debounce concurrent in-flight overload storms in the same wave using a
	// short dedicated debounce window, decoupled from alert_cooldown_minutes so
	// manual admin re-enable is never blocked from re-quarantining on new overloads.
	if st.inFlightQuarantine {
		return openAIOAuthOverloadTriggerDecision{}
	}
	if !st.lastQuarantineAt.IsZero() && now.Sub(st.lastQuarantineAt) < openAIOAuthOverloadDisableWaveDebounce {
		return openAIOAuthOverloadTriggerDecision{}
	}
	st.inFlightQuarantine = true
	st.lastQuarantineAt = now

	sendLark := false
	if settings.NotifyLarkEnabled && (st.lastAlertAt.IsZero() || now.Sub(st.lastAlertAt) >= cooldown) {
		st.lastAlertAt = now
		sendLark = true
	}

	consecutiveSnapshot := st.consecutiveOverloads
	return openAIOAuthOverloadTriggerDecision{
		triggered:           true,
		action:              action,
		triggerMode:         triggerMode,
		overloadedCount:     overloaded,
		routeRateLimitCount: routeRateLimitCount,
		totalSamples:        total,
		overloadRate:        rate,
		consecutiveCount:    consecutiveSnapshot,
		windowSeconds:       settings.WindowSeconds,
		quarantineUntil:     now.UTC().Add(quarantineDur),
		sendLark:            sendLark,
	}
}

func (t *openAIOAuthOverloadQuarantineTracker) finishQuarantine(accountID int64, persisted bool) {
	if t == nil || accountID <= 0 {
		return
	}
	st := t.stateFor(accountID)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.inFlightQuarantine = false
	if persisted {
		// Clear window & streak so if an admin manually re-enables the account
		// later, it starts fresh rather than immediately re-tripping on stale samples.
		st.resetWindowLocked()
	} else {
		// DB quarantine failed; allow a subsequent trigger attempt.
		st.lastQuarantineAt = time.Time{}
	}
}

func (t *openAIOAuthOverloadQuarantineTracker) resetAccount(accountID int64) {
	if t == nil || accountID <= 0 {
		return
	}
	existing, ok := t.states.Load(accountID)
	if !ok {
		return
	}
	st, ok := existing.(*openAIOAuthOverloadAccountState)
	if !ok || st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.resetWindowLocked()
	// Reset quarantine wave debounce so a manually re-enabled account can be
	// re-quarantined immediately if fresh overloads arrive, while keeping
	// lastAlertAt intact so Lark notifications remain throttled by alert_cooldown_minutes.
	st.lastQuarantineAt = time.Time{}
}

// =============================================================================
// OpenAIGatewayService integration
// =============================================================================

func (s *OpenAIGatewayService) SetLarkService(larkSvc *LarkService) {
	if s == nil {
		return
	}
	s.larkService.Store(larkSvc)
}

func (s *OpenAIGatewayService) getLarkService() *LarkService {
	if s == nil {
		return nil
	}
	if existing := s.larkService.Load(); existing != nil {
		return existing
	}
	created := NewLarkServiceWithSafeWebhookTransport()
	if s.larkService.CompareAndSwap(nil, created) {
		return created
	}
	return s.larkService.Load()
}

func (s *OpenAIGatewayService) resetOpenAIOAuthOverloadQuarantineAccount(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	tracker := s.openaiOAuthOverloadTracker.Load()
	if tracker == nil {
		return
	}
	tracker.resetAccount(accountID)
}

func (s *OpenAIGatewayService) getOpenAIOAuthOverloadQuarantineTracker() *openAIOAuthOverloadQuarantineTracker {
	if s == nil {
		return nil
	}
	if existing := s.openaiOAuthOverloadTracker.Load(); existing != nil {
		return existing
	}
	created := newOpenAIOAuthOverloadQuarantineTracker()
	if s.openaiOAuthOverloadTracker.CompareAndSwap(nil, created) {
		return created
	}
	return s.openaiOAuthOverloadTracker.Load()
}

func (s *OpenAIGatewayService) getOpenAIOAuthOverloadQuarantineSettings(ctx context.Context) OpenAIOAuthOverloadQuarantineSettings {
	if s == nil || s.settingService == nil {
		return *DefaultOpenAIOAuthOverloadQuarantineSettings()
	}
	return s.settingService.GetOpenAIOAuthOverloadQuarantineSettingsCached(ctx)
}

func (s *OpenAIGatewayService) waitOpenAIOAuthOverloadQuarantineAsync() {
	if s == nil {
		return
	}
	tracker := s.getOpenAIOAuthOverloadQuarantineTracker()
	if tracker != nil {
		tracker.asyncWG.Wait()
	}
}

// observeOpenAIOAuthOverloadSuccess records a completed OpenAI OAuth request
// (without mid-stream overload) into the in-process sliding window and resets
// the consecutive overload streak.
func (s *OpenAIGatewayService) observeOpenAIOAuthOverloadSuccess(
	ctx context.Context,
	account *Account,
	requestedModel string,
	canonicalModel string,
) {
	if s == nil || !isStrictOpenAIOAuthAccount(account) {
		return
	}
	settings := s.getOpenAIOAuthOverloadQuarantineSettings(ctx)
	if !settings.Enabled {
		return
	}
	if requestedModel == "" {
		requestedModel = openAIRequestedModelFromContext(ctx)
	}
	if matchesOpenAIOverloadExcludePatterns(settings.ExcludeModelPatterns, requestedModel, canonicalModel) {
		return
	}
	tracker := s.getOpenAIOAuthOverloadQuarantineTracker()
	tracker.recordSuccess(account.ID, settings)
}

func (s *OpenAIGatewayService) openAIOAuthCapacityShedScheduleFailureReported(ctx context.Context, account *Account, responseBody []byte) bool {
	if s == nil || !isStrictOpenAIOAuthAccount(account) {
		return false
	}
	if !isOpenAIRequestScopedCapacityShed("", responseBody) {
		return false
	}
	return s.getOpenAIOAuthOverloadQuarantineSettings(ctx).FeedStickyEscape
}

// observeOpenAIOAuthOverloadSignal handles Feature A (feed_sticky_escape) and
// Feature B (in-process sliding-window overload quarantine) when an OpenAI OAuth
// account receives an upstream overload signal (capacity shed or 429 route_rate_limit_exceeded).
func (s *OpenAIGatewayService) observeOpenAIOAuthOverloadSignal(
	ctx context.Context,
	account *Account,
	requestedModel string,
	canonicalModel string,
	signal string,
) {
	if s == nil || !isStrictOpenAIOAuthAccount(account) {
		return
	}
	settings := s.getOpenAIOAuthOverloadQuarantineSettings(ctx)

	// Feature A: optional synchronous sticky-escape EWMA feedback.
	if settings.FeedStickyEscape {
		if scheduler := s.getOpenAIAccountScheduler(ctx); scheduler != nil {
			scheduler.ReportResult(account.ID, false, nil)
			markOpenAIOAuthScheduleFailureReported(ctx, account.ID)
		}
	}

	// Feature B: pure in-process sliding-window quarantine (independent of disable_temp_unschedulable).
	if !settings.Enabled {
		return
	}
	if requestedModel == "" {
		requestedModel = openAIRequestedModelFromContext(ctx)
	}
	if matchesOpenAIOverloadExcludePatterns(settings.ExcludeModelPatterns, requestedModel, canonicalModel) {
		return
	}

	tracker := s.getOpenAIOAuthOverloadQuarantineTracker()
	decision := tracker.recordOverload(account.ID, settings, signal)
	if !decision.triggered {
		return
	}

	accountSnapshot := cloneAccountSnapshotForQuarantine(account)
	if decision.action == OpenAIOAuthOverloadActionDisableSchedulable {
		// Immediately bridge in-process routing with the short 2-minute stop-scheduling
		// cooldown (time.Time{} -> openAIStopSchedulingBridgeCooldown) until the async
		// SetSchedulable(false) + snapshot cache refresh lands. Never pin the full
		// quarantine_hours in memory so manual admin re-enable is never silently blocked.
		s.BlockAccountScheduling(accountSnapshot, time.Time{}, "codex_overload_quarantine")
		s.clearOpenAICodexTurnStateOriginsForAccount(accountSnapshot.ID)
	}

	tracker.asyncWG.Add(1)
	go func() {
		defer tracker.asyncWG.Done()
		defer func() {
			if r := recover(); r != nil {
				if decision.action == OpenAIOAuthOverloadActionDisableSchedulable {
					s.clearAccountSchedulingBlockOnly(accountSnapshot.ID)
					tracker.finishQuarantine(accountSnapshot.ID, false)
				}
				slog.Error("openai_oauth_overload_quarantine_async_panic",
					"account_id", accountSnapshot.ID,
					"panic", fmt.Sprint(r),
				)
			}
		}()
		s.executeOpenAIOAuthOverloadQuarantineAction(tracker, accountSnapshot, settings, decision)
	}()
}

func cloneAccountSnapshotForQuarantine(account *Account) *Account {
	if account == nil {
		return nil
	}
	cloned := *account
	if account.ProxyID != nil {
		pid := *account.ProxyID
		cloned.ProxyID = &pid
	}
	if account.Proxy != nil {
		proxyCopy := *account.Proxy
		cloned.Proxy = &proxyCopy
	}
	if account.GroupIDs != nil {
		cloned.GroupIDs = append([]int64(nil), account.GroupIDs...)
	}
	if account.Extra != nil {
		extraCopy := make(map[string]any, len(account.Extra))
		for k, v := range account.Extra {
			extraCopy[k] = v
		}
		cloned.Extra = extraCopy
	}
	return &cloned
}

func (s *OpenAIGatewayService) clearOpenAICodexTurnStateOriginsForAccount(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.openaiCodexTurnStateOrigins.Range(func(key, value any) bool {
		if origin, ok := value.(openAICodexTurnStateOrigin); ok && origin.accountID == accountID {
			s.openaiCodexTurnStateOrigins.Delete(key)
		}
		return true
	})
}

func buildCodexQuarantineReason(decision openAIOAuthOverloadTriggerDecision) string {
	pct := decision.overloadRate * 100
	var reason string
	if decision.consecutiveCount > 0 && strings.Contains(decision.triggerMode, "consecutive") {
		reason = fmt.Sprintf("mode=%s window=%ds overloaded=%d/%d (%.1f%%) consecutive=%d",
			decision.triggerMode,
			decision.windowSeconds,
			decision.overloadedCount,
			decision.totalSamples,
			pct,
			decision.consecutiveCount,
		)
	} else {
		reason = fmt.Sprintf("mode=%s window=%ds overloaded=%d/%d (%.1f%%)",
			decision.triggerMode,
			decision.windowSeconds,
			decision.overloadedCount,
			decision.totalSamples,
			pct,
		)
	}
	if decision.routeRateLimitCount > 0 {
		reason += fmt.Sprintf(" route_rate_limit_exceeded=%d", decision.routeRateLimitCount)
	}
	return reason
}

func extractCodexQuarantineCount(extra map[string]any) int {
	if extra == nil {
		return 0
	}
	raw, ok := extra[ExtraKeyCodexQuarantineCount]
	if !ok || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if parsed, err := v.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return parsed
		}
	}
	return 0
}

func extractAccountCodexWeeklyUsedPercent(extra map[string]any) *float64 {
	if len(extra) == 0 {
		return nil
	}
	if used := oauthUsageNormalizePercent(extra["codex_7d_used_percent"], false); used != nil {
		return used
	}
	return oauthUsageNormalizePercent(extra["codex_primary_used_percent"], false)
}

func formatWeeklyUsedPercent(used *float64) string {
	if used == nil || math.IsNaN(*used) || math.IsInf(*used, 0) || *used < 0 {
		return "-"
	}
	rounded := math.Round(oauthUsageClampPercent(*used)*10) / 10
	return strconv.FormatFloat(rounded, 'f', -1, 64) + "%"
}

// extractProxyLockedExitIP parses a locked IPv4 exit address embedded in a
// proxy username via the "-ip-<IPv4>" segment (case-insensitive). It returns
// only a validated canonical IPv4 literal or "" and never echoes raw credentials.
func extractProxyLockedExitIP(username string) string {
	trimmed := strings.TrimSpace(username)
	if len(trimmed) < len("-ip-0.0.0.0") {
		return ""
	}
	for i := 0; i+4 < len(trimmed); i++ {
		if trimmed[i] != '-' ||
			(trimmed[i+1] != 'i' && trimmed[i+1] != 'I') ||
			(trimmed[i+2] != 'p' && trimmed[i+2] != 'P') ||
			trimmed[i+3] != '-' {
			continue
		}
		start := i + 4
		end := start
		for end < len(trimmed) {
			c := trimmed[end]
			if (c >= '0' && c <= '9') || c == '.' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				end++
				continue
			}
			break
		}
		if addr, err := netip.ParseAddr(trimmed[start:end]); err == nil && addr.Is4() && !addr.IsUnspecified() {
			return addr.String()
		}
	}
	return ""
}

func formatAccountProxySummary(account *Account) string {
	if account == nil {
		return "无代理"
	}
	if account.Proxy != nil {
		name := strings.TrimSpace(account.Proxy.Name)
		endpoint := extractProxyLockedExitIP(account.Proxy.Username)
		if endpoint == "" {
			host := strings.TrimSpace(account.Proxy.Host)
			port := account.Proxy.Port
			if host != "" && port > 0 {
				endpoint = fmt.Sprintf("%s:%d", host, port)
			} else if host != "" {
				endpoint = host
			}
		}
		switch {
		case name != "" && endpoint != "":
			return fmt.Sprintf("%s (%s)", name, endpoint)
		case endpoint != "":
			return endpoint
		case name != "":
			return name
		}
	}
	if account.ProxyID != nil && *account.ProxyID > 0 {
		return fmt.Sprintf("Proxy #%d (未解析地址)", *account.ProxyID)
	}
	return "无代理"
}

func (s *OpenAIGatewayService) executeOpenAIOAuthOverloadQuarantineAction(
	tracker *openAIOAuthOverloadQuarantineTracker,
	account *Account,
	settings OpenAIOAuthOverloadQuarantineSettings,
	decision openAIOAuthOverloadTriggerDecision,
) {
	opCtx, cancel := context.WithTimeout(context.Background(), openAIOAuthOverloadAsyncOpTimeout)
	defer cancel()

	reason := buildCodexQuarantineReason(decision)
	untilStr := decision.quarantineUntil.UTC().Format(time.RFC3339)

	// Read latest account state when available so proxy details, weekly usage,
	// and codex_quarantine_count reflect the freshest persisted snapshot.
	displayAccount := account
	if s.accountRepo != nil {
		if fresh, err := s.accountRepo.GetByID(opCtx, account.ID); err == nil && fresh != nil {
			displayAccount = fresh
		}
	}

	if decision.action == OpenAIOAuthOverloadActionShadow {
		slog.Warn("openai_oauth_overload_quarantine_shadow",
			"account_id", displayAccount.ID,
			"account_name", displayAccount.Name,
			"weekly_used_percent", formatWeeklyUsedPercent(extractAccountCodexWeeklyUsedPercent(displayAccount.Extra)),
			"proxy", formatAccountProxySummary(displayAccount),
			"action", OpenAIOAuthOverloadActionShadow,
			"trigger_mode", decision.triggerMode,
			"overloaded", decision.overloadedCount,
			"route_rate_limit_exceeded", decision.routeRateLimitCount,
			"total", decision.totalSamples,
			"overload_rate_pct", fmt.Sprintf("%.1f%%", decision.overloadRate*100),
			"consecutive_overloads", decision.consecutiveCount,
			"window_seconds", decision.windowSeconds,
			"projected_quarantine_until", untilStr,
		)
		if decision.sendLark {
			s.sendOpenAIOAuthOverloadLarkCard(opCtx, tracker, displayAccount, settings, decision, reason, 0)
		}
		return
	}

	// Action: disable_schedulable (independent of disable_temp_unschedulable!)
	persisted := false
	quarantineCount := extractCodexQuarantineCount(displayAccount.Extra) + 1
	if s.accountRepo != nil {
		if err := s.accountRepo.SetSchedulable(opCtx, account.ID, false); err != nil {
			slog.Warn("openai_oauth_overload_quarantine_set_schedulable_failed",
				"account_id", account.ID,
				"error", err,
			)
			s.clearAccountSchedulingBlockOnly(account.ID)
			tracker.finishQuarantine(account.ID, false)
			return
		}
		extraUpdates := map[string]any{
			ExtraKeyCodexQuarantineUntil:  untilStr,
			ExtraKeyCodexQuarantineReason: reason,
			ExtraKeyCodexQuarantineCount:  quarantineCount,
		}
		if err := s.accountRepo.UpdateExtra(opCtx, account.ID, extraUpdates); err != nil {
			slog.Warn("openai_oauth_overload_quarantine_update_extra_failed",
				"account_id", account.ID,
				"error", err,
			)
		}
		persisted = true
	}

	// Immediately refresh/evict scheduler snapshot cache & sticky routing state.
	updatedForCache := cloneAccountSnapshotForQuarantine(displayAccount)
	updatedForCache.Schedulable = false
	if updatedForCache.Extra == nil {
		updatedForCache.Extra = make(map[string]any, 3)
	}
	updatedForCache.Extra[ExtraKeyCodexQuarantineUntil] = untilStr
	updatedForCache.Extra[ExtraKeyCodexQuarantineReason] = reason
	updatedForCache.Extra[ExtraKeyCodexQuarantineCount] = quarantineCount

	if s.schedulerSnapshot != nil {
		if err := s.schedulerSnapshot.UpdateAccountInCache(opCtx, updatedForCache); err != nil {
			slog.Warn("openai_oauth_overload_quarantine_cache_update_failed",
				"account_id", account.ID,
				"error", err,
			)
		}
		if err := s.schedulerSnapshot.RefreshAccountBuckets(opCtx, updatedForCache, "codex_overload_quarantine"); err != nil {
			slog.Warn("openai_oauth_overload_quarantine_bucket_refresh_failed",
				"account_id", account.ID,
				"error", err,
			)
		}
	}

	tracker.finishQuarantine(account.ID, persisted)

	slog.Warn("openai_oauth_overload_quarantine_disabled",
		"account_id", displayAccount.ID,
		"account_name", displayAccount.Name,
		"weekly_used_percent", formatWeeklyUsedPercent(extractAccountCodexWeeklyUsedPercent(displayAccount.Extra)),
		"proxy", formatAccountProxySummary(displayAccount),
		"action", OpenAIOAuthOverloadActionDisableSchedulable,
		"trigger_mode", decision.triggerMode,
		"overloaded", decision.overloadedCount,
		"route_rate_limit_exceeded", decision.routeRateLimitCount,
		"total", decision.totalSamples,
		"overload_rate_pct", fmt.Sprintf("%.1f%%", decision.overloadRate*100),
		"consecutive_overloads", decision.consecutiveCount,
		"window_seconds", decision.windowSeconds,
		"codex_quarantine_until", untilStr,
		"codex_quarantine_count", quarantineCount,
	)

	if decision.sendLark {
		s.sendOpenAIOAuthOverloadLarkCard(opCtx, tracker, displayAccount, settings, decision, reason, quarantineCount)
	}
}

func resolveOpenAIOAuthOverloadSevenDayStart(extra map[string]any, now time.Time) (time.Time, bool) {
	const sevenDays = 7 * 24 * time.Hour
	if progress := buildCodexUsageProgressFromExtra(extra, "7d", now); progress != nil &&
		progress.ResetsAt != nil && now.Before(*progress.ResetsAt) {
		start := progress.ResetsAt.Add(-sevenDays)
		if !start.After(now) {
			return start, true
		}
	}
	return now.Add(-sevenDays), false
}

func (s *OpenAIGatewayService) fetchOpenAIOAuthOverloadUsageStats(
	ctx context.Context,
	tracker *openAIOAuthOverloadQuarantineTracker,
	account *Account,
) (*usagestats.AccountStats, *usagestats.AccountStats, bool) {
	var extra map[string]any
	if account != nil {
		extra = account.Extra
	}
	now := tracker.now()
	windowStart, isCycle := resolveOpenAIOAuthOverloadSevenDayStart(extra, now)
	if s == nil || s.usageLogRepo == nil || account == nil || account.ID <= 0 {
		return nil, nil, isCycle
	}

	todayStart := timezone.StartOfDay(now)
	queryCtx, cancel := context.WithTimeout(ctx, tracker.usageQueryTimeoutDuration())
	defer cancel()

	if reader, ok := s.usageLogRepo.(accountTodayAndWindowStatsReader); ok {
		todayStats, windowStats, err := reader.GetAccountTodayAndWindowStats(queryCtx, account.ID, todayStart, windowStart)
		if err != nil {
			slog.Warn("openai_oauth_overload_quarantine_usage_stats_failed",
				"account_id", account.ID,
				"error", err,
			)
			return nil, nil, isCycle
		}
		return todayStats, windowStats, isCycle
	}

	var todayStats, windowStats *usagestats.AccountStats
	if stats, err := s.usageLogRepo.GetAccountTodayStats(queryCtx, account.ID); err != nil {
		slog.Warn("openai_oauth_overload_quarantine_usage_stats_failed",
			"account_id", account.ID,
			"window", "today",
			"error", err,
		)
	} else {
		todayStats = stats
	}

	if stats, err := s.usageLogRepo.GetAccountWindowStats(queryCtx, account.ID, windowStart); err != nil {
		slog.Warn("openai_oauth_overload_quarantine_usage_stats_failed",
			"account_id", account.ID,
			"window", "7d",
			"error", err,
		)
	} else {
		windowStats = stats
	}
	return todayStats, windowStats, isCycle
}

func (s *OpenAIGatewayService) sendOpenAIOAuthOverloadLarkCard(
	ctx context.Context,
	tracker *openAIOAuthOverloadQuarantineTracker,
	account *Account,
	settings OpenAIOAuthOverloadQuarantineSettings,
	decision openAIOAuthOverloadTriggerDecision,
	reason string,
	quarantineCount int,
) {
	larkSvc := s.getLarkService()
	if larkSvc == nil {
		return
	}

	var larkCfg *OpsLarkNotificationConfig
	customWebhook := strings.TrimSpace(settings.NotifyLarkWebhookURL)
	if customWebhook != "" {
		larkCfg = &OpsLarkNotificationConfig{
			Enabled:    true,
			Mode:       "webhook",
			WebhookURL: customWebhook,
		}
	} else if s.settingService != nil {
		globalCfg, err := s.settingService.GetOpsLarkNotificationConfig(ctx)
		if err != nil {
			slog.Warn("openai_oauth_overload_quarantine_lark_config_load_failed",
				"account_id", account.ID,
				"error", err,
			)
			return
		}
		if globalCfg == nil || !globalCfg.Enabled {
			return
		}
		larkCfg = globalCfg
	} else {
		return
	}

	todayUsage, sevenDayUsage, sevenDayIsCycle := s.fetchOpenAIOAuthOverloadUsageStats(ctx, tracker, account)

	info := &OpenAIOAuthOverloadQuarantineNotifyInfo{
		AccountID:             account.ID,
		AccountName:           account.Name,
		ProxySummary:          formatAccountProxySummary(account),
		WeeklyUsedPercent:     extractAccountCodexWeeklyUsedPercent(account.Extra),
		TodayUsageStats:       todayUsage,
		SevenDayUsageStats:    sevenDayUsage,
		SevenDayWindowIsCycle: sevenDayIsCycle,
		Action:                decision.action,
		TriggerMode:           decision.triggerMode,
		OverloadedCount:       decision.overloadedCount,
		RouteRateLimitCount:   decision.routeRateLimitCount,
		TotalSamples:          decision.totalSamples,
		OverloadRate:          decision.overloadRate,
		ConsecutiveCount:      decision.consecutiveCount,
		WindowSeconds:         decision.windowSeconds,
		QuarantineUntil:       decision.quarantineUntil,
		QuarantineCount:       quarantineCount,
		Reason:                reason,
	}
	if err := larkSvc.SendOpenAIOAuthOverloadQuarantineCard(ctx, larkCfg, info); err != nil {
		// Never print raw webhook URL in logs.
		slog.Warn("openai_oauth_overload_quarantine_lark_send_failed",
			"account_id", account.ID,
			"custom_webhook", customWebhook != "",
			"webhook_masked", MaskLarkWebhookURL(larkCfg.WebhookURL),
			"error", SanitizeLarkWebhookError(err, larkCfg.WebhookURL),
		)
	}
}

func extractLarkWebhookSecretToken(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return ""
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath == "" {
		return ""
	}
	lastSlash := strings.LastIndex(cleanPath, "/")
	token := strings.TrimSpace(cleanPath[lastSlash+1:])
	if len(token) < 4 {
		return ""
	}
	return token
}

func sanitizeWebhookSecretsInText(text, rawURL, maskedURL, secretToken, maskedToken string) string {
	if rawURL != "" {
		text = strings.ReplaceAll(text, rawURL, maskedURL)
	}
	if secretToken != "" {
		text = strings.ReplaceAll(text, secretToken, maskedToken)
	}
	return text
}

// SanitizeLarkWebhookError strips any occurrence of the raw webhook URL and its
// trailing secret token segment from an error string so secrets never appear in
// structured logs.
func SanitizeLarkWebhookError(err error, webhookURL string) string {
	if err == nil {
		return ""
	}
	rawURL := strings.TrimSpace(webhookURL)
	masked := MaskLarkWebhookURL(rawURL)
	secretToken := extractLarkWebhookSecretToken(rawURL)
	maskedToken := ""
	if secretToken != "" {
		maskedToken = maskSecretToken(secretToken)
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr != nil {
		inner := ""
		if urlErr.Err != nil {
			inner = urlErr.Err.Error()
		}
		inner = sanitizeWebhookSecretsInText(inner, rawURL, masked, secretToken, maskedToken)
		return fmt.Sprintf("%s %q: %s", urlErr.Op, masked, inner)
	}
	msg := err.Error()
	return sanitizeWebhookSecretsInText(msg, rawURL, masked, secretToken, maskedToken)
}

// NewLarkServiceWithSafeWebhookTransport returns a LarkService whose default
// HTTP client uses safeDialContext (DNS-rebinding SSRF guard) and blocks redirects.
func NewLarkServiceWithSafeWebhookTransport() *LarkService {
	transport := &http.Transport{
		DialContext:           safeDialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: larkHTTPTimeout,
	}
	return &LarkService{
		httpClient: &http.Client{
			Timeout:   larkHTTPTimeout,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("lark webhook redirect blocked")
			},
		},
	}
}
