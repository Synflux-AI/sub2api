package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type fakeAccountTestLogRepo struct {
	rows []AccountTestLog
	err  error
}

func (r *fakeAccountTestLogRepo) Create(ctx context.Context, e *AccountTestLog) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if r.err != nil {
		return r.err
	}
	r.rows = append(r.rows, *e)
	return nil
}

type testLogAccountRepo struct {
	AccountRepository
	account *Account
}

func (r testLogAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.account == nil || r.account.ID != id {
		return nil, errors.New("not found")
	}
	return r.account, nil
}

func (r testLogAccountRepo) SetError(context.Context, int64, string) error { return nil }

func newTestLogImageAccount() *Account {
	return &Account{
		ID:       71,
		Name:     "image-acc",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "test-api-key",
			"base_url": "https://image-upstream.example/v1",
		},
	}
}

func runLoggedAccountTest(t *testing.T, ctx context.Context, upstream *httpUpstreamRecorder, account *Account, opts AccountTestOptions) (*fakeAccountTestLogRepo, *gin.Context, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/71/test", nil).WithContext(ctx)
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{
		accountRepo:  testLogAccountRepo{account: account},
		httpUpstream: upstream,
		cfg:          &config.Config{},
		testLogRepo:  repo,
	}
	err := svc.TestAccountConnection(c, 71, "gpt-image-2", "draw a cat", "", opts)
	return repo, c, err
}

func TestAccountTestLog_SuccessWritesOneRowWithoutDataURL(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"b64_json":"aGVsbG8=","revised_prompt":"a cat"}]}`)),
	}}
	repo, c, err := runLoggedAccountTest(t, context.Background(), upstream, newTestLogImageAccount(),
		AccountTestOptions{OperatorID: 9, OperatorEmail: "alice@example.com", ImageDataURL: "data:image/png;base64,QUJD"})
	require.NoError(t, err)
	require.Len(t, repo.rows, 1)
	row := repo.rows[0]
	require.Equal(t, AccountTestLogStatusSuccess, row.Status)
	require.Equal(t, AccountTestLogSourceManual, row.Source)
	require.Equal(t, "image-acc", row.AccountName)
	require.Equal(t, PlatformOpenAI, row.Platform)
	require.Equal(t, "gpt-image-2", row.Model)
	require.Equal(t, "alice@example.com", row.OperatorEmail)
	require.Equal(t, int64(9), *row.OperatorID)
	require.Empty(t, row.ErrorMessage)
	require.Contains(t, row.ResponseText, "返回图片 1 张")
	require.Contains(t, row.Prompt, "draw a cat")
	require.Contains(t, row.Prompt, "附带图片")
	for _, s := range []string{row.ResponseText, row.Prompt} {
		require.NotContains(t, s, "base64")
	}
	require.False(t, row.StartedAt.IsZero())
	_ = c
}

func TestAccountTestLog_FailureRedactsCredentials(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"invalid key"},"api_key":"sk-secret-abcdef123456"}`)),
	}}
	repo, _, err := runLoggedAccountTest(t, context.Background(), upstream, newTestLogImageAccount(), AccountTestOptions{})
	require.Error(t, err)
	require.Len(t, repo.rows, 1)
	row := repo.rows[0]
	require.Equal(t, AccountTestLogStatusFailed, row.Status)
	require.NotEmpty(t, row.ErrorMessage)
	require.Contains(t, row.ErrorMessage, "invalid key")
	require.NotContains(t, row.ErrorMessage, "sk-secret-abcdef123456")
	require.Nil(t, row.OperatorID)
}

func TestAccountTestLog_CancelledStillWritesFailedRow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	upstream := &httpUpstreamRecorder{err: context.Canceled}
	repo, _, err := runLoggedAccountTest(t, ctx, upstream, newTestLogImageAccount(), AccountTestOptions{})
	require.Error(t, err)
	require.Len(t, repo.rows, 1)
	require.Equal(t, AccountTestLogStatusFailed, repo.rows[0].Status)
	require.Equal(t, accountTestLogCancelledReason, repo.rows[0].ErrorMessage)
}

