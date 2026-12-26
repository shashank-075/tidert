package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/application/idempotency"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/infrastructure/telemetry/turntrace"
	"io"
	"log/slog"
	"net"
	nethttp "net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/lmittmann/tint"
	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/bgtask"
	"github.com/tidert/tidert/runtime/internal/application/blobstore"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/core/eventbus"
	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	"github.com/tidert/tidert/runtime/internal/application/credentials"
	"github.com/tidert/tidert/runtime/internal/application/decide"
	"github.com/tidert/tidert/runtime/internal/application/diskguard"
	"github.com/tidert/tidert/runtime/internal/application/dispatch"
	"github.com/tidert/tidert/runtime/internal/application/hooks"
	"github.com/tidert/tidert/runtime/internal/application/mediagen"
	"github.com/tidert/tidert/runtime/internal/application/modulescope"
	"github.com/tidert/tidert/runtime/internal/application/modulesettings"
	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/provision"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/application/replay"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/skills"
	"github.com/tidert/tidert/runtime/internal/application/userskills"
	"github.com/tidert/tidert/runtime/internal/application/usersnippets"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/ports"
	"github.com/tidert/tidert/runtime/internal/infrastructure/cgjail"
	"github.com/tidert/tidert/runtime/internal/infrastructure/connector"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/mcpservers"
	"github.com/tidert/tidert/runtime/internal/infrastructure/middlewareplugin"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/gateway"
	appdbmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/appdb"
	bashmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash"
	catalogmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/catalog"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/database"
	httpmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/http"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/mcp"
	vcsmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/vcs"
	whatsappmod "github.com/tidert/tidert/runtime/internal/infrastructure/modules/whatsapp"
	"github.com/tidert/tidert/runtime/internal/infrastructure/objstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/platform/errsink"
	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/internal/transport/http"
	"github.com/tidert/tidert/runtime/internal/transport/realtime/socketio"
	"github.com/tidert/tidert/runtime/internal/transport/server/httplimit"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
	"github.com/tidert/tidert/runtime/pkg/module"
	"gorm.io/gorm"
)

type Daemon struct {
	replays *replay.Store
	// desk is the ContactDesk a build registered with UseContactDesk; nil without one.
	desk ContactDesk

	stopTurnTraces func(context.Context) error

	appState sync.Map

	cfg                 *config.Config
	logger              *slog.Logger
	logFile             *os.File
	httpSrv             *http.Server
	v1Handler           nethttp.Handler
	ipLimiter           *httplimit.Limiter
	userLimiter         *httplimit.Limiter
	embedSessionLimiter *httplimit.Limiter
	rt                  ports.RealtimeServer
	bus                 ports.ServiceBus
	modules             *module.Registry
	gdb                 *gorm.DB
	scope               *modulescope.Registry
	errsink             *errsink.Sink

	sessionStore    *sessionstore.Bus
	sessionFlusher  *sessionstore.DiskFlusher
	sessionPaths    sessionstore.Paths
	envelopeBuilder *sessionstore.EnvelopeBuilder
	bridge          *SocketIOBridge
	workspaceLive   *workspaceLive
	blobStore       *blobstore.Store
	v1Uploads       v1UploadGrants
	v1GrantWrites   sync.WaitGroup
	v1GrantOnce     sync.Once
	v1GrantQueue    chan []models.PublicUploadGrant
	// objects are the buckets every file lives in: R2 in production, so no file stays on any server.
	objects         objstore.Buckets
	officeConverter *officeConverter

	keySets       []*JWKS
	jwtVerifier   *JWTVerifier
	tokenExchange *TokenExchange
	gatewayTokens *GatewayTokens
	authValidator AuthValidator

	workerMgr        *worker.Manager
	llmClient        *llm.Client
	llmService       interface{ Shutdown() }
	embeddingsClient *embeddings.Client
	serviceGateway   *gateway.Server
	gatewayAddr      string
	gatewaySecret    string
	contextBG        atomic.Pointer[contextsvc.Background]
	// windowTried is when each model's window was last looked for in the background.
	windowTried       sync.Map
	summaryMaintainer *summaryMaintainer
	summarySlider     *summarySlider
	contextTracker    *contextsvc.Tracker
	compactor         *contextCompactor
	ctxParts          sync.Map
	identityVars      sync.Map
	compactionAttempt sync.Map // sessionID -> time.Time of last proactive compaction attempt
	agents            harness.SubAgents

	appCompiler  *compiler.Compiler
	appMgr       appmgr.Manager
	provisioner  *provision.Provisioner
	userSkills   *userskills.Store
	userSnippets *usersnippets.Store
	mcpCatalog   *mcpCatalog
	hubToolCat   *hubToolCatalog
	mcpOAuth     *mcpoauth.Service

	managedMCP     *mcpservers.Store
	creds          *credentials.Store
	credResolver   *credentials.Resolver
	sealer         credentials.Sealer
	moduleSettings *modulesettings.Store

	harnessFactory   harness.Factory
	engine           harness.Runner
	grantOnce        func(sessionID, toolName string, params map[string]any)
	toolBus          harness.ToolDispatcher
	oneShot          harness.OneShotInvoker
	hookSrc          *hookSource
	recall           *recallService
	treeBuilder      *treeBuilder
	promptBuilder    harness.PromptCache
	sessionRunner    *sessionRunner
	lifecycle        lifecycleFirer
	approvalRegistry *approval.Registry
	background       *bgtask.Manager
	eventBus         ports.EventBus

	secretsOnce sync.Once
	// functions: the declarations and recent runs of apps' own code (functions/).
	functions *appFunctions
	secrets   *secretStore

	modelDefaults *modelDefaultsStore

	signingKeyValue []byte
	signingKeyOnce  sync.Once

	// Applications built into the daemon (vertical.go), built once on first use.
	verticalsOnce sync.Once
	verticalList  []Vertical

	// In-flight KB ingest jobs by document id, so deleting/cancelling a document
	// stops its crawl instead of letting it run to completion.
	kbJobsMu      sync.Mutex
	kbJobs        map[string]context.CancelFunc
	thumbInflight sync.Map

	once sync.Once
	// messages stops taking people's messages once the daemon stops (turn_drain.go).
	messages messageGate
	// idempotency remembers the answers given under an Idempotency-Key; nil when the public API is off.
	idempotency *idempotency.Log
	// streams ends the open event streams once the turns are over (turn_drain.go).
	streams streamsEnd
	// stopServices stops what Start started, once the turns are over.
	stopServices context.CancelFunc
	memActivity  atomic.Uint64
	cfgMu        sync.RWMutex
	cfgPath      string
}

func (d *Daemon) SetConfigPath(path string) { d.cfgPath = path }

