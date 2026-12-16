package runtime

import (
	"context"
	"strings"

	"log/slog"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type SystemDirectiveSource string

const (
	DirectiveModeSwitch       SystemDirectiveSource = "mode_switch"
	DirectiveHookInject       SystemDirectiveSource = "hook_inject_message"
	DirectiveBackgroundNotify SystemDirectiveSource = "background_notification"
	DirectiveCronReminder     SystemDirectiveSource = "cron_reminder"
	DirectiveCompactionRecap  SystemDirectiveSource = "compaction_summary"
	DirectiveSkillUse         SystemDirectiveSource = "skill_use"
	DirectiveTemplate         SystemDirectiveSource = "template"
	DirectiveOther            SystemDirectiveSource = "other"
)

type SkillLoader interface {
	Load(ctx context.Context, appID, userID, command string) (SkillContent, error)
}

func (e *Engine) injectSkillDirective(ctx context.Context, in TurnInput, correlationID string, snap *sessionstore.SessionSnapshot) {
	if in.Skill == "" || e.SkillLoader == nil {
		return
	}
	sk, err := e.SkillLoader.Load(ctx, in.AppID, in.UserID, in.Skill)
	if err != nil {
		e.Logger.Warn("runtime: use_skill load failed",
			slog.String("skill", in.Skill), slog.String("err", err.Error()))
		return
	}
	if strings.TrimSpace(sk.Content) == "" {
		return
	}
	if e.LocalizeNames != nil && in.SessionID != "" {
		sk.Content = e.LocalizeNames(in.SessionID, sk.Content)
	}
	// Tell the agent where this skill's own files live (scripts, templates,
	// assets). The workdir holds the document being edited, NOT the skill files,
	// so any `scripts/…` or `templates/…` the instructions mention must be run by
	// their ABSOLUTE path under this directory.
	loc := ""
	if strings.TrimSpace(sk.Dir) != "" {
		loc = "This skill's files (scripts, templates, assets) are at: " + sk.Dir +
			"\nReference them by that absolute path — e.g. `python \"" + sk.Dir +
			"/scripts/office/validate.py\" document.docx`. Your working directory is the " +
			"document's folder, not this one.\n\n"
	}
	body := "Skill " + sk.Command + " — follow these instructions:\n\n" + loc + sk.Content +
		"\n\nFollow these instructions to complete the task."
	content := wrapRuntimeDirective("skill", "high", body)
	e.injectSystemDirective(ctx, in, correlationID, content, DirectiveSkillUse,
		map[string]any{"command": sk.Command, "description": sk.Description}, nil)
	if st, err := e.Sessions.State(in.SessionID); err == nil && st != nil {
		*snap = st.Snapshot()
	}
}

func wrapRuntimeDirective(typ, severity, body string) string {
	if strings.Contains(body, "<tide-directive") {
		return body
	}
	return "<tide-directive type=\"" + typ + "\" severity=\"" + severity + "\">\n<task>" +
		body + "</task>\n</tide-directive>"
}

func (e *Engine) injectSystemDirective(
	ctx context.Context,
	in TurnInput,
	correlationID, content string,
	source SystemDirectiveSource,
	metadata map[string]any,
	msgs *[]llm.ChatMessage,
) uint64 {
	if content == "" {
		return 0
	}
	extra := map[string]any{"source": string(source), "position": "append"}
	for k, v := range metadata {
		extra[k] = v
	}
	ev := sessionstore.Event{
		Type:          sessionstore.EventSystemMessage,
		SessionID:     in.SessionID,
		AppID:         in.AppID,
		UserID:        in.UserID,
		CorrelationID: correlationID,
		Message: &sessionstore.MessagePayload{
			Role:    "system",
			Content: content,
			Extra:   extra,
		},
	}
	seq, err := e.Sessions.AppendDurable(ctx, ev)
	if err != nil {
		e.Logger.Warn("runtime: system directive append failed",
			slog.String("source", string(source)),
			slog.String("err", err.Error()))
		return 0
	}
	if msgs != nil {
		*msgs = append(*msgs, llm.ChatMessage{Role: "system", Content: content})
	}
	return seq
}
