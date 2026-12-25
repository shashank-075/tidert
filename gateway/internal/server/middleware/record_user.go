package middleware

import (
	"net/http"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/directory"
)

// RecordUser notes in the user directory who made the request, with the
// email and name their token carried. Memory only; written in batches.
func RecordUser(dir *directory.Directory) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p, ok := auth.FromContext(r.Context()); ok && p != nil && p.TokenType != "admin_key" && p.TokenType != "local_session" {
				name, _ := p.RawClaims["name"].(string)
				userID := p.UserID
				if p.EmbedUser != "" {
					userID = p.EmbedUser
				}
				dir.Saw(userID, p.Email, name)
			}
			next.ServeHTTP(w, r)
		})
	}
}