func TestAccountTestLog_SkipsSyntheticAccountAndSurvivesWriteFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		return c
	}
	synthetic := &Account{ID: 5, Name: "ui", Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{"synthetic_ui_test": true}}
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{accountRepo: testLogAccountRepo{account: synthetic}, testLogRepo: repo}
	require.NoError(t, svc.TestAccountConnection(newCtx(), 5, "", "", ""))
	require.Empty(t, repo.rows)

	// 写库失败不影响测试结果：账号不存在照常返回错误，存档失败只打日志。
	repo.err = errors.New("db down")
	svc.accountRepo = testLogAccountRepo{}
	c := newCtx()
	err := svc.TestAccountConnection(c, 6, "", "", "")
	require.EqualError(t, err, "Account not found")
	_ = c
}

func TestAccountTestLog_BackgroundIsScheduled(t *testing.T) {
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{accountRepo: testLogAccountRepo{}, testLogRepo: repo}
	result, err := svc.RunTestBackground(context.Background(), 8, "")
	require.NoError(t, err)
	require.Len(t, repo.rows, 1)
	require.Equal(t, AccountTestLogSourceScheduled, repo.rows[0].Source)
	require.Equal(t, "failed", result.Status)
}

func TestAccountTestLog_RedactsCredentialShapes(t *testing.T) {
	for _, tc := range []struct{ in, secret string }{
		{"upstream said: Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secretpart", "secretpart"},
		{"bad header x-api-key: key-abcdef123456", "key-abcdef123456"},
		{"bad header x-goog-api-key=goog-abcdef123456", "goog-abcdef123456"},
		{"token Bearer tok_abcdef123456 rejected", "tok_abcdef123456"},
		{"Incorrect API key provided: sk-proj-abcdef1234567890", "abcdef1234567890"},
		{`API returned 401: {"error":"bad"},"api_key":"sk-secret-abcdef123456"`, "secret-abcdef123456"},
	} {
		got := redactAccountTestLogText(tc.in)
		require.NotContains(t, got, tc.secret, tc.in)
	}
}

func TestAccountTestLog_StripsDataURLsWithMIMEParams(t *testing.T) {
	for _, in := range []string{
		"data:audio/webm;codecs=opus;base64,QUJDREVGR0hJSktMTU5PUA==",
		"data:text/plain;charset=utf-8;base64,QUJDREVGR0hJSktMTU5PUA==",
		"data:image/png;base64,QUJDREVGR0hJSktMTU5PUA==",
	} {
		got := accountTestLogResponse("before "+in+" after", nil)
		require.NotContains(t, got, "QUJDREVGR0hJSktMTU5PUA", in)
		require.Contains(t, got, "[data URL]")
	}
}

func TestAccountTestLog_ModeKeptAsRequested(t *testing.T) {
	require.Equal(t, "default", accountTestLogMode(""))
	require.Equal(t, "tts", accountTestLogMode(" TTS "))
	require.Equal(t, "compact", accountTestLogMode("compact"))
}

func TestAccountTestLog_ContextEndingReasons(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(ctx context.Context, events ...TestEvent) AccountTestLog {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
		repo := &fakeAccountTestLogRepo{}
		svc := &AccountTestService{testLogRepo: repo}
		svc.beginAccountTestLog(c, 1, "m", "", "", AccountTestOptions{})
		for _, e := range events {
			svc.sendEvent(c, e)
		}
		svc.finishAccountTestLog(c, errors.New("x"), false)
		require.Len(t, repo.rows, 1)
		return repo.rows[0]
	}
	deadline, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	require.Equal(t, accountTestLogTimeoutReason, run(deadline, TestEvent{Type: "error", Error: "Request failed: context deadline exceeded"}).ErrorMessage)

	cancelled, cancel2 := context.WithCancel(context.Background())
	cancel2()
	// 上游真实错误已经发出，之后客户端断开：保留真实错误
	row := run(cancelled, TestEvent{Type: "error", Error: "API returned 503: overloaded"})
	require.Equal(t, "API returned 503: overloaded", row.ErrorMessage)
	require.False(t, row.StartedAt.IsZero())
}

