package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func (d *Daemon) ownsVisitorsOf(ctx context.Context, appID string) bool {
	userID := userIDOf(ctx)
	if appID == "" || userID == "" || userID == "anonymous" || strings.HasPrefix(userID, embedUserPrefix) {
		return false
	}
	app, err := d.appMgr.GetApp(ctx, appID)
	return err == nil && app != nil && app.OwnerUserID != "" && app.OwnerUserID == userID
}

func (d *Daemon) requireReadableSession(ctx context.Context, sid string) (*sessionstore.SessionState, error) {
	state, err := d.requireOwnedSession(ctx, sid)
	if !errors.Is(err, errSessionForbidden) {
		return state, err
	}
	loaded, loadErr := d.sessionStore.State(sid)
	if loadErr != nil {
		return nil, err
	}
	loaded.RLock()
	owner, appID := loaded.UserID, loaded.AppID
	loaded.RUnlock()
	if strings.HasPrefix(owner, embedUserPrefix) && d.ownsVisitorsOf(ctx, appID) {
		return loaded, nil
	}
	return nil, err
}

type visitorActivity struct {
	UserID   string `json:"user_id"`
	Sessions int    `json:"sessions"`
	LastAt   string `json:"last_at,omitempty"`
}

func (d *Daemon) listVisitorSessions(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.ownsVisitorsOf(r.Context(), appID) {
		writeError(w, http.StatusForbidden, "forbidden", "only the agent's owner sees its visitors")
		return
	}
	summaries, err := d.walkSessionMeta(appID, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	one := strings.TrimSpace(r.URL.Query().Get("user"))
	sessions := []sessionSummary{}
	byUser := map[string]*visitorActivity{}
	for _, s := range summaries {
		if s.AppID != appID || !strings.HasPrefix(s.UserID, embedUserPrefix) {
			continue
		}
		if one != "" {
			if s.UserID == one {
				sessions = append(sessions, s)
			}
			continue
		}
		a := byUser[s.UserID]
		if a == nil {
			a = &visitorActivity{UserID: s.UserID}
			byUser[s.UserID] = a
		}
		a.Sessions++
		if s.UpdatedAt > a.LastAt {
			a.LastAt = s.UpdatedAt
		}
	}
	if one != "" {
		sort.Slice(sessions, func(i, j int) bool { return sessions[i].UpdatedAt > sessions[j].UpdatedAt })
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
		return
	}
	visitors := make([]visitorActivity, 0, len(byUser))
	for _, a := range byUser {
		visitors = append(visitors, *a)
	}
	sort.Slice(visitors, func(i, j int) bool { return visitors[i].LastAt > visitors[j].LastAt })
	writeJSON(w, http.StatusOK, map[string]any{"visitors": visitors})
}

func visitorManifest(def any) map[string]any {
	raw, err := json.Marshal(def)
	if err != nil {
		return map[string]any{}
	}
	var full map[string]any
	if json.Unmarshal(raw, &full) != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	for _, k := range []string{"schema_version", "app", "ui"} {
		if v, ok := full[k]; ok {
			out[k] = v
		}
	}
	withoutUIPrompts(out)
	if rt, ok := full["runtime"].(map[string]any); ok {
		kept := map[string]any{}
		for _, k := range []string{"mode", "entry_agent"} {
			if v, ok := rt[k]; ok {
				kept[k] = v
			}
		}
		out["runtime"] = kept
	}
	if agents, ok := full["agents"].([]any); ok {
		kept := make([]any, 0, len(agents))
		for _, a := range agents {
			agent, ok := a.(map[string]any)
			if !ok {
				continue
			}
			view := map[string]any{"id": agent["id"], "role": agent["role"]}
			if brain, ok := agent["brain"].(map[string]any); ok {
				view["brain"] = map[string]any{"provider": brain["provider"], "model": brain["model"]}
			}
			if caps, ok := agent["capabilities"]; ok {
				view["capabilities"] = caps
			}
			kept = append(kept, view)
		}
		out["agents"] = kept
	}
	if tools, ok := full["tools"].(map[string]any); ok {
		modules := map[string]any{}
		if m, ok := tools["modules"].(map[string]any); ok {
			for name := range m {
				modules[name] = map[string]any{}
			}
		}
		out["tools"] = map[string]any{"modules": modules}
	}
	return out
}

var secretFieldRe = regexp.MustCompile(`(?i)(^|[_-])(api[_-]?key|apikey|secret|token|password|passwd|private[_-]?key|access[_-]?key|client[_-]?secret)s?($|[_-])`)

var secretTemplateRe = regexp.MustCompile(`^\s*(\{\{[^}]*\}\}|\$\{[^}]*\})\s*$`)

func redactManifestSecrets(v any) any {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "system_prompt")
		if brain, ok := t["brain"].(map[string]any); ok {
			delete(brain, "config")
		}
		for k, x := range t {
			if s, ok := x.(string); ok && s != "" && secretFieldRe.MatchString(k) &&
				!strings.HasSuffix(strings.ToLower(k), "_env") && !secretTemplateRe.MatchString(s) {
				t[k] = "[redacted]"
				continue
			}
			t[k] = redactManifestSecrets(x)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactManifestSecrets(t[i])
		}
		return t
	}
	return v
}

