package modal

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
)

// Registry resolves a model alias coming from the client
// ("openai-tts-1", "dall-e-3", …) to:
//
//  1. The provider implementation to invoke.
//  2. The upstream "real" model ID to forward.
//  3. A live decrypted API key for the upstream + base URL + headers.
//
// All three pieces of info live in the same gateway-go DB used by
// chat completions (credentials.Repo handles routing alias → route →
// credential including priority + failover). A model wired for chat
// is automatically wired for audio / image as soon as the provider
// supports the modality. Operators don't have to learn a second
// config system.
type Registry struct {
	creds  *credentials.Repo
	models *models.Repo

	audio    map[string]AudioProvider
	image    map[string]ImageProvider
	editor   map[string]ImageEditor
	video    map[string]VideoProvider
	realtime map[string]RealtimeProvider
	decision map[string]DecisionProvider
}

const workersAI = "cloudflare_workers_ai"

func isWorkersAI(baseURL string) bool {
	return strings.Contains(baseURL, "api.cloudflare.com") && strings.Contains(baseURL, "/ai")
}

func (r *Registry) RegisterWorkersAI(audio AudioProvider, image ImageProvider) {
	r.audio[workersAI] = audio
	r.image[workersAI] = image
}

func NewRegistry(credsRepo *credentials.Repo, modelsRepo *models.Repo) *Registry {
	return &Registry{
		creds:    credsRepo,
		models:   modelsRepo,
		audio:    map[string]AudioProvider{},
		image:    map[string]ImageProvider{},
		editor:   map[string]ImageEditor{},
		video:    map[string]VideoProvider{},
		realtime: map[string]RealtimeProvider{},
	}
}

// resolveCreds is the credential-lookup wrapper every modal Resolve*
// method goes through. It mirrors the chat path's resolution rules:
//
//  1. Look the alias up in gateway_routes (explicit routing).
//  2. If none, fall back to "any active credential whose provider
//     matches gateway_models.provider_slug".
//
// This is the line modal was missing — credentials.Repo.Resolve()
// only does step 1, so an alias without a gateway_routes row was
// failing with "no active route for alias X" even when a perfectly
// usable credential existed on the model's provider. Chat dispatches
// already do step 2 because chat.go fetches the model row first.
func (r *Registry) resolveCreds(ctx context.Context, alias string) (credentials.Resolved, error) {
	providerSlug := ""
	realModelID := ""
	if r.models != nil {
		m, err := r.models.Get(ctx, alias)
		if errors.Is(err, db.ErrUnavailable) {
			return credentials.Resolved{}, err
		}
		if err == nil {
			providerSlug = m.ProviderSlug
			realModelID = m.RealModelID
		}
	}
	res, err := r.creds.ResolveForProvider(ctx, alias, providerSlug)
	if err != nil {
		return res, err
	}
	// On the fallback path, credentials.Repo only fills CredentialID
	// + APIKey + ProviderSlug — the real_model_id stays empty because
	// the lookup didn't go through gateway_routes. Backfill it from
	// the model row so the provider sends the right upstream ID.
	if res.RealModelID == "" && realModelID != "" {
		res.RealModelID = realModelID
	}
	return res, nil
}

// modalDialect normalizes gateway_providers.compat to the key the
// implementation maps are indexed by. The registry maps are keyed by
// wire DIALECT ("openai", "elevenlabs", …), not by provider identity:
// operators create providers freely from the dashboard (slug
// "speaches", compat "openai") and the compat column tells us which
// implementation speaks that provider's protocol. Mirrors what
// account/dynamic.go does for chat with Bifrost dialects.
func modalDialect(compat string) string {
	switch compat {
	case "openai_compat":
		// Same wire shape as OpenAI, only the base_url differs — and
		// that flows in from the credential/route at request time.
		return "openai"
	default:
		return compat
	}
}

// implFor picks the implementation for a resolved credential: exact
// slug first (covers built-in registrations like "elevenlabs" or the
// load-test "mock", and pre-compat provider rows), then the compat
// dialect. Slug wins so an operator-declared compat can never shadow
// a purpose-built implementation of the same name.
func implFor[T any](m map[string]T, slug, compat string) (T, bool) {
	if p, ok := m[slug]; ok {
		return p, true
	}
	if d := modalDialect(compat); d != "" {
		if p, ok := m[d]; ok {
			return p, true
		}
	}
	var zero T
	return zero, false
}

// RegisterAudio binds a wire dialect (gateway_providers.compat, or the
// slug itself for built-ins) to its AudioProvider implementation.
func (r *Registry) RegisterAudio(providerSlug string, p AudioProvider) {
	r.audio[providerSlug] = p
}

func (r *Registry) RegisterImage(providerSlug string, p ImageProvider) {
	r.image[providerSlug] = p
}

