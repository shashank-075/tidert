package routes

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
)

type fakeModels map[string]models.Model

func (f fakeModels) Get(_ context.Context, alias string) (models.Model, error) {
	if m, ok := f[alias]; ok {
		return m, nil
	}
	return models.Model{}, errors.New("unknown")
}

func eq(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("%s: %.10f, want %.10f", what, got, want)
	}
}

func TestMediaCharge_ProviderCostReachesEveryMediaCall(t *testing.T) {
	reg := fakeModels{
		"img":    {Alias: "img", ProviderSlug: "openai", CostPerImage: 0.042},
		"oldimg": {Alias: "oldimg", ProviderSlug: "fal", CostPer1KOutput: 0.5},
		"tts":    {Alias: "tts", ProviderSlug: "openai", CostPer1KInput: 0.015},
		"video":  {Alias: "video", ProviderSlug: "fal", CostPerMinuteAudio: 6},
		"rt":     {Alias: "rt", ProviderSlug: "openai", CostPer1KInput: 0.032, CostPer1KOutput: 0.064, TokenMultiplier: 2},
	}
	c := chargeMedia(context.Background(), reg, "img", imageUsage(3))
	eq(t, "3 images upstream", c.charge.Upstream, 0.126)
	eq(t, "3 images billed", c.charge.Billed, 0.126)

	c = chargeMedia(context.Background(), reg, "oldimg", imageUsage(2))
	eq(t, "a per-1k image price keeps working", c.charge.Billed, 0.001)

	c = chargeMedia(context.Background(), reg, "tts", func(models.Model) models.Usage { return models.Usage{PromptTokens: 2000} })
	eq(t, "2000 characters of speech billed", c.charge.Billed, 0.03)

	c = chargeMedia(context.Background(), reg, "video", func(models.Model) models.Usage { return models.Usage{AudioSeconds: 8} })
	eq(t, "8 s of video", c.charge.Billed, 0.8)

	c = chargeMedia(context.Background(), reg, "rt", func(models.Model) models.Usage { return models.Usage{PromptTokens: 1000, CompletionTokens: 1000} })
	eq(t, "realtime keeps the token multiplier", c.charge.Billed, 0.192)
	eq(t, "the provider cost has no multiplier", c.charge.Upstream, 0.096)

	var e db.UsageEvent
	chargeMedia(context.Background(), reg, "img", imageUsage(1)).bill(&e)
	if e.Provider != "openai" || e.Model != "img" || e.UpstreamCostUSD != 0.042 || math.Abs(e.TotalCostUSD-0.042) > 1e-12 || e.CostBreakdown == nil {
		t.Fatalf("event: %+v", e)
	}
}

func TestMediaCharge_AnUnknownModelCostsNothingAndKeepsItsName(t *testing.T) {
	var e db.UsageEvent
	c := chargeMedia(context.Background(), fakeModels{}, "ghost", imageUsage(1))
	c.bill(&e)
	if e.Model != "ghost" || e.TotalCostUSD != 0 || e.CostBreakdown != nil {
		t.Fatalf("%+v", e)
	}
	if c := chargeMedia(context.Background(), modelsOf(nil), "x", imageUsage(1)); c.charge.Billed != 0 {
		t.Fatal("no model registry")
	}
}
