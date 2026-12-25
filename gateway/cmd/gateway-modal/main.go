// gateway-modal-go — separate process serving audio + image + video
// modalities for tide. Lives in the same repo + uses the same
// internal packages as gateway-go, but runs as its own binary on its
// own port (:8003 by default) so:
//
//   - A crash in a provider implementation only takes down audio/image
//     traffic; chat (port :8002) keeps serving.
//   - GC + scheduler pressure stay isolated. A 100 MB image upload
//     never disturbs a chat completion in flight.
//   - Operators can scale audio independently of chat.
//
// Governance parity with gateway-go
// =================================
//
// Every restriction the chat path applies, the modal path applies too:
//   - JWKS / API-key auth (RequireAuth)
//   - Per-IP, per-user, per-API-key rate limits (RateLimitByIP,
//     RateLimit, RateLimitByAPIKey) — same Limiter instances pattern.
//   - Per-scope gates (RequireScope: "audio:write", "images:write").
//   - Per-user sticky quota blocks (RequireQuota → quota.Engine).
//   - Org-wide spend ceiling (EnforceGlobalCost → globalcost.Tracker).
//   - Per-modality admission pool (own thing, on top of the above).
//
// Reads from the SAME gateway.env file. Providers and credentials
// created via gateway-go's /admin/* endpoints are visible here
// immediately (cache TTL 60s); no second admin surface to maintain.
// Audio / image calls land in the SAME gateway_usage_events table,
// so /v1/usage/me (on gateway-go) and the API-key stats already
// include them.
package main

import (
	"context"
	"errors"
	"github.com/tidert/tidert/gateway/internal/modal/providers/systemone"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/modal"
	modalcfg "github.com/tidert/tidert/gateway/internal/modal/config"
	"github.com/tidert/tidert/gateway/internal/modal/providers/cloudflare"
	"github.com/tidert/tidert/gateway/internal/modal/providers/elevenlabs"
	"github.com/tidert/tidert/gateway/internal/modal/providers/fal"
	"github.com/tidert/tidert/gateway/internal/modal/providers/openai"
	"github.com/tidert/tidert/gateway/internal/modal/providers/openairealtime"
	"github.com/tidert/tidert/gateway/internal/modal/providers/runware"
	"github.com/tidert/tidert/gateway/internal/modal/providers/stability"
	modalserver "github.com/tidert/tidert/gateway/internal/modal/server"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/ratelimit"
	"github.com/tidert/tidert/gateway/internal/telemetry"
	"github.com/tidert/tidert/gateway/internal/usage"
)

