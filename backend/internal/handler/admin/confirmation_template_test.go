//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type confirmationRepo struct{ *settingHandlerRepoStub }

func (r confirmationRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}
func (r confirmationRepo) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

func TestConfirmationTemplate(t *testing.T) {
	h, stub := newStepUpSwitchTestHandler(t, map[string]string{service.SettingKeySiteName: "Example"})
	repo := confirmationRepo{stub}
	h.notificationEmailService = service.NewNotificationEmailService(repo, nil)
	users := service.NewUserService(nil, repo, nil, nil)
	router := gin.New()
	router.GET("/:locale", h.ConfirmationTemplate)
	router.PUT("/:locale", h.ConfirmationTemplate)
	router.POST("/:locale/preview/:state", h.ConfirmationTemplate)
	router.POST("/:locale/restore-official", h.ConfirmationTemplate)
	call := func(method, path string, page service.ConfirmationTemplate, status int) []byte {
		t.Helper()
		raw, err := json.Marshal(page)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(raw)))
		require.Equal(t, status, rec.Code)
		var response struct{ Data json.RawMessage }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
		return response.Data
	}
	call("GET", "/fr", nil, 400)
	for _, lang := range []string{"zh", "en"} {
		path := "/" + lang
		original := call("GET", path, nil, 200)
		var page service.ConfirmationTemplate
		require.NoError(t, json.Unmarshal(original, &page))
		require.Len(t, page, 4)
		render := func() string { return users.RenderConfirmationPage(t.Context(), lang+"-US", "nonce") }
		require.Contains(t, render(), page["confirm"].Title)
		for state, item := range page {
			item.Title = lang + state + "</script><img>"
			item.Layout = "center"
			item.Style = "plain"
			page[state] = item
			var preview struct{ HTML string }
			require.NoError(t, json.Unmarshal(call("POST", path+"/preview/"+state, page, 200), &preview))
			require.Contains(t, preview.HTML, lang+state+"&lt;/script&gt;&lt;img&gt;")
			require.Contains(t, preview.HTML, item.Body)
			require.Contains(t, preview.HTML, item.Hint)
			require.Contains(t, preview.HTML, "center plain")
			require.NotContains(t, preview.HTML, "<script")
			require.NotContains(t, preview.HTML, "request_id")
		}
		require.JSONEq(t, string(original), string(call("GET", path, nil, 200)))
		call("PUT", path, page, 200)
		require.Equal(t, 200, doUpdateSettings(t, h, map[string]any{"risk_control_enabled": true}, nil).Code)
		html := render()
		require.Contains(t, html, lang+"confirm&lt;/script&gt;")
		require.NotContains(t, html, "</script><img>")
		require.NotContains(t, html, "%!")
		for key := range page {
			require.Contains(t, html, lang+key)
		}
		call("POST", path+"/preview/unknown", page, 400)
		bad := page["retry"]
		bad.Style = "url(example)"
		page["retry"] = bad
		call("PUT", path, page, 400)
		delete(page, "success")
		call("PUT", path, page, 400)
		require.Equal(t, html, render())
		require.JSONEq(t, string(original), string(call("POST", path+"/restore-official", nil, 200)))
		require.NotContains(t, render(), lang+"confirm&lt;")
	}
}
