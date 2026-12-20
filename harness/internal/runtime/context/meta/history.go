package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type HistoryReader interface {
	Transcript(sessionID string) ([]sessionstore.Message, error)
}

type HistoryHit struct {
	Seq  uint64
	Time int64
	Role string
	Text string
}

type HistoryRecall struct {
	Reader      HistoryReader
	Search      func(sessionID, query string, k int) ([]HistoryHit, bool)
	MaxHits     int
	SnippetSize int
	ReadChars   int
}

func (h *HistoryRecall) Enabled() bool { return h != nil && h.Reader != nil }

func (m *MetaDispatcher) handleSearchHistory(_ context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if !m.History.Enabled() {
		return errored("history recall is not enabled")
	}
	query := firstString(call.Args, "query", "q")
	terms := historyTerms(query)
	if len(terms) == 0 {
		return errored("search_history: 'query' needs at least one word")
	}
	limit := intArg(call.Args, "limit", m.History.MaxHits)
	if limit <= 0 || limit > m.History.MaxHits {
		limit = m.History.MaxHits
	}
	if m.History.Search != nil {
		if found, ready := m.History.Search(call.SessionID, query, limit); ready {
			return indexedHistory(query, found, m.History.SnippetSize)
		}
	}
	msgs, err := m.History.Reader.Transcript(call.SessionID)
	if err != nil && len(msgs) == 0 {
		return errored("search_history: " + err.Error())
	}
	phrase := strings.ToLower(strings.TrimSpace(query))
	type hit struct {
		i, score, at int
	}
	var hits []hit
	for i := range msgs {
		low := strings.ToLower(historyText(&msgs[i]))
		score, at := 0, -1
		for _, t := range terms {
			if j := strings.Index(low, t); j >= 0 {
				score += 2
				if at < 0 || j < at {
					at = j
				}
			}
		}
		if score == 0 {
			continue
		}
		if len(terms) > 1 {
			if j := strings.Index(low, phrase); j >= 0 {
				score += 2 * len(terms)
				at = j
			}
		}
		hits = append(hits, hit{i: i, score: score, at: at})
	}
	sort.SliceStable(hits, func(a, b int) bool {
		if hits[a].score != hits[b].score {
			return hits[a].score > hits[b].score
		}
		return msgs[hits[a].i].Seq > msgs[hits[b].i].Seq
	})
	total := len(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	sort.Slice(hits, func(a, b int) bool { return msgs[hits[a].i].Seq < msgs[hits[b].i].Seq })
	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		msg := &msgs[h.i]
		results = append(results, map[string]any{
			"seq":     msg.Seq,
			"role":    msg.Role,
			"at":      historyTime(msg),
			"snippet": historySnippet(historyText(msg), h.at, m.History.SnippetSize),
		})
	}
	out := map[string]any{"query": query, "matches": total, "results": results}
	if total == 0 {
		out["note"] = "nothing in this conversation's history matches; try other words"
	} else {
		out["next"] = "call read_history with a seq to read the messages around it in full"
	}
	return jsonOutcome(out)
}

