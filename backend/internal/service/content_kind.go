package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

// Content kind enum values persisted on usage_logs / ops_error_logs.
// Always return static constants so no reference to request body bytes survives.
const (
	ContentKindAsk      = "ask"
	ContentKindTool     = "tool"
	ContentKindBoth     = "both"
	ContentKindSubagent = "subagent"
	ContentKindAuto     = "auto"
	ContentKindUnknown  = "unknown"
)

// Content initiator enum values persisted alongside content_kind.
const (
	ContentInitiatorMain     = "main"
	ContentInitiatorSubagent = "subagent"
	ContentInitiatorAuto     = "auto"
)

// ContentClient identifies the caller format for context-tag stripping.
type ContentClient string

const (
	ContentClientOther      ContentClient = ""
	ContentClientClaudeCode ContentClient = "claude_code"
	ContentClientCodex      ContentClient = "codex"
)

// ContentProtocol identifies a supported conversation protocol for classification.
type ContentProtocol string

const (
	ContentProtocolAnthropicMessages ContentProtocol = "anthropic_messages"
	ContentProtocolOpenAIChat        ContentProtocol = "openai_chat"
	ContentProtocolOpenAIResponses   ContentProtocol = "openai_responses"
	ContentProtocolGeminiV1Beta      ContentProtocol = "gemini_v1beta"
)

const (
	claudeCodeRequestClassHeader = "X-Claude-Code-Request-Class"
	originatorHeader             = "Originator"

	maxContentBlocks    = 20_000
	maxContentParts     = 20_000
	maxContentJSONDepth = 256

	contentCompactionTrigger = "compaction_trigger"
	contentItemReference     = "item_reference"
	contentReminderOpen      = "<system-reminder>"
	contentReminderClose     = "</system-reminder>"
)

type contentSource uint8

const (
	contentSourceOther contentSource = iota
	contentSourceUser
	contentSourceTool
	contentSourceContext
	contentSourceModel
)

// ContentMeta carries only static enum strings; it never stores prompts or summaries.
type ContentMeta struct {
	Kind      string
	Initiator string
}

// NormalizeContentKind maps raw input to one of the allowed static kind constants or "".
func NormalizeContentKind(raw string) string {
	switch raw {
	case ContentKindAsk:
		return ContentKindAsk
	case ContentKindTool:
		return ContentKindTool
	case ContentKindBoth:
		return ContentKindBoth
	case ContentKindSubagent:
		return ContentKindSubagent
	case ContentKindAuto:
		return ContentKindAuto
	case ContentKindUnknown:
		return ContentKindUnknown
	default:
		return ""
	}
}

// NormalizeContentInitiator maps raw input to one of the allowed static initiator constants or "".
func NormalizeContentInitiator(raw string) string {
	switch raw {
	case ContentInitiatorMain:
		return ContentInitiatorMain
	case ContentInitiatorSubagent:
		return ContentInitiatorSubagent
	case ContentInitiatorAuto:
		return ContentInitiatorAuto
	default:
		return ""
	}
}

// Normalized returns a ContentMeta restricted strictly to static enum constants.
func (m ContentMeta) Normalized() ContentMeta {
	return ContentMeta{
		Kind:      NormalizeContentKind(m.Kind),
		Initiator: NormalizeContentInitiator(m.Initiator),
	}
}

// IsEmpty reports whether both Kind and Initiator are empty.
func (m ContentMeta) IsEmpty() bool {
	return m.Kind == "" && m.Initiator == ""
}

// ContentOrigin captures request-origin signals derived from path and headers.
type ContentOrigin struct {
	Client   ContentClient
	Auto     bool
	Subagent bool
}

// Initiator resolves the initiator with precedence auto > subagent > main.
func (o ContentOrigin) Initiator() string {
	switch {
	case o.Auto:
		return ContentInitiatorAuto
	case o.Subagent:
		return ContentInitiatorSubagent
	default:
		return ContentInitiatorMain
	}
}

