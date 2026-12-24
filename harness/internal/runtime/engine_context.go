package runtime

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/ctxinject"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// contextSections renders the app's context: the part that stays the same through the conversation, for the system
// prompt, and the part that describes this message only (see ctxinject.Split).
func (e *Engine) contextSections(in TurnInput, agent *schema.Agent, app *appmgr.RuntimeApp, snap sessionstore.SessionSnapshot) (stable, turn string) {
	if app == nil || app.Definition == nil {
		return "", ""
	}
	var agentCtx *schema.ContextBlock
	if agent != nil {
		agentCtx = agent.Context
	}
	sections := ctxinject.Merge(app.Definition.Context, agentCtx)
	// Background apps are told the workspace conventions (report folder + outbox)
	// through the standard directive system — appended here as a context section
	// so every background app gets it without any per-app config.
	if app.Definition.Runtime != nil && app.Definition.Runtime.Mode == schema.ModeBackground {
		sections = append(sections, schema.ContextSection{Builtin: "background_workspace"})
	}
	// Attachment awareness is universal: every agent must know where the user's
	// attached files live, with no per-app context config. Injected here (deduped)
	// so it works even for apps that declare no context block. It renders nothing
	// when there are no attachments, so agents that never receive a file are
	// unaffected.
	if !hasBuiltinSection(sections, "attachments") {
		sections = append(sections, schema.ContextSection{Builtin: "attachments"})
	}
	// When the host app embedding this agent declared per-turn context (visitor,
	// page, app state), surface it — auto-appended like attachments, so every
	// embed agent gets it with no per-app config. Only when present: it renders
	// nothing (and this whole block is skipped) for every non-embed session.
	if len(in.ClientContext) > 0 && !hasBuiltinSection(sections, "client_context") {
		sections = append(sections, schema.ContextSection{Builtin: "client_context"})
	}
	// A published app's user: who they are for sure, from the server, next to
	// what the embedding site declares.
	var account map[string]any
	if e.AccountProfile != nil && strings.HasPrefix(in.UserID, "eu_") {
		if account = e.AccountProfile(in.UserID); len(account) > 0 && !hasBuiltinSection(sections, "account") {
			sections = append(sections, schema.ContextSection{Builtin: "account"})
		}
	}
	// A task-bound session gets the persistent task_context directive every turn.
	var taskCtx map[string]any
	if e.TaskContext != nil {
		if tc := e.TaskContext(snap.SessionID); len(tc) > 0 {
			taskCtx = tc
			if !hasBuiltinSection(sections, "task_context") {
				sections = append(sections, schema.ContextSection{Builtin: "task_context"})
			}
			if (tc["project_brief"] != nil || tc["project_digest"] != nil) &&
				!hasBuiltinSection(sections, "project_context") {
				sections = append(sections, schema.ContextSection{Builtin: "project_context"})
			}
		}
	}
	if len(sections) == 0 {
		return "", ""
	}
	data := ctxinject.Data{
		User: userBag(in.UserID, in.UserJWT),
		App: map[string]any{
			"id": app.Definition.App.AppID, "name": app.Definition.App.Name, "version": app.Definition.App.Version,
		},
		Session: sessionBag(snap, maxTokens(app)),
		Env:     envBag(),
		Client:  in.ClientContext,
		Account: account,
		Task:    taskCtx,
		Now:     time.Now(),
	}
	if e.UserTimezone != nil && in.UserID != "" {
		if tz := e.UserTimezone(in.UserID); tz != "" {
			if loc, err := time.LoadLocation(tz); err == nil {
				data.Now = data.Now.In(loc)
				data.User["timezone"] = tz
			}
		}
	}
	needVars := false
	for _, s := range sections {
		if mentionsBusinessVars(s.Text) || mentionsBusinessVars(s.Template) || mentionsBusinessVars(s.When) {
			needVars = true
			break
		}
	}
	if needVars {
		data.Company, data.Agent = e.businessVars(in.SessionID, agent)
	} else if agent != nil {
		data.Agent = map[string]any{"id": agent.ID, "role": agent.Role}
	}
	same, perTurn := ctxinject.Split(sections)
	return ctxinject.Render(same, data), ctxinject.Render(perTurn, data)
}

const (
	turnContextOpen  = "<turn_context>\nWhat the app and the runtime know as this message arrives. The user did not write this block: use it, never quote it or mention it.\n\n"
	turnContextClose = "\n</turn_context>"
)

func turnContextBlock(text string) string {
	if text == "" {
		return ""
	}
	return turnContextOpen + text + turnContextClose
}

// withTurnContext puts the turn's context at the head of the user's last message: a system message inside the
// conversation is refused or moved by some providers. It keeps that place for the whole turn, so every request of the
// turn reads the ones before it from the provider's cache. It is added after the middlewares ran: they check what the user
// wrote, not this block.
func withTurnContext(msgs []llm.ChatMessage, block string) []llm.ChatMessage {
	if block == "" {
		return msgs
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		if len(msgs[i].Parts) > 0 {
			msgs[i].Parts = append([]llm.ContentPart{{Type: llm.ContentTypeText, Text: block}}, msgs[i].Parts...)
		} else {
			msgs[i].Content = block + "\n\n" + msgs[i].Content
		}
		return msgs
	}
	at := 0
	for at < len(msgs) && msgs[at].Role == "system" {
		at++
	}
	out := make([]llm.ChatMessage, 0, len(msgs)+1)
	out = append(out, msgs[:at]...)
	out = append(out, llm.ChatMessage{Role: "system", Content: block})
	return append(out, msgs[at:]...)
}

