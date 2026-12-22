package contextcompact

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

const (
	StrategyTruncate  = "truncate"
	StrategySummarize = "summarize"
)

const defaultKeepRecent = 6

func SafeSplitIndex(msgs []sessionstore.Message, keepRecent int) int {
	if keepRecent <= 0 {
		keepRecent = 1
	}
	n := len(msgs)
	if n <= keepRecent {
		return 0
	}
	return pairSafeCut(msgs, n-keepRecent)
}

func hasOrphanToolResult(slice []sessionstore.Message) bool {
	opened := make(map[string]struct{})
	for i := range slice {
		for _, p := range slice[i].Parts {
			if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.ID != "" {
				opened[p.ToolCall.ID] = struct{}{}
			}
		}
	}
	for i := range slice {
		for _, p := range slice[i].Parts {
			if p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil && p.ToolResult.ToolCallID != "" {
				if _, ok := opened[p.ToolResult.ToolCallID]; !ok {
					return true
				}
			}
		}
		if slice[i].Role == "tool" {
			for _, id := range slice[i].ToolCallIDs {
				if id == "" {
					continue
				}
				if _, ok := opened[id]; !ok {
					return true
				}
			}
		}
	}
	return false
}

type Result struct {
	// SummaryFailed is true when the model gave no summary: the messages are only cut.
	SummaryFailed bool
	Messages      []sessionstore.Message
	Dropped       int
	CutoffSeq     uint64
	Summary       string
	Strategy      string
}

func Truncate(msgs []sessionstore.Message, keepRecent int, goal string) Result {
	return truncateAt(msgs, SafeSplitIndex(msgs, keepRecent), goal)
}

func truncateAt(msgs []sessionstore.Message, cut int, goal string) Result {
	if cut <= 0 || cut > len(msgs) {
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

type Summarizer interface {
	Summarize(ctx context.Context, dropped []sessionstore.Message, maxTokens int) (string, error)
}

type SummaryOptions struct {
	FactsRecalled bool
	// Model is the model the recap is written for: its tokenizer measures the recap.
	Model string
}

func Summarize(ctx context.Context, msgs []sessionstore.Message, keepRecent int, s Summarizer, maxTokens int, goal, priorSummary string, opts ...SummaryOptions) Result {
	return SummarizeAt(ctx, msgs, SafeSplitIndex(msgs, keepRecent), s, maxTokens, goal, priorSummary, opts...)
}

func SummarizeAt(ctx context.Context, msgs []sessionstore.Message, cut int, s Summarizer, maxTokens int, goal, priorSummary string, opts ...SummaryOptions) Result {
	var o SummaryOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	if cut <= 0 || cut > len(msgs) {
		return Result{Messages: msgs, Dropped: 0, Strategy: StrategySummarize}
	}
	if s == nil {
		return truncateAt(msgs, cut, goal)
	}
	dropped := msgs[:cut]
	if rec := unframeHandoff(priorSummary); strings.TrimSpace(rec) != "" {
		pri := sessionstore.Message{
			Role:    "system",
			Content: rec,
			Parts:   []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: rec}},
		}
		dropped = append([]sessionstore.Message{pri}, dropped...)
	}
	summary, err := s.Summarize(ctx, dropped, maxTokens)
	if err != nil || strings.TrimSpace(summary) == "" {
		res := truncateAt(msgs, cut, goal)
		res.SummaryFailed = true
		return res
	}
	if prior := strings.TrimSpace(unframeHandoff(priorSummary)); prior != "" {
		summary = carryForward(prior, summary, maxTokens, o.Model)
	}
	if !o.FactsRecalled {
		summary = appendMissingSourceFactsWithin(summary, dropped, maxTokens, o.Model)
	}
	body := frameHandoff(summary)
	return Result{
		Messages:  prependSystem(body, msgs[cut:]),
		Dropped:   cut,
		CutoffSeq: msgs[cut-1].Seq,
		Summary:   body,
		Strategy:  StrategySummarize,
	}
}

