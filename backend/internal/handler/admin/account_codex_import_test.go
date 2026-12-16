package admin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestParseCodexSessionImportEntriesSupportsRawTokenJSONAndArray(t *testing.T) {
	token1 := "raw-access-token-1"
	token2 := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"email": "json@example.com",
	})
	token3 := "raw-access-token-3"

	req := CodexSessionImportRequest{
		Content: fmt.Sprintf("%s\n{\"accessToken\":%q}\n[%q]", token1, token2, token3),
	}

	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}

	first, err := normalizeCodexImportEntry(entries[0])
	if err != nil {
		t.Fatalf("normalize raw token error = %v", err)
	}
	if first.Credentials["access_token"] != token1 {
		t.Fatalf("raw token access_token = %v, want %s", first.Credentials["access_token"], token1)
	}

	second, err := normalizeCodexImportEntry(entries[1])
	if err != nil {
		t.Fatalf("normalize json token error = %v", err)
	}
	if second.Email != "json@example.com" {
		t.Fatalf("email = %q, want json@example.com", second.Email)
	}

	third, err := normalizeCodexImportEntry(entries[2])
	if err != nil {
		t.Fatalf("normalize array token error = %v", err)
	}
	if third.Credentials["access_token"] != token3 {
		t.Fatalf("array token access_token = %v, want %s", third.Credentials["access_token"], token3)
	}
}

func TestParseCodexSessionImportEntriesFallsBackToLineModeForMixedJSONAndToken(t *testing.T) {
	req := CodexSessionImportRequest{
		Content: "{\"accessToken\":\"json-line-token\"}\nraw-line-token",
	}

	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(entries))
	}

	first, err := normalizeCodexImportEntry(entries[0])
	if err != nil {
		t.Fatalf("normalize json line error = %v", err)
	}
	if first.Credentials["access_token"] != "json-line-token" {
		t.Fatalf("json line access_token = %v, want json-line-token", first.Credentials["access_token"])
	}

	second, err := normalizeCodexImportEntry(entries[1])
	if err != nil {
		t.Fatalf("normalize raw line error = %v", err)
	}
	if second.Credentials["access_token"] != "raw-line-token" {
		t.Fatalf("raw line access_token = %v, want raw-line-token", second.Credentials["access_token"])
	}
}

func TestNormalizeCodexSessionJSONExtractsCredentialsAndIgnoresSessionToken(t *testing.T) {
	accessToken := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"email": "claim@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-from-claim",
			"chatgpt_user_id":    "user-from-claim",
			"chatgpt_plan_type":  "plus",
			"poid":               "org-from-claim",
		},
	})
	raw := map[string]any{
		"user": map[string]any{
			"id":    "user-from-json",
			"name":  "Sup OO",
			"email": "json@example.com",
			"image": "https://example.com/avatar.png",
		},
		"account": map[string]any{
			"id":       "acct-from-json",
			"planType": "free",
		},
		"accessToken":  accessToken,
		"sessionToken": "secret-session-token",
		"expires":      "2026-08-05T13:40:42.836Z",
	}

	item, err := normalizeCodexImportEntry(codexImportEntry{Index: 1, Value: raw})
	if err != nil {
		t.Fatalf("normalizeCodexImportEntry error = %v", err)
	}
	if item.Credentials["access_token"] != accessToken {
		t.Fatalf("access_token not stored")
	}
	if item.Credentials["email"] != "json@example.com" {
		t.Fatalf("email = %v, want json@example.com", item.Credentials["email"])
	}
	if item.Credentials["chatgpt_account_id"] != "acct-from-json" {
		t.Fatalf("chatgpt_account_id = %v, want acct-from-json", item.Credentials["chatgpt_account_id"])
	}
	if item.Credentials["chatgpt_user_id"] != "user-from-json" {
		t.Fatalf("chatgpt_user_id = %v, want user-from-json", item.Credentials["chatgpt_user_id"])
	}
	if item.Credentials["plan_type"] != "free" {
		t.Fatalf("plan_type = %v, want free", item.Credentials["plan_type"])
	}
	if _, ok := item.Credentials["session_token"]; ok {
		t.Fatalf("session_token should not be written to credentials")
	}
	if item.Extra["session_token_present"] != true {
		t.Fatalf("session_token_present = %v, want true", item.Extra["session_token_present"])
	}
	if item.Extra["session_expires_at"] != "2026-08-05T13:40:42Z" {
		t.Fatalf("session_expires_at = %v", item.Extra["session_expires_at"])
	}
	if item.TokenExpiresAt == nil {
		t.Fatalf("TokenExpiresAt should be parsed from accessToken")
	}
}

func TestMergeCodexImportCredentialsPreservesExistingRefreshFieldsWhenIncomingHasNoRefreshToken(t *testing.T) {
	existing := map[string]any{
		"access_token":       "old-access-token",
		"refresh_token":      "old-refresh-token",
		"client_id":          "old-client-id",
		"id_token":           "old-id-token",
		"model_mapping":      map[string]any{"from": "existing"},
		"chatgpt_account_id": "acct-old",
		"unrelated_existing": "keep",
	}
	incoming := map[string]any{
		"access_token":       "new-access-token",
		"expires_at":         "2026-08-05T13:40:42Z",
		"chatgpt_account_id": "acct-new",
	}
	item := &codexImportAccount{
		AccessToken: "new-access-token",
	}

	merged := mergeCodexImportCredentials(existing, incoming, item)

	if merged["access_token"] != "new-access-token" {
		t.Fatalf("access_token = %v, want new-access-token", merged["access_token"])
	}
	if merged["chatgpt_account_id"] != "acct-new" {
		t.Fatalf("chatgpt_account_id = %v, want acct-new", merged["chatgpt_account_id"])
	}
	if merged["refresh_token"] != "old-refresh-token" {
		t.Fatalf("refresh_token = %v, want old-refresh-token", merged["refresh_token"])
	}
	if merged["client_id"] != "old-client-id" {
		t.Fatalf("client_id = %v, want old-client-id", merged["client_id"])
	}
	if _, ok := merged["id_token"]; ok {
		t.Fatalf("id_token should be cleared")
	}
	if merged["unrelated_existing"] != "keep" {
		t.Fatalf("unrelated_existing = %v, want keep", merged["unrelated_existing"])
	}
	if _, ok := merged["model_mapping"]; !ok {
		t.Fatalf("model_mapping should be preserved")
	}
}

func TestMergeCodexImportCredentialsKeepsRefreshFieldsWhenIncomingHasRefreshToken(t *testing.T) {
	existing := map[string]any{
		"refresh_token": "old-refresh-token",
		"client_id":     "old-client-id",
		"id_token":      "old-id-token",
	}
	incoming := map[string]any{
		"access_token":  "new-access-token",
		"refresh_token": "new-refresh-token",
		"client_id":     "new-client-id",
		"id_token":      "new-id-token",
	}
	item := &codexImportAccount{
		AccessToken:  "new-access-token",
		RefreshToken: "new-refresh-token",
		IDToken:      "new-id-token",
	}

	merged := mergeCodexImportCredentials(existing, incoming, item)

	if merged["refresh_token"] != "new-refresh-token" {
		t.Fatalf("refresh_token = %v, want new-refresh-token", merged["refresh_token"])
	}
	if merged["client_id"] != "new-client-id" {
		t.Fatalf("client_id = %v, want new-client-id", merged["client_id"])
	}
	if merged["id_token"] != "new-id-token" {
		t.Fatalf("id_token = %v, want new-id-token", merged["id_token"])
	}
}

func TestNormalizeCodexImportRejectsExpiredAccessToken(t *testing.T) {
	expiredToken := buildCodexImportTestJWT(t, time.Now().Add(-time.Hour), map[string]any{})

	_, err := normalizeCodexImportEntry(codexImportEntry{Index: 1, Value: expiredToken})
	if err == nil {
		t.Fatal("normalizeCodexImportEntry error = nil, want expired token error")
	}
	if !strings.Contains(err.Error(), "已过期") {
		t.Fatalf("error = %v, want expired token message", err)
	}
}

func TestResolveCodexImportExpiryForNoRefreshTokenUsesTokenExpiry(t *testing.T) {
	tokenExpiresAt := time.Now().Add(time.Hour).UTC()
	item := &codexImportAccount{
		AccessToken:    "access-token",
		Credentials:    map[string]any{"access_token": "access-token"},
		TokenExpiresAt: &tokenExpiresAt,
		WarningTexts:   []string{},
	}
	disabled := false
	req := CodexSessionImportRequest{AutoPauseOnExpired: &disabled}

	accountExpiresAt, credentialExpiresAt, autoPause, warnings, err := resolveCodexImportExpiry(req, item)
	if err != nil {
		t.Fatalf("resolveCodexImportExpiry error = %v", err)
	}
	if accountExpiresAt == nil || *accountExpiresAt != tokenExpiresAt.Unix() {
		t.Fatalf("account expires_at = %v, want %d", accountExpiresAt, tokenExpiresAt.Unix())
	}
	if credentialExpiresAt == nil || credentialExpiresAt.Unix() != tokenExpiresAt.Unix() {
		t.Fatalf("credential expires_at = %v, want %s", credentialExpiresAt, tokenExpiresAt)
	}
	if autoPause == nil || !*autoPause {
		t.Fatalf("autoPause = %v, want true", autoPause)
	}
	if len(warnings) == 0 {
		t.Fatalf("warnings should not be empty")
	}
}

