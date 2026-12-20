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
)

type fakeRunGateway struct {
	mu        sync.Mutex
	queued    bool
	from      int
	model     string
	spentAt   func(reads int) float64
	stopAt    int
	reads     int
	started   map[string]string
	finished  map[string]map[string]any
	runResult map[string]any
}

func (f *fakeRunGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer rk" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/evals/claim":
		if !f.queued {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		f.queued = false
		fmt.Fprintf(w, `{"run":{"id":5,"name":"Runtime 2","mode":"recorded","model":%q,"from_message":%d,"messages":0,"budget_usd":1,"status":"running"},
			"results":[{"case_id":1,"title":"Follow up","status":"pending"},{"case_id":2,"title":"Blitz mail","status":"pending"}],"variant":"replay"}`, f.model, f.from)
	case r.Method == "GET" && r.URL.Path == "/v1/evals/runs/5":
		f.reads++
		stop := f.stopAt > 0 && f.reads >= f.stopAt
		fmt.Fprintf(w, `{"run":{"id":5,"status":"running","stop_requested":%t,"spent_usd":%g,"budget_usd":1}}`, stop, f.spentAt(f.reads))
	case r.URL.Path == "/v1/evals/runs/5/cases/1/source":
		fmt.Fprint(w, recorded)
	case r.URL.Path == "/v1/evals/runs/5/cases/2/source":
		fmt.Fprint(w, frozenCase)
	case strings.HasSuffix(r.URL.Path, "/start"):
		f.started[r.URL.Path] = body["replay_session_id"].(string)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, "/v1/evals/runs/5/cases/") && strings.HasSuffix(r.URL.Path, "/finish"):
		f.finished[r.URL.Path] = body
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/v1/evals/runs/5/finish":
		f.runResult = body
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestEvalRunner_ARunStartedFromTheDashboardIsPlayedAndReportedMessageByMessage(t *testing.T) {
	gw := &fakeRunGateway{queued: true, model: "m-new", spentAt: func(int) float64 { return 0.1 }, started: map[string]string{}, finished: map[string]map[string]any{}}
	gsrv := httptest.NewServer(gw)
	defer gsrv.Close()
	rt := &fakeRuntime{}
	rsrv := httptest.NewServer(rt)
	defer rsrv.Close()
	args := []string{"-gateway", gsrv.URL, "-gateway-key", "rk", "-runtime", rsrv.URL, "-token", "tok", "-once"}

	var out, errOut bytes.Buffer
	if code := runEvalRunner(args, &out, &errOut); code != 0 {
		t.Fatalf("runner: %d %s %s", code, out.String(), errOut.String())
	}
	if strings.Join(rt.sent, "|") != "Follow up with Blitz|Now Club Space|Find the Blitz deal|Draft the mail to them" || rt.model != "m-new" {
		t.Fatalf("every message of every case, with the run's model: %v %q", rt.sent, rt.model)
	}
	if gw.started["/v1/evals/runs/5/cases/1/start"] != "rep-1" || gw.started["/v1/evals/runs/5/cases/2/start"] != "rep-1" {
		t.Fatalf("each case reports its conversation before its first message: %v", gw.started)
	}
	first := gw.finished["/v1/evals/runs/5/cases/1/finish"]
	if first["status"] != "done" || len(first["message_starts"].([]any)) != 2 || first["matches"] == nil {
		t.Fatalf("the first case's outcome: %v", first)
	}
	if _, extra := first["stopped"]; extra {
		t.Fatalf("the outcome holds only what the gateway reads: %v", first)
	}
	if gw.runResult["status"] != "done" {
		t.Fatalf("the run: %v", gw.runResult)
	}

	rt.sent = nil
	gw.queued, gw.stopAt, gw.reads, gw.runResult = true, 3, 0, nil
	gw.finished = map[string]map[string]any{}
	out.Reset()
	if code := runEvalRunner(args, &out, &errOut); code != 0 {
		t.Fatalf("runner: %d %s", code, errOut.String())
	}
	if strings.Join(rt.sent, "|") != "Follow up with Blitz" {
		t.Fatalf("a run stopped from the dashboard sends no further message: %v", rt.sent)
	}
	stopped := gw.finished["/v1/evals/runs/5/cases/1/finish"]
	if stopped["status"] != "done" || !strings.Contains(stopped["error"].(string), "stopped after 1 of 2 messages: stopped from the dashboard") {
		t.Fatalf("the stopped case keeps what it replayed: %v", stopped)
	}
	if gw.runResult["status"] != "stopped" || gw.finished["/v1/evals/runs/5/cases/2/finish"] != nil {
		t.Fatalf("the run ends stopped, before its next case: %v %v", gw.runResult, gw.finished)
	}

	rt.sent = nil
	gw.queued, gw.stopAt, gw.reads, gw.runResult = true, 0, 0, nil
	gw.spentAt = func(reads int) float64 { return 0.6 * float64(reads-1) }
	if code := runEvalRunner(args, &out, &errOut); code != 0 {
		t.Fatalf("runner: %d %s", code, errOut.String())
	}
	if len(rt.sent) != 1 || gw.runResult["status"] != "stopped" || !strings.Contains(gw.runResult["error"].(string), "budget reached: $1.20 spent of $1.00") {
		t.Fatalf("the run stops at its budget, measured before each message: %v %v", rt.sent, gw.runResult)
	}

	rt.sent, rt.history = nil, nil
	gw.queued, gw.from, gw.spentAt = true, 2, func(int) float64 { return 0.1 }
	gw.finished = map[string]map[string]any{}
	if code := runEvalRunner(args, &out, &errOut); code != 0 {
		t.Fatalf("runner: %d %s", code, errOut.String())
	}
	if strings.Join(rt.sent, "|") != "Now Club Space" || strings.Join(rt.history, ",") != "2" {
		t.Fatalf("a run taken up at message 2 gives the conversation the original's history, then sends what follows: sent %v, history %v", rt.sent, rt.history)
	}
	taken := gw.finished["/v1/evals/runs/5/cases/1/finish"]
	if len(taken["message_starts"].([]any)) != 1 || len(taken["message_durations_ms"].([]any)) != 1 {
		t.Fatalf("each message sent is timed: %v", taken)
	}
	if frozen := gw.finished["/v1/evals/runs/5/cases/2/finish"]; frozen["status"] != "failed" || !strings.Contains(frozen["error"].(string), "needs the runtime's own recording") {
		t.Fatalf("a frozen gateway case cannot be taken up at a later message: %v", frozen)
	}
	gw.from = 0

	rt.sent = nil
	gw.queued = false
	if code := runEvalRunner(args, &out, &errOut); code != 0 || len(rt.sent) != 0 {
		t.Fatalf("with nothing queued the runner plays nothing: %d %v", code, rt.sent)
	}
}
