package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/kb"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/voice"
	"github.com/tidert/tidert/runtime/internal/application/voice/busbrain"
	"github.com/tidert/tidert/runtime/internal/application/voice/enginebrain"
	"github.com/tidert/tidert/runtime/internal/application/voice/llmaudio"
	"github.com/tidert/tidert/runtime/internal/application/voice/realtime"
	wstransport "github.com/tidert/tidert/runtime/internal/application/voice/transport/ws"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

const voiceSystemContext = "You are on a live voice call. Reply in one or two short, spoken sentences. No markdown, no lists, no emojis. Answer straight away from what you already know; call a tool only when you need information you do not have, and do not announce it."

func (d *Daemon) voiceAudioWS(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	d.serveVoiceAudio(w, r, appID, sid, userIDOf(r.Context()), d.resolveGatewayJWT(r))
}

func (d *Daemon) serveVoiceAudio(w http.ResponseWriter, r *http.Request, appID, sid, uid, jwt string) {
	orch, opts, err := d.prepareVoiceCall(r, appID, sid, uid, jwt)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "realtime_unavailable", err.Error())
		return
	}
	wstransport.Handler(func(ctx context.Context, call voice.Call) {
		_ = orch.Handle(ctx, call, opts)
	}).ServeHTTP(w, r)
}

func (d *Daemon) prepareVoiceCall(r *http.Request, appID, sid, uid, jwt string) (*voice.Orchestrator, voice.SessionOpts, error) {
	q := r.URL.Query()
	callRate := atoiOr(q.Get("rate"), 8000)

	if q.Get("engine") == "realtime" {
		return d.prepareRealtimeCall(r, appID, sid, uid, jwt, callRate)
	}

	route := llmaudio.Route{UserJWT: jwt, AppID: appID, SessionID: sid, UserID: uid}
	stt := llmaudio.NewSTT(d.llmClient, llmaudio.STTConfig{
		Model:      q.Get("stt_model"),
		Language:   q.Get("language"),
		SampleRate: callRate,
		Route:      route,
	})
	tts := llmaudio.NewTTS(d.llmClient, llmaudio.TTSConfig{
		Model:      q.Get("tts_model"),
		Voice:      q.Get("tts_voice"),
		Language:   q.Get("language"),
		SampleRate: 24000,
		TargetRate: callRate,
		Route:      route,
	})

	deps := busbrain.Deps{
		AppendUserMessage: func(ctx context.Context, text string) error {
			_, err := d.sessionStore.AppendDurable(ctx, sessionstore.Event{
				Type:      sessionstore.EventUserMessage,
				SessionID: sid,
				AppID:     appID,
				UserID:    uid,
				Message:   &sessionstore.MessagePayload{Role: "user", Content: text},
			})
			return err
		},
		Subscribe: func(cb func(sessionstore.Event)) (func(), error) {
			sub, err := d.sessionStore.Subscribe(sid, cb)
			if err != nil {
				return nil, err
			}
			return sub.Cancel, nil
		},
		Trigger: func() {
			d.sessionRunner.WakeTurn(harness.TurnInput{AppID: appID, SessionID: sid, UserID: uid, UserJWT: jwt})
		},
		Abort: func() { d.sessionRunner.Abort(sid) },
	}

	runner := enginebrain.New(busbrain.New(deps))
	engine := voice.NewPipelineEngine(stt, tts, runner)
	orch := voice.NewOrchestrator(engine)
	opts := voice.SessionOpts{SampleRate: callRate, Context: voiceSystemContext, Opening: q.Get("opening")}
	opts.Recorder, opts.OnRecorded = d.callRecorder(sid, d.appVoice(r.Context(), appID), callRate)
	return orch, opts, nil
}

