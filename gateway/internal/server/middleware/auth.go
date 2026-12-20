package middleware

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tidert/tidert/gateway/internal/wire"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/auth"
)

const serviceProofHeader = "X-Runtime-Service"

func RequireAuth(v *auth.Verifier, embedProof string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := extractAuthToken(r)
			if !ok {
				rejectAuth(w, "missing_or_malformed_authorization_header")
				return
			}

			principal, err := v.Verify(token)
			if err != nil {
				log.Debug().Err(err).Msg("token verify failed")
				rejectAuth(w, "invalid_token: "+err.Error())
				return
			}

			if principal.EmbedUser != "" && (!embedUserMayCall(r.Method, r.URL.Path) || !serviceProofValid(r, embedProof)) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"detail":"embed_scope"}`))
				return
			}
			ctx := auth.WithPrincipal(r.Context(), principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func extractAuthToken(r *http.Request) (string, bool) {
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		const prefixLen = len("Bearer ")
		if len(authHeader) <= prefixLen {
			return "", false
		}
		prefix := authHeader[:prefixLen]
		if prefix != "Bearer " && !strings.EqualFold(prefix, "Bearer ") {
			return "", false
		}
		token := strings.TrimSpace(authHeader[prefixLen:])
		return token, token != ""
	}
	if apiKey := strings.TrimSpace(r.Header.Get("X-Api-Key")); apiKey != "" {
		return apiKey, true
	}
	return "", false
}

func rejectAuth(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "error",
		"detail": detail,
		"error": map[string]any{
			"type":    "authentication_error",
			"message": authMessage(detail),
		},
	})
}

func authMessage(detail string) string {
	switch {
	case detail == "missing_or_malformed_authorization_header":
		return "No API key provided. Send it in the Authorization header: Bearer <your key>."
	case strings.HasSuffix(detail, "api_key_not_found"):
		return "Invalid API key. It may have been revoked or may have expired."
	}
	return detail
}

var embedUserRoutes = map[string]string{
	"/v1/chat/completions":      http.MethodPost,
	"/v1/completions":           http.MethodPost,
	"/v1/responses":             http.MethodPost,
	"/v1/messages":              http.MethodPost,
	"/v1/messages/count_tokens": http.MethodPost,
	"/v1/embeddings":            http.MethodPost,
	"/v1/audio/transcriptions":  http.MethodPost,
	"/v1/models":                http.MethodGet,
}

func serviceProofValid(r *http.Request, want string) bool {
	got := r.Header.Get(serviceProofHeader)
	if got == "" {
		got = wire.Header(r.Header, "Service")
	}
	return want != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func embedUserMayCall(method, path string) bool {
	want, ok := embedUserRoutes[path]
	return ok && want == method
}
