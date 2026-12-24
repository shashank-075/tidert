package runtime

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/contextcompact"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestContextGuard_ATurnThatFillsTheWindowTightensItsToolResults(t *testing.T) {
	var logs bytes.Buffer
	compactor := &idleCompactor{}
	e := &Engine{
		Logger:            slog.New(slog.NewTextHandler(&logs, nil)),
		Compactor:         compactor,
		ModelWindowLookup: func(string) int { return 251_904 },
	}
	agent := &schema.Agent{ID: "main", Brain: schema.Brain{Provider: "anthropic", Model: "pressure-test/model"}}
	snap := sessionstore.SessionSnapshot{AppID: "pressure-test-app"}
	pol := autoCompactPolicy{on: true, threshold: 0.8, strategy: "summarize", keep: 6}
	keep, pressure := 6, 0

	var levels []int
	for range 4 {
		e.guardContextPressure(context.Background(), TurnInput{AppID: "pressure-test-app", SessionID: "s1"}, agent, &snap, pol, &keep, &pressure, 252_313, 0)
		levels = append(levels, pressure)
	}
	if want := []int{1, 2, 3, 3}; !equalInts(levels, want) {
		t.Fatalf("pressure per round = %v, want %v", levels, want)
	}
	if keep != 6 {
		t.Fatalf("keep = %d: a compaction that cut nothing must not shrink what the next real compaction keeps", keep)
	}
	if strings.Contains(logs.String(), "per-round context guard compacted") {
		t.Fatalf("the log says compacted although nothing was cut:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "found nothing to compact") {
		t.Fatalf("the log does not say the turn itself fills the context:\n%s", logs.String())
	}
}

func TestContextGuard_UnderPressureEvenTheLatestToolResultsAreCondensed(t *testing.T) {
	big := func(seq uint64, id string) sessionstore.Message {
		body := strings.Repeat("row ", 20_000)
		return sessionstore.Message{Seq: seq, Role: "tool", ToolCallIDs: []string{id}, Content: body,
			Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{
				ToolCallID: id, Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: body}},
			}}}}
	}
	msgs := []sessionstore.Message{{Seq: 1, Role: "user", Content: "list every deal of the tour"}, big(2, "a"), big(3, "b"), big(4, "c")}
	size := func(pressure int) int {
		n := 0
		for _, m := range contextcompact.MicroCompact(msgs, obsUnderPressure(contextcompact.ObsParams{KeepRecent: 3, MinChars: 2500, HeadChars: 1200, TailChars: 600}, pressure)) {
			for _, p := range m.Parts {
				if p.ToolResult != nil {
					for _, rp := range p.ToolResult.Parts {
						n += len(rp.Text)
					}
				}
			}
		}
		return n
	}
	sizes := []int{size(0), size(1), size(2), size(3)}
	for i := 1; i < len(sizes); i++ {
		if sizes[i] >= sizes[i-1] {
			t.Fatalf("tool result text per pressure = %v: each level must send less", sizes)
		}
	}
	if sizes[3] > 5_000 {
		t.Fatalf("at the highest pressure the three results still send %d chars", sizes[3])
	}
	if size(0) != 3*80_000 {
		t.Fatalf("without pressure the three latest results stay whole, got %d chars", size(0))
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// obs_idle_minutes waits for a pause before it shortens anything; near the limit the context has to shrink at once.
func TestObsUnderPressure_DoesNotWaitForAPause(t *testing.T) {
	p := contextcompact.ObsParams{KeepRecent: 3, MinChars: 2500, HeadChars: 1200, TailChars: 600, IdleGap: time.Hour}
	if got := obsUnderPressure(p, 0); got.IdleGap != time.Hour {
		t.Fatalf("without pressure the pause is still awaited: %+v", got)
	}
	if got := obsUnderPressure(p, 1); got.IdleGap != 0 || got.ClearBatch != 1 {
		t.Fatalf("under pressure results are shortened one at a time, at once: %+v", got)
	}
}
