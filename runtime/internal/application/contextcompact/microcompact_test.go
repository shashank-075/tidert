package contextcompact

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func bigToolResult(seq uint64, callID string, size int) sessionstore.Message {
	body := strings.Repeat("x", size)
	return sessionstore.Message{
		Seq: seq, Role: "tool", ToolCallIDs: []string{callID}, Content: body,
		Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{
			ToolCallID: callID,
			Parts:      []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: body}},
		}}},
	}
}

// dh/dt = daemon default head/tail, so tests exercise the real defaults.
func dh() int { _, _, h, _ := ObsDefaultsForTest(); return h }
func dt() int { _, _, _, t := ObsDefaultsForTest(); return t }

// ObsDefaultsForTest exposes the package defaults to the test.
func ObsDefaultsForTest() (int, int, int, int) {
	return defaultObsKeepRecent, defaultObsMinChars, defaultObsHeadChars, defaultObsTailChars
}

func TestMicroCompact_CondensesOldBulkyKeepsRecent(t *testing.T) {
	msgs := []sessionstore.Message{
		bigToolResult(1, "A", 8000),
		msgText(2, "user", "hi"),
		bigToolResult(3, "B", 8000),
		bigToolResult(4, "C", 8000),
	}
	// keepRecent=1: A and B condensed, C (most recent) kept whole.
	out := MicroCompact(msgs, ObsParams{KeepRecent: 1, MinChars: 2500})

	if !isElidedRef(out[0].Content) {
		t.Error("oldest bulky tool result A not condensed")
	}
	if !isElidedRef(out[2].Content) {
		t.Error("bulky tool result B not condensed")
	}
	if isElidedRef(out[3].Content) {
		t.Error("most-recent tool result C must stay full")
	}
	// Structure preserved: the tool_call pairing survives condensation.
	if out[0].Parts[0].ToolResult == nil || out[0].Parts[0].ToolResult.ToolCallID != "A" {
		t.Error("condense must preserve the tool_call pairing (ToolCallID)")
	}
	// Drastic reduction: 8000 -> ~head+tail+marker, well under the original.
	if got := len(out[0].Parts[0].ToolResult.Parts[0].Text); got >= 8000 || got > dh()+dt()+400 {
		t.Errorf("condensed text not reduced enough: %d chars", got)
	}
}

func TestMicroCompact_KeepsSmall(t *testing.T) {
	msgs := []sessionstore.Message{
		bigToolResult(1, "A", 100), bigToolResult(2, "B", 100), bigToolResult(3, "C", 100),
	}
	out := MicroCompact(msgs, ObsParams{KeepRecent: 0, MinChars: 2500})
	for i := range out {
		if isElidedRef(out[i].Content) {
			t.Errorf("small tool result %d was condensed", i)
		}
	}
}

func TestMicroCompact_DoesNotMutateInput(t *testing.T) {
	orig := bigToolResult(1, "A", 8000)
	origBody := orig.Content
	origPartText := orig.Parts[0].ToolResult.Parts[0].Text
	msgs := []sessionstore.Message{orig, bigToolResult(2, "B", 100)}
	_ = MicroCompact(msgs, ObsParams{KeepRecent: 0, MinChars: 2500})
	if msgs[0].Content != origBody {
		t.Error("input Content was mutated")
	}
	if msgs[0].Parts[0].ToolResult.Parts[0].Text != origPartText {
		t.Error("input ToolResult parts were mutated")
	}
}

func TestMicroCompact_PreservesError(t *testing.T) {
	m := bigToolResult(1, "A", 8000)
	m.Parts[0].ToolResult.Error = "boom"
	out := MicroCompact([]sessionstore.Message{m, bigToolResult(2, "B", 100)}, ObsParams{MinChars: 2500})
	if out[0].Parts[0].ToolResult.Error != "boom" {
		t.Error("error signal lost on condense")
	}
	if out[0].Parts[0].ToolResult.ToolCallID != "A" {
		t.Error("ToolCallID lost on condense")
	}
}

func TestMicroCompact_IgnoresNonToolMessages(t *testing.T) {
	big := strings.Repeat("y", 8000)
	msgs := []sessionstore.Message{msgText(1, "user", big), msgText(2, "assistant", big)}
	out := MicroCompact(msgs, ObsParams{KeepRecent: 0, MinChars: 2500})
	for i := range out {
		if isElidedRef(out[i].Content) {
			t.Errorf("non-tool message %d was condensed", i)
		}
	}
}

func TestMicroCompact_NoToolResultsIsNoOp(t *testing.T) {
	msgs := []sessionstore.Message{msgText(1, "user", "a"), msgText(2, "assistant", "b")}
	out := MicroCompact(msgs, ObsParams{KeepRecent: 1, MinChars: 2500})
	if len(out) != len(msgs) {
		t.Fatal("length changed")
	}
}

