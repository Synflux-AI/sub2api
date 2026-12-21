package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type alertStats struct {
	attempts     map[string]int
	delivered    map[string]int
	active, peak int
	quotaAt      time.Duration
}

type alertTransport struct {
	alertStats
	mu       sync.Mutex
	started  time.Time
	timeouts map[string]bool
	failure  string
}

func (transport *alertTransport) snapshotAfter(delay time.Duration) alertStats {
	time.Sleep(delay)
	synctest.Wait()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	stats := transport.alertStats
	stats.attempts = maps.Clone(stats.attempts)
	stats.delivered = maps.Clone(stats.delivered)
	return stats
}

func (transport *alertTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	defer func() { _ = request.Body.Close() }()
	var message httpEmailSendRequest
	if err := json.NewDecoder(request.Body).Decode(&message); err != nil {
		return nil, err
	}
	transport.mu.Lock()
	transport.attempts[message.To]++
	if message.To == "admin@example.com" {
		transport.quotaAt = time.Since(transport.started)
	} else {
		transport.active++
		transport.peak = max(transport.peak, transport.active)
		defer func() { transport.mu.Lock(); transport.active--; transport.mu.Unlock() }()
	}
	transport.mu.Unlock()
	if transport.timeouts[message.To] {
		<-request.Context().Done()
		return nil, request.Context().Err()
	}
	select {
	case <-request.Context().Done():
		return nil, request.Context().Err()
	case <-time.After(3 * time.Second):
	}
	if message.To == transport.failure {
		return nil, errors.New("simulated transport failure")
	}
	transport.mu.Lock()
	transport.delivered[message.To]++
	transport.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true}`)), Header: make(http.Header)}, nil
}

func TestUsageNotificationsIndependentDelivery(t *testing.T) {
	for _, scenario := range []string{"slow", "failure", "first-wave-timeout", "built-in", "unsubscribe", "saturated"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				settings := newNotificationEmailMemorySettingRepo()
				require.NoError(t, settings.SetMultiple(ctx, map[string]string{
					SettingKeyEmailTransport:            EmailTransportHTTP,
					SettingKeyEmailHTTPBaseURL:          "https://mail.example.com",
					SettingKeyEmailHTTPAccountID:        "test",
					SettingKeyEmailHTTPToken:            "test",
					SettingKeySMTPFrom:                  "notify@example.com",
					SettingKeyBalanceLowNotifyEnabled:   "true",
					SettingKeyBalanceLowNotifyThreshold: "10",
					SettingKeyAccountQuotaNotifyEnabled: "true",
					SettingKeyAccountQuotaNotifyEmails:  `[{"email":"admin@example.com","verified":true}]`,
				}))
				user := &User{ID: 42, SignupSource: "email", Email: "primary@example.com", BalanceNotifyEnabled: true}
				expected := map[string]int{user.Email: 1, "admin@example.com": 1}
				for index := range 10 {
					email := fmt.Sprintf("extra-%d@example.com", index)
					user.BalanceNotifyExtraEmails = append(user.BalanceNotifyExtraEmails, NotifyEmailEntry{Email: email, Verified: true})
					expected[email] = 1
				}
				transport := &alertTransport{alertStats: alertStats{attempts: map[string]int{}, delivered: map[string]int{}}, started: time.Now()}
				if scenario == "failure" {
					transport.timeouts = map[string]bool{user.Email: true}
					transport.failure = "extra-1@example.com"
				}
				if scenario == "first-wave-timeout" {
					transport.timeouts = map[string]bool{user.Email: true, "extra-0@example.com": true, "extra-1@example.com": true}
				}
				if scenario == "unsubscribe" {
					address := "extra-0@example.com"
					require.NoError(t, settings.Set(ctx, notificationEmailPreferenceKey(NotificationEmailEventBalanceLow, address), "unsubscribed"))
					delete(expected, address)
				}
				mailer := NewEmailService(settings, nil)
				mailer.httpClient = &http.Client{Transport: transport}
				alerts := NewBalanceNotifyService(mailer, settings, nil)
				defer alerts.usageNotifications.cancel()
				defer alerts.quotaNotifications.cancel()
				if scenario != "built-in" {
					alerts.SetNotificationEmailService(NewNotificationEmailService(settings, mailer))
				}
				account := &Account{ID: 7, Type: AccountTypeAPIKey, Name: "test", Extra: map[string]any{"quota_daily_limit": 100.0, "quota_notify_daily_enabled": true, "quota_notify_daily_threshold": 10.0}}
				params := &postUsageBillingParams{User: user, Account: account, Cost: &CostBreakdown{TotalCost: 2, ActualCost: 2}, AccountRateMultiplier: 1, DeductionKey: "test-crossing"}
				balance := 9.0
				result := &UsageBillingApplyResult{NewBalance: &balance, QuotaState: &AccountQuotaState{DailyUsed: 91, DailyLimit: 100}}
				submit := func() { alerts.submitUsageNotifications(params, &billingDeps{balanceNotifyService: alerts}, result) }
				if scenario == "saturated" {
					for range usageNotificationWorkers {
						require.True(t, alerts.usageNotifications.submit(func(ctx context.Context) { <-ctx.Done() }))
					}
					synctest.Wait()
					for range usageNotificationQueueSize {
						require.True(t, alerts.usageNotifications.submit(func(context.Context) {}))
					}
					submit()
					stats := transport.snapshotAfter(4 * time.Second)
					require.Equal(t, uint64(1), alerts.usageNotifications.dropped.Load())
					require.Equal(t, map[string]int{"admin@example.com": 1}, stats.delivered)
					return
				}
				submit()
				stats := transport.snapshotAfter(0)
				require.Equal(t, 1, stats.attempts["admin@example.com"])
				require.Zero(t, stats.quotaAt)
				stats = transport.snapshotAfter(16 * time.Second)
				if scenario == "first-wave-timeout" {
					require.Equal(t, 3, stats.active)
					require.Equal(t, 1, stats.delivered["admin@example.com"])
					stats = transport.snapshotAfter(25 * time.Second)
				}
				require.Equal(t, expected, stats.attempts)
				require.Equal(t, balanceDeliveryConcurrency, stats.peak)
				for address := range transport.timeouts {
					delete(expected, address)
				}
				if scenario == "failure" {
					delete(expected, transport.failure)
					require.Equal(t, 1, stats.active)
					stats = transport.snapshotAfter(15 * time.Second)
					require.Equal(t, 1, stats.attempts[user.Email])
					require.Equal(t, 1, stats.attempts[transport.failure])
				}
				require.Zero(t, stats.active)
				require.Equal(t, expected, stats.delivered)
				if scenario == "slow" {
					submit()
					require.Equal(t, expected, transport.snapshotAfter(0).attempts)
				}
			})
		})
	}
}