func (e *Engine) businessVars(sessionID string, agent *schema.Agent) (map[string]any, map[string]any) {
	var company, who map[string]any
	if e.IdentityVars != nil && sessionID != "" {
		company, who = e.IdentityVars(sessionID)
	}
	if agent == nil && who == nil {
		return company, nil
	}
	out := map[string]any{}
	if agent != nil {
		out["id"], out["role"] = agent.ID, agent.Role
	}
	for k, v := range who {
		out[k] = v
	}
	return company, out
}

func (e *Engine) ExpandBusinessVars(sessionID, text string) string {
	return e.expandBusinessVars(sessionID, nil, text)
}

func (e *Engine) expandBusinessVars(sessionID string, agent *schema.Agent, text string) string {
	if mentionsBusinessVars(text) {
		company, who := e.businessVars(sessionID, agent)
		text = ctxinject.ExpandNamespaces(text, ctxinject.Data{Company: company, Agent: who}, "company", "agent")
	}
	if e.LocalizeNames != nil && sessionID != "" {
		text = e.LocalizeNames(sessionID, text)
	}
	return text
}

func hasBuiltinSection(sections []schema.ContextSection, builtin string) bool {
	for _, s := range sections {
		if strings.EqualFold(strings.TrimSpace(s.Builtin), builtin) {
			return true
		}
	}
	return false
}

func envBag() map[string]any {
	home, _ := os.UserHomeDir()
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = home + "/.config"
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		if goruntime.GOOS == "windows" {
			shell = "powershell"
		} else {
			shell = "bash"
		}
	}
	return map[string]any{
		"os":          goruntime.GOOS,
		"arch":        goruntime.GOARCH,
		"platform":    goruntime.GOOS,
		"shell":       shell,
		"home":        home,
		"config_home": configHome,
		"tmp":         os.TempDir(),
	}
}

func maxTokens(app *appmgr.RuntimeApp) int {
	if app == nil || app.Definition == nil || app.Definition.Runtime == nil || app.Definition.Runtime.Context == nil {
		return 0
	}
	return app.Definition.Runtime.Context.MaxTokens
}

func sessionBag(snap sessionstore.SessionSnapshot, ctxMaxTokens int) map[string]any {
	m := map[string]any{}
	if snap.SessionID != "" {
		m["id"] = snap.SessionID
	}
	if snap.Goal != "" {
		m["goal"] = snap.Goal
	}
	if snap.Title != "" {
		m["title"] = snap.Title
	}
	if snap.ActiveMode != "" {
		m["mode"] = snap.ActiveMode
	}
	if snap.TurnCount > 0 {
		m["turn"] = strconv.Itoa(snap.TurnCount)
		m["turns"] = strconv.Itoa(snap.TurnCount)
	}
	if snap.Workdir != "" {
		m["workdir"] = snap.Workdir
		m["workdir_slug"] = strings.NewReplacer(
			string(os.PathSeparator), "-",
			" ", "-",
		).Replace(snap.Workdir)
		if descs := attachmentDescriptions(snap); len(descs) > 0 {
			m["attachments"] = strings.Join(descs, ", ")
		}
	}
	if snap.ContextTokens > 0 {
		m["tokens"] = strconv.Itoa(snap.ContextTokens)
		m["tokens_system"] = strconv.Itoa(snap.ContextSystemTokens)
		m["tokens_messages"] = strconv.Itoa(snap.ContextMessageTokens)
		m["tokens_tools"] = strconv.Itoa(snap.ContextToolsTokens)
		if ctxMaxTokens > 0 {
			pct := snap.ContextTokens * 100 / ctxMaxTokens
			m["context_pct"] = strconv.Itoa(pct)
			m["context_max"] = strconv.Itoa(ctxMaxTokens)
		}
	}
	if snap.TokensIn > 0 {
		m["tokens_in"] = strconv.FormatInt(snap.TokensIn, 10)
	}
	if snap.TokensOut > 0 {
		m["tokens_out"] = strconv.FormatInt(snap.TokensOut, 10)
	}
	if snap.UsdTotal > 0 {
		m["cost_usd"] = fmt.Sprintf("%.4f", snap.UsdTotal)
	}
	if n := len(snap.Facts); n > 0 {
		m["facts_count"] = strconv.Itoa(n)
	}
	if n := len(snap.Todos); n > 0 {
		m["todos_count"] = strconv.Itoa(n)
	}
	if snap.EventCount > 0 {
		m["event_count"] = strconv.FormatUint(snap.EventCount, 10)
	}
	return m
}

func userBag(userID, jwt string) map[string]any {
	u := decodeJWTClaims(jwt)
	if u == nil {
		u = map[string]any{}
	}
	if userID != "" {
		u["id"] = userID
	}
	return u
}

func decodeJWTClaims(token string) map[string]any {
	if token == "" {
		return nil
	}
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(parts[1]); err != nil {
			return nil
		}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func mentionsBusinessVars(s string) bool {
	i := strings.Index(s, "{{")
	if i < 0 {
		return false
	}
	s = s[i:]
	return strings.Contains(s, "company.") || strings.Contains(s, "agent.")
}
