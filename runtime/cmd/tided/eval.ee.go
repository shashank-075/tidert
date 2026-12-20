package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type evalOpts struct {
	replayOpts
	dataset int64
	budget  float64
	cases   int
}

type evalCase struct {
	ID          int64  `json:"id"`
	SessionID   string `json:"session_id"`
	Title       string `json:"title"`
	EventsBytes int    `json:"events_bytes"`
}

type evalItem struct {
	c        evalCase
	src      *source
	estimate float64
	skip     string
}

const evalUsage = `usage: tided eval -dataset ID [flags]

Replays every case of a gateway dataset on a runtime, as tided replay does for
one conversation: each user message is sent again in order and every tool
answers from what the original recorded, so nothing real is read or written.
Each replay joins a gateway experiment, where the dashboard compares it with
the original, case by case.

Without -yes, only the plan and its estimated cost are shown. With -budget,
the run stops before a case that would take the spend, as the gateway
measured it, past the budget.
`

func runEval(args []string, stdout, stderr io.Writer) int {
	var o evalOpts
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, evalUsage); fs.PrintDefaults() }
	fs.Int64Var(&o.dataset, "dataset", 0, "the gateway dataset to replay")
	fs.StringVar(&o.gateway, "gateway", os.Getenv("TIDE_REPLAY_GATEWAY"), "gateway URL (or TIDE_REPLAY_GATEWAY)")
	fs.StringVar(&o.gatewayKey, "gateway-key", os.Getenv("TIDE_REPLAY_GATEWAY_KEY"), "gateway admin key (or TIDE_REPLAY_GATEWAY_KEY)")
	fs.StringVar(&o.runtime, "runtime", "http://127.0.0.1:8000", "runtime to replay on")
	fs.StringVar(&o.token, "token", os.Getenv("TIDE_REPLAY_TOKEN"), "bearer token for the runtime's /v1 API (or TIDE_REPLAY_TOKEN)")
	fs.StringVar(&o.agent, "agent", "", "agent to replay with (default: each original's)")
	fs.StringVar(&o.model, "model", "", "model to replay with (default: the agent's)")
	fs.StringVar(&o.experiment, "experiment", "", "gateway experiment to add the replays to (default: dataset-ID)")
	fs.StringVar(&o.variant, "variant", "", "variant name in the experiment (default: the model, or \"replay\")")
	fs.Float64Var(&o.priceIn, "price-in", 0, "USD per million input tokens of the replay model, for the estimate")
	fs.Float64Var(&o.priceOut, "price-out", 0, "USD per million output tokens of the replay model, for the estimate")
	fs.Float64Var(&o.budget, "budget", 0, "stop before the measured spend would pass this many USD (0 = no limit)")
	fs.IntVar(&o.cases, "cases", 0, "replay only the first N cases (0 = all)")
	fs.DurationVar(&o.turnWait, "turn-timeout", 0, "give up on a turn after this long (0 = wait)")
	modeFlag(fs, &o.replayOpts)
	fs.BoolVar(&o.yes, "yes", false, "run the replays (they call models: it costs money)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := checkMode(o.mode); err != nil {
		fmt.Fprintf(stderr, "eval: %v\n", err)
		return 2
	}
	if o.dataset < 1 || o.gateway == "" || o.gatewayKey == "" {
		fs.Usage()
		return 2
	}
	if o.experiment == "" {
		o.experiment = "dataset-" + strconv.FormatInt(o.dataset, 10)
	}
	if o.variant == "" {
		o.variant = o.model
		if o.variant == "" {
			o.variant = "replay"
		}
	}
	g := &gatewayClient{base: strings.TrimRight(o.gateway, "/"), key: o.gatewayKey, http: &http.Client{Timeout: time.Minute}}
	var ds struct {
		Name string `json:"name"`
	}
	if err := g.getJSON(fmt.Sprintf("/admin/datasets/%d", o.dataset), &ds); err != nil {
		fmt.Fprintf(stderr, "eval: read the dataset: %v\n", err)
		return 1
	}
	cases, err := g.cases(o.dataset)
	if err != nil {
		fmt.Fprintf(stderr, "eval: read the cases: %v\n", err)
		return 1
	}
	if o.cases > 0 && o.cases < len(cases) {
		cases = cases[:o.cases]
	}
	items := make([]evalItem, 0, len(cases))
	for _, c := range cases {
		it := evalItem{c: c}
		it.src, err = g.source(o.dataset, c)
		switch {
		case err != nil:
			it.skip = err.Error()
		case o.mode != "live" && it.src.toolCalls == 0:
			it.skip = "no tool result was recorded: a replay would let its tools reach real systems"
		default:
			it.estimate, _ = it.src.estimate(o.replayOpts, 1, 0)
		}
		items = append(items, it)
	}
	total := printEvalPlan(stdout, o, ds.Name, items)
	if !o.yes {
		fmt.Fprintln(stdout, "\nNothing was sent. Run again with -yes to replay.")
		return 0
	}
	if o.token == "" {
		fmt.Fprintln(stderr, "eval: -token (or TIDE_REPLAY_TOKEN) is required to run")
		return 2
	}
	if o.budget > 0 && total > o.budget {
		fmt.Fprintf(stdout, "\nThe estimate ($%.2f) is over the budget ($%.2f): the run stops when the measured spend reaches it.\n", total, o.budget)
	}
	var replays []string
	done, failed, estimated := 0, 0, 0.0
	verdicts := map[string]int{}
	for i, it := range items {
		if it.skip != "" {
			continue
		}
		if o.budget > 0 {
			spent, err := g.spent(replays)
			if err != nil {
				fmt.Fprintf(stdout, "\nStopped before case %d: the spend so far could not be read from the gateway (%v).\n", it.c.ID, err)
				break
			}
			spent = max(spent, estimated)
			if spent+it.estimate > o.budget {
				fmt.Fprintf(stdout, "\nStopped before case %d: $%.4f spent, this case would take about $%.4f more, the budget is $%.2f.\n", it.c.ID, spent, it.estimate, o.budget)
				break
			}
		}
		fmt.Fprintf(stdout, "\ncase %d/%d  #%d %s\n", i+1, len(items), it.c.ID, it.c.Title)
		ro := o.replayOpts
		if ro.agent == "" {
			ro.agent = it.src.agent
		}
		conv, rep, err := replayOnce(ro, it.src, it.src.messages, stdout, nil)
		if rep != nil {
			for k, v := range rep.Verdicts {
				verdicts[k] += v
			}
		}
		if conv != "" {
			replays = append(replays, conv)
			estimated += it.estimate
		}
		if err != nil {
			failed++
			fmt.Fprintf(stdout, "failed: %v\n", err)
			continue
		}
		done++
		if err := addToExperiment(ro, conv, it.src.session); err != nil {
			fmt.Fprintf(stderr, "eval: add %s to experiment %q: %v\n", conv, o.experiment, err)
		}
	}
	if len(verdicts) > 0 {
		fmt.Fprintf(stdout, "\ntool calls against the originals: %s\n", formatCounts(verdicts))
	}
	spent, _ := g.spent(replays)
	fmt.Fprintf(stdout, "\n%d replayed, %d failed, %d skipped · $%.4f spent as measured by the gateway so far · experiment %q, variant %q\n",
		done, failed, skipped(items), spent, o.experiment, o.variant)
	if failed > 0 {
		return 1
	}
	return 0
}

