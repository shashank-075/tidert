package publicapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// End-user tokens are short-lived, TideRT-signed bearer tokens ("eut_…") an
// end user's frontend presents. They are minted by the creator's server (sk_
// exchange) or for a guest (pk_ + an allowed origin), never by the end user.

var (
	ErrBadToken     = errors.New("publicapi: invalid end-user token")
	ErrExpiredToken = errors.New("publicapi: expired end-user token")
)

const (
	TokenPrefix   = "eut_"
	TokenLifetime = 15 * time.Minute
)

type EndUserClaims struct {
	ProjectID    string `json:"p"`
	EndUserID    string `json:"u"`
	Exp          int64  `json:"e"`
	Gen          int    `json:"g,omitempty"`
	AgentsCSV    string `json:"a,omitempty"`
	AllowWorkdir bool   `json:"w,omitempty"`
}

func (c EndUserClaims) Agents() []string {
	if c.AgentsCSV == "" {
		return nil
	}
	return strings.Split(c.AgentsCSV, ",")
}

// DeriveTokenKey separates the end-user signing key from any other use of the
// daemon secret, so no other token type can ever pass as an end-user token.
func DeriveTokenKey(secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("tide/public-api/end-user-token/v1"))
	return mac.Sum(nil)
}

func MintEndUserToken(key []byte, c EndUserClaims) string {
	payload, _ := json.Marshal(c)
	body := base64.RawURLEncoding.EncodeToString(payload)
	return TokenPrefix + body + "." + base64.RawURLEncoding.EncodeToString(sign(key, body))
}

func VerifyEndUserToken(key []byte, tok string, now time.Time) (EndUserClaims, error) {
	var c EndUserClaims
	rest, ok := strings.CutPrefix(strings.TrimSpace(tok), TokenPrefix)
	if !ok {
		return c, ErrBadToken
	}
	body, sig, ok := strings.Cut(rest, ".")
	if !ok || body == "" || sig == "" {
		return c, ErrBadToken
	}
	got, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || !hmac.Equal(got, sign(key, body)) {
		return c, ErrBadToken
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || json.Unmarshal(payload, &c) != nil || c.ProjectID == "" || c.EndUserID == "" {
		return EndUserClaims{}, ErrBadToken
	}
	if now.Unix() >= c.Exp {
		return EndUserClaims{}, ErrExpiredToken
	}
	return c, nil
}

func sign(key []byte, body string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return mac.Sum(nil)
}
