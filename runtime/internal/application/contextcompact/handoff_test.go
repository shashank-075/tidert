package contextcompact

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func twelveMsgs() []sessionstore.Message {
	var msgs []sessionstore.Message
	for i := uint64(1); i <= 12; i++ {
		msgs = append(msgs, userMsg(i, "body"))
	}
	return msgs
}

func assertFramed(t *testing.T, body string) {
	t.Helper()
	for _, want := range []string{"Context checkpoint", "<recap>", "</recap>", "as if"} {
		if !strings.Contains(body, want) {
			t.Errorf("handoff missing %q in:\n%s", want, body)
		}
	}
}

func TestHandoff_SummarizeIsFramed(t *testing.T) {
	s := &stubSummarizer{out: "MISSION: ship X\nTASK & PLAN: do A then B"}
	res := Summarize(context.Background(), twelveMsgs(), 4, s, 2048, "ship X", "")
	if res.Strategy != StrategySummarize {
		t.Fatalf("strategy = %q, want summarize", res.Strategy)
	}
	body := res.Messages[0].Content
	assertFramed(t, body)
	if !strings.Contains(body, "MISSION: ship X") {
		t.Errorf("LLM summary not carried in handoff:\n%s", body)
	}
	open := strings.Index(body, "<recap>")
	close := strings.Index(body, "</recap>")
	if open < 0 || close < 0 || strings.Index(body, "MISSION: ship X") < open || strings.Index(body, "MISSION: ship X") > close {
		t.Errorf("recap not enclosed by <recap>…</recap>:\n%s", body)
	}
	if res.Summary != body {
		t.Errorf("Summary marker must equal the framed body")
	}
}

func TestHandoff_TruncateFloorIsFramed(t *testing.T) {
	res := Truncate(twelveMsgs(), 4, "ship X")
	if res.Strategy != StrategyTruncate {
		t.Fatalf("strategy = %q, want truncate", res.Strategy)
	}
	body := res.Messages[0].Content
	assertFramed(t, body)
	if !strings.Contains(body, "ship X") {
		t.Errorf("truncate handoff missing goal:\n%s", body)
	}
}

func TestHandoff_SummarizeFallbackStillFramed(t *testing.T) {
	s := &stubSummarizer{out: "  "}
	res := Summarize(context.Background(), twelveMsgs(), 4, s, 2048, "ship X", "")
	if res.Strategy != StrategyTruncate {
		t.Fatalf("must fall back to truncate, got %q", res.Strategy)
	}
	assertFramed(t, res.Messages[0].Content)
}

func TestHandoff_PriorSummaryFedForCumulativeMerge(t *testing.T) {
	s := &stubSummarizer{out: "merged recap"}
	prior := "PRIOR: earlier mission state"
	_ = Summarize(context.Background(), twelveMsgs(), 4, s, 2048, "ship X", prior)
	if s.seen != 9 {
		t.Errorf("summarizer saw %d messages, want 9 (8 dropped + prior recap)", s.seen)
	}
}

func TestARecapThatQuotesItsOwnMarkersIsKeptWhole(t *testing.T) {
	const recap = "PROGRESS:\nthe code says open, closeTag = \"<recap>\", \"</recap>\"\n<recap>\nquoted\n</recap>\nKEY FACTS:\n- the gate code is 4417-B"
	framed := FrameSummary(recap)
	if got := unframeHandoff(framed); got != recap {
		t.Fatalf("unframed: %q", got)
	}
	if got := unframeHandoff(WithoutNotes(framed)); got != recap {
		t.Fatalf("a recap already out of its frame lost what surrounds the quote: %q", got)
	}
}
