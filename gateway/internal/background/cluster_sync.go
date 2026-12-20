package background

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// Postgres NOTIFY channels — must match the Python gateway's cluster_sync
// constants so a mixed (Python + Go) deployment shares the invalidation
// stream.
const (
	ChannelConfigCache     = "gateway_config_cache_changed"
	ChannelRuntimeSettings = "gateway_runtime_settings_changed"
	ChannelQuotaBlocks     = "gateway_quota_blocks_changed"
)

// Notify executes a Postgres NOTIFY on the named channel with the given
// payload. The channel name + payload are sanitised so the call cannot
// inject SQL even with adversarial input.
//
// Best-effort: failures are logged at debug level and swallowed. Inline
// caches are still updated; this only loses cross-instance fan-out.
func Notify(ctx context.Context, pool *db.Pool, channel, payload string) {
	if pool == nil {
		return
	}
	// This instance applies the change at once; the other instances learn
	// it through Postgres. A single SQLite gateway has nothing else.
	if h, ok := localHandlers.Load(pool); ok {
		h.(func(string, string))(channel, payload)
	}
	if pool.Dialect() != db.Postgres {
		return
	}
	safego.Go("cluster_sync.notify", func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		safe := sanitiseChannel(channel)
		if safe == "" {
			return
		}
		// pg_notify(channel, payload) is the parameterised form — safer
		// than building the NOTIFY statement by string concatenation.
		if _, err := pool.Exec(bg, "SELECT pg_notify($1, $2)", safe, payload); err != nil {
			log.Debug().Err(err).Str("channel", safe).Msg("cluster_sync notify failed")
		}
	})
	_ = ctx
}

// localHandlers maps a gateway's pool to the function applying a change on
// that gateway, so a write is seen by its own instance without a round trip.
var localHandlers sync.Map

func sanitiseChannel(channel string) string {
	out := make([]byte, 0, len(channel))
	for i := 0; i < len(channel) && len(out) < 63; i++ {
		c := channel[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' {
			out = append(out, c)
		}
	}
	return string(out)
}

// RunClusterSyncListener subscribes to the three Postgres channels and
// triggers the appropriate cache reload when a NOTIFY arrives. Single
// long-lived connection; reconnect with exponential backoff on errors.
// KeyInvalidator forgets a cached API key, by its id.
type KeyInvalidator interface {
	Invalidate(keyID string)
}

func RunClusterSyncListener(
	ctx context.Context,
	pool *db.Pool,
	credRepo *credentials.Repo,
	modelRepo *models.Repo,
	plansReg *quota.Registry,
	engine *quota.Engine,
	catStore *categories.Store,
	keys KeyInvalidator,
) {
	if pool == nil {
		return
	}
	localHandlers.Store(pool, func(channel, payload string) {
		if channel == ChannelConfigCache {
			handleConfigChange(ctx, credRepo, modelRepo, plansReg, engine, catStore, keys, payload)
		}
	})
	safego.Go("cluster_sync.forget", func() {
		<-ctx.Done()
		localHandlers.Delete(pool)
	})
	if pool.Dialect() != db.Postgres {
		return
	}
	safego.GoForever(ctx, "cluster_sync.listener", func() {
		backoff := time.Second
		const maxBackoff = 30 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			err := listenLoop(ctx, pool, credRepo, modelRepo, plansReg, engine, catStore, keys)
			if ctx.Err() != nil {
				return
			}
			log.Warn().Err(err).
				Dur("retry_in", backoff).
				Msg("cluster_sync listener disconnected; reconnecting")
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	})
}

func listenLoop(
	ctx context.Context,
	pool *db.Pool,
	credRepo *credentials.Repo,
	modelRepo *models.Repo,
	plansReg *quota.Registry,
	engine *quota.Engine,
	catStore *categories.Store,
	keys KeyInvalidator,
) error {
	conn, err := pool.Postgres().Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	for _, ch := range []string{ChannelConfigCache, ChannelRuntimeSettings, ChannelQuotaBlocks} {
		if _, err := conn.Exec(ctx, "LISTEN "+sanitiseChannel(ch)); err != nil {
			return err
		}
	}
	log.Info().
		Strs("channels", []string{ChannelConfigCache, ChannelRuntimeSettings, ChannelQuotaBlocks}).
		Msg("cluster_sync listener up")

	for {
		notif, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		switch notif.Channel {
		case ChannelConfigCache:
			handleConfigChange(ctx, credRepo, modelRepo, plansReg, engine, catStore, keys, notif.Payload)
		case ChannelRuntimeSettings:
			// Settings live in the DB; the runtime settings GET reads them
			// each time so there's no local cache to invalidate. Future
			// hook lands here.
		case ChannelQuotaBlocks:
			// Quota blocks are in-memory per instance; the engine's
			// supervisor will re-evaluate on its own tick.
		}
	}
}

