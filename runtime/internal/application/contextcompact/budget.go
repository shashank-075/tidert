package contextcompact

import (
	"encoding/json"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

// SafeSplitIndexBudget returns the cut index (messages before it are dropped/
// summarised, from it kept) that fits the kept tail within tokenBudget. The
// budget is the primary constraint — it drops as much as needed to honour the
// target — while keepRecent is only a MINIMUM comfort (keep at least the last
// keepRecent messages) that the budget may exceed but the split never keeps
// FEWER than. The cut only ever moves EARLIER (keeps more) to avoid leaving an
// orphaned tool result with no matching call, never later, so the tail stays a
// valid, self-contained transcript.
func SafeSplitIndexBudget(msgs []sessionstore.Message, keepRecent, tokenBudget int, model string) int {
	n := len(msgs)
	if n == 0 {
		return 0
	}
	if tokenBudget <= 0 {
		return SafeSplitIndex(msgs, keepRecent)
	}

	// Walk back from the end, keeping messages until the budget is spent.
	acc := 0
	cut := 0
	for i := n - 1; i >= 0; i-- {
		t := tokensOf(&msgs[i], model)
		if acc+t > tokenBudget && i < n-1 {
			cut = i + 1
			break
		}
		acc += t
	}

	// Comfort floor: never keep fewer than keepRecent messages, UNLESS that
	// would blow the budget wide open. We only pull the cut earlier for the
	// floor when the extra messages are small enough not to dwarf the budget —
	// a huge recent message must still be dropped (that's the whole point).
	if keepRecent > 0 {
		floorCut := n - keepRecent
		if floorCut < 0 {
			floorCut = 0
		}
		if floorCut < cut && sumTokensRange(msgs, floorCut, cut, model) <= tokenBudget {
			cut = floorCut
		}
	}

	// Structural safety: never start the kept tail on an orphaned tool result
	// (a result whose tool_call is before the cut). Move the cut EARLIER until
	// the tail is self-contained.
	return pairSafeCut(msgs, cut)
}

func sumTokensRange(msgs []sessionstore.Message, from, to int, model string) int {
	s := 0
	for i := from; i < to && i < len(msgs); i++ {
		s += tokensOf(&msgs[i], model)
	}
	return s
}

// tokensOf is a message's count: the one stored with it when it was made for this model, and otherwise its text counted
// now. Counting an uncounted message as 0 meant a long conversation never reached the budget, and was never cut.
// Sized gives every message the size it has in the request the model reads: an old tool result weighs what is left of it
// once shortened (ObsParams), not what it weighed when it came, and a message weighs the passages recalled beside it. The
// text of the messages is untouched.
func Sized(msgs []sessionstore.Message, recalls []sessionstore.RecallBlock, p ObsParams, model string) []sessionstore.Message {
	out := make([]sessionstore.Message, len(msgs))
	copy(out, msgs)
	for i, seen := range MicroCompact(msgs, p) {
		if toolResultTextLen(seen) != toolResultTextLen(msgs[i]) {
			seen.Tokens = 0
		}
		out[i].Tokens, out[i].TokensModel = tokensOf(&seen, model), model
		if r, ok := sessionstore.RecallFor(recalls, msgs[i].Seq); ok && msgs[i].Seq > 0 {
			out[i].Tokens += tokencount.NearestCount(r.Text, model)
		}
	}
	return out
}

func MessageTokens(m *sessionstore.Message, model string) int { return tokensOf(m, model) }

func tokensOf(m *sessionstore.Message, model string) int {
	if m.Tokens > 0 && (model == "" || m.TokensModel == "" || m.TokensModel == model) {
		return m.Tokens
	}
	return tokencount.NearestCount(textOf(m), model)
}

func textOf(m *sessionstore.Message) string {
	var b strings.Builder
	for i := range m.Parts {
		writePart(&b, &m.Parts[i])
	}
	if b.Len() == 0 {
		return m.Content
	}
	return b.String()
}

func writePart(b *strings.Builder, p *sessionstore.MessagePart) {
	b.WriteString(p.Text)
	b.WriteString(p.URL)
	if p.ToolCall != nil {
		b.WriteString(p.ToolCall.Name)
		if raw, err := json.Marshal(p.ToolCall.Args); err == nil {
			b.Write(raw)
		}
	}
	if p.ToolResult != nil {
		b.WriteString(p.ToolResult.Error)
		for i := range p.ToolResult.Parts {
			writePart(b, &p.ToolResult.Parts[i])
		}
	}
}

// pairSafeCut moves cut earlier until no tool result after it has its call before it. Only a result the cut would
// separate from its call counts: a result whose call is in no message (an approval answered after its turn was
// cancelled, a call lost) keeps no pair and stays wherever the cut falls. Counting it would pull every cut back to 0
// and leave the conversation stuck past the model's window. One pass: need[i] is the earliest
// message holding the call of a result at i or after.
func pairSafeCut(msgs []sessionstore.Message, cut int) int {
	if cut <= 0 {
		return 0
	}
	callAt := make(map[string]int)
	for i := range msgs {
		for _, p := range msgs[i].Parts {
			if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.ID != "" {
				if _, seen := callAt[p.ToolCall.ID]; !seen {
					callAt[p.ToolCall.ID] = i
				}
			}
		}
	}
	need := make([]int, len(msgs)+1)
	need[len(msgs)] = len(msgs)
	for i := len(msgs) - 1; i >= 0; i-- {
		need[i] = need[i+1]
		for _, id := range resultCallIDs(&msgs[i]) {
			if at, ok := callAt[id]; ok && at < need[i] {
				need[i] = at
			}
		}
	}
	for cut > 0 && need[cut] < cut {
		cut--
	}
	return cut
}

// resultCallIDs are the calls a message answers: its tool result parts and, for a tool message, its call ids.
func resultCallIDs(m *sessionstore.Message) []string {
	var ids []string
	for _, p := range m.Parts {
		if p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil && p.ToolResult.ToolCallID != "" {
			ids = append(ids, p.ToolResult.ToolCallID)
		}
	}
	if m.Role == "tool" {
		for _, id := range m.ToolCallIDs {
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func TruncateBudget(msgs []sessionstore.Message, keepRecent, tokenBudget int, goal, model string) Result {
	cut := SafeSplitIndexBudget(msgs, keepRecent, tokenBudget, model)
	if cut == 0 {
		return Result{Messages: msgs, Dropped: 0, Strategy: StrategyTruncate}
	}
	recap := BuildReminder(msgs[:cut], goal)
	return Result{
		Messages:  prependSystem(recap, msgs[cut:]),
		Dropped:   cut,
		CutoffSeq: msgs[cut-1].Seq,
		Summary:   recap,
		Strategy:  StrategyTruncate,
	}
}
