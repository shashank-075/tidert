package main

import (
	"bytes"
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

func TestEvalRunner_TakesItsCredentialsFromTheApplication(t *testing.T) {
	fc := &fakeCredentials{}
	csrv := httptest.NewServer(fc)
	defer csrv.Close()
	gw := &fakeRunGateway{queued: true, spentAt: func(int) float64 { return 0.1 }, started: map[string]string{}, finished: map[string]map[string]any{}}
	gsrv := httptest.NewServer(gw)
	defer gsrv.Close()
	rt := &fakeRuntime{}
	rsrv := httptest.NewServer(rt)
	defer rsrv.Close()

	var out, errOut bytes.Buffer
	base := []string{"-gateway", gsrv.URL, "-gateway-key", "rk", "-runtime", rsrv.URL, "-once"}
	if code := runEvalRunner(append(base, "-credentials-url", csrv.URL, "-credentials-key", "ck"), &out, &errOut); code != 2 {
		t.Fatalf("credentials without the agent they are for: %d", code)
	}
	if code := runEvalRunner(append(base, "-token", "tok", "-credentials-url", csrv.URL, "-credentials-key", "ck", "-agent", "assistant"), &out, &errOut); code != 2 {
		t.Fatalf("both a token and credentials: %d", code)
	}
	if code := runEvalRunner(append(base, "-credentials-url", csrv.URL, "-credentials-key", "ck", "-agent", "assistant"), &out, &errOut); code != 0 {
		t.Fatalf("runner: %d %s %s", code, out.String(), errOut.String())
	}
	if len(rt.sent) != 4 || fc.calls < 1 || gw.runResult["status"] != "done" {
		t.Fatalf("the replay runs with the application's token: sent %v, %d calls, %v", rt.sent, fc.calls, gw.runResult)
	}
}
