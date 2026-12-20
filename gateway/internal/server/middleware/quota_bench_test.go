package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/gateway/internal/auth"
)

type discardWriter struct{ h http.Header }

func (d *discardWriter) Header() http.Header         { return d.h }
func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardWriter) WriteHeader(int)             {}

// benchQuotaGate measures a quota gate on one request reused by each worker,
// so only the gate itself is timed.
func benchQuotaGate(b *testing.B, gate func(http.Handler) http.Handler, appID string) {
	h := gate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	p := &auth.Principal{UserID: "user-1", TokenType: "access"}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		w := &discardWriter{h: http.Header{}}
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		if appID != "" {
			r.Header.Set("X-Runtime-App-Id", appID)
		}
		r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		for pb.Next() {
			h.ServeHTTP(w, r)
		}
	})
}

func BenchmarkRequireQuota_NoProductsNoEngine(b *testing.B) {
	benchQuotaGate(b, RequireQuota(nil, nil), "")
}
