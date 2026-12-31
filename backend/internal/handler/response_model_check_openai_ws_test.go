package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResponseModelCheckAbortIsNotAnAccountFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)

	wsErr := fmt.Errorf("turn: %w", service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "upstream response model mismatch", service.ErrResponseModelCheckAborted))
	require.False(t, shouldReportOpenAIWSProxyAccountFailure(wsErr))
	require.False(t, shouldReportOpenAIHTTPAccountFailure(c, service.ErrResponseModelCheckAborted))
}

func TestCloseOpenAIWSFailoverExhaustedUsesResponseModelCheckMessage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const message = "上游返回的模型与请求不一致，已拦截本次请求，请稍后重试"
	failoverErr := &service.UpstreamFailoverError{
		StatusCode:              http.StatusBadGateway,
		ScheduleFailureReported: true,
		Stage:                   service.GatewayFailureStageResponseModelCheck,
		ClientStatusCode:        http.StatusBadGateway,
		ClientMessage:           message,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		closeOpenAIWSFailoverExhausted(c, conn, failoverErr)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	clientConn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()
	_, _, err = clientConn.Read(ctx)
	var closeErr coderws.CloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.Code)
	require.Equal(t, message, closeErr.Reason)
}