func TestResolveCodexImportExpiryForNoRefreshTokenRequiresExpiry(t *testing.T) {
	item := &codexImportAccount{
		AccessToken:  "opaque-access-token",
		Credentials:  map[string]any{"access_token": "opaque-access-token"},
		WarningTexts: []string{},
	}

	_, _, _, _, err := resolveCodexImportExpiry(CodexSessionImportRequest{}, item)
	if err == nil {
		t.Fatal("resolveCodexImportExpiry error = nil, want missing expiry error")
	}
	if !strings.Contains(err.Error(), "无法解析 accessToken 过期时间") {
		t.Fatalf("error = %v, want missing expiry message", err)
	}
}

func TestResolveCodexImportExpiryForNoRefreshTokenUsesEarlierRequestExpiry(t *testing.T) {
	tokenExpiresAt := time.Now().Add(2 * time.Hour).UTC()
	requestExpiresAt := time.Now().Add(time.Hour).UTC()
	item := &codexImportAccount{
		AccessToken:    "access-token",
		Credentials:    map[string]any{"access_token": "access-token"},
		TokenExpiresAt: &tokenExpiresAt,
		WarningTexts:   []string{},
	}
	reqUnix := requestExpiresAt.Unix()
	req := CodexSessionImportRequest{ExpiresAt: &reqUnix}

	accountExpiresAt, credentialExpiresAt, _, _, err := resolveCodexImportExpiry(req, item)
	if err != nil {
		t.Fatalf("resolveCodexImportExpiry error = %v", err)
	}
	if accountExpiresAt == nil || *accountExpiresAt != requestExpiresAt.Unix() {
		t.Fatalf("account expires_at = %v, want %d", accountExpiresAt, requestExpiresAt.Unix())
	}
	if credentialExpiresAt == nil || credentialExpiresAt.Unix() != requestExpiresAt.Unix() {
		t.Fatalf("credential expires_at = %v, want %s", credentialExpiresAt, requestExpiresAt)
	}
}

func TestCodexIdentityKeysPreferStrongIdentifiers(t *testing.T) {
	keys := buildCodexImportIdentityKeys("acct-1", "user-1", "same@example.com", "token", "refresh")
	if len(keys) == 0 || keys[0] != "account_user:6:acct-16:user-1" {
		t.Fatalf("workspace-scoped user key should have highest priority when refresh token exists: %v", keys)
	}
	if keys[len(keys)-1] != "account:acct-1" {
		t.Fatalf("shared account key should be the last fallback: %v", keys)
	}
	for _, key := range keys {
		if strings.HasPrefix(key, "email:") {
			t.Fatalf("strong identity should not include email fallback: %v", keys)
		}
	}

	keys = buildCodexImportIdentityKeys("", "", "same@example.com", "token", "refresh")
	hasEmail := false
	for _, key := range keys {
		if key == "email:same@example.com" {
			hasEmail = true
		}
	}
	if !hasEmail {
		t.Fatalf("weak identity should include email fallback: %v", keys)
	}

	keys = buildCodexImportIdentityKeys("acct-1", "user-1", "same@example.com", "token", "")
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "access:") {
		t.Fatalf("accessToken-only identity should use only access fingerprint: %v", keys)
	}
}

func TestCodexAccountIndexDoesNotMatchDifferentUsersInSameChatGPTAccount(t *testing.T) {
	existing := service.Account{
		ID: 10,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       "token-1",
			"refresh_token":      "refresh-1",
		},
	}
	index := buildCodexAccountIndex([]service.Account{existing})

	keys := buildCodexImportIdentityKeys("team-1", "user-2", "", "token-2", "refresh-2")
	if got, _ := index.Find(keys, "user-2"); got != nil {
		t.Fatalf("Find matched account ID %d for a different chatgpt_user_id in the same team", got.ID)
	}

	keys = buildCodexImportIdentityKeys("team-1", "user-1", "", "token-2", "refresh-2")
	got, _ := index.Find(keys, "user-1")
	if got == nil || got.ID != existing.ID {
		t.Fatalf("Find by same chatgpt_user_id = %v, want account ID %d", got, existing.ID)
	}
}

func TestCodexAccountIndexFallsBackToAccountKeyWhenRefreshTokenExistsAndUserIDMissing(t *testing.T) {
	// 含 refresh_token 的常规导入沿用 a5638a4e 的兼容逻辑：存量账号缺少
	// chatgpt_user_id 时，携带 user id 的重新导入仍可命中并回填。
	legacy := service.Account{
		ID: 20,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"access_token":       "token-old",
			"refresh_token":      "refresh-old",
		},
	}
	index := buildCodexAccountIndex([]service.Account{legacy})

	keys := buildCodexImportIdentityKeys("team-1", "user-1", "", "token-new", "refresh-new")
	got, matchedKey := index.Find(keys, "user-1")
	if got == nil || got.ID != legacy.ID {
		t.Fatalf("Find legacy account without stored user id = %v, want account ID %d", got, legacy.ID)
	}
	if matchedKey != "account:team-1" {
		t.Fatalf("matched key = %q, want account:team-1", matchedKey)
	}

	// 反向：含 refresh_token 的导入条目无法解析出 user id 时，仍应通过
	// account 键命中已有账号，保持常规导入去重行为。
	full := service.Account{
		ID: 21,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-2",
			"chatgpt_user_id":    "user-9",
			"access_token":       "token-old",
			"refresh_token":      "refresh-old",
		},
	}
	index = buildCodexAccountIndex([]service.Account{full})

	keys = buildCodexImportIdentityKeys("team-2", "", "", "token-opaque", "refresh-new")
	got, _ = index.Find(keys, "")
	if got == nil || got.ID != full.ID {
		t.Fatalf("Find by account key without entry user id = %v, want account ID %d", got, full.ID)
	}
}

func TestCodexAccountIndexAccessTokenOnlyUsesTokenFingerprint(t *testing.T) {
	existing := service.Account{
		ID: 22,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       "token-old",
		},
	}
	index := buildCodexAccountIndex([]service.Account{existing})

	keys := buildCodexImportIdentityKeys("team-1", "user-1", "", "token-new", "")
	if got, matchedKey := index.Find(keys, "user-1"); got != nil {
		t.Fatalf("accessToken-only import matched by %q despite different token: account ID %d", matchedKey, got.ID)
	}

	keys = buildCodexImportIdentityKeys("team-1", "user-1", "", "token-old", "")
	got, matchedKey := index.Find(keys, "user-1")
	if got == nil || got.ID != existing.ID {
		t.Fatalf("Find accessToken-only duplicate by fingerprint = %v, want account ID %d", got, existing.ID)
	}
	if !strings.HasPrefix(matchedKey, "access:") {
		t.Fatalf("matched key = %q, want access fingerprint", matchedKey)
	}
}

func TestCodexAccountIndexKeepsAllCandidatesForSharedAccountKey(t *testing.T) {
	legacy := service.Account{
		ID: 30,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"access_token":       "token-legacy",
			"refresh_token":      "refresh-legacy",
		},
	}
	member := service.Account{
		ID: 31,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"chatgpt_user_id":    "user-2",
			"access_token":       "token-member",
			"refresh_token":      "refresh-member",
		},
	}

	// 无论索引构建顺序如何，携带新 user id 的条目都应跳过 user-2 的账号，
	// 命中缺少 user id 的存量账号，而不是因单一候选被遮蔽而落空。
	for _, accounts := range [][]service.Account{
		{member, legacy},
		{legacy, member},
	} {
		index := buildCodexAccountIndex(accounts)

		keys := buildCodexImportIdentityKeys("team-1", "user-1", "", "token-new", "refresh-new")
		got, matchedKey := index.Find(keys, "user-1")
		if got == nil || got.ID != legacy.ID {
			t.Fatalf("Find with shared account key = %v, want legacy account ID %d", got, legacy.ID)
		}
		if matchedKey != "account:team-1" {
			t.Fatalf("matched key = %q, want account:team-1", matchedKey)
		}

		keys = buildCodexImportIdentityKeys("team-1", "user-2", "", "token-new", "refresh-new")
		got, matchedKey = index.Find(keys, "user-2")
		if got == nil || got.ID != member.ID {
			t.Fatalf("Find by user key = %v, want member account ID %d", got, member.ID)
		}
		if matchedKey != "account_user:6:team-16:user-2" {
			t.Fatalf("matched key = %q, want account_user:6:team-16:user-2", matchedKey)
		}
	}
}