// IdentifyContentOrigin detects client, auto, and subagent signals from request path
// and headers, aligned with LinkyGateway reqcontent.Identify and capping
// X-Codex-Turn-Metadata parsing at 16 KiB.
func IdentifyContentOrigin(path string, header http.Header) ContentOrigin {
	var o ContentOrigin
	o.Auto = isResponsesCompactRequestPath(path)
	if header == nil {
		return o
	}

	class := strings.TrimSpace(header.Get(claudeCodeRequestClassHeader))
	codexAgent := strings.TrimSpace(header.Get(openAISubagentHeader))
	switch {
	case strings.TrimSpace(header.Get(claudeCodeSessionHeader)) != "":
		o.Client = ContentClientClaudeCode
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(header.Get(originatorHeader))), "codex"):
		o.Client = ContentClientCodex
	}

	var turn struct {
		RequestKind string `json:"request_kind"`
	}
	if rawMeta := header.Get(codexTurnMetadataHeader); rawMeta != "" && len(rawMeta) <= maxCodexTurnMetadataBytes {
		_ = json.Unmarshal([]byte(rawMeta), &turn)
	}

	if class == "compaction" || class == "auxiliary" {
		o.Auto = true
	}
	switch turn.RequestKind {
	case "compaction", "memory", "prewarm":
		o.Auto = true
	}
	switch codexAgent {
	case "compact", "memory_consolidation", "guardian":
		o.Auto = true
	}
	if strings.TrimSpace(header.Get(claudeCodeAgentIDHeader)) != "" ||
		class == "subagent" || class == "workflow" ||
		(codexAgent != "" && codexAgent != "review") {
		o.Subagent = true
	}
	return o
}

func isResponsesCompactRequestPath(path string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(path), "/")
	switch trimmed {
	case "/v1/responses/compact", "/responses/compact", "/backend-api/codex/responses/compact":
		return true
	default:
		return false
	}
}

// InitialClientContentMetaFromRequest returns auto/auto when explicit auto headers
// or a compact path are present, otherwise empty so non-conversation endpoints and
// early rejections stay unset.
func InitialClientContentMetaFromRequest(req *http.Request) ContentMeta {
	if req == nil {
		return ContentMeta{}
	}
	path := ""
	if req.URL != nil {
		path = req.URL.Path
	}
	if IdentifyContentOrigin(path, req.Header).Auto {
		return ContentMeta{
			Kind:      ContentKindAuto,
			Initiator: ContentInitiatorAuto,
		}
	}
	return ContentMeta{}
}

// ClassifyRequestContent identifies request origin from path/headers and classifies
// the request body purely in memory.
func ClassifyRequestContent(protocol ContentProtocol, path string, header http.Header, body []byte) ContentMeta {
	return ClassifyContent(protocol, body, IdentifyContentOrigin(path, header))
}

// ClassifyContent classifies a request payload purely in memory using only static
// enum strings and bounded zero-copy JSON scanning.
func ClassifyContent(protocol ContentProtocol, raw []byte, origin ContentOrigin) ContentMeta {
	switch protocol {
	case ContentProtocolAnthropicMessages, ContentProtocolOpenAIChat, ContentProtocolOpenAIResponses:
		return classifyStandardContent(protocol, raw, origin)
	case ContentProtocolGeminiV1Beta:
		return classifyGeminiV1Beta(raw, origin)
	default:
		if origin.Auto {
			return ContentMeta{
				Kind:      ContentKindAuto,
				Initiator: ContentInitiatorAuto,
			}
		}
		return ContentMeta{}
	}
}

func finalizeContentMeta(origin ContentOrigin, auto, hasUser, hasTool bool) ContentMeta {
	switch {
	case auto:
		return ContentMeta{Kind: ContentKindAuto, Initiator: ContentInitiatorAuto}
	case hasUser && origin.Subagent:
		return ContentMeta{Kind: ContentKindSubagent, Initiator: ContentInitiatorSubagent}
	case hasUser && hasTool:
		return ContentMeta{Kind: ContentKindBoth, Initiator: origin.Initiator()}
	case hasUser:
		return ContentMeta{Kind: ContentKindAsk, Initiator: origin.Initiator()}
	case hasTool:
		return ContentMeta{Kind: ContentKindTool, Initiator: origin.Initiator()}
	default:
		return ContentMeta{Kind: ContentKindUnknown, Initiator: origin.Initiator()}
	}
}

type contentItemSpan struct {
	start int
	end   int
}

type parsedContentItem struct {
	role         string
	typ          string
	content      []byte
	toolCalls    []byte
	functionCall []byte
}

