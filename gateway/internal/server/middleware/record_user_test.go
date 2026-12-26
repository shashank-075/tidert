package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/gateway/internal/auth"
)

type seenUsers map[string]string

func (s seenUsers) Saw(userID, email, name string) { s[userID] = name + " <" + email + ">" }

func TestRecordUserNamesTheUserAndNotTheOwnerWhoPays(t *testing.T) {
	seen := seenUsers{}
	h := RecordUser(seen)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, p := range []*auth.Principal{
		{UserID: "owner", EmbedUser: "eu_1", RawClaims: map[string]any{"email": "alice@agency.test", "name": "Alice Martin"}},
		{UserID: "u2", Email: "ben@agency.test", RawClaims: map[string]any{"name": "Ben"}},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		h.ServeHTTP(httptest.NewRecorder(), r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}
	if len(seen) != 2 || seen["eu_1"] != "Alice Martin <alice@agency.test>" || seen["u2"] != "Ben <ben@agency.test>" {
		t.Fatalf("the directory holds %v", seen)
	}
}