func (d *Daemon) prepareRealtimeCall(r *http.Request, appID, sid, uid, jwt string, callRate int) (*voice.Orchestrator, voice.SessionOpts, error) {
	q := r.URL.Query()
	app := d.appVoice(r.Context(), appID)
	if app == nil {
		app = &schema.VoiceBlock{}
	}
	closing, notices := liveCallTexts(app)
	b := realtimeBinding{
		AppID:         appID,
		SessionID:     sid,
		UserID:        uid,
		UserJWT:       jwt,
		Agent:         q.Get("agent"),
		Model:         firstNonEmptyStr(q.Get("realtime_model"), app.RealtimeModel),
		TTSVoice:      firstNonEmptyStr(q.Get("tts_voice"), app.Voice),
		Turns:         firstNonEmptyStr(q.Get("turn_detection"), app.TurnDetection),
		Eagerness:     firstNonEmptyStr(q.Get("eagerness"), app.Eagerness),
		SilenceMs:     atoiOr(q.Get("silence_ms"), app.SilenceMs),
		Transcribe:    firstNonEmptyStr(q.Get("transcription_model"), app.Transcription),
		Language:      firstNonEmptyStr(q.Get("language"), app.Language),
		Hint:          app.TranscriptionHint,
		Noise:         firstNonEmptyStr(app.NoiseReduction, q.Get("noise_reduction")),
		HangUp:        app.HangsUp(),
		Timing:        realtime.ToolTiming{HoldPhrase: app.HoldMessage, WaitAtMost: time.Duration(app.ToolWaitSeconds) * time.Second},
		Closing:       closing,
		ContextTokens: app.ContextLimit(),
	}
	orch, instructions, err := d.buildRealtimeOrchestrator(r.Context(), b)
	if err != nil {
		return nil, voice.SessionOpts{}, err
	}
	var history []voice.Turn
	if st, err := d.sessionStore.State(sid); err == nil && st != nil {
		st.RLock()
		extra := st.ContextExtra
		history = callHistory(st.Messages, q.Get("opening"), app.HistoryLimit())
		st.RUnlock()
		if brief, ok := d.channelBriefingForSession(sid); ok {
			extra = brief
		}
		if strings.TrimSpace(extra) != "" {
			instructions = extra + "\n\n" + instructions
		}
	}
	slog.Info("voice realtime: starting", "app", appID, "session", sid)
	if len(history) > 0 {
		instructions += "\n\n" + resumedCallNote + "\n" + historyTranscript(history)
		slog.Info("voice realtime: resuming conversation", "session", sid, "messages", len(history))
	}
	if eng, ok := d.engine.(harness.BusinessVarExpander); ok {
		instructions = eng.ExpandBusinessVars(sid, instructions)
	}
	opts := voice.SessionOpts{SampleRate: callRate, Context: instructions, Opening: q.Get("opening"), Personal: q.Get("greeting") == "personal", Notices: notices}
	opts.Recorder, opts.OnRecorded = d.callRecorder(sid, app, callRate)
	if app.OpeningCached() && q.Get("opening_cache") != "0" {
		opts.OpeningKey = voice.OpeningKey("realtime", b.Model, b.TTSVoice, strconv.Itoa(callRate), opts.Opening)
	}
	return orch, opts, nil
}

type realtimeBinding struct {
	AppID         string
	SessionID     string
	UserID        string
	UserJWT       string
	Agent         string
	Model         string
	TTSVoice      string
	Turns         string
	Eagerness     string
	SilenceMs     int
	Transcribe    string
	Language      string
	Hint          string
	Noise         string
	HangUp        bool
	Timing        realtime.ToolTiming
	Closing       string
	ContextTokens int
}