func classifyStandardContent(protocol ContentProtocol, raw []byte, origin ContentOrigin) ContentMeta {
	unknown := ContentMeta{Kind: ContentKindUnknown, Initiator: origin.Initiator()}
	if protocol == ContentProtocolOpenAIResponses {
		var eventType string
		var responseObj []byte
		ok := eachContentJSONField(raw, func(key []byte, start, end int) bool {
			switch {
			case contentJSONKeyEquals(key, "type"):
				eventType, _ = decodeContentJSONString(raw[start:end])
			case contentJSONKeyEquals(key, "response"):
				v := raw[start:end]
				if len(v) > 0 && v[0] == '{' {
					responseObj = v
				}
			}
			return true
		})
		if !ok {
			return unknown
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(eventType)), "response.") && len(responseObj) > 0 {
			raw = responseObj
		}
	}

	listKey := "messages"
	if protocol == ContentProtocolOpenAIResponses {
		listKey = "input"
	}

	var items []contentItemSpan
	historyOmitted := false
	ok := eachContentJSONField(raw, func(key []byte, start, end int) bool {
		switch {
		case contentJSONKeyEquals(key, listKey):
			if raw[start] != '[' {
				if len(items) >= maxContentBlocks {
					return false
				}
				items = append(items, contentItemSpan{start: start, end: end})
				return true
			}
			return eachContentJSONElement(raw[start:end], func(from, to int) bool {
				if len(items) >= maxContentBlocks {
					return false
				}
				items = append(items, contentItemSpan{start: start + from, end: start + to})
				return true
			})
		case contentJSONKeyEquals(key, "previous_response_id"), contentJSONKeyEquals(key, "conversation"):
			if protocol == ContentProtocolOpenAIResponses {
				v := raw[start:end]
				if string(v) != "null" && string(v) != `""` {
					historyOmitted = true
				}
			}
		}
		return true
	})
	if !ok {
		return unknown
	}

	newStart := 0
	if !historyOmitted {
		i := len(items)
		for ; i > 0; i-- {
			sp := items[i-1]
			it, src := parseContentItem(protocol, raw[sp.start:sp.end])
			if src != contentSourceModel {
				break
			}
			if it.typ == contentItemReference {
				continue
			}
			plain, ok := isPlainAssistantContentItem(it, maxContentParts)
			if !ok {
				return unknown
			}
			if !plain {
				if origin.Auto {
					return ContentMeta{Kind: ContentKindAuto, Initiator: ContentInitiatorAuto}
				}
				return unknown
			}
		}
		for ; i > 0; i-- {
			sp := items[i-1]
			if _, src := parseContentItem(protocol, raw[sp.start:sp.end]); src == contentSourceModel {
				break
			}
		}
		newStart = i
	}

	auto := origin.Auto
	var hasUser, hasTool bool
	totalParts := 0
	for _, sp := range items[newStart:] {
		u, t, isAuto, nextTotal, ok := classifySingleContentItem(protocol, origin.Client, raw[sp.start:sp.end], maxContentParts-totalParts)
		if !ok {
			return unknown
		}
		totalParts += nextTotal
		if isAuto {
			auto = true
		}
		if u {
			hasUser = true
		}
		if t {
			hasTool = true
		}
	}
	return finalizeContentMeta(origin, auto, hasUser, hasTool)
}

func classifySingleContentItem(protocol ContentProtocol, client ContentClient, raw []byte, limit int) (hasUser, hasTool, isAuto bool, used int, ok bool) {
	if limit <= 0 {
		return false, false, false, 0, false
	}
	it, src := parseContentItem(protocol, raw)
	if it.typ == contentCompactionTrigger {
		return false, false, true, 1, true
	}
	if src == contentSourceTool {
		return false, true, false, 1, true
	}
	if src != contentSourceUser && src != contentSourceContext {
		return false, false, false, 1, true
	}

	content := it.content
	if len(raw) > 0 && raw[0] == '"' {
		content = raw
	}
	if text, isStr := decodeContentJSONString(content); isStr {
		u, n := classifyTextParts(client, src, text)
		if n > limit {
			return false, false, false, n, false
		}
		return u, false, false, n, true
	}

	if len(content) == 0 || content[0] != '[' {
		return src == contentSourceUser, false, false, 1, true
	}

	partsCount := 0
	over := false
	complete := eachContentJSONElement(content, func(start, end int) bool {
		if partsCount >= limit {
			over = true
			return false
		}
		b := content[start:end]
		typ, text, hasText := parseContentBlock(b)
		switch {
		case hasText && (typ == "text" || typ == "input_text"):
			u, n := classifyTextParts(client, src, text)
			if u {
				hasUser = true
			}
			partsCount += n
		case protocol == ContentProtocolAnthropicMessages && strings.HasSuffix(typ, "tool_result"):
			hasTool = true
			partsCount++
		case len(b) > 0 && b[0] != '{':
			partsCount++
		default:
			if src == contentSourceUser {
				hasUser = true
			}
			partsCount++
		}
		if partsCount > limit {
			over = true
			return false
		}
		return true
	})
	if over {
		return false, false, false, partsCount, false
	}
	if !complete || partsCount == 0 {
		return src == contentSourceUser, false, false, 1, true
	}
	return hasUser, hasTool, false, partsCount, true
}