func skipped(items []evalItem) int {
	n := 0
	for _, it := range items {
		if it.skip != "" {
			n++
		}
	}
	return n
}

func printEvalPlan(w io.Writer, o evalOpts, name string, items []evalItem) float64 {
	model := o.model
	if model == "" {
		model = "each agent's own"
	}
	fmt.Fprintf(w, "dataset     #%d %s, %d cases\n", o.dataset, name, len(items))
	fmt.Fprintf(w, "replay on   %s, model %s\n", o.runtime, model)
	if o.mode == "live" {
		fmt.Fprintln(w, "tools       run for real (the runtime must allow live replays: a staging runtime)")
	} else {
		fmt.Fprintln(w, "tools       answer from the originals' results")
	}
	fmt.Fprintf(w, "experiment  %s, variant %s\n\n", o.experiment, o.variant)
	total, priced := 0.0, 0
	for _, it := range items {
		switch {
		case it.skip != "":
			fmt.Fprintf(w, "  #%-6d skip  %s: %s\n", it.c.ID, it.c.Title, it.skip)
		default:
			from := "gateway view"
			if it.c.EventsBytes > 0 {
				from = "runtime recording"
			}
			cost := "no estimate"
			if it.estimate > 0 {
				cost = fmt.Sprintf("~$%.4f", it.estimate)
				total += it.estimate
				priced++
			}
			fmt.Fprintf(w, "  #%-6d %d messages, %d tool results (%s), %s  %s\n", it.c.ID, len(it.src.messages), it.src.toolCalls, from, cost, it.c.Title)
		}
	}
	runnable := len(items) - skipped(items)
	fmt.Fprintf(w, "\nestimate    about $%.2f for %d of %d cases that can run", total, priced, runnable)
	if priced < runnable {
		fmt.Fprint(w, " (pass -price-in and -price-out to price the others)")
	}
	fmt.Fprintln(w)
	if o.budget > 0 {
		fmt.Fprintf(w, "budget      $%.2f, checked against the gateway's measured spend before each case\n", o.budget)
	}
	return total
}