func (d *Daemon) buildRealtimeOrchestrator(ctx context.Context, b realtimeBinding) (*voice.Orchestrator, string, error) {
	eng, ok := d.engine.(harness.RealtimeToolHost)
	if !ok {
		return nil, "", errors.New("realtime voice requires the runtime engine")
	}
	gatewayBase := strings.TrimRight(d.cfg.Workers.LLM.GatewayURL, "/")
	if gatewayBase == "" {
		return nil, "", errors.New("no gateway url configured for realtime voice")
	}
	sysPrompt, tools, err := eng.VoiceContextFor(ctx, b.AppID, b.Agent, b.UserID, b.SessionID)
	if err != nil {
		return nil, "", err
	}
	tools = d.callTools(ctx, b.UserID, b.AppID, tools, d.declaredCallTools(ctx, b.AppID, b.Agent))
	rtTools := realtime.ToolsFunc{
		SpecsFn: func() []realtime.ToolSpec { return toRealtimeSpecs(tools) },
		ExecuteFn: func(ctx context.Context, callID, name, argsJSON string) (string, error) {
			args := map[string]any{}
			if strings.TrimSpace(argsJSON) != "" {
				_ = json.Unmarshal([]byte(argsJSON), &args)
			}
			turnID := realtime.TurnIDFrom(ctx)
			d.persistCallTool(b, turnID, sessionstore.EventToolCall, &sessionstore.ToolPayload{CallID: callID, Name: name, Arguments: args, Status: "pending"})
			started := time.Now()
			out := eng.ExecuteToolGated(ctx, harness.ToolInvocation{
				CallID:    callID,
				Name:      name,
				Args:      args,
				AppID:     b.AppID,
				SessionID: b.SessionID,
				UserID:    b.UserID,
				UserJWT:   b.UserJWT,
			})
			d.persistCallTool(b, turnID, sessionstore.EventToolResult, &sessionstore.ToolPayload{
				CallID: callID, Name: name, Arguments: args, Status: out.Status, Parts: out.Parts, Error: out.Error,
				DurationMs: time.Since(started).Milliseconds(),
			})
			return outcomeJSON(out), nil
		},
	}
	dial := func(ctx context.Context, _ voice.SessionOpts) (realtime.Conn, error) {
		conn, derr := realtime.DialGateway(ctx, gatewayBase, b.UserJWT, b.Model)
		if derr != nil {
			slog.Warn("voice realtime: dial gateway failed", "err", derr.Error(), "gateway", gatewayBase, "model", b.Model)
		}
		return conn, derr
	}
	rtEngine := realtime.New(dial, rtTools, b.Model, b.TTSVoice)
	rtEngine.SetTranscriptSink(d.realtimeTranscriptSink(b.AppID, b.SessionID, b.UserID))
	rtEngine.SetTurnSink(d.realtimeTurnSink(b.AppID, b.SessionID, b.UserID, b.Agent))
	rtEngine.SetTurnDetection(b.Turns, realtime.Turns{Eagerness: b.Eagerness, SilenceMs: b.SilenceMs})
	rtEngine.SetTranscriptionModel(b.Transcribe)
	rtEngine.SetHearing(realtime.Hearing{Language: b.Language, Hint: b.Hint, NoiseReduction: b.Noise, ContextTokens: b.ContextTokens})
	rtEngine.SetToolTiming(b.Timing)
	rtEngine.SetClosingMessage(b.Closing)
	if b.HangUp {
		rtEngine.AllowHangUp()
	}

	instructions := sysPrompt
	if instructions == "" {
		instructions = voiceSystemContext
	} else {
		instructions += "\n\n" + voiceSystemContext
	}
	slog.Info("voice realtime: built orchestrator", "app", b.AppID, "session", b.SessionID, "model", b.Model, "tools", len(tools))
	orch := voice.NewOrchestrator(rtEngine)
	orch.Openings = d.voiceOpenings()
	return orch, instructions, nil
}

func (d *Daemon) lastMessageIs(sid, role, text string) bool {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	if n := len(st.Messages); n > 0 {
		last := st.Messages[n-1]
		return last.Role == role && strings.TrimSpace(last.Content) == strings.TrimSpace(text)
	}
	return false
}

func (d *Daemon) hasMessageFrom(sid, role string) bool {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for _, m := range st.Messages {
		if m.Role == role {
			return true
		}
	}
	return false
}

const callTitleRunes = 60

