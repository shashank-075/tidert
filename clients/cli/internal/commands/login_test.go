package commands

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

func fakeToken(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestLogin_SavesATokenTheRuntimeAccepts(t *testing.T) {
	good := fakeToken(`{"sub":"user-7","email":"ada@example.com","exp":` + futureExp() + `}`)
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","service":"tided"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+good {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","message":"bad token"}`))
			return
		}
		_, _ = w.Write([]byte(`{"apps":[],"count":0}`))
	}))
	defer rt.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(client.EnvDaemonURL, rt.URL)
	t.Setenv(client.CredentialsEnv, "")

	var out bytes.Buffer
	if err := runLogin(context.Background(), &out, fakeToken(`{"sub":"intruder"}`)); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a token the runtime refuses is not saved: %v", err)
	}
	if creds, _ := client.LoadCredentials(); creds != nil {
		t.Fatalf("nothing is saved after a refusal, got %+v", creds)
	}

	if err := runLogin(context.Background(), &out, "  "+good+"\n"); err != nil {
		t.Fatalf("login: %v", err)
	}
	creds, _ := client.LoadCredentials()
	if creds == nil || creds.AccessToken != good || creds.Email != "ada@example.com" || creds.UserID != "user-7" {
		t.Fatalf("the accepted token and who it names are saved, got %+v", creds)
	}
	if !strings.Contains(out.String(), "ada@example.com") {
		t.Fatalf("login says who is signed in: %q", out.String())
	}
}

func TestLogin_RefusesAnExpiredToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	err := runLogin(context.Background(), &bytes.Buffer{}, fakeToken(`{"sub":"u","exp":1000}`))
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("an expired token is refused before any call: %v", err)
	}
}

func futureExp() string {
	return strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
}
