package account

import (
	"slices"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestOnlyProvidersWithACredentialArePreparedAtStart(t *testing.T) {
	a := &DynamicAccount{fallback: New(), providers: map[string]ProviderInfo{}}
	a.SetProviders([]ProviderInfo{
		{Slug: "deepseek", Compat: "openai_compat", HasCredential: true},
		{Slug: "perplexity", Compat: "openai_compat"},
		{Slug: "anthropic", HasCredential: true},
	})
	t.Setenv("GROQ_TEST_KEY", "k")
	if err := a.AddFromEnv(schemas.Groq, "GROQ_TEST_KEY", nil); err != nil {
		t.Fatal(err)
	}
	got, err := a.GetConfiguredProviders()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []schemas.ModelProvider{"anthropic", "deepseek", "groq"}; !slices.Equal(got, want) {
		t.Fatalf("prepared at start: %v, want %v", got, want)
	}
}