func (d *Daemon) titleCallAfter(ctx context.Context, appID, sid, uid, firstWords string) {
	title := []rune(strings.TrimSpace(firstWords))
	if len(title) == 0 {
		return
	}
	if len(title) > callTitleRunes {
		title = append(title[:callTitleRunes-1], '…')
	}
	if st, err := d.sessionStore.State(sid); err == nil && st != nil {
		st.RLock()
		current := st.Title
		st.RUnlock()
		if strings.HasPrefix(current, "+") {
			title = []rune(current + " · " + string(title))
		}
	}
	if _, err := d.sessionStore.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventSessionRenamed, SessionID: sid, AppID: appID, UserID: uid,
		Meta: &sessionstore.MetaPayload{Title: string(title)},
	}); err != nil {
		slog.Warn("voice realtime: title call failed", "err", err.Error())
		return
	}
	_ = d.sessionStore.SyncMetaToDisk(sid)
}

func (d *Daemon) realtimeTranscriptSink(appID, sid, uid string) func(role, text string) {
	return func(role, text string) {
		evType, msgRole := sessionstore.EventAssistantMessage, "assistant"
		if role == "user" {
			evType, msgRole = sessionstore.EventUserMessage, "user"
		}
		if msgRole == "assistant" && d.lastMessageIs(sid, msgRole, text) {
			return
		}
		firstWords := msgRole == "user" && !d.hasMessageFrom(sid, "user")
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, perr := d.sessionStore.AppendDurable(pctx, sessionstore.Event{
			Type:      evType,
			SessionID: sid,
			AppID:     appID,
			UserID:    uid,
			Message:   &sessionstore.MessagePayload{Role: msgRole, Content: text},
		}); perr != nil {
			slog.Warn("voice realtime: persist transcript failed", "role", role, "err", perr.Error())
			return
		}
		if firstWords {
			d.titleCallAfter(pctx, appID, sid, uid, text)
		}
	}
}

const callHistoryChars = 24000

const resumedCallNote = "# Conversation so far\nThis call continues an earlier conversation with the same person. Below is what was said on the previous calls, oldest first. You remember all of it: when the caller refers to it, answer from it directly, and never say you have no record of it."