// Build assembles the daemon; harness builds the agent engine, nil runs the daemon without one.
func Build(cfg *config.Config, factory harness.Factory) (*Daemon, error) {
	applyContextSettings(cfg)
	if isolatesAgents(cfg) && os.Getenv(safehttp.EgressGuardEnv) == "" {
		_ = os.Setenv(safehttp.EgressGuardEnv, "1")
	}
	if isolatesAgents(cfg) && os.Getenv(bashmod.SandboxEnv) == "" {
		_ = os.Setenv(bashmod.SandboxEnv, "bwrap")
	}
	if err := bashmod.ValidateSandboxEnv(); err != nil {
		return nil, err
	}
	var cgroupSetupErr error
	cgroupEnvelope := cgjail.Envelope()
	if cfg.Server.Cloud && os.Getenv(cgjail.RequiredEnv) == "" {
		_ = os.Setenv(cgjail.RequiredEnv, "1")
	}
	if isolatesAgents(cfg) && os.Getenv(cgjail.JailsEnv) == "" {
		if jails, jerr := cgjail.Setup(cgroupEnvelope); jerr == nil {
			_ = os.Setenv(cgjail.JailsEnv, jails)
		} else {
			cgroupSetupErr = jerr
		}
	}
	if isolatesAgents(cfg) && os.Getenv(bashmod.SandboxProbeAddrEnv) == "" && cfg.Server.Port > 0 {
		_ = os.Setenv(bashmod.SandboxProbeAddrEnv, net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Server.Port)))
	}
	if strings.TrimSpace(cfg.Server.WorkdirQuota) != "" && os.Getenv(workdir.QuotaEnv) == "" {
		_ = os.Setenv(workdir.QuotaEnv, "1")
	}
	if len(cfg.Server.SandboxNetworkApps) > 0 && os.Getenv(bashmod.SandboxNetAppsEnv) == "" {
		_ = os.Setenv(bashmod.SandboxNetAppsEnv, strings.Join(cfg.Server.SandboxNetworkApps, ","))
	}
	logger, logFile := installLogger(cfg)
	if err := configureFeatures(cfg.Features, logger); err != nil {
		return nil, err
	}
	// a server whose operator turned agent commands off (modules.disabled: [bash]) needs neither their limits nor their
	// sandbox: neither is checked, and their absence is not reported at every start
	runsCommands := !slices.Contains(cfg.Modules.Disabled, "bash") && (len(cfg.Modules.Enabled) == 0 || slices.Contains(cfg.Modules.Enabled, "bash"))
	if isolatesAgents(cfg) && runsCommands {
		if cgroupSetupErr != nil && cfg.Server.Cloud {
			logger.Error("agent commands run without resource limits", "err", cgroupSetupErr.Error())
		} else if jails := os.Getenv(cgjail.JailsEnv); jails != "" {
			logger.Info("agent commands capped", "jails", jails, "memory_mb", cgroupEnvelope.MemoryBytes>>20, "cpus", cgroupEnvelope.CPUs, "pids", cgroupEnvelope.Pids)
		}
		go func() {
			defer safego.Recover("server.Build")
			time.Sleep(15 * time.Second)
			if err := bashmod.SandboxHealth(); err != nil {
				logger.Error("agent commands are refused: their protection does not start", "err", err.Error())
			} else {
				logger.Info("agent command protection ready")
			}
		}()
	}

	db.WatchTables(publicapi.CachedTables()...)
	mcpoauth.WatchTables()
	mcpservers.WatchTables()
	gdb, err := db.Open(db.Options{
		Driver:          cfg.Database.Driver,
		DSN:             cfg.Database.DSN,
		MaxOpenConns:    cfg.Database.MaxOpenConns,
		MaxIdleConns:    cfg.Database.MaxIdleConns,
		ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
		LogLevel:        cfg.Database.LogLevel,
	}, logger)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: db: %w", err)
	}
	publicapi.UseVersions(tableVersions{})
	if err := db.AutoMigrate(gdb); err != nil {
		return nil, fmt.Errorf("bootstrap: migrate: %w", err)
	}
	db.TrustAbsence(gdb)
	scope, err := modulescope.Parse(os.Getenv("TIDE_PRODUCT_SCOPES"))
	if err != nil {
		logger.Error("module scope: TIDE_PRODUCT_SCOPES is not valid JSON, nothing is observed", "err", err.Error())
		scope = nil
	}
	if scope != nil {
		obs := modulescope.NewObserver(scope)
		if err := obs.Register(gdb); err != nil {
			logger.Error("module scope: observer not registered", "err", err.Error())
			scope = nil
		} else {
			safego.Go("server.Report", func() { obs.Report(context.Background(), 5*time.Minute, logger) })
			logger.Info("module scope: observing, nothing is hidden")
		}
	}

	var built atomic.Pointer[Daemon]
	flusher, store, paths, err := buildSessionStore(cfg, logger, func(sid string) {
		if d := built.Load(); d != nil {
			d.forgetSessionCaches(sid)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("bootstrap: session store: %w", err)
	}

	bus := servicebus.New()
	evtBus := eventbus.New(logger)
	mods := module.Default.WithBus(busAdapter{bus: bus})
	if off := mods.Restrict(cfg.Modules.Enabled, cfg.Modules.Disabled); len(off) > 0 {
		logger.Info("modules turned off by the configuration", "modules", off)
	}

	// Per-IP HTTP flood guard. Disabled by default (nil limiter, zero hot-path
	// cost) so desktop/self-host are never throttled; the cloud opts in via
	// limits.http_per_ip_rps. RealIP (set in the http adapter) makes RemoteAddr
	// the true client address.
	ipLimiter := httplimit.New(cfg.Limits.HTTPPerIPRPS, cfg.Limits.HTTPPerIPBurst)
	// Per-account fair-use baseline (keyed by JWT user id). Applied to everyone
	// today via config; Tranche 2 lets a plan override it per-tier. nil = off.
	userLimiter := httplimit.New(cfg.Limits.PerUserRPS, cfg.Limits.PerUserBurst)
	// Anti-abuse net on NEW embed-session creation, keyed by (app id + client IP).
	// Admission only, disabled by default (nil = zero cost, allows). See Limits.
	embedSessionLimiter := httplimit.New(cfg.Limits.EmbedSessionRPS, cfg.Limits.EmbedSessionBurst)

	// Free-disk watcher on the data volume (workdirs). Disabled by default
	// (min-free 0 → desktop/self-host unaffected); the cloud sets
	// limits.min_free_disk_mb. Background statfs only; callers read an atomic.
	diskguard.Configure(cfg.Sessions.Root, cfg.Limits.MinFreeDiskMB<<20)
	// Lower the http.download ceiling from config (0 = keep the 10 GiB default).
	httpmod.SetMaxDownloadBytes(cfg.Limits.MaxDownloadMB << 20)

	var projectOrigin func(string) bool
	if cfg.PublicAPI.Enabled && gdb != nil {
		projectOrigin = publicapi.NewOriginChecker(gdb, 30*time.Second)
	}
	httpSrv := http.New(http.Options{
		Addr:            cfg.Server.Host + ":" + strconv.Itoa(cfg.Server.Port),
		ReadTimeout:     cfg.Server.ReadTimeout,
		WriteTimeout:    cfg.Server.WriteTimeout,
		HandlerTimeout:  cfg.Server.HandlerTimeout,
		ShutdownTimeout: cfg.Server.ShutdownTimeout,
		CORSOrigins:     cfg.Server.CORSOrigins,
		ProjectOrigin:   projectOrigin,
		Middlewares: []func(nethttp.Handler) nethttp.Handler{
			localHostGuard(cfg),
			httplimit.Middleware(ipLimiter, clientIP),
		},
	}, logger)

	socketOrigins := append([]string{}, cfg.Server.CORSOrigins...)
	for _, h := range []string{cfg.Server.Host, "127.0.0.1", "localhost"} {
		if h == "" {
			continue
		}
		socketOrigins = append(socketOrigins,
			fmt.Sprintf("http://%s:%d", h, cfg.Server.Port))
	}

	siosrv := socketio.New(socketio.Options{
		Path:                     "/socket.io/",
		Namespace:                "/events",
		PingInterval:             cfg.SocketIO.PingInterval,
		PingTimeout:              cfg.SocketIO.PingTimeout,
		ConnectTimeout:           cfg.SocketIO.ConnectTimeout,
		MaxHTTPBufferSize:        cfg.SocketIO.MaxHTTPBufferSize,
		AllowedOrigins:           socketOrigins,
		ExtraOrigin:              projectOrigin,
		RedisURL:                 cfg.SocketIO.RedisURL,
		MaxDisconnectionDuration: 2 * time.Minute,
	}, logger)

	httpSrv.Router().Handle("/socket.io/*", siosrv.Handler())

	builder := sessionstore.NewEnvelopeBuilder(cfg.Sessions.InstanceID, cfg.Sessions.Capabilities)

	var (
		keySets     []*JWKS
		jwtVerifier *JWTVerifier
		exchange    *TokenExchange
		authVal     AuthValidator = NullAuth{}
	)
	if cfg.Auth.Enabled {
		trusted, sets := trustedIssuers(cfg, logger)
		keySets = sets
		if cfg.Auth.TokenExchange.Enabled {
			x, err := NewTokenExchange(cfg.Auth.TokenExchange)
			if err != nil {
				return nil, fmt.Errorf("bootstrap: token exchange: %w", err)
			}
			exchange = x
			trusted = append(trusted, x.TrustedIssuer())
		}
		if len(trusted) > 0 {
			jwtVerifier = NewMultiIssuerVerifier(cfg.Auth.JWTLeeway, trusted...)
			if exchange != nil {
				exchange.UseVerifier(jwtVerifier)
			}
			authVal = &JWTAuthValidator{Verifier: jwtVerifier, DevMode: cfg.Auth.DevMode}
		}
		if cfg.Auth.Issuer != "" {
			startRevocationFeed(revocationFeedURL(cfg.Auth.JWKSURL, os.Getenv("TIDE_AUTH_URL")), logger)
		}
	}
	var gatewayTokens *GatewayTokens
	if cfg.Auth.GatewayTokens.Enabled {
		g, err := NewGatewayTokens(cfg.Auth.GatewayTokens)
		if err != nil {
			return nil, fmt.Errorf("bootstrap: gateway tokens: %w", err)
		}
		gatewayTokens = g
	}
	if cfg.Auth.Enabled && !cfg.Auth.DevMode && jwtVerifier == nil {
		return nil, fmt.Errorf("bootstrap: auth.enabled with dev_mode off requires a JWT verifier (set auth.issuer and auth.jwks_url, or auth.issuers); refusing to start in header-trust mode")
	}

	skillStore, err := userskills.Open(context.Background(), gdb)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: user skills: %w", err)
	}

	bridge := NewSocketIOBridge(siosrv, store, builder, paths, authVal, logger)

	wmgr := worker.NewManager(logger)

	compileSources := []catalog.ManifestSource{catalog.RegistrySource{Registry: mods}}
	for _, dir := range manifestDirsFor() {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			compileSources = append(compileSources, catalog.DirSource{Dir: dir})
		}
	}
	appCompiler := compiler.New().WithSources(compileSources...)
	appRoot := cfg.Apps.Root
	if !filepath.IsAbs(appRoot) {
		if abs, err := filepath.Abs(appRoot); err == nil {
			appRoot = abs
		}
	}
	if err := os.MkdirAll(appRoot, 0o755); err != nil {
		return nil, fmt.Errorf("bootstrap: mkdir apps root: %w", err)
	}
	hostenv.Allow(cfg.Apps.Env.All, cfg.Apps.Env.Allow)
	am, err := appmgr.New(appmgr.Config{
		DB:        gdb,
		Root:      appRoot,
		Compiler:  appCompiler,
		Logger:    logger,
		Channel:   cfg.Apps.Channel,
		Cloud:     cfg.Server.Cloud,
		NoGateway: strings.TrimSpace(cfg.Workers.LLM.GatewayURL) == "",
		Install:   cfg.Apps.Install,
	})
	if err != nil {
		return nil, fmt.Errorf("bootstrap: appmgr: %w", err)
	}
	database.Setup(am)
	mcp.SetLimits(mcp.Limits{
		IdleTimeout:          cfg.MCP.IdleTimeout,
		MaxLocalProcesses:    cfg.MCP.MaxLocalProcesses,
		MaxRemoteConnections: cfg.MCP.MaxRemoteConnections,
	})

	var mcpOAuth *mcpoauth.Service
	var mcpSrvStore *mcpservers.Store
	var credStore *credentials.Store
	var credResolver *credentials.Resolver
	var moduleSettings *modulesettings.Store
	var appSecrets *secretStore
	var kbSealer credentials.Sealer
	if sealer, serr := mcpoauth.NewSealer(mcpoauth.DefaultKeyPath()); serr != nil {
		logger.Warn("bootstrap: mcp oauth + managed servers + credential vault disabled (key file unavailable)", slog.String("error", serr.Error()))
	} else {
		kbSealer = sealer
		mcpOAuth = mcpoauth.NewService(gdb, sealer)
		mcpSrvStore = mcpservers.NewStore(gdb, sealer)
		mcp.Setup(mcpSrvStore)
		credStore = credentials.NewStore(gdb, sealer)
		credResolver = credentials.NewResolver(credStore)
		moduleSettings = modulesettings.NewStore(gdb, sealer)
		appSecrets = newPersistedSecretStore(gdb, sealer)
	}

	d := &Daemon{
		cfg:                 cfg,
		harnessFactory:      factory,
		logger:              logger,
		logFile:             logFile,
		httpSrv:             httpSrv,
		ipLimiter:           ipLimiter,
		userLimiter:         userLimiter,
		embedSessionLimiter: embedSessionLimiter,
		rt:                  siosrv,
		bus:                 bus,
		eventBus:            evtBus,
		modules:             mods,
		gdb:                 gdb,
		scope:               scope,
		sessionStore:        store,
		sessionFlusher:      flusher,
		sessionPaths:        paths,
		envelopeBuilder:     builder,
		bridge:              bridge,
		keySets:             keySets,
		jwtVerifier:         jwtVerifier,
		tokenExchange:       exchange,
		gatewayTokens:       gatewayTokens,
		authValidator:       authVal,
		workerMgr:           wmgr,
		appCompiler:         appCompiler,
		appMgr:              am,
		provisioner:         provision.New(filepath.Join(filepath.Dir(cfg.Apps.Root), "tools"), nil, logger),
		userSkills:          skillStore,
		userSnippets:        usersnippets.NewStore(gdb),
		mcpOAuth:            mcpOAuth,
		managedMCP:          mcpSrvStore,
		creds:               credStore,
		credResolver:        credResolver,
		sealer:              kbSealer,
		moduleSettings:      moduleSettings,
		secrets:             appSecrets,
		modelDefaults:       newModelDefaultsStore(gdb),
	}
	built.Store(d)
	if newContactDesk != nil {
		d.desk = newContactDesk(d)
	}
	connector.Guard = d.connectorGuard
	sessionstore.WorkHidden = d.appHidesWork
	llm.FreshUserJWT = d.freshGatewayJWT
	sessionstore.ReplyFilter = func(_ string, text string) string { return withoutInternals(text) }
	// Error collector: the daemon only CAPTURES here (writes an isolated
	// errors.db); the admin dashboard is served by the web client, which reads
	// that file. A failure to open it is non-fatal — capture degrades to a no-op.
	if home, herr := os.UserHomeDir(); herr == nil {
		if es, eerr := errsink.New(filepath.Join(home, ".tide", "errors.db"), logger); eerr == nil {
			d.errsink = es
			// Route every recovered goroutine panic into the error store so the
			// admin dashboard sees them, not just the log. Capture is nil-safe
			// and non-blocking, so this never slows a goroutine.
			safego.Reporter = func(name string, recovered any, stack []byte) {
				es.Capture(errsink.Event{
					Kind:    "goroutine-panic",
					Source:  name,
					Message: fmt.Sprintf("%v", recovered),
					Stack:   string(stack),
				})
			}
		} else {
			logger.Warn("errsink: disabled (open failed, non-fatal)", "err", eerr.Error())
		}
	}
	bridge.BrainFor = d.brainFor
	bridge.SessionWindowBrain = d.sessionWindowBrain
	bridge.PreWarmContext = d.preWarmContext
	bridge.IsChannelMember = d.isChannelMemberSession
	bridge.WarmModelWindow = d.warmModelWindowFor
	bridge.CompactionThreshold = d.sessionCompactionThreshold
	bridge.TriggerCompaction = d.maybeTriggerCompaction
	bridge.UserOffline = func(userID string) {
		for _, hook := range userOfflineHooks {
			hook(d, userID)
		}
	}
	bridge.TurnActive = func(sid string) bool { return d.sessionRunner.IsRunning(sid) }
	bridge.AppVisible = func(ctx context.Context, userID, appID string) bool {
		if d.appMgr == nil {
			return true
		}
		app, err := d.appMgr.GetApp(ctx, appID)
		return err == nil && d.appVisible(ctx, app, userID)
	}
	if bd := d.provisioner.BinDir(); bd != "" {
		os.Setenv("PATH", bd+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	appdbmod.Setup(appdbmod.Resolvers{RunSQL: d.runAppSQL})
	whatsappmod.Setup(whatsappSender{d: d})
	for _, setupModules := range moduleSetups {
		setupModules(d)
	}
	connCatalog := newConnectorCatalog()
	catalogmod.Setup(catalogmod.Resolvers{
		SearchConnectors: connCatalog.search,
		ListModels:       d.listGatewayModels,
		TestModel:        d.testModelForAgent,
		UserPlan:         d.userPlanID,
	})
	// Source-control tools for the coding agent (branch/commit/push/open PR).
	// Reuses the workspace's EXISTING persisted GitHub auth: the same per-user,
	// refresh-on-read resolution as the github/* HTTP endpoints. Nothing here
	// changes those endpoints, gitrepo, or the auth store — it only calls them.
	vcsmod.Setup(vcsmod.Resolvers{
		Token: func(ctx context.Context, userID string) (string, error) {
			// Same resolution as the github/* HTTP endpoints: Connector Hub first,
			// legacy stores as fallback — so the coding agent clones/pushes with the
			// exact GitHub token the user connected in the new connectors panel.
			return d.githubTokenFor(ctx, userID), nil // "" = not connected
		},
		RepoLink: func(wd string) (vcsmod.RepoInfo, bool) {
			st := readGithubLink(wd)
			if st == nil || st.FullName == "" {
				return vcsmod.RepoInfo{}, false
			}
			return vcsmod.RepoInfo{FullName: st.FullName, URL: st.URL, Branch: st.Branch}, true
		},
		OpenPR: d.githubOpenPR,
		LinkRepo: func(ctx context.Context, wd, userID, repo string, create, private bool) (vcsmod.RepoInfo, error) {
			st, err := d.linkRepoToWorkspace(ctx, wd, userID, repo, create, private)
			if err != nil {
				return vcsmod.RepoInfo{}, err
			}
			return vcsmod.RepoInfo{FullName: st.FullName, URL: st.URL, Branch: st.Branch}, nil
		},
	})
	// Refresh-on-read: register how to renew each OAuth provider's token so
	// GetToken never hands back a silently-expired one (the "connected but 401"
	// class of bug). Dormant when a token doesn't expire (ExpiresAt==0).
	if d.mcpOAuth != nil {
		d.mcpOAuth.RegisterRefresher(githubProviderKey, func(ctx context.Context, refreshToken string) (*mcpoauth.Token, error) {
			cid, csec := d.githubOAuthCredsCtx(ctx)
			if cid == "" || csec == "" {
				return nil, fmt.Errorf("github oauth creds not configured")
			}
			return githubRefreshToken(ctx, cid, csec, refreshToken)
		})
	}
	if v, ok := authVal.(*JWTAuthValidator); ok && cfg.PublicAPI.Enabled && gdb != nil {
		v.EndUser = d.exchangeCredential
	}
	d.MountAPI()
	MountAuthProxy(httpSrv.Router(), cfg.Auth.ServiceURL)
	return d, nil
}

func buildSessionStore(cfg *config.Config, logger *slog.Logger, onEvict func(sessionID string)) (*sessionstore.DiskFlusher, *sessionstore.Bus, sessionstore.Paths, error) {
	root := cfg.Sessions.Root
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil, sessionstore.Paths{}, fmt.Errorf("resolve session root: %w", err)
		}
		root = filepath.Join(home, ".tide", "sessions")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, nil, sessionstore.Paths{}, fmt.Errorf("mkdir session root: %w", err)
	}

	paths := sessionstore.NewPaths(root)
	flusher, err := sessionstore.NewDiskFlusher(sessionstore.DiskFlusherConfig{
		Paths:            paths,
		NumShards:        cfg.Sessions.NumShards,
		QueueCapPerShard: cfg.Sessions.QueueCapPerShard,
		BatchMax:         cfg.Sessions.BatchMax,
		FlushInterval:    cfg.Sessions.FlushInterval,
		Fsync:            cfg.Sessions.Fsync,
		FDCachePerShard:  cfg.Sessions.FDCachePerShard,
		SyncParallel:     cfg.Sessions.SyncParallel,
		PerSidQuotaPct:   cfg.Sessions.PerSidQuotaPct,
		OnWriteError: func(err error, sid string) {
			logger.Error("sessionstore: write failed",
				slog.String("sid", sid), slog.String("err", err.Error()))
		},
	})
	if err != nil {
		return nil, nil, sessionstore.Paths{}, err
	}

	bus, err := sessionstore.NewBus(sessionstore.BusConfig{
		Paths:                  paths,
		Flusher:                flusher,
		Logger:                 logger,
		SubscriberQueueSize:    cfg.Sessions.SubscriberQueueSize,
		SubscriberMaxSlowDrops: cfg.Sessions.SubscriberMaxSlowDrops,
		MaxStatesInMemory:      cfg.Sessions.MaxStatesInMemory,
		StateIdleEvictAfter:    cfg.Sessions.StateIdleEvictAfter,
		EvictionInterval:       cfg.Sessions.EvictionInterval,
		OnEvict:                onEvict,
	})
	if err != nil {
		return nil, nil, sessionstore.Paths{}, err
	}
	return flusher, bus, paths, nil
}

