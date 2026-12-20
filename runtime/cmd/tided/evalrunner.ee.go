package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const evalRunnerUsage = `usage: tided eval-runner -gateway URL -gateway-key KEY (-token TOKEN | -credentials-url URL -credentials-key KEY) [flags]

Plays the evaluation runs started from the gateway's dashboard. It asks the
gateway for a queued run, replays each case on this runtime as tided eval
does, and reports every conversation and its comparison back, so the
dashboard follows the run and sets each message beside its original.

Before each message it reads what the run has spent, as the gateway measured
it, and stops when the run's budget is reached or someone stopped the run.
The gateway key needs the evals:run scope; the runtime token, agents:run.

When the replayed user's tools need their own short-lived credentials, the
application serves them at -credentials-url: the runner POSTs {"agent": …}
with -credentials-key as bearer and gets {"token": …, "expires_in": seconds},
the application having given the runtime the user's fresh credentials. The
runner asks again before each message and on its own clock, so a long turn
keeps valid credentials.
`

type runnerOpts struct {
	gateway, gatewayKey string
	runtime, token      string
	credsURL, credsKey  string
	agent               string
	name                string
	poll                time.Duration
	turnWait            time.Duration
	once                bool
}

type claimedRun struct {
	ID            int64   `json:"id"`
	Name          string  `json:"name"`
	Mode          string  `json:"mode"`
	Model         string  `json:"model"`
	FromMessage   int     `json:"from_message"`
	Messages      int     `json:"messages"`
	BudgetUSD     float64 `json:"budget_usd"`
	SpentUSD      float64 `json:"spent_usd"`
	Status        string  `json:"status"`
	StopRequested bool    `json:"stop_requested"`
	Experiment    string  `json:"experiment"`
}

type claimedCase struct {
	CaseID      int64   `json:"case_id"`
	Title       string  `json:"title"`
	EstimateUSD float64 `json:"estimate_usd"`
	Status      string  `json:"status"`
}