func (m *MetaDispatcher) handleReadHistory(_ context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if !m.History.Enabled() {
		return errored("history recall is not enabled")
	}
	from := uint64(intArg(call.Args, "from_seq", 0))
	to := uint64(intArg(call.Args, "to_seq", 0))
	if around := intArg(call.Args, "seq", 0); around > 0 && from == 0 {
		from, to = uint64(around), uint64(around)
	}
	if from == 0 {
		return errored("read_history: give 'seq', or 'from_seq' and 'to_seq'")
	}
	if to < from {
		to = from
	}
	offset := max(intArg(call.Args, "offset", 0), 0)
	msgs, err := m.History.Reader.Transcript(call.SessionID)
	if err != nil && len(msgs) == 0 {
		return errored("read_history: " + err.Error())
	}
	first := sort.Search(len(msgs), func(i int) bool { return msgs[i].Seq >= from })
	budget := m.History.ReadChars
	var b strings.Builder
	last := uint64(0)
	count := 0
	for i := first; i < len(msgs) && msgs[i].Seq <= to; i++ {
		text := strings.TrimSpace(historyText(&msgs[i]))
		skip := 0
		if count == 0 && offset > 0 {
			r := []rune(text)
			skip = min(offset, len(r))
			text = string(r[skip:])
		}
		if text == "" {
			continue
		}
		head := fmt.Sprintf("[seq %d · %s · %s]\n", msgs[i].Seq, msgs[i].Role, historyTime(&msgs[i]))
		if skip > 0 {
			head = fmt.Sprintf("[seq %d · %s · %s · from character %d]\n", msgs[i].Seq, msgs[i].Role, historyTime(&msgs[i]), skip)
		}
		if count > 0 && b.Len()+len(head)+len(text) > budget {
			break
		}
		if room := budget - b.Len() - len(head); len(text) > room {
			text = clipRunes(text, room)
			fmt.Fprintf(&b, "%s%s\n\n(seq %d goes on: call read_history with seq=%d and offset=%d for the rest)", head, text, msgs[i].Seq, msgs[i].Seq, skip+len([]rune(text)))
			return textOutcome(b.String())
		}
		b.WriteString(head)
		b.WriteString(text)
		b.WriteString("\n\n")
		last = msgs[i].Seq
		count++
	}
	if count == 0 {
		return textOutcome(fmt.Sprintf("No message between seq %d and %d.", from, to))
	}
	if last < to && last < msgs[len(msgs)-1].Seq {
		fmt.Fprintf(&b, "(stopped at seq %d to stay within the size limit; call read_history again with from_seq=%d)", last, last+1)
	}
	return textOutcome(strings.TrimSpace(b.String()))
}

func historyTerms(q string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' && r != '@'
	}) {
		w = strings.Trim(w, "-_.")
		if len([]rune(w)) < 2 {
			continue
		}
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}
	return out
}

func historyText(m *sessionstore.Message) string {
	var b strings.Builder
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(s)
		}
	}
	for _, p := range m.Parts {
		switch {
		case p.Type == sessionstore.PartTypeText:
			add(p.Text)
		case p.ToolCall != nil:
			args, _ := json.Marshal(p.ToolCall.Args)
			add("called " + p.ToolCall.Name + " " + string(args))
		case p.ToolResult != nil:
			if p.ToolResult.Error != "" {
				add("error: " + p.ToolResult.Error)
			}
			for _, rp := range p.ToolResult.Parts {
				if rp.Type == sessionstore.PartTypeText {
					add(rp.Text)
				}
			}
		}
	}
	if b.Len() == 0 {
		add(m.Content)
	}
	return b.String()
}

func historyTime(m *sessionstore.Message) string {
	if m.TsUnixNano <= 0 {
		return ""
	}
	return time.Unix(0, m.TsUnixNano).UTC().Format(time.RFC3339)
}

func historySnippet(text string, at, size int) string {
	r := []rune(text)
	if len(r) <= size {
		return text
	}
	center := len([]rune(text[:max(at, 0)]))
	start := center - size/3
	if start < 0 {
		start = 0
	}
	end := start + size
	if end > len(r) {
		end, start = len(r), max(len(r)-size, 0)
	}
	s := string(r[start:end])
	if start > 0 {
		s = "… " + s
	}
	if end < len(r) {
		s += " …"
	}
	return s
}

func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func indexedHistory(query string, found []HistoryHit, size int) runtime.ToolOutcome {
	results := make([]map[string]any, 0, len(found))
	for _, h := range found {
		at := ""
		if h.Time > 0 {
			at = time.Unix(0, h.Time).UTC().Format(time.RFC3339)
		}
		text := strings.TrimSpace(h.Text)
		if i := strings.Index(text, ": "); i >= 0 && strings.HasPrefix(text, "[") {
			text = text[i+2:]
		}
		results = append(results, map[string]any{"seq": h.Seq, "role": h.Role, "at": at, "snippet": clipRunes(text, max(size, 1))})
	}
	out := map[string]any{"query": query, "matches": len(found), "results": results}
	if len(found) == 0 {
		out["note"] = "nothing in this conversation's history matches; try other words"
	} else {
		out["next"] = "results are ranked best first; call read_history with a seq to read the messages around it in full"
	}
	return jsonOutcome(out)
}
