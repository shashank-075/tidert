package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtractAuthToken_BearerAndXAPIKey(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		wantTok string
		wantOK  bool
	}{
		{
			name:    "bearer_token",
			headers: map[string]string{"Authorization": "Bearer sk-bearer-1"},
			wantTok: "sk-bearer-1",
			wantOK:  true,
		},
		{
			name:    "x_api_key_only",
			headers: map[string]string{"X-Api-Key": "  sk-key-2  "},
			wantTok: "sk-key-2",
			wantOK:  true,
		},
		{
			name:    "authorization_takes_precedence_over_x_api_key",
			headers: map[string]string{"Authorization": "Bearer jwt-tok", "X-Api-Key": "sk-key-2"},
			wantTok: "jwt-tok",
			wantOK:  true,
		},
		{
			name:    "malformed_authorization_is_not_masked_by_x_api_key",
			headers: map[string]string{"Authorization": "Basic abc", "X-Api-Key": "sk-key-2"},
			wantTok: "",
			wantOK:  false,
		},
		{
			name:    "empty_x_api_key",
			headers: map[string]string{"X-Api-Key": "   "},
			wantTok: "",
			wantOK:  false,
		},
		{
			name:    "missing_both",
			headers: nil,
			wantTok: "",
			wantOK:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			got, ok := extractAuthToken(r)
			if ok != tc.wantOK || got != tc.wantTok {
				t.Fatalf("extractAuthToken() = (%q, %v), want (%q, %v)", got, ok, tc.wantTok, tc.wantOK)
			}
		})
	}
}

func TestEmbedUserMayCall_MessagesAndCountTokens(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		if !embedUserMayCall(http.MethodPost, path) {
			t.Fatalf("expected embedUserMayCall(POST, %s) to be true", path)
		}
	}
}

func TestRejectAuth_DualErrorEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	rejectAuth(rec, "invalid_token: expired")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("code=%d, want 401", rec.Code)
	}
	var body struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
		Error  struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Type != "error" || body.Detail != "invalid_token: expired" || body.Error.Type != "authentication_error" {
		t.Fatalf("unexpected payload: %+v", body)
	}
}

func TestRequireScope_NoPrincipalWithXAPIKeyHeader(t *testing.T) {
	mw := RequireScope("chat:write")
	next := &nextOK{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("X-Api-Key", "sk-dummy")
	mw(next).ServeHTTP(w, r)
	if next.called || w.Code != http.StatusForbidden {
		t.Fatalf("called=%v code=%d, want false/403", next.called, w.Code)
	}
}

func TestExtractAuthToken_ZeroAllocs(t *testing.T) {
	rBearer := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rBearer.Header.Set("Authorization", "Bearer sk-zero-alloc-token-1234567890")
	if allocs := testing.AllocsPerRun(1000, func() {
		tok, ok := extractAuthToken(rBearer)
		if !ok || tok == "" {
			t.Fatal("expected valid bearer token")
		}
	}); allocs != 0 {
		t.Fatalf("extractAuthToken(Bearer) allocs = %v, want 0", allocs)
	}

	rKey := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	rKey.Header.Set("X-Api-Key", "sk-zero-alloc-apikey-1234567890")
	if allocs := testing.AllocsPerRun(1000, func() {
		tok, ok := extractAuthToken(rKey)
		if !ok || tok == "" {
			t.Fatal("expected valid x-api-key token")
		}
	}); allocs != 0 {
		t.Fatalf("extractAuthToken(X-Api-Key) allocs = %v, want 0", allocs)
	}
}

func BenchmarkExtractAuthToken_Bearer(b *testing.B) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer sk-zero-alloc-token-1234567890")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = extractAuthToken(r)
	}
}

func BenchmarkExtractAuthToken_XAPIKey(b *testing.B) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("X-Api-Key", "sk-zero-alloc-apikey-1234567890")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = extractAuthToken(r)
	}
}
