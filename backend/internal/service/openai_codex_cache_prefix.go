package service

import (
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
)

func usesCodexCachePrefix(model string) bool {
	switch openai.GPT62ModelID(model) {
	case "gpt-6.2-sol", "gpt-6.2-astra":
		return true
	}
	return openai.GPT63ModelID(model) == "gpt-6.3-astra"
}

func normalizeCodexPrefixSystemMessages(reqBody map[string]any) bool {
	input, ok := reqBody["input"].([]any)
	if !ok {
		return false
	}
	modified := false
	for _, item := range input {
		message, ok := item.(map[string]any)
		if ok && message["role"] == "system" {
			message["role"] = "developer"
			modified = true
		}
	}
	return modified
}

func codexPrefixPosition(input []any) int {
	for index, item := range input {
		message, _ := item.(map[string]any)
		if _, ok := message["tools"].([]any); !ok || message["type"] != "additional_tools" || message["role"] != "developer" {
			return index
		}
	}
	return len(input)
}

func hasCodexDefaultMessage(item any, instructions string) bool {
	message, _ := item.(map[string]any)
	if message["role"] != "developer" {
		return false
	}
	if message["content"] == instructions {
		return true
	}
	content, _ := message["content"].([]any)
	if len(content) != 1 {
		return false
	}
	block, _ := content[0].(map[string]any)
	return block["type"] == "input_text" && block["text"] == instructions
}

func applyCodexDefaultPrefix(reqBody map[string]any, model string) bool {
	previous, _ := reqBody["previous_response_id"].(string)
	if !isInstructionsEmpty(reqBody) || strings.TrimSpace(previous) != "" {
		return false
	}

	var input []any
	switch value := reqBody["input"].(type) {
	case nil:
	case []any:
		input = value
	case string:
		if strings.TrimSpace(value) != "" {
			input = []any{map[string]any{
				"type": "message", "role": "user", "content": value,
			}}
		}
	default:
		// Preserve invalid input for the existing upstream validation rather
		// than replacing caller data with a seemingly valid default message.
		return false
	}

	instructions := defaultCodexSynthInstructions(model)
	position := codexPrefixPosition(input)
	hasDefaultPrefix := position < len(input) && hasCodexDefaultMessage(input[position], instructions)
	if !hasDefaultPrefix {
		reqBody["input"] = slices.Insert[[]any, any](input, position, map[string]any{
			"type": "message", "role": "developer", "content": instructions,
		})
	}
	existing, present := reqBody["instructions"]
	reqBody["instructions"] = ""
	return !hasDefaultPrefix || !present || existing != ""
}

func unchangedCodexJSON(raw gjson.Result, transformed any) bool {
	if !raw.Exists() {
		return false
	}
	data := jsontext.Value(raw.Raw)
	var original any
	return data.IsValid() && decodeOpenAIJSONUseNumber(data, &original) == nil && reflect.DeepEqual(original, transformed)
}

func marshalCodexCacheRequest(body []byte, decoded map[string]any) ([]byte, error) {
	input, ok := decoded["input"].([]any)
	if !ok || input == nil {
		return marshalOpenAIUpstreamJSON(decoded)
	}
	original := gjson.GetManyBytes(body, "input", "tools")
	fields := maps.Clone(decoded)
	delete(fields, "input")
	tools, present := fields["tools"]
	keepTools := present && unchangedCodexJSON(original[1], tools)
	if keepTools {
		delete(fields, "tools")
	}
	out, err := marshalOpenAIUpstreamJSON(fields)
	if err != nil {
		return nil, err
	}
	out = out[:len(out)-1]
	if len(fields) > 0 {
		out = append(out, ',')
	}
	if keepTools {
		out = append(out, `"tools":`...)
		out = append(out, original[1].Raw...)
		out = append(out, ',')
	}
	out = append(out, `"input":[`...)
	items := original[0].Array()
	position := codexPrefixPosition(input)
	for index, item := range input {
		if index > 0 {
			out = append(out, ',')
		}
		source := index
		if index > position && len(input) == len(items)+1 {
			source--
		}
		if source < len(items) && unchangedCodexJSON(items[source], item) {
			out = append(out, items[source].Raw...)
			continue
		}
		encoded, err := marshalOpenAIUpstreamJSON(item)
		if err != nil {
			return nil, err
		}
		out = append(out, encoded...)
	}
	return append(out, ']', '}'), nil
}
