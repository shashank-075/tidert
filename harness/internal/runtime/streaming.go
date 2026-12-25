package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
)

func (e *Engine) chatOrStream(
	ctx context.Context, tr *turn.Turn, in TurnInput, req *llm.ChatRequest,
) (*llm.ChatResponse, error) {
	if e.LLMSem != nil {
		p := PriorityNormal
		if r := RecorderFromContext(ctx); r != nil {
			p = PriorityHigh
		}
		if err := e.LLMSem.Acquire(ctx, p); err != nil {
			return nil, err
		}
		defer e.LLMSem.Release()
	}
	resp, err := e.callLLM(ctx, tr, in, req)
	if err == nil && resp != nil {
		if r := RecorderFromContext(ctx); r != nil {
			// Fallback ONLY when the provider streamed no usage: count the
			// generated text with the local exact tokenizer so the Activity
			// panel doesn't show 0. Cheap — bounded by the response size, and
			// the same count is already computed live during streaming. We do
			// NOT re-tokenize the whole prompt (that would be slow), and this is
			// display-only: billing/quota stay gateway-owned.
			complTok := resp.Usage.CompletionTokens
			if complTok == 0 && resp.Content != "" {
				complTok = tokencount.NearestCount(resp.Content, resp.Model)
			}
			r.AddLLMCall(resp.Usage.PromptTokens, complTok)
			for _, tc := range resp.ToolCalls {
				r.AddToolCall(tc.Name)
			}
		}
	}
	return resp, err
}

