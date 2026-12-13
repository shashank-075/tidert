package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/replay"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const v1ReplaySuffix = "/replay"

func (d *Daemon) v1ReplayOff(w http.ResponseWriter, r *http.Request) bool {
	if d.replays != nil {
		return false
	}
	v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "replay_off", Message: "replays are off on this runtime; set replay.enabled (TIDE_REPLAY__ENABLED=true)"})
	return true
}

// v1LoadReplay makes a conversation a replay: its tools answer from the tool
// results of the original conversation, sent as the original's session events,
// one JSON object per line. Only tool_result events are kept.
func (d *Daemon) v1LoadReplay(w http.ResponseWriter, r *http.Request) {
	if d.v1ReplayOff(w, r) {
		return
	}
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	live := r.URL.Query().Get("mode") == "live"
	if mode := r.URL.Query().Get("mode"); mode != "" && mode != "live" && mode != "recorded" {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "mode is live or recorded"})
		return
	}
	if live && !d.cfg.Replay.Live {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "live_replay_off", Message: "this runtime does not run replayed tools for real; set replay.live (TIDE_REPLAY__LIVE=true) on a runtime whose tools reach test systems only"})
		return
	}
	if r.Body == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "send the original conversation's events, one JSON object per line"})
		return
	}
	if limit := d.cfg.Replay.MaxBytes; limit > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	var events []sessionstore.Event
	rd := bufio.NewReaderSize(r.Body, 64<<10)
	line := 0
	var readErr error
	for readErr == nil {
		var raw []byte
		raw, readErr = rd.ReadBytes('\n')
		line++
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || !bytes.Contains(raw[:min(len(raw), 200)], []byte(`"tool_result"`)) {
			continue
		}
		var ev sessionstore.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "line " + strconv.Itoa(line) + " is not a session event"})
			return
		}
		events = append(events, ev)
	}
	if err := readErr; err != nil && !errors.Is(err, io.EOF) {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "the recording is larger than replay.max_bytes"})
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "could not read the recording: " + err.Error()})
		return
	}
	load := d.replays.Load
	if live {
		load = d.replays.LoadLive
	}
	sum, err := load(sid, events)
	if errors.Is(err, replay.ErrEmpty) {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "empty_recording", Message: "the events hold no finished tool call to answer from"})
		return
	}
	mode := "recorded"
	if live {
		mode = "live"
	}
	v1OK(w, http.StatusOK, map[string]any{"conversation": chi.URLParam(r, "conversation"), "mode": mode, "tool_calls": sum.ToolCalls, "tools": sum.Tools, "errored": sum.Errored})
}

// v1ReplayStatus says how the replayed calls found their answers so far.
func (d *Daemon) v1ReplayStatus(w http.ResponseWriter, r *http.Request) {
	if d.v1ReplayOff(w, r) {
		return
	}
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	m, found := d.replays.Matches(sid)
	if !found {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "not_a_replay", Message: "this conversation is not a replay"})
		return
	}
	calls, _ := d.replays.Comparisons(sid)
	verdicts := map[string]int{}
	for _, c := range calls {
		verdicts[c.Verdict]++
	}
	mode := "recorded"
	if d.replays.Live(sid) {
		mode = "live"
	}
	v1OK(w, http.StatusOK, map[string]any{"mode": mode, "matches": m, "verdicts": verdicts, "calls": calls})
}

// v1EndReplay forgets a conversation's recording.
func (d *Daemon) v1EndReplay(w http.ResponseWriter, r *http.Request) {
	if d.v1ReplayOff(w, r) {
		return
	}
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	d.replays.Drop(sid)
	w.WriteHeader(http.StatusNoContent)
}
