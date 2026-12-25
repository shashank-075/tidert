package worker

import (
	"context"
	"encoding/json"
	"sort"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/gateway"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type moduleService struct {
	bus      *servicebus.Bus
	workerID string

	embedder pkgmodule.Embedder
	reranker pkgmodule.Reranker
	// progress is nil when the runtime cannot be told.
	progress func(gateway.ToolProgress)

	invocations atomic.Uint64
}

func newModuleService(bus *servicebus.Bus, workerID string, embedder pkgmodule.Embedder, reranker pkgmodule.Reranker) *moduleService {
	return &moduleService{bus: bus, workerID: workerID, embedder: embedder, reranker: reranker}
}

func invokeContext(ctx context.Context, req *service.InvokeRequest) context.Context {
	ctx = tool.WithIdentity(ctx, tool.Identity{
		AppID: req.AppID, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID,
		ModuleID: req.ModuleID, ToolName: req.ToolName,
	})
	ctx = pkgmodule.WithCallID(ctx, req.CallID)
	if len(req.ClientContext) > 0 {
		ctx = pkgmodule.WithClientContext(ctx, req.ClientContext)
	}
	if req.ApprovalCard {
		ctx = pkgmodule.WithApprovalCard(ctx)
	}
	if req.ScreenCall {
		ctx = pkgmodule.WithScreenCall(ctx)
	}
	if req.Input != nil {
		ctx = pkgmodule.WithToolInput(ctx, req.Input)
	}
	return ctx
}

func (s *moduleService) Invoke(ctx context.Context, req *service.InvokeRequest) (*service.InvokeResponse, error) {
	s.invocations.Add(1)
	start := time.Now()

	ctx = invokeContext(ctx, req)
	if s.progress != nil && req.SessionID != "" && req.CallID != "" {
		ctx = pkgmodule.WithProgress(ctx, func(p pkgmodule.Progress) {
			s.progress(gateway.ToolProgress{
				AppID: req.AppID, UserID: req.UserID, SessionID: req.SessionID, CallID: req.CallID, Tool: req.ToolName, Progress: p,
			})
		})
	}
	if req.AppDir != "" {
		ctx = pkgmodule.WithAppDir(ctx, req.AppDir)
	}
	if s.embedder != nil {
		ctx = pkgmodule.WithEmbedder(ctx, s.embedder)
	}
	if s.reranker != nil {
		ctx = pkgmodule.WithReranker(ctx, s.reranker)
	}
	if len(req.Config) > 0 {
		var cfg map[string]any
		if json.Unmarshal(req.Config, &cfg) == nil && len(cfg) > 0 {
			ctx = pkgmodule.WithModuleConfig(ctx, cfg)
		}
	}
	if req.AuthContext != nil {
		ctx = pkgmodule.WithAuthContext(ctx, req.AuthContext.Module())
	}

	res, callErr := s.bus.Call(ctx, req.ModuleID, req.ToolName, []byte(req.Params))

	if callErr != nil {
		res.Success = false
		if res.Error == "" {
			res.Error = callErr.Error()
		}
	}

	resp := &service.InvokeResponse{
		Result:     res,
		RequestID:  req.RequestID,
		DurationMs: time.Since(start).Milliseconds(),
	}
	return resp, nil
}

func (s *moduleService) Manifests(ctx context.Context, _ *service.ManifestsRequest) (*service.ManifestsResponse, error) {
	mods := s.bus.List()
	out := make([]domainmodule.Manifest, 0, len(mods))
	for _, m := range mods {
		out = append(out, m.Manifest())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return &service.ManifestsResponse{Modules: out, WorkerID: s.workerID}, nil
}

func (s *moduleService) Tools(ctx context.Context, req *service.ToolsRequest) (*service.ToolsResponse, error) {
	ctx = tool.WithIdentity(ctx, tool.Identity{
		AppID: req.AppID, UserID: req.UserID, AgentID: req.AgentID, ModuleID: req.ModuleID,
	})
	if len(req.Config) > 0 {
		var cfg map[string]any
		if json.Unmarshal(req.Config, &cfg) == nil && len(cfg) > 0 {
			ctx = pkgmodule.WithModuleConfig(ctx, cfg)
		}
	}
	if req.AuthContext != nil {
		ctx = pkgmodule.WithAuthContext(ctx, req.AuthContext.Module())
	}
	if len(req.ListingAuth) > 0 {
		byServer := make(map[string]pkgmodule.AuthContext, len(req.ListingAuth))
		for server, ac := range req.ListingAuth {
			if ac != nil {
				byServer[server] = ac.Module()
			}
		}
		ctx = pkgmodule.WithListingAuth(ctx, byServer)
	}
	mod, ok := s.bus.Get(req.ModuleID)
	if !ok {
		return &service.ToolsResponse{ModuleID: req.ModuleID, WorkerID: s.workerID}, nil
	}
	var specs []tool.Spec
	if lt, ok := mod.(domainmodule.LiveTooler); ok {
		specs = lt.LiveTools(ctx)
	} else {
		specs = mod.Manifest().Tools
	}
	return &service.ToolsResponse{ModuleID: req.ModuleID, Tools: specs, WorkerID: s.workerID}, nil
}

func (s *moduleService) Invocations() uint64 { return s.invocations.Load() }