func manifestDirsFor() []string {
	out := []string{}
	if v := os.Getenv("TIDE_MANIFESTS"); v != "" {
		out = append(out, v)
	}
	if exe, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(exe), "manifests"))
	}
	if wd, err := os.Getwd(); err == nil {
		out = append(out, filepath.Join(wd, "manifests"))
	}
	return out
}

type busAdapter struct{ bus ports.ServiceBus }

func (a busAdapter) Register(m domainmodule.Module) error { return a.bus.Register(m) }
func (a busAdapter) Unregister(id string) error           { return a.bus.Unregister(id) }

func (d *Daemon) Logger() *slog.Logger                           { return d.logger }
func (d *Daemon) ServiceBus() ports.ServiceBus                   { return d.bus }
func (d *Daemon) Realtime() ports.RealtimeServer                 { return d.rt }
func (d *Daemon) Modules() *module.Registry                      { return d.modules }
func (d *Daemon) DB() *gorm.DB                                   { return d.gdb }
func (d *Daemon) SessionStore() *sessionstore.Bus                { return d.sessionStore }
func (d *Daemon) SessionFlusher() *sessionstore.DiskFlusher      { return d.sessionFlusher }
func (d *Daemon) EnvelopeBuilder() *sessionstore.EnvelopeBuilder { return d.envelopeBuilder }
func (d *Daemon) SocketIOBridge() *SocketIOBridge                { return d.bridge }
func (d *Daemon) SessionPaths() sessionstore.Paths               { return d.sessionPaths }
func (d *Daemon) WorkerManager() *worker.Manager                 { return d.workerMgr }
func (d *Daemon) LLM() *llm.Client                               { return d.llmClient }
func (d *Daemon) Engine() harness.Runner                         { return d.engine }
func (d *Daemon) EventBus() ports.EventBus                       { return d.eventBus }