func TestImportCodexSessionsSameUserDifferentWorkspacesCreatesSeparateAccounts(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "shared-user", "refresh-1")},
		{Index: 2, Value: buildCodexRefreshImportValue(t, "workspace-2", "shared-user", "refresh-2")},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 2 || result.Updated != 0 || result.Skipped != 0 || result.Failed != 0 {
		t.Fatalf("result = %+v, want two created accounts", result)
	}
	if len(svc.createdAccounts) != 2 {
		t.Fatalf("created accounts = %d, want 2", len(svc.createdAccounts))
	}
	if got := svc.createdAccounts[0].Credentials["chatgpt_account_id"]; got != "workspace-1" {
		t.Fatalf("first workspace = %v, want workspace-1", got)
	}
	if got := svc.createdAccounts[1].Credentials["chatgpt_account_id"]; got != "workspace-2" {
		t.Fatalf("second workspace = %v, want workspace-2", got)
	}
}

func TestCodexImportIdentityKeySeparatesDelimiterValues(t *testing.T) {
	left := buildCodexImportIdentityKeys("ab:c", "shared-user", "", "", "refresh")
	right := buildCodexImportIdentityKeys("ab", "c:shared-user", "", "", "refresh")
	if left[0] == right[0] {
		t.Fatalf("composite identity keys collided: %q", left[0])
	}
}

func TestImportCodexSessionsSameWorkspaceAccountUpdatesAndDifferentUserIsolated(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	initialEntries := []codexImportEntry{
		{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-1")},
		{Index: 2, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-2", "refresh-2")},
	}

	initialResult, err := handler.importCodexSessions(context.Background(), req, initialEntries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if initialResult.Created != 2 || initialResult.Updated != 0 || initialResult.Skipped != 0 || initialResult.Failed != 0 {
		t.Fatalf("initial result = %+v, want two created accounts", initialResult)
	}

	updateResult, err := handler.importCodexSessions(context.Background(), req, []codexImportEntry{
		{Index: 3, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-3")},
	})
	if err != nil {
		t.Fatalf("importCodexSessions update error = %v", err)
	}
	if updateResult.Created != 0 || updateResult.Updated != 1 || updateResult.Skipped != 0 || updateResult.Failed != 0 {
		t.Fatalf("update result = %+v, want one updated account", updateResult)
	}
	if len(svc.createdAccounts) != 2 || len(svc.updatedAccounts) != 1 {
		t.Fatalf("created = %d, updated = %d, want 2 and 1", len(svc.createdAccounts), len(svc.updatedAccounts))
	}
	if svc.updatedAccounts[0].id != 100 {
		t.Fatalf("updated account ID = %d, want user-1 account ID 100", svc.updatedAccounts[0].id)
	}
	if got := svc.updatedAccounts[0].input.Credentials["chatgpt_user_id"]; got != "user-1" {
		t.Fatalf("updated user = %v, want user-1", got)
	}
}

func TestCodexAccountIndexUpsertReplacesSameAccount(t *testing.T) {
	legacy := service.Account{
		ID: 40,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"access_token":       "token-old",
		},
	}
	index := buildCodexAccountIndex([]service.Account{legacy})

	backfilled := service.Account{
		ID: 40,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       "token-new",
			"refresh_token":      "refresh-new",
		},
	}
	index.Add(backfilled)

	// 回填后同一账号在 account 键下应被原位替换而非残留旧副本：
	// 其他成员的条目不应再通过旧副本（无 user id）命中该账号。
	keys := buildCodexImportIdentityKeys("team-1", "user-2", "", "token-other", "refresh-other")
	if got, matchedKey := index.Find(keys, "user-2"); got != nil {
		t.Fatalf("stale candidate matched after upsert by %q: account ID %d", matchedKey, got.ID)
	}

	keys = buildCodexImportIdentityKeys("team-1", "user-1", "", "token-other", "refresh-other")
	got, _ := index.Find(keys, "user-1")
	if got == nil || got.ID != backfilled.ID {
		t.Fatalf("Find after upsert = %v, want account ID %d", got, backfilled.ID)
	}
	if uid := codexCredentialString(got.Credentials, "chatgpt_user_id"); uid != "user-1" {
		t.Fatalf("upsert did not replace credentials, chatgpt_user_id = %q", uid)
	}
}

func TestCodexAccountIndexUpdateRemovesAllPreviousKeys(t *testing.T) {
	legacy := service.Account{
		ID: 50,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-old",
			"chatgpt_user_id":    "user-old",
			"email":              "old@example.com",
			"access_token":       "access-old",
			"agent_runtime_id":   "runtime-old",
		},
	}
	index := buildCodexAccountIndex([]service.Account{legacy})

	updated := service.Account{
		ID: 50,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-new",
			"chatgpt_user_id":    "user-new",
			"email":              "new@example.com",
			"access_token":       "access-new",
			"agent_runtime_id":   "runtime-new",
		},
	}
	index.Add(updated)

	oldKeys := append(buildCodexStoredIdentityKeys("team-old", "user-old", "old@example.com", "access-old"), "agent:runtime-old")
	for _, key := range oldKeys {
		if got, matchedKey := index.Find([]string{key}, "user-old"); got != nil {
			t.Fatalf("stale account matched by %q: account ID %d", matchedKey, got.ID)
		}
	}

	newKeys := append(buildCodexStoredIdentityKeys("team-new", "user-new", "new@example.com", "access-new"), "agent:runtime-new")
	for _, key := range newKeys {
		got, matchedKey := index.Find([]string{key}, "user-new")
		if got == nil || got.ID != updated.ID {
			t.Fatalf("updated account not found by %q: account=%v matched=%q", key, got, matchedKey)
		}
	}
}

func TestCodexAccountIndexUpdatePreservesSharedKeyCandidateOrder(t *testing.T) {
	first := service.Account{
		ID: 60,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-shared",
			"access_token":       "access-first-old",
		},
	}
	second := service.Account{
		ID: 61,
		Credentials: map[string]any{
			"chatgpt_account_id": "team-shared",
			"access_token":       "access-second",
		},
	}
	index := buildCodexAccountIndex([]service.Account{first, second})

	first.Credentials["access_token"] = "access-first-new"
	index.Add(first)

	got, matchedKey := index.Find([]string{"account:team-shared"}, "")
	if got == nil || got.ID != first.ID {
		t.Fatalf("shared key candidate order changed after update: account=%v matched=%q", got, matchedKey)
	}
}

func TestCodexIdentitySeenDistinguishesTeamMembers(t *testing.T) {
	seen := map[string]codexSeenIdentity{}
	member1 := buildCodexImportIdentityKeys("team-1", "user-1", "", "token-1", "refresh-1")
	markCodexIdentitySeen(seen, member1, 1, "user-1")

	member2 := buildCodexImportIdentityKeys("team-1", "user-2", "", "token-2", "refresh-2")
	if index, ok := firstSeenCodexIdentity(seen, member2, "user-2"); ok {
		t.Fatalf("different team member treated as duplicate of entry %d", index)
	}

	again := buildCodexImportIdentityKeys("team-1", "user-1", "", "token-3", "refresh-3")
	index, ok := firstSeenCodexIdentity(seen, again, "user-1")
	if !ok || index != 1 {
		t.Fatalf("same user re-entry dedup = (%d, %v), want (1, true)", index, ok)
	}

	// 无 user id 的条目不应因共享 account id 与已见团队成员互相去重；
	// 只有相同 access token 指纹才视为重复。
	opaque := buildCodexImportIdentityKeys("team-1", "", "", "token-4", "")
	index, ok = firstSeenCodexIdentity(seen, opaque, "")
	if ok {
		t.Fatalf("entry without user id dedup = (%d, %v), want no match", index, ok)
	}
}

func TestNormalizeCodexImportUsesJWTSubForAccessTokenOnlyIdentity(t *testing.T) {
	accessToken := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"sub": "user-from-access-token",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "workspace-1",
		},
	})

	item, err := normalizeCodexImportEntry(codexImportEntry{Index: 1, Value: accessToken})
	if err != nil {
		t.Fatalf("normalizeCodexImportEntry error = %v", err)
	}
	if item.UserID != "user-from-access-token" {
		t.Fatalf("UserID = %q, want JWT sub", item.UserID)
	}
	if len(item.IdentityKeys) != 1 || !strings.HasPrefix(item.IdentityKeys[0], "access:") {
		t.Fatalf("IdentityKeys = %v, want access fingerprint only for accessToken-only import", item.IdentityKeys)
	}
	if got := item.Credentials["chatgpt_user_id"]; got != "user-from-access-token" {
		t.Fatalf("credential chatgpt_user_id = %v, want JWT sub", got)
	}
}