func runEvalRunner(args []string, stdout, stderr io.Writer) int {
	var o runnerOpts
	fs := flag.NewFlagSet("eval-runner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, evalRunnerUsage); fs.PrintDefaults() }
	fs.StringVar(&o.gateway, "gateway", os.Getenv("TIDE_EVAL_GATEWAY"), "gateway URL (or TIDE_EVAL_GATEWAY)")
	fs.StringVar(&o.gatewayKey, "gateway-key", os.Getenv("TIDE_EVAL_GATEWAY_KEY"), "gateway API key with the evals:run scope (or TIDE_EVAL_GATEWAY_KEY)")
	fs.StringVar(&o.runtime, "runtime", envOr("TIDE_EVAL_RUNTIME", "http://127.0.0.1:8000"), "runtime to replay on (or TIDE_EVAL_RUNTIME)")
	fs.StringVar(&o.token, "token", os.Getenv("TIDE_EVAL_TOKEN"), "bearer token for the runtime's /v1 API (or TIDE_EVAL_TOKEN)")
	fs.StringVar(&o.credsURL, "credentials-url", os.Getenv("TIDE_EVAL_CREDENTIALS_URL"), "URL serving fresh credentials for the replayed user, instead of -token (or TIDE_EVAL_CREDENTIALS_URL)")
	fs.StringVar(&o.credsKey, "credentials-key", os.Getenv("TIDE_EVAL_CREDENTIALS_KEY"), "bearer for -credentials-url (or TIDE_EVAL_CREDENTIALS_KEY)")
	fs.StringVar(&o.agent, "agent", os.Getenv("TIDE_EVAL_AGENT"), "agent to replay with (default: each original's; or TIDE_EVAL_AGENT)")
	fs.StringVar(&o.name, "name", envOr("TIDE_EVAL_RUNNER_NAME", hostName()), "name the dashboard shows for this runner")
	fs.DurationVar(&o.poll, "poll", 10*time.Second, "how often to ask for a queued run")
	fs.DurationVar(&o.turnWait, "turn-timeout", 0, "give up on a message after this long (0 = wait)")
	fs.BoolVar(&o.once, "once", false, "play the next queued run, if any, then exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if o.gateway == "" || o.gatewayKey == "" || (o.token == "") == (o.credsURL == "") || (o.credsURL != "" && (o.credsKey == "" || o.agent == "")) {
		fmt.Fprintln(stderr, "eval-runner: give -token, or -credentials-url with -credentials-key and -agent")
		fs.Usage()
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r := &evalRunner{o: o, gw: &gatewayClient{base: strings.TrimRight(o.gateway, "/"), key: o.gatewayKey, http: &http.Client{Timeout: time.Minute}}, out: stdout}
	if o.credsURL != "" {
		r.creds = newCredentials(o.credsURL, o.credsKey, o.agent)
		if _, err := r.creds.Token(); err != nil {
			fmt.Fprintf(stderr, "eval-runner: %v\n", err)
			return 1
		}
		go r.creds.Keep(ctx, func(err error) { fmt.Fprintf(stderr, "eval-runner: renew credentials: %v\n", err) })
	}
	fmt.Fprintf(stdout, "eval runner %q: runs from %s, replays on %s\n", o.name, o.gateway, o.runtime)
	for {
		played, err := r.playNext(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "eval-runner: %v\n", err)
		}
		if o.once {
			if err != nil {
				return 1
			}
			return 0
		}
		if played {
			continue
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(o.poll):
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func hostName() string {
	h, _ := os.Hostname()
	return h
}

type evalRunner struct {
	o     runnerOpts
	gw    *gatewayClient
	out   io.Writer
	creds *credentials
}

func (r *evalRunner) send(method, path string, body any, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.gw.base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+r.gw.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := r.gw.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return res.StatusCode, json.Unmarshal(raw, out)
	}
	return res.StatusCode, nil
}

// playNext claims a queued run and plays it; false when none was queued.
func (r *evalRunner) playNext(ctx context.Context) (bool, error) {
	var claimed struct {
		Run     *claimedRun   `json:"run"`
		Results []claimedCase `json:"results"`
		Variant string        `json:"variant"`
	}
	code, err := r.send(http.MethodPost, "/v1/evals/claim", map[string]any{"runner": r.o.name}, &claimed)
	if err != nil {
		return false, err
	}
	if code == http.StatusNoContent || claimed.Run == nil {
		return false, nil
	}
	run := claimed.Run
	fmt.Fprintf(r.out, "\nrun #%d %q: %d cases, %s mode, budget $%.2f\n", run.ID, run.Name, len(claimed.Results), run.Mode, run.BudgetUSD)
	status, reason := r.play(ctx, run, claimed.Results, claimed.Variant)
	if _, err := r.send(http.MethodPost, fmt.Sprintf("/v1/evals/runs/%d/finish", run.ID), map[string]any{"status": status, "error": reason}, nil); err != nil {
		return true, err
	}
	fmt.Fprintf(r.out, "run #%d %s %s\n", run.ID, status, reason)
	return true, nil
}

// state reads the run as the gateway sees it now: its spend and whether
// someone asked it to stop.
func (r *evalRunner) state(id int64) (claimedRun, error) {
	var got struct {
		Run claimedRun `json:"run"`
	}
	_, err := r.send(http.MethodGet, fmt.Sprintf("/v1/evals/runs/%d", id), nil, &got)
	return got.Run, err
}

// mustStop says why the run cannot go on, or "".
func (r *evalRunner) mustStop(ctx context.Context, run *claimedRun, next float64) string {
	if ctx.Err() != nil {
		return "the runner was shut down"
	}
	now, err := r.state(run.ID)
	if err != nil {
		return fmt.Sprintf("the spend could not be read from the gateway (%v)", err)
	}
	if now.StopRequested || now.Status != "running" {
		return "stopped from the dashboard"
	}
	if now.SpentUSD+next > run.BudgetUSD {
		return fmt.Sprintf("budget reached: $%.2f spent of $%.2f", now.SpentUSD, run.BudgetUSD)
	}
	return ""
}

func (r *evalRunner) play(ctx context.Context, run *claimedRun, cases []claimedCase, variant string) (string, string) {
	failed := 0
	for _, c := range cases {
		if c.Status != "pending" {
			continue
		}
		if why := r.mustStop(ctx, run, 0); why != "" {
			return "stopped", why
		}
		outcome := r.playCase(ctx, run, c)
		stop, _ := outcome["stopped"].(string)
		delete(outcome, "stopped")
		if _, err := r.send(http.MethodPost, fmt.Sprintf("/v1/evals/runs/%d/cases/%d/finish", run.ID, c.CaseID), outcome, nil); err != nil {
			return "failed", fmt.Sprintf("could not report case %d: %v", c.CaseID, err)
		}
		if outcome["status"] == "failed" {
			failed++
		}
		if stop != "" {
			return "stopped", stop
		}
	}
	if failed > 0 {
		return "done", fmt.Sprintf("%d of %d cases failed", failed, len(cases))
	}
	return "done", ""
}

func (r *evalRunner) playCase(ctx context.Context, run *claimedRun, c claimedCase) map[string]any {
	fail := func(err error) map[string]any {
		return map[string]any{"status": "failed", "error": err.Error()}
	}
	raw, err := r.gw.get(fmt.Sprintf("/v1/evals/runs/%d/cases/%d/source", run.ID, c.CaseID))
	if err != nil {
		return fail(fmt.Errorf("read the case: %w", err))
	}
	src, err := parseSource(raw)
	if err != nil {
		return fail(err)
	}
	messages := src.window(run.FromMessage, run.Messages)
	if len(messages) == 0 {
		return fail(fmt.Errorf("the original has %d messages: none from message %d", len(src.messages), max(run.FromMessage, 1)))
	}
	o := replayOpts{runtime: r.o.runtime, token: r.o.token, creds: r.creds, agent: r.o.agent, model: run.Model, mode: run.Mode, from: run.FromMessage, turnWait: r.o.turnWait}
	if o.agent == "" {
		o.agent = src.agent
	}
	fmt.Fprintf(r.out, "case #%d %s: %d messages\n", c.CaseID, c.Title, len(messages))
	var starts, durations []int64
	stopReason := ""
	hooks := &replayHooks{
		started: func(conv string) error {
			_, err := r.send(http.MethodPost, fmt.Sprintf("/v1/evals/runs/%d/cases/%d/start", run.ID, c.CaseID), map[string]any{"replay_session_id": conv}, nil)
			return err
		},
		beforeTurn: func(int) error {
			if why := r.mustStop(ctx, run, 0); why != "" {
				stopReason = why
				return errStopped
			}
			return nil
		},
		turnStarted: func(_ int, at time.Time) { starts = append(starts, at.UnixNano()) },
		turnEnded:   func(_ int, took time.Duration) { durations = append(durations, took.Milliseconds()) },
	}
	_, rep, err := replayOnce(o, src, messages, r.out, hooks)
	out := map[string]any{"status": "done", "message_starts": starts, "message_durations_ms": durations}
	if rep != nil {
		out["verdicts"], out["matches"] = rep.Verdicts, rep.Matches
	}
	switch {
	case errors.Is(err, errStopped):
		out["stopped"] = stopReason
		out["error"] = fmt.Sprintf("stopped after %d of %d messages: %s", len(starts), len(messages), stopReason)
	case err != nil:
		out["status"], out["error"] = "failed", err.Error()
	}
	return out
}