// 恢复调度在写存档之前做完：通过时 recovered 跟着这一行一次写入，失败时恢复动作不跑。
func TestAccountTestLog_RecoveryDecidedBeforeSingleInsert(t *testing.T) {
	recoverCalls := 0
	recoverFn := func(context.Context) (*SuccessfulTestRecoveryResult, error) {
		recoverCalls++
		return &SuccessfulTestRecoveryResult{ClearedRateLimit: true}, nil
	}
	ok := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"b64_json":"aGVsbG8="}]}`)),
	}}
	repo, _, err := runLoggedAccountTest(t, context.Background(), ok, newTestLogImageAccount(), AccountTestOptions{RecoverAfterSuccess: recoverFn})
	require.NoError(t, err)
	require.Equal(t, 1, recoverCalls)
	require.Len(t, repo.rows, 1)
	require.True(t, repo.rows[0].Recovered)

	// 恢复动作没改状态（账号本来就正常）时记 false
	nothing := func(context.Context) (*SuccessfulTestRecoveryResult, error) {
		return &SuccessfulTestRecoveryResult{}, nil
	}
	ok.resp = &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"data":[{"b64_json":"aGVsbG8="}]}`))}
	repo, _, err = runLoggedAccountTest(t, context.Background(), ok, newTestLogImageAccount(), AccountTestOptions{RecoverAfterSuccess: nothing})
	require.NoError(t, err)
	require.False(t, repo.rows[0].Recovered)

	failing := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":"bad gateway"}`)),
	}}
	recoverCalls = 0
	repo, _, err = runLoggedAccountTest(t, context.Background(), failing, newTestLogImageAccount(), AccountTestOptions{RecoverAfterSuccess: recoverFn})
	require.Error(t, err)
	require.Zero(t, recoverCalls)
	require.Len(t, repo.rows, 1)
	require.False(t, repo.rows[0].Recovered)
}

// 没配存档时恢复照常进行（存档与恢复互不依赖）。
func TestAccountTestLog_RecoveryRunsWithoutArchive(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	synthetic := &Account{ID: 5, Name: "ui", Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{"synthetic_ui_test": true}}
	svc := &AccountTestService{accountRepo: testLogAccountRepo{account: synthetic}}
	called := false
	require.NoError(t, svc.TestAccountConnection(c, 5, "", "", "", AccountTestOptions{RecoverAfterSuccess: func(context.Context) (*SuccessfulTestRecoveryResult, error) {
		called = true
		return nil, nil
	}}))
	require.True(t, called)
}

type panickingAccountRepo struct{ AccountRepository }

func (panickingAccountRepo) GetByID(context.Context, int64) (*Account, error) { panic("boom") }

// 测试中途 panic：不触发恢复调度，存档记一行失败，panic 照常向上抛。
func TestAccountTestLog_PanicNeverRecovers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{accountRepo: panickingAccountRepo{}, testLogRepo: repo}
	called := false
	require.Panics(t, func() {
		_ = svc.TestAccountConnection(c, 9, "", "", "", AccountTestOptions{RecoverAfterSuccess: func(context.Context) (*SuccessfulTestRecoveryResult, error) {
			called = true
			return &SuccessfulTestRecoveryResult{ClearedError: true}, nil
		}})
	})
	require.False(t, called)
	require.Len(t, repo.rows, 1)
	require.Equal(t, AccountTestLogStatusFailed, repo.rows[0].Status)
	require.Equal(t, "测试异常中断", repo.rows[0].ErrorMessage)
	require.False(t, repo.rows[0].Recovered)
}