func (d *Daemon) buildEngine() {
	if d.llmClient == nil {
		d.logger.Info("daemon: runtime engine disabled (no LLM client)")
		return
	}
	if d.harnessFactory == nil {
		d.logger.Info("daemon: runtime engine disabled (no harness)")
		return
	}
	if d.cfg.Replay.Enabled && d.replays == nil {
		d.replays = replay.New()
	}
	host := harness.Host{
		Config:            d.cfg,
		Logger:            d.logger,
		Apps:              d.appMgr,
		Sessions:          d.sessionStore,
		LLM:               d.llmClient,
		AppConcurrencyCap: d.appConcurrencyCap,
	}
	if d.replays != nil {
		host.Replay = d.replays
	}
	host.ContextTouch = d.touchContext
	host.ContextSettle = d.settleContext
	host.DrainMidTurnInject = d.drainMidTurnInject
	host.ApprovalSummary = func(userID, toolName string, params map[string]any) string {
		summary, _ := humanApproval(toolName, params, UserLocale(userID))
		return summary
	}
	host.ContextRecordParts = d.recordContextParts
	if d.contextTracker == nil {
		d.contextTracker = contextsvc.NewTracker()
	}
	host.ContextLookup = d.contextTracker.Get
	host.ConnectorScopes = d.connectorScopesForSession
	if f := sessionHooks.TaskContext; f != nil {
		host.TaskContext = func(sessionID string) map[string]any { return f(d, sessionID) }
	}
	if f := sessionHooks.Modules; f != nil {
		host.SessionModules = func(sessionID string) []string { return f(d, sessionID) }
	}
	if f := sessionHooks.ToolGuard; f != nil {
		host.SessionToolGuard = func(sessionID, toolName string) string { return f(d, sessionID, toolName) }
	}
	host.IdentityGuard = d.identityGuard
	host.ChannelBriefing = d.channelBriefingForSession
	host.IdentityVars = d.identityVarsForSession
	host.AccountProfile = func(userID string) map[string]any {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.endUserProfile(ctx, userID)
	}
	host.Visitor = d.isVisitor
	if f := sessionHooks.LocalizeNames; f != nil {
		host.LocalizeNames = func(sessionID, text string) string { return f(d, sessionID, text) }
	}
	if f := sessionHooks.LanguageNote; f != nil {
		host.LanguageNote = func(sessionID string) string { return f(d, sessionID) }
	}
	host.UserTimezone = func(userID string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.userTimezone(ctx, userID)
	}
	onUserTimezone = d.browserTimezone
	onUserLocale = d.rememberUserLocale
	lookupUserLocale = d.storedUserLocale
	lookupUserTimezone = func(userID string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return d.cachedUserTZ(ctx, userID).tz
	}
	host.ModelWindow = d.gatewayModelWindow
	host.ModelWindowWarm = d.warmModelWindow
	d.approvalRegistry = approval.NewRegistry()
	host.ApprovalRegistry = d.approvalRegistry

	mcpCat := newMCPCatalog(d.modules, d.appMgr, d.mcpOAuth, d.managedMCP)
	d.mcpCatalog = mcpCat
	var connectorCat *hubToolCatalog
	if hubClient, ok := connector.NewClient(); ok {
		connectorCat = newHubToolCatalog(hubClient)
	}
	d.hubToolCat = connectorCat
	if d.mcpOAuth != nil {
		d.mcpOAuth.SetServerAuthLookup(d.mcpServerAuthLookup)
		d.mcpOAuth.SetLoans(d.lentToVisitor)
		d.mcpOAuth.SetServerURLLookup(d.mcpServerURLLookup)
		d.mcpOAuth.SetRedirectBase(d.publicBaseURL())
		d.mcpOAuth.SetPieceRedirectURL(d.cfg.OAuth.PieceRedirectURL)
	}
	host.ToolSpecs = registryToolSpecs{Registry: d.modules, MCP: mcpCat, Connector: connectorCat}

	host.PathPolicies = sessionPathPolicies{store: d.sessionStore, apps: d.appMgr}

	host.Middleware = func(name string, cfg map[string]any) (ports.AppMiddleware, error) {
		moduleID, _ := cfg["module"].(string)
		kind, _ := cfg["kind"].(string)
		if moduleID == "" || kind == "" {
			return nil, fmt.Errorf("custom middleware requires `module` and `kind`")
		}
		var timeout time.Duration
		switch v := cfg["timeout"].(type) {
		case int:
			timeout = time.Duration(v) * time.Second
		case int64:
			timeout = time.Duration(v) * time.Second
		case float64:
			timeout = time.Duration(v * float64(time.Second))
		}
		failOpen := true
		if b, ok := cfg["fail_open"].(bool); ok {
			failOpen = b
		}
		return middlewareplugin.New(middlewareplugin.Options{
			Name:     "custom:" + moduleID,
			ModuleID: moduleID,
			Kind:     worker.Kind(kind),
			Picker:   d.workerMgr,
			Timeout:  timeout,
			FailOpen: failOpen,
			Logger:   d.logger,
		})
	}

	host.Actions = registryActions{Registry: d.modules, Apps: d.appMgr, MCP: mcpCat, Connector: connectorCat, Visitor: d.isVisitor}
	if d.embeddingsClient != nil {
		host.Embeddings = d.embeddingsClient
		host.ToolSearchModel = d.cfg.Workers.Embeddings.ToolSearchModel
	}
	host.Knowledge = knowledgeGrants{d: d}
	host.Contributors = registryContributors{Registry: d.modules}
	if connectorCat != nil {
		host.Connectors = connectorCat
	}
	d.functions = newAppFunctions()
	host.AppFunctions = d.appFunctionTools

	busAdapter := dispatch.NewBusAdapter(d.bus)
	if d.mcpOAuth != nil {
		busAdapter.UserAuth = d.mcpOAuth
	}
	busAdapter.ModuleConfigs = appModuleConfigSource{apps: d.appMgr, deltas: d.moduleSettings, secrets: d.ensureSecretStore(), knowledge: knowledgeBackend(d.cfg)}
	busAdapter.ModuleConstraints = appModuleConfigSource{apps: d.appMgr}
	busAdapter.EventBus = d.eventBus
	busAdapter.AppsRoot = d.cfg.Apps.Root
	if d.appMgr != nil {
		busAdapter.AppReloader = appReloaderAdapter{mgr: d.appMgr, forget: d.forgetApp}
	}
	busAdapter.Embedder = daemonEmbedder{d: d}
	busAdapter.Reranker = daemonReranker{d: d}
	if busAdapter != nil {
		busAdapter.ConnectorAppFor = d.connectorAppForCall
		busAdapter.Pipelines = newToolPipelineSource(
			d.appMgr, d.embeddingsClient, newToolResolver(d.modules), d.logger)
	}

	blobStore := blobstore.New(filepath.Join(d.cfg.Sessions.Root, "blobs"))
	if objects, err := objstore.Open(filepath.Join(d.cfg.Sessions.Root, "objects")); err != nil {
		d.logger.Error("object store not opened: files stay on this server", "err", err)
	} else {
		d.objects = objects
		if objects.Private.Remote() {
			blobStore.WithRemote(objects.Private)
			d.logger.Info("files kept in the object store", "public_url", objects.PublicURL)
		}
	}
	if busAdapter != nil {
		busAdapter.Blobs = blobStore
	}
	host.Blobs = blobStore
	d.blobStore = blobStore

	d.officeConverter = newOfficeConverter(filepath.Join(d.cfg.Sessions.Root, "pdfcache"), d.logger)

	if d.credResolver != nil {
		host.Credentials = d.credResolver
	}
	host.AppSecrets = daemonAppSecrets{store: d.ensureSecretStore(), owner: d.appOwner}

	if gw := strings.TrimSpace(d.cfg.Workers.LLM.GatewayURL); gw != "" {
		host.MediaGen = mediagen.New(gw)
	}
	decide.Configure(d.cfg.Workers.LLM.GatewayURL, d.cfg.Workers.LLM.DecisionModel, d.cfg.Workers.LLM.DecisionTimeout)

	if busAdapter != nil {
		if wl := d.newWorkspaceLive(); wl != nil {
			busAdapter.FileChangeNotifier = authoringNotifier{d: d, next: wl}
			busAdapter.AfterSuccess = d.afterToolSuccess
			d.workspaceLive = wl
		}
	}

	bgMgr := bgtask.New()
	bgMgr.AttachDispatcher(busAdapter)
	bgMgr.AttachSink(d.sessionStore)
	bgMgr.WorkspaceTouched = func(sessionID string) {
		if d.workspaceLive == nil || d.sessionStore == nil {
			return
		}
		st, err := d.sessionStore.State(sessionID)
		if err != nil || st == nil {
			return
		}
		st.RLock()
		wd := st.Workdir
		st.RUnlock()
		if wd != "" {
			d.workspaceLive.FileChanged(sessionID, wd)
		}
	}
	if d.cfg.Apps.Channel != "server" {
		bgMgr.DevServerDetected = func(sessionID, rawURL string) {
			if d.rt == nil {
				return
			}
			if u, err := neturl.Parse(rawURL); err == nil && u.Port() == strconv.Itoa(d.cfg.Server.Port) {
				return
			}
			_ = d.rt.Emit(context.Background(), bridgeNamespace, "session:"+sessionID, "web_preview:attached", map[string]any{
				"session_id": sessionID,
				"name":       "default",
				"url":        rawURL,
				"type":       "devserver",
			})
		}
	}
	d.background = bgMgr

	idleWindow := d.cfg.Runtime.TurnIdleTimeout
	if idleWindow <= 0 {
		idleWindow = turnSafetyCutoff
	}
	if tt := d.cfg.Runtime.ToolTimeout; tt > 0 && tt >= idleWindow {
		d.logger.Warn("daemon: tool_timeout >= turn_idle_timeout; a single slow tool may trip the turn watchdog",
			slog.Duration("tool_timeout", tt),
			slog.Duration("turn_idle_timeout", idleWindow))
	}
	host.Notifications = &bgNotifierAdapter{mgr: bgMgr}
	busAdapter.Progress = d.showToolProgress
	host.Tools = busAdapter
	d.toolBus = busAdapter
	host.Background = bgMgr

	ownSkills := userSkillLayer{d: d}
	host.SkillLoader = skills.NewLayered(ownSkills, skills.New(d.appMgr))
	host.UserSkills = ownSkills
	host.Progress = func(ctx context.Context, ev sessionstore.Event) {
		_, _ = d.sessionStore.AppendDurable(ctx, ev)
	}
	host.AskUser = &askUserBridge{store: d.sessionStore, reg: d.approvalRegistry, logger: d.logger, paths: d.sessionPaths,
		hasSecret: func(user, app, key string) bool {
			v, ok := d.ensureSecretStore().get(user, app, key)
			return ok && v != ""
		}}
	host.ClientTools = &clientToolBridge{store: d.sessionStore, reg: d.approvalRegistry, apps: d.appMgr}
	host.Functions = functionBridge{d: d}
	host.ModeSwitch = &modeSwitchBridge{apps: d.appMgr, store: d.sessionStore, reg: d.approvalRegistry}
	host.SessionEvents = busEventWaiter{store: d.sessionStore}
	host.AgentMessenger = agentMessengerBridge{d: d}
	host.KnowledgeSearch = d.knowledgeSearch
	host.IdentityResolver = d.resolveIdentityTarget

	compactor := newContextCompactor(d.sessionStore, d.appMgr, d.llmClient, d.logger)
	compactor.pin = contextPinInstruction()
	compactor.userReserve = envPositiveInt("TIDE_CONTEXT_USER_RESERVE", 0)
	compactor.touch = d.touchContext
	compactor.touchSync = d.touchContextSync
	compactor.credResolver = d.credResolver
	compactor.appSecrets = daemonAppSecrets{store: d.ensureSecretStore(), owner: d.appOwner}
	compactor.modelWindow = d.gatewayModelWindow
	compactor.customerOf = d.customerOwner
	compactor.recount = func(sid string) {
		if bg := d.contextBG.Load(); bg != nil {
			bg.Recompute(sid)
		}
	}
	d.compactor = compactor
	if !contextBGSummaryDisabled() {
		workers := d.cfg.Runtime.SummaryWorkers
		if workers <= 0 {
			workers = 8
		}
		sm := newSummaryMaintainer(d.sessionStore, compactor, d.llmClient, d.logger)
		sm.Start(workers)
		d.summaryMaintainer = sm
		compactor.nonBlocking = true
		compactor.hotPathTruncate = contextHotPathTruncate()
		compactor.prepare = sm.Touch
		host.PrepareSummary = sm.Touch
		host.MicroCompactView = true
		if contextHotPathSlide() {
			slider := newSummarySlider(d.sessionStore, compactor, d.llmClient, d.logger, workers)
			d.summarySlider = slider
			compactor.slide = true
			compactor.slideKeep = envFloat("TIDE_CONTEXT_SLIDE_KEEP", 0.75)
			compactor.prepare = slider.Touch
			host.PrepareSummary = slider.Touch
		}
		d.logger.Info("context: background summary maintainer started",
			slog.Int("workers", workers))
	}
	host.Compactor = compactor
	host.PromptCounter = promptCounter{d: d}
	host.MessageFramePrior = envPositiveInt("TIDE_CONTEXT_MESSAGE_FRAME", 0)
	host.SessionCacheSize = envPositiveInt("TIDE_CONTEXT_SESSION_CACHE", 0)
	if envOn("TIDE_CONTEXT_HISTORY_TOOLS") {
		host.History = &harness.HistoryRecall{
			Transcript:  d.sessionStore.Transcript,
			MaxHits:     envPositiveInt("TIDE_CONTEXT_HISTORY_MAX_HITS", 8),
			SnippetSize: envPositiveInt("TIDE_CONTEXT_HISTORY_SNIPPET_CHARS", 320),
			ReadChars:   envPositiveInt("TIDE_CONTEXT_HISTORY_READ_CHARS", 12000),
		}
	}
	if envOn("TIDE_CONTEXT_TREE") {
		d.treeBuilder = newTreeBuilder(d.sessionStore, d.treeSummarize, d.logger, treeSettingsFromEnv(), envPositiveInt("TIDE_CONTEXT_TREE_WORKERS", 2))
		compactor.tree = d.treeBuilder
		compactor.treeShare = envFloat("TIDE_CONTEXT_TREE_SHARE", 0.3)
		prev := host.PrepareSummary
		host.PrepareSummary = func(sid, jwt string) {
			if prev != nil {
				prev(sid, jwt)
			}
			if d.summaryMaintainer == nil || d.summaryMaintainer.near(sid) {
				d.treeBuilder.Touch(sid, jwt)
			}
		}
	}
	if envOn("TIDE_CONTEXT_RECALL") {
		d.recall = newRecallService(d.sessionStore, d.sessionPaths, d.logger)
		compactor.recalled = true
		d.recall.scope.memory = func(app, sid string) schema.ContextMemory {
			if cfg, _, _, _ := compactor.resolveContextConfig(context.Background(), app, sid); cfg != nil {
				return cfg.Memory
			}
			return ""
		}
		host.Recall = &harness.Recall{
			Search:   d.recall.search,
			MaxHits:  envPositiveInt("TIDE_CONTEXT_RECALL_MAX_HITS", 64),
			Share:    envFloat("TIDE_CONTEXT_RECALL_SHARE", 0.1),
			MaxBytes: envPositiveInt("TIDE_CONTEXT_RECALL_MAX_BYTES", 16000),
			OnTools:  os.Getenv("TIDE_CONTEXT_RECALL_TOOLS") == "" || envOn("TIDE_CONTEXT_RECALL_TOOLS"),
			ToolMax:  envPositiveInt("TIDE_CONTEXT_RECALL_TOOL_MAX_BYTES", 4000),
			QueryMax: envPositiveInt("TIDE_CONTEXT_RECALL_QUERY_BYTES", 2000),
		}
	}
	host.Hooks = func(caller harness.ToolDispatcher) harness.HookSource {
		d.hookSrc = newHookSource(d.appMgr, hooks.ActionDeps{
			Logger:    d.logger,
			Sink:      d.sessionStore,
			Caller:    dispatchCaller{d: caller},
			Compactor: compactor,
		})
		return d.hookSrc
	}

	h, err := d.harnessFactory(host)
	if err != nil {
		d.logger.Error("daemon: runtime engine build failed",
			slog.String("err", err.Error()))
		return
	}
	if h.Prompts != nil {
		d.promptBuilder = h.Prompts
		mcpCat.onChange = func(appID string) { h.Prompts.Invalidate(appID, "", "") }
	}
	d.sessionRunner = newSessionRunner(d.turnOnTheAppModel(func(ctx context.Context, in harness.TurnInput) error {
		_, err := h.Runner.Run(ctx, in)
		return err
	}), idleWindow, d.logger)
	d.sessionRunner.queuedHook = d.onTurnQueued
	d.sessionRunner.dequeuedHook = d.onTurnDequeued
	d.sessionRunner.midTurnRefire = d.midTurnRefire
	d.sessionRunner.turnEndedHook = d.onSessionTurnEnded
	d.sessionRunner.turnChainedHook = d.onSessionTurnChained
	bgMgr.AttachWaker(d.sessionRunner)
	if h.Agents != nil {
		d.agents = h.Agents
		if inbox, ok := h.Agents.(v1RunInbox); ok {
			inbox.AttachUnread(d.cancelUnreadRunMessages)
		}
	}

	d.engine = h.Runner
	d.grantOnce = h.GrantOnce
	d.oneShot = h.OneShot
	if h.Lifecycle != nil {
		d.lifecycle = h.Lifecycle
	}
	d.logger.Info("daemon: runtime engine ready",
		slog.Int("turn_pool_global", d.cfg.Runtime.MaxConcurrentTurnsGlobal),
		slog.Int("turn_pool_per_app", d.cfg.Runtime.MaxConcurrentTurnsPerApp),
		slog.Int("turn_pool_per_user", d.cfg.Runtime.MaxConcurrentTurnsPerUser),
		slog.Bool("dispatcher_wired", busAdapter != nil),
		slog.Bool("hooks_wired", d.hookSrc != nil),
	)
}

