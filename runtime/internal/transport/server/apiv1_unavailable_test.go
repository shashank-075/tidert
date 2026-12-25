package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestV1_AnUnavailableServiceSaysSoWithACode(t *testing.T) {
	rec := httptest.NewRecorder()
	v1Fail(rec, httptest.NewRequest(http.MethodGet, "/v1/events", nil), v1Problem{Status: http.StatusServiceUnavailable})
	var out struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || out.Error.Code != "unavailable" || out.Error.Message == "" || !out.Error.Retryable {
		t.Fatalf("503 answer: %d %s", rec.Code, rec.Body.String())
	}
}
