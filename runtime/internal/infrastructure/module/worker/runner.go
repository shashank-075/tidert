package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/gateway"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	workerfw "github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

const EnvModules = "TIDE_WORKER_MODULES"

const EnvModuleConfigPrefix = "TIDE_MODULE_"
const EnvModuleConfigSuffix = "_CONFIG"

type Options struct {
	Registry *pkgmodule.Registry

	Logger *slog.Logger
}

func Defaults() Options {
	return Options{
		Registry: pkgmodule.Default,
		Logger:   slog.Default(),
	}
}

func Run(opts Options) error {
	if opts.Registry == nil {
		opts.Registry = pkgmodule.Default
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	log := opts.Logger

	hs, err := workerfw.ReadEnvHandshake()
	if err != nil {
		return fmt.Errorf("worker: handshake: %w", err)
	}

	modIDs := parseModulesEnv(os.Getenv(EnvModules))
	log.Info("worker starting",
		slog.String("kind", string(hs.Kind)),
		slog.Int("modules", len(modIDs)),
		slog.String("module_ids", strings.Join(modIDs, ",")),
	)

	bus, err := startModules(opts, modIDs)
	if err != nil {
		return fmt.Errorf("worker: start modules: %w", err)
	}

	workerID := fmt.Sprintf("%s#%d", hs.Kind, os.Getpid())
	runtime := dialRuntime(log)
	reportToolChanges(bus, runtime, log)
	emb, rer := embeddingServices(runtime)
	svc := newModuleService(bus, workerID, emb, rer)
	if runtime != nil {
		svc.progress = func(p gateway.ToolProgress) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = gateway.TellToolProgress(ctx, runtime, p) // the next one replaces it
		}
	}

	return workerfw.Run(workerfw.ServerConfig{
		Handshake: hs,
		BindAddr:  workerfw.BindAddrFromEnv(),
		Register: func(s *grpc.Server) {
			service.RegisterService(s, svc)
		},
	})
}

func startModules(opts Options, ids []string) (*servicebus.Bus, error) {
	bus := servicebus.New()
	ctx := context.Background()
	for _, id := range ids {
		if !opts.Registry.Has(id) {
			return nil, fmt.Errorf("module %q not in registry (forgot import _ %q in cmd/tide-worker ?)",
				id, "internal/modules/"+id)
		}
		mod, err := opts.Registry.Get(id)
		if err != nil {
			return nil, fmt.Errorf("instantiate %s: %w", id, err)
		}
		cfg, err := loadModuleConfig(id)
		if err != nil {
			return nil, fmt.Errorf("decode config for %s: %w", id, err)
		}
		if err := mod.Init(ctx, cfg); err != nil {
			return nil, fmt.Errorf("init %s: %w", id, err)
		}
		if err := mod.Start(ctx); err != nil {
			return nil, fmt.Errorf("start %s: %w", id, err)
		}
		if err := bus.Register(mod); err != nil {
			return nil, fmt.Errorf("register %s: %w", id, err)
		}
		opts.Logger.Info("module started",
			slog.String("module_id", id),
			slog.Int("tools", len(mod.Manifest().Tools)),
		)
	}
	return bus, nil
}

func parseModulesEnv(v string) []string {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func dialRuntime(log *slog.Logger) *grpc.ClientConn {
	addr := os.Getenv(gateway.EnvGatewayAddr)
	if addr == "" {
		return nil
	}
	cc, err := gateway.Dial(addr, os.Getenv(gateway.EnvGatewaySecret))
	if err != nil {
		log.Warn("worker: gateway dial failed, daemon services unavailable", slog.String("addr", addr), slog.String("err", err.Error()))
		return nil
	}
	log.Info("worker: service gateway connected", slog.String("addr", addr))
	return cc
}

func embeddingServices(cc *grpc.ClientConn) (pkgmodule.Embedder, pkgmodule.Reranker) {
	if cc == nil || os.Getenv(gateway.EnvGatewayEmbeds) == "" {
		return nil, nil
	}
	c := embeddings.NewDirectClient(cc)
	return embedderAdapter{c: c}, rerankerAdapter{c: c}
}

// reportToolChanges passes on to the runtime the changes that its modules announce. A report that is lost costs
// nothing but time: the runtime still reads the tools at its regular interval.
func reportToolChanges(bus *servicebus.Bus, cc *grpc.ClientConn, log *slog.Logger) {
	if cc == nil {
		return
	}
	for _, mod := range bus.List() {
		n, ok := mod.(pkgmodule.ToolsChangedNotifier)
		if !ok {
			continue
		}
		n.OnToolsChanged(func(appID, userID string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := gateway.TellToolsChanged(ctx, cc, gateway.ToolsChanged{AppID: appID, UserID: userID}); err != nil {
				log.Warn("worker: the runtime was not told that tools changed", slog.String("err", err.Error()))
			}
		})
	}
}

type embedderAdapter struct{ c *embeddings.Client }

func (a embedderAdapter) EmbedModel(ctx context.Context, model, role string, texts []string) ([][]float32, int, error) {
	vecs, dim, err := a.c.EmbedModel(ctx, model, role, texts)
	if err != nil {
		return nil, 0, err
	}
	out := make([][]float32, len(vecs))
	for i, v := range vecs {
		out[i] = []float32(v)
	}
	return out, dim, nil
}

type rerankerAdapter struct{ c *embeddings.Client }

func (a rerankerAdapter) Rerank(ctx context.Context, model, query string, docs []string) ([]float32, error) {
	return a.c.Rerank(ctx, model, query, docs)
}

func loadModuleConfig(id string) (map[string]any, error) {
	key := EnvModuleConfigPrefix + strings.ToUpper(id) + EnvModuleConfigSuffix
	v := os.Getenv(key)
	if v == "" {
		return nil, nil
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(v), &cfg); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", key, err)
	}
	return cfg, nil
}