func parseContentItem(protocol ContentProtocol, raw []byte) (parsedContentItem, contentSource) {
	var it parsedContentItem
	if len(raw) > 0 && raw[0] == '"' {
		return it, contentSourceUser
	}
	if !eachContentJSONField(raw, func(key []byte, start, end int) bool {
		v := raw[start:end]
		switch {
		case contentJSONKeyEquals(key, "role"):
			it.role, _ = decodeContentJSONString(v)
		case contentJSONKeyEquals(key, "type"):
			it.typ, _ = decodeContentJSONString(v)
		case contentJSONKeyEquals(key, "content"):
			it.content = v
		case contentJSONKeyEquals(key, "tool_calls"):
			it.toolCalls = v
		case contentJSONKeyEquals(key, "function_call"):
			it.functionCall = v
		}
		return true
	}) {
		return parsedContentItem{}, contentSourceOther
	}
	if protocol == ContentProtocolOpenAIResponses && it.typ != "" && it.typ != "message" {
		return it, responsesContentItemSource(it.typ)
	}
	switch it.role {
	case "assistant":
		return it, contentSourceModel
	case "user":
		return it, contentSourceUser
	case "system", "developer":
		return it, contentSourceContext
	case "tool", "function":
		return it, contentSourceTool
	default:
		return it, contentSourceOther
	}
}

func parseContentBlock(raw []byte) (typ, text string, hasText bool) {
	eachContentJSONField(raw, func(key []byte, start, end int) bool {
		switch {
		case contentJSONKeyEquals(key, "type"):
			typ, _ = decodeContentJSONString(raw[start:end])
		case contentJSONKeyEquals(key, "text"):
			text, hasText = decodeContentJSONString(raw[start:end])
		}
		return true
	})
	return typ, text, hasText
}

func responsesContentItemSource(typ string) contentSource {
	switch typ {
	case "reasoning", "compaction", "compaction_summary", "context_compaction", "mcp_list_tools", "mcp_approval_request", contentItemReference:
		return contentSourceModel
	case "additional_tools", "configuration_update", contentCompactionTrigger:
		return contentSourceContext
	}
	switch {
	case strings.HasSuffix(typ, "_call"):
		return contentSourceModel
	case strings.HasSuffix(typ, "_output"):
		return contentSourceTool
	default:
		return contentSourceOther
	}
}

func isPlainAssistantContentItem(it parsedContentItem, limit int) (plain bool, ok bool) {
	if it.role != "assistant" || !isContentJSONNullOrEmptyArray(it.toolCalls) || !isContentJSONNullOrEmptyArray(it.functionCall) {
		return false, true
	}
	if len(it.content) > 0 && it.content[0] == '"' {
		return true, true
	}
	n := 0
	over := false
	valid := eachContentJSONElement(it.content, func(start, end int) bool {
		n++
		if n > limit {
			over = true
			return false
		}
		typ, _, _ := parseContentBlock(it.content[start:end])
		return typ == "text" || typ == "output_text"
	})
	if over {
		return false, false
	}
	return valid && n > 0, true
}

func isContentJSONNullOrEmptyArray(raw []byte) bool {
	return len(raw) == 0 || string(raw) == "null" || string(raw) == "[]"
}

var codexContentContextMarkers = [][2]string{
	{"# AGENTS.md instructions", "</INSTRUCTIONS>"},
	{"<environment_context>", "</environment_context>"},
	{"<permissions instructions>", "</permissions instructions>"},
	{"<collaboration_mode>", "</collaboration_mode>"},
	{"<skill>", "</skill>"},
	{"<turn_aborted>", "</turn_aborted>"},
	{"<subagent_notification>", "</subagent_notification>"},
	{"<recommended_plugins>", "</recommended_plugins>"},
	{"<goal_context>", "</goal_context>"},
}

func classifyTextParts(client ContentClient, source contentSource, text string) (hasUser bool, partCount int) {
	if source == contentSourceUser && client == ContentClientCodex {
		trimmed := strings.TrimSpace(text)
		for _, m := range codexContentContextMarkers {
			if len(trimmed) >= len(m[0])+len(m[1]) &&
				strings.HasPrefix(trimmed, m[0]) &&
				strings.Index(trimmed[len(m[0]):], m[1]) == len(trimmed)-len(m[0])-len(m[1]) {
				source = contentSourceContext
				break
			}
		}
	}
	if source != contentSourceUser {
		return false, 1
	}
	if client != ContentClientClaudeCode {
		return strings.TrimSpace(text) != "", 1
	}
	rest := text
	for {
		body := strings.TrimLeft(rest, " \t\r\n")
		if !strings.HasPrefix(body, contentReminderOpen) {
			break
		}
		_, after, found := strings.Cut(body, contentReminderClose)
		if !found {
			break
		}
		rest = after
	}
	if strings.TrimSpace(rest) == "" {
		return false, 1
	}
	if len(rest) != len(text) {
		return true, 2
	}
	return true, 1
}

