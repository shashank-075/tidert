package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func (e *Engine) RunSubAgent(ctx context.Context, spec SubAgentSpec) (AgentResult, error) {
	runID := spec.RunID
	if runID == "" {
		runID = NewAgentRunID(spec.AgentID)
	}
	subSession := subSessionID(spec.ParentSession, runID)

	res := AgentResult{RunID: runID, AgentID: spec.AgentID, Session: subSession, Status: "errored"}
	start := time.Now()

	if spec.AgentID != "" {
		_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type: sessionstore.EventSessionStarted, SessionID: subSession, AppID: spec.AppID, UserID: spec.UserID,
			Meta: &sessionstore.MetaPayload{EntryAgent: spec.AgentID},
		})
	}

	if spec.InheritContext && spec.ParentSession != "" {
		if pst, perr := e.Sessions.State(spec.ParentSession); perr == nil && pst != nil {
			if t := clampTranscript(renderParentTranscript(pst.Snapshot().Messages)); t != "" {
				_, _ = e.Sessions.AppendDurable(ctx, sessionstore.Event{
					Type: sessionstore.EventSystemMessage, SessionID: subSession, AppID: spec.AppID, UserID: spec.UserID,
					Message: &sessionstore.MessagePayload{Role: "system",
						Parts: textParts("Contexte hérité de la conversation parente :\n\n" + t),
						Extra: map[string]any{"source": "fork_seed"}},
				})
			}
		}
	}

	if spec.MemorySeed != "" {
		if _, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
			Type: sessionstore.EventSystemMessage, SessionID: subSession, AppID: spec.AppID, UserID: spec.UserID,
			Message: &sessionstore.MessagePayload{Role: "system", Parts: textParts(spec.MemorySeed)},
		}); err != nil {
			res.Error = "seed sub-session: " + err.Error()
			return res, fmt.Errorf("runtime: sub-agent %q seed: %w", runID, err)
		}
	}
	if _, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: subSession, AppID: spec.AppID, UserID: spec.UserID,
		Message: &sessionstore.MessagePayload{Role: "user", Parts: textParts(spec.Task)},
	}); err != nil {
		res.Error = "seed task: " + err.Error()
		return res, fmt.Errorf("runtime: sub-agent %q task: %w", runID, err)
	}

	turn := TurnInput{
		AppID:         spec.AppID,
		SessionID:     subSession,
		UserID:        spec.UserID,
		UserJWT:       spec.UserJWT,
		ClientContext: spec.ClientContext,
		TraceParent:   spec.TraceParent,
		AgentID:       spec.AgentID,
		AgentRunID:    runID,
		SubAgent:      true,
		SkipFlowEntry: spec.SkipFlowEntry,
	}
	_, runErr := e.Run(ctx, turn)
	for runErr == nil && ctx.Err() == nil && e.DrainMidTurnInject != nil && e.DrainMidTurnInject(ctx, subSession, spec.AppID) {
		_, runErr = e.Run(ctx, turn)
	}
	res.DurationMs = time.Since(start).Milliseconds()
	if runErr != nil {
		res.Error = runErr.Error()
		return res, runErr
	}

	st, err := e.Sessions.State(subSession)
	if err != nil || st == nil {
		res.Error = "read sub-session state"
		return res, fmt.Errorf("runtime: sub-agent %q read state: %w", runID, err)
	}
	snap := st.Snapshot()
	res.Content = lastAssistantText(snap.Messages)
	res.TokensIn = snap.TokensIn
	res.TokensOut = snap.TokensOut
	res.Status = "completed"
	return res, nil
}

func subSessionID(parent, runID string) string {
	if parent == "" {
		return "agent::" + runID
	}
	return parent + "::agent::" + runID
}

const maxForkSeedBytes = 100_000

func renderParentTranscript(msgs []sessionstore.Message) string {
	var b strings.Builder
	for i := range msgs {
		txt := strings.TrimSpace(msgs[i].Content)
		if txt == "" {
			continue
		}
		role := msgs[i].Role
		if role == "" {
			role = "assistant"
		}
		b.WriteString(role)
		b.WriteString(": ")
		b.WriteString(txt)
		b.WriteString("\n\n")
	}
	return b.String()
}

func clampTranscript(s string) string {
	if len(s) <= maxForkSeedBytes {
		return s
	}
	return "…[début de conversation tronqué]…\n\n" + s[len(s)-maxForkSeedBytes:]
}

func textParts(s string) []sessionstore.MessagePart {
	return []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: s}}
}

func lastAssistantText(msgs []sessionstore.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "assistant" {
			continue
		}
		if msgs[i].Content != "" {
			return msgs[i].Content
		}
		var b strings.Builder
		for _, p := range msgs[i].Parts {
			if p.Type == sessionstore.PartTypeText {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}
