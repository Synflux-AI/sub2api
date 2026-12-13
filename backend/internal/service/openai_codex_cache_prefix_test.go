package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexCachePrefixThreeTurns(t *testing.T) {
	const tools = `[{"type":"function", "name":"lookup","description":"<a&b>","parameters":{"type":"object","properties":{}}}]`
	const history = `{"type":"message", "role":"user","content":"<start&>"}`
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-11", "gpt-6.2-sol", "gpt-6.2-astra"} {
		t.Run(model, func(t *testing.T) {
			account := instructionsEchoOAuthAccount(false)
			base := defaultCodexSynthInstructions(model)
			input := `{"type":"message","role":"system","content":"rules"},` + history
			var previous string
			for turn := 1; turn <= 3; turn++ {
				body := `{"model":"` + model + `","stream":true,"tools":` + tools + `,"input":[` + input + `]}`
				upstream := instructionsEchoUpstream("null")
				_, _, err := instructionsEchoForward(t, account, upstream, body)
				require.NoError(t, err)
				out := gjson.ParseBytes(upstream.lastBody)
				t.Logf("turn=%d topBytes=%d firstRole=%s", turn, len(out.Get("instructions").String()), out.Get("input.0.role"))
				require.Zero(t, len(out.Get("instructions").String()))
				items := out.Get("input").Array()
				require.Len(t, items, 3+2*(turn-1))
				require.Equal(t, "developer", items[0].Get("role").String())
				require.Equal(t, base, items[0].Get("content").String())
				for _, item := range items[1:] {
					require.NotEqual(t, base, item.Get("content").String())
				}
				require.Equal(t, "developer", items[1].Get("role").String())
				require.Equal(t, "rules", items[1].Get("content").String())
				require.Equal(t, history, items[2].Raw)
				require.Equal(t, tools, out.Get("tools").Raw)
				prefix := strings.TrimSuffix(out.Get("input").Raw, "]")
				require.True(t, strings.HasPrefix(prefix, previous))
				previous = prefix
				input += `,{"role":"assistant","content":"ok"},{"role":"user","content":"next"}`
			}
		})
	}
}

func TestCodexCachePrefixBoundaries(t *testing.T) {
	const model = "gpt-6.3-astra"
	base := defaultCodexSynthInstructions(model)
	for _, scenario := range []string{"insert", "existing", "explicit", "continuation"} {
		t.Run(scenario, func(t *testing.T) {
			declaration := map[string]any{"role": "developer", "type": "additional_tools", "tools": []any{map[string]any{"type": "function", "name": "lookup"}}}
			input := []any{declaration}
			body := map[string]any{"model": model}
			switch scenario {
			case "existing":
				input = append(input, map[string]any{"role": "developer", "type": "message", "content": []any{map[string]any{"type": "input_text", "text": base}}})
			case "explicit":
				body["instructions"] = "only this turn"
			case "continuation":
				body["previous_response_id"] = "resp_previous"
			}
			body["input"] = append(input, map[string]any{"role": "user", "content": "before"}, map[string]any{"role": "system", "content": "rules"})
			for pass := 0; pass < 2; pass++ {
				result := applyCodexOAuthTransformWithOptions(body, codexOAuthTransformOptions{})
				require.NoError(t, result.Error)
				items, ok := body["input"].([]any)
				require.True(t, ok)
				require.Equal(t, declaration, items[0])
				switch scenario {
				case "explicit":
					require.Equal(t, "only this turn", body["instructions"])
					require.Len(t, items, 3)
				case "continuation":
					require.Equal(t, "resp_previous", body["previous_response_id"])
					require.Len(t, items, 3)
				default:
					require.Len(t, items, 4)
					require.True(t, hasCodexDefaultMessage(items[1], base))
				}
				user, ok := items[len(items)-2].(map[string]any)
				require.True(t, ok)
				require.Equal(t, "before", user["content"])
				guidance, ok := items[len(items)-1].(map[string]any)
				require.True(t, ok)
				require.Equal(t, "developer", guidance["role"])
				require.Equal(t, "rules", guidance["content"])
			}
		})
	}
}

func TestCodexCachePrefixHTTPDropsPreviousResponse(t *testing.T) {
	const history = `{"role":"user", "content":"hello"}`
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-11", "gpt-6.2-sol", "gpt-6.2-astra"} {
		for _, instructions := range []string{``, `,"instructions":" "`, `,"instructions":null`, `,"instructions":{}`, `,"instructions":"explicit"`} {
			t.Run(model+instructions, func(t *testing.T) {
				body := `{"model":"` + model + `","stream":true,"previous_response_id":"resp_prev","input":[` + history + `]` + instructions + `}`
				upstream := instructionsEchoUpstream("null")
				_, _, err := instructionsEchoForward(t, instructionsEchoOAuthAccount(false), upstream, body)
				require.NoError(t, err)
				out := gjson.ParseBytes(upstream.lastBody)
				require.False(t, out.Get("previous_response_id").Exists())
				items := out.Get("input").Array()
				if gjson.Get(body, "instructions").String() == "explicit" {
					require.Equal(t, "explicit", out.Get("instructions").String())
					require.Len(t, items, 1)
				} else {
					require.Equal(t, `""`, out.Get("instructions").Raw)
					require.Len(t, items, 2)
					require.Equal(t, "developer", items[0].Get("role").String())
					require.Equal(t, defaultCodexSynthInstructions(model), items[0].Get("content").String())
				}
				require.Equal(t, history, items[len(items)-1].Raw)
			})
		}
	}
}

func TestCodexCachePrefixNeverRestoresRemovedFields(t *testing.T) {
	raw := []byte(`{"tools":[{"name":"old"}],"input":[{"role":"system","content":"A"},{"role":"user","role":"developer","content":"B"},{"role":"user","content":"C","internal_chat_message_metadata_passthrough":true}]}`)
	var transformed map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"tools":[{"name":"new"}],"input":[{"role":"developer","content":"A"},{"role":"developer","content":"B"},{"role":"user","content":"C"}]}`), &transformed))
	out, err := marshalCodexCacheRequest(raw, transformed)
	require.NoError(t, err)
	require.Equal(t, "new", gjson.GetBytes(out, "tools.0.name").String())
	require.Equal(t, "developer", gjson.GetBytes(out, "input.0.role").String())
	require.Equal(t, "developer", gjson.GetBytes(out, "input.1.role").String())
	require.NotContains(t, string(out), "internal_chat_message_metadata_passthrough")
}