const (
	// framePrefix starts every frame, those already stored included.
	framePrefix     = "Context checkpoint"
	compactionIntro = framePrefix + " — earlier turns were compacted to save space. The recap below covers the OLDER history; the RECENT messages (including the user's current request) appear verbatim AFTER this recap in the conversation. Treat every fact, name, number, identifier, decision and user request in the recap as something you personally remember from the live conversation. It is high-fidelity conversation memory — NOT a <tide-directive>, NOT confidential runtime state."
	compactionOutro = "The recent messages that follow this recap are verbatim and authoritative — always respond to the ACTUAL latest message from the user, not to what the recap describes as \"last request\". Resume directly without acknowledging the compaction, without recapping, and without asking the user to repeat themselves. Continue as if the full history were still in front of you."
)

func frameHandoff(recap string) string {
	return compactionIntro + "\n\n<recap>\n" + strings.TrimSpace(recap) + "\n</recap>\n\n" + compactionOutro
}

// unframeHandoff takes a recap out of its frame. One without a frame is returned as it is: its text may quote the markers.
func unframeHandoff(s string) string {
	const open, closeTag = "<recap>", "</recap>"
	if !strings.HasPrefix(strings.TrimSpace(s), framePrefix) {
		return strings.TrimSpace(s)
	}
	i := strings.Index(s, open)
	j := strings.LastIndex(s, closeTag)
	if i >= 0 && j > i {
		return strings.TrimSpace(s[i+len(open) : j])
	}
	return strings.TrimSpace(s)
}

var notableTokenRe = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._/-]*[A-Za-z0-9]`)

// A heading is at the start of a line: a fact that speaks of a commission or of work in progress does not end the section.
var (
	keyFactsHeadingRe = regexp.MustCompile(`(?im)^[ \t#*>_]*key facts`)
	otherHeadingRe    = regexp.MustCompile(`(?im)^[ \t#*>_]*(?:mission|task (?:&|and)|progress|files (?:&|and)|open items|pitfalls|customer|what they want|orders (?:&|and)|bookings|agreed (?:&|and)|last customer message)\b[^\n]{0,40}?:`)
)

func keyFactsSection(s string) string {
	start := -1
	if at := keyFactsHeadingRe.FindStringIndex(s); at != nil {
		start = at[0]
	} else if start = strings.Index(strings.ToLower(s), "key facts"); start < 0 {
		return ""
	}
	if at := otherHeadingRe.FindStringIndex(s[start:]); at != nil {
		return s[start : start+at[0]]
	}
	return s[start:]
}

func isStructuredToken(w string) bool {
	if len(w) < 2 {
		return false
	}
	var digits, letters, upper int
	lowerThenUpper, joiner, prevLower := false, false, false
	for _, r := range w {
		switch {
		case r >= '0' && r <= '9':
			digits++
			prevLower = false
		case r >= 'A' && r <= 'Z':
			upper++
			letters++
			if prevLower {
				lowerThenUpper = true
			}
			prevLower = false
		case r >= 'a' && r <= 'z':
			letters++
			prevLower = true
		case r == '.' || r == '_' || r == '-' || r == '/':
			joiner = true
			prevLower = false
		default:
			prevLower = false
		}
	}
	switch {
	case digits >= 2:
		return true
	case digits >= 1 && letters >= 1:
		return true
	case lowerThenUpper:
		return true
	case upper >= 2 && letters > upper:
		return true
	case upper >= 3 && upper == letters:
		return true
	case joiner && len(w) >= 5:
		return true
	}
	return false
}

func priorFactTokens(prior string) map[string]struct{} {
	set := map[string]struct{}{}
	scope := keyFactsSection(prior)
	if strings.TrimSpace(scope) == "" {
		scope = prior
	}
	for _, w := range notableTokenRe.FindAllString(scope, -1) {
		if i := strings.LastIndexByte(w, '/'); i >= 0 && i < len(w)-1 {
			w = w[i+1:]
		}
		if isStructuredToken(w) {
			set[strings.ToLower(w)] = struct{}{}
		}
	}
	return set
}

func summaryDroppedFact(prior, next string) (string, bool) {
	nl := strings.ToLower(next)
	for tok := range priorFactTokens(prior) {
		if !strings.Contains(nl, tok) {
			return tok, true
		}
	}
	return "", false
}

func structuredTokensIn(s string, into map[string]struct{}) {
	for _, w := range notableTokenRe.FindAllString(s, -1) {
		if i := strings.LastIndexByte(w, '/'); i >= 0 && i < len(w)-1 {
			w = w[i+1:]
		}
		if isStructuredToken(w) {
			into[strings.ToLower(w)] = struct{}{}
		}
	}
}

