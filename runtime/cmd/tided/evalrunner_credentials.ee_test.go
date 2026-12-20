package main

import (
	"bytes"
	"net/http/httptest"
	"testing"
)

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