func TestImportCodexSessionsAccessTokenOnlySameWorkspaceDifferentUsersCreatesTwoAccounts(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: buildCodexAccessOnlyImportValue(t, "workspace-1", "user-1")},
		{Index: 2, Value: buildCodexAccessOnlyImportValue(t, "workspace-1", "user-2")},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 2 || result.Updated != 0 || result.Skipped != 0 || result.Failed != 0 {
		t.Fatalf("result = %+v, want two created accounts", result)
	}
	if len(svc.createdAccounts) != 2 {
		t.Fatalf("created accounts = %d, want 2", len(svc.createdAccounts))
	}
	if svc.createdAccounts[0].Credentials["chatgpt_user_id"] == svc.createdAccounts[1].Credentials["chatgpt_user_id"] {
		t.Fatalf("created accounts share user id: %v", svc.createdAccounts)
	}
}

func TestImportCodexSessionsAccessTokenOnlySameWorkspaceAndUserDifferentTokensCreatesTwoAccounts(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: map[string]any{
			"access_token": buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
				"sub": "shared-user",
				"jti": "token-1",
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_account_id": "workspace-1",
				},
			}),
		}},
		{Index: 2, Value: map[string]any{
			"access_token": buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
				"sub": "shared-user",
				"jti": "token-2",
				"https://api.openai.com/auth": map[string]any{
					"chatgpt_account_id": "workspace-1",
				},
			}),
		}},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 2 || result.Updated != 0 || result.Skipped != 0 || result.Failed != 0 {
		t.Fatalf("result = %+v, want two created accounts", result)
	}
	if len(svc.createdAccounts) != 2 {
		t.Fatalf("created accounts = %d, want 2", len(svc.createdAccounts))
	}
}

func TestImportCodexSessionsAccessTokenOnlySameUserUpdatesExisting(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "workspace-1", "user-1", time.Now().Add(time.Hour))
	svc := newCodexImportMemoryAdminService([]service.Account{{
		ID:       10,
		Name:     "existing",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "workspace-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       existingToken,
		},
		Extra: map[string]any{"openai_long_context_billing_enabled": false},
	}})
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: map[string]any{"access_token": existingToken}},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 0 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want one updated account", result)
	}
	if len(svc.createdAccounts) != 0 {
		t.Fatalf("created accounts = %d, want 0", len(svc.createdAccounts))
	}
	if len(svc.updatedAccounts) != 1 || svc.updatedAccounts[0].id != 10 {
		t.Fatalf("updated accounts = %+v, want account 10", svc.updatedAccounts)
	}
	if got := svc.updatedAccounts[0].input.Extra["openai_long_context_billing_enabled"]; got != false {
		t.Fatalf("openai_long_context_billing_enabled = %v, want false", got)
	}
}

func TestImportCodexSessionsUpgradesAccessTokenOnlyAccountWithRefreshToken(t *testing.T) {
	oldToken := buildCodexAccessTokenWithJTI(t, "workspace-1", "user-1", "old-token", time.Now().Add(time.Hour))
	newToken := buildCodexAccessTokenWithJTI(t, "workspace-1", "user-1", "new-token", time.Now().Add(time.Hour))
	svc := newCodexImportMemoryAdminService([]service.Account{{
		ID:       12,
		Name:     "existing",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "workspace-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       oldToken,
		},
	}})
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: map[string]any{
			"access_token":  newToken,
			"refresh_token": "refresh-new",
		}},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 0 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want one updated account", result)
	}
	if len(svc.updatedAccounts) != 1 || svc.updatedAccounts[0].id != 12 {
		t.Fatalf("updated accounts = %+v, want account 12", svc.updatedAccounts)
	}
	if got := svc.updatedAccounts[0].input.Credentials["refresh_token"]; got != "refresh-new" {
		t.Fatalf("updated refresh_token = %v, want refresh-new", got)
	}
}

func TestImportCodexSessionsAccessTokenOnlyPreservesExistingRefreshToken(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "workspace-1", "user-1", time.Now().Add(time.Hour))
	svc := newCodexImportMemoryAdminService([]service.Account{{
		ID:       13,
		Name:     "existing",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "workspace-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       existingToken,
			"refresh_token":      "refresh-old",
			"client_id":          "client-old",
		},
	}})
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: map[string]any{"access_token": existingToken}},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 0 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want one updated account", result)
	}
	update := svc.updatedAccounts[0].input
	if got := update.Credentials["refresh_token"]; got != "refresh-old" {
		t.Fatalf("refresh_token = %v, want refresh-old", got)
	}
	if got := update.Credentials["client_id"]; got != "client-old" {
		t.Fatalf("client_id = %v, want client-old", got)
	}
	if update.ExpiresAt != nil {
		t.Fatalf("ExpiresAt = %v, want nil to preserve OAuth account expiry", *update.ExpiresAt)
	}
	if update.AutoPauseOnExpired != nil {
		t.Fatalf("AutoPauseOnExpired = %v, want nil to preserve OAuth account scheduling", *update.AutoPauseOnExpired)
	}
}

func TestImportCodexSessionsBatchOldAccessTokenDoesNotRollbackRefreshToken(t *testing.T) {
	oldToken := buildCodexAccessTokenWithJTI(t, "workspace-1", "user-1", "old-token", time.Now().Add(time.Hour))
	newToken := buildCodexAccessTokenWithJTI(t, "workspace-1", "user-1", "new-token", time.Now().Add(time.Hour))
	svc := newCodexImportMemoryAdminService([]service.Account{{
		ID:       14,
		Name:     "existing",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "workspace-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       oldToken,
			"refresh_token":      "refresh-old",
		},
	}})
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: map[string]any{
			"access_token":  newToken,
			"refresh_token": "refresh-new",
		}},
		{Index: 2, Value: map[string]any{"access_token": oldToken}},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Updated != 1 || result.Created != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want first item updated and stale access token created separately", result)
	}
	if len(svc.updatedAccounts) != 1 || svc.updatedAccounts[0].id != 14 {
		t.Fatalf("updated accounts = %+v, want account 14 updated once", svc.updatedAccounts)
	}
	stored, err := svc.GetAccount(context.Background(), 14)
	if err != nil {
		t.Fatalf("GetAccount error = %v", err)
	}
	if got := stored.Credentials["access_token"]; got != newToken {
		t.Fatalf("stored access_token rolled back = %v, want new token", got)
	}
	if got := stored.Credentials["refresh_token"]; got != "refresh-new" {
		t.Fatalf("stored refresh_token = %v, want refresh-new", got)
	}
}

func TestImportCodexSessionsWithRefreshTokenKeepsExistingDedup(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "workspace-1", "user-1", time.Now().Add(time.Hour))
	svc := newCodexImportMemoryAdminService([]service.Account{{
		ID:       11,
		Name:     "existing",
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Credentials: map[string]any{
			"chatgpt_account_id": "workspace-1",
			"chatgpt_user_id":    "user-1",
			"access_token":       existingToken,
			"refresh_token":      "refresh-old",
		},
	}})
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-new")},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 0 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want one updated account", result)
	}
	if got := svc.updatedAccounts[0].input.Credentials["refresh_token"]; got != "refresh-new" {
		t.Fatalf("updated refresh_token = %v, want refresh-new", got)
	}
}

type codexImportMemoryAdminService struct {
	*stubAdminService
	nextID          int64
	updatedAccounts []struct {
		id    int64
		input *service.UpdateAccountInput
	}
}

func newCodexImportMemoryAdminService(accounts []service.Account) *codexImportMemoryAdminService {
	stub := newStubAdminService()
	stub.accounts = append([]service.Account(nil), accounts...)
	return &codexImportMemoryAdminService{
		stubAdminService: stub,
		nextID:           100,
	}
}

func (s *codexImportMemoryAdminService) CreateAccount(ctx context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	s.createdAccounts = append(s.createdAccounts, input)
	if s.createAccountErr != nil {
		return nil, s.createAccountErr
	}
	account := service.Account{
		ID:          s.nextID,
		Name:        input.Name,
		Platform:    input.Platform,
		Type:        input.Type,
		ProxyID:     input.ProxyID,
		Status:      service.StatusActive,
		Credentials: cloneCodexImportTestMap(input.Credentials),
		Extra:       cloneCodexImportTestMap(input.Extra),
	}
	s.nextID++
	s.accounts = append(s.accounts, account)
	return &account, nil
}

func (s *codexImportMemoryAdminService) UpdateAccount(ctx context.Context, id int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.updatedAccounts = append(s.updatedAccounts, struct {
		id    int64
		input *service.UpdateAccountInput
	}{id: id, input: input})
	if s.updateAccountErr != nil {
		return nil, s.updateAccountErr
	}
	for idx := range s.accounts {
		if s.accounts[idx].ID == id {
			s.accounts[idx].Credentials = cloneCodexImportTestMap(input.Credentials)
			s.accounts[idx].Extra = cloneCodexImportTestMap(input.Extra)
			return &s.accounts[idx], nil
		}
	}
	account := service.Account{ID: id, Status: service.StatusActive, Credentials: cloneCodexImportTestMap(input.Credentials)}
	return &account, nil
}

