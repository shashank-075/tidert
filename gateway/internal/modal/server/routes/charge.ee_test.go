package routes

import (
	"context"
	"math"
	"testing"

	_ "github.com/tidert/tidert/gateway/ee/margin"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
)

func TestMediaCharge_TheMarginReachesEveryMediaCall(t *testing.T) {
	twenty := 20.0
	reg := fakeModels{
		"img": {Alias: "img", ProviderSlug: "openai", CostPerImage: 0.042, MarkupPercent: &twenty},
		"tts": {Alias: "tts", ProviderSlug: "openai", CostPer1KInput: 0.015, MarkupPercent: &twenty},
	}
	c := chargeMedia(context.Background(), reg, "img", imageUsage(3))
	eq(t, "3 images upstream", c.charge.Upstream, 0.126)
	eq(t, "3 images billed +20%", c.charge.Billed, 0.1512)
	c = chargeMedia(context.Background(), reg, "tts", func(models.Model) models.Usage { return models.Usage{PromptTokens: 2000} })
	eq(t, "2000 characters of speech billed", c.charge.Billed, 0.036)

	var e db.UsageEvent
	chargeMedia(context.Background(), reg, "img", imageUsage(1)).bill(&e)
	if e.UpstreamCostUSD != 0.042 || math.Abs(e.TotalCostUSD-0.0504) > 1e-12 {
		t.Fatalf("event: %+v", e)
	}
}
