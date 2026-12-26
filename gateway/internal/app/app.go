package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tidert/tidert/gateway/internal/server/routes"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/gateway/internal/alerts"
	"github.com/tidert/tidert/gateway/internal/datasets"
	"github.com/tidert/tidert/gateway/internal/extension"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/dashboardui"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/directory"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/messagenorm"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/oauthflow"
	"github.com/tidert/tidert/gateway/internal/pricecatalog"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/ratelimit"
	"github.com/tidert/tidert/gateway/internal/responsecache"
	"github.com/tidert/tidert/gateway/internal/routehealth"
	"github.com/tidert/tidert/gateway/internal/server"
	"github.com/tidert/tidert/gateway/internal/telemetry/callspans"
	"github.com/tidert/tidert/gateway/internal/traces"
	"github.com/tidert/tidert/gateway/internal/usage"
)

// App is the gateway wired exactly as it runs in production: the binary and
// the end-to-end tests build it the same way.
type App struct {
	Server  *server.Server
	cancel  context.CancelFunc
	closers []func()
}

func (a *App) onClose(f func()) { a.closers = append(a.closers, f) }

// Close stops the background work first, so it gives back its database
// connections, then writes what is still in memory and releases what Build
// opened, in reverse order.
func (a *App) Close() {
	if a.cancel != nil {
		a.cancel()
	}
	for _, f := range slices.Backward(a.closers) {
		f()
	}
	a.closers = nil
}

// stopWithin runs a final write with a bounded wait.
func stopWithin(name string, f func(context.Context) error) func() {
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := f(ctx); err != nil {
			log.Warn().Err(err).Str("what", name).Msg("final write on stop failed")
		}
	}
}

var tuneDefaultTransportOnce sync.Once

func tuneDefaultHTTPTransport() {
	tuneDefaultTransportOnce.Do(func() {
		tr, ok := http.DefaultTransport.(*http.Transport)
		if !ok || tr.MaxIdleConnsPerHost != 0 {
			return
		}
		tr.MaxIdleConns = 16384
		tr.MaxIdleConnsPerHost = 4096
		tr.IdleConnTimeout = 90 * time.Second
		tr.ForceAttemptHTTP2 = true
	})
}