func (s *codexImportMemoryAdminService) GetAccount(ctx context.Context, id int64) (*service.Account, error) {
	for idx := range s.accounts {
		if s.accounts[idx].ID == id {
			return &s.accounts[idx], nil
		}
	}
	return s.stubAdminService.GetAccount(ctx, id)
}

func buildCodexAccessOnlyImportValue(t *testing.T, accountID, userID string) map[string]any {
	t.Helper()
	return map[string]any{
		"access_token": buildCodexAccessToken(t, accountID, userID, time.Now().Add(time.Hour)),
	}
}

func buildCodexRefreshImportValue(t *testing.T, accountID, userID, refreshToken string) map[string]any {
	t.Helper()
	return map[string]any{
		"access_token":  buildCodexAccessToken(t, accountID, userID, time.Now().Add(time.Hour)),
		"refresh_token": refreshToken,
	}
}

func buildCodexAccessToken(t *testing.T, accountID, userID string, exp time.Time) string {
	t.Helper()
	return buildCodexAccessTokenWithJTI(t, accountID, userID, "", exp)
}

func buildCodexAccessTokenWithJTI(t *testing.T, accountID, userID, jti string, exp time.Time) string {
	t.Helper()
	claims := map[string]any{
		"sub": userID,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
		},
	}
	if jti != "" {
		claims["jti"] = jti
	}
	return buildCodexImportTestJWT(t, exp, claims)
}

func cloneCodexImportTestMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func boolPtr(v bool) *bool {
	return &v
}

func buildCodexImportTestJWT(t *testing.T, exp time.Time, extraClaims map[string]any) string {
	t.Helper()
	header := map[string]any{
		"alg": "none",
		"typ": "JWT",
	}
	claims := map[string]any{
		"sub": "user-from-sub",
		"exp": exp.Unix(),
		"iat": time.Now().Unix(),
	}
	for k, v := range extraClaims {
		claims[k] = v
	}
	headerBytes, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	claimBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(headerBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes) + "."
}

func TestImportCodexSessionsSyncUpstreamModelsWritesModelMapping(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	proxyID := int64(7)
	var syncedProxyID *int64
	handler.codexImportModelSync = func(_ context.Context, account *service.Account) (*service.UpstreamModelCatalog, error) {
		syncedProxyID = account.ProxyID
		return &service.UpstreamModelCatalog{Models: []string{"gpt-5.5", "gpt-5.4-mini"}}, nil
	}
	req := CodexSessionImportRequest{
		SkipDefaultGroupBind: boolPtr(true),
		SyncUpstreamModels:   boolPtr(true),
		ProxyID:              &proxyID,
		CredentialExtras:     map[string]any{"model_mapping": map[string]any{"gpt-4o": "gpt-4o"}},
	}
	entries := []codexImportEntry{{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-1")}}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || len(result.Warnings) != 0 {
		t.Fatalf("result = %+v, want one created without warnings", result)
	}
	if _, ok := svc.createdAccounts[0].Credentials["model_mapping"]; ok {
		t.Fatalf("static model_mapping should be dropped on create, got %v", svc.createdAccounts[0].Credentials["model_mapping"])
	}
	if syncedProxyID == nil || *syncedProxyID != proxyID {
		t.Fatalf("sync proxy = %v, want %d", syncedProxyID, proxyID)
	}
	item := result.Items[0]
	if item.SyncedModelsCount == nil || *item.SyncedModelsCount != 2 || item.ModelSyncError != "" {
		t.Fatalf("item = %+v, want synced_models_count=2", item)
	}
	mapping, _ := svc.updatedAccounts[0].input.Credentials["model_mapping"].(map[string]any)
	if len(mapping) != 2 || mapping["gpt-5.5"] != "gpt-5.5" {
		t.Fatalf("model_mapping = %v, want identity mapping of synced models", mapping)
	}
	if svc.updatedAccounts[0].input.Credentials["refresh_token"] != "refresh-1" {
		t.Fatalf("credentials lost on model_mapping write: %v", svc.updatedAccounts[0].input.Credentials)
	}
}

func TestImportCodexSessionsSyncUpstreamModelsFailureKeepsAccount(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	handler.codexImportModelSync = func(context.Context, *service.Account) (*service.UpstreamModelCatalog, error) {
		return nil, &service.UpstreamModelSyncError{Kind: service.UpstreamModelSyncErrorUpstream, Message: "upstream 502"}
	}
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true), SyncUpstreamModels: boolPtr(true)}
	entries := []codexImportEntry{{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-1")}}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || result.Failed != 0 || len(svc.accounts) != 1 || len(svc.updatedAccounts) != 0 {
		t.Fatalf("result = %+v, want account kept without rollback", result)
	}
	item := result.Items[0]
	if item.SyncedModelsCount != nil || !strings.Contains(item.ModelSyncError, "upstream 502") {
		t.Fatalf("item = %+v, want model_sync_error", item)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0].Message, "upstream 502") {
		t.Fatalf("warnings = %+v, want sync failure warning", result.Warnings)
	}
}

func TestImportCodexSessionsWithoutSyncKeepsStaticModelMapping(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	handler.codexImportModelSync = func(context.Context, *service.Account) (*service.UpstreamModelCatalog, error) {
		t.Fatal("sync should not run when sync_upstream_models is false")
		return nil, nil
	}
	req := CodexSessionImportRequest{
		SkipDefaultGroupBind: boolPtr(true),
		SyncUpstreamModels:   boolPtr(false),
		CredentialExtras:     map[string]any{"model_mapping": map[string]any{"gpt-4o": "gpt-4o"}},
	}
	entries := []codexImportEntry{{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-1")}}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || result.Items[0].SyncedModelsCount != nil || result.Items[0].ModelSyncError != "" {
		t.Fatalf("result = %+v, want plain create", result)
	}
	if _, ok := svc.createdAccounts[0].Credentials["model_mapping"]; !ok {
		t.Fatal("static model_mapping should be kept when sync is off")
	}
}

func TestValidateScopedCodexRequestRejectsSyncUpstreamModels(t *testing.T) {
	req := scopedCodexSessionImportRequest{CodexSessionImportRequest: CodexSessionImportRequest{GroupIDs: []int64{}, SyncUpstreamModels: boolPtr(true)}}
	if err := validateScopedCodexRequest(req); err == nil {
		t.Fatal("scoped import should reject sync_upstream_models=true")
	}
}

func TestImportCodexSessionsSyncUpstreamModelsTimeoutKeepsAccountAndContinues(t *testing.T) {
	prev := codexImportModelSyncTimeout
	codexImportModelSyncTimeout = 20 * time.Millisecond
	t.Cleanup(func() { codexImportModelSyncTimeout = prev })

	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	calls := 0
	handler.codexImportModelSync = func(ctx context.Context, _ *service.Account) (*service.UpstreamModelCatalog, error) {
		calls++
		if calls == 1 {
			<-ctx.Done() // 模拟卡死的代理
			return nil, &service.UpstreamModelSyncError{Kind: service.UpstreamModelSyncErrorUpstream, Message: "request failed", Err: ctx.Err()}
		}
		return &service.UpstreamModelCatalog{Models: []string{"gpt-5.5"}}, nil
	}
	req := CodexSessionImportRequest{SkipDefaultGroupBind: boolPtr(true), SyncUpstreamModels: boolPtr(true)}
	entries := []codexImportEntry{
		{Index: 1, Value: buildCodexRefreshImportValue(t, "workspace-1", "user-1", "refresh-1")},
		{Index: 2, Value: buildCodexRefreshImportValue(t, "workspace-2", "user-2", "refresh-2")},
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 2 || result.Failed != 0 {
		t.Fatalf("result = %+v, want both accounts created", result)
	}
	if !strings.Contains(result.Items[0].ModelSyncError, "超时") || result.Items[0].SyncedModelsCount != nil {
		t.Fatalf("first item = %+v, want timeout model_sync_error", result.Items[0])
	}
	if result.Items[1].SyncedModelsCount == nil || *result.Items[1].SyncedModelsCount != 1 {
		t.Fatalf("second item = %+v, want sync to continue after timeout", result.Items[1])
	}
}

func TestParseAndNormalizeCodexImportSupportsSub2apiExportDataFormat(t *testing.T) {
	idToken := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"name":  "Alice Export",
		"email": "alice-export@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-export-1",
			"chatgpt_user_id":    "user-export-1",
			"chatgpt_plan_type":  "plus",
		},
	})
	accessToken := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"https://api.openai.com/profile": map[string]any{
			"email": "profile@example.com",
		},
	})
	payload := "\ufeff" + fmt.Sprintf(`{
		"type": "sub2api-data",
		"version": 1,
		"proxies": [],
		"accounts": [
			{
				"name": "My Exported Codex",
				"platform": "openai",
				"type": "oauth",
				"credentials": {
					"access_token": %q,
					"refresh_token": "rt-export-1",
					"id_token": %q,
					"client_id": "custom-client-id"
				}
			}
		]
	}`, accessToken, idToken)

	entries, err := parseCodexSessionImportEntries(CodexSessionImportRequest{Content: payload})
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}

	item, err := normalizeCodexImportEntry(entries[0])
	if err != nil {
		t.Fatalf("normalizeCodexImportEntry error = %v", err)
	}
	if item.Name != "alice-export@example.com" {
		t.Fatalf("Name = %q, want alice-export@example.com", item.Name)
	}
	if item.ParsedName != "My Exported Codex" {
		t.Fatalf("ParsedName = %q, want My Exported Codex", item.ParsedName)
	}
	if item.Email != "alice-export@example.com" {
		t.Fatalf("Email = %q, want alice-export@example.com", item.Email)
	}
	if item.AccountID != "acct-export-1" || item.UserID != "user-export-1" {
		t.Fatalf("identity = (%q, %q), want (acct-export-1, user-export-1)", item.AccountID, item.UserID)
	}
	if item.Credentials["refresh_token"] != "rt-export-1" {
		t.Fatalf("refresh_token = %v, want rt-export-1", item.Credentials["refresh_token"])
	}
	if item.Credentials["client_id"] != "custom-client-id" {
		t.Fatalf("client_id = %v, want custom-client-id", item.Credentials["client_id"])
	}
}

