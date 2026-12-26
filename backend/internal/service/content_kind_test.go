//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestIdentifyContentOrigin(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		path    string
		headers []string
		want    ContentOrigin
		init    string
	}{
		{"plain", "/v1/messages", nil, ContentOrigin{}, ContentInitiatorMain},
		{"claude session", "/v1/messages", []string{"X-Claude-Code-Session-Id", "s1"}, ContentOrigin{Client: ContentClientClaudeCode}, ContentInitiatorMain},
		{"claude agent", "/v1/messages", []string{"X-Claude-Code-Session-Id", "s1", "X-Claude-Code-Agent-Id", "a1"}, ContentOrigin{Client: ContentClientClaudeCode, Subagent: true}, ContentInitiatorSubagent},
		{"claude class subagent", "/v1/messages", []string{"X-Claude-Code-Request-Class", "subagent"}, ContentOrigin{Subagent: true}, ContentInitiatorSubagent},
		{"claude class workflow", "/v1/messages", []string{"X-Claude-Code-Request-Class", "workflow"}, ContentOrigin{Subagent: true}, ContentInitiatorSubagent},
		{"claude class compaction beats agent", "/v1/messages", []string{"X-Claude-Code-Request-Class", "compaction", "X-Claude-Code-Agent-Id", "a1"}, ContentOrigin{Auto: true, Subagent: true}, ContentInitiatorAuto},
		{"claude class auxiliary", "/v1/messages", []string{"X-Claude-Code-Request-Class", "auxiliary"}, ContentOrigin{Auto: true}, ContentInitiatorAuto},
		{"claude class unknown ignored", "/v1/messages", []string{"X-Claude-Code-Request-Class", "main"}, ContentOrigin{}, ContentInitiatorMain},
		{"codex originator case insensitive", "/v1/responses", []string{"Originator", "Codex Desktop"}, ContentOrigin{Client: ContentClientCodex}, ContentInitiatorMain},
		{"codex subagent collab", "/v1/responses", []string{"Originator", "codex_exec", "X-OpenAI-Subagent", "collab_spawn"}, ContentOrigin{Client: ContentClientCodex, Subagent: true}, ContentInitiatorSubagent},
		{"codex review stays main", "/v1/responses", []string{"Originator", "codex_exec", "X-OpenAI-Subagent", "review"}, ContentOrigin{Client: ContentClientCodex}, ContentInitiatorMain},
		{"codex compact auto", "/v1/responses", []string{"X-OpenAI-Subagent", "compact"}, ContentOrigin{Auto: true, Subagent: true}, ContentInitiatorAuto},
		{"codex memory_consolidation auto", "/v1/responses", []string{"X-OpenAI-Subagent", "memory_consolidation"}, ContentOrigin{Auto: true, Subagent: true}, ContentInitiatorAuto},
		{"codex guardian auto", "/v1/responses", []string{"X-OpenAI-Subagent", "guardian"}, ContentOrigin{Auto: true, Subagent: true}, ContentInitiatorAuto},
		{"codex turn metadata compaction", "/v1/responses", []string{"Originator", "codex_cli", "X-Codex-Turn-Metadata", `{"request_kind":"compaction"}`}, ContentOrigin{Client: ContentClientCodex, Auto: true}, ContentInitiatorAuto},
		{"codex turn metadata memory", "/v1/responses", []string{"Originator", "codex_cli", "X-Codex-Turn-Metadata", `{"request_kind":"memory"}`}, ContentOrigin{Client: ContentClientCodex, Auto: true}, ContentInitiatorAuto},
		{"codex turn metadata prewarm", "/v1/responses", []string{"Originator", "codex_cli", "X-Codex-Turn-Metadata", `{"request_kind":"prewarm"}`}, ContentOrigin{Client: ContentClientCodex, Auto: true}, ContentInitiatorAuto},
		{"codex turn metadata turn", "/v1/responses", []string{"Originator", "codex_cli", "X-Codex-Turn-Metadata", `{"request_kind":"turn"}`}, ContentOrigin{Client: ContentClientCodex}, ContentInitiatorMain},
		{"codex turn metadata invalid json", "/v1/responses", []string{"Originator", "codex_cli", "X-Codex-Turn-Metadata", `{broken`}, ContentOrigin{Client: ContentClientCodex}, ContentInitiatorMain},
		{"compact path", "/v1/responses/compact", nil, ContentOrigin{Auto: true}, ContentInitiatorAuto},
		{"compact codex alias path", "/backend-api/codex/responses/compact/", nil, ContentOrigin{Auto: true}, ContentInitiatorAuto},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for i := 0; i < len(tc.headers); i += 2 {
				h.Set(tc.headers[i], tc.headers[i+1])
			}
			got := IdentifyContentOrigin(tc.path, h)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.init, got.Initiator())
		})
	}

	t.Run("codex turn metadata 16 KiB boundary", func(t *testing.T) {
		prefix := `{"request_kind":"compaction","pad":"`
		suffix := `"}`
		exact := prefix + strings.Repeat("x", maxCodexTurnMetadataBytes-len(prefix)-len(suffix)) + suffix
		require.Len(t, exact, maxCodexTurnMetadataBytes)
		hExact := http.Header{}
		hExact.Set(codexTurnMetadataHeader, exact)
		require.True(t, IdentifyContentOrigin("/v1/responses", hExact).Auto)

		over := prefix + strings.Repeat("x", maxCodexTurnMetadataBytes-len(prefix)-len(suffix)+1) + suffix
		require.Len(t, over, maxCodexTurnMetadataBytes+1)
		hOver := http.Header{}
		hOver.Set(codexTurnMetadataHeader, over)
		require.False(t, IdentifyContentOrigin("/v1/responses", hOver).Auto)
	})
}

