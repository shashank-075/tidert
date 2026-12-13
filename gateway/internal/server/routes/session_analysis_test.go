package routes

import (
	"testing"
	"time"
)

func ev(role, trace string, at time.Time, in, cache, out int64, cost float64) usageDetailEvent {
	e := usageDetailEvent{ts: at, model: "anthropic/claude-sonnet-5.5", promptTok: in, cacheRead: cache, complTok: out, cost: cost, latency: 1000}
	if role != "" {
		e.agentRole = &role
	}
	if trace != "" {
		e.traceID = &trace
	}
	return e
}

func TestAnalyzeSession_BackgroundSummariesThatNeverRanAreNamedAsTheCostDriver(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	var events []usageDetailEvent
	for i := 0; i < 4; i++ {
		trace := string(rune('a'+i)) + "000000000000000000000000000000f"
		at := t0.Add(time.Duration(i) * time.Minute)
		events = append(events,
			ev("worker", trace, at.Add(5*time.Second), 60000, 50000, 500, 0.06),
			ev("worker", trace, at.Add(15*time.Second), 70000, 60000, 400, 0.05),
			ev("compaction", "", at.Add(25*time.Second), 20000, 300, 5000, 0.12))
	}
	a := analyzeSession(events, 256000)
	if a.Window != 256000 || a.PeakPromptTokens != 70000 || len(a.Turns) != 4 {
		t.Fatalf("%+v", a)
	}
	if a.Turns[0].Calls != 2 || a.Turns[0].BackgroundCalls != 1 || a.Turns[0].BackgroundCostUSD != 0.12 {
		t.Fatalf("the summary after a message belongs to that message: %+v", a.Turns[0])
	}
	if a.ByRole[0].Role != "compaction" || !a.ByRole[0].Background {
		t.Fatalf("roles by cost: %+v", a.ByRole)
	}
	kinds := map[string]sessionSignal{}
	for _, s := range a.Signals {
		kinds[s.Kind] = s
	}
	bg, ok := kinds["background_cost"]
	if !ok || bg.Values["calls"] != 4 {
		t.Fatalf("background cost not named: %+v", a.Signals)
	}
	if share := bg.Values["share"].(float64); share < 0.5 || share > 0.53 {
		t.Fatalf("share %v", share)
	}
	for _, k := range []string{"background_cache_low", "background_output_heavy", "heaviest_turn", "cache_working"} {
		if _, ok := kinds[k]; !ok {
			t.Errorf("missing signal %s in %+v", k, a.Signals)
		}
	}
	if _, ok := kinds["context_near_window"]; ok {
		t.Error("a context at 27% of the window was called near the window")
	}
}

func TestAnalyzeSession_ASessionWithoutTracesStillGetsItsCostDrivers(t *testing.T) {
	t0 := time.Now()
	events := []usageDetailEvent{
		ev("", "", t0, 240000, 1000, 300, 0.7),
		ev("", "", t0.Add(time.Second), 245000, 2000, 300, 0.7),
		ev("", "", t0.Add(2*time.Second), 250000, 1000, 300, 0.7),
	}
	a := analyzeSession(events, 256000)
	kinds := map[string]bool{}
	for _, s := range a.Signals {
		kinds[s.Kind] = true
	}
	if len(a.Turns) != 0 || !kinds["context_near_window"] || !kinds["cache_low"] || kinds["background_cost"] {
		t.Fatalf("%+v", a)
	}
}

func TestAnalyzeSession_BackgroundCallsGoToTheMessageBeforeThemWhateverTheOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	a1, a2 := "a000000000000000000000000000000f", "b000000000000000000000000000000f"
	events := []usageDetailEvent{
		ev("compaction", "", t0.Add(90*time.Second), 9000, 0, 2000, 0.05),
		ev("worker", a2, t0.Add(70*time.Second), 40000, 30000, 300, 0.03),
		ev("compaction", "", t0.Add(30*time.Second), 8000, 0, 2000, 0.04),
		ev("worker", a1, t0.Add(10*time.Second), 30000, 20000, 300, 0.02),
	}
	a := analyzeSession(events, 256000)
	if len(a.Turns) != 2 || a.Turns[0].TraceID != a1 || a.Turns[0].BackgroundCalls != 1 || a.Turns[1].BackgroundCalls != 1 || a.Turns[1].BackgroundCostUSD != 0.05 {
		t.Fatalf("%+v", a.Turns)
	}
}

func TestAnalyzeSession_ALongSummaryBelongsToTheMessageItStartedAfter(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	a1, a2 := "a000000000000000000000000000000f", "b000000000000000000000000000000f"
	slow := ev("compaction", "", t0.Add(60*time.Second), 9000, 0, 5000, 0.12)
	slow.latency = 40000
	a := analyzeSession([]usageDetailEvent{
		ev("worker", a1, t0.Add(10*time.Second), 30000, 20000, 300, 0.02),
		ev("worker", a2, t0.Add(40*time.Second), 40000, 30000, 300, 0.03),
		slow,
	}, 256000)
	if a.Turns[0].BackgroundCalls != 1 || a.Turns[1].BackgroundCalls != 0 {
		t.Fatalf("a summary that started after message 1 and ended during message 2 belongs to message 1: %+v", a.Turns)
	}
}

func TestRuntimeSignals_FrequentCompactionsAndSummariesAfterEveryMessage(t *testing.T) {
	var evs []runtimeEvent
	for i := 0; i < 6; i++ {
		evs = append(evs, runtimeEvent{Name: "context compacted", Values: map[string]float64{"compact.tokens_freed": 5000}})
	}
	for i := 0; i < 18; i++ {
		evs = append(evs, runtimeEvent{Name: "summary prepared"})
	}
	kinds := map[string]bool{}
	for _, s := range runtimeSignals(evs, 20) {
		kinds[s.Kind] = true
	}
	if !kinds["compactions_frequent"] || !kinds["summaries_every_turn"] || kinds["compaction_freed_nothing"] {
		t.Fatalf("signals = %v", kinds)
	}
	quiet := map[string]bool{}
	for _, s := range runtimeSignals(evs[:2], 20) {
		quiet[s.Kind] = true
	}
	if len(quiet) != 0 {
		t.Fatalf("two compactions in twenty messages raised %v", quiet)
	}
}

func TestAnalyzeSession_ABackgroundCallRecordedJustBeforeTheFirstMessageBelongsToIt(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	events := []usageDetailEvent{
		ev("compaction", "", t0.Add(500*time.Millisecond), 20000, 0, 3000, 0.1),
		ev("worker", "a000000000000000000000000000000f", t0.Add(2*time.Second), 60000, 50000, 500, 0.06),
	}
	a := analyzeSession(events, 256000)
	if len(a.Turns) != 1 || a.Turns[0].BackgroundCalls != 1 || a.Turns[0].BackgroundCostUSD != 0.1 {
		t.Fatalf("a background call just before the first message is lost: %+v", a.Turns)
	}
}
