//go:build unit

package routes

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type testLogRouteUsers struct{ service.UserRepository }

func (testLogRouteUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	role := service.RoleUser
	if id == 1 {
		role = service.RoleAdmin
	}
	return &service.User{ID: id, Role: role, Status: service.StatusActive}, nil
}

func (testLogRouteUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

type testLogRouteRepo struct {
	service.AccountTestLogRepository
}

func (testLogRouteRepo) List(context.Context, service.AccountTestLogFilter) ([]service.AccountTestLog, int64, error) {
	return []service.AccountTestLog{{ID: 1, AccountName: "acc", Status: service.AccountTestLogStatusSuccess}}, 1, nil
}

func TestAccountTestLogsRouteRequiresAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "test-secret", ExpireHour: 1}}
	authService := service.NewAuthService(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	users := service.NewUserService(testLogRouteUsers{}, nil, nil, nil)
	auth := middleware.NewAdminAuthMiddleware(authService, users, nil, nil)

	testSvc := service.NewAccountTestService(nil, nil, nil, nil, nil, nil, cfg, nil)
	testSvc.SetTestLogRepository(testLogRouteRepo{})
	accountHandler := adminhandler.NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, testSvc, nil, nil, nil, nil, nil, nil)
	r := gin.New()
	RegisterAdminRoutes(r.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: accountHandler}}, auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }), middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() }), nil, nil)

	for _, tc := range []struct {
		userID int64
		role   string
		want   int
	}{{1, service.RoleAdmin, 200}, {2, service.RoleUser, 403}} {
		token, err := authService.GenerateToken(context.Background(), &service.User{ID: tc.userID, Role: tc.role})
		require.NoError(t, err)
		req := httptest.NewRequest("GET", "/api/v1/admin/accounts/test-logs?status=success", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.want, w.Code, w.Body.String())
		if tc.want == 200 {
			require.Contains(t, w.Body.String(), `"account_name":"acc"`)
		}
	}
}
