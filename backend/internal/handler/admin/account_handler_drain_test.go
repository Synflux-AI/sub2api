//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountHandler_SetDrainingAndBulkUpdatePassThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)

	stub := newStubAdminService()
	handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	router := gin.New()
	router.POST("/api/v1/admin/accounts/:id/draining", handler.SetDraining)
	router.POST("/api/v1/admin/accounts/bulk-update", handler.BulkUpdate)

	t.Run("POST /:id/draining returns draining flag in DTO", func(t *testing.T) {
		body := bytes.NewBufferString(`{"draining":true}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/42/draining", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				ID          int64 `json:"id"`
				Schedulable bool  `json:"schedulable"`
				Draining    bool  `json:"draining"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, int64(42), resp.Data.ID)
		require.True(t, resp.Data.Schedulable)
		require.True(t, resp.Data.Draining)
	})

	t.Run("POST /bulk-update accepts draining field", func(t *testing.T) {
		body := bytes.NewBufferString(`{"account_ids":[1,2],"draining":true}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/bulk-update", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, stub.lastBulkUpdateAccountInput)
		require.NotNil(t, stub.lastBulkUpdateAccountInput.Draining)
		require.True(t, *stub.lastBulkUpdateAccountInput.Draining)
	})
}

func TestAccountDTO_DrainingProjection(t *testing.T) {
	acc := &service.Account{
		ID:          7,
		Name:        "drain-dto",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
	}
	acc.SetDraining(true)

	fullDTO := dto.AccountFromService(acc)
	require.NotNil(t, fullDTO)
	require.True(t, fullDTO.Draining)
	require.True(t, fullDTO.Schedulable)

	listItem := dto.AccountListItemFromAccount(fullDTO)
	require.NotNil(t, listItem)
	require.True(t, listItem.Draining)
	require.True(t, listItem.Schedulable)
}
