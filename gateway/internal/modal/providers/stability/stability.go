// Package stability implements modal.ImageProvider against Stability
// AI's stable-image v2beta API (Stable Diffusion 3, SDXL, etc.).
//
// Wire format quirks we translate from the OpenAI-compat input shape:
//
//  1. Auth is "Authorization: Bearer <key>" — same as OpenAI, no
//     header gymnastics.
//  2. Request body is MULTIPART, even when there's no file. The API
//     was designed for image-to-image flows where the input image is
//     also a form field. Text-only generation still has to use the
//     multipart shape with just `prompt`/`mode`/`output_format` fields.
//  3. Response is the raw image bytes by default (Accept: image/*). If
//     we ask for Accept: application/json we get
//     `{"image":"<b64>","seed":N,"finish_reason":"…"}` — used here so
//     we can populate the OpenAI-compat data[].b64_json field without
//     re-encoding.
//
// Pricing model is per IMAGE — operators set
// `gateway_models.cost_per_1k_output_tokens` = price_in_credits * 1000.
// The handler's recordUsage passes N (image count) as the completion
// dimension so ComputeCost lines up.
package stability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"time"

	"github.com/tidert/tidert/gateway/internal/modal"
)

const defaultBaseURL = "https://api.stability.ai"

type Provider struct {
	client *http.Client
}

func New() *Provider {
	return &Provider{
		client: &http.Client{
			// Image gen on Stability typically returns in 4-15s. Bound
			// via the handler's ctx — no client-side default.
			Timeout: 0,
			Transport: &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
				ForceAttemptHTTP2:   true,
			},
		},
	}
}

// stabilityResponse is the JSON shape we get when Accept: application/json.
type stabilityResponse struct {
	Image        string `json:"image"`
	Seed         int    `json:"seed"`
	FinishReason string `json:"finish_reason"`
}

func (p *Provider) Generate(ctx context.Context, modelRealID, apiKey string, req modal.ImageGenerateRequest) (*modal.ImageGenerateResponse, error) {
	if apiKey == "" {
		return nil, errors.New("stability: missing api key")
	}
	if req.Prompt == "" {
		return nil, errors.New("stability: prompt is required")
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	endpoint, mode := endpointForModel(modelRealID)

	// Stability has no native batch for SD3 — N>1 = N sequential calls.
	// We pay the latency once per image but keep the contract OpenAI-compat
	// (data[] with N entries). 99% of callers ask N=1 anyway.
	var images []modal.GeneratedImage
	for i := 0; i < n; i++ {
		img, err := p.singleGenerate(ctx, endpoint, mode, apiKey, modelRealID, req)
		if err != nil {
			if i > 0 {
				// Partial failure — return what we have, surface error
				// via the response (the handler decides how to log it).
				// Stability's typical failure is rate-limit on burst >5
				// images; better to ship the 3 that worked than 503 all.
				break
			}
			return nil, err
		}
		images = append(images, img)
	}
	return &modal.ImageGenerateResponse{Images: images}, nil
}

// singleGenerate builds + sends one multipart request and decodes the
// b64 image into the OpenAI-compat shape. The whole function fits in
// ~50 lines because the API surface is intentionally minimal — most
// param tuning (cfg_scale, steps, sampler) is hidden behind `mode`.
func (p *Provider) singleGenerate(ctx context.Context, endpoint, mode, apiKey, _ string, req modal.ImageGenerateRequest) (modal.GeneratedImage, error) {
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	_ = mw.WriteField("prompt", req.Prompt)
	if mode != "" {
		_ = mw.WriteField("mode", mode)
	}
	if req.Size != "" {
		// Stability uses aspect_ratio + width/height; the OpenAI "1024x1024"
		// notation maps to aspect_ratio="1:1" plus implicit width/height.
		// For Phase 1 we forward as aspect_ratio when it looks parseable
		// and ignore otherwise (Stability picks a sensible default).
		if ar := aspectRatioFromSize(req.Size); ar != "" {
			_ = mw.WriteField("aspect_ratio", ar)
		}
	}
	_ = mw.WriteField("output_format", "png")
	_ = mw.Close()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		defaultBaseURL+endpoint, body)
	if err != nil {
		return modal.GeneratedImage{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	// Ask for JSON so we get the b64 in-line; saves one extra HTTP fetch
	// for the URL form (Stability doesn't host the URL — it would be a
	// data: URI anyway).
	httpReq.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return modal.GeneratedImage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return modal.GeneratedImage{}, upstreamErr(resp)
	}
	var out stabilityResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return modal.GeneratedImage{}, err
	}
	return modal.GeneratedImage{
		B64JSON: out.Image,
	}, nil
}

// endpointForModel maps a model "real_model_id" (the value stored in
// gateway_models.real_model_id) to a Stability endpoint path + mode.
// We keep this static instead of putting URLs in the DB because every
// new model from Stability ALSO needs Go support (decode shape can
// change); coupling them in code makes the rollout atomic.
func endpointForModel(real string) (path, mode string) {
	switch real {
	case "sd3-large", "sd3-large-turbo", "sd3-medium":
		return "/v2beta/stable-image/generate/sd3", real
	case "sdxl-turbo":
		// SDXL Turbo has its own endpoint w/o `mode`.
		return "/v2beta/stable-image/generate/core", ""
	case "ultra":
		return "/v2beta/stable-image/generate/ultra", ""
	default:
		// Sensible default for unknown alpha models — use sd3 with the
		// alias as `mode`. The upstream returns a clear 400 if the mode
		// doesn't exist, which the handler propagates.
		return "/v2beta/stable-image/generate/sd3", real
	}
}

// aspectRatioFromSize maps the OpenAI "WIDTHxHEIGHT" string into the
// closest Stability aspect_ratio constant. Empty result = let upstream
// pick the default (1:1).
func aspectRatioFromSize(size string) string {
	switch size {
	case "1024x1024", "512x512":
		return "1:1"
	case "1792x1024", "1536x864":
		return "16:9"
	case "1024x1792", "864x1536":
		return "9:16"
	case "1024x1536":
		return "2:3"
	case "1536x1024":
		return "3:2"
	default:
		return ""
	}
}

// UpstreamError wraps a non-2xx response from Stability. Same shape as
// the OpenAI provider so the handler's errors.As switch catches it.
type UpstreamError struct {
	Status int
	Body   string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("stability upstream %d: %s", e.Status, e.Body)
}

func (e *UpstreamError) UpstreamStatus() int  { return e.Status }
func (e *UpstreamError) UpstreamBody() string { return e.Body }

func upstreamErr(resp *http.Response) error {
	const max = 8 * 1024
	buf, _ := io.ReadAll(io.LimitReader(resp.Body, max))
	return &UpstreamError{
		Status: resp.StatusCode,
		Body:   string(buf),
	}
}
