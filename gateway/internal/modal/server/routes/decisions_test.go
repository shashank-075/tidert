package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/modal"
	"github.com/tidert/tidert/gateway/internal/models"
)

func TestDecide_RefusesMoreThanFourImagesBeforeAnyUpstreamCall(t *testing.T) {
	h := &DecisionsHandler{}
	body := `{"model":"clef-flash","state":"photos","questions":{"x":{"type":"noul","instructions":"x?"}},"images":["a","b","c","d","e"]}`
	rec := httptest.NewRecorder()
	h.Decide(rec, httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too_many_images") {
		t.Fatalf("five images are refused with a clear code: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDecide_RefusesImagesThatAreNotAList(t *testing.T) {
	h := &DecisionsHandler{}
	body := `{"model":"clef-flash","state":"photos","questions":{"x":{"type":"noul","instructions":"x?"}},"images":"a"}`
	rec := httptest.NewRecorder()
	h.Decide(rec, httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_images") {
		t.Fatalf("images must be a list: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDecide_ADatabaseThatDoesNotAnswerIsAPassingFailure(t *testing.T) {
	ctx := context.Background()
	pool, err := db.New(ctx, "sqlite:"+filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.ApplyEmbeddedMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cipher, err := credentials.NewCipher(strings.Repeat("0123456789abcdef", 4))
	if err != nil {
		t.Fatal(err)
	}
	h := &DecisionsHandler{Registry: modal.NewRegistry(credentials.NewRepo(pool, cipher, time.Minute), models.NewRepo(pool, time.Minute))}
	decide := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.Decide(rec, httptest.NewRequest(http.MethodPost, "/v1/decisions", strings.NewReader(`{"model":"clef-flash","state":"mail","questions":{"x":{"type":"noul","instructions":"x?"}}}`)))
		return rec
	}
	if rec := decide(); rec.Code != http.StatusBadRequest {
		t.Fatalf("a model that does not exist stays a bad request: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE gateway_models RENAME TO gateway_models_away"); err != nil {
		t.Fatal(err)
	}
	if rec := decide(); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %s, want 503 with Retry-After", rec.Code, rec.Body.String())
	}
}