func main() {
	cfg := modalcfg.Load()
	telemetry.InitLogger(cfg.LogLevel)

	log.Info().
		Str("addr", cfg.ListenAddr).
		Int64("audio_max_inflight", cfg.AudioMaxInflight).
		Int64("image_max_inflight", cfg.ImageMaxInflight).
		Msg("gateway-modal-go starting")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if cfg.DatabaseURL == "" {
		log.Fatal().Msg("TIDE_GATEWAY_DATABASE_URL is required")
	}
	pool, err := db.NewSized(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		log.Fatal().Err(err).Msg("db init failed")
	}
	defer pool.Close()

	// ── Credentials + models ────────────────────────────────────────
	cipher, err := credentials.NewCipher(cfg.MasterKey)
	if err != nil {
		log.Fatal().Err(err).Msg("cipher init failed")
	}
	credRepo := credentials.NewRepo(pool, cipher, time.Duration(cfg.CredentialTTLSeconds)*time.Second)
	modelsRepo := models.NewRepo(pool, 60*time.Second)
	log.Info().Msg("credentials + models repos initialised (shared DB with gateway-go)")

	registry := modal.NewRegistry(credRepo, modelsRepo)
	oai := openai.New()
	registry.RegisterAudio("openai", oai)
	registry.RegisterImage("openai", oai)
	// OpenAI is the only Phase 1 provider with native inpainting via
	// /v1/images/edits (DALL-E 2; DALL-E 3 doesn't support edits).
	registry.RegisterImageEditor("openai", oai)
	// `mock` provider — alias the OpenAI provider since the load-test
	// mockupstream speaks the OpenAI wire format. BaseURL flows in from
	// the credential's gateway_routes.base_url at request time, so the
	// same Provider struct dispatches to api.openai.com OR :8004 depending
	// on the resolved credential.
	registry.RegisterAudio("mock", oai)
	registry.RegisterImage("mock", oai)
	registry.RegisterImageEditor("mock", oai)
	// Mock realtime dials the mockupstream's WS endpoint instead of
	// api.openai.com. The mockupstream speaks the OpenAI Realtime
	// wire format faithfully enough for the load tests. (A credential
	// base_url would work too — this default just keeps the load-test
	// harness zero-config.)
	registry.RegisterRealtime("mock", openairealtime.New("ws://127.0.0.1:8004/v1/realtime"))
	// Mock video: skipped — fal's video facade dispatches by URL
	// not credential.BaseURL, so wiring it for the mock would need a
	// new MockVideoProvider. Phase 1.5 cleanup. The scenarios using
	// videos.generate will return 400 model_unsupported, which the
	// harness counts as an explicit failure (visible in the report).
	// ElevenLabs — premium TTS. Provider_slug "elevenlabs" must match
	// the gateway_providers row created via gateway-go /admin/providers.
	// Models go in gateway_models with real_model_id like
	// "eleven_multilingual_v2" or "eleven_turbo_v2_5".
	registry.RegisterAudio("elevenlabs", elevenlabs.New())
	workersAI := cloudflare.New()
	registry.RegisterWorkersAI(workersAI, workersAI)
	registry.RegisterWorkersAIDecision(workersAI)
	// Any System One decision service (TypeSafe's Jev or compatible): a provider row with compat "systemone".
	registry.RegisterDecision("systemone", systemone.New())
	// Stability AI — SD3 / SDXL / Ultra. Provider_slug "stability_ai"
	// matches the row in gateway_providers. real_model_id should be
	// one of: "sd3-large", "sd3-medium", "sd3-large-turbo",
	// "sdxl-turbo", "ultra".
	registry.RegisterImage("stability_ai", stability.New())
	// OpenAI Realtime — WebSocket duplex audio for voice-mode agents
	// (gpt-4o-realtime-preview, gpt-4o-mini-realtime, …). The provider
	// just dials the upstream WS and forwards frames; the handler
	// hooks accounting on `response.done` events.
	//
	// This registration is the *dialect* "openai": any dashboard-created
	// provider with compat=openai/openai_compat resolves here, and its
	// credential/route base_url (e.g. a local Speaches, an Azure
	// Realtime deployment) overrides both cfg.RealtimeUpstreamBaseWS
	// and the api.openai.com default at session open.
	registry.RegisterRealtime("openai", openairealtime.New(cfg.RealtimeUpstreamBaseWS))

	// Fal.ai — Flux schnell/dev/pro + SDXL-Lightning via fal.run.
	// Provider_slug "fal" matches gateway_providers. real_model_id is
	// the model PATH on fal.run, e.g. "fal-ai/flux/schnell",
	// "fal-ai/flux/dev", "fal-ai/flux-pro/v1.1".
	falProvider := fal.New()
	registry.RegisterImage("fal", falProvider)
	// Fal also serves video models on the same auth + URL convention
	// (fal-ai/veo-3, fal-ai/kling-video, fal-ai/luma-dream-machine, …).
	// VideoProvider() returns a facade implementing the Generate name
	// without clashing with the image one on the same struct.
	registry.RegisterVideo("fal", falProvider.VideoProvider())

	runwareProvider, err := runware.New()
	if err != nil {
		log.Fatal().Err(err).Msg("runware provider init failed")
	}
	registry.RegisterImage("runware", runwareProvider)
	registry.RegisterVideo("runware", runwareProvider.VideoProvider())

	// ── Auth ────────────────────────────────────────────────────────
	var verifier *auth.Verifier
	extraIssuers, err := auth.ParseIssuers(cfg.AuthIssuers)
	if err != nil {
		log.Fatal().Err(err).Msg("TIDE_GATEWAY_AUTH_ISSUERS")
	}
	if !cfg.AuthDisabled {
		verifier, err = auth.NewConfiguredVerifier(ctx, cfg.JWKSURL, cfg.JWTIssuer, cfg.JWTAcceptIssuers, extraIssuers)
		if err != nil {
			log.Fatal().Err(err).Msg("auth verifier init failed")
		}
	}
	if verifier != nil {
		log.Info().Str("jwks_url", cfg.JWKSURL).Msg("auth verifier initialised")

		akv, akvErr := auth.NewAPIKeyVerifier(ctx, pool)
		if akvErr != nil {
			log.Fatal().Err(akvErr).Msg("api key verifier init failed")
		}
		verifier.SetAPIKey(akv)
		log.Info().Msg("personal API key auth enabled (sk-tide-* tokens)")
	} else if !cfg.AuthDisabled {
		log.Fatal().Msg("no way to authenticate callers: set TIDE_GATEWAY_AUTH_ISSUERS (or the JWKS settings); TIDE_GATEWAY_AUTH_DISABLED=1 is for a service listening on 127.0.0.1 only")
	} else if !config.ListensLocally(cfg.ListenAddr) {
		log.Fatal().Str("addr", cfg.ListenAddr).Msg("authentication is off but the media service listens on a network address; listen on 127.0.0.1 or configure authentication")
	} else {
		log.Warn().Msg("AUTH DISABLED — every request will be served unauthenticated, on loopback only")
	}

	// ── Rate limiters (same pattern as gateway-go) ─────────────────
	limiter := ratelimit.New(cfg.UserRPS, cfg.UserBurst)
	var ipLimiter *ratelimit.Limiter
	if cfg.PreAuthIPRPS > 0 && cfg.PreAuthIPBurst > 0 {
		ipLimiter = ratelimit.New(cfg.PreAuthIPRPS, cfg.PreAuthIPBurst)
		log.Info().
			Float64("rps", cfg.PreAuthIPRPS).
			Int("burst", cfg.PreAuthIPBurst).
			Bool("trust_proxy_headers", cfg.TrustProxyHeaders).
			Msg("pre-auth IP rate limiter active")
	}

	// ── Global cost ceiling ─────────────────────────────────────────
	globalCost := globalcost.New(
		cfg.GlobalCostCapUSD,
		globalcost.ParsePeriod(cfg.GlobalCostPeriod),
		pool,
	)
	if hErr := globalCost.Hydrate(ctx); hErr != nil {
		log.Warn().Err(hErr).Msg("global cost hydrate failed; starting from 0")
	}
	globalCost.Start(ctx)
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := globalCost.Sync(stopCtx); err != nil {
			log.Warn().Err(err).Msg("global cost not shared before stopping")
		}
	}()
	if globalCost.Cap() > 0 {
		log.Info().
			Float64("cap_usd", globalCost.Cap()).
			Str("period", string(globalCost.Period())).
			Msg("global cost ceiling active")
	} else {
		log.Info().Msg("global cost ceiling tracker live but unconfigured (cap=0)")
	}

	// ── Quota engine (per-user sticky blocks) ──────────────────────
	plansReg := quota.NewRegistry(pool, 30*time.Second, 5*time.Minute)
	if rerr := plansReg.ReloadPlans(ctx); rerr != nil {
		log.Warn().Err(rerr).Msg("plans reload failed (quota will be permissive until next reload)")
	}
	quotaEngine := quota.NewEngine(pool, plansReg)
	if berr := quotaEngine.Boot(ctx); berr != nil {
		log.Warn().Err(berr).Msg("quota engine boot failed")
	}
	quotaEngine.Start(ctx)
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		quotaEngine.Stop(stopCtx)
		stopCancel()
	}()
	log.Info().Msg("quota engine started")

	// ── Usage recorder ──────────────────────────────────────────────
	recorder := usage.NewRecorder(db.NewUsageRepo(pool), cfg.UsageRecorderWorkers, cfg.UsageRecorderQueueSize)
	defer recorder.Shutdown()
	log.Info().Int("workers", cfg.UsageRecorderWorkers).Int("queue", cfg.UsageRecorderQueueSize).Msg("usage recorder started")

	// ── HTTP server ─────────────────────────────────────────────────
	srv := modalserver.New(cfg, modalserver.Deps{
		Verifier:    verifier,
		Registry:    registry,
		Models:      modelsRepo,
		Credentials: credRepo,
		Limiter:     limiter,
		IPLimiter:   ipLimiter,
		QuotaEngine: quotaEngine,
		GlobalCost:  globalCost,
		Recorder:    recorder,
		PlansReg:    plansReg,
	})

	errC := make(chan error, 1)
	go func() {
		log.Info().Str("addr", srv.Addr).Msg("listening")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errC <- err
		}
	}()

	sigC := make(chan os.Signal, 1)
	signal.Notify(sigC, os.Interrupt, syscall.SIGTERM)
	select {
	case s := <-sigC:
		log.Info().Str("signal", s.String()).Msg("shutdown requested")
	case err := <-errC:
		log.Error().Err(err).Msg("server error")
	}

	if err := modalserver.Shutdown(srv, 10*time.Second); err != nil {
		log.Warn().Err(err).Msg("shutdown error")
	}
	log.Info().Msg("gateway-modal-go stopped")
}