type bgNotifierAdapter struct{ mgr *bgtask.Manager }

func (a *bgNotifierAdapter) DrainNotifications(sessionID string) []harness.BackgroundNotification {
	pending := a.mgr.DrainNotifications(sessionID)
	if len(pending) == 0 {
		return nil
	}
	out := make([]harness.BackgroundNotification, len(pending))
	for i, p := range pending {
		out[i] = p
	}
	return out
}

func (d *Daemon) HTTPRouter() interface {
	Handle(pattern string, h nethttp.Handler)
} {
	return d.httpSrv.Router()
}

// appVersionRefreshInterval is how often the daemon re-checks hub-sourced
// installed apps against the Hub for a newer version. Version-check data
// doesn't need to be fresher than this - GET /api/apps only ever reads the
// cached column this writes, never the Hub live.
const appVersionRefreshInterval = 6 * time.Hour

func (d *Daemon) Start(ctx context.Context) error {
	// What the daemon runs does not stop with ctx: the stop lets the running turns finish first, and they need it all.
	stop := ctx
	ctx = context.WithoutCancel(stop)
	running := ctx
	ctx, d.stopServices = context.WithCancel(ctx)

	d.logger.Info("daemon: starting",
		slog.String("addr", d.httpSrv.HTTPServer().Addr),
		slog.String("db_driver", d.cfg.Database.Driver),
		slog.String("sessions_root", d.cfg.Sessions.Root),
	)

	if err := d.sessionFlusher.Start(); err != nil {
		return fmt.Errorf("daemon: session flusher: %w", err)
	}
	if err := d.sessionStore.Start(running); err != nil {
		return fmt.Errorf("daemon: session bus: %w", err)
	}
	if stop, err := turntrace.Start(running, d.sessionStore, d.logger, d.cfg.Workers.LLM.AppNamespace); err != nil {
		d.logger.Warn("daemon: agent turn traces are off", slog.String("err", err.Error()))
	} else {
		d.stopTurnTraces = stop
	}
	// Before any request: messages are counted against their limits in memory,
	// from the counts of the current windows read here.
	if d.gdb != nil && d.cfg.PublicAPI.Enabled {
		if err := publicapi.StartUsage(persistdb.Background(ctx), d.gdb); err != nil {
			return fmt.Errorf("daemon: usage: %w", err)
		}
	}
	if d.cfg.PublicAPI.Enabled {
		if err := d.openIdempotency(); err != nil {
			return fmt.Errorf("daemon: %w", err)
		}
	}
	d.mirrorAttachments()
	for _, keys := range d.keySets {
		if err := keys.Start(ctx); err != nil {
			return fmt.Errorf("daemon: jwks of %s: %w", keys.cfg.Issuer, err)
		}
	}
	if err := d.workerMgr.Start(); err != nil {
		return fmt.Errorf("daemon: worker manager: %w", err)
	}
	d.startWorkers(ctx)
	d.buildEngine()
	d.followRecall()
	safego.Go("server.runSignInPrune", func() { d.runSignInPrune(ctx) })
	d.subscribeToEventBus()
	d.subscribeBrowserFrames()
	if d.agents != nil {
		d.agents.Start(ctx)
	}

	workerisedIDs := d.startWorkerPools(ctx)

	d.reconcileStuckKBDocuments()
	d.startKBRecrawlScheduler(ctx)

	if err := d.appMgr.Bootstrap(ctx); errors.Is(err, appmgr.ErrDeclaredApp) {
		return fmt.Errorf("daemon: %w", err)
	} else if err != nil {
		d.logger.Error("daemon: app manager bootstrap", slog.String("err", err.Error()))
	}
	if err := d.bridge.Start(ctx); err != nil {
		return fmt.Errorf("daemon: bridge: %w", err)
	}
	d.startAgentMsgGC(ctx)
	d.startBackgroundSupervisor(ctx)
	// Each vertical's jobs (vertical.go); before the task orchestrator, which
	// relies on the task guard a vertical may install.
	d.startVerticals(ctx)
	for _, start := range startupHooks {
		start(d, ctx)
	}
	d.startMemoryRelease(ctx)
	if d.appMgr != nil {
		go func() {
			defer safego.Recover("server.Start")
			select {
			case <-time.After(requirementsSettleDelay):
			case <-ctx.Done():
				return
			}
			d.provisionInstalledApps(persistdb.Background(ctx))
		}()
	}

	if errs := d.modules.StartExcept(ctx, workerisedIDs); len(errs) > 0 {
		for _, e := range errs {
			d.logger.Error("daemon: module start error", slog.String("err", e.Error()))
		}
	}

	httpErr := make(chan error, 1)
	go func() {
		defer safego.Recover("server.Start")
		if err := d.httpSrv.Start(); err != nil {
			httpErr <- err
		}
		close(httpErr)
	}()

	select {
	case <-stop.Done():
		return d.Shutdown()
	case err := <-httpErr:
		if err != nil {
			return fmt.Errorf("daemon: http: %w", err)
		}
		return nil
	}
}