func redactedManifest(def any) any {
	raw, err := json.Marshal(def)
	if err != nil {
		return map[string]any{}
	}
	var full any
	if json.Unmarshal(raw, &full) != nil {
		return map[string]any{}
	}
	return withoutInstructions(redactManifestSecrets(full))
}

var manifestInstructionKeys = map[string]bool{"system_prompt": true, "instructions": true}

var manifestHiddenSections = map[string][]string{
	"":        {"context", "dev", "flow", "documents"},
	"runtime": {"context", "hooks", "pipeline", "middleware", "watchers", "triggers", "flow", "workbench", "workbench_reflection", "workbench_error_memory"},
	"agents":  {"prompt", "context", "hooks", "skills", "specialty"},
	"members": {"rules"},
}

func withoutInstructions(v any) any {
	root, ok := v.(map[string]any)
	if !ok {
		return v
	}
	drop := func(m map[string]any, section string) {
		for _, k := range manifestHiddenSections[section] {
			delete(m, k)
		}
	}
	drop(root, "")
	if rt, ok := root["runtime"].(map[string]any); ok {
		drop(rt, "runtime")
		delete(rt, "prompt")
		if modes, ok := rt["modes"].(map[string]any); ok {
			for _, m := range modes {
				if mm, ok := m.(map[string]any); ok {
					delete(mm, "tool_grants")
					delete(mm, "prompt")
				}
			}
		}
	}
	if sec, ok := root["security"].(map[string]any); ok {
		drop(sec, "security")
	}
	if agents, ok := root["agents"].([]any); ok {
		for _, a := range agents {
			if m, ok := a.(map[string]any); ok {
				drop(m, "agents")
			}
		}
	}
	if ch, ok := root["channel"].(map[string]any); ok {
		if members, ok := ch["members"].([]any); ok {
			for _, a := range members {
				if m, ok := a.(map[string]any); ok {
					drop(m, "members")
				}
			}
		}
	}
	if tools, ok := root["tools"].(map[string]any); ok {
		if modules, ok := tools["modules"].(map[string]any); ok {
			for _, m := range modules {
				if mm, ok := m.(map[string]any); ok {
					delete(mm, "config")
				}
			}
		}
	}
	withoutUIPrompts(root)
	return dropInstructionKeys(root)
}

func withoutUIPrompts(root map[string]any) {
	ui, _ := root["ui"].(map[string]any)
	calls, _ := ui["tool_calls"].(map[string]any)
	phrases, _ := calls["intent_phrases"].(map[string]any)
	if llm, ok := phrases["llm"].(map[string]any); ok {
		delete(llm, "prompt")
	}
}

func dropInstructionKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if manifestInstructionKeys[k] {
				delete(t, k)
				continue
			}
			t[k] = dropInstructionKeys(x)
		}
	case []any:
		for i := range t {
			t[i] = dropInstructionKeys(t[i])
		}
	}
	return v
}
