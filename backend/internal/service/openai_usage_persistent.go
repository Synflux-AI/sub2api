package service

import (
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
)

func UsageRequestedReasoningEffort(body []byte, model string, requested *string) *string {
	if requested != nil || openai.GPT63ModelID(model) == "" {
		return requested
	}
	root := parseRawJSONView(body)
	effort := root.Get("reasoning.effort")
	if !effort.Exists() {
		effort = root.Get("reasoning_effort")
	}
	var state codexPersistentUsage
	if input := root.Get("input"); input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			switch item.Get("type").Str {
			case responsesConfigurationUpdate:
				if next := item.Get("reasoning.effort"); next.Exists() {
					effort = next
					if !strings.EqualFold(strings.TrimSpace(next.Str), "disabled") {
						state = codexPersistentUsage{}
					}
				}
			case "function_call_output":
				state.reminder = false
			case "message", "":
				state.observeMessage(item)
			}
			return true
		})
	}
	persistent := "persistent"
	switch strings.ToLower(strings.TrimSpace(effort.Str)) {
	case persistent:
		return &persistent
	case "disabled":
		if state.mode && state.budget && state.reminder {
			return &persistent
		}
	}
	if !effort.Exists() {
		deadline := root.Get("reasoning.experimental.persistent.deadline")
		if duration, err := time.ParseDuration(deadline.Str); err == nil && duration > 0 {
			return &persistent
		}
	}
	return nil
}

type codexPersistentUsage struct {
	mode, budget, reminder, budgetUsed bool
}

func (state *codexPersistentUsage) observeMessage(item gjson.Result) {
	switch item.Get("role").Str {
	case "user":
		if state.budgetUsed {
			state.budget = false
		}
		state.reminder = false
	case "assistant":
		state.reminder = false
	case "developer":
		if content := item.Get("content"); content.IsArray() {
			content.ForEach(func(_, part gjson.Result) bool {
				if part.Get("type").Str == "input_text" {
					state.observeText(strings.TrimSpace(part.Get("text").Str))
				}
				return true
			})
		}
	}
}

func (state *codexPersistentUsage) observeText(text string) {
	switch {
	case strings.HasPrefix(text, "<persistent_mode>\n") && strings.HasSuffix(text, "\n</persistent_mode>"):
		instructions := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "<persistent_mode>"), "</persistent_mode>"))
		state.mode = instructions != "" && instructions != "The previously provided persistent-mode instructions no longer apply."
		state.budget, state.reminder = false, false
	case text == "The previous reasoning budget and deadline no longer apply.":
		state.budget = false
	case strings.HasPrefix(text, "<developer_instructions>"):
		if _, deadline, ok := strings.Cut(text, "</developer_instructions>\n\nThe task deadline is "); ok {
			_, err := time.Parse("2006-01-02 15:04:05 UTC.", deadline)
			state.budget, state.budgetUsed = err == nil, false
		}
	case strings.HasPrefix(text, "<current_time_reminder>"):
		_, err := time.Parse("<current_time_reminder>It is 2006-01-02 15:04:05 UTC.</current_time_reminder>", text)
		state.reminder = err == nil
		state.budgetUsed = true
	}
}
