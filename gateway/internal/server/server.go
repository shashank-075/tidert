package server

import (
	"context"
	"github.com/tidert/tidert/gateway/internal/alerts"
	"github.com/tidert/tidert/gateway/internal/datasets"
	"github.com/tidert/tidert/gateway/internal/evals"
	"net/http"
	"net/http/pprof"
	"strings"

	"github.com/go-chi/chi/v5"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/rs/zerolog/log"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/billing"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/directory"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/oauthflow"
	"github.com/tidert/tidert/gateway/internal/pricecatalog"
	"github.com/tidert/tidert/gateway/internal/products"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/ratelimit"
	"github.com/tidert/tidert/gateway/internal/responsecache"
	"github.com/tidert/tidert/gateway/internal/routehealth"
	mw "github.com/tidert/tidert/gateway/internal/server/middleware"
	"github.com/tidert/tidert/gateway/internal/server/routes"
	"github.com/tidert/tidert/gateway/internal/traces"
	"github.com/tidert/tidert/gateway/internal/usage"
)

type Deps struct {
	Client        *bifrost.Bifrost
	Verifier      *auth.Verifier
	Limiter       *ratelimit.Limiter
	IPLimiter     *ratelimit.Limiter
	Recorder      *usage.Recorder
	Credentials   *credentials.Repo
	Models        *models.Repo
	DB            *db.Pool
	Quota         *quota.Engine
	Plans         *quota.Registry
	CredCipher    *credentials.Cipher
	OAuthStore    *oauthflow.Store
	ResponseCache *responsecache.Cache
	Health        *routehealth.Store
	GlobalCost    *globalcost.Tracker
	Categories    *categories.Store
	Stripe        *billing.Service
	Products      *products.Store
	Directory     *directory.Directory
	Prices        *pricecatalog.Checker
	Traces        *traces.Store
	Alerts        *alerts.Engine
	Datasets      *datasets.Store
	Evals         *evals.Store
}

type Server struct {
	httpServer *http.Server
	router     chi.Routes
	cfg        config.Config
	deps       Deps
}