// RegisterImageEditor wires a provider's inpainting/outpainting impl.
// Only providers that actually support /images/edits should register
// here — the resolver returns ErrUnsupported for any model whose
// provider didn't register, even if it has a Generate impl.
func (r *Registry) RegisterImageEditor(providerSlug string, e ImageEditor) {
	r.editor[providerSlug] = e
}

func (r *Registry) RegisterVideo(providerSlug string, p VideoProvider) {
	r.video[providerSlug] = p
}

func (r *Registry) RegisterRealtime(providerSlug string, p RealtimeProvider) {
	r.realtime[providerSlug] = p
}

// ResolvedAudio bundles everything a handler needs to dispatch a
// single TTS request (provider + upstream details + API key).
type ResolvedAudio struct {
	Provider    AudioProvider
	RealModelID string
	APIKey      string
	BaseURL     string
}

// ResolvedImage is the image-modality twin of ResolvedAudio.
type ResolvedImage struct {
	Provider    ImageProvider
	RealModelID string
	APIKey      string
	BaseURL     string
}

// ResolvedImageEditor carries the editor implementation + the same
// upstream coordinates ResolvedImage does.
type ResolvedImageEditor struct {
	Editor      ImageEditor
	RealModelID string
	APIKey      string
	BaseURL     string
}

// ResolveAudio resolves a model alias for audio speech.
func (r *Registry) ResolveAudio(ctx context.Context, alias string) (*ResolvedAudio, error) {
	res, err := r.resolveCreds(ctx, alias)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", alias, err)
	}
	p, ok := implFor(r.audio, res.ProviderSlug, res.Compat)
	if native, has := r.audio[workersAI]; has && isWorkersAI(res.BaseURL) {
		p, ok = native, true
	}
	if !ok {
		return nil, ErrUnsupported("audio.speech", res.ProviderSlug)
	}
	return &ResolvedAudio{
		Provider:    p,
		RealModelID: res.RealModelID,
		APIKey:      res.APIKey,
		BaseURL:     res.BaseURL,
	}, nil
}

// ResolveImage is the image-modality twin of ResolveAudio.
func (r *Registry) ResolveImage(ctx context.Context, alias string) (*ResolvedImage, error) {
	res, err := r.resolveCreds(ctx, alias)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", alias, err)
	}
	p, ok := implFor(r.image, res.ProviderSlug, res.Compat)
	if native, has := r.image[workersAI]; has && isWorkersAI(res.BaseURL) {
		p, ok = native, true
	}
	if !ok {
		return nil, ErrUnsupported("images.generate", res.ProviderSlug)
	}
	return &ResolvedImage{
		Provider:    p,
		RealModelID: res.RealModelID,
		APIKey:      res.APIKey,
		BaseURL:     res.BaseURL,
	}, nil
}

// ResolveImageEditor returns the inpainting implementation registered
// for the model's provider. A provider that registered Generate but
// not Editor will yield ErrUnsupported("images.edit", …) — the
// handler maps that to a 400 with a clear message ("model X belongs
// to provider Y which doesn't support image edits").
func (r *Registry) ResolveImageEditor(ctx context.Context, alias string) (*ResolvedImageEditor, error) {
	res, err := r.resolveCreds(ctx, alias)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", alias, err)
	}
	e, ok := implFor(r.editor, res.ProviderSlug, res.Compat)
	if !ok {
		return nil, ErrUnsupported("images.edit", res.ProviderSlug)
	}
	return &ResolvedImageEditor{
		Editor:      e,
		RealModelID: res.RealModelID,
		APIKey:      res.APIKey,
		BaseURL:     res.BaseURL,
	}, nil
}

type ResolvedVideo struct {
	Provider    VideoProvider
	RealModelID string
	APIKey      string
	BaseURL     string
}

func (r *Registry) ResolveVideo(ctx context.Context, alias string) (*ResolvedVideo, error) {
	res, err := r.resolveCreds(ctx, alias)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", alias, err)
	}
	p, ok := implFor(r.video, res.ProviderSlug, res.Compat)
	if !ok {
		return nil, ErrUnsupported("videos.generate", res.ProviderSlug)
	}
	return &ResolvedVideo{
		Provider:    p,
		RealModelID: res.RealModelID,
		APIKey:      res.APIKey,
		BaseURL:     res.BaseURL,
	}, nil
}

type ResolvedRealtime struct {
	Provider    RealtimeProvider
	RealModelID string
	APIKey      string
	BaseURL     string
}

func (r *Registry) ResolveRealtime(ctx context.Context, alias string) (*ResolvedRealtime, error) {
	res, err := r.resolveCreds(ctx, alias)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", alias, err)
	}
	p, ok := implFor(r.realtime, res.ProviderSlug, res.Compat)
	if !ok {
		return nil, ErrUnsupported("realtime.open", res.ProviderSlug)
	}
	return &ResolvedRealtime{
		Provider:    p,
		RealModelID: res.RealModelID,
		APIKey:      res.APIKey,
		BaseURL:     res.BaseURL,
	}, nil
}
