package service

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

var (
	opsTagBareTokenKVRegex = regexp.MustCompile(`(?i)\b(token)(\s*[:=]\s*)("?)([^"\s,&;)}\]]+)("?)`)
	opsTagBareSecretRegex  = regexp.MustCompile(`\b(?:sk-(?:ant-|proj-|svcacct-|org-)?[A-Za-z0-9_\-]{12,}|AIza[0-9A-Za-z_\-]{20,}|ya29\.[0-9A-Za-z_\-\.]{16,}|eyJ[A-Za-z0-9_\-]{6,}\.[A-Za-z0-9_\-]{6,}\.[A-Za-z0-9_\-]{6,})\b`)
)

const (
	// OpsGroupIDKey stores an explicit attempt-level group ID override (for example
	// after switching to a fallback group) for OpsUpstreamErrorEvent attribution.
	OpsGroupIDKey = "ops_group_id"

	opsUpstreamAttemptStateKey = "ops_upstream_attempt_state"
	opsUpstreamErrorTagMaxLen  = 128
	opsErrorBodySniffMaxBytes  = 4096
)

type opsUpstreamAttemptState struct {
	mu                 sync.Mutex
	accountID          int64
	startedAt          time.Time
	finished           bool
	finishedDurationMs int64
	sniffedBody        []byte
	headerErrorType    string
}

type opsErrorBodySniffer struct {
	io.ReadCloser
	state *opsUpstreamAttemptState
	limit int
}

func (r *opsErrorBodySniffer) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 && r.state != nil && r.limit > 0 {
		r.state.mu.Lock()
		if rem := r.limit - len(r.state.sniffedBody); rem > 0 {
			if n < rem {
				rem = n
			}
			r.state.sniffedBody = append(r.state.sniffedBody, p[:rem]...)
		}
		r.state.mu.Unlock()
	}
	return n, err
}

func beginOpsUpstreamAttempt(c *gin.Context, accountID int64) *opsUpstreamAttemptState {
	if c == nil {
		return nil
	}
	state := &opsUpstreamAttemptState{
		accountID: accountID,
		startedAt: time.Now(),
	}
	c.Set(opsUpstreamAttemptStateKey, state)
	return state
}

