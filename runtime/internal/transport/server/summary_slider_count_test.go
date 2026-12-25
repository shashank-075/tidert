package server

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

func TestSlider_ASummaryInChineseIsMeasuredInTokens(t *testing.T) {
	t.Setenv("TIDE_CONTEXT_SLIDE_ESTIMATE_MS", "1")
	bus := newCompactorTestBus(t)
	sid := "slide-zh"
	seedWithApp(t, bus, sid, "app1", 12)
	ctx := context.Background()
	if _, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventContextCompacted, SessionID: sid,
		CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 8, Strategy: "truncate", Recover: true},
	}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("客户在周二确认了订单，价格是三百欧元，送货地址在里昂。", 190)
	limit := 2 * defaultSummaryMaxTokens
	if n := tokencount.NearestCount(long, "fake-1"); len(long)/4 > limit || n <= limit {
		t.Fatalf("the text must look short by its bytes and be long in tokens: %d bytes, %d tokens, limit %d", len(long), n, limit)
	}
	if _, err := bus.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventContextSegmentSummarized, SessionID: sid,
		CtxSummary: &sessionstore.ContextSummaryPayload{FromSeq: 0, CoversSeq: 8, Summary: long},
	}); err != nil {
		t.Fatal(err)
	}
	c := newContextCompactor(bus, appsWithBrain(), &fakeLLM{reply: "MERGED"}, discardLog())
	s := newSummarySlider(bus, c, &fakeLLM{reply: "MERGED"}, discardLog(), 2)
	defer s.Stop()
	s.consolidate(sid)
	waitSlide(t, "the consolidated base", func() bool {
		cc := mustSnap(t, bus, sid).ContextCompaction
		return cc != nil && strings.Contains(cc.Summary, "MERGED")
	})
}
