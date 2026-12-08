//go:build integration

package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/redeemcode"
	"github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestCreateWithEmailAliasGuardJoinsOuterTransaction 验证用户创建会加入调用方开启的
// 外部 ent 事务（注册流程“建用户 + 占用邀请码”原子性的基础）：
//   - 外层事务回滚后，用户与邀请码占用必须一并撤销（不得残留孤儿账号）；
//   - 外层事务提交后，用户与邀请码占用同时生效。
//
// 回归背景：此前 create() 通过 r.client.Tx(ctx) 自开事务且自行 Commit —— ent 的
// Client.Tx 不感知上下文事务（只检查 driver 类型），ErrTxStarted 分支实际是死代码，
// 导致外层事务包不住用户写入；并发注册同一邀请码时，败者用户的写入已自行提交，
// 即使注册被拒绝也会留下可登录的孤儿账号（1 个邀请码仍可生成任意数量账号）。
func TestCreateWithEmailAliasGuardJoinsOuterTransaction(t *testing.T) {
	client := testEntClient(t)
	userRepo := NewUserRepository(client, integrationDB)
	redeemRepo := NewRedeemCodeRepository(client)

	ctx := context.Background()

	// 清理：本测试会真实提交少量数据，确保不影响同包其它集成测试。
	var committedUserEmails []string
	var seededCodeIDs []int64
	t.Cleanup(func() {
		if len(committedUserEmails) > 0 {
			_, _ = client.User.Delete().Where(user.EmailIn(committedUserEmails...)).Exec(ctx)
		}
		if len(seededCodeIDs) > 0 {
			_, _ = client.RedeemCode.Delete().Where(redeemcode.IDIn(seededCodeIDs...)).Exec(ctx)
		}
	})

	seedCode := func(code string) int64 {
		_, err := client.RedeemCode.Create().
			SetCode(code).
			SetType(service.RedeemTypeInvitation).
			SetStatus(service.StatusUnused).
			SetValue(0).
			Save(ctx)
		require.NoError(t, err, "seed redeem code")
		c, err := client.RedeemCode.Query().Where(redeemcode.CodeEQ(code)).Only(ctx)
		require.NoError(t, err)
		seededCodeIDs = append(seededCodeIDs, c.ID)
		return c.ID
	}

	t.Run("rollback removes user and releases claim", func(t *testing.T) {
		codeID := seedCode("ITX-RACE-ROLLBACK-001")
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, tx)

		u := &service.User{
			Email:        "itx-rollback@example.com",
			PasswordHash: "test-password-hash",
			Role:         service.RoleUser,
			Status:       service.StatusActive,
			Balance:      0,
			Concurrency:  1,
		}
		require.NoError(t, userRepo.CreateWithEmailAliasGuard(txCtx, u))
		require.Greater(t, u.ID, int64(0), "create 应回填用户 ID")
		require.NoError(t, redeemRepo.Use(txCtx, codeID, u.ID))
		require.NoError(t, tx.Rollback())

		exists, err := userRepo.ExistsByEmail(ctx, "itx-rollback@example.com")
		require.NoError(t, err)
		require.False(t, exists, "回滚后不得残留孤儿用户")

		after, err := client.RedeemCode.Get(ctx, codeID)
		require.NoError(t, err)
		require.Equal(t, service.StatusUnused, after.Status, "回滚后邀请码应保持 unused")
	})

	t.Run("commit persists user and claim together", func(t *testing.T) {
		codeID := seedCode("ITX-RACE-COMMIT-001")
		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, tx)

		u := &service.User{
			Email:        "itx-commit@example.com",
			PasswordHash: "test-password-hash",
			Role:         service.RoleUser,
			Status:       service.StatusActive,
			Balance:      0,
			Concurrency:  1,
		}
		require.NoError(t, userRepo.CreateWithEmailAliasGuard(txCtx, u))
		require.NoError(t, redeemRepo.Use(txCtx, codeID, u.ID))
		require.NoError(t, tx.Commit())
		committedUserEmails = append(committedUserEmails, u.Email)

		exists, err := userRepo.ExistsByEmail(ctx, "itx-commit@example.com")
		require.NoError(t, err)
		require.True(t, exists, "提交后用户应存在")

		after, err := client.RedeemCode.Get(ctx, codeID)
		require.NoError(t, err)
		require.Equal(t, service.StatusUsed, after.Status, "提交后邀请码应为 used")
	})
}

type invitationClaimSettingRepoStub struct {
	values map[string]string
}

