package systemone

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/gateway/internal/modal"
)

func TestDecide_ForwardsTheSystemOneBodyAndReturnsAnswersWithUsage(t *testing.T) {
	var got map[string]json.RawMessage
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"model":"jev-1.13.0","answers":{"tool":{"choice":"a","probabilities":{"a":0.9,"b":0.1}}},"usage":{"input_tokens":120,"output_tokens":30}}`))
	}))
	defer srv.Close()
	out, err := New().Decide(context.Background(), "jev-1.13.0", "k", modal.DecideRequest{
		State: json.RawMessage(`{"request":"q"}`), Questions: json.RawMessage(`{"tool":{"type":"choice"}}`), BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/systemone" || auth != "Bearer k" || string(got["model"]) != `"jev-1.13.0"` || string(got["state"]) != `{"request":"q"}` {
		t.Fatalf("path %s auth %s body %v", path, auth, got)
	}
	if out.InputTokens != 120 || out.OutputTokens != 30 || len(out.Answers) == 0 {
		t.Fatalf("out = %+v", out)
	}
}

func TestDecide_ARefusalIsAnUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no credits"}`, http.StatusPaymentRequired)
	}))
	defer srv.Close()
	_, err := New().Decide(context.Background(), "m", "k", modal.DecideRequest{
		State: json.RawMessage(`{}`), Questions: json.RawMessage(`{"q":{}}`), BaseURL: srv.URL + "/v1/systemone",
	})
	up, ok := modal.AsUpstream(err)
	if !ok || up.UpstreamStatus() != http.StatusPaymentRequired {
		t.Fatalf("err = %v, want an upstream 402 the gateway forwards", err)
	}
}
