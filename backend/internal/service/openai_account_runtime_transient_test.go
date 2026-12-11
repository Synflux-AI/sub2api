package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type transientCooldownAccountRepo struct {
	AccountRepository
}

func (transientCooldownAccountRepo) SetOverloaded(context.Context, int64, time.Time) error {
	return nil
}

type modelTransientCooldownAdminRepoStub struct {
	AccountRepository
	account          *Account
	accounts         []*Account
	updateExtraCalls int
	bulkUpdateCalls  int
}

func (r *modelTransientCooldownAdminRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account != nil && r.account.ID == id {
		return r.account, nil
	}
	for _, acc := range r.accounts {
		if acc != nil && acc.ID == id {
			return acc, nil
		}
	}
	return nil, ErrAccountNotFound
}

func (r *modelTransientCooldownAdminRepoStub) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		if acc, err := r.GetByID(context.Background(), id); err == nil && acc != nil {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *modelTransientCooldownAdminRepoStub) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.updateExtraCalls++
	return nil
}

func (r *modelTransientCooldownAdminRepoStub) BulkUpdate(_ context.Context, ids []int64, _ AccountBulkUpdate) (int64, error) {
	r.bulkUpdateCalls++
	return int64(len(ids)), nil
}

func TestHandleOpenAITransientError_BlocksOnlyRequestedModel(t *testing.T) {
	svc := &OpenAIGatewayService{}
	svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	account := &Account{
		ID:       5105,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
	}

	firstShouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"Upstream request failed","type":"upstream_error"}}`), "gpt-5.5")
	secondShouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"Upstream request failed","type":"upstream_error"}}`), "gpt-5.5")

	require.False(t, firstShouldDisable)
	require.False(t, secondShouldDisable)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.6-terra"))
}

func TestHandleOpenAITransientError_TransientStatusesUseModelScope(t *testing.T) {
	for _, statusCode := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 520, 521, 522, 523, 524} {
		t.Run(http.StatusText(statusCode), func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
			account := &Account{
				ID:       int64(5100 + statusCode),
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
			}

			firstShouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, statusCode, http.Header{}, []byte(`{"error":{"message":"temporary upstream failure"}}`), "gpt-5.5")
			secondShouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, statusCode, http.Header{}, []byte(`{"error":{"message":"temporary upstream failure"}}`), "gpt-5.5")

			require.False(t, firstShouldDisable)
			require.False(t, secondShouldDisable)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "status %d must not block the whole account", statusCode)
			require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"), "status %d should block the failing model", statusCode)
		})
	}
}

func TestHandleOpenAITransientError_529RemainsOverloadOnly(t *testing.T) {
	require.False(t, shouldCooldownOpenAITransientUpstreamError(529, []byte(`{"error":{"message":"overloaded"}}`)))
}