func (d *Daemon) Shutdown() error {
	var shutdownErr error
	d.once.Do(func() {
		d.logger.Info("daemon: shutting down")
		d.messages.close()
		d.drainTurns(d.cfg.Server.TurnDrainTimeout)
		d.streams.end()
		if d.stopServices != nil {
			d.stopServices()
		}
		ctx, cancel := context.WithTimeout(context.Background(), d.cfg.Server.ShutdownTimeout)
		defer cancel()
		step := d.shutdownStep()

		if err := d.httpSrv.Shutdown(ctx); err != nil {
			d.logger.Warn("daemon: http shutdown error", slog.String("err", err.Error()))
			shutdownErr = err
		}
		step("http")
		d.ipLimiter.Stop()
		d.userLimiter.Stop()
		d.embedSessionLimiter.Stop()
		diskguard.Default.Stop()
		if err := d.rt.Close(ctx); err != nil {
			d.logger.Warn("daemon: socketio close error", slog.String("err", err.Error()))
		}
		step("socketio")
		if errs := d.modules.StopAll(ctx); len(errs) > 0 {
			for _, e := range errs {
				d.logger.Warn("daemon: module stop error", slog.String("err", e.Error()))
			}
		}
		step("modules")
		if d.bridge != nil {
			_ = d.bridge.Stop(ctx)
		}
		if bg := d.contextBG.Load(); bg != nil {
			bg.Stop()
		}
		if d.summaryMaintainer != nil {
			d.summaryMaintainer.Stop()
		}
		if d.treeBuilder != nil {
			d.treeBuilder.Stop()
		}
		if d.summarySlider != nil {
			d.summarySlider.Stop()
		}
		if d.agents != nil {
			d.agents.Stop()
		}
		step("background")
		if d.workerMgr != nil {
			if d.llmService != nil {
				d.llmService.Shutdown()
			}
			if err := d.workerMgr.Stop(ctx); err != nil {
				d.logger.Warn("daemon: worker manager stop error", slog.String("err", err.Error()))
			}
		}
		step("workers")
		if d.serviceGateway != nil {
			d.serviceGateway.Stop()
		}
		d.errsink.Stop()
		if d.eventBus != nil {
			_ = d.eventBus.Close(ctx)
		}
		for _, keys := range d.keySets {
			_ = keys.Stop(ctx)
		}
		step("services")
		flushCtx, cancelFlush := context.WithTimeout(context.Background(), d.cfg.Server.ShutdownTimeout)
		defer cancelFlush()
		if err := d.sessionStore.Stop(flushCtx); err != nil {
			d.logger.Warn("daemon: session bus stop error", slog.String("err", err.Error()))
		}
		if err := d.sessionFlusher.Stop(flushCtx); err != nil {
			d.logger.Warn("daemon: session flusher stop error", slog.String("err", err.Error()))
		}
		if d.idempotency != nil {
			if err := d.idempotency.Close(); err != nil {
				d.logger.Warn("daemon: idempotency keys stop error", slog.String("err", err.Error()))
			}
		}
		step("sessions")
		if d.stopTurnTraces != nil {
			if err := d.stopTurnTraces(flushCtx); err != nil {
				d.logger.Warn("daemon: agent turn traces flush error", slog.String("err", err.Error()))
			}
		}
		step("traces")
		if sqlDB, err := d.gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		if d.logFile != nil {
			_ = d.logFile.Close()
		}
	})
	return shutdownErr
}

