package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/truncation"
)

type billedRow struct {
	prompt, completion, cacheRead, cacheWrite int
	cost                                      float64
}

func (g *gateway) billedFor(user string) []billedRow {
	g.t.Helper()
	rows, err := g.pool.Query(context.Background(), `SELECT prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens, total_cost_usd
		FROM gateway_usage_events WHERE user_id = $1`, user)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []billedRow
	for rows.Next() {
		var r billedRow
		if err := rows.Scan(&r.prompt, &r.completion, &r.cacheRead, &r.cacheWrite, &r.cost); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// Published prices per million tokens.
var (
	gpt4o  = price{input: 2.50, output: 10.00, cacheRead: 1.25}
	sonnet = price{input: 3.00, output: 15.00, cacheRead: 0.30, cacheWrite: 3.75}
)

func openAIReply(stream bool) func(http.ResponseWriter, map[string]any) {
	usage := map[string]any{"prompt_tokens": 1100, "completion_tokens": 50, "total_tokens": 1150,
		"prompt_tokens_details": map[string]any{"cached_tokens": 1000}}
	if !stream {
		return func(w http.ResponseWriter, _ map[string]any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-1", "object": "chat.completion", "created": 1, "model": "gpt-4o",
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "hi"}, "finish_reason": "stop"}},
				"usage":   usage})
		}
	}
	last := finishChunk("chatcmpl-1", 0, 0)
	last["usage"] = usage
	return sse(textChunk("chatcmpl-1", "hi"), last)
}

func anthropicReply(stream bool) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-4-5",
				"content": []any{map[string]any{"type": "text", "text": "hi"}}, "stop_reason": "end_turn",
				"usage": map[string]any{"input_tokens": 100, "cache_creation_input_tokens": 200, "cache_read_input_tokens": 1000, "output_tokens": 50}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		f := w.(http.Flusher)
		for _, ev := range []struct {
			name string
			data map[string]any
		}{
			{"message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant",
				"model": "claude-sonnet-4-5", "content": []any{},
				"usage": map[string]any{"input_tokens": 100, "cache_creation_input_tokens": 200, "cache_read_input_tokens": 1000, "output_tokens": 1}}}},
			{"content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}},
			{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "hi"}}},
			{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
			{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": 50}}},
			{"message_stop", map[string]any{"type": "message_stop"}},
		} {
			b, _ := json.Marshal(ev.data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, b)
			f.Flush()
		}
	}
}

func TestBilling_EachProviderIsBilledExactlyAtItsPublishedPrice(t *testing.T) {
	cases := []struct {
		name, compat, model string
		p                   price
		reply               func(bool) func(http.ResponseWriter, map[string]any)
		want                billedRow
	}{
		{"openai", "openai_compat", "gpt-4o", gpt4o, openAIReply,
			billedRow{prompt: 1100, completion: 50, cacheRead: 1000, cost: (100*2.50 + 1000*1.25 + 50*10.00) / 1e6}},
		{"anthropic", "anthropic", "claude-sonnet-4-5", sonnet, anthropicReply,
			billedRow{prompt: 1300, completion: 50, cacheRead: 1000, cacheWrite: 200, cost: (100*3.00 + 1000*0.30 + 200*3.75 + 50*15.00) / 1e6}},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				id := newIssuer(t)
				up := newUpstream(t)
				g := newGateway(t, func(c *config.Config) { id.trust(c) })
				g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
				g.routePriced(up, "m1", tc.model, tc.compat, tc.p)
				up.reply = tc.reply(stream)
				body := chatOf("hello")
				body["stream"] = stream
				if code, out := g.do("POST", "/v1/chat/completions", body, bearer(id.token(t, "acme"))...); code != 200 {
					t.Fatalf("%d %s", code, out)
				}
				var rows []billedRow
				eventually(t, "the usage row", func() bool { rows = g.billedFor("acme"); return len(rows) == 1 })
				got := rows[0]
				if got.prompt != tc.want.prompt || got.completion != tc.want.completion || got.cacheRead != tc.want.cacheRead ||
					got.cacheWrite != tc.want.cacheWrite || math.Abs(got.cost-tc.want.cost) > 1e-12 {
					t.Fatalf("billed %+v\nwant   %+v", got, tc.want)
				}
				// prompt_tokens already holds the cached tokens: the counts the dashboard shows add up to prompt + completion,
				// never the cache twice.
				var sum struct {
					Totals struct {
						Total    float64 `json:"tokens_total"`
						Input    float64 `json:"tokens_input"`
						Output   float64 `json:"tokens_output"`
						Requests float64 `json:"requests"`
					} `json:"totals"`
				}
				// The summary stops just before the moment it is read, to the millisecond on SQLite: a call recorded in that
				// same millisecond shows in the next read.
				eventually(t, "the summary counts the call", func() bool {
					_, out := g.do("GET", "/admin/usage/summary", nil, g.adminAuth...)
					return json.Unmarshal(out, &sum) == nil && sum.Totals.Requests == 1
				})
				want := float64(tc.want.prompt + tc.want.completion)
				if sum.Totals.Total != want || sum.Totals.Input != float64(tc.want.prompt) || sum.Totals.Output != float64(tc.want.completion) {
					t.Fatalf("summary tokens %+v, want total %v = %d in + %d out", sum.Totals, want, tc.want.prompt, tc.want.completion)
				}
				var series struct {
					Series []struct {
						Value float64 `json:"value"`
					} `json:"series"`
				}
				_, out := g.do("GET", "/admin/usage/timeline?metric=tokens_total&days=1", nil, g.adminAuth...)
				_ = json.Unmarshal(out, &series)
				if len(series.Series) == 0 || series.Series[len(series.Series)-1].Value != want {
					t.Fatalf("daily tokens: %s, want %v", out, want)
				}
			})
		}
	}
}

