package contextcompact

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

// ObsParams sets how old tool results are condensed in the view sent to the
// model (never in the durable history).
//
// KeepRecent results stay whole. Older results of at least MinChars are
// condensed to their first HeadChars and last TailChars characters, or to one
// line when Note is set. The condensed results grow by ClearBatch at a time: between two batches the view
// only grows at its end, so the provider's prompt cache keeps every earlier
// message, and each batch rewrites the cached prefix once instead of on every
// new result.
//
// With IdleGap set, no batch is due while the conversation goes on: results are
// condensed only behind a pause that long, when the provider has dropped its
// cache and reads the whole prompt again anyway.
type ObsParams struct {
	KeepRecent int
	MinChars   int
	HeadChars  int
	TailChars  int
	ClearBatch int
	IdleGap    time.Duration
	Note       bool
}

// ObsParamsOf reads the parameters of a context config and resolves them. The
// view sent to the model and the context gauge both use it, so they agree.
func ObsParamsOf(c *schema.ContextConfig) ObsParams {
	if c == nil {
		return ResolveObsParams(ObsParams{})
	}
	return ResolveObsParams(ObsParams{
		KeepRecent: c.ObsKeepRecent,
		MinChars:   c.ObsMinChars,
		HeadChars:  c.ObsHeadChars,
		TailChars:  c.ObsTailChars,
		ClearBatch: c.ObsClearBatch,
		IdleGap:    time.Duration(max(c.ObsIdleMinutes, 0)) * time.Minute,
		Note:       c.ObsOldResults == schema.ObsOldResultsNote,
	})
}

// MicroCompact applies observation masking to the LLM view (see ObsParams). A
// pure function over a copy: the same messages and parameters always give the
// same view, call after call and after a restart.
//
// Callers pass parameters resolved by ResolveObsParams; KeepRecent is used as
// given, so pressure can bring it down to 0.
func MicroCompact(msgs []sessionstore.Message, p ObsParams) []sessionstore.Message {
	if p.KeepRecent < 0 {
		p.KeepRecent = 0
	}
	if p.MinChars <= 0 {
		p.MinChars = defaultObsMinChars
	}
	if p.HeadChars <= 0 {
		p.HeadChars = defaultObsHeadChars
	}
	if p.TailChars <= 0 {
		p.TailChars = defaultObsTailChars
	}
	var resultIdx []int
	for i := range msgs {
		if isToolResultMessage(msgs[i]) {
			resultIdx = append(resultIdx, i)
		}
	}
	if p.IdleGap > 0 {
		resultIdx = resultIdx[:sort.SearchInts(resultIdx, lastPause(msgs, p.IdleGap))]
	}
	condenseBefore := len(resultIdx) - p.KeepRecent
	if p.IdleGap <= 0 && p.ClearBatch > 1 {
		condenseBefore = condenseBefore / p.ClearBatch * p.ClearBatch
	}
	if condenseBefore <= 0 {
		return msgs
	}

	toCondense := make(map[int]struct{})
	for k := 0; k < condenseBefore; k++ {
		i := resultIdx[k]
		if toolResultTextLen(msgs[i]) >= p.MinChars {
			toCondense[i] = struct{}{}
		}
	}
	if len(toCondense) == 0 {
		return msgs
	}

	out := make([]sessionstore.Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		if _, ok := toCondense[i]; !ok {
			continue
		}
		if p.Note {
			out[i] = noteToolResult(out[i])
		} else {
			out[i] = condenseToolResult(out[i], p.HeadChars, p.TailChars)
		}
	}
	return out
}

// lastPause is the index of the first message after the latest pause of at least
// gap, 0 when there is none. A message without a time, such as the summary of
// a compaction, neither starts nor ends a pause.
func lastPause(msgs []sessionstore.Message, gap time.Duration) int {
	after, before := 0, int64(0)
	for i := range msgs {
		ts := msgs[i].TsUnixNano
		if ts <= 0 {
			continue
		}
		if before > 0 && ts-before >= int64(gap) {
			after = i
		}
		before = ts
	}
	return after
}

// Daemon defaults for observation masking when the app YAML doesn't set them.
// Tuned to cut hard while still handing the agent enough to continue: keep the
// 3 most recent results whole, condense older ones over ~2.5k chars down to a
// ~1.2k head + ~0.6k tail.
const (
	defaultObsKeepRecent = 3
	defaultObsMinChars   = 2500
	defaultObsHeadChars  = 1200
	defaultObsTailChars  = 600
)

// ResolveObsParams fills each zero field with the daemon default. The batch
// defaults to KeepRecent, so the cached prefix changes once every KeepRecent
// results.
func ResolveObsParams(p ObsParams) ObsParams {
	if p.KeepRecent < 0 {
		p.KeepRecent = 0
	} else if p.KeepRecent == 0 {
		p.KeepRecent = defaultObsKeepRecent
	}
	if p.MinChars <= 0 {
		p.MinChars = defaultObsMinChars
	}
	if p.HeadChars <= 0 {
		p.HeadChars = defaultObsHeadChars
	}
	if p.TailChars <= 0 {
		p.TailChars = defaultObsTailChars
	}
	if p.ClearBatch <= 0 {
		p.ClearBatch = max(p.KeepRecent, 1)
	}
	return p
}

