//go:build unit

package repository

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type secP0SettingRepoStub struct {
	values map[string]string
}

func (s *secP0SettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	v, ok := s.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: v}, nil
}

func (s *secP0SettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	v, ok := s.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return v, nil
}

func (s *secP0SettingRepoStub) Set(_ context.Context, key, value string) error {
	if s.values == nil {
		s.values = map[string]string{}
	}
	s.values[key] = value
	return nil
}

func (s *secP0SettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (s *secP0SettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	if s.values == nil {
		s.values = map[string]string{}
	}
	for k, v := range settings {
		s.values[k] = v
	}
	return nil
}

func (s *secP0SettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	return s.values, nil
}

func (s *secP0SettingRepoStub) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

type secP0UserRepoStub struct {
	service.UserRepository
	users         map[int64]*service.User
	existingEmail map[string]*service.User
}

func (s *secP0UserRepoStub) GetByID(_ context.Context, id int64) (*service.User, error) {
	if u, ok := s.users[id]; ok {
		return u, nil
	}
	return nil, service.ErrUserNotFound
}

func (s *secP0UserRepoStub) GetByEmail(_ context.Context, email string) (*service.User, error) {
	if u, ok := s.existingEmail[email]; ok {
		return u, nil
	}
	return nil, service.ErrUserNotFound
}

func (s *secP0UserRepoStub) ExistsByEmail(_ context.Context, email string) (bool, error) {
	_, ok := s.existingEmail[email]
	return ok, nil
}

func (s *secP0UserRepoStub) ExistsByEmailAlias(_ context.Context, email string) (bool, error) {
	_, ok := s.existingEmail[email]
	return ok, nil
}

func newMockHTTPEmailServer(t *testing.T, delay time.Duration) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		sends.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &sends
}

func httpEmailSettings(baseURL string) map[string]string {
	return map[string]string{
		service.SettingKeyRegistrationEnabled: "true",
		service.SettingKeyEmailVerifyEnabled:  "true",
		service.SettingKeyEmailTransport:      service.EmailTransportHTTP,
		service.SettingKeyEmailHTTPBaseURL:    baseURL,
		service.SettingKeyEmailHTTPAccountID:  "acct-test",
		service.SettingKeyEmailHTTPToken:      "tok-test",
		service.SettingKeySMTPFrom:            "noreply@example.com",
		service.SettingKeySMTPFromName:        "Sub2API",
		service.SettingKeySiteName:            "Sub2API",
	}
}

func TestSecurityP0_VerifyCodeNamespacesStrictlyIsolated(t *testing.T) {
	cache, mr, _ := newMiniredisEmailCache(t)
	ctx := context.Background()
	srv, _ := newMockHTTPEmailServer(t, 0)
	settingRepo := &secP0SettingRepoStub{values: httpEmailSettings(srv.URL)}
	emailSvc := service.NewEmailService(settingRepo, cache)

	email := "victim@example.com"
	bindKeyUser1 := service.EmailBindVerifyCodeKey(1, email)
	require.NoError(t, emailSvc.SendVerifyCodeWithKey(ctx, bindKeyUser1, email, "Sub2API"))

	// Confirm the exact isolated Redis key exists and register key does NOT exist.
	require.True(t, mr.Exists("verify_code:bind:1:victim@example.com"))
	require.False(t, mr.Exists("verify_code:register:victim@example.com"))

	stored, err := cache.GetVerificationCode(ctx, bindKeyUser1)
	require.NoError(t, err)
	require.NotNil(t, stored)

	// Cross-namespace replay MUST fail:
	// 1. Bind code cannot be used for public registration.
	require.ErrorIs(t, emailSvc.VerifyCode(ctx, email, stored.Code), service.ErrInvalidVerifyCode)
	// 2. User 1's bind code cannot be used by User 2.
	require.ErrorIs(t, emailSvc.VerifyCodeWithKey(ctx, service.EmailBindVerifyCodeKey(2, email), stored.Code), service.ErrInvalidVerifyCode)
	// 3. Bind code cannot be used for pending OAuth signup.
	require.ErrorIs(t, emailSvc.VerifyCodeWithKey(ctx, service.OAuthPendingVerifyCodeKey(email), stored.Code), service.ErrInvalidVerifyCode)
	// 4. Bind code cannot be used for TOTP verification.
	require.ErrorIs(t, emailSvc.VerifyCodeWithKey(ctx, service.TotpVerifyCodeKey(1, email), stored.Code), service.ErrInvalidVerifyCode)

	// Validating within its own namespace succeeds and consumes the code.
	require.NoError(t, emailSvc.VerifyCodeWithKey(ctx, bindKeyUser1, stored.Code))
	require.False(t, mr.Exists("verify_code:bind:1:victim@example.com"))

	// Register code likewise cannot be replayed in bind/oauth/totp namespaces.
	require.NoError(t, emailSvc.SendVerifyCode(ctx, email, "Sub2API"))
	require.True(t, mr.Exists("verify_code:register:victim@example.com"))
	regStored, err := cache.GetVerificationCode(ctx, service.RegisterVerifyCodeKey(email))
	require.NoError(t, err)
	require.ErrorIs(t, emailSvc.VerifyCodeWithKey(ctx, bindKeyUser1, regStored.Code), service.ErrInvalidVerifyCode)
	require.ErrorIs(t, emailSvc.VerifyCodeWithKey(ctx, service.OAuthPendingVerifyCodeKey(email), regStored.Code), service.ErrInvalidVerifyCode)
	require.NoError(t, emailSvc.VerifyCode(ctx, email, regStored.Code))
}