func TestHandleOpenAITransientError_CanonicalModelIsNotMappedTwice(t *testing.T) {
	svc := &OpenAIGatewayService{}
	svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	account := &Account{
		ID:       5107,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"public-alias": "upstream-a",
				"upstream-a":   "upstream-b",
			},
		},
	}
	canonicalModel := account.GetMappedModel("public-alias")
	require.Equal(t, "upstream-a", canonicalModel)

	for range 2 {
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"temporary upstream failure"}}`), canonicalModel)
	}

	require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "public-alias"))
	svc.ReportOpenAIAccountScheduleResult(account, canonicalModel, true, nil)
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "public-alias"))
}

func TestHandleOpenAITransientError_DoesNotBlockParameter400(t *testing.T) {
	svc := &OpenAIGatewayService{}
	svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	account := &Account{
		ID:       5103,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
	}

	shouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, []byte(`{"error":{"message":"Invalid type for input[0].arguments"}}`), "gpt-5.5")

	require.False(t, shouldDisable)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
}

func TestHandleOpenAITransientError_HardDisableStillBlocksWholeAccount(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 5106, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	svc.BlockAccountScheduling(account, time.Now().Add(time.Minute), "upstream_disable")

	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.5"))
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.6-sol"))
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestAccountIsOpenAIModelTransientCooldownEnabled(t *testing.T) {
	var nilAccount *Account
	require.False(t, nilAccount.IsOpenAIModelTransientCooldownEnabled())

	cases := []struct {
		name    string
		account *Account
		want    bool
	}{
		{
			name:    "openai apikey default nil extra is enabled",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			want:    true,
		},
		{
			name:    "openai apikey explicit true is enabled",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: true}},
			want:    true,
		},
		{
			name:    "openai apikey explicit false is disabled",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}},
			want:    false,
		},
		{
			name:    "openai apikey malformed string falls back to enabled",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: "false"}},
			want:    true,
		},
		{
			name:    "openai oauth ignores apikey-only switch",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}},
			want:    true,
		},
		{
			name:    "non-openai ignores openai switch",
			account: &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Extra: map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}},
			want:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.account.IsOpenAIModelTransientCooldownEnabled())
		})
	}
}

func TestHandleOpenAITransientError_DisabledSwitchSkipsCooldownIncludingPoolMode502(t *testing.T) {
	t.Run("pool mode 502 with default enabled still triggers cooldown", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
		account := &Account{
			ID:          5120,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"pool_mode": true},
		}

		for range 3 {
			shouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"EOF"}}`), "gpt-5.5")
			require.False(t, shouldDisable)
		}

		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
		require.Equal(t, 1, svc.getOpenAIAccountModelTransientState().activeBlockCount(time.Now()))
	})

	t.Run("pool mode 502 with explicit disabled skips cooldown", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
		account := &Account{
			ID:          5121,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Credentials: map[string]any{"pool_mode": true},
			Extra: map[string]any{
				AccountExtraOpenAIModelTransientCooldownEnabledKey: false,
			},
		}

		for range 3 {
			shouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"EOF"}}`), "gpt-5.5")
			require.False(t, shouldDisable)
		}

		require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.5"))
		require.Zero(t, svc.getOpenAIAccountModelTransientState().activeBlockCount(time.Now()))
	})

	t.Run("disabling switch unblocks existing in-memory cooldown but keeps account hard block", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		svc.rateLimitService = NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
		account := &Account{
			ID:       5122,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
		}

		for range 2 {
			svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadGateway, http.Header{}, []byte(`{"error":{"message":"temporary failure"}}`), "gpt-5.5")
		}
		require.True(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
		require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.5"))

		account.Extra = map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}
		require.False(t, svc.isOpenAIAccountModelRuntimeBlocked(account, "gpt-5.5"))
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.5"))

		// Account-level persisted cooldown + runtime block must still be enforced.
		resetAt := time.Now().Add(time.Minute)
		account.RateLimitResetAt = &resetAt
		svc.BlockAccountScheduling(account, resetAt, "rate_limit")
		require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(context.Background(), account, "gpt-5.5"))
	})
}

func TestValidateAndBulkUpdateOpenAIModelTransientCooldownExtra(t *testing.T) {
	require.NoError(t, ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeAPIKey, nil))
	require.NoError(t, ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeAPIKey, map[string]any{}))
	require.NoError(t, ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeAPIKey, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: true}))
	require.NoError(t, ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeAPIKey, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}))

	err := ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeAPIKey, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: "false"})
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))

	err = ValidateOpenAIModelTransientCooldownExtra(PlatformOpenAI, AccountTypeOAuth, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false})
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))

	err = ValidateOpenAIModelTransientCooldownExtra(PlatformAnthropic, AccountTypeAPIKey, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false})
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))

	t.Run("bulk update rejects malformed value", func(t *testing.T) {
		repo := &modelTransientCooldownAdminRepoStub{account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}
		svc := &adminServiceImpl{accountRepo: repo}
		res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			AccountIDs: []int64{1},
			Extra:      map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: "nope"},
		})
		require.Nil(t, res)
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Zero(t, repo.bulkUpdateCalls)
	})

	t.Run("bulk update rejects non-apikey target", func(t *testing.T) {
		repo := &modelTransientCooldownAdminRepoStub{accounts: []*Account{
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
		}}
		svc := &adminServiceImpl{accountRepo: repo}
		res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			AccountIDs: []int64{1, 2},
			Extra:      map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false},
		})
		require.Nil(t, res)
		var appErr *infraerrors.ApplicationError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, "OPENAI_BULK_TARGET_INVALID", appErr.Reason)
		require.Zero(t, repo.bulkUpdateCalls)
	})

	t.Run("bulk update accepts openai apikey targets", func(t *testing.T) {
		repo := &modelTransientCooldownAdminRepoStub{accounts: []*Account{
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
			{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		}}
		svc := &adminServiceImpl{accountRepo: repo}
		res, err := svc.BulkUpdateAccounts(context.Background(), &BulkUpdateAccountsInput{
			AccountIDs: []int64{1, 2},
			Extra:      map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false},
		})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, 1, repo.bulkUpdateCalls)
	})

	t.Run("update account extra rejects non-apikey and malformed values", func(t *testing.T) {
		repo := &modelTransientCooldownAdminRepoStub{account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}
		svc := &adminServiceImpl{accountRepo: repo}
		err := svc.UpdateAccountExtra(context.Background(), 3, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false})
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Zero(t, repo.updateExtraCalls)

		apiKeyRepo := &modelTransientCooldownAdminRepoStub{account: &Account{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}
		apiKeySvc := &adminServiceImpl{accountRepo: apiKeyRepo}
		require.NoError(t, apiKeySvc.UpdateAccountExtra(context.Background(), 4, map[string]any{AccountExtraOpenAIModelTransientCooldownEnabledKey: false}))
		require.Equal(t, 1, apiKeyRepo.updateExtraCalls)
	})
}
