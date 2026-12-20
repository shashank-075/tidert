package routes

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/truncation"
)

// generatedText keeps what a stream sent the client, so a stream that ends
// before the provider reports its usage is still billed for it.
type generatedText struct {
	b       strings.Builder
	keep    bool
	choices map[int]*streamedChoice
	order   []int
}

type streamedChoice struct {
	content   strings.Builder
	reasoning strings.Builder
	refusal   strings.Builder
	finish    string
	calls     map[uint16]*streamedCall
	callOrder []uint16
}

type streamedCall struct {
	id, typ, name string
	args          strings.Builder
}

func (g *generatedText) add(chunk *schemas.BifrostStreamChunk) {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return
	}
	for _, ch := range chunk.BifrostChatResponse.Choices {
		if ch.ChatStreamResponseChoice == nil || ch.ChatStreamResponseChoice.Delta == nil {
			continue
		}
		d := ch.ChatStreamResponseChoice.Delta
		if g.keep {
			g.keepDelta(ch.Index, ch.FinishReason, d)
		}
		if d.Content != nil {
			g.b.WriteString(*d.Content)
		}
		if d.Reasoning != nil {
			g.b.WriteString(*d.Reasoning)
		}
		if d.Refusal != nil {
			g.b.WriteString(*d.Refusal)
		}
		for _, tc := range d.ToolCalls {
			if tc.Function.Name != nil {
				g.b.WriteString(*tc.Function.Name)
			}
			g.b.WriteString(tc.Function.Arguments)
		}
	}
}

func (g *generatedText) keepDelta(index int, finish *string, d *schemas.ChatStreamResponseChoiceDelta) {
	if g.choices == nil {
		g.choices = map[int]*streamedChoice{}
	}
	c := g.choices[index]
	if c == nil {
		c = &streamedChoice{calls: map[uint16]*streamedCall{}}
		g.choices[index] = c
		g.order = append(g.order, index)
	}
	if finish != nil && *finish != "" {
		c.finish = *finish
	}
	if d.Content != nil {
		c.content.WriteString(*d.Content)
	}
	if d.Reasoning != nil {
		c.reasoning.WriteString(*d.Reasoning)
	}
	if d.Refusal != nil {
		c.refusal.WriteString(*d.Refusal)
	}
	for _, tc := range d.ToolCalls {
		call := c.calls[tc.Index]
		if call == nil {
			call = &streamedCall{typ: "function"}
			c.calls[tc.Index] = call
			c.callOrder = append(c.callOrder, tc.Index)
		}
		if tc.ID != nil && *tc.ID != "" {
			call.id = *tc.ID
		}
		if tc.Type != nil && *tc.Type != "" {
			call.typ = *tc.Type
		}
		if tc.Function.Name != nil && *tc.Function.Name != "" {
			call.name = *tc.Function.Name
		}
		call.args.WriteString(tc.Function.Arguments)
	}
}

// choicesOf rebuilds the streamed answer in the shape of a non-streamed
// one, so kept content reads the same whichever way the model answered.
func (g *generatedText) choicesOf() []map[string]any {
	out := make([]map[string]any, 0, len(g.order))
	for _, i := range g.order {
		c := g.choices[i]
		msg := map[string]any{"role": "assistant", "content": c.content.String()}
		if c.reasoning.Len() > 0 {
			msg["reasoning"] = c.reasoning.String()
		}
		if c.refusal.Len() > 0 {
			msg["refusal"] = c.refusal.String()
		}
		if len(c.callOrder) > 0 {
			calls := make([]map[string]any, 0, len(c.callOrder))
			for _, k := range c.callOrder {
				tc := c.calls[k]
				calls = append(calls, map[string]any{"index": k, "id": tc.id, "type": tc.typ, "function": map[string]any{"name": tc.name, "arguments": tc.args.String()}})
			}
			msg["tool_calls"] = calls
		}
		choice := map[string]any{"index": i, "message": msg}
		if c.finish != "" {
			choice["finish_reason"] = c.finish
		}
		out = append(out, choice)
	}
	return out
}