func TestSecurityP0_SendVerifyCodeAsync_ConcurrentLockAndAntiEnumeration(t *testing.T) {
	cache, mr, _ := newMiniredisEmailCache(t)
	ctx := context.Background()
	srv, sends := newMockHTTPEmailServer(t, 20*time.Millisecond)
	settingRepo := &secP0SettingRepoStub{values: httpEmailSettings(srv.URL)}
	cfg := &config.Config{
		Server: config.ServerConfig{Mode: "release"},
		JWT:    config.JWTConfig{Secret: "test-secret", ExpireHour: 1},
	}
	settingSvc := service.NewSettingService(settingRepo, cfg)
	emailSvc := service.NewEmailService(settingRepo, cache)
	queueSvc := service.NewEmailQueueService(emailSvc, 4)
	t.Cleanup(queueSvc.Stop)

	userRepo := &secP0UserRepoStub{
		existingEmail: map[string]*service.User{
			"existing@example.com": {ID: 99, Email: "existing@example.com", Status: service.StatusActive},
		},
	}
	authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, settingSvc, emailSvc, nil, queueSvc, nil, nil, nil, nil)

	// 1. Concurrent 20-way race on a new email: only 1 acquires SET NX EX 60 lock; 19 get ErrVerifyCodeTooFrequent.
	const workers = 20
	var succeeded, tooFrequent atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := authSvc.SendVerifyCodeAsync(ctx, "race@example.com")
			switch {
			case err == nil && res != nil && res.Countdown == 60:
				succeeded.Add(1)
			case errors.Is(err, service.ErrVerifyCodeTooFrequent):
				tooFrequent.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	require.Equal(t, int32(1), succeeded.Load())
	require.Equal(t, int32(workers-1), tooFrequent.Load())
	require.True(t, mr.Exists("verify_code_cooldown:register:race@example.com"))
	require.Eventually(t, func() bool { return sends.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
	// Confirm no second email was ever dispatched.
	time.Sleep(80 * time.Millisecond)
	require.Equal(t, int32(1), sends.Load())

	// 2. Anti-enumeration: existing email returns identical Countdown=60 response,
	// acquires cooldown lock, and dispatches ZERO emails.
	res, err := authSvc.SendVerifyCodeAsync(ctx, "existing@example.com")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, 60, res.Countdown)
	require.True(t, mr.Exists("verify_code_cooldown:register:existing@example.com"))

	// Immediate retry on existing email also hits cooldown (consistent behavior).
	_, err = authSvc.SendVerifyCodeAsync(ctx, "existing@example.com")
	require.ErrorIs(t, err, service.ErrVerifyCodeTooFrequent)

	time.Sleep(80 * time.Millisecond)
	require.Equal(t, int32(1), sends.Load(), "existing email must not trigger outbound email")
}

func TestSecurityP0_SendEmailIdentityBindCode_ConcurrentRateLimitAndCooldown(t *testing.T) {
	cache, _, _ := newMiniredisEmailCache(t)
	ctx := context.Background()
	srv, sends := newMockHTTPEmailServer(t, 25*time.Millisecond)
	settingRepo := &secP0SettingRepoStub{values: httpEmailSettings(srv.URL)}
	cfg := &config.Config{
		Server: config.ServerConfig{Mode: "release"},
		JWT:    config.JWTConfig{Secret: "test-secret", ExpireHour: 1},
	}
	settingSvc := service.NewSettingService(settingRepo, cfg)
	emailSvc := service.NewEmailService(settingRepo, cache)
	userRepo := &secP0UserRepoStub{
		users: map[int64]*service.User{
			10: {ID: 10, Email: "u10@linuxdo-connect.invalid", Status: service.StatusActive},
			20: {ID: 20, Email: "u20@linuxdo-connect.invalid", Status: service.StatusActive},
		},
		existingEmail: map[string]*service.User{},
	}
	authSvc := service.NewAuthService(nil, userRepo, nil, nil, cfg, settingSvc, emailSvc, nil, nil, nil, nil, nil, nil)

	// 1. Concurrent bombing across 20 distinct target emails by user 10 -> strictly capped at 5/hour.
	const bombingWorkers = 20
	var bombOK, bombLimited atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < bombingWorkers; i++ {
		wg.Add(1)
		target := fmt.Sprintf("target-%d@example.com", i)
		go func(email string) {
			defer wg.Done()
			<-start
			err := authSvc.SendEmailIdentityBindCode(ctx, 10, email)
			switch {
			case err == nil:
				bombOK.Add(1)
			case errors.Is(err, service.ErrBindCodeUserRateLimit):
				bombLimited.Add(1)
			default:
				t.Errorf("unexpected error for %s: %v", email, err)
			}
		}(target)
	}
	close(start)
	wg.Wait()

	require.Equal(t, int32(5), bombOK.Load())
	require.Equal(t, int32(bombingWorkers-5), bombLimited.Load())
	require.Equal(t, int32(5), sends.Load())

	// 2. Concurrent same-email race by user 20 -> only 1 succeeds, rest hit 60s cooldown lock.
	const sameWorkers = 15
	var sameOK, sameCooldown atomic.Int32
	startSame := make(chan struct{})
	for i := 0; i < sameWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startSame
			err := authSvc.SendEmailIdentityBindCode(ctx, 20, "same@example.com")
			switch {
			case err == nil:
				sameOK.Add(1)
			case errors.Is(err, service.ErrVerifyCodeTooFrequent):
				sameCooldown.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(startSame)
	wg.Wait()

	require.Equal(t, int32(1), sameOK.Load())
	require.Equal(t, int32(sameWorkers-1), sameCooldown.Load())
	require.Equal(t, int32(6), sends.Load())
}

type secP0NotificationRepo struct {
	service.UserRepository
	*NotificationEmailRepository
}

func (*secP0NotificationRepo) ReserveNotificationCode(context.Context, int64, string, string, time.Duration) (string, error) {
	return "test-request", nil
}

func TestSecurityP0_SendNotifyEmailCode_ReserveBeforeSendPreventsTOCTOU(t *testing.T) {
	cache, _, _ := newMiniredisEmailCache(t)
	ctx := context.Background()
	srv, sends := newMockHTTPEmailServer(t, 40*time.Millisecond)
	settingRepo := &secP0SettingRepoStub{values: httpEmailSettings(srv.URL)}
	emailSvc := service.NewEmailService(settingRepo, cache)
	userSvc := service.NewUserService(&secP0NotificationRepo{}, nil, nil, nil)

	// 1. Concurrent 20-way distinct-email race with slow 40ms SMTP/HTTP send -> strictly capped at 5.
	const workers = 20
	var okCount, rateLimited atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		email := fmt.Sprintf("notify-%d@example.com", i)
		go func(target string) {
			defer wg.Done()
			<-start
			err := userSvc.SendNotifyEmailCode(ctx, 42, target, emailSvc, cache)
			switch {
			case err == nil:
				okCount.Add(1)
			case errors.Is(err, service.ErrNotifyCodeUserRateLimit):
				rateLimited.Add(1)
			default:
				t.Errorf("unexpected error for %s: %v", target, err)
			}
		}(email)
	}
	close(start)
	wg.Wait()

	require.Equal(t, int32(5), okCount.Load())
	require.Equal(t, int32(workers-5), rateLimited.Load())
	require.Equal(t, int32(5), sends.Load())

	// 2. Concurrent same-email race for another user -> strictly capped at 1 via atomic cooldown lock.
	const sameWorkers = 15
	var sameOK, sameCooldown atomic.Int32
	startSame := make(chan struct{})
	for i := 0; i < sameWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startSame
			err := userSvc.SendNotifyEmailCode(ctx, 43, "same-notify@example.com", emailSvc, cache)
			switch {
			case err == nil:
				sameOK.Add(1)
			case errors.Is(err, service.ErrVerifyCodeTooFrequent):
				sameCooldown.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(startSame)
	wg.Wait()

	require.Equal(t, int32(1), sameOK.Load())
	require.Equal(t, int32(sameWorkers-1), sameCooldown.Load())
	require.Equal(t, int32(6), sends.Load())
	legacy, err := cache.GetNotifyVerifyCode(ctx, "same-notify@example.com")
	require.Error(t, err)
	require.Nil(t, legacy)
}
