package server

import (
	"context"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
	"log/slog"
	"sync"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/modulesettings"
	"github.com/tidert/tidert/runtime/internal/application/toolmw"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type appGetter interface {
	Get(ctx context.Context, appID string) (*appmgr.RuntimeApp, error)
}

type moduleDeltas interface {
	Deltas(ctx context.Context, userID, appID, moduleID string) map[string]any
}

type appSecretAny interface {
	getAny(app, key string) (string, bool)
	get(user, app, key string) (string, bool)
}

// appReloaderAdapter is tool.AppReloader over appmgr.Manager, gone through
// a tool handler directly rather than the HTTP `/reload` route - so it
// re-checks the SAME ownership rule that route's requireAppOwner enforces
// (only the app's own OwnerUserID may reload it) instead of trusting the
// caller to have checked already.
type appReloaderAdapter struct {
	mgr appmgr.Manager
	// forget drops the per-app caches (tool list, hooks, MCP) like the HTTP
	// reload route does; without it an edit that keeps the same app version
	// keeps serving the tool list built before the edit.
	forget func(appID string)
}

func (a appReloaderAdapter) ReloadOwned(ctx context.Context, appID, userID string) error {
	if a.mgr == nil {
		return fmt.Errorf("app manager unavailable")
	}
	meta, err := a.mgr.GetApp(ctx, appID)
	if err != nil || meta == nil || userID == "" || meta.OwnerUserID != userID {
		return fmt.Errorf("app %q is not installed or not yours", appID)
	}
	if err := a.mgr.Reload(ctx, appID); err != nil {
		return err
	}
	if a.forget != nil {
		a.forget(appID)
	}
	return nil
}

type appModuleConfigSource struct {
	apps    appGetter
	deltas  moduleDeltas
	secrets appSecretAny
	// knowledge is the runtime's vector store, given to a rag module whose
	// app names none.
	knowledge map[string]any
}

func (s appModuleConfigSource) ModuleConstraints(appID, moduleID string) map[string]any {
	if s.apps == nil || appID == "" {
		return nil
	}
	ra, err := s.apps.Get(context.Background(), appID)
	if err != nil || ra == nil || ra.Definition == nil || ra.Definition.Tools == nil {
		return nil
	}
	return ra.Definition.Tools.Modules[moduleID].Constraints
}

func (s appModuleConfigSource) ModuleConfig(appID, userID, moduleID string) map[string]any {
	if s.apps == nil || appID == "" {
		return nil
	}
	ra, err := s.apps.Get(context.Background(), appID)
	if err != nil || ra == nil || ra.Definition == nil || ra.Definition.Tools == nil {
		return nil
	}
	mb, ok := ra.Definition.Tools.Modules[moduleID]
	if !ok {
		return nil
	}
	cfg := mb.Config
	if moduleID == "rag" {
		cfg = withKnowledgeBackend(cfg, s.knowledge)
	}
	if ra.Meta != nil && ra.Meta.BYOK && userID != "" && s.deltas != nil {
		if d := s.deltas.Deltas(context.Background(), userID, appID, moduleID); len(d) > 0 {
			cfg = modulesettings.DeepMerge(mb.Config, d)
		}
	}
	if s.secrets == nil || len(cfg) == 0 {
		return cfg
	}
	owner := ""
	if ra.Meta != nil {
		owner = ra.Meta.OwnerUserID
	}
	resolved, ok := resolveSecretPlaceholders(cfg, func(key string) (string, bool) {
		return s.secretFor(userID, owner, appID, key)
	}).(map[string]any)
	if !ok {
		return cfg
	}
	return resolved
}

func (s appModuleConfigSource) secretFor(userID, owner, appID, key string) (string, bool) {
	usable := func(v string, ok bool) bool { return ok && v != "" && v != secretSentinel }
	if userID == "" {
		if v, ok := s.secrets.getAny(appID, key); usable(v, ok) {
			return v, true
		}
	} else {
		if v, ok := s.secrets.get(userID, appID, key); usable(v, ok) {
			return v, true
		}
		if owner != "" && owner != userID {
			if v, ok := s.secrets.get(owner, appID, key); usable(v, ok) {
				return v, true
			}
		}
	}
	return hostenv.Lookup(key)
}

type toolPipelineSource struct {
	apps   appGetter
	deps   toolmw.Deps
	logger *slog.Logger

	mu    sync.RWMutex
	cache map[string]harness.ToolPipeline
}

func newToolPipelineSource(apps appGetter, emb *embeddings.Client, resolver toolmw.ToolResolver, logger *slog.Logger) *toolPipelineSource {
	if logger == nil {
		logger = slog.Default()
	}
	deps := toolmw.Deps{Logger: logger, ToolResolver: resolver}
	if emb != nil {
		deps.Embedder = embedderAdapter{c: emb}
	}
	return &toolPipelineSource{
		apps:   apps,
		deps:   deps,
		logger: logger,
		cache:  map[string]harness.ToolPipeline{},
	}
}

func newToolResolver(reg *module.Registry) toolmw.ToolResolver {
	if reg == nil {
		return nil
	}
	return func(moduleID, toolName string) []toolmw.ToolSuggestion {
		var same, cross []toolmw.ToolSuggestion
		for _, mf := range reg.Manifests() {
			for _, spec := range mf.Tools {
				switch {
				case mf.ID == moduleID && spec.Name != toolName:
					same = append(same, toolmw.ToolSuggestion{
						ModuleID: mf.ID, ToolName: spec.Name, Description: spec.Description,
					})
				case mf.ID != moduleID && spec.Name == toolName:
					cross = append(cross, toolmw.ToolSuggestion{
						ModuleID: mf.ID, ToolName: spec.Name, Description: spec.Description,
					})
				}
			}
		}
		return append(same, cross...)
	}
}

func (s *toolPipelineSource) PipelineFor(appID, moduleID string) harness.ToolPipeline {
	key := appID + "\x00" + moduleID
	s.mu.RLock()
	p, ok := s.cache[key]
	s.mu.RUnlock()
	if ok {
		return p
	}
	return s.resolve(key, appID, moduleID)
}

func (s *toolPipelineSource) resolve(key, appID, moduleID string) harness.ToolPipeline {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.cache[key]; ok {
		return p
	}

	var result harness.ToolPipeline
	if ra, err := s.apps.Get(context.Background(), appID); err == nil &&
		ra != nil && ra.Definition != nil && ra.Definition.Tools != nil {
		if mb, ok := ra.Definition.Tools.Modules[moduleID]; ok && len(mb.Middleware) > 0 {
			if pipe := toolmw.Build(mb.Middleware, s.deps, s.logger); pipe != nil {
				result = pipe
			}
		}
	}
	s.cache[key] = result
	return result
}

type embedderAdapter struct{ c *embeddings.Client }

func (e embedderAdapter) Embed(ctx context.Context, text string) ([]float32, error) {
	vecs, err := e.c.Embed(ctx, []string{text})
	if err != nil || len(vecs) == 0 {
		return nil, err
	}
	return []float32(vecs[0]), nil
}

var _ harness.PipelineSource = (*toolPipelineSource)(nil)
