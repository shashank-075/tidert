package routes

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/truncation"
)

// promptBreakdown is what a request's prompt was made of, in tokens of the model's own tokenizer. Without a public
// tokenizer nothing is counted: measured is false and only the number of each kind of piece is given. When the provider
// reported its count, framing is what it adds around the pieces.
func promptBreakdown(req *schemas.BifrostChatRequest, providerPrompt int) map[string]any {
	if req == nil {
		return nil
	}
	parts := map[string]int{}
	pieces := map[string]int{}
	images := 0
	var tools []map[string]any
	measured := true
	count := func(text string) int {
		if !measured {
			return 0
		}
		n, ok := truncation.ExactTokens(req.Model, text)
		if !ok {
			measured = false
		}
		return n
	}
	if p := req.Params; p != nil {
		for _, t := range p.Tools {
			name, text := toolText(t)
			pieces["tools"]++
			n := count(text)
			parts["tools"] += n
			tools = append(tools, map[string]any{"name": name, "tokens": n})
		}
	}
	for _, m := range req.Input {
		text, calls := messageTexts(m, &images)
		kind := "assistant"
		switch m.Role {
		case schemas.ChatMessageRoleSystem, schemas.ChatMessageRoleDeveloper:
			kind = "instructions"
		case schemas.ChatMessageRoleUser:
			kind = "user"
		case schemas.ChatMessageRoleTool:
			kind = "tool_results"
		}
		pieces[kind]++
		parts[kind] += count(text)
		if calls != "" {
			pieces["tool_calls"]++
			parts["tool_calls"] += count(calls)
		}
	}
	out := map[string]any{"measured": measured, "pieces": pieces}
	if images > 0 {
		out["images"] = images
	}
	if !measured {
		return out
	}
	sum := 0
	for _, n := range parts {
		sum += n
	}
	out["tokens"] = parts
	if providerPrompt > 0 && images == 0 && providerPrompt >= sum {
		out["framing"] = providerPrompt - sum
	}
	sort.SliceStable(tools, func(i, j int) bool { return tools[i]["tokens"].(int) > tools[j]["tokens"].(int) })
	if len(tools) > 0 {
		out["tool_list"] = tools
	}
	return out
}

func toolText(t schemas.ChatTool) (string, string) {
	if f := t.Function; f != nil {
		var b strings.Builder
		b.WriteString(f.Name)
		b.WriteByte('\n')
		if f.Description != nil {
			b.WriteString(*f.Description)
		}
		b.WriteByte('\n')
		if f.Parameters != nil {
			if raw, err := json.Marshal(f.Parameters); err == nil {
				b.Write(raw)
			}
		}
		return f.Name, b.String()
	}
	raw, _ := json.Marshal(t)
	name := string(t.Type)
	if t.Custom != nil {
		if c, err := json.Marshal(t.Custom); err == nil {
			var named struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(c, &named) == nil && named.Name != "" {
				name = named.Name
			}
		}
	}
	return name, string(raw)
}

func messageTexts(m schemas.ChatMessage, images *int) (string, string) {
	var text strings.Builder
	if m.Content != nil {
		if m.Content.ContentStr != nil {
			text.WriteString(*m.Content.ContentStr)
		}
		for _, blk := range m.Content.ContentBlocks {
			if blk.Text != nil {
				text.WriteString(*blk.Text)
			}
			if blk.Type == schemas.ChatContentBlockTypeImage {
				*images++
			}
		}
	}
	var calls strings.Builder
	if m.ChatAssistantMessage != nil {
		for _, tc := range m.ChatAssistantMessage.ToolCalls {
			if tc.Function.Name != nil {
				calls.WriteString(*tc.Function.Name)
				calls.WriteByte('\n')
			}
			calls.WriteString(tc.Function.Arguments)
		}
	}
	return text.String(), calls.String()
}