// Build wires the gateway from its configuration.
func Build(parent context.Context, cfg config.Config) (*App, error) {
	switch cfg.Dashboard {
	case "auto", "on", "off":
	default:
		return nil, fmt.Errorf("TIDE_GATEWAY_DASHBOARD must be auto, on or off, not %q", cfg.Dashboard)
	}
	if cfg.ServesDashboard() {
		if dashboardui.Built() {
			log.Info().Str("path", dashboardui.Prefix+"/").Msg("the dashboard is served by the gateway")
		} else {
			log.Info().Msg("this gateway was built without its dashboard; the release binaries include it")
		}
	} else if cfg.Dashboard == "auto" {
		log.Info().Msg("the dashboard is not served because the gateway listens beyond this machine; set TIDE_GATEWAY_DASHBOARD=on to serve it")
	}
	tuneDefaultHTTPTransport()
	staticAcc := account.New()
	registerProviders(staticAcc)
	acc := account.NewDynamic(staticAcc)

	ctx, cancel := context.WithCancel(parent)
	a := &App{cancel: cancel}
	ok := false
	defer func() {
		if !ok {
			a.Close()
		}
	}()

	// Bring up the DB pool BEFORE bifrost.Init so we can load the custom
	// provider catalogue (featherless, perplexity, deepseek, ...) into the
	// account; Bifrost reads acc.GetConfiguredProviders() at init time.
	var pool *db.Pool
	var err error
	if cfg.DatabaseURL != "" {
		pool, err = db.New(ctx, cfg.DatabaseURL)
		if err != nil {
			return nil, fmt.Errorf("db init failed: %w", err)
		}
		a.onClose(pool.Close)

		// Apply embedded idempotent migrations at boot. Refusing to start
		// on failure is intentional: a half-migrated schema would cause
		// confusing runtime errors hours later.
		if mErr := db.ApplyEmbeddedMigrations(ctx, pool); mErr != nil {
			return nil, fmt.Errorf("migrations failed; refusing to start: %w", mErr)
		}

		// Register the reload hook so admin handlers + refresh-cache can
		// repopulate the catalogue after a provider mutation, without
		// restarting Bifrost.
		account.SetReloadHook(func(rctx context.Context) ([]account.ProviderInfo, error) {
			return loadProviderInfos(rctx, pool)
		})
		if infos, lerr := loadProviderInfos(ctx, pool); lerr != nil {
			log.Warn().Err(lerr).Msg("provider catalogue load failed; only native Bifrost providers available")
		} else {
			acc.SetProviders(infos)
			log.Info().Int("custom_providers", len(infos)).Msg("provider catalogue loaded from DB")
		}
	} else {
		log.Warn().Msg("DB disabled (no DATABASE_URL) — quota/usage_events writes will be dropped")
	}

	bifrostLogger := bifrost.NewDefaultLogger(schemas.LogLevelInfo)
	client, err := bifrost.Init(ctx, schemas.BifrostConfig{
		Account:         acc,
		InitialPoolSize: cfg.BifrostPoolSize,
		Logger:          bifrostLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("bifrost init failed: %w", err)
	}
	a.onClose(client.Shutdown)

	providers, _ := acc.GetConfiguredProviders()
	log.Info().Interface("providers", providers).Msg("bifrost initialised")

	var verifier *auth.Verifier
	extraIssuers, err := auth.ParseIssuers(cfg.AuthIssuers)
	if err != nil {
		return nil, fmt.Errorf("TIDE_GATEWAY_AUTH_ISSUERS: %w", err)
	}
	if !cfg.AuthDisabled {
		verifier, err = auth.NewConfiguredVerifier(ctx, cfg.JWKSURL, cfg.JWTIssuer, cfg.JWTAcceptIssuers, extraIssuers)
		if err != nil {
			return nil, fmt.Errorf("auth verifier init failed: %w", err)
		}
		if verifier == nil && cfg.AdminKey != "" {
			if verifier, err = auth.NewAdminOnlyVerifier(); err != nil {
				return nil, err
			}
		}
		if verifier == nil {
			return nil, errors.New("no way to authenticate callers: set TIDE_GATEWAY_ADMIN_KEY (32+ characters) or TIDE_GATEWAY_AUTH_ISSUERS; TIDE_GATEWAY_AUTH_DISABLED=1 is for a gateway listening on 127.0.0.1 only")
		}
		if cfg.AdminKey != "" {
			if err := verifier.SetAdminKey(cfg.AdminKey); err != nil {
				return nil, err
			}
		}
	} else if !config.ListensLocally(cfg.ListenAddr) {
		return nil, fmt.Errorf("authentication is off but the gateway listens on %q, reachable from the network: anyone could use the provider keys and the admin; listen on 127.0.0.1 or configure authentication", cfg.ListenAddr)
	}
	var localSignIn *auth.LocalSignIn
	if verifier != nil && config.ListensLocally(cfg.ListenAddr) {
		localSignIn = auth.NewLocalSignIn()
		verifier.SetLocalSignIn(localSignIn)
	}
	if verifier != nil {
		log.Info().
			Str("jwks_url", cfg.JWKSURL).
			Str("issuer", cfg.JWTIssuer).
			Strs("accept_issuers", cfg.JWTAcceptIssuers).
			Msg("auth verifier initialised")

		// Optional personal API keys. Off by default — strictly
		// additive. When enabled, the JWT verifier dispatches tokens
		// with the "sk-tide-" prefix to APIKeyVerifier instead.
		// JWT path is byte-for-byte unchanged in either case.
		if cfg.APIKeysEnabled && pool != nil {
			// pool is *db.Pool which embeds *pgxpool.Pool — pass the
			// embedded field so the auth package stays db-agnostic.
			akv, akErr := auth.NewAPIKeyVerifier(ctx, pool)
			if akErr != nil {
				return nil, fmt.Errorf("api key verifier init failed: %w", akErr)
			}
			verifier.SetAPIKey(akv)
			log.Info().Msg("personal API key auth enabled (sk-tide-* tokens)")
			a.onClose(akv.Close)
		}
	} else {
		log.Warn().Bool("disabled", cfg.AuthDisabled).Msg("auth NOT active (dev mode)")
	}

	var recorder *usage.Recorder
	var traceStore *traces.Store
	if pool != nil {
		usageWorkers := cfg.UsageWorkers
		if usageWorkers <= 0 {
			usageWorkers = 8
		}
		usageQueue := cfg.UsageQueueSize
		if usageQueue <= 0 {
			usageQueue = 65536
		}
		recorder = usage.NewRecorder(db.NewUsageRepo(pool), usageWorkers, usageQueue)
		if observe, stop, err := callspans.Start(ctx); err != nil {
			log.Warn().Err(err).Msg("model call traces are off: the OpenTelemetry exporter could not start")
		} else if observe != nil {
			recorder.Observe(observe)
			a.onClose(stopWithin("model call traces", stop))
			log.Info().Msg("model calls are exported as OpenTelemetry spans")
		}
		if cfg.Traces.Enabled {
			traceStore = traces.NewStore(pool, traces.Options{
				RetentionDays:    cfg.Traces.RetentionDays,
				QueueSize:        cfg.Traces.QueueSize,
				Workers:          cfg.Traces.Workers,
				BatchSize:        cfg.Traces.BatchSize,
				MaxSpansPerTrace: cfg.Traces.MaxSpansPerTrace,
				ContentQueue:     contentQueue(cfg.Traces),
				ContentMaxBytes:  cfg.Traces.ContentMaxBytes,
				VerifyAfter:      time.Duration(cfg.Traces.FailureVerifyDays) * 24 * time.Hour,
			})
			traceStore.Keep(ctx)
			recorder.Observe(func(e db.UsageEvent) { traceStore.Record([]traces.Span{traces.FromUsage(e)}) })
			a.onClose(traceStore.Shutdown)
			log.Info().Int("retention_days", cfg.Traces.RetentionDays).Bool("content", cfg.Traces.Content).Msg("traces are stored and shown in the dashboard")
		}
		a.onClose(recorder.Shutdown)
	}

	var credRepo *credentials.Repo
	var modelRepo *models.Repo
	var credCipher *credentials.Cipher
	if pool != nil && cfg.MasterKey != "" {
		cipher, cerr := credentials.NewCipher(cfg.MasterKey)
		if cerr != nil {
			return nil, fmt.Errorf("credentials cipher init failed: %w", cerr)
		}
		credCipher = cipher
		credRepo = credentials.NewRepo(pool, cipher, time.Duration(cfg.CredentialTTLSeconds)*time.Second)
		modelRepo = models.NewRepo(pool, 60*time.Second)
		modelRepo.ReloadSettings(ctx)
		log.Info().Msg("credentials + models repos initialised (db-resolved keys)")
	} else if pool != nil {
		log.Warn().Msg("MASTER_KEY missing — falling back to env-var keys only (no per-request credential resolution)")
	}

	// Per-user soft rate limiter. Defaults sized for sustained 5K req/s
	// per user (well above any legitimate UI burst); the hard quota
	// engine handles cross-window enforcement. Tune via
	// TIDE_GATEWAY_USER_RPS / _BURST when scaling out.
	limiter := ratelimit.New(cfg.UserRPS, cfg.UserBurst)

	// Pre-auth IP limiter. Throttles unauth'd traffic on the protected
	// routes BEFORE the JWT verifier runs, so a token-spray attack
	// can't exhaust JWKS lookups. Defaults sized for legitimate
	// browser bursts (multi-tab dashboards, retry storms).
	var ipLimiter *ratelimit.Limiter
	if cfg.PreAuthIPRPS > 0 && cfg.PreAuthIPBurst > 0 {
		ipLimiter = ratelimit.New(cfg.PreAuthIPRPS, cfg.PreAuthIPBurst)
		log.Info().
			Float64("rps", cfg.PreAuthIPRPS).
			Int("burst", cfg.PreAuthIPBurst).
			Bool("trust_proxy_headers", cfg.TrustProxyHeaders).
			Msg("pre-auth IP rate limiter active")
	}

	// Org-wide spend ceiling. The tracker is ALWAYS constructed, even
	// when no cap is set via env, so the admin dashboard can enable
	// enforcement at runtime via PUT /admin/cost-cap. Allow() short-
	// circuits to true when cap <= 0, so the hot-path cost stays at
	// one atomic load.
	globalCost := globalcost.New(
		cfg.GlobalCostCapUSD,
		globalcost.ParsePeriod(cfg.GlobalCostPeriod),
		pool,
	)
	if pool != nil {
		if hErr := globalCost.Hydrate(ctx); hErr != nil {
			log.Warn().Err(hErr).Msg("global cost hydrate failed; starting from 0")
		}
		globalCost.Start(ctx)
		a.onClose(stopWithin("global cost", globalCost.Sync))
	}
	if globalCost.Cap() > 0 {
		log.Info().
			Float64("cap_usd", globalCost.Cap()).
			Str("period", string(globalCost.Period())).
			Msg("global cost ceiling active")
	} else {
		log.Info().Msg("global cost ceiling tracker live but unconfigured (cap=0); admin can set via PUT /admin/cost-cap")
	}

	if pool != nil {
		background.RunPartitionKeeper(ctx, pool)
		background.RunRetentionKeeper(ctx, pool)
	}
	var datasetStore *datasets.Store
	if pool != nil {
		datasetStore = datasets.NewStore(pool)
		datasetStore.MaxEventsBytes = cfg.Datasets.MaxEventsBytes
	}
	var alertEngine *alerts.Engine
	if pool != nil {
		alertEngine = &alerts.Engine{
			Store:        alerts.NewStore(pool, credCipher),
			Interval:     cfg.Alerts.Interval,
			DashboardURL: cfg.Alerts.DashboardURL,
			TelegramAPI:  cfg.Alerts.TelegramAPI,
		}
		alertEngine.Run(ctx)
	}
	if pool != nil && credCipher != nil {
		background.RunOAuthRefresher(ctx, pool, credCipher, credRepo)
	}

	routes.SetCallMaxDuration(cfg.WriteTimeout)
	healthStore := routehealth.New()
	var proberCategories atomic.Pointer[categories.Store]
	if pool != nil && credCipher != nil {
		background.RunRouteProber(ctx, pool, credCipher, healthStore, func(category string) categories.Policy {
			if s := proberCategories.Load(); s != nil {
				return s.PolicyForCategorySlug(category)
			}
			return categories.DefaultPolicy
		})
		log.Info().Msg("route prober started (per-credential probes every 60s)")
	}

	var plansReg *quota.Registry
	var quotaEngine *quota.Engine
	if pool != nil {
		plansReg = quota.NewRegistry(pool, 30*time.Second, 5*time.Minute)
		if rerr := plansReg.ReloadPlans(ctx); rerr != nil {
			log.Warn().Err(rerr).Msg("plans reload failed (quota will be permissive until next reload)")
		}
		quotaEngine = quota.NewEngine(pool, plansReg)
		quotaEngine.SetFlushInterval(cfg.QuotaFlushInterval)
		if berr := quotaEngine.Boot(ctx); berr != nil {
			log.Warn().Err(berr).Msg("quota engine boot (in-memory seed from DB) failed")
		}
		quotaEngine.Start(ctx)
		engine := quotaEngine
		a.onClose(stopWithin("quota counters", func(c context.Context) error { engine.Stop(c); return nil }))
		log.Info().Msg("quota engine started (in-memory counters + sticky blocks)")
		// Periodic refresh of the provider catalogue + credential / model /
		// plan caches. Handles out-of-process mutations (SQL admin, other
		// replicas). Inline mutations through gateway-go already call
		// account.Reload() so this is the cross-instance heartbeat.
		background.RunConfigRefresher(ctx, credRepo, modelRepo, plansReg)
		// Postgres LISTEN for cross-instance cache invalidation. Mirrors
		// Python cluster_sync; works whether peers are Python or Go.
		// Note: categoryStore is created BELOW because it depends on
		// `pool`; we pass nil here and start a second listener-style
		// wiring after categoryStore is built. The block below replaces
		// this nil with the live store at boot.
	}

	// Credential-category catalogue + per-plan precomputed allowlist.
	// Hydrate eagerly so the very first request after boot sees the
	// strict tier gate (otherwise a free user might briefly call a
	// pro credential during the window before the cache fills).
	var categoryStore *categories.Store
	if pool != nil {
		categoryStore = categories.New(pool)
		proberCategories.Store(categoryStore)
		if hErr := categoryStore.Hydrate(ctx); hErr != nil {
			log.Warn().Err(hErr).Msg("category store hydrate failed (tier gate will fail open)")
		} else {
			log.Info().Msg("credential category store hydrated (tier gate active)")
		}
		// Safety net on top of the cluster_sync NOTIFY path: re-hydrate on a
		// fixed interval so an out-of-band change (e.g. a plan's
		// allowed_categories edited directly in SQL, which fires no NOTIFY)
		// self-heals within one period instead of staying stale until restart.
		categoryStore.StartAutoRefresh(ctx, 45*time.Second)
		log.Info().Dur("interval", 45*time.Second).Msg("category store auto-refresh started")
		// cluster_sync listener (now with the category store attached
		// so peer instances rebuild the allowlist on every category /
		// credential / plan change).
		var keys background.KeyInvalidator
		if verifier != nil && verifier.APIKey() != nil {
			keys = verifier.APIKey()
		}
		background.RunClusterSyncListener(ctx, pool, credRepo, modelRepo, plansReg, quotaEngine, categoryStore, keys)
		log.Info().Msg("cluster_sync listener up (Postgres LISTEN on 3 channels + category sync)")
	}

	// Load runtime-extensible normalisation quirks from the
	// gateway_provider_quirks table. Built-in rules already cover
	// every known provider; this layer lets operators ADD new quirks
	// (e.g. for a freshly-emerged provider) without rebuilding the
	// binary. Idempotent; safe to call again on NOTIFY.
	messagenorm.SetAppIdentity(cfg.AppURL, cfg.AppName)
	if pool != nil {
		if qerr := messagenorm.LoadDBQuirks(ctx, dbQuerierShim{pool: pool}); qerr != nil {
			log.Warn().Err(qerr).Msg("messagenorm: load db quirks failed (built-in rules still active)")
		}
	}

	exts, err := extension.Start(ctx, extension.Host{
		Config:   &cfg,
		DB:       pool,
		Quota:    quotaEngine,
		Plans:    plansReg,
		Datasets: datasetStore,
		OnClose:  func(name string, stop func(context.Context) error) { a.onClose(stopWithin(name, stop)) },
	})
	if err != nil {
		return nil, err
	}
	if names := extension.Names(); len(names) > 0 {
		log.Info().Strs("extensions", names).Msg("gateway extensions started")
	}

	var userDir *directory.Directory
	if pool != nil {
		userDir = directory.New(pool)
		userDir.Start(ctx)
		a.onClose(stopWithin("user directory", userDir.Stop))
	}

	var prices *pricecatalog.Checker
	if pool != nil {
		sources, err := pricecatalog.ParseSources(cfg.PriceCatalogs)
		if err != nil {
			return nil, fmt.Errorf("TIDE_GATEWAY_PRICE_CATALOGS: %w", err)
		}
		prices = &pricecatalog.Checker{DB: pool, Sources: sources, DriftPercent: cfg.PriceDriftPercent}
		prices.Run(ctx, cfg.PriceCheckInterval)
	}

	a.Server = server.New(cfg, server.Deps{
		Client:        account.NewClient(client, acc),
		Verifier:      verifier,
		LocalSignIn:   localSignIn,
		Limiter:       limiter,
		IPLimiter:     ipLimiter,
		Recorder:      recorder,
		Credentials:   credRepo,
		Models:        modelRepo,
		DB:            pool,
		Quota:         quotaEngine,
		Health:        healthStore,
		Plans:         plansReg,
		CredCipher:    credCipher,
		OAuthStore:    oauthflow.NewStore(),
		ResponseCache: responsecache.NewCache(5 * time.Minute),
		GlobalCost:    globalCost,
		Categories:    categoryStore,
		Extensions:    exts,
		Directory:     userDir,
		Prices:        prices,
		Traces:        traceStore,
		Alerts:        alertEngine,
		Datasets:      datasetStore,
	})

	ok = true
	return a, nil
}

// loadProviderInfos reads gateway_providers and returns the runtime info
// the DynamicAccount needs to register custom + native providers with the
// right base_url / compat.
func loadProviderInfos(ctx context.Context, pool *db.Pool) ([]account.ProviderInfo, error) {
	rows, err := pool.Query(ctx, `
		SELECT slug, COALESCE(compat, ''), COALESCE(base_url, ''), CAST(COALESCE(metadata, '{}'::jsonb) AS TEXT),
		       EXISTS (SELECT 1 FROM gateway_credentials c WHERE c.provider_slug = gateway_providers.slug)
		FROM gateway_providers
		WHERE archived_at IS NULL
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []account.ProviderInfo
	for rows.Next() {
		var slug, compat, baseURL, metadata string
		var hasCredential bool
		if err := rows.Scan(&slug, &compat, &baseURL, &metadata, &hasCredential); err != nil {
			continue
		}
		var meta struct {
			InlineCost       bool `json:"inline_cost"`
			KeepCacheControl bool `json:"keep_cache_control"`
		}
		_ = json.Unmarshal([]byte(metadata), &meta)
		out = append(out, account.ProviderInfo{
			Slug:             slug,
			HasCredential:    hasCredential,
			Compat:           compat,
			BaseURL:          baseURL,
			InlineCost:       meta.InlineCost || account.ReportsCostInline(baseURL),
			KeepCacheControl: meta.KeepCacheControl || account.TakesCacheMarkers(baseURL),
		})
	}
	return out, rows.Err()
}

func registerProviders(acc *account.StaticAccount) {
	add := func(provider schemas.ModelProvider, env string, models []string) {
		if err := acc.AddFromEnv(provider, env, models); err != nil {
			log.Info().
				Str("provider", string(provider)).
				Str("env_var", env).
				Msg("provider skipped (env var not set)")
		} else {
			log.Info().
				Str("provider", string(provider)).
				Strs("models", models).
				Msg("provider registered")
		}
	}
	add(schemas.Anthropic, "ANTHROPIC_API_KEY", []string{"claude-haiku-4-5", "claude-sonnet-4-6", "claude-opus-4-7"})
	add(schemas.OpenAI, "OPENAI_API_KEY", []string{"gpt-5-mini", "gpt-5", "gpt-4o-mini", "gpt-4o"})
}

// dbQuerierShim adapts *db.Pool to messagenorm.DBQuerier so the
// loader stays a leaf package without pgx imports.
type dbQuerierShim struct {
	pool *db.Pool
}

func (d dbQuerierShim) Query(ctx context.Context, sql string, args ...any) (messagenorm.DBRows, error) {
	rows, err := d.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return dbRowsShim{rows: rows}, nil
}

type dbRowsShim struct {
	rows interface {
		Next() bool
		Scan(...any) error
		Close()
		Err() error
	}
}

func (s dbRowsShim) Next() bool          { return s.rows.Next() }
func (s dbRowsShim) Scan(d ...any) error { return s.rows.Scan(d...) }
func (s dbRowsShim) Close()              { s.rows.Close() }
func (s dbRowsShim) Err() error          { return s.rows.Err() }

func contentQueue(t config.TracesConfig) int {
	if !t.Content {
		return 0
	}
	return t.ContentQueue
}
