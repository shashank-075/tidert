package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type v1ChunkedBody struct{ io.Reader }

func (v1ChunkedBody) Close() error { return nil }

func TestV1_AnOptionalBodySentInChunksIsRead(t *testing.T) {
	x := newV1Harness(t)
	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["support","billing"]`)

	send := func(body string) (int, map[string]any) {
		req := httptest.NewRequest("POST", "/v1/users/alice/token", nil)
		req.Body = v1ChunkedBody{strings.NewReader(body)}
		req.ContentLength = -1
		req.Header.Set("Authorization", "Bearer "+sk)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		x.api.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, minted := send(`{"ttl":600,"agents":["support"]}`)
	if code != http.StatusCreated {
		t.Fatalf("mint: %d %v", code, minted)
	}
	if int(minted["expires_in"].(float64)) != 600 {
		t.Fatalf("the ttl sent in chunks was ignored: %v", minted)
	}
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	if rec, out := x.do(t, "GET", "/v1/agents/billing", auth, ""); rec.Code == http.StatusOK {
		t.Fatalf("a token asked for support only opens billing: %d %v", rec.Code, out)
	}

	if code, out := send(`{"ttl":`); code != http.StatusUnprocessableEntity {
		t.Fatalf("broken JSON sent in chunks: %d %v", code, out)
	}
	if code, out := send("  \n"); code != http.StatusCreated {
		t.Fatalf("an empty body sent in chunks keeps the defaults: %d %v", code, out)
	}
}
