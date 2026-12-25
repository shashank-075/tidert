package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type Picker interface {
	Pick(ctx context.Context, kind worker.Kind) (worker.Conn, error)
}

type ProxyModule struct {
	manifest domainmodule.Manifest
	kind     worker.Kind
	picker   Picker
	logger   *slog.Logger

	invokeTimeout time.Duration

	authResolver service.AuthResolver
}

type Options struct {
	ModuleID string

	Kind worker.Kind

	Picker Picker

	InvokeTimeout time.Duration

	Logger *slog.Logger

	AuthResolver service.AuthResolver
}

func New(ctx context.Context, opts Options) (*ProxyModule, error) {
	if opts.ModuleID == "" {
		return nil, fmt.Errorf("proxy: empty ModuleID")
	}
	if opts.Kind == "" {
		return nil, fmt.Errorf("proxy: empty Kind")
	}
	if opts.Picker == nil {
		return nil, fmt.Errorf("proxy: nil Picker")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	timeout := opts.InvokeTimeout
	// The MCP module gives each call the time its server is set to have, up to five minutes.
	if timeout == 0 && opts.ModuleID != "mcp" {
		timeout = 60 * time.Second
	}

	conn, err := opts.Picker.Pick(ctx, opts.Kind)
	if err != nil {
		return nil, fmt.Errorf("proxy: pick worker for kind=%q: %w", opts.Kind, err)
	}

	out := new(service.ManifestsResponse)
	if err := conn.GRPC().Invoke(ctx,
		"/"+service.ServiceName+"/"+service.MethodManifests,
		&service.ManifestsRequest{}, out,
		grpc.CallContentSubtype(service.CodecName),
	); err != nil {
		return nil, fmt.Errorf("proxy: fetch manifests from kind=%q: %w", opts.Kind, err)
	}

	var manifest *domainmodule.Manifest
	for i := range out.Modules {
		if out.Modules[i].ID == opts.ModuleID {
			manifest = &out.Modules[i]
			break
		}
	}
	if manifest == nil {
		hosted := make([]string, 0, len(out.Modules))
		for _, m := range out.Modules {
			hosted = append(hosted, m.ID)
		}
		return nil, fmt.Errorf("proxy: worker pool %q does not host module %q (hosted: %v)",
			opts.Kind, opts.ModuleID, hosted)
	}

	return &ProxyModule{
		manifest:      *manifest,
		kind:          opts.Kind,
		picker:        opts.Picker,
		logger:        logger,
		invokeTimeout: timeout,
		authResolver:  opts.AuthResolver,
	}, nil
}

func (p *ProxyModule) Manifest() domainmodule.Manifest { return p.manifest }

func (p *ProxyModule) Kind() worker.Kind { return p.kind }

func (p *ProxyModule) Init(ctx context.Context, cfg map[string]any) error { return nil }

func (p *ProxyModule) Start(ctx context.Context) error { return nil }

func (p *ProxyModule) Stop(ctx context.Context) error { return nil }

func (p *ProxyModule) Invoke(ctx context.Context, toolName string, params []byte) (tool.Result, error) {
	if p.invokeTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.invokeTimeout)
		defer cancel()
	}

	conn, err := p.picker.Pick(ctx, p.kind)
	if err != nil {
		return tool.Result{
			Success: false,
			Error:   fmt.Sprintf("no worker available for %s: %v", p.kind, err),
		}, fmt.Errorf("proxy: pick %s: %w", p.kind, err)
	}

	req := &service.InvokeRequest{
		ModuleID:  p.manifest.ID,
		ToolName:  toolName,
		Params:    params,
		RequestID: newRequestID(),
	}
	if id, ok := tool.IdentityFromContext(ctx); ok {
		req.AppID, req.SessionID, req.UserID, req.AgentID = id.AppID, id.SessionID, id.UserID, id.AgentID
	}
	req.AppDir = pkgmodule.AppDir(ctx)
	req.CallID = pkgmodule.CallID(ctx)
	req.ClientContext = pkgmodule.ClientContext(ctx)
	req.ApprovalCard = pkgmodule.ApprovalCardAsked(ctx)
	req.ScreenCall = pkgmodule.IsScreenCall(ctx)
	req.Input = pkgmodule.ToolInputFrom(ctx)
	if cfg := pkgmodule.ModuleConfigFrom(ctx); len(cfg) > 0 {
		if b, err := json.Marshal(cfg); err == nil {
			req.Config = b
		}
	}
	if ac, ok := pkgmodule.AuthContextFrom(ctx); ok && ac.Token != "" {
		req.AuthContext = service.WireAuth(ac)
	} else if p.authResolver != nil && p.manifest.ID == "mcp" && req.UserID != "" {
		ac, challenge, rerr := p.authResolver.ResolveAuth(ctx, req.UserID, req.AppID, req.ModuleID, toolName)
		if rerr != nil {
			return tool.Result{Success: false, Error: "auth resolution failed: " + rerr.Error()}, nil
		}
		if challenge != nil {
			return challenge.Result(), nil
		}
		req.AuthContext = ac
	}
	if dl, ok := ctx.Deadline(); ok {
		req.DeadlineMs = time.Until(dl).Milliseconds()
	}

	out := new(service.InvokeResponse)
	err = conn.GRPC().Invoke(ctx,
		"/"+service.ServiceName+"/"+service.MethodInvoke,
		req, out,
		grpc.CallContentSubtype(service.CodecName),
	)
	if err != nil {
		return tool.Result{
			Success: false,
			Error:   fmt.Sprintf("worker invoke failed: %v", err),
		}, fmt.Errorf("proxy: invoke %s.%s: %w", p.manifest.ID, toolName, err)
	}

	return out.ToolResult(), nil
}

func (p *ProxyModule) Tools(ctx context.Context) []tool.Spec {
	if p.invokeTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.invokeTimeout)
		defer cancel()
	}
	conn, err := p.picker.Pick(ctx, p.kind)
	if err != nil {
		return nil
	}
	req := &service.ToolsRequest{ModuleID: p.manifest.ID}
	if id, ok := tool.IdentityFromContext(ctx); ok {
		req.AppID, req.UserID, req.AgentID = id.AppID, id.UserID, id.AgentID
	}
	if cfg := pkgmodule.ModuleConfigFrom(ctx); len(cfg) > 0 {
		if b, err := json.Marshal(cfg); err == nil {
			req.Config = b
		}
	}
	if ac, ok := pkgmodule.AuthContextFrom(ctx); ok {
		req.AuthContext = service.WireAuth(ac)
	}
	for server, ac := range pkgmodule.ListingAuthFrom(ctx) {
		if req.ListingAuth == nil {
			req.ListingAuth = map[string]*service.AuthContext{}
		}
		req.ListingAuth[server] = service.WireAuth(ac)
	}
	out := new(service.ToolsResponse)
	if err := conn.GRPC().Invoke(ctx,
		"/"+service.ServiceName+"/"+service.MethodTools,
		req, out,
		grpc.CallContentSubtype(service.CodecName),
	); err != nil {
		return nil
	}
	return out.Tools
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var (
	_ domainmodule.Module = (*ProxyModule)(nil)
	_ error               = (*errNoHealthyWorker)(nil)
)

type errNoHealthyWorker struct{ kind worker.Kind }

func (e *errNoHealthyWorker) Error() string {
	return fmt.Sprintf("proxy: no healthy worker for kind=%q", e.kind)
}

var ErrNoHealthyWorker = errors.New("proxy: no healthy worker")
