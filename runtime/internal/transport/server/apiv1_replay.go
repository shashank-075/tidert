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
	if p := v1PrincipalOf(r.Context()); p != nil && p.ClientToken {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "forbidden", Message: "replays are run by the project's server, not with a token an end user holds"})
		return true
	}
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

const v1HistoryBatch = 2000

// v1ReplayHistory gives a new conversation the history of an original up to
// one of its messages, so a replay takes the original up there instead of
// from its first message. The original's session events come one JSON object
// per line; ?before=N keeps what came before its N-th message.
func (d *Daemon) v1ReplayHistory(w http.ResponseWriter, r *http.Request) {
	if d.v1ReplayOff(w, r) {
		return
	}
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	before, err := strconv.Atoi(r.URL.Query().Get("before"))
	if err != nil || before < 2 {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "before is the number of the original's message to take up at, 2 or more"})
		return
	}
	state, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	state.RLock()
	started := false
	for i := range state.Messages {
		if state.Messages[i].Role == "user" {
			started = true
			break
		}
	}
	last, app, user := state.LastSeq, state.AppID, state.UserID
	state.RUnlock()
	if started {
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "conversation_started", Message: "a history can only be given to a conversation that has no message yet"})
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
		if raw = bytes.TrimSpace(raw); len(raw) == 0 {
			continue
		}
		var ev sessionstore.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "line " + strconv.Itoa(line) + " is not a session event"})
			return
		}
		events = append(events, ev)
	}
	if !errors.Is(readErr, io.EOF) {
		var tooBig *http.MaxBytesError
		if errors.As(readErr, &tooBig) {
			v1Fail(w, r, v1Problem{Status: http.StatusRequestEntityTooLarge, Code: "body_too_large", Message: "the recording is larger than replay.max_bytes"})
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "could not read the recording: " + readErr.Error()})
		return
	}
	history, err := sessionstore.HistoryBefore(events, before)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "too_few_messages", Message: "the recording holds fewer than " + strconv.Itoa(before) + " messages"})
		return
	}
	rebased := sessionstore.Rebase(history, sid, app, user, last+1)
	ctx, cancel := appendCtx(r.Context())
	defer cancel()
	for start := 0; start < len(rebased); start += v1HistoryBatch {
		batch := rebased[start:min(start+v1HistoryBatch, len(rebased))]
		want := batch[0].Seq
		seqs, err := d.sessionStore.AppendDurableBatch(ctx, batch)
		if err != nil {
			v1Fail(w, r, v1Problem{Status: appendErrStatus(err), Code: "append_failed", Message: "the history could not be written: " + err.Error()})
			return
		}
		if len(seqs) == 0 || seqs[0] != want {
			v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "conversation_changed", Message: "the conversation changed while its history was written; start again on a new conversation"})
			return
		}
	}
	if err := d.sessionStore.SyncMetaToDisk(sid); err != nil {
		d.logger.Warn("replay history: sync meta failed", "sid", sid, "err", err.Error())
	}
	v1OK(w, http.StatusOK, map[string]any{"conversation": chi.URLParam(r, "conversation"), "messages": before - 1, "events": len(rebased), "from_message": before})
}