type geminiContentEntry struct {
	role  string
	parts []byte
}

func classifyGeminiV1Beta(raw []byte, origin ContentOrigin) ContentMeta {
	unknown := ContentMeta{Kind: ContentKindUnknown, Initiator: origin.Initiator()}
	var entries []geminiContentEntry
	ok := eachContentJSONField(raw, func(key []byte, start, end int) bool {
		if !contentJSONKeyEquals(key, "contents") {
			return true
		}
		v := raw[start:end]
		if len(v) == 0 {
			return true
		}
		if v[0] == '{' {
			if entry, valid := parseNonEmptyGeminiEntry(v); valid {
				entries = append(entries, entry)
			}
			return true
		}
		if v[0] != '[' {
			return true
		}
		count := 0
		return eachContentJSONElement(v, func(from, to int) bool {
			count++
			if count > maxContentBlocks {
				return false
			}
			if entry, valid := parseNonEmptyGeminiEntry(v[from:to]); valid {
				entries = append(entries, entry)
			}
			return true
		})
	})
	if !ok {
		return unknown
	}
	if len(entries) == 0 {
		if origin.Auto {
			return ContentMeta{Kind: ContentKindAuto, Initiator: ContentInitiatorAuto}
		}
		return unknown
	}

	i := len(entries)
	for ; i > 0; i-- {
		if entries[i-1].role != "model" {
			break
		}
		plain, withinLimit := isPlainGeminiModelEntry(entries[i-1].parts, maxContentParts)
		if !withinLimit {
			return unknown
		}
		if !plain {
			if origin.Auto {
				return ContentMeta{Kind: ContentKindAuto, Initiator: ContentInitiatorAuto}
			}
			return unknown
		}
	}
	newEnd := i
	for ; i > 0; i-- {
		if entries[i-1].role == "model" {
			break
		}
	}
	newStart := i

	var hasUser, hasTool bool
	totalParts := 0
	for _, entry := range entries[newStart:newEnd] {
		if entry.role == "system" {
			continue
		}
		if entry.role == "function" || entry.role == "tool" {
			totalParts++
			if totalParts > maxContentParts {
				return unknown
			}
			hasTool = true
			continue
		}
		over := false
		valid := eachContentJSONElement(entry.parts, func(from, to int) bool {
			totalParts++
			if totalParts > maxContentParts {
				over = true
				return false
			}
			u, t := classifyGeminiPart(entry.parts[from:to])
			if u {
				hasUser = true
			}
			if t {
				hasTool = true
			}
			return true
		})
		if over || !valid {
			return unknown
		}
	}
	return finalizeContentMeta(origin, origin.Auto, hasUser, hasTool)
}

func parseNonEmptyGeminiEntry(raw []byte) (geminiContentEntry, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return geminiContentEntry{}, false
	}
	var entry geminiContentEntry
	if !eachContentJSONField(raw, func(key []byte, start, end int) bool {
		switch {
		case contentJSONKeyEquals(key, "role"):
			entry.role, _ = decodeContentJSONString(raw[start:end])
		case contentJSONKeyEquals(key, "parts"):
			entry.parts = raw[start:end]
		}
		return true
	}) {
		return geminiContentEntry{}, false
	}
	if len(entry.parts) == 0 || entry.parts[0] != '[' {
		return geminiContentEntry{}, false
	}
	hasAny := false
	_ = eachContentJSONElement(entry.parts, func(_, _ int) bool {
		hasAny = true
		return false
	})
	if !hasAny {
		return geminiContentEntry{}, false
	}
	return entry, true
}