func finishOpsUpstreamAttempt(state *opsUpstreamAttemptState, resp *http.Response, err error) int64 {
	if state == nil {
		return 0
	}
	elapsedMs := time.Since(state.startedAt).Milliseconds()
	if elapsedMs < 0 {
		elapsedMs = 0
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	if err != nil {
		state.finished = true
		state.finishedDurationMs = elapsedMs
		return elapsedMs
	}
	if resp != nil && resp.StatusCode >= http.StatusBadRequest {
		state.finished = true
		state.finishedDurationMs = elapsedMs
		state.headerErrorType = parseAmznErrorTypeHeader(resp.Header.Get("X-Amzn-Errortype"))
		if resp.Body != nil {
			resp.Body = &opsErrorBodySniffer{
				ReadCloser: resp.Body,
				state:      state,
				limit:      opsErrorBodySniffMaxBytes,
			}
		}
	}
	return elapsedMs
}

func clearOpsUpstreamAttemptState(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(opsUpstreamAttemptStateKey, nil)
}

func currentOpsUpstreamAttemptState(c *gin.Context) *opsUpstreamAttemptState {
	if c == nil {
		return nil
	}
	raw, exists := c.Get(opsUpstreamAttemptStateKey)
	if !exists {
		return nil
	}
	state, ok := raw.(*opsUpstreamAttemptState)
	if !ok {
		return nil
	}
	return state
}

func restoreOpsUpstreamAttemptState(c *gin.Context, state *opsUpstreamAttemptState) {
	if c == nil {
		return
	}
	c.Set(opsUpstreamAttemptStateKey, state)
}

func opsUpstreamAttemptSnapshot(c *gin.Context, accountID int64) (durationMs int64, sniffedBody string, headerErrorType string) {
	if c == nil {
		return 0, "", ""
	}
	raw, exists := c.Get(opsUpstreamAttemptStateKey)
	if !exists {
		return 0, "", ""
	}
	state, ok := raw.(*opsUpstreamAttemptState)
	if !ok || state == nil {
		return 0, "", ""
	}
	if accountID > 0 && state.accountID > 0 && state.accountID != accountID {
		return 0, "", ""
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.finished {
		durationMs = state.finishedDurationMs
	} else if !state.startedAt.IsZero() {
		durationMs = time.Since(state.startedAt).Milliseconds()
	}
	if durationMs < 0 {
		durationMs = 0
	}
	if len(state.sniffedBody) > 0 {
		sniffedBody = string(state.sniffedBody)
	}
	headerErrorType = state.headerErrorType
	return durationMs, sniffedBody, headerErrorType
}

// SetOpsGroupID records the effective group ID for subsequent upstream error
// events in the current Gin context (for example when switching to a fallback group).
func SetOpsGroupID(c *gin.Context, groupID int64) {
	if c == nil || groupID <= 0 {
		return
	}
	c.Set(OpsGroupIDKey, groupID)
}

func resolveOpsAttemptGroupID(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	if raw, ok := c.Get(OpsGroupIDKey); ok {
		if id, ok := raw.(int64); ok && id > 0 {
			return id
		}
	}
	if c.Request != nil {
		if group, ok := c.Request.Context().Value(ctxkey.Group).(*Group); ok && group != nil && group.ID > 0 {
			return group.ID
		}
	}
	if id := apiKeyGroupIDFromContext(c, "api_key"); id > 0 {
		return id
	}
	return apiKeyGroupIDFromContext(c, "ops_fallback_api_key")
}

func apiKeyGroupIDFromContext(c *gin.Context, key string) int64 {
	raw, ok := c.Get(key)
	if !ok {
		return 0
	}
	apiKey, ok := raw.(*APIKey)
	if !ok || apiKey == nil {
		return 0
	}
	if apiKey.GroupID != nil && *apiKey.GroupID > 0 {
		return *apiKey.GroupID
	}
	if apiKey.Group != nil && apiKey.Group.ID > 0 {
		return apiKey.Group.ID
	}
	return 0
}

func applyOpsUpstreamErrorFields(c *gin.Context, ev *OpsUpstreamErrorEvent) {
	if ev == nil {
		return
	}
	attemptDurationMs, sniffedBody, headerErrorType := opsUpstreamAttemptSnapshot(c, ev.AccountID)

	ev.UpstreamErrorCode = strings.TrimSpace(ev.UpstreamErrorCode)
	ev.UpstreamErrorType = strings.TrimSpace(ev.UpstreamErrorType)
	if ev.UpstreamErrorCode == "" || ev.UpstreamErrorType == "" {
		candidates := make([]string, 0, 4)
		if ev.Detail != "" {
			candidates = append(candidates, ev.Detail)
		}
		if ev.UpstreamResponseBody != "" {
			candidates = append(candidates, ev.UpstreamResponseBody)
		}
		if ev.UpstreamStatusCode >= http.StatusBadRequest && sniffedBody != "" {
			candidates = append(candidates, sniffedBody)
		}
		if looksLikeStructuredUpstreamErrorPayload(ev.Message) {
			candidates = append(candidates, ev.Message)
		}
		for _, candidate := range candidates {
			if ev.UpstreamErrorCode != "" && ev.UpstreamErrorType != "" {
				break
			}
			code, errType := parseOpsUpstreamErrorCodeAndType(candidate)
			if ev.UpstreamErrorCode == "" && code != "" {
				ev.UpstreamErrorCode = code
			}
			if ev.UpstreamErrorType == "" && errType != "" {
				ev.UpstreamErrorType = errType
			}
		}
		if ev.UpstreamStatusCode >= http.StatusBadRequest && headerErrorType != "" {
			if ev.UpstreamErrorType == "" {
				ev.UpstreamErrorType = headerErrorType
			}
			if ev.UpstreamErrorCode == "" {
				ev.UpstreamErrorCode = headerErrorType
			}
		}
	}
	ev.UpstreamErrorCode = sanitizeOpsUpstreamErrorTag(ev.UpstreamErrorCode)
	ev.UpstreamErrorType = sanitizeOpsUpstreamErrorTag(ev.UpstreamErrorType)

	if ev.AttemptDurationMs <= 0 && attemptDurationMs > 0 {
		ev.AttemptDurationMs = attemptDurationMs
	}
	if ev.AttemptDurationMs < 0 {
		ev.AttemptDurationMs = 0
	}

	ev.UpstreamModel = strings.TrimSpace(ev.UpstreamModel)
	if ev.UpstreamModel == "" && c != nil {
		ev.UpstreamModel = strings.TrimSpace(c.GetString(OpsUpstreamModelKey))
	}
	ev.UpstreamModel = truncateString(ev.UpstreamModel, opsUpstreamErrorTagMaxLen)

	if ev.GroupID <= 0 {
		ev.GroupID = resolveOpsAttemptGroupID(c)
	}
	if ev.GroupID < 0 {
		ev.GroupID = 0
	}
}

func sanitizeOpsUpstreamErrorTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = sanitizeUpstreamErrorMessage(s)
	s = opsTagBareTokenKVRegex.ReplaceAllString(s, `${1}${2}${3}`+upstreamSensitiveMask+`${5}`)
	s = opsTagBareSecretRegex.ReplaceAllString(s, upstreamSensitiveMask)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return truncateString(s, opsUpstreamErrorTagMaxLen)
}

func looksLikeStructuredUpstreamErrorPayload(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	return s[0] == '{' || s[0] == '[' || strings.HasPrefix(s, "event:") || strings.HasPrefix(s, "data:")
}

func parseAmznErrorTypeHeader(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		s = s[:idx]
	}
	s = stripErrorTypeNamespace(s)
	if !isValidExtractedErrorIdentifier(s) {
		return ""
	}
	return sanitizeOpsUpstreamErrorTag(s)
}

