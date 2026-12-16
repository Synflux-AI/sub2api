//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"missing toggle", `{"drain_after_action":"pause"}`, http.StatusBadRequest},
		{"null toggle", `{"draining":null,"drain_after_action":"pause"}`, http.StatusBadRequest},
		{"explicit disable", `{"draining":false}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/42/draining", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code)
		})
	}

	for _, path := range []string{"42/draining", "bulk-update"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/"+path, bytes.NewBufferString(`{"account_ids":[1],"draining":true,"drain_after_action":"invalid"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	}
	t.Run("unlimited drain rejects resume", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/42/draining", bytes.NewBufferString(`{"draining":true,"drain_duration_minutes":0,"drain_after_action":"resume"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
	t.Run("POST /:id/draining defaults to 15m drain_until when omitted", func(t *testing.T) {
		body := bytes.NewBufferString(`{"draining":true}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/42/draining", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				ID               int64   `json:"id"`
				Schedulable      bool    `json:"schedulable"`
				Draining         bool    `json:"draining"`
				DrainUntil       *string `json:"drain_until"`
				DrainAfterAction string  `json:"drain_after_action"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, int64(42), resp.Data.ID)
		require.True(t, resp.Data.Schedulable)
		require.Equal(t, service.DrainAfterResume, resp.Data.DrainAfterAction)
		require.True(t, resp.Data.Draining)
		require.NotNil(t, resp.Data.DrainUntil, "omitting drain_duration_minutes should apply default 15m deadline")
	})

	t.Run("POST /:id/draining with 0 means unlimited (drain_until null)", func(t *testing.T) {
		body := bytes.NewBufferString(`{"draining":true,"drain_duration_minutes":0}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/42/draining", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Code int `json:"code"`
			Data struct {
				Draining   bool    `json:"draining"`
				DrainUntil *string `json:"drain_until"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.True(t, resp.Data.Draining)
		require.Nil(t, resp.Data.DrainUntil)
	})

	t.Run("POST /bulk-update accepts draining and drain_duration_minutes", func(t *testing.T) {
		body := bytes.NewBufferString(`{"account_ids":[1,2],"draining":true,"drain_duration_minutes":30,"drain_after_action":"pause"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/bulk-update", body)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, stub.lastBulkUpdateAccountInput)
		require.NotNil(t, stub.lastBulkUpdateAccountInput.Draining)
		require.True(t, *stub.lastBulkUpdateAccountInput.Draining)
		require.NotNil(t, stub.lastBulkUpdateAccountInput.DrainDurationMinutes)
		require.Equal(t, 30, *stub.lastBulkUpdateAccountInput.DrainDurationMinutes)
		require.Equal(t, service.DrainAfterPause, *stub.lastBulkUpdateAccountInput.DrainAfterAction)
	})
}

func TestAccountDTO_DrainingProjection(t *testing.T) {
	until := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	acc := &service.Account{
		ID:          7,
		Name:        "drain-dto",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
	}
	acc.SetDrain(true, &until)

	fullDTO := dto.AccountFromService(acc)
	require.NotNil(t, fullDTO)
	require.True(t, fullDTO.Draining)
	require.NotNil(t, fullDTO.DrainUntil)
	require.Equal(t, until, *fullDTO.DrainUntil)
	require.True(t, fullDTO.Schedulable)

	listItem := dto.AccountListItemFromAccount(fullDTO)
	require.NotNil(t, listItem)
	require.True(t, listItem.Draining)
	require.NotNil(t, listItem.DrainUntil)
	require.Equal(t, until, *listItem.DrainUntil)
	require.True(t, listItem.Schedulable)
	require.Equal(t, service.DrainAfterPause, listItem.DrainAfterAction)
	past := time.Now().Add(-time.Minute)
	acc.SetDrain(true, &past)
	acc.Extra[service.AccountExtraDrainAfterActionKey] = service.DrainAfterResume
	resumed := dto.AccountListItemFromAccount(dto.AccountFromService(acc))
	require.False(t, resumed.Draining)
	require.Nil(t, resumed.DrainUntil)
	require.Empty(t, resumed.DrainAfterAction)
	require.NotContains(t, resumed.Extra, service.AccountExtraDrainingKey)
	require.Contains(t, acc.Extra, service.AccountExtraDrainingKey)
}
