package runtime

import (
	"sort"

	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

const outOfViewNote = "Some earlier messages of this conversation are outside this view so that it fits the model's context. They are kept in the conversation history and are summarized as soon as possible."

const minSnipBytes = 512

func (l *promptLedger) costs(msgs []sessionstore.Message) []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]int, len(msgs))
	for i := range msgs {
		p := messagePiece(&msgs[i])
		n, ok := l.count(p)
		if ok {
			n = l.weigh(n)
		} else {
			n = l.uncounted(l.nearest(p.key, p.text()), p.key.size)
		}
		out[i] = n + l.frameNow() + l.image*p.images
	}
	return out
}

type fitResult struct {
	msgs    []sessionstore.Message
	dropped int
	snipped int
	excess  int
}

func fitView(msgs []sessionstore.Message, costs []int, excess, frame int) fitResult {
	res := fitResult{msgs: msgs, excess: excess}
	if excess <= 0 {
		return res
	}
	lead := 0
	for lead < len(msgs) && msgs[lead].Seq == 0 && msgs[lead].Role == "system" {
		lead++
	}
	lastUser := -1
	for i := len(msgs) - 1; i >= lead; i-- {
		if msgs[i].Role == "user" {
			lastUser = i
			break
		}
	}
	cut := lead
	if lastUser > lead {
		res.excess += len(outOfViewNote) + frame
		for cut < lastUser && res.excess > 0 {
			end := cut + 1
			for end < lastUser && msgs[end].Role == "tool" {
				end++
			}
			for i := cut; i < end; i++ {
				res.excess -= costs[i]
				res.dropped++
			}
			cut = end
		}
		for cut < lastUser && msgs[cut].Role == "tool" {
			res.excess -= costs[cut]
			res.dropped++
			cut++
		}
		if res.dropped == 0 {
			res.excess -= len(outOfViewNote) + frame
		}
	}
	out := make([]sessionstore.Message, 0, len(msgs)-res.dropped+1)
	out = append(out, msgs[:lead]...)
	if res.dropped > 0 {
		out = append(out, sessionstore.Message{Role: "system", Content: outOfViewNote,
			Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: outOfViewNote}}})
	}
	out = append(out, msgs[cut:]...)
	outCosts := make([]int, 0, len(out))
	outCosts = append(outCosts, costs[:lead]...)
	if res.dropped > 0 {
		outCosts = append(outCosts, len(outOfViewNote)+frame)
	}
	outCosts = append(outCosts, costs[cut:]...)
	res.msgs = out
	if res.excess <= 0 {
		return res
	}
	lu := -1
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].Role == "user" {
			lu = i
			break
		}
	}
	order := make([]int, 0, len(out))
	for i := range out {
		if i == lu || (out[i].Seq == 0 && out[i].Content == outOfViewNote) {
			continue
		}
		if i > lu || (i < lead && out[i].Role == "system") {
			order = append(order, i)
		}
	}
	sort.Slice(order, func(a, b int) bool { return outCosts[order[a]] > outCosts[order[b]] })
	for _, i := range order {
		if res.excess <= 0 {
			break
		}
		keep := outCosts[i] - res.excess - frame
		if keep < minSnipBytes {
			keep = minSnipBytes
		}
		snipped, after, ok := snipMessage(out[i], keep)
		if !ok {
			continue
		}
		newCost := after + frame
		if newCost >= outCosts[i] {
			continue
		}
		res.excess -= outCosts[i] - newCost
		outCosts[i] = newCost
		out[i] = snipped
		res.snipped++
	}
	return res
}

func snipMessage(m sessionstore.Message, maxBytes int) (sessionstore.Message, int, bool) {
	text := messageText(&m)
	if len(text) <= maxBytes {
		return m, len(text), false
	}
	out := m
	out.Parts = make([]sessionstore.MessagePart, len(m.Parts))
	copy(out.Parts, m.Parts)
	textual := 0
	for i := range out.Parts {
		switch p := &out.Parts[i]; {
		case p.Type == sessionstore.PartTypeText:
			textual += len(p.Text)
		case p.ToolResult != nil:
			for j := range p.ToolResult.Parts {
				textual += len(p.ToolResult.Parts[j].Text)
			}
		}
	}
	if textual == 0 {
		return m, len(text), false
	}
	fixed := len(text) - textual
	budget := maxBytes - fixed
	if budget < 0 {
		budget = 0
	}
	for i := range out.Parts {
		p := &out.Parts[i]
		switch {
		case p.Type == sessionstore.PartTypeText && p.Text != "":
			share := len(p.Text) * budget / textual
			p.Text = snipText(p.Text, share)
		case p.ToolResult != nil:
			tr := *p.ToolResult
			tr.Parts = make([]sessionstore.MessagePart, len(p.ToolResult.Parts))
			copy(tr.Parts, p.ToolResult.Parts)
			for j := range tr.Parts {
				if t := tr.Parts[j].Text; t != "" {
					tr.Parts[j].Text = snipText(t, len(t)*budget/textual)
				}
			}
			p.ToolResult = &tr
		}
	}
	if out.Content != "" {
		out.Content = snipText(out.Content, budget)
	}
	return out, len(messageText(&out)), true
}
