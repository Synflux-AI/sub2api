package admin

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// #387：原生 /v1/responses 补 prompt_cache_key 的账号范围。

func TestUpdateSettingsAutoPromptCacheKeyScopesDefaultsToCodexOAuthWhenUnset(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})

	rec := doUpdateSettings(t, h, map[string]any{"registration_enabled": true}, nil)

	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `["codex_oauth"]`, repo.values[service.SettingKeyOpenAIAutoPromptCacheKeyScopes])
	require.Contains(t, rec.Body.String(), `"openai_auto_prompt_cache_key_scopes":["codex_oauth"]`)
}

func TestUpdateSettingsAutoPromptCacheKeyScopesOmittedPreservesAndEmptyDisables(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyOpenAIAutoPromptCacheKeyScopes: `["codex_oauth","apikey"]`,
	})

	preserved := doUpdateSettings(t, h, map[string]any{"registration_enabled": true}, nil)
	require.Equal(t, http.StatusOK, preserved.Code)
	require.JSONEq(t, `["codex_oauth","apikey"]`, repo.values[service.SettingKeyOpenAIAutoPromptCacheKeyScopes])

	apiKeyOnly := doUpdateSettings(t, h, map[string]any{"openai_auto_prompt_cache_key_scopes": []string{"apikey"}}, nil)
	require.Equal(t, http.StatusOK, apiKeyOnly.Code)
	require.JSONEq(t, `["apikey"]`, repo.values[service.SettingKeyOpenAIAutoPromptCacheKeyScopes])

	disabled := doUpdateSettings(t, h, map[string]any{"openai_auto_prompt_cache_key_scopes": []string{}}, nil)
	require.Equal(t, http.StatusOK, disabled.Code)
	require.JSONEq(t, `[]`, repo.values[service.SettingKeyOpenAIAutoPromptCacheKeyScopes])
	require.Contains(t, disabled.Body.String(), `"openai_auto_prompt_cache_key_scopes":[]`)
}

func TestUpdateSettingsRejectsUnknownAutoPromptCacheKeyScope(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyOpenAIAutoPromptCacheKeyScopes: `["codex_oauth"]`,
	})

	rec := doUpdateSettings(t, h, map[string]any{"openai_auto_prompt_cache_key_scopes": []string{"gemini"}}, nil)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.JSONEq(t, `["codex_oauth"]`, repo.values[service.SettingKeyOpenAIAutoPromptCacheKeyScopes])
}

func TestSettingsAuditRecordsAutoPromptCacheKeyScopesChange(t *testing.T) {
	changed := diffSettings(
		&service.SystemSettings{OpenAIAutoPromptCacheKeyScopes: []string{"codex_oauth"}},
		&service.SystemSettings{OpenAIAutoPromptCacheKeyScopes: []string{"codex_oauth", "apikey"}},
		nil, nil, UpdateSettingsRequest{},
	)
	require.Contains(t, changed, "openai_auto_prompt_cache_key_scopes")
}
