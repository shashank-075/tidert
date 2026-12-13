package sessionstore

import (
	"errors"
	"sort"
	"strings"
)

// ErrTooFewMessages says a recording holds fewer messages than asked for.
var ErrTooFewMessages = errors.New("sessionstore: the recording holds fewer messages")

// MessageText is the text a person typed in a user message: its content, or
// else its text parts.
func MessageText(m *MessagePayload) string {
	if m == nil {
		return ""
	}
	if m.Content != "" {
		return m.Content
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// IsPersonMessage says whether an event is a message a person sent to the
// root conversation, as replays count them.
func IsPersonMessage(ev *Event, root string) bool {
	return ev.Type == EventUserMessage && ev.SessionID == root && strings.TrimSpace(MessageText(ev.Message)) != ""
}

// HistoryBefore returns the root conversation's events that came before its
// n-th message (1-based): the history a conversation needs to take up the
// original at that message. Events of other sessions, the original's start,
// title and model are left out, so the conversation keeps its own.
func HistoryBefore(events []Event, n int) ([]Event, error) {
	if n < 1 || len(events) == 0 {
		return nil, ErrTooFewMessages
	}
	root, _, _ := strings.Cut(events[0].SessionID, "::")
	seen := 0
	var out []Event
	for i := range events {
		ev := &events[i]
		if ev.SessionID != root {
			continue
		}
		if IsPersonMessage(ev, root) {
			seen++
			if seen == n {
				return out, nil
			}
		}
		switch ev.Type {
		case EventSessionStarted, EventSessionRenamed, EventModelChanged:
			continue
		}
		out = append(out, *ev)
	}
	return nil, ErrTooFewMessages
}

// Rebase moves events of another conversation into session sid, owned by
// user in app, where the next event takes sequence number first. Every
// reference an event makes to another by its sequence number (compaction
// cutoffs, summaries, recalls, message token counts) follows it, so the
// conversation projects the same context the original had.
func Rebase(events []Event, sid, app, user string, first uint64) []Event {
	olds := make([]uint64, len(events))
	for i := range events {
		olds[i] = events[i].Seq
	}
	sorted := append([]uint64(nil), olds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	newOf := make(map[uint64]uint64, len(events))
	for i, o := range olds {
		newOf[o] = first + uint64(i)
	}
	remap := func(o uint64) uint64 {
		if o == 0 {
			return 0
		}
		if n, ok := newOf[o]; ok {
			return n
		}
		k := sort.Search(len(sorted), func(i int) bool { return sorted[i] > o }) - 1
		if k < 0 {
			return first - 1
		}
		return newOf[sorted[k]]
	}
	out := make([]Event, len(events))
	for i := range events {
		ev := events[i]
		ev.Seq = first + uint64(i)
		ev.SessionID, ev.AppID, ev.UserID = sid, app, user
		rebaseRefs(&ev, remap)
		out[i] = ev
	}
	return out
}

func rebaseRefs(ev *Event, remap func(uint64) uint64) {
	if p := ev.Compact; p != nil {
		c := *p
		c.CutoffSeq = remap(c.CutoffSeq)
		ev.Compact = &c
	}
	if p := ev.CtxCompact; p != nil {
		c := *p
		c.CutoffSeq = remap(c.CutoffSeq)
		c.SummarizedSeq = remap(c.SummarizedSeq)
		c.PinnedSeqs = remapAll(c.PinnedSeqs, remap)
		ev.CtxCompact = &c
	}
	if p := ev.MsgTokens; p != nil {
		c := *p
		c.Seq = remap(c.Seq)
		ev.MsgTokens = &c
	}
	if p := ev.CtxSummary; p != nil {
		c := *p
		c.CoversSeq = remap(c.CoversSeq)
		c.FromSeq = remap(c.FromSeq)
		ev.CtxSummary = &c
	}
	if p := ev.Recall; p != nil {
		c := *p
		c.TargetSeq = remap(c.TargetSeq)
		c.Seqs = remapAll(c.Seqs, remap)
		ev.Recall = &c
	}
	if p := ev.TreeNode; p != nil {
		c := *p
		c.FromSeq = remap(c.FromSeq)
		c.ToSeq = remap(c.ToSeq)
		ev.TreeNode = &c
	}
}

func remapAll(seqs []uint64, remap func(uint64) uint64) []uint64 {
	if seqs == nil {
		return nil
	}
	out := make([]uint64, len(seqs))
	for i, s := range seqs {
		out[i] = remap(s)
	}
	return out
}