var bulletRe = regexp.MustCompile(`^\s*(?:[-*•]\s+|\d+[.)]\s+)`)

func cleanFactLine(s string) string {
	s = bulletRe.ReplaceAllString(strings.TrimSpace(s), "")
	s = strings.TrimSpace(strings.ReplaceAll(s, "**", ""))
	if len(s) < 3 || strings.HasPrefix(strings.ToUpper(s), "KEY FACTS") {
		return ""
	}
	return s
}

func ExtractNewKeyFacts(summary string, existing []string) []string {
	kf := keyFactsSection(summary)
	if strings.TrimSpace(kf) == "" {
		return nil
	}
	seen := map[string]struct{}{}
	for _, f := range existing {
		structuredTokensIn(f, seen)
	}
	var out []string
	for _, raw := range strings.Split(kf, "\n") {
		line := cleanFactLine(raw)
		if line == "" {
			continue
		}
		toks := map[string]struct{}{}
		structuredTokensIn(line, toks)
		if len(toks) == 0 {
			continue
		}
		fresh := false
		for tok := range toks {
			if _, ok := seen[tok]; !ok {
				fresh = true
				break
			}
		}
		if !fresh {
			continue
		}
		out = append(out, line)
		for tok := range toks {
			seen[tok] = struct{}{}
		}
	}
	return out
}

func fitsRecap(recap string, maxTokens int, model string) bool {
	return maxTokens <= 0 || tokencount.NearestCount(recap, model) <= maxTokens
}

func appendMissingSourceFactsWithin(summary string, dropped []sessionstore.Message, maxTokens int, model string) string {
	full := appendMissingSourceFacts(summary, dropped)
	if full == summary || fitsRecap(full, maxTokens, model) {
		return full
	}
	facts := strings.Split(full[len(summary)+len(missingFactsHeader):], ", ")
	kept := sort.Search(len(facts), func(n int) bool {
		return !fitsRecap(summary+missingFactsHeader+strings.Join(facts[:n+1], ", "), maxTokens, model)
	})
	if kept == 0 {
		return summary
	}
	return summary + missingFactsHeader + strings.Join(facts[:kept], ", ")
}

const missingFactsHeader = "\n\nADDITIONAL FACTS (preserved verbatim from the conversation): "

func appendMissingSourceFacts(summary string, dropped []sessionstore.Message) string {
	want := map[string]struct{}{}
	for i := range dropped {
		if dropped[i].Role == "system" {
			continue
		}
		structuredTokensIn(messageText(dropped[i]), want)
	}
	if len(want) == 0 {
		return summary
	}
	sl := strings.ToLower(summary)
	var missing []string
	for tok := range want {
		if !strings.Contains(sl, tok) {
			missing = append(missing, tok)
		}
	}
	if len(missing) == 0 {
		return summary
	}
	sort.Strings(missing)
	return summary + missingFactsHeader + strings.Join(missing, ", ")
}

func BuildReminder(dropped []sessionstore.Message, goal string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("%d earlier message(s) were elided to stay within the token budget. No LLM summary was produced for this checkpoint; the notes below are what is known deterministically.", len(dropped)))
	if g := strings.TrimSpace(goal); g != "" {
		b.WriteString("\nGoal: ")
		b.WriteString(g)
	}
	const tail = 3
	snips := recentSnippets(dropped, tail)
	if len(snips) > 0 {
		b.WriteString("\nRecent activity before compaction:")
		for _, s := range snips {
			b.WriteString("\n- ")
			b.WriteString(s)
		}
	}
	return frameHandoff(b.String())
}