func isPlainGeminiModelEntry(parts []byte, limit int) (plain bool, withinLimit bool) {
	n := 0
	over := false
	hasText := false
	ok := eachContentJSONElement(parts, func(from, to int) bool {
		n++
		if n > limit {
			over = true
			return false
		}
		p := parts[from:to]
		if len(p) == 0 || p[0] != '{' {
			return false
		}
		isNonText := false
		partHasText := false
		valid := eachContentJSONField(p, func(key []byte, start, end int) bool {
			v := p[start:end]
			switch {
			case contentJSONKeyEquals(key, "functionCall"),
				contentJSONKeyEquals(key, "function_call"),
				contentJSONKeyEquals(key, "executableCode"),
				contentJSONKeyEquals(key, "executable_code"):
				if string(v) != "null" {
					isNonText = true
					return false
				}
			case contentJSONKeyEquals(key, "thought"):
				if string(v) == "true" {
					isNonText = true
					return false
				}
			case contentJSONKeyEquals(key, "text"):
				if _, isStr := decodeContentJSONString(v); isStr {
					partHasText = true
				}
			}
			return true
		})
		if !valid || isNonText || !partHasText {
			return false
		}
		hasText = true
		return true
	})
	if over {
		return false, false
	}
	return ok && hasText, true
}

func classifyGeminiPart(raw []byte) (hasUser, hasTool bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return false, false
	}
	eachContentJSONField(raw, func(key []byte, start, end int) bool {
		v := raw[start:end]
		switch {
		case contentJSONKeyEquals(key, "functionResponse"), contentJSONKeyEquals(key, "function_response"):
			if string(v) != "null" {
				hasTool = true
			}
		case contentJSONKeyEquals(key, "text"):
			if text, isStr := decodeContentJSONString(v); isStr && strings.TrimSpace(text) != "" {
				hasUser = true
			}
		case contentJSONKeyEquals(key, "inlineData"),
			contentJSONKeyEquals(key, "inline_data"),
			contentJSONKeyEquals(key, "fileData"),
			contentJSONKeyEquals(key, "file_data"):
			if string(v) != "null" {
				hasUser = true
			}
		}
		return true
	})
	return hasUser, hasTool
}

// --- Zero-allocation strict raw-byte JSON scanner (case-sensitive keys) ---

func skipContentJSONWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanContentJSONString(b []byte, i int) (start, end, next int, ok bool) {
	if i >= len(b) || b[i] != '"' {
		return 0, 0, 0, false
	}
	i++
	start = i
	for i < len(b) {
		c := b[i]
		if c == '"' {
			return start, i, i + 1, true
		}
		if c == '\\' {
			if i+1 >= len(b) {
				return 0, 0, 0, false
			}
			i += 2
			continue
		}
		if c < 0x20 {
			return 0, 0, 0, false
		}
		i++
	}
	return 0, 0, 0, false
}

func decodeContentJSONString(token []byte) (string, bool) {
	if len(token) < 2 || token[0] != '"' || token[len(token)-1] != '"' {
		return "", false
	}
	inner := token[1 : len(token)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner), true
	}
	var s string
	if err := json.Unmarshal(token, &s); err != nil {
		return "", false
	}
	return s, true
}

func contentJSONKeyEquals(keyToken []byte, target string) bool {
	if len(keyToken) < 2 || keyToken[0] != '"' || keyToken[len(keyToken)-1] != '"' {
		return false
	}
	inner := keyToken[1 : len(keyToken)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		return string(inner) == target
	}
	s, ok := decodeContentJSONString(keyToken)
	return ok && s == target
}

