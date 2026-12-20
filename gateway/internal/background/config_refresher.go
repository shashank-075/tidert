package background

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// configRefreshInterval mirrors the Python gateway's config_cache 30 s
// periodic reload. It's the safety net for cases where the DB is mutated
// outside the gateway-go process (SQL admin, a Python instance still
// running, or a sibling Go replica). In-process mutations already trigger
// account.Reload() inline, so this loop is the cross-instance heartbeat.
const configRefreshInterval = 30 * time.Second

// RunConfigRefresher periodically rebuilds the dynamic provider catalogue,
// invalidates the credentials + models TTL caches, and reloads the quota
// plans + the registry's user-plan snapshots. None of this is on the chat
// hot path; the goroutine sleeps between ticks.
// idleUserPlanTTL is how long a user's plan stays in memory without a request.
const idleUserPlanTTL = 30 * time.Minute

func RunConfigRefresher(
	ctx context.Context,
	credRepo *credentials.Repo,
	modelRepo *models.Repo,
	plansReg *quota.Registry,
) {
	safego.GoForever(ctx, "config_refresher", func() {
		ticker := time.NewTicker(configRefreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := account.Reload(ctx); err != nil {
					log.Warn().Err(err).Msg("background: provider catalogue reload failed")
				}
				if credRepo != nil {
					credRepo.InvalidateAll()
				}
				if modelRepo != nil {
					modelRepo.InvalidateAll()
					modelRepo.ReloadSettings(ctx)
				}
				if plansReg != nil {
					if rerr := plansReg.ReloadPlans(ctx); rerr != nil {
						log.Warn().Err(rerr).Msg("background: plans reload failed")
					}
					plansReg.Sweep(idleUserPlanTTL)
				}
			}
		}
	})
}