func isToolResultMessage(m sessionstore.Message) bool {
	if m.Role == "tool" {
		return true
	}
	for _, p := range m.Parts {
		if p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil {
			return true
		}
	}
	return false
}

func toolResultTextLen(m sessionstore.Message) int {
	n := 0
	sawPart := false
	for _, p := range m.Parts {
		if p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil {
			for _, rp := range p.ToolResult.Parts {
				if rp.Type == sessionstore.PartTypeText {
					n += len(rp.Text)
					sawPart = true
				}
			}
		}
	}
	if !sawPart {
		return len(m.Content)
	}
	return n
}

// noteToolResult replaces the text of a tool result with one line that tells
// the agent to call the tool again. The role, the link to the tool call and the
// parts that are not text stay, so the tool call keeps its answer.
func noteToolResult(m sessionstore.Message) sessionstore.Message {
	note := fmt.Sprintf("%s, %d characters. Its content may be out of date: call the tool again if you need it.]", oldResultMark, toolResultTextLen(m))
	out := m
	if out.Content != "" || len(m.Parts) == 0 {
		out.Content = note
	}
	if len(m.Parts) == 0 {
		return out
	}
	out.Parts = make([]sessionstore.MessagePart, len(m.Parts))
	copy(out.Parts, m.Parts)
	for i, p := range out.Parts {
		switch {
		case p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil:
			tr := *p.ToolResult
			tr.Parts = []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: note}}
			for _, rp := range p.ToolResult.Parts {
				if rp.Type != sessionstore.PartTypeText {
					tr.Parts = append(tr.Parts, rp)
				}
			}
			out.Parts[i].ToolResult = &tr
		case p.Type == sessionstore.PartTypeText:
			out.Parts[i].Text = note
		}
	}
	return out
}

// oldResultMark starts the line that stands for an old tool result.
const oldResultMark = "[old tool result removed to save context"

func isElidedRef(s string) bool {
	return strings.HasPrefix(s, oldResultMark) ||
		strings.Contains(s, condenseMarker)
}

// condenseMarker is the sentinel injected between the kept head and tail of a
// condensed tool result, so a re-condense is idempotent and callers can detect
// an already-condensed result.
const condenseMarker = "chars omitted for context compaction"

// condenseText keeps the first headRunes and last tailRunes of s, replacing the
// middle with a clear marker. Observation masking that still hands the agent the
// beginning (status/shape of the result) and the end (final outcome) — enough to
// keep working — while cutting the verbose middle. Rune-safe: never splits a
// multi-byte character. Returns s unchanged when it's already short enough or
// already condensed.
func condenseText(s string, headRunes, tailRunes int) string {
	if headRunes < 0 {
		headRunes = 0
	}
	if tailRunes < 0 {
		tailRunes = 0
	}
	if strings.Contains(s, condenseMarker) {
		return s
	}
	r := []rune(s)
	if len(r) <= headRunes+tailRunes {
		return s
	}
	omitted := len(r) - headRunes - tailRunes
	head := string(r[:headRunes])
	tail := string(r[len(r)-tailRunes:])
	return head +
		fmt.Sprintf("\n\n[… %d %s — re-run the tool if you need the full output …]\n\n", omitted, condenseMarker) +
		tail
}

// condenseToolResult shrinks the verbose text of a tool result to head+tail,
// preserving the message's full structure (role, tool-call linkage, part types)
// so the tool_call↔tool_result pairing is never broken — no orphaned results,
// no API rejection. Only the text payload is trimmed.
func condenseToolResult(m sessionstore.Message, headRunes, tailRunes int) sessionstore.Message {
	out := m
	if len(m.Parts) > 0 {
		parts := make([]sessionstore.MessagePart, len(m.Parts))
		copy(parts, m.Parts)
		for i := range parts {
			switch {
			case parts[i].Type == sessionstore.PartTypeToolResult && parts[i].ToolResult != nil:
				tr := *parts[i].ToolResult
				if len(tr.Parts) > 0 {
					trParts := make([]sessionstore.MessagePart, len(tr.Parts))
					copy(trParts, tr.Parts)
					for j := range trParts {
						if trParts[j].Type == sessionstore.PartTypeText {
							trParts[j].Text = condenseText(trParts[j].Text, headRunes, tailRunes)
						}
					}
					tr.Parts = trParts
				}
				parts[i].ToolResult = &tr
			case parts[i].Type == sessionstore.PartTypeText:
				parts[i].Text = condenseText(parts[i].Text, headRunes, tailRunes)
			}
		}
		out.Parts = parts
	}
	if out.Content != "" {
		out.Content = condenseText(out.Content, headRunes, tailRunes)
	}
	return out
}