func skipContentJSONValue(b []byte, i, depth int) (int, bool) {
	if depth > maxContentJSONDepth || i >= len(b) {
		return 0, false
	}
	switch b[i] {
	case '"':
		_, _, next, ok := scanContentJSONString(b, i)
		return next, ok
	case '{':
		i = skipContentJSONWS(b, i+1)
		if i >= len(b) {
			return 0, false
		}
		if b[i] == '}' {
			return i + 1, true
		}
		for {
			_, _, next, ok := scanContentJSONString(b, i)
			if !ok {
				return 0, false
			}
			i = skipContentJSONWS(b, next)
			if i >= len(b) || b[i] != ':' {
				return 0, false
			}
			i = skipContentJSONWS(b, i+1)
			vn, ok := skipContentJSONValue(b, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipContentJSONWS(b, vn)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == ',' {
				i = skipContentJSONWS(b, i+1)
				continue
			}
			if b[i] == '}' {
				return i + 1, true
			}
			return 0, false
		}
	case '[':
		i = skipContentJSONWS(b, i+1)
		if i >= len(b) {
			return 0, false
		}
		if b[i] == ']' {
			return i + 1, true
		}
		for {
			vn, ok := skipContentJSONValue(b, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipContentJSONWS(b, vn)
			if i >= len(b) {
				return 0, false
			}
			if b[i] == ',' {
				i = skipContentJSONWS(b, i+1)
				continue
			}
			if b[i] == ']' {
				return i + 1, true
			}
			return 0, false
		}
	case 't':
		if i+4 <= len(b) && b[i+1] == 'r' && b[i+2] == 'u' && b[i+3] == 'e' {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if i+5 <= len(b) && b[i+1] == 'a' && b[i+2] == 'l' && b[i+3] == 's' && b[i+4] == 'e' {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if i+4 <= len(b) && b[i+1] == 'u' && b[i+2] == 'l' && b[i+3] == 'l' {
			return i + 4, true
		}
		return 0, false
	default:
		return skipContentJSONNumber(b, i)
	}
}

func skipContentJSONNumber(b []byte, i int) (int, bool) {
	if i >= len(b) {
		return 0, false
	}
	if b[i] == '-' {
		i++
		if i >= len(b) {
			return 0, false
		}
	}
	if b[i] == '0' {
		i++
	} else if b[i] >= '1' && b[i] <= '9' {
		i++
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, true
}

func eachContentJSONField(raw []byte, visit func(key []byte, start, end int) bool) bool {
	i := skipContentJSONWS(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return false
	}
	i = skipContentJSONWS(raw, i+1)
	if i >= len(raw) {
		return false
	}
	if raw[i] == '}' {
		return skipContentJSONWS(raw, i+1) == len(raw)
	}
	for {
		keyStart, keyEnd, next, ok := scanContentJSONString(raw, i)
		if !ok {
			return false
		}
		i = skipContentJSONWS(raw, next)
		if i >= len(raw) || raw[i] != ':' {
			return false
		}
		start := skipContentJSONWS(raw, i+1)
		end, ok := skipContentJSONValue(raw, start, 1)
		if !ok || !visit(raw[keyStart-1:keyEnd+1], start, end) {
			return false
		}
		i = skipContentJSONWS(raw, end)
		if i >= len(raw) {
			return false
		}
		if raw[i] == '}' {
			return skipContentJSONWS(raw, i+1) == len(raw)
		}
		if raw[i] != ',' {
			return false
		}
		i = skipContentJSONWS(raw, i+1)
	}
}

func eachContentJSONElement(raw []byte, visit func(start, end int) bool) bool {
	i := skipContentJSONWS(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return false
	}
	i = skipContentJSONWS(raw, i+1)
	if i >= len(raw) {
		return false
	}
	if raw[i] == ']' {
		return skipContentJSONWS(raw, i+1) == len(raw)
	}
	for {
		end, ok := skipContentJSONValue(raw, i, 2)
		if !ok || !visit(i, end) {
			return false
		}
		i = skipContentJSONWS(raw, end)
		if i >= len(raw) {
			return false
		}
		if raw[i] == ']' {
			return skipContentJSONWS(raw, i+1) == len(raw)
		}
		if raw[i] != ',' {
			return false
		}
		i = skipContentJSONWS(raw, i+1)
	}
}

// --- Concurrency-safe context slot (mirrors session_id.go) ---

// WithClientContentMetaSlot attaches a concurrency-safe atomic ContentMeta slot onto ctx
// so subsequent WebSocket turns can update or clear classification without reassigning
// *gin.Context.Request across goroutines. Idempotent when a slot is already present.
func WithClientContentMetaSlot(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if slot, ok := ctx.Value(ctxkey.ContentMeta).(*atomic.Pointer[ContentMeta]); ok && slot != nil {
		return ctx
	}
	slot := &atomic.Pointer[ContentMeta]{}
	if existing := ClientContentMetaFromContext(ctx); !existing.IsEmpty() {
		slot.Store(&existing)
	}
	return context.WithValue(ctx, ctxkey.ContentMeta, slot)
}

// EnsureClientContentMetaSlot mounts an atomic ContentMeta slot on c.Request.Context()
// if one is not already installed. Call from single-goroutine request setup before
// starting concurrent WebSocket relay goroutines.
func EnsureClientContentMetaSlot(c *gin.Context) {
	if c == nil || c.Request == nil {
		return
	}
	if slot, ok := c.Request.Context().Value(ctxkey.ContentMeta).(*atomic.Pointer[ContentMeta]); ok && slot != nil {
		return
	}
	ctx := WithClientContentMetaSlot(c.Request.Context())
	if ClientContentMetaFromContext(ctx).IsEmpty() {
		if autoMeta := InitialClientContentMetaFromRequest(c.Request); !autoMeta.IsEmpty() {
			if slot, ok := ctx.Value(ctxkey.ContentMeta).(*atomic.Pointer[ContentMeta]); ok && slot != nil {
				slot.Store(&autoMeta)
			}
		}
	}
	c.Request = c.Request.WithContext(ctx)
}

// WithClientContentMeta attaches a normalized ContentMeta value onto ctx.
// Empty values leave ctx unchanged.
func WithClientContentMeta(ctx context.Context, meta ContentMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := meta.Normalized()
	if normalized.IsEmpty() {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.ContentMeta, normalized)
}

// WithoutClientContentMeta returns a child context that shadows any parent
// ContentMeta value or atomic slot with an empty ContentMeta{} without mutating parent.
func WithoutClientContentMeta(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithValue(ctx, ctxkey.ContentMeta, ContentMeta{})
}

// SetClientContentMeta writes normalized ContentMeta onto c.Request.Context().
// When an atomic slot is mounted (via RequestLogger or EnsureClientContentMetaSlot),
// it atomically stores the value (or nil to clear previous turn) without reassigning c.Request.
func SetClientContentMeta(c *gin.Context, meta ContentMeta) {
	if c == nil || c.Request == nil {
		return
	}
	normalized := meta.Normalized()
	if slot, ok := c.Request.Context().Value(ctxkey.ContentMeta).(*atomic.Pointer[ContentMeta]); ok && slot != nil {
		if normalized.IsEmpty() {
			slot.Store(nil)
			return
		}
		slot.Store(&normalized)
		return
	}
	if normalized.IsEmpty() {
		if c.Request.Context().Value(ctxkey.ContentMeta) != nil {
			c.Request = c.Request.WithContext(WithoutClientContentMeta(c.Request.Context()))
		}
		return
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.ContentMeta, normalized))
}

// ClientContentMetaFromContext returns the normalized ContentMeta stored on ctx,
// handling *atomic.Pointer[ContentMeta], ContentMeta, and *ContentMeta.
func ClientContentMetaFromContext(ctx context.Context) ContentMeta {
	if ctx == nil {
		return ContentMeta{}
	}
	switch v := ctx.Value(ctxkey.ContentMeta).(type) {
	case *atomic.Pointer[ContentMeta]:
		if v == nil {
			return ContentMeta{}
		}
		if p := v.Load(); p != nil {
			return p.Normalized()
		}
		return ContentMeta{}
	case ContentMeta:
		return v.Normalized()
	case *ContentMeta:
		if v == nil {
			return ContentMeta{}
		}
		return v.Normalized()
	default:
		return ContentMeta{}
	}
}

// ExtractClientContentMeta returns ContentMeta from request context when the key is
// present (including an empty/cleared atomic slot or WithoutClientContentMeta shadow).
// Only when ctxkey.ContentMeta is completely absent does it fall back to explicit
// auto-header/compact-path detection.
func ExtractClientContentMeta(c *gin.Context) ContentMeta {
	if c == nil || c.Request == nil {
		return ContentMeta{}
	}
	if c.Request.Context().Value(ctxkey.ContentMeta) != nil {
		return ClientContentMetaFromContext(c.Request.Context())
	}
	return InitialClientContentMetaFromRequest(c.Request)
}

func setProtocolClientContentMeta(c *gin.Context, protocol ContentProtocol, body []byte) {
	if c == nil || c.Request == nil {
		return
	}
	path := ""
	if c.Request.URL != nil {
		path = c.Request.URL.Path
	}
	SetClientContentMeta(c, ClassifyRequestContent(protocol, path, c.Request.Header, body))
}

// SetAnthropicClientContentMeta classifies an Anthropic Messages payload and stores it on c.
func SetAnthropicClientContentMeta(c *gin.Context, body []byte) {
	setProtocolClientContentMeta(c, ContentProtocolAnthropicMessages, body)
}

// SetOpenAIChatClientContentMeta classifies an OpenAI Chat Completions payload and stores it on c.
func SetOpenAIChatClientContentMeta(c *gin.Context, body []byte) {
	setProtocolClientContentMeta(c, ContentProtocolOpenAIChat, body)
}

// SetOpenAIResponsesClientContentMeta classifies an OpenAI Responses HTTP, compact, or WS payload and stores it on c.
func SetOpenAIResponsesClientContentMeta(c *gin.Context, body []byte) {
	setProtocolClientContentMeta(c, ContentProtocolOpenAIResponses, body)
}

// SetGeminiClientContentMeta classifies a Gemini v1beta generateContent payload and stores it on c.
func SetGeminiClientContentMeta(c *gin.Context, body []byte) {
	setProtocolClientContentMeta(c, ContentProtocolGeminiV1Beta, body)
}
