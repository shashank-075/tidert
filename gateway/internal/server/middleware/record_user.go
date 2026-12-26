package middleware

import (
	"net/http"

	"github.com/tidert/tidert/gateway/internal/auth"
)

type userDirectory interface {
	Saw(userID, email, name string)
}

// RecordUser notes in the user directory who made the request, with the
// email and name their token carried. Memory only; written in batches.
func RecordUser(dir userDirectory) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, ok := auth.FromContext(r.Context()); ok && p != nil && p.TokenType != "admin_key" && p.TokenType != "local_session" {
				name, _ := p.RawClaims["name"].(string)
				userID, email := p.UserID, p.Email
				if p.EmbedUser != "" {
					// The principal is the owner who pays, so the user's own email is only in the claims.
					userID = p.EmbedUser
					email, _ = p.RawClaims["email"].(string)
				}
				dir.Saw(userID, email, name)
			}
			next.ServeHTTP(w, r)
		})
	}
}
