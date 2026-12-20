package routes

import (
	"context"
	"net/http"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
)

type modelGetter interface {
	Get(ctx context.Context, alias string) (models.Model, error)
}

func modelsOf(r *models.Repo) modelGetter {
	if r == nil {
		return nil
	}
	return r
}

type mediaCharge struct {
	provider string
	model    string
	charge   models.Charge
}

func chargeMedia(ctx context.Context, g modelGetter, alias string, usage func(models.Model) models.Usage) mediaCharge {
	out := mediaCharge{model: alias}
	if g == nil {
		return out
	}
	m, err := g.Get(ctx, alias)
	if err != nil {
		return out
	}
	out.provider, out.model = m.ProviderSlug, m.Alias
	out.charge = m.ChargeFor(usage(m), 0)
	return out
}

func (c mediaCharge) bill(e *db.UsageEvent) {
	e.Provider, e.Model = c.provider, c.model
	e.TotalCostUSD = c.charge.Billed
	e.UpstreamCostUSD = c.charge.Upstream
	if c.provider != "" {
		e.CostBreakdown = map[string]any{c.provider: map[string]any{
			"total_usd": c.charge.Billed, "upstream_usd": c.charge.Upstream, "list_price_usd": c.charge.ListPrice,
			"markup_percent": c.charge.MarkupPercent, "source": c.charge.Source,
		}}
	}
}

func imageUsage(n int) func(models.Model) models.Usage {
	return func(m models.Model) models.Usage {
		if m.CostPerImage > 0 {
			return models.Usage{Images: n}
		}
		return models.Usage{CompletionTokens: n}
	}
}

// reserveMedia sets aside the most a call can cost on the balance that pays for
// it, and answers the caller itself when that balance cannot cover it.
func reserveMedia(w http.ResponseWriter, r *http.Request, g modelGetter, alias string, atMost func(models.Model) models.Usage) bool {
	hold := quota.WalletHoldFrom(r.Context())
	if hold == nil {
		return true
	}
	c := chargeMedia(r.Context(), g, alias, atMost)
	if c.provider == "" {
		writeJSON(w, http.StatusNotFound, errPayload("model_not_found", "this model has no price on this gateway"))
		return false
	}
	if _, outcome := hold.Reserve(r.Context(), c.charge.Billed, 0, 0, true); outcome != quota.Reserved {
		quota.WriteWalletRefusal(w, r.Context(), outcome)
		return false
	}
	return true
}