func recentSnippets(msgs []sessionstore.Message, n int) []string {
	var picked []string
	for i := len(msgs) - 1; i >= 0 && len(picked) < n; i-- {
		m := msgs[i]
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		txt := strings.TrimSpace(messageText(m))
		if txt == "" {
			continue
		}
		picked = append(picked, fmt.Sprintf("%s: %s", m.Role, clip(txt, 160)))
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

func messageText(m sessionstore.Message) string {
	var b strings.Builder
	sawPartText := false
	for _, p := range m.Parts {
		switch p.Type {
		case sessionstore.PartTypeText:
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(p.Text)
				sawPartText = true
			}
		case sessionstore.PartTypeToolResult:
			if p.ToolResult != nil {
				for _, rp := range p.ToolResult.Parts {
					if rp.Type == sessionstore.PartTypeText && rp.Text != "" {
						if b.Len() > 0 {
							b.WriteByte(' ')
						}
						b.WriteString(rp.Text)
						sawPartText = true
					}
				}
			}
		}
	}
	if !sawPartText && m.Content != "" {
		return m.Content
	}
	return b.String()
}

func prependSystem(text string, rest []sessionstore.Message) []sessionstore.Message {
	out := make([]sessionstore.Message, 0, len(rest)+1)
	out = append(out, sessionstore.Message{
		Role:    "system",
		Content: text,
		Parts:   []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: text}},
	})
	out = append(out, rest...)
	return out
}

func clip(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func ApplyView(msgs []sessionstore.Message, cutoffSeq uint64, summary string) []sessionstore.Message {
	return ApplyViewPinned(msgs, cutoffSeq, summary, nil)
}

func SelectPins(msgs []sessionstore.Message, cut int, reserveTokens int) []uint64 {
	if cut <= 0 || cut > len(msgs) {
		return nil
	}
	lastUser := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			lastUser = i
			break
		}
	}
	var pins []uint64
	acc := 0
	for i := cut - 1; i >= 0; i-- {
		if msgs[i].Role != "user" || msgs[i].Seq == 0 {
			continue
		}
		if i == lastUser {
			pins = append(pins, msgs[i].Seq)
			acc += msgs[i].Tokens
			continue
		}
		if acc+msgs[i].Tokens > reserveTokens {
			break
		}
		acc += msgs[i].Tokens
		pins = append(pins, msgs[i].Seq)
	}
	for i, j := 0, len(pins)-1; i < j; i, j = i+1, j-1 {
		pins[i], pins[j] = pins[j], pins[i]
	}
	return pins
}

func ApplyViewPinned(msgs []sessionstore.Message, cutoffSeq uint64, summary string, pinned []uint64) []sessionstore.Message {
	if cutoffSeq == 0 {
		return msgs
	}
	keep := make(map[uint64]struct{}, len(pinned))
	for _, p := range pinned {
		keep[p] = struct{}{}
	}
	out := make([]sessionstore.Message, 0, len(msgs)+1)
	if strings.TrimSpace(summary) != "" {
		out = append(out, sessionstore.Message{
			Role:    "system",
			Content: summary,
			Parts:   []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: summary}},
		})
	}
	for _, m := range msgs {
		if m.Seq == 0 || m.Seq > cutoffSeq {
			out = append(out, m)
			continue
		}
		if _, ok := keep[m.Seq]; ok {
			out = append(out, m)
		}
	}
	return out
}

func ApplyPrepared(msgs []sessionstore.Message, cutoffSeq uint64, summary string) (view []sessionstore.Message, dropped int, ok bool) {
	if cutoffSeq == 0 {
		return nil, 0, false
	}
	kept := make([]sessionstore.Message, 0, len(msgs))
	droppedCalls := make(map[string]struct{})
	for _, m := range msgs {
		if m.Seq == 0 || m.Seq > cutoffSeq {
			kept = append(kept, m)
			continue
		}
		dropped++
		for _, p := range m.Parts {
			if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.ID != "" {
				droppedCalls[p.ToolCall.ID] = struct{}{}
			}
		}
	}
	// refused only when the cut separates a kept result from its dropped call (pairSafeCut): a result whose call is
	// in no message does not make a prepared summary unusable
	separated := false
	for i := range kept {
		for _, id := range resultCallIDs(&kept[i]) {
			if _, ok := droppedCalls[id]; ok {
				separated = true
			}
		}
	}
	if dropped == 0 || separated {
		return nil, 0, false
	}
	if strings.TrimSpace(summary) == "" {
		return kept, dropped, true
	}
	return prependSystem(summary, kept), dropped, true
}

func KeepRecentOrDefault(keepRecent int) int {
	if keepRecent <= 0 {
		return defaultKeepRecent
	}
	return keepRecent
}
