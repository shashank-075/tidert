package recall

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type fakeSource map[string][]sessionstore.Message

func (f fakeSource) Transcript(sid string) ([]sessionstore.Message, error) { return f[sid], nil }

func textMsg(seq uint64, role, text string) sessionstore.Message {
	return sessionstore.Message{Seq: seq, Role: role, Content: text, TsUnixNano: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC).UnixNano() + int64(seq),
		Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: text}}}
}

func userEvent(sid string, seq uint64, text string) sessionstore.Event {
	return sessionstore.Event{Seq: seq, Type: sessionstore.EventUserMessage, SessionID: sid, TsUnixNano: time.Now().UnixNano(),
		Message: &sessionstore.MessagePayload{Role: "user", Content: text}}
}

func TestMemory_BuiltFromTheLogThenKeptUpToDate(t *testing.T) {
	src := fakeSource{"s": {
		textMsg(1, "user", "Our packaging supplier is Halden Paper, contract CT-2290."),
		textMsg(2, "assistant", "Noted."),
		{Seq: 3, Role: "tool", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{
			ToolCallID: "c1", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "Invoice INV-4471: 12,480 EUR due 2027-01-15"}}}}}},
		textMsg(4, "system", "recap that must not be indexed"),
	}}
	m := NewMemory(src, DefaultSettings())
	m.Observe(userEvent("s", 5, "ignored before warm"))
	m.Warm("s")
	if r, _ := m.Search("s", "packaging supplier contract", 3); len(r) == 0 || r[0].Seq != 1 {
		t.Fatalf("first-day fact not found first: %+v", r)
	}
	if r, _ := m.Search("s", "INV-4471", 3); len(r) == 0 || r[0].Seq != 3 || !strings.Contains(r[0].Text, "12,480 EUR") {
		t.Fatalf("tool result not found: %+v", r)
	}
	if r, _ := m.Search("s", "recap", 3); len(r) != 0 {
		t.Fatalf("a system message was indexed: %+v", r)
	}
	m.Observe(userEvent("s", 6, "The meeting moved to Thursday in Lyon."))
	if r, _ := m.Search("s", "meeting Lyon", 3); len(r) == 0 || r[0].Seq != 6 {
		t.Fatalf("a new message was not indexed: %+v", r)
	}
	m.Observe(userEvent("s", 6, "duplicate"))
	if n, upTo, _ := m.Stats("s"); upTo != 6 || n != 4 {
		t.Fatalf("units %d up to %d, want 4 up to 6", n, upTo)
	}
}

func TestMemory_EventsArrivingDuringTheBuildAreKept(t *testing.T) {
	src := fakeSource{"s": {textMsg(1, "user", "alpha")}}
	m := NewMemory(src, DefaultSettings())
	sm := m.session("s", true)
	sm.building = true
	m.Observe(userEvent("s", 2, "bravo charlie"))
	sm.building = false
	m.Warm("s")
	if r, _ := m.Search("s", "charlie", 1); len(r) != 1 || r[0].Seq != 2 {
		t.Fatalf("event observed during the build was lost: %+v", r)
	}
}

func TestMemory_ALongToolResultIsSplitIntoPassages(t *testing.T) {
	long := strings.Repeat("Row of the quarterly export with nothing special. ", 200) + "The anomaly is in row 4471."
	src := fakeSource{"s": {textMsg(1, "user", long)}}
	m := NewMemory(src, Settings{PassageBytes: 800})
	m.Warm("s")
	r, _ := m.Search("s", "anomaly row", 1)
	if len(r) != 1 || !strings.Contains(r[0].Text, "4471") || len(r[0].Text) > 900 {
		t.Fatalf("want the one passage holding the anomaly, got %d bytes", len(r[0].Text))
	}
}

func TestMemory_LeastRecentlyUsedSessionsAreDroppedAndRebuiltOnDemand(t *testing.T) {
	src := fakeSource{}
	for i := 0; i < 5; i++ {
		src[fmt.Sprint(i)] = []sessionstore.Message{textMsg(1, "user", fmt.Sprintf("session %d secret word kiwi%d", i, i))}
	}
	m := NewMemory(src, Settings{MaxSessions: 2})
	for i := 0; i < 5; i++ {
		m.Warm(fmt.Sprint(i))
	}
	if _, ready := m.Search("0", "kiwi0", 1); ready {
		t.Fatal("session 0 should have been dropped")
	}
	m.Warm("0")
	if r, ready := m.Search("0", "kiwi0", 1); !ready || len(r) != 1 {
		t.Fatal("a dropped session is rebuilt from the log")
	}
}

func BenchmarkMemory_Search100kPassages(b *testing.B) {
	var msgs []sessionstore.Message
	words := strings.Fields("invoice supplier meeting contract delivery budget report client order payment schedule team project review deadline")
	for i := 0; i < 100_000; i++ {
		msgs = append(msgs, textMsg(uint64(i+1), "user", fmt.Sprintf("%s %s %s number %d for %s", words[i%len(words)], words[(i*7)%len(words)], words[(i*13)%len(words)], i, words[(i*3)%len(words)])))
	}
	m := NewMemory(fakeSource{"s": msgs}, DefaultSettings())
	start := time.Now()
	m.Warm("s")
	b.ReportMetric(float64(time.Since(start).Milliseconds()), "build-ms")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Search("s", "supplier contract number 4471", 10)
	}
}