func TestNormalizeCodexImportSupportsAuthJSONWithTokensAccountIDAndProfileEmail(t *testing.T) {
	accessToken := buildCodexImportTestJWT(t, time.Now().Add(time.Hour), map[string]any{
		"https://api.openai.com/profile": map[string]any{
			"email": "profile-only@example.com",
			"name":  "Profile User",
		},
	})
	raw := map[string]any{
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"access_token":  accessToken,
			"refresh_token": "rt-cli-1",
			"account_id":    "acct-cli-1",
		},
	}

	item, err := normalizeCodexImportEntry(codexImportEntry{Index: 1, Value: raw})
	if err != nil {
		t.Fatalf("normalizeCodexImportEntry error = %v", err)
	}
	if item.Email != "profile-only@example.com" {
		t.Fatalf("Email = %q, want profile-only@example.com", item.Email)
	}
	if item.Name != "profile-only@example.com" {
		t.Fatalf("Name = %q, want profile-only@example.com", item.Name)
	}
	if item.ParsedName != "Profile User" {
		t.Fatalf("ParsedName = %q, want Profile User", item.ParsedName)
	}
	if item.AccountID != "acct-cli-1" {
		t.Fatalf("AccountID = %q, want acct-cli-1", item.AccountID)
	}
}

func TestImportCodexSessionsSupportsRefreshTokenOnlyAndAutoRefreshes(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	freshAccess := buildCodexAccessToken(t, "workspace-rt", "user-rt", time.Now().Add(time.Hour))
	handler.codexImportTokenRefresh = func(_ context.Context, refreshToken, _ string, _ string) (*service.OpenAITokenInfo, error) {
		if refreshToken != "rt-only-1" {
			return nil, fmt.Errorf("unexpected refresh token: %s", refreshToken)
		}
		return &service.OpenAITokenInfo{
			AccessToken:      freshAccess,
			RefreshToken:     "rt-rotated-1",
			ExpiresAt:        time.Now().Add(time.Hour).Unix(),
			Email:            "refreshed@example.com",
			ChatGPTAccountID: "workspace-rt",
			ChatGPTUserID:    "user-rt",
			PlanType:         "plus",
		}, nil
	}

	entries, err := parseCodexSessionImportEntries(CodexSessionImportRequest{
		Content: `{"tokens":{"refresh_token":"rt-only-1"}}`,
	})
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	result, err := handler.importCodexSessions(context.Background(), CodexSessionImportRequest{
		SkipDefaultGroupBind: boolPtr(true),
	}, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want 1 created without failure", result)
	}
	if len(svc.createdAccounts) != 1 {
		t.Fatalf("created accounts = %d, want 1", len(svc.createdAccounts))
	}
	created := svc.createdAccounts[0]
	if created.Name != "refreshed@example.com" {
		t.Fatalf("Name = %q, want refreshed@example.com", created.Name)
	}
	if created.Credentials["access_token"] != freshAccess {
		t.Fatalf("access_token = %v, want refreshed access token", created.Credentials["access_token"])
	}
	if created.Credentials["refresh_token"] != "rt-rotated-1" {
		t.Fatalf("refresh_token = %v, want rt-rotated-1", created.Credentials["refresh_token"])
	}
}

func TestImportCodexSessionsAllowsExpiredAccessTokenWhenRefreshTokenPresent(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	expiredAccess := buildCodexAccessToken(t, "workspace-exp", "user-exp", time.Now().Add(-2*time.Hour))
	freshAccess := buildCodexAccessToken(t, "workspace-exp", "user-exp", time.Now().Add(time.Hour))
	handler.codexImportTokenRefresh = func(_ context.Context, _ string, _ string, _ string) (*service.OpenAITokenInfo, error) {
		return &service.OpenAITokenInfo{
			AccessToken:  freshAccess,
			RefreshToken: "rt-new-exp",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		}, nil
	}

	entries, err := parseCodexSessionImportEntries(CodexSessionImportRequest{
		Content: fmt.Sprintf(`{"type":"codex","email":"exp@example.com","access_token":%q,"refresh_token":"rt-old-exp","expired":"2020-01-01T00:00:00Z"}`, expiredAccess),
	})
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	result, err := handler.importCodexSessions(context.Background(), CodexSessionImportRequest{
		SkipDefaultGroupBind: boolPtr(true),
	}, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want expired access_token + refresh_token imported cleanly", result)
	}
	if svc.createdAccounts[0].Credentials["access_token"] != freshAccess {
		t.Fatalf("access_token = %v, want freshAccess", svc.createdAccounts[0].Credentials["access_token"])
	}
}

func TestImportCodexSessionsRefreshFailureStillKeepsRefreshTokenWithWarning(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	handler.codexImportTokenRefresh = func(_ context.Context, _ string, _ string, _ string) (*service.OpenAITokenInfo, error) {
		return nil, fmt.Errorf("proxy unreachable")
	}

	entries, err := parseCodexSessionImportEntries(CodexSessionImportRequest{
		Content: `{"email":"keep-rt@example.com","refresh_token":"rt-keep-1"}`,
	})
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries error = %v", err)
	}
	result, err := handler.importCodexSessions(context.Background(), CodexSessionImportRequest{
		SkipDefaultGroupBind: boolPtr(true),
	}, entries)
	if err != nil {
		t.Fatalf("importCodexSessions error = %v", err)
	}
	if result.Created != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want account kept with warning", result)
	}
	if len(result.Warnings) == 0 || !strings.Contains(result.Warnings[0].Message, "proxy unreachable") {
		t.Fatalf("warnings = %+v, want refresh failure warning", result.Warnings)
	}
	if svc.createdAccounts[0].Credentials["refresh_token"] != "rt-keep-1" {
		t.Fatalf("refresh_token = %v, want rt-keep-1", svc.createdAccounts[0].Credentials["refresh_token"])
	}
}

func TestNormalizeCodexImportRejectsNonOpenAIOrAPIKeyExportEntries(t *testing.T) {
	if _, err := normalizeCodexImportEntry(codexImportEntry{
		Index: 1,
		Value: map[string]any{"platform": "anthropic", "type": "oauth", "credentials": map[string]any{"access_token": "t"}},
	}); err == nil || !strings.Contains(err.Error(), "anthropic") {
		t.Fatalf("err = %v, want non-openai platform error", err)
	}

	if _, err := normalizeCodexImportEntry(codexImportEntry{
		Index: 1,
		Value: map[string]any{"platform": "openai", "type": "apikey", "credentials": map[string]any{"api_key": "sk-1"}},
	}); err == nil || !strings.Contains(err.Error(), "apikey") {
		t.Fatalf("err = %v, want non-oauth type error", err)
	}
}