// When a provider sends no usage, the gateway counts what was sent and generated with the model's own tokenizer and
// says so: the call is stored as counted. A model whose maker publishes no tokenizer is still billed, but stored as not
// measured, and the summary tells how many calls were. A provider's own numbers are never replaced.
func TestBilling_ACallWithoutTheProvidersUsageIsCountedOrNotMeasured(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	g.routePriced(up, "m2", "claude-sonnet-4-5", "openai_compat", gpt4o)
	stream := chatOf("hello")
	stream["stream"] = true
	up.reply = sse(textChunk("chatcmpl-1", "hello there"), finishChunk("chatcmpl-1", 0, 0))
	if code, out := g.do("POST", "/v1/chat/completions", stream, bearer(id.token(t, "streamed"))...); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	up.reply = jsonReplyUsage("hello there", 0, 0)
	if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), bearer(id.token(t, "whole"))...); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	closed := chatOf("hello")
	closed["model"] = "m2"
	if code, out := g.do("POST", "/v1/chat/completions", closed, bearer(id.token(t, "closed"))...); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	up.reply = sse(textChunk("chatcmpl-3", "hello there"), finishChunk("chatcmpl-3", 900, 77))
	if code, out := g.do("POST", "/v1/chat/completions", stream, bearer(id.token(t, "reported"))...); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	want := map[string]string{"streamed": "counted", "whole": "counted", "closed": "estimate", "reported": "provider"}
	sent, _ := truncation.ExactTokens("gpt-4o", "hello\n")
	out, _ := truncation.ExactTokens("gpt-4o", "hello there")
	for user, source := range want {
		var got string
		var prompt, completion int
		eventually(t, "the usage row of "+user, func() bool {
			return g.pool.QueryRow(context.Background(), `SELECT usage_source, prompt_tokens, completion_tokens FROM gateway_usage_events WHERE user_id = $1`, user).Scan(&got, &prompt, &completion) == nil
		})
		if got != source || prompt == 0 || completion == 0 {
			t.Fatalf("%s: usage_source %q, prompt %d, completion %d; want %s with tokens", user, got, prompt, completion, source)
		}
		if source == "counted" && (prompt != sent || completion != out) {
			t.Fatalf("%s: counted %d/%d, the model's tokenizer finds %d/%d", user, prompt, completion, sent, out)
		}
		if user == "reported" && (prompt != 900 || completion != 77) {
			t.Fatalf("the provider's numbers were replaced: %d/%d", prompt, completion)
		}
	}
	var sum struct {
		Totals struct {
			Estimated float64 `json:"estimated_requests"`
			Requests  float64 `json:"requests"`
		} `json:"totals"`
	}
	eventually(t, "the summary counts the calls", func() bool {
		_, out := g.do("GET", "/admin/usage/summary", nil, g.adminAuth...)
		return json.Unmarshal(out, &sum) == nil && sum.Totals.Requests == 4
	})
	if sum.Totals.Estimated != 1 {
		t.Fatalf("summary: %+v, want the one call of a model with no public tokenizer marked as not measured", sum.Totals)
	}
	var list struct {
		Items []struct {
			User   string `json:"user_id"`
			Source string `json:"usage_source"`
		} `json:"items"`
	}
	_, raw := g.do("GET", "/admin/usage/requests", nil, g.adminAuth...)
	if err := json.Unmarshal(raw, &list); err != nil || len(list.Items) != 4 {
		t.Fatalf("requests: %s", raw)
	}
	for _, it := range list.Items {
		if it.Source != want[it.User] {
			t.Fatalf("%s listed as %q, want %q", it.User, it.Source, want[it.User])
		}
	}
}