// recordStreamEnd records a stream that is over. When the provider reported no usage, its tokens are counted after
// the request is done: the client never waits for that count.
func (h *ChatHandler) recordStreamEnd(r *http.Request, req *schemas.BifrostChatRequest, started time.Time, acc usageAccumulator, out *generatedText, errClass string, m *models.Model, attr chatAttr, bfErr *schemas.BifrostError) {
	if req == nil || (acc.prompt > 0 && (acc.completion > 0 || out == nil || out.b.Len() == 0)) {
		h.recordStream(r, req, started, acc, errClass, m, attr, bfErr)
		return
	}
	acc.ended = time.Now()
	usageLater(r, func(r *http.Request) {
		generated := ""
		if out != nil {
			generated = out.b.String()
		}
		prompt, completion, source := countUsage(req, generated)
		if acc.prompt == 0 {
			acc.prompt, acc.source = prompt, source
		}
		if acc.completion == 0 && generated != "" {
			acc.completion, acc.source = completion, source
		}
		h.recordStream(r, req, started, acc, errClass, m, attr, bfErr)
	})
}

// usageLater runs fn once the request is over, on its own goroutine, with the request's values but not its
// cancellation.
func usageLater(r *http.Request, fn func(*http.Request)) {
	detached := r.WithContext(context.WithoutCancel(r.Context()))
	hold := quota.WalletHoldFrom(r.Context())
	hold.Retain()
	go func() {
		defer hold.Release()
		defer func() {
			if rec := recover(); rec != nil {
				log.Error().Interface("panic", rec).Msg("usage: counting the tokens of a call failed")
			}
		}()
		fn(detached)
	}()
}

// countUsage is what a call whose provider reported no usage is billed. With a public tokenizer it is the exact count
// of what was sent (messages, tool calls and tool definitions) and generated, marked as counted by the gateway. For a
// model whose maker publishes no tokenizer it is a count in the nearest vocabulary, kept for billing and never shown as
// a measure.
func countUsage(req *schemas.BifrostChatRequest, generated string) (prompt, completion int, source string) {
	sent := promptText(req)
	if p, ok := truncation.ExactTokens(req.Model, sent); ok {
		c, _ := truncation.ExactTokens(req.Model, generated)
		return p, c, db.UsageCounted
	}
	return truncation.TextTokens(req.Model, sent), truncation.TextTokens(req.Model, generated), db.UsageEstimated
}

func promptText(req *schemas.BifrostChatRequest) string {
	var b strings.Builder
	images := 0
	if p := req.Params; p != nil {
		for _, t := range p.Tools {
			_, text := toolText(t)
			b.WriteString(text)
			b.WriteByte('\n')
		}
	}
	for _, m := range req.Input {
		text, calls := messageTexts(m, &images)
		b.WriteString(text)
		b.WriteByte('\n')
		if calls != "" {
			b.WriteString(calls)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// choicesText is the text of a non-streamed answer: its content and the calls it made.
func choicesText(choices []schemas.BifrostResponseChoice) string {
	var b strings.Builder
	for _, c := range choices {
		if c.ChatNonStreamResponseChoice == nil || c.Message == nil {
			continue
		}
		m := c.Message
		if m.Content != nil {
			if m.Content.ContentStr != nil {
				b.WriteString(*m.Content.ContentStr)
			}
			for _, blk := range m.Content.ContentBlocks {
				if blk.Text != nil {
					b.WriteString(*blk.Text)
				}
			}
		}
		if m.ChatAssistantMessage != nil {
			for _, tc := range m.ChatAssistantMessage.ToolCalls {
				if tc.Function.Name != nil {
					b.WriteString(*tc.Function.Name)
				}
				b.WriteString(tc.Function.Arguments)
			}
		}
	}
	return b.String()
}