type gatewayClient struct {
	base, key string
	http      *http.Client
}

var errNoEvents = errors.New("no runtime recording")

func (g *gatewayClient) get(path string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, g.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+g.key)
	res, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode == http.StatusNotFound && strings.Contains(string(raw), "no_events") {
		return nil, errNoEvents
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: %d %s", path, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (g *gatewayClient) getJSON(path string, out any) error {
	raw, err := g.get(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// cases lists every case of a dataset, oldest first.
func (g *gatewayClient) cases(dataset int64) ([]evalCase, error) {
	var all []evalCase
	before := int64(0)
	for {
		q := url.Values{"limit": {"200"}}
		if before > 0 {
			q.Set("before", strconv.FormatInt(before, 10))
		}
		var page struct {
			Items      []evalCase `json:"items"`
			NextBefore int64      `json:"next_before"`
		}
		if err := g.getJSON(fmt.Sprintf("/admin/datasets/%d/cases?%s", dataset, q.Encode()), &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.NextBefore == 0 {
			break
		}
		before = page.NextBefore
	}
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}
	return all, nil
}

// source reads a case's original conversation: the runtime's own recording
// when one was uploaded, else the turns the gateway froze.
func (g *gatewayClient) source(dataset int64, c evalCase) (*source, error) {
	if c.EventsBytes > 0 {
		raw, err := g.get(fmt.Sprintf("/admin/datasets/%d/cases/%d/events", dataset, c.ID))
		if err == nil {
			return parseSource(raw)
		}
		if !errors.Is(err, errNoEvents) {
			return nil, err
		}
	}
	var out struct {
		View json.RawMessage `json:"view"`
	}
	if err := g.getJSON(fmt.Sprintf("/admin/datasets/%d/cases/%d", dataset, c.ID), &out); err != nil {
		return nil, err
	}
	if len(out.View) == 0 || string(out.View) == "null" {
		return nil, errors.New("nothing of the conversation was kept")
	}
	return parseSource(out.View)
}

// spent is what the gateway measured for the given replays, sub-agents
// included.
func (g *gatewayClient) spent(sessions []string) (float64, error) {
	total := 0.0
	for _, s := range sessions {
		var out struct {
			Summary struct {
				Cost float64 `json:"total_cost_usd"`
			} `json:"summary"`
		}
		if err := g.getJSON("/admin/usage/sessions/"+url.PathEscape(s), &out); err != nil {
			return total, err
		}
		total += out.Summary.Cost
	}
	return total, nil
}