func TestCodexImportDefaultNamePrefersEmailOverNameAndFallbacks(t *testing.T) {
	accessToken := buildCodexAccessToken(t, "acct-1", "user-1", time.Now().Add(time.Hour))
	cases := []struct {
		name  string
		value map[string]any
		want  string
	}{
		{
			name:  "email wins over explicit name",
			value: map[string]any{"name": "Display Name", "email": "first@example.com", "access_token": accessToken},
			want:  "first@example.com",
		},
		{
			name:  "falls back to name when email missing",
			value: map[string]any{"name": "Display Only", "access_token": accessToken},
			want:  "Display Only",
		},
		{
			name:  "falls back to accountId when email and name missing",
			value: map[string]any{"access_token": accessToken},
			want:  "acct-1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item, err := normalizeCodexImportEntry(codexImportEntry{Index: 1, Value: tc.value})
			if err != nil {
				t.Fatalf("normalizeCodexImportEntry error = %v", err)
			}
			if item.Name != tc.want {
				t.Fatalf("Name = %q, want %q", item.Name, tc.want)
			}
		})
	}
}

func TestImportCodexSessionsPerItemOverridesCreateUpdateAndRefreshProxy(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "acct-existing", "user-existing", time.Now().Add(time.Hour))
	existingProxy := int64(10)
	svc := newCodexImportMemoryAdminService([]service.Account{
		{
			ID:          50,
			Name:        "old-name",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			ProxyID:     &existingProxy,
			Credentials: map[string]any{"access_token": existingToken, "refresh_token": "rt-old"},
		},
	})
	svc.proxies = []service.Proxy{
		{ID: 10, Name: "Proxy-10", Protocol: "http", Host: "10.0.0.10", Port: 8080, Status: service.StatusActive},
		{ID: 20, Name: "Proxy-20", Protocol: "http", Host: "10.0.0.20", Port: 8080, Status: service.StatusActive},
	}
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	refreshedProxies := map[string]string{}
	handler.codexImportTokenRefresh = func(_ context.Context, refreshToken, proxyURL, _ string) (*service.OpenAITokenInfo, error) {
		refreshedProxies[refreshToken] = proxyURL
		return &service.OpenAITokenInfo{
			AccessToken:  buildCodexAccessToken(t, "acct-"+refreshToken, "user-"+refreshToken, time.Now().Add(time.Hour)),
			RefreshToken: refreshToken + "-new",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
			Email:        refreshToken + "@refreshed.example.com",
		}, nil
	}

	// 混合结构：File 1 为 sub2api-data (accounts[2])，File 2 为 items[1]（带 BOM）
	file1 := fmt.Sprintf(`{"type":"sub2api-data","accounts":[
		{"name":"ShouldUseEmail","credentials":{"email":"one@example.com","refresh_token":"rt-1"}},
		{"name":"UpdatedRaw","credentials":{"access_token":%q,"refresh_token":"rt-2","email":"two@example.com"}}
	]}`, existingToken)
	file2 := "\ufeff" + `{"items":[{"name":"Item3Raw","refresh_token":"rt-3"}]}`

	rawReq := fmt.Sprintf(`{
		"contents": [%q, %q],
		"proxy_id": 10,
		"priority": 50,
		"skip_default_group_bind": true,
		"item_overrides": [
			{"index": 2, "name": "Custom-Two", "proxy_id": 0, "priority": 0},
			{"index": 3, "name": "Custom-Three", "proxy_id": 20, "priority": 12}
		]
	}`, file1, file2)

	var req CodexSessionImportRequest
	if err := json.Unmarshal([]byte(rawReq), &req); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}

	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions: %v", err)
	}
	if result.Created != 2 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want 2 created + 1 updated", result)
	}

	// 条目 1（继承默认）：email 命名、proxy 10、priority 50，且刷新走 proxy 10
	if len(svc.createdAccounts) != 2 {
		t.Fatalf("createdAccounts len = %d, want 2", len(svc.createdAccounts))
	}
	first := svc.createdAccounts[0]
	if first.Name != "one@example.com" {
		t.Fatalf("item 1 name = %q, want one@example.com", first.Name)
	}
	if first.ProxyID == nil || *first.ProxyID != 10 {
		t.Fatalf("item 1 proxy_id = %v, want 10", first.ProxyID)
	}
	if first.Priority != 50 {
		t.Fatalf("item 1 priority = %d, want 50", first.Priority)
	}
	if refreshedProxies["rt-1"] != "http://10.0.0.10:8080" {
		t.Fatalf("rt-1 refresh proxy = %q, want http://10.0.0.10:8080", refreshedProxies["rt-1"])
	}

	// 条目 2（更新已有账号）：自定义名称、显式直连传 &0 清除代理、priority 0
	if len(svc.updatedAccounts) != 1 {
		t.Fatalf("updatedAccounts len = %d, want 1", len(svc.updatedAccounts))
	}
	second := svc.updatedAccounts[0].input
	if second.Name != "Custom-Two" {
		t.Fatalf("item 2 update name = %q, want Custom-Two", second.Name)
	}
	if second.ProxyID == nil || *second.ProxyID != 0 {
		t.Fatalf("item 2 update proxy_id = %v, want &0 (clear proxy)", second.ProxyID)
	}
	if second.Priority == nil || *second.Priority != 0 {
		t.Fatalf("item 2 update priority = %v, want &0", second.Priority)
	}

	// 条目 3（新建）：自定义名称、代理 20、priority 12，且刷新走 proxy 20
	third := svc.createdAccounts[1]
	if third.Name != "Custom-Three" {
		t.Fatalf("item 3 name = %q, want Custom-Three", third.Name)
	}
	if third.ProxyID == nil || *third.ProxyID != 20 {
		t.Fatalf("item 3 proxy_id = %v, want 20", third.ProxyID)
	}
	if third.Priority != 12 {
		t.Fatalf("item 3 priority = %d, want 12", third.Priority)
	}
	if refreshedProxies["rt-3"] != "http://10.0.0.20:8080" {
		t.Fatalf("rt-3 refresh proxy = %q, want http://10.0.0.20:8080", refreshedProxies["rt-3"])
	}
}

func TestImportCodexSessionsExplicitNullProxyOverrideMeansDirectOnCreate(t *testing.T) {
	svc := newCodexImportMemoryAdminService(nil)
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	token := buildCodexAccessToken(t, "acct-direct", "user-direct", time.Now().Add(time.Hour))

	rawReq := fmt.Sprintf(`{
		"content": %q,
		"proxy_id": 10,
		"skip_default_group_bind": true,
		"item_overrides": [{"index": 1, "proxy_id": null}]
	}`, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt-d","email":"d@example.com"}`, token))

	var req CodexSessionImportRequest
	if err := json.Unmarshal([]byte(rawReq), &req); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries: %v", err)
	}
	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions: %v", err)
	}
	if result.Created != 1 || svc.createdAccounts[0].ProxyID != nil {
		t.Fatalf("created = %d, proxy_id = %v, want 1 created with nil proxy_id", result.Created, svc.createdAccounts[0].ProxyID)
	}
	if svc.createdAccounts[0].Priority != defaultCodexImportPriority {
		t.Fatalf("default priority = %d, want %d", svc.createdAccounts[0].Priority, defaultCodexImportPriority)
	}
}