// ── condenseText ────────────────────────────────────────────────────────────

func TestCondenseText_HeadTailAndMarker(t *testing.T) {
	s := strings.Repeat("H", 1000) + strings.Repeat("M", 5000) + strings.Repeat("T", 1000)
	got := condenseText(s, 200, 100)
	if !strings.HasPrefix(got, strings.Repeat("H", 200)) {
		t.Error("head not preserved")
	}
	if !strings.HasSuffix(got, strings.Repeat("T", 100)) {
		t.Error("tail not preserved")
	}
	if !strings.Contains(got, condenseMarker) {
		t.Error("marker missing")
	}
	if len(got) >= len(s) {
		t.Errorf("not reduced: %d >= %d", len(got), len(s))
	}
}

func TestCondenseText_ShortUnchanged(t *testing.T) {
	s := "short output"
	if got := condenseText(s, 200, 100); got != s {
		t.Errorf("short text changed: %q", got)
	}
}

func TestCondenseText_UTF8Safe(t *testing.T) {
	// Mix of multi-byte runes (accents + emoji); cutting on byte offsets would
	// corrupt these — condenseText must cut on rune boundaries.
	s := strings.Repeat("é", 500) + strings.Repeat("🚀", 500) + strings.Repeat("ç", 500)
	got := condenseText(s, 100, 50)
	if !utf8.ValidString(got) {
		t.Fatal("condensed text is not valid UTF-8 (a rune was split)")
	}
	if !strings.Contains(got, condenseMarker) {
		t.Error("marker missing")
	}
}

func TestCondenseText_Idempotent(t *testing.T) {
	s := strings.Repeat("z", 5000)
	once := condenseText(s, 200, 100)
	twice := condenseText(once, 200, 100)
	if once != twice {
		t.Error("condenseText not idempotent — re-condensing changed the result")
	}
}

func TestResolveObsParams_DefaultsAndOverrides(t *testing.T) {
	p := ResolveObsParams(ObsParams{})
	dkr, dmc, dhc, dtc := ObsDefaultsForTest()
	if p.KeepRecent != dkr || p.MinChars != dmc || p.HeadChars != dhc || p.TailChars != dtc || p.ClearBatch != dkr {
		t.Errorf("zeros should map to defaults, the batch to KeepRecent, got %+v", p)
	}
	p = ResolveObsParams(ObsParams{KeepRecent: 5, MinChars: 1000, HeadChars: 300, TailChars: 150, ClearBatch: 4})
	if p != (ObsParams{KeepRecent: 5, MinChars: 1000, HeadChars: 300, TailChars: 150, ClearBatch: 4}) {
		t.Errorf("explicit values should pass through, got %+v", p)
	}
}

// The view sent to the model is the provider's cache key: a message already sent must keep its exact form, or every
// message after it is billed again uncached. Condensing one result each time a new one arrives rewrote an old
// message on every tool call (production, 14/12: the first call of most turns re-wrote 70k+ tokens). Batches keep
// the view append-only between two batches.
func TestMicroCompact_TheSentViewOnlyChangesOncePerBatch(t *testing.T) {
	rewrites := func(p ObsParams) int {
		var msgs []sessionstore.Message
		var prev []sessionstore.Message
		n := 0
		for i := 1; i <= 40; i++ {
			msgs = append(msgs, bigToolResult(uint64(i), fmt.Sprintf("c%d", i), 20000))
			view := MicroCompact(msgs, p)
			for j := range prev {
				if view[j].Content != prev[j].Content {
					n++
					break
				}
			}
			prev = view
		}
		return n
	}
	if got := rewrites(ObsParams{KeepRecent: 8, MinChars: 12000, ClearBatch: 1}); got != 32 {
		t.Fatalf("one result at a time rewrites a sent message at every call after the 8th: %d", got)
	}
	if got := rewrites(ResolveObsParams(ObsParams{KeepRecent: 8, MinChars: 12000})); got != 4 {
		t.Fatalf("by batches of 8, a sent message changes 4 times in 40 results, not %d", got)
	}
}

func TestMicroCompact_ABatchNeverKeepsFewerThanKeepRecentWhole(t *testing.T) {
	var msgs []sessionstore.Message
	p := ResolveObsParams(ObsParams{KeepRecent: 8, MinChars: 12000})
	for i := 1; i <= 30; i++ {
		msgs = append(msgs, bigToolResult(uint64(i), fmt.Sprintf("c%d", i), 20000))
		whole := 0
		for _, m := range MicroCompact(msgs, p) {
			if !strings.Contains(m.Content, condenseMarker) {
				whole++
			}
		}
		if whole < min(i, 8) || whole > 8+p.ClearBatch-1 {
			t.Fatalf("after %d results, %d stay whole: want between 8 and %d", i, whole, 8+p.ClearBatch-1)
		}
	}
}