func New(cfg config.Config, deps Deps) *Server {
	r := chi.NewRouter()

	r.Use(mw.Recovery)
	r.Use(mw.RequestLogger)
	r.Use(metrics.HTTPMiddleware)
	r.Use(mw.CORS(cfg.CORSAllowOrigins))
	r.Use(mw.MaxBody(cfg.MaxRequestBytes))

	r.Get("/healthz", routes.Healthz)
	if deps.DB != nil {
		health := &routes.HealthHandler{DB: deps.DB}
		r.Get("/readyz", health.Readyz)
	} else {
		r.Get("/readyz", routes.ReadyzPlain)
	}
	if cfg.MetricsToken != "" || cfg.MetricsPublic {
		r.With(mw.RequireBearer(cfg.MetricsToken)).Method(http.MethodGet, "/metrics", metrics.Handler())
	}

	// pprof — opt-in via TIDE_GATEWAY_PPROF=1. Used to capture CPU
	// profiles for Profile-Guided Optimization builds; see
	// cmd/gateway/PGO.md. NEVER leave on in prod.
	if cfg.PProfEnabled {
		r.HandleFunc("/debug/pprof/", pprof.Index)
		r.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		r.HandleFunc("/debug/pprof/profile", pprof.Profile)
		r.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		r.HandleFunc("/debug/pprof/trace", pprof.Trace)
		r.Handle("/debug/pprof/goroutine", pprof.Handler("goroutine"))
		r.Handle("/debug/pprof/heap", pprof.Handler("heap"))
		r.Handle("/debug/pprof/allocs", pprof.Handler("allocs"))
		r.Handle("/debug/pprof/block", pprof.Handler("block"))
		r.Handle("/debug/pprof/mutex", pprof.Handler("mutex"))
		log.Warn().Msg("pprof endpoints enabled at /debug/pprof/* — DO NOT use in prod")
	}

	chatHandler := &routes.ChatHandler{
		Content:       contentSink(deps.Traces),
		Client:        deps.Client,
		Recorder:      deps.Recorder,
		Credentials:   deps.Credentials,
		Models:        deps.Models,
		Quota:         deps.Quota,
		Plans:         deps.Plans,
		Categories:    deps.Categories,
		ResponseCache: deps.ResponseCache,
		Health:        deps.Health,
		GlobalCost:    deps.GlobalCost,
		Products:      deps.Products,
	}

	userRoutes := &routes.UserHandler{
		MaxDays: cfg.AnalyticsMaxDays,
		Models:  deps.Models,
		DB:      deps.DB,
		Plans:   deps.Plans,
		Quota:   deps.Quota,
	}

	countTokensHandler := routes.NewCountTokensHandler(deps.Credentials, deps.Models)

	tracesHandler := &routes.TracesHandler{
		Store:         deps.Traces,
		Limits:        traces.Limits{MaxAttributes: cfg.Traces.MaxAttributes, MaxValueBytes: cfg.Traces.MaxValueBytes, MaxEvents: cfg.Traces.MaxEvents},
		MaxBodyBytes:  cfg.Traces.MaxBodyBytes,
		RetentionDays: cfg.Traces.RetentionDays,
	}
	alertsHandler := &routes.AlertsHandler{Engine: deps.Alerts, TracesEnabled: deps.Traces != nil}
	datasetsHandler := &routes.DatasetsHandler{Store: deps.Datasets}
	evalsHandler := &routes.EvalsHandler{Store: deps.Evals}

	// Personal API keys handler. Mounted ONLY if the feature is enabled
	// (cfg.APIKeysEnabled). Routes are added inside the auth-protected
	// group below so a Bearer JWT (or an existing API key) is required.
	apiKeysRoutes := &routes.APIKeysHandler{
		DB:             deps.DB,
		APIKeyVerifier: deps.Verifier.APIKey(),
	}

	adminRoutes := &routes.AdminHandler{
		MaxDays:       cfg.AnalyticsMaxDays,
		DB:            deps.DB,
		Plans:         deps.Plans,
		Engine:        deps.Quota,
		Cipher:        deps.CredCipher,
		Health:        deps.Health,
		Categories:    deps.Categories,
		ResponseCache: deps.ResponseCache,
	}
	tracesHandler.RequireAdmin = adminRoutes.RequireAdmin
	alertsHandler.RequireAdmin = adminRoutes.RequireAdmin
	datasetsHandler.RequireAdmin = adminRoutes.RequireAdmin
	evalsHandler.RequireAdmin = adminRoutes.RequireAdmin

	adminWrites := &routes.AdminWritesHandler{
		AdminHandler: adminRoutes,
		Credentials:  deps.Credentials,
		Cipher:       deps.CredCipher,
	}

	diagRoutes := &routes.DiagHandler{
		AdminHandler: adminRoutes,
		Credentials:  deps.Credentials,
		Models:       deps.Models,
		Client:       deps.Client,
	}

	oauthRoutes := &routes.OAuthHandler{
		AdminHandler: adminRoutes,
		Store:        deps.OAuthStore,
		Cipher:       deps.CredCipher,
		Credentials:  deps.Credentials,
	}

	costCapRoutes := &routes.AdminCostCapHandler{
		AdminHandler: adminRoutes,
		Tracker:      deps.GlobalCost,
	}

	categoryRoutes := &routes.AdminCategoriesHandler{
		AdminHandler: adminRoutes,
		Store:        deps.Categories,
	}

	modelsByCatRoutes := &routes.AdminModelsByCategoryHandler{
		AdminHandler: adminRoutes,
		Store:        deps.Categories,
		Credentials:  deps.Credentials,
	}

	quirkRoutes := &routes.AdminProviderQuirksHandler{
		AdminHandler: adminRoutes,
	}

	audioRoutes := &routes.AudioHandler{
		Models:      deps.Models,
		Credentials: deps.Credentials,
		Recorder:    deps.Recorder,
		Quota:       deps.Quota,
	}

	billingRoutes := &routes.BillingHandler{
		DB:     deps.DB,
		Plans:  deps.Plans,
		Quota:  deps.Quota,
		Stripe: deps.Stripe,
	}
	projectRoutes := &routes.ProjectsHandler{
		DB:             deps.DB,
		Billing:        billingRoutes,
		APIKeyVerifier: deps.Verifier.APIKey(),
		KeysEnabled:    cfg.APIKeysEnabled,
		Quota:          deps.Quota,
	}
	productRoutes := &routes.ProductBillingHandler{Billing: billingRoutes, Products: deps.Products, Secret: cfg.ServiceSecret()}
	billingRoutes.Products = productRoutes

	// Stripe webhook — PUBLIC (no RequireAuth): Stripe authenticates via
	// the signature header, verified against the signing secret. Must
	// read the raw body, so it stays off the admin/auth groups entirely.
	if deps.DB != nil {
		r.Post("/webhooks/stripe", billingRoutes.Webhook)
		// Plan catalog — PUBLIC (no RequireAuth): the purchasable options are
		// not user-specific, so the marketing pricing page can render the real
		// Stripe prices/products without a session. Every other /v1/billing/*
		// endpoint stays behind RequireAuth (they read the caller's customer).
		r.Get("/v1/billing/plans", billingRoutes.ListPlans)
		r.Get("/v1/billing/products/{product}/plans", productRoutes.Plans)
		r.Get("/v1/internal/products/{product}/users/{user_id}", productRoutes.InternalState)
		r.Get("/v1/internal/products/{product}/subscriptions", productRoutes.InternalList)
		r.Post("/v1/internal/products/{product}/grant", productRoutes.InternalGrant)
		r.Post("/v1/internal/products/{product}/users/{user_id}/extend-trial", productRoutes.InternalExtendTrial)
	}

	r.Group(func(pr chi.Router) {
		// IP rate limit FIRST — runs before the JWT verifier so an
		// unauth'd flood can't exhaust the JWKS lookup path.
		if deps.IPLimiter != nil {
			pr.Use(mw.RateLimitByIPWithServiceProof(deps.IPLimiter, cfg.TrustProxyHeaders, cfg.ServiceSecret()))
		}
		if deps.Verifier != nil && !cfg.AuthDisabled {
			pr.Use(mw.RequireAuth(deps.Verifier, cfg.ServiceSecret()))
		}
		if deps.Directory != nil {
			pr.Use(mw.RecordUser(deps.Directory))
		}
		if deps.Limiter != nil {
			pr.Use(mw.RateLimit(deps.Limiter))
		}
		// Per-API-key rate limit. No-op on JWT principals (session has
		// no key ID). Stacks AFTER per-user RateLimit — strictest of
		// IP / user / key wins. Same Limiter instance as per-user
		// because the budget is the same dimension (rps/burst); the
		// key dimension is just a different cardinality.
		if deps.Limiter != nil {
			pr.Use(mw.RateLimitByAPIKey(deps.Limiter))
		}
		// Global org-wide spend cap on every chat call. Returns 402
		// when the running monthly/daily total reaches the cap.
		// Scope gate: API-key principals must carry "chat:write".
		// JWT principals bypass the scope check (see RequireScope doc).
		chatChain := pr.With(mw.EnforceGlobalCost(deps.GlobalCost), mw.RequireScope("chat:write"))
		if deps.Quota != nil {
			chatChain.With(mw.RequireQuota(deps.Quota, deps.Products)).Post("/v1/chat/completions", chatHandler.ChatCompletions)
		} else {
			chatChain.Post("/v1/chat/completions", chatHandler.ChatCompletions)
		}
		if deps.Traces != nil {
			pr.With(mw.RequireScope("chat:write")).Post("/v1/traces", tracesHandler.Ingest)
			pr.With(mw.RequireScope("chat:write")).Post("/v1/feedback", tracesHandler.SendFeedback)
		}
		if deps.Evals != nil {
			runner := pr.With(evalsHandler.OnlyRunners)
			runner.Post("/v1/evals/claim", evalsHandler.Claim)
			runner.Get("/v1/evals/runs/{id}", evalsHandler.Get)
			runner.Get("/v1/evals/runs/{id}/cases/{case_id}/source", evalsHandler.Source)
			runner.Post("/v1/evals/runs/{id}/cases/{case_id}/start", evalsHandler.CaseStarted)
			runner.Post("/v1/evals/runs/{id}/cases/{case_id}/finish", evalsHandler.CaseFinished)
			runner.Post("/v1/evals/runs/{id}/finish", evalsHandler.Finish)
		}
		countTokensChain := pr.With(mw.RequireScope("count_tokens:write"))
		countTokensChain.Post("/v1/count_tokens", countTokensHandler.CountTokens)
		// Read-side endpoints — API-key principals need "models:read".
		readChain := pr.With(mw.RequireScope("models:read"))
		readChain.Get("/v1/models", userRoutes.ListModels)
		// Personal-usage endpoints — gated on "usage:read".
		usageChain := pr.With(mw.RequireScope("usage:read"))
		usageChain.Get("/v1/quota/me", userRoutes.QuotaMe)
		usageChain.Get("/v1/usage/me", userRoutes.UsageMe)
		usageChain.Get("/v1/usage/me/apps", userRoutes.UsageMeApps)
		usageChain.Get("/v1/usage/me/forecast", userRoutes.UsageMeForecast)
		usageChain.Get("/v1/usage/me/sessions", userRoutes.UsageMeSessions)
		usageChain.Get("/v1/usage/me/requests", userRoutes.UsageMeRequests)
		// OpenRouter-compat surface. auth/key + credits answer "who am I"
		// and "what's my balance" without any scope: a programmatic
		// caller must always be able to introspect itself. generation
		// returns per-event metadata for an event the caller owns — same
		// scope as the rest of /v1/usage/* by definition.
		pr.Get("/v1/auth/key", userRoutes.AuthKey)
		pr.Get("/v1/credits", userRoutes.Credits)
		usageChain.Get("/v1/generation", userRoutes.Generation)
		// Legacy /v1/completions (text-only prompt → chat under the hood).
		// Same quota gate as /v1/chat/completions — this route dispatches
		// the exact same LLM pipeline, so an over-quota user must not slip
		// through the legacy door. RequireQuota no-ops when Quota is nil.
		pr.With(mw.RequireScope("chat:write"), mw.RequireQuota(deps.Quota, deps.Products)).
			Post("/v1/completions", chatHandler.Completions)

		// Audio — distinct scope so a "chat:write" key alone can't burn
		// audio quota. Quota-gated too: audio_seconds/transcriptions are
		// enforced plan metrics.
		pr.With(mw.RequireScope("audio:write"), mw.RequireQuota(deps.Quota, deps.Products)).
			Post("/v1/audio/transcriptions", audioRoutes.Transcriptions)

		if cfg.ModalProxyURL != "" {
			if mp, err := routes.NewModalProxyHandler(cfg.ModalProxyURL); err == nil {
				modalAudio := pr.With(mw.RequireScope("audio:write"), mw.RequireQuota(deps.Quota, deps.Products))
				modalImages := pr.With(mw.RequireScope("images:write"), mw.RequireQuota(deps.Quota, deps.Products))
				modalVideos := pr.With(mw.RequireScope("videos:write"), mw.RequireQuota(deps.Quota, deps.Products))
				modalDecisions := pr.With(mw.RequireScope("decisions:write"), mw.RequireQuota(deps.Quota, deps.Products))
				modalRealtime := pr.With(mw.RequireScope("realtime:write"))
				modalAudio.Post("/v1/audio/speech", mp.ServeHTTP)
				modalAudio.Post("/v1/audio/translations", mp.ServeHTTP)
				modalImages.Post("/v1/images/generations", mp.ServeHTTP)
				modalImages.Post("/v1/images/edits", mp.ServeHTTP)
				modalVideos.Post("/v1/videos/generations", mp.ServeHTTP)
				modalDecisions.Post("/v1/decisions", mp.ServeHTTP)
				modalRealtime.Get("/v1/realtime", mp.ServeHTTP)
				log.Info().Str("target", cfg.ModalProxyURL).Msg("modal proxy active for 7 routes")
			} else {
				log.Warn().Err(err).Msg("modal proxy init failed; audio/image/video/realtime paths will 404")
			}
		}

		// Personal API keys CRUD. Registered only when the feature flag
		// is on. If off, these paths return 404 (not registered).
		// API-key principals can list (read) but NOT create/revoke their
		// own keys via another key — a key cannot mint a key, only a
		// JWT-authenticated user can (key-management = session-only).
		if cfg.APIKeysEnabled && deps.DB != nil {
			pr.With(mw.RequireScope("keys:manage")).Post("/v1/api-keys", apiKeysRoutes.Create)
			pr.With(mw.RequireScope("keys:read")).Get("/v1/api-keys", apiKeysRoutes.List)
			pr.With(mw.RequireScope("keys:manage")).Delete("/v1/api-keys/{id}", apiKeysRoutes.Revoke)
			pr.With(mw.RequireScope("keys:manage")).Post("/v1/api-keys/{id}/rotate", apiKeysRoutes.Rotate)
			pr.With(mw.RequireScope("keys:read")).Get("/v1/api-keys/{id}/stats", apiKeysRoutes.Stats)
		}

		// Billing (Stripe). Session-authenticated user endpoints — a
		// JWT principal is required (the handlers 401 without one). No
		// scope gate: managing your own subscription is always allowed.
		if deps.DB != nil {
			// /v1/billing/plans is registered PUBLICLY above (catalog data).
			pr.Post("/v1/billing/checkout", billingRoutes.CreateCheckout)
			pr.Post("/v1/billing/topup", billingRoutes.CreateTopup)
			pr.Post("/v1/billing/change-plan", billingRoutes.ChangePlan)
			pr.Post("/v1/billing/portal", billingRoutes.CreatePortal)
			pr.Get("/v1/billing/subscription", billingRoutes.GetSubscription)
			pr.Get("/v1/billing/payment-method", billingRoutes.PaymentMethod)
			pr.Get("/v1/billing/invoices", billingRoutes.Invoices)
			pr.Post("/v1/billing/cancel", billingRoutes.Cancel)
			pr.Post("/v1/billing/cancel-now", billingRoutes.CancelNow)
			pr.Post("/v1/billing/resume", billingRoutes.Resume)
			pr.Get("/v1/billing/products/me", productRoutes.Mine)
			pr.Get("/v1/billing/products/{product}/me", productRoutes.Me)
			pr.Post("/v1/billing/products/{product}/checkout", productRoutes.Checkout)

			// Published projects: prepaid account of a creator's project.
			pr.Put("/v1/projects/{project_id}/account", projectRoutes.EnsureAccount)
			pr.Get("/v1/projects/{project_id}/account", projectRoutes.GetAccount)
			pr.Put("/v1/projects/{project_id}/mode", projectRoutes.SetMode)
			pr.Post("/v1/projects/{project_id}/keys", projectRoutes.CreateKey)
			pr.Delete("/v1/projects/{project_id}/keys/{key_id}", projectRoutes.RevokeKey)
			pr.Post("/v1/projects/{project_id}/topup", projectRoutes.Topup)
			pr.Get("/v1/projects/{project_id}/usage", projectRoutes.Usage)
		}
	})

	if deps.DB != nil {
		r.Group(func(pr chi.Router) {
			if deps.Verifier != nil && !cfg.AuthDisabled {
				pr.Use(mw.RequireAuth(deps.Verifier, cfg.ServiceSecret()))
			}
			// Emit a Postgres NOTIFY after every successful admin mutation
			// so peer instances reload their caches within milliseconds
			// (the 30 s periodic refresh remains as the safety net).
			pr.Use(mw.NotifyOnWrite(deps.DB))
			pr.Get("/admin/providers", adminRoutes.ListProviders)
			pr.Get("/admin/credentials", adminRoutes.ListCredentials)
			pr.Get("/admin/models", adminRoutes.ListModels)
			pr.Get("/admin/quota/plans", adminRoutes.ListPlans)
			pr.Get("/admin/quota/users/{user_id}", adminRoutes.UserQuotaState)
			if deps.Traces != nil {
				pr.Get("/admin/traces", tracesHandler.List)
				pr.Get("/admin/traces/stats", tracesHandler.Stats)
				pr.Get("/admin/traces/tools", tracesHandler.Tools)
				pr.Get("/admin/traces/failures", tracesHandler.Failures)
				pr.Get("/admin/traces/failures/occurrences", tracesHandler.FailureOccurrences)
				pr.Put("/admin/traces/failures/state", tracesHandler.SetFailureState)
				pr.Get("/admin/traces/{trace_id}", tracesHandler.Get)
				pr.Get("/admin/traces/{trace_id}/content/{span_id}", tracesHandler.Content)
				pr.Get("/admin/traces/{trace_id}/feedback", tracesHandler.ListFeedback)
				pr.Get("/admin/feedback", tracesHandler.ListFeedback)
				pr.Get("/admin/feedback/summary", tracesHandler.FeedbackSummary)
			}
			if deps.Alerts != nil {
				pr.With(alertsHandler.OnlyAdmins).Get("/admin/alerts", alertsHandler.Overview)
				pr.With(alertsHandler.OnlyAdmins).Get("/admin/alerts/events", alertsHandler.Events)
			}
			if deps.Datasets != nil {
				pr.With(datasetsHandler.OnlyAdmins).Get("/admin/datasets", datasetsHandler.List)
				pr.With(datasetsHandler.OnlyAdmins).Get("/admin/datasets/{id}", datasetsHandler.Get)
				pr.With(datasetsHandler.OnlyAdmins).Get("/admin/datasets/{id}/cases", datasetsHandler.Cases)
				pr.With(datasetsHandler.OnlyAdmins).Get("/admin/datasets/{id}/cases/{case_id}", datasetsHandler.Case)
				pr.With(datasetsHandler.OnlyAdmins).Get("/admin/datasets/{id}/cases/{case_id}/events", datasetsHandler.Events)
			}
			if deps.Evals != nil {
				pr.With(evalsHandler.OnlyAdmins).Get("/admin/evals/estimate", evalsHandler.Estimate)
				pr.With(evalsHandler.OnlyAdmins).Get("/admin/evals/runs", evalsHandler.List)
				pr.With(evalsHandler.OnlyAdmins).Get("/admin/evals/runs/{id}", evalsHandler.Get)
				pr.With(evalsHandler.OnlyAdmins).Get("/admin/evals/runs/{id}/cases/{case_id}", evalsHandler.Compare)
			}
			pr.Get("/admin/usage/summary", adminRoutes.UsageSummaryV2)
			pr.Get("/admin/usage/timeline", adminRoutes.UsageTimelineV2)
			pr.Get("/admin/metrics", routes.AdminMetricsHandler)
			pr.Get("/admin/usage/top-users", adminRoutes.UsageTopUsersV2)
			pr.Get("/admin/usage/top-providers", adminRoutes.UsageTopProviders)
			pr.Get("/admin/usage/top-models", adminRoutes.UsageTopModels)
			pr.Get("/admin/usage/by-month", adminRoutes.UsageByMonth)
			pr.Get("/admin/usage/latency-stats", adminRoutes.UsageLatencyStats)
			pr.Get("/admin/usage/error-breakdown", adminRoutes.UsageErrorBreakdown)
			pr.Get("/admin/usage/timeline-stacked", adminRoutes.UsageTimelineStacked)
			pr.Get("/admin/usage/hourly-heatmap", adminRoutes.UsageHourlyHeatmap)
			pr.Get("/admin/usage/cache-stats", adminRoutes.UsageCacheStats)
			pr.Get("/admin/usage/failover-stats", adminRoutes.UsageFailoverStats)
			pr.Get("/admin/usage/served-by", adminRoutes.UsageServedBy)
			pr.Get("/admin/usage/truncation-stats", adminRoutes.UsageTruncationStats)
			pr.Get("/admin/usage/by-app", adminRoutes.UsageByApp)
			pr.Get("/admin/usage/by-app/{app_id}/users", adminRoutes.UsageByAppUsers)
			pr.Get("/admin/usage/by-app/{app_id}/agents", adminRoutes.UsageByAppAgents)
			pr.Get("/admin/usage/by-user/{user_id}/apps", adminRoutes.UsageByUserApps)
			pr.Get("/admin/usage/sessions/{session_id}", adminRoutes.UsageSessionByID)
			pr.Get("/admin/usage/runs/{run_id}", adminRoutes.UsageRunByID)
			pr.Get("/admin/usage/requests", adminRoutes.UsageRequestsList)
			pr.Get("/admin/usage/live", adminRoutes.UsageLive)
			pr.Get("/admin/usage/forecast/{user_id}", adminRoutes.UsageForecast)
			pr.Get("/admin/usage/conversations", adminRoutes.UsageConversations)
			pr.Get("/admin/usage/sessions", adminRoutes.UsageSessionsList)
			pr.Get("/admin/usage/versions", adminRoutes.UsageByVersion)
			pr.Get("/admin/experiments", adminRoutes.ListExperiments)
			pr.Get("/admin/experiments/{experiment}", adminRoutes.GetExperiment)
			pr.Get("/admin/usage/anomalies", adminRoutes.UsageAnomalies)
			pr.Get("/admin/usage/pivot", adminRoutes.UsagePivot)
			pr.Get("/admin/usage/compare-aliases", adminRoutes.UsageCompareAliases)
			pr.Get("/admin/usage/top-users-month", adminRoutes.UsageTopUsersMonth)
			pr.Get("/admin/audit/timeline", adminRoutes.AuditTimeline)
			pr.Get("/admin/usage/live/sessions", adminRoutes.UsageLiveSessions)
			// Live dispatch state, straight from memory. No database, nothing
			// added to the hot path - see admin_live.go.
			pr.Get("/admin/live", adminRoutes.LiveStream)
			pr.Get("/admin/live/snapshot", adminRoutes.LiveSnapshot)
			pr.Get("/admin/users/{user_id}/quota-state", adminRoutes.UsersQuotaState)
			pr.Get("/admin/users", adminRoutes.ListUsers)
			pr.Get("/admin/users/{user_id}", adminRoutes.GetUser)
			pr.Get("/admin/diag/system", adminRoutes.DiagSystem)

			// Admin API keys: list all keys across users with usage
			// aggregates + cross-user revocation.
			if cfg.APIKeysEnabled && deps.DB != nil {
				pr.Get("/admin/api-keys", apiKeysRoutes.AdminList)
				pr.Delete("/admin/api-keys/{id}", apiKeysRoutes.AdminRevoke)
			}

			if deps.Alerts != nil {
				pr.With(alertsHandler.OnlyAdmins).Post("/admin/alerts/channels", alertsHandler.AddChannel)
				pr.With(alertsHandler.OnlyAdmins).Delete("/admin/alerts/channels/{id}", alertsHandler.DeleteChannel)
				pr.With(alertsHandler.OnlyAdmins).Post("/admin/alerts/channels/{id}/test", alertsHandler.TestChannel)
				pr.With(alertsHandler.OnlyAdmins).Post("/admin/alerts/rules", alertsHandler.AddRule)
				pr.With(alertsHandler.OnlyAdmins).Patch("/admin/alerts/rules/{id}", alertsHandler.UpdateRule)
				pr.With(alertsHandler.OnlyAdmins).Delete("/admin/alerts/rules/{id}", alertsHandler.DeleteRule)
				pr.With(alertsHandler.OnlyAdmins).Post("/admin/alerts/rules/{id}/check", alertsHandler.CheckRule)
			}
			if deps.Datasets != nil {
				pr.With(datasetsHandler.OnlyAdmins).Post("/admin/datasets", datasetsHandler.Create)
				pr.With(datasetsHandler.OnlyAdmins).Patch("/admin/datasets/{id}", datasetsHandler.Update)
				pr.With(datasetsHandler.OnlyAdmins).Delete("/admin/datasets/{id}", datasetsHandler.Delete)
				pr.With(datasetsHandler.OnlyAdmins).Post("/admin/datasets/{id}/cases", datasetsHandler.AddCase)
				pr.With(datasetsHandler.OnlyAdmins).Delete("/admin/datasets/{id}/cases/{case_id}", datasetsHandler.DeleteCase)
				pr.With(datasetsHandler.OnlyAdmins).Put("/admin/datasets/{id}/cases/{case_id}/events", datasetsHandler.PutEvents)
			}
			if deps.Evals != nil {
				pr.With(evalsHandler.OnlyAdmins).Post("/admin/evals/runs", evalsHandler.Create)
				pr.With(evalsHandler.OnlyAdmins).Post("/admin/evals/runs/{id}/stop", evalsHandler.Stop)
			}
			if deps.Traces != nil {
				pr.Post("/admin/traces/{trace_id}/feedback", tracesHandler.AddNote)
				pr.Patch("/admin/feedback/{id}", tracesHandler.ReviewFeedback)
				pr.Delete("/admin/feedback/{id}", tracesHandler.DeleteFeedback)
			}
			pr.Post("/admin/experiments/{experiment}/sessions", adminRoutes.AddExperimentSession)
			pr.Delete("/admin/experiments/{experiment}/sessions/{session}", adminRoutes.RemoveExperimentSession)
			pr.Post("/admin/providers", adminWrites.CreateProvider)
			pr.Patch("/admin/providers/{slug}", adminWrites.PatchProvider)
			pr.Delete("/admin/providers/{slug}", adminWrites.ArchiveProvider)

			pr.Post("/admin/models", adminWrites.CreateModel)
			pr.Patch("/admin/models/{alias}", adminWrites.PatchModel)
			// DELETE = soft-archive (models are tied to billing history, never
			// hard-deleted by default). Explicit sub-routes for unarchive and a
			// guarded hard-delete (refused when the model has consumption).
			pr.Delete("/admin/models/{alias}", adminWrites.ArchiveModel)
			pr.Post("/admin/models/{alias}/unarchive", adminWrites.UnarchiveModel)
			pr.Delete("/admin/models/{alias}/hard", adminWrites.DeleteModel)

			pr.Post("/admin/credentials", adminWrites.CreateCredential)
			pr.Patch("/admin/credentials/{cred_id}", adminWrites.PatchCredential)
			pr.Delete("/admin/credentials/{cred_id}", adminWrites.DeleteCredential)

			pr.Post("/admin/quota/plans", adminWrites.CreatePlan)
			pr.Put("/admin/quota/plans/{plan_id}", adminWrites.PutPlan)
			pr.Delete("/admin/quota/plans/{plan_id}", adminWrites.DeletePlan)

			pr.Put("/admin/quota/users/{user_id}", adminWrites.AssignUserPlan)
			pr.Delete("/admin/quota/users/{user_id}", adminWrites.DeleteUserPlan)
			pr.Put("/admin/quota/users/{user_id}/overage", adminWrites.PutUserOverage)
			pr.Delete("/admin/quota/users/{user_id}/overage", adminWrites.DeleteUserOverage)
			// USD overage WALLET: cash on top of the plan, drained after the
			// plan limit, persists across cycles. This is the model the
			// dashboard uses; the two routes above are the legacy ceiling bump.
			pr.Post("/admin/quota/users/{user_id}/wallet", adminWrites.CreditUserWallet)
			pr.Get("/admin/quota/users/{user_id}/plan", adminRoutes.GetUserPlan)

			// Stripe price -> plan mapping (seeded once prices exist in the
			// Stripe dashboard).
			pr.Get("/admin/billing/price-map", adminWrites.ListStripePriceMap)
			pr.Put("/admin/billing/price-map", adminWrites.PutStripePriceMap)

			pr.Get("/admin/providers/{slug}", adminRoutes.GetProvider)
			pr.Get("/admin/providers/{slug}/upstream-models", adminRoutes.ProviderUpstreamModels)
			pr.Get("/admin/models/{alias}", adminRoutes.GetModelByAlias)
			pr.Get("/admin/quota/plans/{plan_id}", adminRoutes.GetPlan)
			pr.Get("/admin/credentials/{cred_id}", adminRoutes.GetCredential)
			pr.Get("/admin/credentials/health", adminRoutes.CredentialsHealth)
			pr.Get("/admin/credentials/{cred_id}/health", adminRoutes.CredentialHealthByID)
			pr.Post("/admin/credentials/{cred_id}/rotate", adminWrites.RotateCredential)

			pr.Get("/admin/routes", adminWrites.ListRoutes)
			pr.Post("/admin/routes", adminWrites.CreateRoute)
			pr.Patch("/admin/routes/{route_id}", adminWrites.PatchRoute)
			pr.Delete("/admin/routes/{route_id}", adminWrites.DeleteRoute)
			pr.Post("/admin/routes/{route_id}/promote", adminWrites.PromoteRoute)
			pr.Post("/admin/routes/{route_id}/unblock", adminWrites.UnblockRoute)
			pr.Put("/admin/routes/{alias}", adminWrites.PutRouteByAlias)

			pr.Get("/admin/settings/runtime", adminRoutes.RuntimeSettings)
			pr.Put("/admin/settings/runtime", adminWrites.PutRuntimeSettings)

			pr.Post("/admin/diag/credentials/{cred_id}/test", diagRoutes.TestCredential)
			pr.Post("/admin/diag/routes/{route_id}/test", diagRoutes.TestRoute)
			pr.Post("/admin/diag/routes/{route_id}/probe", diagRoutes.ProbeRoute)
			pr.Post("/admin/diag/quick-chat", diagRoutes.QuickChat)
			pr.Post("/admin/diag/quick-transcribe", diagRoutes.QuickTranscribe)
			pr.Post("/admin/diag/refresh-cache", diagRoutes.RefreshCache)
			pricingRoutes := &routes.PricingHandler{AdminHandler: adminRoutes, Checker: deps.Prices}
			pr.Get("/admin/pricing/check", pricingRoutes.Check)
			pr.Get("/admin/pricing/alerts", pricingRoutes.Alerts)
			pr.Post("/admin/pricing/import", pricingRoutes.Import)
			pr.Post("/admin/diag/providers/{slug}/preview-model", diagRoutes.PreviewProviderModel)

			pr.Post("/admin/oauth/copilot/start", oauthRoutes.StartCopilot)
			pr.Post("/admin/oauth/oauth2/start", oauthRoutes.StartOAuth2)
			pr.Get("/admin/oauth/status/{state}", oauthRoutes.Status)
			pr.Post("/admin/oauth/forget/{state}", oauthRoutes.Forget)
			pr.Post("/admin/oauth/refresh/{cred_id}", oauthRoutes.RefreshCredential)

			pr.Get("/admin/cost-cap", costCapRoutes.GetCostCap)
			pr.Put("/admin/cost-cap", costCapRoutes.PutCostCap)
			pr.Delete("/admin/cost-cap", costCapRoutes.DeleteCostCap)

			pr.Get("/admin/credential-categories", categoryRoutes.List)
			pr.Get("/admin/credential-categories/{slug}", categoryRoutes.Get)
			pr.Post("/admin/credential-categories", categoryRoutes.Create)
			pr.Patch("/admin/credential-categories/{slug}", categoryRoutes.Patch)
			pr.Delete("/admin/credential-categories/{slug}", categoryRoutes.Delete)

			pr.Get("/admin/models-by-category", modelsByCatRoutes.ListModelsByCategory)
			pr.Post("/admin/models/wire-category", modelsByCatRoutes.WireModelToCategory)

			pr.Get("/admin/provider-quirks", quirkRoutes.List)
			pr.Post("/admin/provider-quirks", quirkRoutes.Create)
			pr.Patch("/admin/provider-quirks/{id}", quirkRoutes.Patch)
			pr.Delete("/admin/provider-quirks/{id}", quirkRoutes.Delete)
		})
	}

	// HTTP/2 wrapper. The TLS path picks up h2 automatically via Go's
	// built-in ALPN negotiation when http2.ConfigureServer runs below.
	// The plain-HTTP path uses h2c (HTTP/2 cleartext) so dev/internal
	// clients can multiplex too — Caddy / nginx terminate TLS in front
	// and forward h2c over loopback for max throughput.
	h2MaxStreams := uint32(4096)
	if cfg.H2MaxConcurrentStreams > 0 {
		h2MaxStreams = uint32(cfg.H2MaxConcurrentStreams)
	}
	h2s := &http2.Server{
		MaxConcurrentStreams: h2MaxStreams,
		MaxReadFrameSize:     1 << 20, // 1 MiB
		IdleTimeout:          cfg.IdleTimeout,
	}
	h2cWrapped := h2c.NewHandler(r, h2s)
	// WebSocket upgrade requests can NOT go through h2c.NewHandler:
	// HTTP/2 streams don't support net/http.Hijacker, and httputil.
	// ReverseProxy (used by the modal proxy for /v1/realtime) needs
	// Hijack to take over the TCP connection for the upgrade. Detect
	// `Upgrade: websocket` BEFORE the h2c wrap and route it directly
	// to the chi router with the original ResponseWriter (which does
	// implement Hijacker on plain net/http servers).
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
			r.ServeHTTP(w, req)
			return
		}
		h2cWrapped.ServeHTTP(w, req)
	})

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}
	// Plumb the same h2 settings into the TLS path so HTTPS clients
	// get the same multiplexing/flow-control config.
	_ = http2.ConfigureServer(httpSrv, h2s)

	return &Server{
		httpServer: httpSrv,
		router:     r,
		cfg:        cfg,
		deps:       deps,
	}
}

func (s *Server) ListenAndServe() error {
	if s.cfg.TLSCertFile != "" && s.cfg.TLSKeyFile != "" {
		log.Info().
			Str("addr", s.cfg.ListenAddr).
			Str("cert", s.cfg.TLSCertFile).
			Msg("server starting (TLS)")
		return s.httpServer.ListenAndServeTLS(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
	}
	log.Info().Str("addr", s.cfg.ListenAddr).Msg("server starting (plain HTTP)")
	return s.httpServer.ListenAndServe()
}

func (s *Server) Shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownGracePeriod)
	defer cancel()
	log.Info().Dur("grace", s.cfg.ShutdownGracePeriod).Msg("server shutting down")
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) Handler() http.Handler { return s.httpServer.Handler }

func (s *Server) Routes() chi.Routes { return s.router }

func contentSink(s *traces.Store) routes.ContentSink {
	if s == nil {
		return nil
	}
	return s
}