func (s *invitationClaimSettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	v, ok := s.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (s *invitationClaimSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	v, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (s *invitationClaimSettingRepoStub) Set(_ context.Context, key, value string) error {
	s.values[key] = value
	return nil
}

func (s *invitationClaimSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (s *invitationClaimSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	for k, v := range settings {
		s.values[k] = v
	}
	return nil
}

func (s *invitationClaimSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}

func (s *invitationClaimSettingRepoStub) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

type invitationClaimRefreshTokenCacheStub struct{}

func (invitationClaimRefreshTokenCacheStub) StoreRefreshToken(context.Context, string, *service.RefreshTokenData, time.Duration) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) GetRefreshToken(context.Context, string) (*service.RefreshTokenData, error) {
	return nil, nil
}

func (invitationClaimRefreshTokenCacheStub) DeleteRefreshToken(context.Context, string) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) DeleteUserRefreshTokens(context.Context, int64) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) DeleteTokenFamily(context.Context, string) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) AddToUserTokenSet(context.Context, int64, string, time.Duration) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) AddToFamilyTokenSet(context.Context, string, string, time.Duration) error {
	return nil
}

func (invitationClaimRefreshTokenCacheStub) GetFamilyTokenHashes(context.Context, string) ([]string, error) {
	return nil, nil
}

func (invitationClaimRefreshTokenCacheStub) IsTokenInFamily(context.Context, string, string) (bool, error) {
	return false, nil
}

func (invitationClaimRefreshTokenCacheStub) ConsumeRefreshToken(context.Context, string) (*service.RefreshTokenData, error) {
	return nil, nil
}

func (invitationClaimRefreshTokenCacheStub) GetUserTokenHashes(context.Context, int64) ([]string, error) {
	return nil, nil
}

// TestRegisterVerifiedOAuthEmailAccountConcurrentSingleUseInvitation verifies against real
// PostgreSQL that concurrent OAuth email registrations competing for the same single-use
// invitation code serialize via SELECT ... FOR UPDATE inside one transaction: exactly one
// succeeds, all others fail with ErrInvitationCodeInvalid, and zero orphan users are left.
func TestRegisterVerifiedOAuthEmailAccountConcurrentSingleUseInvitation(t *testing.T) {
	client := testEntClient(t)
	userRepo := NewUserRepository(client, integrationDB)
	redeemRepo := NewRedeemCodeRepository(client)
	ctx := context.Background()

	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "integration-test-secret",
			ExpireHour:               1,
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
		Default: config.DefaultConfig{
			UserBalance:     0,
			UserConcurrency: 1,
		},
	}
	settingSvc := service.NewSettingService(&invitationClaimSettingRepoStub{
		values: map[string]string{
			service.SettingKeyRegistrationEnabled:   "true",
			service.SettingKeyInvitationCodeEnabled: "true",
		},
	}, cfg)
	authSvc := service.NewAuthService(
		client,
		userRepo,
		redeemRepo,
		invitationClaimRefreshTokenCacheStub{},
		cfg,
		settingSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
	)

	codeStr := fmt.Sprintf("ITX-OAUTH-RACE-%d", time.Now().UnixNano()%1_000_000_000)
	seeded, err := client.RedeemCode.Create().
		SetCode(codeStr).
		SetType(service.RedeemTypeInvitation).
		SetStatus(service.StatusUnused).
		SetValue(0).
		Save(ctx)
	require.NoError(t, err)

	const workers = 8
	emails := make([]string, workers)
	for i := 0; i < workers; i++ {
		emails[i] = fmt.Sprintf("itx-oauth-race-%d-%d@example.com", time.Now().UnixNano(), i)
	}
	t.Cleanup(func() {
		_, _ = client.RedeemCode.Delete().Where(redeemcode.IDEQ(seeded.ID)).Exec(ctx)
		_, _ = client.User.Delete().Where(user.EmailIn(emails...)).Exec(ctx)
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var winners []*service.User
	var errs []error

	for i := 0; i < workers; i++ {
		email := emails[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, created, callErr := authSvc.RegisterVerifiedOAuthEmailAccount(ctx, email, "secret-123", codeStr, "github")
			mu.Lock()
			defer mu.Unlock()
			if callErr != nil {
				errs = append(errs, callErr)
			} else if created != nil {
				winners = append(winners, created)
			}
		}()
	}
	close(start)
	wg.Wait()

	require.Len(t, winners, 1, "exactly one concurrent OAuth registration must win the invitation code")
	require.Len(t, errs, workers-1)
	for _, callErr := range errs {
		require.ErrorIs(t, callErr, service.ErrInvitationCodeInvalid)
	}

	persistedCount, err := client.User.Query().Where(user.EmailIn(emails...)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, persistedCount, "losing concurrent registrations must roll back completely with zero orphan users")

	afterCode, err := client.RedeemCode.Get(ctx, seeded.ID)
	require.NoError(t, err)
	require.Equal(t, service.StatusUsed, afterCode.Status)
	require.NotNil(t, afterCode.UsedBy)
	require.Equal(t, winners[0].ID, *afterCode.UsedBy)
}
