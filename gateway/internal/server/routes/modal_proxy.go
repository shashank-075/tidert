// Package-level reverse proxy that forwards modality routes
// (`/v1/audio/speech`, `/v1/audio/translations`, `/v1/images/*`,
// `/v1/videos/*`, `/v1/realtime`) from gateway-go (:8002) to
// gateway-modal-go (:8003) so SDK clients can hit ONE base URL
// regardless of whether the path lands on the chat binary or the
// modal binary.
//
// Why a proxy and not a direct mount of the modal handlers here:
// the two binaries deliberately run as separate processes for crash
// isolation (audio/image upload can OOM, video gen can hang for 5
// minutes, realtime WS sessions can leak resources — none of which
// must be allowed to take down chat). Proxying preserves the
// isolation contract: if modal crashes, gateway-go simply returns
// 502 on modal paths and keeps serving chat.
//
// What this DOESN'T do:
//   - It does NOT re-auth. Modal has its own auth chain (same JWKS,
//     same APIKeyVerifier, same scope rules); a double-check here
//     would just burn cache lookups.
//   - It does NOT enforce quota / global cost on the gateway-go side.
//     Modal already does. Keeping the proxy thin avoids divergence.
//   - It does NOT rate-limit. Modal has its own admission pool +
//     limiter; gateway-go's IP/user limiter only fires when modal
//     is bypassed via direct :8003 access (rare).
//
// What it DOES:
//   - Plain HTTP path: httputil.ReverseProxy with the original
//     headers preserved (Authorization, Content-Type, anything else
//     the client sent).
//   - WebSocket path (/v1/realtime): manual hijack + bidirectional
//     copy, because httputil.ReverseProxy can't upgrade.
package routes

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/rs/zerolog/log"
)

// ModalProxyHandler builds a single http.Handler that routes the
// modal-binary paths to `targetURL`. Wire it into the chi router
// BEFORE the auth chain — auth happens on the modal side.
type ModalProxyHandler struct {
	httpProxy *httputil.ReverseProxy
	target    *url.URL
}

func NewModalProxyHandler(targetURL string) (*ModalProxyHandler, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return nil, err
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	rp.Transport = &http.Transport{
		MaxIdleConns:        1024,
		MaxIdleConnsPerHost: 512,
		IdleConnTimeout:     120 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	// FlushInterval -1 = flush as soon as bytes arrive. Critical for
	// TTS streams (audio chunks) and SSE (image-gen progress events).
	rp.FlushInterval = -1
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Warn().Err(err).Str("path", r.URL.Path).Msg("modal proxy upstream error")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"detail":{"code":"modal_upstream_unavailable","reason":"gateway-modal-go did not respond"}}`))
	}
	return &ModalProxyHandler{httpProxy: rp, target: u}, nil
}

// ServeHTTP forwards every request — plain HTTP or WebSocket — to
// the upstream. Since Go 1.20 `httputil.ReverseProxy` natively handles
// Upgrade requests (it preserves the Upgrade header through the
// hop-by-hop filter and does the hijack + bidirectional copy
// internally), so a single ReverseProxy is enough for both surfaces.
func (h *ModalProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.httpProxy.ServeHTTP(w, r)
}
