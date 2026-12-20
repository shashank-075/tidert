package server

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/hooks"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

type lifecycleFirer interface {
	FireLifecycle(ctx context.Context, event schema.HookEvent, appID, sessionID, userID string) hooks.FireResult
}

type hookSource struct {
	apps  appmgr.Manager
	deps  hooks.ActionDeps
	cache sync.Map
}

func newHookSource(apps appmgr.Manager, deps hooks.ActionDeps) *hookSource {
	return &hookSource{apps: apps, deps: deps}
}

// invalidate drops the cached *hooks.Engine for an app so the next Fire
// rebuilds it from whatever is now installed. Without this, ForApp's
// sync.Map caches an app's hook set on first use and never refreshes it -
// editing an app's hooks and redeploying (install/upgrade) silently kept
// running the OLD hook definitions for the rest of the daemon's life,
// discovered while live-testing a hook condition edit that kept evaluating
// against the version from before the edit despite the installed app.yaml
// and .frc being unmistakably current.
func (s *hookSource) invalidate(appID string) {
	if s == nil || appID == "" {
		return
	}
	s.cache.Delete(appID)
}

func (s *hookSource) ForApp(appID string) *hooks.Engine {
	if s == nil || appID == "" || s.apps == nil {
		return nil
	}
	if v, ok := s.cache.Load(appID); ok {
		return v.(*hooks.Engine)
	}
	app, err := s.apps.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil {
		return nil
	}
	var rtHooks []schema.Hook
	if app.Definition.Runtime != nil {
		for _, h := range app.Definition.Runtime.Hooks {
			if h.ID != retiredAutoCompactHook {
				rtHooks = append(rtHooks, h)
			}
		}
	}
	merged := append(hooks.BuiltinHooks(), rtHooks...)
	if appGrantsLSP(app.Definition) {
		merged = append(merged, hooks.LSPDiagnoseHooks()...)
	}
	eng := hooks.New(merged, s.deps)
	actual, _ := s.cache.LoadOrStore(appID, eng)
	return actual.(*hooks.Engine)
}

// retiredAutoCompactHook is the hook the compiler used to add to every app. Apps compiled then still carry it: the engine
// alone decides when a conversation is compacted by itself.
const retiredAutoCompactHook = "_auto_compact"

func appGrantsLSP(def *schema.AppDefinition) bool {
	if def == nil || def.Tools == nil {
		return false
	}
	if _, ok := def.Tools.Modules["lsp"]; ok {
		return true
	}
	if caps := def.Tools.Capabilities; caps != nil {
		for _, g := range caps.Grant {
			if g.Module == "lsp" {
				return true
			}
		}
	}
	return false
}

func (s *hookSource) ForAgent(appID, agentID string) []schema.Hook {
	if s == nil || appID == "" || agentID == "" || s.apps == nil {
		return nil
	}
	app, err := s.apps.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil {
		return nil
	}
	for i := range app.Definition.Agents {
		if app.Definition.Agents[i].ID == agentID {
			return app.Definition.Agents[i].Hooks
		}
	}
	return nil
}

type dispatchCaller struct {
	d harness.ToolDispatcher
}

func (c dispatchCaller) Call(ctx context.Context, name string, args map[string]any) (string, error) {
	if c.d == nil {
		return "", errors.New("hooks: dispatcher not wired")
	}
	inv := harness.ToolInvocation{
		Name:   name,
		Args:   args,
		CallID: "hook:" + name,
	}
	if id, ok := tool.IdentityFromContext(ctx); ok {
		inv.AppID, inv.SessionID, inv.UserID, inv.AgentID = id.AppID, id.SessionID, id.UserID, id.AgentID
	}
	out := c.d.Dispatch(ctx, inv)
	if out.Status == "errored" {
		return "", errors.New(out.Error)
	}
	var sb strings.Builder
	for _, part := range out.Parts {
		sb.WriteString(part.Text)
	}
	return sb.String(), nil
}
