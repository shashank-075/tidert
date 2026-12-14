package client

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const CredentialsFile = ".tide/credentials.json"

const CredentialsEnv = "TIDE_TOKEN"

type Credentials struct {
	AccessToken string  `json:"access_token"`
	ExpiresAt   float64 `json:"expires_at,omitempty"`
	UserID      string  `json:"user_id,omitempty"`
	Email       string  `json:"email,omitempty"`
	Name        string  `json:"name,omitempty"`
}

func LoadCredentials() (*Credentials, error) {
	if tok := os.Getenv(CredentialsEnv); tok != "" {
		return CredentialsFromToken(tok), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("credentials: home dir: %w", err)
	}
	path := filepath.Join(home, CredentialsFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("credentials: read %s: %w", path, err)
	}
	var creds Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("credentials: decode %s: %w", path, err)
	}
	if creds.AccessToken == "" {
		return nil, fmt.Errorf("credentials: %s missing access_token", path)
	}
	return &creds, nil
}

func CredentialsPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("credentials: home dir: %w", err)
	}
	return filepath.Join(home, CredentialsFile), nil
}

func SaveCredentials(creds *Credentials) error {
	if creds == nil || creds.AccessToken == "" {
		return errors.New("credentials: refusing to save empty creds")
	}
	path, err := CredentialsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("credentials: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return fmt.Errorf("credentials: encode: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("credentials: write tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("credentials: rename: %w", err)
	}
	return nil
}

func DeleteCredentials() error {
	path, err := CredentialsPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("credentials: remove: %w", err)
	}
	return nil
}

func (c *Credentials) IsExpired(leeway time.Duration) bool {
	if c == nil || c.ExpiresAt == 0 {
		return false
	}
	exp := time.Unix(int64(c.ExpiresAt), 0)
	return time.Now().Add(leeway).After(exp)
}

func DefaultUserID(creds *Credentials) string {
	if creds != nil && creds.UserID != "" {
		return creds.UserID
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u := os.Getenv("USERNAME"); u != "" {
		return u
	}
	return "anonymous"
}

// CredentialsFromToken reads who a token names and when it expires from its
// claims. The claims are not verified here: the runtime verifies the token
// on every call.
func CredentialsFromToken(token string) *Credentials {
	c := &Credentials{AccessToken: token}
	if cl := decodeJWTClaims(token); cl != nil {
		c.ExpiresAt = cl.Exp
		c.UserID = firstNonEmpty(cl.UserID, cl.Sub)
		c.Email = cl.Email
		c.Name = firstNonEmpty(cl.Name, cl.DisplayName)
	}
	return c
}

type jwtClaims struct {
	Exp         float64 `json:"exp"`
	Sub         string  `json:"sub"`
	UserID      string  `json:"user_id"`
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name"`
}

func decodeJWTClaims(token string) *jwtClaims {
	if token == "" {
		return nil
	}
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {

		payload, err = base64.StdEncoding.DecodeString(parts[1])
		if err != nil {
			return nil
		}
	}
	var c jwtClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil
	}
	return &c
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