func TestMicroCompact_NoteLeavesOneLineOfAnOldResult(t *testing.T) {
	old := bigToolResult(2, "A", 8000)
	old.Parts[0].ToolResult.Error = "boom"
	image := sessionstore.MessagePart{Type: sessionstore.PartTypeImage}
	old.Parts[0].ToolResult.Parts = append(old.Parts[0].ToolResult.Parts, image)
	msgs := []sessionstore.Message{
		msgText(1, "user", strings.Repeat("y", 8000)), old,
		bigToolResult(3, "B", 900), bigToolResult(4, "C", 8000),
	}
	out := MicroCompact(msgs, ObsParams{KeepRecent: 1, MinChars: 1000, Note: true})

	tr := out[1].Parts[0].ToolResult
	if tr.ToolCallID != "A" || tr.Error != "boom" {
		t.Errorf("the call id and the error must stay, got %q %q", tr.ToolCallID, tr.Error)
	}
	if len(tr.Parts) != 2 || tr.Parts[1].Type != sessionstore.PartTypeImage {
		t.Fatalf("the image must stay, got %+v", tr.Parts)
	}
	for _, text := range []string{out[1].Content, tr.Parts[0].Text} {
		if !strings.HasPrefix(text, oldResultMark) || !strings.Contains(text, "8000 characters") || strings.Contains(text, "xxx") || strings.Contains(text, "\n") {
			t.Errorf("want one line that says what was removed, got %q", text)
		}
	}
	for _, i := range []int{0, 2, 3} {
		if out[i].Content != msgs[i].Content {
			t.Errorf("message %d (dialogue, short or recent) must stay whole", i)
		}
	}
	if isElidedRef(msgs[1].Content) || isElidedRef(msgs[1].Parts[0].ToolResult.Parts[0].Text) {
		t.Error("the durable message was changed")
	}
}

func TestObsParamsOf(t *testing.T) {
	if got := ObsParamsOf(nil); got != ResolveObsParams(ObsParams{}) || got.Note {
		t.Errorf("no config must give the defaults, got %+v", got)
	}
	got := ObsParamsOf(&schema.ContextConfig{ObsKeepRecent: 8, ObsMinChars: 1000, ObsHeadChars: 5, ObsTailChars: 6, ObsClearBatch: 16, ObsOldResults: schema.ObsOldResultsNote})
	if want := (ObsParams{KeepRecent: 8, MinChars: 1000, HeadChars: 5, TailChars: 6, ClearBatch: 16, Note: true}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// A provider reads a prompt from its cache up to the first change, so shortening an old result in the middle of a task
// bills everything after it again. After a long pause the cache is gone, and shortening costs nothing.
func TestMicroCompact_WithAnIdleGapNothingChangesDuringATask(t *testing.T) {
	p := ObsParamsOf(&schema.ContextConfig{ObsKeepRecent: 2, ObsMinChars: 100, ObsHeadChars: 20, ObsTailChars: 10, ObsIdleMinutes: 60})
	clock := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	var msgs []sessionstore.Message
	add := func(m sessionstore.Message, after time.Duration) {
		clock = clock.Add(after)
		m.TsUnixNano = clock.UnixNano()
		msgs = append(msgs, m)
	}
	// The summary of a compaction carries no time: it is not the start of a pause.
	msgs = append(msgs, msgText(0, "system", "summary"))
	shortened := func() string {
		var ids []string
		for _, m := range MicroCompact(msgs, p) {
			if isToolResultMessage(m) && isElidedRef(m.Content) {
				ids = append(ids, m.ToolCallIDs[0])
			}
		}
		return strings.Join(ids, " ")
	}
	for i := range 40 {
		add(bigToolResult(uint64(i+1), fmt.Sprintf("a%d", i), 500), time.Minute)
		if got := shortened(); got != "" {
			t.Fatalf("result %d: %q were shortened during the task", i, got)
		}
	}
	add(msgText(100, "user", "I am back"), 59*time.Minute)
	if got := shortened(); got != "" {
		t.Fatalf("%q were shortened while the cache still holds", got)
	}
	add(msgText(101, "user", "good morning"), 2*time.Hour)
	want := shortened()
	if n := len(strings.Fields(want)); n != 38 {
		t.Fatalf("%d results shortened after the pause, want 38: all but the 2 most recent", n)
	}
	for i := range 20 {
		add(bigToolResult(uint64(i+200), fmt.Sprintf("b%d", i), 500), time.Minute)
		if got := shortened(); got != want {
			t.Fatalf("the shortened results changed during the next task: %q", got)
		}
	}
}