func handleConfigChange(
	ctx context.Context,
	credRepo *credentials.Repo,
	modelRepo *models.Repo,
	plansReg *quota.Registry,
	engine *quota.Engine,
	catStore *categories.Store,
	keys KeyInvalidator,
	payload string,
) {
	// Payload format: "<kind>:<key>" (the writer puts the row id after
	// the kind, e.g. "user_plan:abc-123"). Per-row invalidation is far
	// cheaper than wiping every cache on every admin tweak — and more
	// importantly, it lets us clear the right sticky block when only
	// ONE user's plan changed.
	kind, key, _ := strings.Cut(payload, ":")
	key = strings.TrimSpace(key)

	switch kind {
	case "api_key":
		if keys != nil && key != "" {
			keys.Invalidate(key)
		}
		return
	case "provider":
		// Provider rows feed Bifrost's account.Reload + every
		// credential row points at a provider. We don't have a
		// per-credential view by provider, so invalidate the cred
		// cache wholesale — cheap (sync.Map clear).
		if err := account.Reload(ctx); err != nil {
			log.Warn().Err(err).Msg("cluster_sync: provider reload failed")
		}
		if credRepo != nil {
			credRepo.InvalidateAll()
		}

	case "category":
		// Credential-category catalogue changed. Hydrate the in-memory
		// store; that call also rebuilds every plan's allowlist so the
		// chat hot-path filter sees the new policy + memberships.
		if catStore != nil {
			if err := catStore.Hydrate(ctx); err != nil {
				log.Warn().Err(err).Msg("cluster_sync: category hydrate failed")
			}
		}

	case "credential":
		if credRepo != nil {
			// The cred cache stores under BOTH "alias:<alias>" (the
			// dominant chat hot-path key) AND "cred:<credID>" (used
			// by the fallback resolveByCredentialID). We don't know
			// which aliases route to this credential without a DB
			// query, so we drop both: targeted "cred:" key + the
			// whole alias-keyed cache. The next request re-resolves
			// and re-fills.
			//
			// Without this, an admin rotating an API key sees chats
			// fail upstream with 401 for up to credentialTTL (60 s)
			// because the cache still serves the OLD key for every
			// alias that resolved through this credential.
			if key != "" {
				credRepo.Invalidate("cred:" + key)
			}
			credRepo.InvalidateAll() // includes the alias:* cache + routes
		}
		// A credential's category may have just changed; rebuild every
		// plan's allowed-cred set so the chat hot-path filter sees the
		// new tier assignment immediately on every peer.
		if catStore != nil {
			if err := catStore.RebuildAllPlanAllowed(ctx); err != nil {
				log.Warn().Err(err).Msg("cluster_sync: plan allowlist rebuild failed")
			}
		}

	case "model":
		if modelRepo != nil {
			modelRepo.InvalidateAll()
		}
		if credRepo != nil {
			credRepo.InvalidateRoutes(key) // routes-by-alias is keyed by model alias
		}

	case "route":
		if credRepo != nil {
			credRepo.InvalidateRoutes("")
		}

	case "plan":
		// PLAN DEFINITION changed. Every user assigned to this plan
		// now has different effective limits — re-evaluate ALL of
		// them. Also clear all sticky blocks because some users may
		// have been blocked under the OLD (smaller) limit and the
		// NEW one would accept them.
		if plansReg != nil {
			if rerr := plansReg.ReloadPlans(ctx); rerr != nil {
				log.Warn().Err(rerr).Msg("cluster_sync: plans reload failed")
			}
		}
		if engine != nil {
			engine.ClearAllBlocks()
		}
		// Plan body may have changed allowed_categories; rebuild this
		// plan's allowlist (or all of them if no key was provided).
		if catStore != nil {
			if key != "" {
				if err := catStore.RebuildPlanAllowed(ctx, key); err != nil {
					log.Warn().Err(err).Str("plan_id", key).Msg("cluster_sync: plan allowlist rebuild failed")
				}
			} else {
				if err := catStore.RebuildAllPlanAllowed(ctx); err != nil {
					log.Warn().Err(err).Msg("cluster_sync: plan allowlist rebuild-all failed")
				}
			}
		}

	case "user_plan":
		// ONE user's plan assignment / overage changed. Invalidate
		// just that user's cached resolution + clear their sticky
		// block. The supervisor re-evaluates against the new plan
		// on the next tick (~1 s).
		if plansReg != nil {
			if key != "" {
				plansReg.InvalidateUser(key)
			} else {
				plansReg.InvalidateAllUsers()
			}
		}
		if engine != nil {
			if key != "" {
				engine.ClearBlock(key)
			} else {
				engine.ClearAllBlocks()
			}
		}

	case "wallet":
		if plansReg != nil {
			if key != "" {
				plansReg.InvalidateUser(key)
			} else {
				plansReg.InvalidateAllUsers()
			}
		}
		if engine != nil {
			if key != "" {
				engine.RefreshUserOverage(ctx, key)
				engine.ClearBlock(key)
			} else {
				engine.RefreshOverage(ctx)
				engine.ClearAllBlocks()
			}
		}

	default:
		// Unknown kind (e.g. older Python publisher with no kind):
		// fall back to a broad invalidation, same behaviour as the
		// pre-fix code.
		if err := account.Reload(ctx); err != nil {
			log.Warn().Err(err).Msg("cluster_sync: provider reload failed")
		}
		if credRepo != nil {
			credRepo.InvalidateAll()
		}
		if modelRepo != nil {
			modelRepo.InvalidateAll()
		}
		if plansReg != nil {
			if rerr := plansReg.ReloadPlans(ctx); rerr != nil {
				log.Warn().Err(rerr).Msg("cluster_sync: plans reload failed")
			}
		}
		if engine != nil {
			engine.ClearAllBlocks()
		}
	}
}

// suppress unused-import warning for pgx in environments where the wrapper
// type is the only thing we touch.
var _ = pgx.ErrNoRows
var _ = strings.TrimSpace
