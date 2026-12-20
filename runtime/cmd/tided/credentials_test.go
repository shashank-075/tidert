package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCredentials struct {
	mu     sync.Mutex
	calls  int
	agents []string
}

func (f *fakeCredentials) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer ck" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body struct {
		Agent string `json:"agent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.calls++
	f.agents = append(f.agents, body.Agent)
	fmt.Fprint(w, `{"token":"tok","expires_in":240}`)
}

func TestCredentials_AreRenewedBeforeTheyEnd(t *testing.T) {
	fc := &fakeCredentials{}
	srv := httptest.NewServer(fc)
	defer srv.Close()
	now := time.Unix(1_800_000_000, 0)
	c := newCredentials(srv.URL, "ck", "assistant")
	c.now = func() time.Time { return now }
	for range 3 {
		if tok, err := c.Token(); err != nil || tok != "tok" {
			t.Fatalf("token: %q %v", tok, err)
		}
	}
	if fc.calls != 1 {
		t.Fatalf("a valid token is not asked again: %d calls", fc.calls)
	}
	now = now.Add(181 * time.Second)
	if _, err := c.Token(); err != nil || fc.calls != 2 {
		t.Fatalf("past three quarters of its life a token is renewed: %d calls, %v", fc.calls, err)
	}
	if strings.Join(fc.agents, ",") != "assistant,assistant" {
		t.Fatalf("the credentials are for the replay's agent: %v", fc.agents)
	}
	bad := newCredentials(srv.URL, "wrong", "assistant")
	if _, err := bad.Token(); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("a refused key: %v", err)
	}
}