func stripErrorTypeNamespace(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndexByte(s, '#'); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSpace(s)
}

func parseOpsUpstreamErrorCodeAndType(raw string) (code, errType string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "event:") || strings.HasPrefix(s, "data:") ||
		strings.Contains(s, "\ndata:") || strings.Contains(s, "\nevent:") {
		if payload := extractOpsSSEErrorJSON(s); payload != "" {
			return extractOpsErrorCodeAndTypeFromJSON(payload, 0)
		}
		return "", ""
	}
	if s[0] != '{' && s[0] != '[' {
		return "", ""
	}
	return extractOpsErrorCodeAndTypeFromJSON(s, 0)
}

func extractOpsSSEErrorJSON(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	var lastErrorPayload string
	var explicitErrorPayload string
	for _, frame := range strings.Split(normalized, "\n\n") {
		frame = strings.TrimSpace(frame)
		if frame == "" {
			continue
		}
		var eventType string
		var dataLines []string
		for _, line := range strings.Split(frame, "\n") {
			if strings.HasPrefix(line, "event:") {
				eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		if len(dataLines) == 0 {
			continue
		}
		payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
		if payload == "" || payload == "[DONE]" || (payload[0] != '{' && payload[0] != '[') {
			continue
		}
		if eventType == "" {
			eventType = strings.TrimSpace(gjson.Get(payload, "type").String())
		}
		if eventType == "response.failed" {
			return payload
		}
		if eventType == "error" {
			lastErrorPayload = payload
			continue
		}
		if hasExplicitSSEErrorField(payload) {
			explicitErrorPayload = payload
		}
	}
	if lastErrorPayload != "" {
		return lastErrorPayload
	}
	return explicitErrorPayload
}

func hasExplicitSSEErrorField(payload string) bool {
	doc := gjson.Parse(payload)
	if doc.IsArray() {
		first := doc.Get("0")
		if !first.IsObject() {
			return false
		}
		doc = first
	}
	if !doc.IsObject() {
		return false
	}
	if doc.Get("response.error").IsObject() || doc.Get("error").IsObject() {
		return true
	}
	if e := doc.Get("error"); e.Type == gjson.String && isValidExtractedErrorIdentifier(strings.TrimSpace(e.String())) {
		return true
	}
	if bt := doc.Get("__type"); bt.Type == gjson.String && isValidExtractedErrorIdentifier(stripErrorTypeNamespace(bt.String())) {
		return true
	}
	return false
}

func extractOpsErrorCodeAndTypeFromJSON(raw string, depth int) (code, errType string) {
	if depth > 1 {
		return "", ""
	}
	doc := gjson.Parse(raw)
	if doc.IsArray() {
		first := doc.Get("0")
		if !first.IsObject() {
			return "", ""
		}
		doc = first
	}
	if !doc.IsObject() {
		return "", ""
	}

	errObj := doc
	isTopLevel := true
	if res := doc.Get("response.error"); res.IsObject() {
		errObj = res
		isTopLevel = false
	} else if res := doc.Get("error"); res.IsObject() {
		errObj = res
		isTopLevel = false
	}

	if t := errObj.Get("type"); t.Type == gjson.String {
		val := strings.TrimSpace(t.String())
		if isValidExtractedErrorIdentifier(val) && (!isTopLevel || (val != "error" && val != "response.failed")) {
			errType = val
		}
	}
	if errType == "" {
		if st := errObj.Get("status"); st.Type == gjson.String {
			val := strings.TrimSpace(st.String())
			if isValidExtractedErrorIdentifier(val) && !isAllASCIIDigits(val) {
				errType = val
			}
		}
	}
	if errType == "" {
		if bt := doc.Get("__type"); bt.Type == gjson.String {
			val := stripErrorTypeNamespace(bt.String())
			if isValidExtractedErrorIdentifier(val) {
				errType = val
			}
		}
	}

	if c := errObj.Get("code"); c.Type == gjson.String {
		val := strings.TrimSpace(c.String())
		if isValidExtractedErrorIdentifier(val) {
			code = val
		}
	}
	if code == "" {
		code = extractGoogleErrorInfoReason(errObj)
	}
	if code == "" && isTopLevel {
		if e := doc.Get("error"); e.Type == gjson.String {
			val := strings.TrimSpace(e.String())
			if isValidExtractedErrorIdentifier(val) {
				code = val
			}
		}
	}

	if depth == 0 && (code == "" || errType == "") {
		inner := strings.TrimSpace(errObj.Get("message").String())
		if strings.HasPrefix(inner, "{") {
			candidate := inner
			if lastBrace := strings.LastIndexByte(inner, '}'); lastBrace >= 0 {
				candidate = inner[:lastBrace+1]
			}
			innerCode, innerType := extractOpsErrorCodeAndTypeFromJSON(candidate, depth+1)
			if code == "" {
				code = innerCode
			}
			if errType == "" {
				errType = innerType
			}
		}
	}

	if code == "" {
		if c := errObj.Get("code"); c.Type == gjson.Number {
			n := c.Int()
			isHTTPStatus := c.Float() == float64(n) && n >= 100 && n <= 599
			if !isHTTPStatus {
				val := strings.TrimSpace(c.Raw)
				if isValidExtractedErrorIdentifier(val) {
					code = val
				}
			}
		}
	}

	if errType == "" && code != "" {
		errType = inferOpsErrorTypeFromCode(code)
	}
	if code == "" && errType != "" {
		code = errType
	}
	return sanitizeOpsUpstreamErrorTag(code), sanitizeOpsUpstreamErrorTag(errType)
}

func extractGoogleErrorInfoReason(errObj gjson.Result) string {
	details := errObj.Get("details")
	if !details.IsArray() {
		return ""
	}
	fallback := ""
	for _, item := range details.Array() {
		reason := item.Get("reason")
		if reason.Type != gjson.String {
			continue
		}
		val := strings.TrimSpace(reason.String())
		if !isValidExtractedErrorIdentifier(val) {
			continue
		}
		if item.Get("@type").String() == googleRPCTypeErrorInfo {
			return val
		}
		if fallback == "" {
			fallback = val
		}
	}
	return fallback
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isValidExtractedErrorIdentifier(s string) bool {
	if s == "" || len(s) > opsUpstreamErrorTagMaxLen || strings.Contains(s, "://") {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
		isDigit := b >= '0' && b <= '9'
		if !isAlpha && !isDigit && b != '_' && b != '-' && b != '.' && b != ':' && b != '/' {
			return false
		}
	}
	return !opsTagBareSecretRegex.MatchString(s)
}

func inferOpsErrorTypeFromCode(code string) string {
	switch strings.TrimSpace(code) {
	case "rate_limit_exceeded":
		return "rate_limit_error"
	case "permission_denied", "permission_error", "insufficient_permissions", "cyber_policy", "content_policy", "prompt_guard_blocked":
		return "permission_error"
	case "content_policy_violation":
		return "content_policy_violation"
	case "invalid_request", "context_length_exceeded":
		return "invalid_request_error"
	case "server_is_overloaded":
		return "overloaded_error"
	case "service_unavailable", "service_unavailable_error", "server_error":
		return "service_unavailable_error"
	case "authentication_failed":
		return "authentication_error"
	default:
		return ""
	}
}