func (d *Daemon) shutdownStep() func(string) {
	last := time.Now()
	return func(name string) {
		if took := time.Since(last); took > time.Second {
			d.logger.Warn("daemon: slow shutdown step", slog.String("step", name), slog.Duration("took", took))
		}
		last = time.Now()
	}
}

func logStateDir(cfg *config.Config) string {
	if cfg.Database.Driver == "sqlite" && cfg.Database.DSN != "" {
		if dir := filepath.Dir(cfg.Database.DSN); dir != "" && dir != "." {
			return dir
		}
	}
	if cfg.Apps.Root != "" {
		return cfg.Apps.Root
	}
	return "."
}

// installLogger builds the daemon's logger and makes it the process default, so that the parts which log through
// slog.Default follow the configured format, level and file.
func installLogger(cfg *config.Config) (*slog.Logger, *os.File) {
	logger, file := newLogger(cfg)
	slog.SetDefault(logger)
	return logger, file
}

func newLogger(cfg *config.Config) (*slog.Logger, *os.File) {
	level := slog.LevelInfo
	switch cfg.Logging.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	var w io.Writer = os.Stderr
	var logFile *os.File
	if dir := logStateDir(cfg); dir != "" {
		if f, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			logFile = f
			w = io.MultiWriter(f, os.Stderr)
		}
	}
	if cfg.Logging.Format == "json" {
		return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})), logFile
	}
	return slog.New(tint.NewHandler(w, &tint.Options{Level: level, TimeFormat: time.RFC3339})), logFile
}