func TestImportCodexSessionsPerItemProxyWithoutTopLevelProxyAndDefaultPriorityOne(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "acct-existing-direct", "user-existing-direct", time.Now().Add(time.Hour))
	existingProxy := int64(10)
	svc := newCodexImportMemoryAdminService([]service.Account{
		{
			ID:          60,
			Name:        "existing-with-proxy",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeOAuth,
			ProxyID:     &existingProxy,
			Credentials: map[string]any{"access_token": existingToken, "refresh_token": "rt-old"},
		},
	})
	svc.proxies = []service.Proxy{
		{ID: 10, Name: "Proxy-10", Protocol: "http", Host: "10.0.0.10", Port: 8080, Status: service.StatusActive},
		{ID: 20, Name: "Proxy-20", Protocol: "http", Host: "10.0.0.20", Port: 8080, Status: service.StatusActive},
	}
	handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	refreshedProxies := map[string]string{}
	handler.codexImportTokenRefresh = func(_ context.Context, refreshToken, proxyURL, _ string) (*service.OpenAITokenInfo, error) {
		refreshedProxies[refreshToken] = proxyURL
		return &service.OpenAITokenInfo{
			AccessToken:  buildCodexAccessToken(t, "acct-"+refreshToken, "user-"+refreshToken, time.Now().Add(time.Hour)),
			RefreshToken: refreshToken + "-new",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
			Email:        refreshToken + "@example.com",
		}, nil
	}

	batch := fmt.Sprintf(`[
		{"email":"direct@example.com","refresh_token":"rt-direct"},
		{"access_token":%q,"refresh_token":"rt-existing","email":"existing@example.com"},
		{"email":"proxied@example.com","refresh_token":"rt-proxied"}
	]`, existingToken)

	// 无顶层 proxy_id、无 priority：每条按 item_overrides 独立生效，默认优先级为 1
	rawReq := fmt.Sprintf(`{
		"content": %q,
		"skip_default_group_bind": true,
		"item_overrides": [
			{"index": 1, "proxy_id": 0},
			{"index": 2, "proxy_id": 0},
			{"index": 3, "proxy_id": 20}
		]
	}`, batch)

	var req CodexSessionImportRequest
	if err := json.Unmarshal([]byte(rawReq), &req); err != nil {
		t.Fatalf("unmarshal req: %v", err)
	}
	entries, err := parseCodexSessionImportEntries(req)
	if err != nil {
		t.Fatalf("parseCodexSessionImportEntries: %v", err)
	}
	result, err := handler.importCodexSessions(context.Background(), req, entries)
	if err != nil {
		t.Fatalf("importCodexSessions: %v", err)
	}
	if result.Created != 2 || result.Updated != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want 2 created + 1 updated", result)
	}

	// 条目 1：直连（ProxyID == nil），默认优先级 1，刷新走直连（""）
	if svc.createdAccounts[0].ProxyID != nil {
		t.Fatalf("item 1 proxy_id = %v, want nil", svc.createdAccounts[0].ProxyID)
	}
	if svc.createdAccounts[0].Priority != 1 {
		t.Fatalf("item 1 priority = %d, want 1", svc.createdAccounts[0].Priority)
	}
	if refreshedProxies["rt-direct"] != "" {
		t.Fatalf("rt-direct refresh proxy = %q, want empty (direct)", refreshedProxies["rt-direct"])
	}

	// 条目 2：更新已有账号显式切为直连（ProxyID == &0）
	if len(svc.updatedAccounts) != 1 || svc.updatedAccounts[0].input.ProxyID == nil || *svc.updatedAccounts[0].input.ProxyID != 0 {
		t.Fatalf("item 2 update proxy_id = %+v, want &0", svc.updatedAccounts)
	}

	// 条目 3：指定代理 20，默认优先级 1，刷新走代理 20
	if svc.createdAccounts[1].ProxyID == nil || *svc.createdAccounts[1].ProxyID != 20 {
		t.Fatalf("item 3 proxy_id = %v, want 20", svc.createdAccounts[1].ProxyID)
	}
	if svc.createdAccounts[1].Priority != 1 {
		t.Fatalf("item 3 priority = %d, want 1", svc.createdAccounts[1].Priority)
	}
	if refreshedProxies["rt-proxied"] != "http://10.0.0.20:8080" {
		t.Fatalf("rt-proxied refresh proxy = %q, want http://10.0.0.20:8080", refreshedProxies["rt-proxied"])
	}
}

func TestBuildCodexItemOverrideMapValidation(t *testing.T) {
	neg := -1
	cases := []struct {
		name      string
		overrides []CodexSessionImportItemOverride
		total     int
	}{
		{name: "index zero", overrides: []CodexSessionImportItemOverride{{Index: 0}}, total: 2},
		{name: "index out of range", overrides: []CodexSessionImportItemOverride{{Index: 3}}, total: 2},
		{name: "duplicate index", overrides: []CodexSessionImportItemOverride{{Index: 1}, {Index: 1}}, total: 2},
		{name: "negative priority", overrides: []CodexSessionImportItemOverride{{Index: 1, Priority: &neg}}, total: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildCodexItemOverrideMap(tc.overrides, tc.total); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
	var bad CodexSessionImportItemOverride
	if err := json.Unmarshal([]byte(`{"index":1,"proxy_id":-5}`), &bad); err == nil {
		t.Fatalf("expected error for negative proxy_id")
	}
}

func TestImportCodexSessionsSchedulableOnlyAppliesToCreatedAccounts(t *testing.T) {
	existingToken := buildCodexAccessToken(t, "acct-existing-sched", "user-existing-sched", time.Now().Add(time.Hour))
	newToken := buildCodexAccessToken(t, "acct-new-sched", "user-new-sched", time.Now().Add(time.Hour))
	batch := fmt.Sprintf(`[
		{"access_token":%q,"refresh_token":"rt-existing","email":"existing@example.com"},
		{"access_token":%q,"refresh_token":"rt-new","email":"new@example.com"}
	]`, existingToken, newToken)

	t.Run("explicit false creates paused account without changing existing account", func(t *testing.T) {
		svc := newCodexImportMemoryAdminService([]service.Account{
			{
				ID:          71,
				Name:        "existing-enabled",
				Platform:    service.PlatformOpenAI,
				Type:        service.AccountTypeOAuth,
				Schedulable: true,
				Credentials: map[string]any{"access_token": existingToken, "refresh_token": "rt-old"},
			},
		})
		handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		schedulable := false
		req := CodexSessionImportRequest{
			Content:     batch,
			Schedulable: &schedulable,
		}
		entries, err := parseCodexSessionImportEntries(req)
		if err != nil {
			t.Fatalf("parseCodexSessionImportEntries: %v", err)
		}
		result, err := handler.importCodexSessions(context.Background(), req, entries)
		if err != nil {
			t.Fatalf("importCodexSessions: %v", err)
		}
		if result.Created != 1 || result.Updated != 1 || result.Failed != 0 {
			t.Fatalf("result = %+v, want 1 created + 1 updated", result)
		}
		if len(svc.createdAccounts) != 1 {
			t.Fatalf("len(createdAccounts) = %d, want 1", len(svc.createdAccounts))
		}
		if svc.createdAccounts[0].Schedulable == nil || *svc.createdAccounts[0].Schedulable {
			t.Fatalf("created Schedulable = %v, want &false", svc.createdAccounts[0].Schedulable)
		}
		// 已有账号的 Schedulable 状态保持不变
		existingAcc, getErr := svc.GetAccount(context.Background(), 71)
		if getErr != nil || existingAcc == nil || !existingAcc.Schedulable {
			t.Fatalf("existing account = %+v (err=%v), want Schedulable=true (unchanged)", existingAcc, getErr)
		}
	})

	t.Run("omitted schedulable stays nil for backward compatibility", func(t *testing.T) {
		svc := newCodexImportMemoryAdminService(nil)
		handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		req := CodexSessionImportRequest{
			Content: fmt.Sprintf(`{"access_token":%q,"email":"compat@example.com"}`, newToken),
		}
		entries, err := parseCodexSessionImportEntries(req)
		if err != nil {
			t.Fatalf("parseCodexSessionImportEntries: %v", err)
		}
		result, err := handler.importCodexSessions(context.Background(), req, entries)
		if err != nil {
			t.Fatalf("importCodexSessions: %v", err)
		}
		if result.Created != 1 {
			t.Fatalf("result = %+v, want 1 created", result)
		}
		if len(svc.createdAccounts) != 1 {
			t.Fatalf("len(createdAccounts) = %d, want 1", len(svc.createdAccounts))
		}
		if svc.createdAccounts[0].Schedulable != nil {
			t.Fatalf("created Schedulable = %v, want nil", *svc.createdAccounts[0].Schedulable)
		}
	})

	t.Run("explicit true forwards true to create", func(t *testing.T) {
		svc := newCodexImportMemoryAdminService(nil)
		handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		schedulable := true
		req := CodexSessionImportRequest{
			Content:     fmt.Sprintf(`{"access_token":%q,"email":"enabled@example.com"}`, newToken),
			Schedulable: &schedulable,
		}
		entries, err := parseCodexSessionImportEntries(req)
		if err != nil {
			t.Fatalf("parseCodexSessionImportEntries: %v", err)
		}
		result, err := handler.importCodexSessions(context.Background(), req, entries)
		if err != nil {
			t.Fatalf("importCodexSessions: %v", err)
		}
		if result.Created != 1 {
			t.Fatalf("result = %+v, want 1 created", result)
		}
		if len(svc.createdAccounts) != 1 {
			t.Fatalf("len(createdAccounts) = %d, want 1", len(svc.createdAccounts))
		}
		if svc.createdAccounts[0].Schedulable == nil || !*svc.createdAccounts[0].Schedulable {
			t.Fatalf("created Schedulable = %v, want &true", svc.createdAccounts[0].Schedulable)
		}
	})

	t.Run("http json binding forwards schedulable=false", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		svc := newCodexImportMemoryAdminService(nil)
		handler := NewAccountHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		router := gin.New()
		router.POST("/api/v1/admin/accounts/import/codex-session", handler.ImportCodexSession)

		body, err := json.Marshal(map[string]any{
			"content":     fmt.Sprintf(`{"access_token":%q,"email":"http-bind@example.com"}`, newToken),
			"schedulable": false,
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		rec := httptest.NewRecorder()
		httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/import/codex-session", bytes.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, httpReq)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if len(svc.createdAccounts) != 1 {
			t.Fatalf("len(createdAccounts) = %d, want 1", len(svc.createdAccounts))
		}
		if svc.createdAccounts[0].Schedulable == nil || *svc.createdAccounts[0].Schedulable {
			t.Fatalf("created Schedulable = %v, want &false", svc.createdAccounts[0].Schedulable)
		}
	})
}