func (e *Engine) callLLM(
	ctx context.Context, tr *turn.Turn, in TurnInput, req *llm.ChatRequest,
) (*llm.ChatResponse, error) {
	if !e.Streaming {
		return e.LLM.Chat(ctx, req)
	}
	streamer, ok := e.LLM.(LLMStream)
	if !ok {
		return e.LLM.Chat(ctx, req)
	}

	req.Stream = true
	callStart := time.Now()
	chunks, err := streamer.ChatStream(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("stream: open: %w", err)
	}

	var (
		contentBuilder   strings.Builder
		toolArgsBuilder  strings.Builder
		reasoningBuilder strings.Builder
		finalResp        = &llm.ChatResponse{Model: req.Model}
		seenError        string
		liveOut          int
		ttftLogged       bool
	)
	liveOutOf := func() int {
		return tokencount.NearestCount(contentBuilder.String()+toolArgsBuilder.String(), req.Model)
	}
	liveTools := map[int]*liveToolCall{}
	var reasoningStartedAt, reasoningEndedAt int64
	var firstContentAt int64 // when the visible answer began (= reasoning ended)

	// Finalize the reasoning-timing brackets. When the reasoning streamed as
	// deltas we already have real timestamps. But some providers deliver the
	// reasoning in ONE shot (no ReasoningDelta chunks), leaving both at 0 — the
	// client then saw a zero duration and showed "Thought process" instead of
	// "Thought for Xs". Reasoning always PRECEDES the answer, so bracket it by
	// the call start → the moment the answer began (or now, if there was no
	// visible answer). Only fills gaps; never overrides real streamed timestamps.
	finalizeReasoning := func() {
		finalResp.Content = contentBuilder.String()
		finalResp.ReasoningContent = reasoningBuilder.String()
		if reasoningBuilder.Len() > 0 {
			// Duration captured from the reasoning DELTAS themselves. When the
			// provider buffers and ships the whole reasoning in one delta (or a
			// few in the same instant), this collapses to ~0 — which read as
			// "Thought process" with no time. Reasoning always precedes the
			// answer, so fall back to call-start → answer-start, a truthful span
			// regardless of how the provider chose to flush the deltas.
			streamed := reasoningEndedAt - reasoningStartedAt
			if reasoningStartedAt == 0 || streamed < int64(time.Second) {
				start := callStart.UnixNano()
				end := firstContentAt
				if end == 0 {
					end = time.Now().UnixNano()
				}
				if end-start > streamed {
					reasoningStartedAt = start
					reasoningEndedAt = end
				}
			}
		}
		finalResp.ReasoningStartedAt = reasoningStartedAt
		finalResp.ReasoningEndedAt = reasoningEndedAt
	}

	// Emitted ONCE, the moment reasoning stops and the model produces visible
	// content or a tool call. The UI closes its "thinking" shimmer on this;
	// otherwise, for providers that stream reasoning then BUFFER the tool call
	// (no tool deltas), the shimmer would pulse through the whole tool-call
	// generation because no later block arrives to freeze it.
	reasoningEnded := false
	emitReasoningEnd := func() {
		if reasoningEnded || reasoningBuilder.Len() == 0 {
			return
		}
		reasoningEnded = true
		// Bracket the end like finalizeReasoning does: when the provider buffers
		// the reasoning into one delta the streamed span collapses to ~0, which
		// renders as "Thoughts" with no time. Reasoning always precedes this
		// (the first content/tool chunk), so start→now is a truthful span.
		end := reasoningEndedAt
		if end == 0 || end-reasoningStartedAt < int64(time.Second) {
			end = time.Now().UnixNano()
		}
		ev := sessionstore.Event{
			Type:          sessionstore.EventAssistantReasoningEnd,
			SessionID:     in.SessionID,
			AppID:         in.AppID,
			UserID:        in.UserID,
			CorrelationID: tr.Corr(),
			StepID:        tr.StepID,
			Message: &sessionstore.MessagePayload{
				Role:               "assistant",
				ReasoningStartedAt: reasoningStartedAt,
				ReasoningEndedAt:   end,
			},
		}
		if _, err := e.Sessions.Append(ctx, ev); err != nil && e.Logger != nil {
			e.Logger.Warn("runtime: reasoning_end append failed", "err", err.Error())
		}
	}

	for {
		select {
		case <-ctx.Done():
			finalizeReasoning()
			return finalResp, ctx.Err()
		case chunk, ok := <-chunks:
			if !ok {
				finalizeReasoning()
				if seenError != "" {
					return finalResp, fmt.Errorf("stream: provider error: %s", seenError)
				}
				return finalResp, nil
			}
			if chunk == nil {
				continue
			}
			if chunk.Error != "" {
				seenError = chunk.Error
				continue
			}
			if !ttftLogged && (chunk.Delta != "" || chunk.ReasoningDelta != "" ||
				len(chunk.ToolCallDeltas) > 0 || len(chunk.ToolCalls) > 0) {
				ttftLogged = true
				if e.Logger != nil {
					e.Logger.Info("runtime: llm first token",
						slog.Duration("provider_ttft", time.Since(callStart)),
						slog.String("model", req.Model),
						slog.Int("prompt_msgs", len(req.Messages)))
				}
			}
			if chunk.Delta != "" {
				emitReasoningEnd()
				if firstContentAt == 0 {
					firstContentAt = time.Now().UnixNano()
				}
				contentBuilder.WriteString(chunk.Delta)
				liveOut = liveOutOf()
				deltaEv := sessionstore.Event{
					Type:             sessionstore.EventAssistantDelta,
					SessionID:        in.SessionID,
					AppID:            in.AppID,
					UserID:           in.UserID,
					CorrelationID:    tr.Corr(),
					StepID:           tr.StepID,
					LiveOutputTokens: liveOut,
					Message: &sessionstore.MessagePayload{
						Role: "assistant",
						Parts: []sessionstore.MessagePart{
							{Type: sessionstore.PartTypeText, Text: chunk.Delta},
						},
					},
				}
				if _, err := e.Sessions.Append(ctx, deltaEv); err != nil {
					if e.Logger != nil {
						e.Logger.Warn("runtime: stream delta append failed", "err", err.Error())
					}
				}
			}
			if chunk.ReasoningDelta != "" {
				if reasoningStartedAt == 0 {
					reasoningStartedAt = time.Now().UnixNano()
				}
				reasoningEndedAt = time.Now().UnixNano()
				reasoningBuilder.WriteString(chunk.ReasoningDelta)
				rev := sessionstore.Event{
					Type:          sessionstore.EventAssistantReasoningDelta,
					SessionID:     in.SessionID,
					AppID:         in.AppID,
					UserID:        in.UserID,
					CorrelationID: tr.Corr(),
					StepID:        tr.StepID,
					Message: &sessionstore.MessagePayload{
						Role:      "assistant",
						Reasoning: chunk.ReasoningDelta,
					},
				}
				if _, err := e.Sessions.Append(ctx, rev); err != nil && e.Logger != nil {
					e.Logger.Warn("runtime: reasoning delta append failed", "err", err.Error())
				}
			}
			if len(chunk.ToolCallDeltas) > 0 {
				emitReasoningEnd()
				for i := range chunk.ToolCallDeltas {
					toolArgsBuilder.WriteString(chunk.ToolCallDeltas[i].Args)
				}
				liveOut = liveOutOf()
				e.emitToolCallStreamDeltas(ctx, tr, in, liveTools, chunk.ToolCallDeltas, liveOut, req.Model, req.Tools)
			}
			if len(chunk.ToolCalls) > 0 {
				emitReasoningEnd()
				finalResp.ToolCalls = append(finalResp.ToolCalls, chunk.ToolCalls...)
			}
			if chunk.FinishReason != "" {
				finalResp.FinishReason = chunk.FinishReason
			}
			if chunk.Usage != nil {
				finalResp.Usage = *chunk.Usage
			}
		}
	}
}

