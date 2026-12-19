package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func pelicanSVGFixture(targetBytes, curves, primitives, groups int) string {
	var b strings.Builder
	_, _ = b.WriteString("<svg>")
	for i := 0; i < groups; i++ {
		_, _ = b.WriteString("<g>")
	}
	for i := 0; i < primitives; i++ {
		curveCount := 0
		if i == 0 {
			curveCount = curves
		}
		_, _ = b.WriteString(`<path d="`)
		_, _ = b.WriteString(strings.Repeat("C", curveCount))
		_, _ = b.WriteString(`"/>`)
	}
	for i := 0; i < groups; i++ {
		_, _ = b.WriteString("</g>")
	}
	_, _ = b.WriteString("</svg>")
	if b.Len() > targetBytes {
		panic("fixture core exceeds target")
	}
	core := b.String()
	closeTag := "</svg>"
	padding := targetBytes - len([]byte(core))
	return core[:len(core)-len(closeTag)] + strings.Repeat(" ", padding) + closeTag
}

func TestCalculatePelicanSvgVerdict_AllLevelsAndThresholds(t *testing.T) {
	tests := []struct {
		name       string
		response   string
		verdict    string
		failed     []string
		wantMetric PelicanSvgMetrics
	}{
		{
			name:       "normal at all thresholds",
			response:   pelicanSVGFixture(10000, 80, 80, 12),
			verdict:    "normal",
			failed:     []string{},
			wantMetric: PelicanSvgMetrics{SVGBytes: 10000, CurveCommands: 80, PrimitiveCount: 80, GroupCount: 12},
		},
		{
			name:     "suspect size 9999",
			response: pelicanSVGFixture(9999, 80, 80, 12),
			verdict:  "suspect",
			failed:   []string{"svg_bytes"},
		},
		{
			name:     "suspect curves 79",
			response: pelicanSVGFixture(10000, 79, 80, 12),
			verdict:  "suspect",
			failed:   []string{"curve_commands"},
		},
		{
			name:     "suspect primitives 79",
			response: pelicanSVGFixture(10000, 80, 79, 12),
			verdict:  "suspect",
			failed:   []string{"primitive_count"},
		},
		{
			name:     "suspect groups 11",
			response: pelicanSVGFixture(10000, 80, 80, 11),
			verdict:  "suspect",
			failed:   []string{"group_count"},
		},
		{
			name:     "degraded two or more failed rules",
			response: pelicanSVGFixture(9999, 79, 79, 11),
			verdict:  "degraded",
			failed:   []string{"svg_bytes", "curve_commands", "primitive_count", "group_count"},
		},
		{
			name:     "missing svg",
			response: "The model returned text only",
			verdict:  "invalid",
			failed:   []string{},
		},
		{
			name:     "malformed xml",
			response: "prefix <svg><g></svg>",
			verdict:  "invalid",
			failed:   []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CalculatePelicanSvgVerdict(tt.response)
			require.Equal(t, tt.verdict, got.Verdict)
			require.Equal(t, tt.failed, got.FailedRules)
			if tt.wantMetric.SVGBytes > 0 {
				require.Equal(t, tt.wantMetric, got.Metrics)
			}
		})
	}
}

func TestCalculatePelicanSvgVerdict_ExtractsCompleteNestedSvgAndCountsAllDAttributes(t *testing.T) {
	response := `说明 <svg> 示例
<svg><g><path d="M0 0 C1 1 Q2 2"/><circle d='A1'/></g><svg><rect/></svg></svg>`
	got := CalculatePelicanSvgVerdict(response)
	require.Equal(t, "degraded", got.Verdict)
	require.Equal(t, 3, got.Metrics.CurveCommands)
	require.Equal(t, 3, got.Metrics.PrimitiveCount)
	require.Equal(t, 1, got.Metrics.GroupCount)
}

func TestCalculatePelicanSvgVerdict_PrefersFencedCodeBlock(t *testing.T) {
	fullSVG := pelicanSVGFixture(10000, 80, 80, 12)
	response := "正文示例 <svg/>\n```svg\n" + fullSVG + "\n```"

	got := CalculatePelicanSvgVerdict(response)
	require.Equal(t, "normal", got.Verdict)
	require.Equal(t, PelicanSvgMetrics{SVGBytes: 10000, CurveCommands: 80, PrimitiveCount: 80, GroupCount: 12}, got.Metrics)
}

func TestCalculatePelicanSvgVerdict_AllowsUndeclaredXLinkPrefix(t *testing.T) {
	got := CalculatePelicanSvgVerdict(`<svg><use xlink:href="#pelican"/></svg>`)
	require.Equal(t, "degraded", got.Verdict)
}

