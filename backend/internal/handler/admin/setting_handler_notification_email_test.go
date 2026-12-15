//go:build unit

package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestNotificationEmailLimitSettings(t *testing.T) {
	repo := &panelRateLimitHandlerRepoStub{values: map[string]string{"other": "retained"}}
	handler := NewSettingHandler(service.NewSettingService(repo, nil), nil, nil, nil, nil, nil, nil)
	router := gin.New()
	const path = "/api/v1/admin/settings/notification-email-limit"
	router.GET(path, handler.GetNotificationEmailLimit)
	router.PUT(path, handler.UpdateNotificationEmailLimit)
	call := func(method, body string, status int, limit int) {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, request)
		require.Equal(t, status, recorder.Code, recorder.Body.String())
		if status == http.StatusOK {
			require.Contains(t, recorder.Body.String(), fmt.Sprintf(`"data":{"limit":%d}`, limit))
		}
	}
	call("GET", "", 200, 2)
	for _, limit := range []int{0, 2, 10} {
		call("PUT", fmt.Sprintf(`{"limit":%d}`, limit), 200, limit)
		call("GET", "", 200, limit)
	}
	for _, body := range []string{`{}`, `{"limit":null}`, `{"limit":-1}`, `{"limit":11}`, `{"limit":1.5}`, `{"limit":"2"}`, `{"limit":false}`} {
		call("PUT", body, 400, 0)
		call("GET", "", 200, 10)
	}
	require.Equal(t, map[string]string{"other": "retained", service.SettingKeyNotificationEmailLimit: "10"}, repo.values)
}