type liveToolCall struct {
	id           string
	name         string
	argChars     int
	args         strings.Builder
	argsPrefix   string
	detail       string
	detailSent   bool
	emitted      bool
	emittedChars int
}

const streamDetailPrefixCap = 600

var streamDetailKeys = []string{
	"file_path", "path", "command", "pattern", "url", "query", "name",
}

var streamDetailRe = func() map[string]*regexp.Regexp {
	m := make(map[string]*regexp.Regexp, len(streamDetailKeys))
	for _, k := range streamDetailKeys {
		m[k] = regexp.MustCompile(`"` + k + `"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	}
	return m
}()

var (
	streamUserinfoRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+@)`)
	streamQuerySecRe = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|key|token|access_token|refresh_token|secret|password|passwd|sig|signature|auth)=)([^&\s"']+)`)
	streamAuthHdrRe  = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/-]+=*`)
	streamKeyPrefRe  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|dk_[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{12,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	streamKVSecRe    = regexp.MustCompile(`(?i)((?:--?(?:password|passwd|token|api-key|apikey|secret)|password|passwd|api_key|apikey|secret|access_token)\s*[=:]\s*["']?)([^\s"';&,]+)`)
)

func redactStreamDetail(s string) string {
	if s == "" {
		return ""
	}
	s = streamUserinfoRe.ReplaceAllString(s, "${1}[REDACTED]@")
	s = streamQuerySecRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = streamAuthHdrRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = streamKeyPrefRe.ReplaceAllString(s, "[REDACTED]")
	s = streamKVSecRe.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

func extractStreamDetail(prefix string) string {
	for _, k := range streamDetailKeys {
		if m := streamDetailRe[k].FindStringSubmatch(prefix); m != nil && m[1] != "" {
			s := m[1]
			s = strings.ReplaceAll(s, `\\`, `\`)
			s = strings.ReplaceAll(s, `\"`, `"`)
			s = redactStreamDetail(s)
			if len(s) > 200 {
				s = s[:200]
			}
			return s
		}
	}
	return ""
}

const streamToolEmitChars = 256

func (e *Engine) emitToolCallStreamDeltas(
	ctx context.Context, tr *turn.Turn, in TurnInput,
	live map[int]*liveToolCall, deltas []llm.ChatToolCallDelta, liveOut int, model string, offered []llm.ToolSpec,
) {
	for i := range deltas {
		d := &deltas[i]
		lt := live[d.Index]
		if lt == nil {
			lt = &liveToolCall{}
			live[d.Index] = lt
		}
		if d.ID != "" {
			lt.id = d.ID
		}
		if d.Name != "" {
			named := []llm.ChatToolCall{{Name: d.Name}}
			canonicalizeToolCallNames(named, offered)
			lt.name = named[0].Name
		}
		lt.argChars += d.ArgsChars
		lt.args.WriteString(d.Args)
		if lt.detail == "" && d.Args != "" && len(lt.argsPrefix) < streamDetailPrefixCap {
			room := streamDetailPrefixCap - len(lt.argsPrefix)
			if len(d.Args) > room {
				lt.argsPrefix += d.Args[:room]
			} else {
				lt.argsPrefix += d.Args
			}
			lt.detail = extractStreamDetail(lt.argsPrefix)
		}
		if lt.id == "" || lt.name == "" {
			continue
		}
		freshDetail := lt.detail != "" && !lt.detailSent
		if lt.emitted && !freshDetail && lt.argChars-lt.emittedChars < streamToolEmitChars {
			continue
		}
		lt.emitted = true
		lt.emittedChars = lt.argChars
		if lt.detail != "" {
			lt.detailSent = true
		}
		ev := sessionstore.Event{
			Type:             sessionstore.EventToolCall,
			SessionID:        in.SessionID,
			AppID:            in.AppID,
			UserID:           in.UserID,
			CorrelationID:    tr.Corr(),
			StepID:           tr.StepID,
			LiveOutputTokens: liveOut,
			Tool: &sessionstore.ToolPayload{
				CallID:     lt.id,
				Name:       lt.name,
				Status:     "streaming",
				LiveTokens: tokencount.NearestCount(lt.args.String(), model),
				Detail:     lt.detail,
			},
		}
		if _, err := e.Sessions.AppendDurable(ctx, ev); err != nil && e.Logger != nil {
			e.Logger.Warn("runtime: tool_call stream delta append failed",
				slog.String("call_id", lt.id), slog.String("err", err.Error()))
		}
	}
}
