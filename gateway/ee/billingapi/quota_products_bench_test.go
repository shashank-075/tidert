package billingapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/gateway/ee/products"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/server/middleware"
)

type discardWriter struct{ h http.Header }

func (d *discardWriter) Header() http.Header         { return d.h }
func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (d *discardWriter) WriteHeader(int)             {}

func BenchmarkRequireQuota_CatalogAppOutsideProducts(b *testing.B) {
	cat, _ := products.ParseCatalog(`[{"id":"zuri","apps":["tide-craft"],"tiers":[{"id":"pro","credits":500}]}]`)
	h := middleware.RequireQuota(nil, productGate(products.NewStore(nil, cat)))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	p := &auth.Principal{UserID: "user-1", TokenType: "access"}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		w := &discardWriter{h: http.Header{}}
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		r.Header.Set("X-Runtime-App-Id", "other-app")
		r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		for pb.Next() {
			h.ServeHTTP(w, r)
		}
	})
}