func TestPelicanSSEVerdictDoesNotRequireArchiveRepository(t *testing.T) {
	gin.SetMode(gin.TestMode)
	writer := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/72/test", nil).WithContext(context.Background())
	svc := &AccountTestService{}
	svc.beginAccountTestLog(ctx, 72, "gpt-5.4", "", AccountTestModePelican, AccountTestOptions{})
	svc.sendEvent(ctx, TestEvent{Type: "content", Text: pelicanSVGFixture(10000, 80, 80, 12)})
	svc.sendEvent(ctx, TestEvent{Type: "test_complete", Success: true})
	require.Contains(t, writer.Body.String(), `"verdict":"normal"`)
}

func TestParsePelicanSSEVerdictRequiresSuccessfulCompletion(t *testing.T) {
	body := `data: {"type":"test_complete","success":false,"verdict":"invalid"}

`
	_, _, verdict := parseTestSSEOutputWithVerdict(body)
	require.Nil(t, verdict)
}

func TestAccountTestLog_PelicanVerdictRunsBeforeResponseTruncation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fullSVG := pelicanSVGFixture(10000, 80, 80, 12)
	responseBody := "data: {\"type\":\"response.output_text.delta\",\"delta\":" + quoteJSONString(fullSVG) + "}\n\n" +
		"data: {\"type\":\"response.completed\"}\n\n"
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(responseBody)),
	}}
	account := &Account{
		ID:       72,
		Name:     "pelican-acc",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "test-api-key",
			"base_url": "https://responses-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
	}
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{
		accountRepo:  testLogAccountRepo{account: account},
		httpUpstream: upstream,
		cfg:          &config.Config{},
		testLogRepo:  repo,
	}
	writer := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(writer)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/72/test", nil).WithContext(context.Background())
	require.NoError(t, svc.TestAccountConnection(ctx, account.ID, "gpt-5.4", "", AccountTestModePelican))
	require.Contains(t, writer.Body.String(), `"verdict":"normal"`)
	require.Len(t, repo.rows, 1)
	row := repo.rows[0]
	require.Equal(t, "normal", row.PelicanVerdict)
	require.Equal(t, []string{}, row.PelicanFailedRules)
	require.Equal(t, 10000, *row.SVGBytes)
	require.Equal(t, 80, *row.CurveCommands)
	require.Equal(t, 80, *row.PrimitiveCount)
	require.Equal(t, 12, *row.GroupCount)
	require.LessOrEqual(t, len([]byte(row.ResponseText)), accountTestLogResponseMax+20)
}

func TestAccountTestLog_PelicanFailureLeavesVerdictColumnsNull(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"invalid key"}}`)),
	}}
	account := &Account{
		ID:       73,
		Name:     "pelican-failed-acc",
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "test-api-key",
			"base_url": "https://responses-upstream.example/v1",
		},
		Extra: map[string]any{openai_compat.ExtraKeyResponsesSupported: true},
	}
	repo := &fakeAccountTestLogRepo{}
	svc := &AccountTestService{
		accountRepo:  testLogAccountRepo{account: account},
		httpUpstream: upstream,
		cfg:          &config.Config{},
		testLogRepo:  repo,
	}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/73/test", nil).WithContext(context.Background())
	require.Error(t, svc.TestAccountConnection(ctx, account.ID, "gpt-5.4", "", AccountTestModePelican))
	require.Len(t, repo.rows, 1)
	row := repo.rows[0]
	require.Equal(t, AccountTestLogStatusFailed, row.Status)
	require.Empty(t, row.PelicanVerdict)
	require.Empty(t, row.PelicanFailedRules)
	require.Nil(t, row.SVGBytes)
	require.Nil(t, row.CurveCommands)
	require.Nil(t, row.PrimitiveCount)
	require.Nil(t, row.GroupCount)
}

func quoteJSONString(value string) string {
	var b strings.Builder
	_ = b.WriteByte('"')
	for _, ch := range value {
		switch ch {
		case '\\':
			_, _ = b.WriteString(`\\`)
		case '"':
			_, _ = b.WriteString(`\"`)
		case '\n':
			_, _ = b.WriteString(`\n`)
		case '\r':
			_, _ = b.WriteString(`\r`)
		case '\t':
			_, _ = b.WriteString(`\t`)
		default:
			_, _ = b.WriteRune(ch)
		}
	}
	_ = b.WriteByte('"')
	return b.String()
}