func historyTranscript(turns []voice.Turn) string {
	var b strings.Builder
	for _, t := range turns {
		who := "Caller"
		if t.Role == "assistant" {
			who = "You"
		}
		b.WriteString(who + ": " + t.Text + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func callHistory(msgs []sessionstore.Message, opening string, limit int) []voice.Turn {
	if limit <= 0 {
		return nil
	}
	turns := make([]voice.Turn, 0, len(msgs))
	for _, m := range msgs {
		text := strings.TrimSpace(m.Content)
		if text == "" || (m.Role != "user" && m.Role != "assistant") {
			continue
		}
		turns = append(turns, voice.Turn{Role: m.Role, Text: text})
	}
	if n := len(turns); n > 0 && opening != "" && turns[n-1].Role == "assistant" && turns[n-1].Text == strings.TrimSpace(opening) {
		turns = turns[:n-1]
	}
	if len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	size := 0
	for i := len(turns) - 1; i >= 0; i-- {
		size += len(turns[i].Text)
		if size > callHistoryChars {
			return turns[i+1:]
		}
	}
	return turns
}

var offCallTools = map[string]bool{"context_builder__reply": true, "context_builder__attach_file": true}

func (d *Daemon) declaredCallTools(ctx context.Context, appID, agentID string) map[string][]string {
	if d.appMgr == nil {
		return nil
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || len(def.Agents) == 0 {
		return nil
	}
	if agentID == "" && def.Runtime != nil {
		agentID = def.Runtime.EntryAgent
	}
	agent := &def.Agents[0]
	for i := range def.Agents {
		if def.Agents[i].ID == agentID {
			agent = &def.Agents[i]
		}
	}
	if len(agent.Modules) == 0 {
		return nil
	}
	declared := make(map[string][]string, len(agent.Modules))
	for _, m := range agent.Modules {
		declared[m.ID] = m.Tools
	}
	return declared
}

func toolIsDeclared(declared map[string][]string, name string) bool {
	module, action, ok := strings.Cut(name, "__")
	if !ok {
		for m := range declared {
			if rest, found := strings.CutPrefix(name, m+"_"); found && rest != "" {
				module, action, ok = m, rest, true
				break
			}
		}
		if !ok {
			return false
		}
	}
	actions, listed := declared[module]
	if !listed {
		return false
	}
	if len(actions) == 0 {
		return true
	}
	for _, a := range actions {
		if a == "*" || a == action || strings.ReplaceAll(a, ".", "_") == action {
			return true
		}
	}
	return false
}

func (d *Daemon) callTools(ctx context.Context, uid, appID string, tools []llm.ToolSpec, declared map[string][]string) []llm.ToolSpec {
	hasKnowledge := false
	if d.gdb != nil {
		if ids, err := kb.New(d.gdb).GrantedKBs(ctx, uid, appID); err == nil {
			hasKnowledge = len(ids) > 0
		}
	}
	out := make([]llm.ToolSpec, 0, len(tools))
	for _, t := range tools {
		name := strings.ReplaceAll(t.Name, ".", "__")
		if offCallTools[name] || (name == "knowledge__search" && !hasKnowledge) {
			continue
		}
		if declared != nil && name != "knowledge__search" && !toolIsDeclared(declared, name) {
			continue
		}
		out = append(out, t)
	}
	names := make([]string, len(out))
	for i, t := range out {
		names[i] = t.Name
	}
	slog.Info("voice realtime: tools offered on the call", "app", appID, "tools", names)
	return out
}

func (d *Daemon) realtimeTurnSink(appID, sid, uid, agent string) func(turnID string, ended bool, status string) {
	return func(turnID string, ended bool, status string) {
		ev := sessionstore.Event{
			Type:          sessionstore.EventTurnStarted,
			SessionID:     sid,
			AppID:         appID,
			UserID:        uid,
			CorrelationID: turnID,
			Turn:          &sessionstore.TurnPayload{TurnID: turnID, AgentID: agent},
		}
		if ended {
			ev.Type = sessionstore.EventTurnEnded
			ev.Turn.Phase, ev.Turn.Status = status, status
		}
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := d.sessionStore.AppendDurable(pctx, ev); err != nil {
			slog.Warn("voice realtime: persist turn failed", "ended", ended, "err", err.Error())
		}
	}
}

func (d *Daemon) persistCallTool(b realtimeBinding, turnID string, kind sessionstore.EventType, tp *sessionstore.ToolPayload) {
	pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := d.sessionStore.AppendDurable(pctx, sessionstore.Event{
		Type: kind, SessionID: b.SessionID, AppID: b.AppID, UserID: b.UserID, CorrelationID: turnID, Tool: tp,
	}); err != nil {
		slog.Warn("voice realtime: persist tool event failed", "tool", tp.Name, "err", err.Error())
	}
}

func toRealtimeSpecs(tools []llm.ToolSpec) []realtime.ToolSpec {
	out := make([]realtime.ToolSpec, 0, len(tools))
	for _, t := range tools {
		out = append(out, realtime.ToolSpec{Name: t.Name, Description: t.Description, Parameters: t.Parameters})
	}
	return out
}

func outcomeJSON(o harness.ToolOutcome) string {
	var text strings.Builder
	for _, p := range o.Parts {
		text.WriteString(p.Text)
	}
	m := map[string]any{"status": o.Status}
	if t := text.String(); t != "" {
		m["result"] = t
	}
	if o.Error != "" {
		m["error"] = o.Error
	}
	b, err := json.Marshal(m)
	if err != nil {
		return `{"status":"errored","error":"result serialization failed"}`
	}
	return string(b)
}

var (
	voiceOpeningsOnce sync.Once
	voiceOpeningsMem  *voice.OpeningCache
)

func (d *Daemon) voiceOpenings() *voice.OpeningCache {
	voiceOpeningsOnce.Do(func() {
		dir := ""
		if d.cfg != nil && d.cfg.Apps.Root != "" {
			dir = filepath.Join(filepath.Dir(d.cfg.Apps.Root), "cache", "voice-openings")
		}
		voiceOpeningsMem = voice.NewOpeningCache(dir, 0)
	})
	return voiceOpeningsMem
}

func atoiOr(s string, def int) int {
	if v, err := strconv.Atoi(s); err == nil && v > 0 {
		return v
	}
	return def
}