func TestClassifyContent_AllProtocols(t *testing.T) {
	t.Parallel()

	claude := ContentOrigin{Client: ContentClientClaudeCode}
	claudeSub := ContentOrigin{Client: ContentClientClaudeCode, Subagent: true}
	codex := ContentOrigin{Client: ContentClientCodex}
	const reminder = `<system-reminder>\nctx\n</system-reminder>\n`

	cases := []struct {
		name     string
		protocol ContentProtocol
		origin   ContentOrigin
		body     string
		want     ContentMeta
	}{
		// Anthropic Messages
		{"anthropic ask", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":"hello"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"anthropic lookback after assistant", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":[{"type":"tool_result"}]},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"anthropic tool + reminder stays tool", ContentProtocolAnthropicMessages, claude, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]},{"role":"user","content":[{"type":"tool_result"},{"type":"text","text":"` + reminder + `"}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"anthropic tool + follow-up is both", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]},{"role":"user","content":[{"type":"tool_result"}]},{"role":"user","content":"stop"}]}`, ContentMeta{ContentKindBoth, ContentInitiatorMain}},
		{"anthropic reminder only is unknown", ContentProtocolAnthropicMessages, claude, `{"messages":[{"role":"assistant","content":"ok"},{"role":"user","content":[{"type":"text","text":"` + reminder + `"}]}]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"anthropic reminder on non-claude is user text", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]},{"role":"user","content":[{"type":"tool_result"},{"type":"text","text":"<system-reminder>x</system-reminder>"}]}]}`, ContentMeta{ContentKindBoth, ContentInitiatorMain}},
		{"anthropic subagent text", ContentProtocolAnthropicMessages, claudeSub, `{"messages":[{"role":"user","content":[{"type":"text","text":"` + reminder + `"},{"type":"text","text":"investigate"}]}]}`, ContentMeta{ContentKindSubagent, ContentInitiatorSubagent}},
		{"anthropic subagent tool only", ContentProtocolAnthropicMessages, claudeSub, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]},{"role":"user","content":[{"type":"tool_result"}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorSubagent}},
		{"anthropic subagent tool + text", ContentProtocolAnthropicMessages, claudeSub, `{"messages":[{"role":"assistant","content":[{"type":"tool_use"}]},{"role":"user","content":[{"type":"tool_result"},{"type":"text","text":"more"}]}]}`, ContentMeta{ContentKindSubagent, ContentInitiatorSubagent}},
		{"anthropic auto beats subagent", ContentProtocolAnthropicMessages, ContentOrigin{Client: ContentClientClaudeCode, Auto: true, Subagent: true}, `{"messages":[{"role":"user","content":"summarize"}]}`, ContentMeta{ContentKindAuto, ContentInitiatorAuto}},
		{"anthropic case-sensitive keys", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":"real","Content":"fake","Role":"assistant"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"anthropic image is ask", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"AA=="}}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"anthropic trailing assistant prefill lookback", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"ans"},{"role":"user","content":"json"},{"role":"assistant","content":"{"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"anthropic trailing tool_use assistant is unknown", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"text","text":"t"},{"type":"tool_use","id":"1"}]}]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"anthropic trailing tool_use with auto stays auto", ContentProtocolAnthropicMessages, ContentOrigin{Auto: true}, `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"tool_use","id":"1"}]}]}`, ContentMeta{ContentKindAuto, ContentInitiatorAuto}},
		{"anthropic empty object", ContentProtocolAnthropicMessages, ContentOrigin{}, `{}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},

		// OpenAI Chat Completions
		{"chat system + user", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"chat parallel tool roles", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[{"role":"assistant","tool_calls":[{"id":"1"}]},{"role":"tool","content":"a"},{"role":"function","content":"b"}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"chat tool + user image", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[{"role":"assistant","tool_calls":[{"id":"1"}]},{"role":"tool","content":"a"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`, ContentMeta{ContentKindBoth, ContentInitiatorMain}},
		{"chat trailing tool_calls", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"","tool_calls":[{"id":"1"}]}]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"chat trailing plain prefill empty tool_calls", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[{"role":"user","content":"q"},{"role":"assistant","content":"{","tool_calls":[]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},

		// OpenAI Responses (HTTP + WS + compact)
		{"responses string input", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"model":"gpt-5.4","input":"write a poem"}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses ws nested response.create envelope", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"type":"response.create","response":{"model":"gpt-5.4","input":[{"role":"user","content":[{"type":"input_text","text":"ws ask"}]}]}}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses ws flat response.create", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"type":"response.create","model":"gpt-5.4","input":[{"type":"function_call_output","call_id":"1","output":"ok"}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"responses all tool output types", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"input":[{"type":"reasoning","id":"r"},{"type":"function_call_output","call_id":"1","output":"a"},{"type":"custom_tool_call_output","call_id":"2","output":"b"},{"type":"computer_call_output","call_id":"3","output":"c"},{"type":"local_shell_call_output","call_id":"4","output":"d"}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"responses previous_response_id omits history", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"previous_response_id":"resp_1","input":[{"type":"message","role":"assistant","content":"a"},{"role":"user","content":[{"type":"input_text","text":"continue"}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses previous_response_id null keeps history", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"previous_response_id":null,"input":[{"role":"user","content":"old"},{"role":"assistant","content":"a"},{"type":"function_call_output","call_id":"1","output":"ok"}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"responses item_reference skipped", ContentProtocolOpenAIResponses, ContentOrigin{}, `{"input":[{"role":"assistant","content":"a"},{"role":"user","content":"new"},{"type":"item_reference","id":"rs_1"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses compaction_trigger", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"old"},{"role":"assistant","content":"a"},{"type":"compaction_trigger"}]}`, ContentMeta{ContentKindAuto, ContentInitiatorAuto}},
		{"responses compact origin", ContentProtocolOpenAIResponses, ContentOrigin{Auto: true}, `{"input":[{"role":"user","content":"old"}]}`, ContentMeta{ContentKindAuto, ContentInitiatorAuto}},
		{"responses codex context tags filtered", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"},{"type":"input_text","text":"<permissions instructions>p</permissions instructions>"},{"type":"input_text","text":"<collaboration_mode>m</collaboration_mode>"},{"type":"input_text","text":"<turn_aborted>t</turn_aborted>"},{"type":"input_text","text":"# AGENTS.md instructions for /repo\n<INSTRUCTIONS>rules</INSTRUCTIONS>"}]}]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"responses codex context tags + ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":[{"type":"input_text","text":"<environment_context>cwd</environment_context>"},{"type":"input_text","text":"fix bug"}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses codex unclosed tag stays ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"<skill>unclosed"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses codex bare open skill tag stays ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"<skill>"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses codex bare open environment_context tag stays ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"<environment_context>"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses codex bare open turn_aborted tag stays ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"<turn_aborted>"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"responses codex user_shell_command stays ask", ContentProtocolOpenAIResponses, codex, `{"input":[{"role":"user","content":"<user_shell_command>ls</user_shell_command>"}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},

		// Gemini v1beta
		{"gemini text ask", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"gemini inlineData ask", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"gemini fileData ask", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"gs://b/f"}}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"gemini functionResponse tool", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"fn"}}]},{"role":"user","parts":[{"functionResponse":{"name":"fn","response":{"ok":true}}}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role pure functionResponse", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"function","parts":[{"functionResponse":{"name":"fn","response":{"ok":true}}}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role text stays tool", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"function","parts":[{"text":"stdout log"}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role inlineData stays tool", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"function","parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role functionResponse and text stays tool", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"function","parts":[{"functionResponse":{"name":"fn","response":{"ok":true}}},{"text":"extra"}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role multiple functionResponse", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"function","parts":[{"functionResponse":{"name":"fn1","response":{}}},{"functionResponse":{"name":"fn2","response":{}}}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini tool role text stays tool", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"tool","parts":[{"text":"result"}]}]}`, ContentMeta{ContentKindTool, ContentInitiatorMain}},
		{"gemini function role plus user text is both", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"fn"}}]},{"role":"function","parts":[{"text":"result"}]},{"role":"user","parts":[{"text":"explain"}]}]}`, ContentMeta{ContentKindBoth, ContentInitiatorMain}},
		{"gemini both", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"fn"}},{"text":"explain"}]}]}`, ContentMeta{ContentKindBoth, ContentInitiatorMain}},
		{"gemini ignores trailing empty entries", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{},{"role":"user","parts":[]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"gemini trailing model plain prefill lookback", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"text":"{"}]}]}`, ContentMeta{ContentKindAsk, ContentInitiatorMain}},
		{"gemini trailing model functionCall is unknown", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"fn"}}]}]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"gemini empty contents", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},

		// Non-conversation endpoints
		{"non-conversation empty without auto", "", ContentOrigin{}, `{"input":"ignored"}`, ContentMeta{}},
		{"non-conversation auto header marks auto", "", ContentOrigin{Auto: true}, `{"input":"ignored"}`, ContentMeta{ContentKindAuto, ContentInitiatorAuto}},

		// Malformed JSON
		{"malformed standard json", ContentProtocolOpenAIChat, ContentOrigin{}, `{"messages":[1 2]}`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"malformed trailing garbage", ContentProtocolAnthropicMessages, ContentOrigin{}, `{"messages":[{"role":"user","content":"hi"}]} garbage`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
		{"malformed gemini json", ContentProtocolGeminiV1Beta, ContentOrigin{}, `{"contents":[`, ContentMeta{ContentKindUnknown, ContentInitiatorMain}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyContent(tc.protocol, []byte(tc.body), tc.origin)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestClassifyContent_Bounds(t *testing.T) {
	t.Parallel()

	makeMsgs := func(n int) []byte {
		return []byte(`{"messages":[` + strings.Repeat(`{"role":"user","content":"a"},`, n-1) + `{"role":"user","content":"a"}]}`)
	}
	require.Equal(t, ContentMeta{ContentKindAsk, ContentInitiatorMain}, ClassifyContent(ContentProtocolOpenAIChat, makeMsgs(maxContentBlocks), ContentOrigin{}))
	require.Equal(t, ContentMeta{ContentKindUnknown, ContentInitiatorAuto}, ClassifyContent(ContentProtocolOpenAIChat, makeMsgs(maxContentBlocks+1), ContentOrigin{Auto: true}))

	makeParts := func(n int) []byte {
		return []byte(`{"messages":[{"role":"user","content":[` + strings.Repeat(`{"type":"text","text":"a"},`, n-1) + `{"type":"text","text":"a"}]}]}`)
	}
	require.Equal(t, ContentMeta{ContentKindAsk, ContentInitiatorMain}, ClassifyContent(ContentProtocolAnthropicMessages, makeParts(maxContentParts), ContentOrigin{}))
	require.Equal(t, ContentMeta{ContentKindUnknown, ContentInitiatorMain}, ClassifyContent(ContentProtocolAnthropicMessages, makeParts(maxContentParts+1), ContentOrigin{}))

	hostilePrefill := []byte(`{"messages":[{"role":"assistant","content":[` + strings.Repeat(`{"type":"text","text":"a"},`, maxContentParts) + `{"type":"text","text":"a"}]}]}`)
	require.Equal(t, ContentMeta{ContentKindUnknown, ContentInitiatorMain}, ClassifyContent(ContentProtocolAnthropicMessages, hostilePrefill, ContentOrigin{}))

	deep := []byte(strings.Repeat(`{"a":`, maxContentJSONDepth+1) + `1` + strings.Repeat(`}`, maxContentJSONDepth+1))
	require.Equal(t, ContentMeta{ContentKindUnknown, ContentInitiatorMain}, ClassifyContent(ContentProtocolOpenAIResponses, deep, ContentOrigin{}))
}

func TestClientContentMetaSlot_ConcurrentWSReadWriteNoRace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	EnsureClientContentMetaSlot(c)
	origReq := c.Request

	payloads := [][]byte{
		[]byte(`{"type":"response.create","model":"gpt-5.4","input":"hello"}`),
		[]byte(`{"type":"response.create","model":"gpt-5.4","input":[{"type":"function_call_output","call_id":"1","output":"ok"}]}`),
		[]byte(`{"type":"response.create","model":"gpt-5.4"}`),
		nil,
	}
	allowedKinds := map[string]bool{
		"":                 true,
		ContentKindAsk:     true,
		ContentKindTool:    true,
		ContentKindUnknown: true,
	}
	allowedInit := map[string]bool{
		"":                   true,
		ContentInitiatorMain: true,
	}

	const iterations = 200
	var wg sync.WaitGroup
	errCh := make(chan string, 16)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range iterations {
			p := payloads[i%len(payloads)]
			if p == nil {
				SetClientContentMeta(c, ContentMeta{})
				continue
			}
			SetOpenAIResponsesClientContentMeta(c, p)
		}
	}()

	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				meta := ExtractClientContentMeta(c)
				if !allowedKinds[meta.Kind] || !allowedInit[meta.Initiator] {
					select {
					case errCh <- "ExtractClientContentMeta=" + meta.Kind + "/" + meta.Initiator:
					default:
					}
				}
				ctxMeta := ClientContentMetaFromContext(c.Request.Context())
				if !allowedKinds[ctxMeta.Kind] || !allowedInit[ctxMeta.Initiator] {
					select {
					case errCh <- "ClientContentMetaFromContext=" + ctxMeta.Kind + "/" + ctxMeta.Initiator:
					default:
					}
				}
				var streamErr OpsStreamError
				snapshotOpsStreamErrorContext(c, &streamErr)
				if !allowedKinds[streamErr.ContentKind] || !allowedInit[streamErr.ContentInitiator] {
					select {
					case errCh <- "snapshotOpsStreamErrorContext=" + streamErr.ContentKind + "/" + streamErr.ContentInitiator:
					default:
					}
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatalf("unexpected content meta: %s", msg)
	}
	require.Same(t, origReq, c.Request, "atomic content meta slot must never reassign c.Request")
}

func TestWithoutClientContentMeta_ShadowsSlotWithoutMutatingParent(t *testing.T) {
	parentSlotCtx := WithClientContentMetaSlot(context.Background())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(parentSlotCtx)
	SetClientContentMeta(c, ContentMeta{Kind: ContentKindAsk, Initiator: ContentInitiatorMain})
	require.Equal(t, ContentMeta{Kind: ContentKindAsk, Initiator: ContentInitiatorMain}, ClientContentMetaFromContext(parentSlotCtx))

	shadowed := WithoutClientContentMeta(parentSlotCtx)
	require.True(t, ClientContentMetaFromContext(shadowed).IsEmpty())
	require.Equal(t, ContentMeta{Kind: ContentKindAsk, Initiator: ContentInitiatorMain}, ClientContentMetaFromContext(parentSlotCtx))
}

func TestExtractClientContentMeta_ClearedSlotDoesNotFallbackToHeader(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set(claudeCodeRequestClassHeader, "auxiliary")
	c.Request = req
	EnsureClientContentMetaSlot(c)
	require.Equal(t, ContentMeta{Kind: ContentKindAuto, Initiator: ContentInitiatorAuto}, ExtractClientContentMeta(c))

	SetClientContentMeta(c, ContentMeta{})
	require.True(t, ExtractClientContentMeta(c).IsEmpty())
}
