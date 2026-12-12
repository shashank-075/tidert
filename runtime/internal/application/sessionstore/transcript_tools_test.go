package sessionstore

import (
	"context"
	"testing"
	"time"
)

func TestTranscript_ToolResultsSurviveContextCompactionThenLogRotation(t *testing.T) {
	paths := NewPaths(t.TempDir())
	sid := "sess-tools"
	events := setupSession(t, paths, sid, 20)
	cut := Event{Seq: 21, Type: EventContextCompacted, TsUnixNano: time.Now().UnixNano(), SessionID: sid,
		CtxCompact: &ContextCompactPayload{CutoffSeq: 12, Strategy: "summarize", Summary: "recap"}}
	writeEventsTo(t, paths.EventsFile(sid), []Event{cut})
	events = append(events, cut)
	state := buildStateFromEvents(events)

	c := NewCompactor(CompactorConfig{Paths: paths, MaxConcurrent: 1})
	if _, err := c.Compact(context.Background(), state, CompactOptions{TruncateMode: TruncateSync}); err != nil {
		t.Fatalf("compact: %v", err)
	}
	full, err := ReadTranscript(paths, sid)
	if err != nil {
		t.Fatalf("transcript: %v", err)
	}
	have := map[uint64]string{}
	for _, m := range full {
		have[m.Seq] = m.Role
	}
	for _, seq := range []uint64{4, 8, 12, 16, 20} {
		if have[seq] != "tool" {
			t.Errorf("tool result at seq %d is gone from the history after rotation (have role %q)", seq, have[seq])
		}
	}
	for _, seq := range []uint64{1, 3, 5} {
		if have[seq] == "" {
			t.Errorf("message at seq %d is gone", seq)
		}
	}
}
