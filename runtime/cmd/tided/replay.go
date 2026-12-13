package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

type replayOpts struct {
	events     string
	runtime    string
	token      string
	agent      string
	model      string
	experiment string
	variant    string
	gateway    string
	gatewayKey string
	priceIn    float64
	priceOut   float64
	turns      int
	from       int
	turnWait   time.Duration
	mode       string
	yes        bool
	creds      *credentials
}

// replayCall is one tool call of a live replay beside the original's.
type replayCall struct {
	Tool     string `json:"tool"`
	Args     string `json:"args"`
	Original *struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"original"`
	Replay *struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"replay"`
	Verdict string `json:"verdict"`
}

type replayReport struct {
	Mode     string         `json:"mode"`
	Matches  map[string]int `json:"matches"`
	Verdicts map[string]int `json:"verdicts"`
	Calls    []replayCall   `json:"calls"`
}

func modeFlag(fs *flag.FlagSet, o *replayOpts) {
	fs.StringVar(&o.mode, "mode", "live", "live: the tools run for real, on a runtime that allows it (replay.live, a staging runtime); recorded: they answer from the original's results")
}

func checkMode(mode string) error {
	if mode != "live" && mode != "recorded" {
		return fmt.Errorf("-mode is live or recorded, not %q", mode)
	}
	return nil
}

type sourceEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	AppID     string `json:"app_id"`
	Message   *struct {
		Content string `json:"content"`
		Parts   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"message"`
	Cost *struct {
		TokensIn  int64 `json:"tokens_in"`
		TokensOut int64 `json:"tokens_out"`
	} `json:"cost"`
	Tool *struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"tool"`
}

type source struct {
	session   string
	agent     string
	messages  []string
	toolCalls int
	tools     map[string]int
	tokensIn  int64
	tokensOut int64
	upTo      []tokens
	costUSD   float64
	costUpTo  []float64
	results   bytes.Buffer
	raw       []byte
}

// window returns the messages a replay sends: count of them from the from-th
// (1-based; 0 counts as the first), or all that follow when count is 0.
func (src *source) window(from, count int) []string {
	start := max(from, 1) - 1
	if start >= len(src.messages) {
		return nil
	}
	m := src.messages[start:]
	if count > 0 && count < len(m) {
		m = m[:count]
	}
	return m
}

// used is what the original's messages from..from+count-1 consumed.
func (src *source) used(from, count int) tokens {
	end := len(src.messages)
	start := max(from, 1)
	if count > 0 {
		end = min(end, start+count-1)
	}
	at := func(i int) tokens {
		if i < 1 {
			return tokens{}
		}
		if i > len(src.upTo) {
			return tokens{src.tokensIn, src.tokensOut}
		}
		return src.upTo[i-1]
	}
	a, b := at(start-1), at(end)
	return tokens{b.in - a.in, b.out - a.out}
}

func (src *source) costOf(from, count int) float64 {
	end := len(src.messages)
	start := max(from, 1)
	if count > 0 {
		end = min(end, start+count-1)
	}
	at := func(i int) float64 {
		if i < 1 {
			return 0
		}
		if i > len(src.costUpTo) {
			return src.costUSD
		}
		return src.costUpTo[i-1]
	}
	return at(end) - at(start-1)
}

type tokens struct{ in, out int64 }

const replayUsage = `usage: tided replay -events FILE [flags]

Runs a recorded conversation again on a runtime: each user message is sent in
order, and every tool answers from what the original recorded, so nothing real
is read or written. Use it to compare a new runtime or model with the original.

FILE holds the original conversation's session events, one JSON object per
line (sub-agents included). Without -yes, only the plan and its cost are shown.
`

func runReplay(args []string, stdout, stderr io.Writer) int {
	var o replayOpts
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, replayUsage); fs.PrintDefaults() }
	fs.StringVar(&o.events, "events", "", "original conversation's session events (JSON lines); - reads stdin")
	fs.StringVar(&o.runtime, "runtime", "http://127.0.0.1:8000", "runtime to replay on")
	fs.StringVar(&o.token, "token", os.Getenv("TIDE_REPLAY_TOKEN"), "bearer token for the runtime's /v1 API (or TIDE_REPLAY_TOKEN)")
	fs.StringVar(&o.agent, "agent", "", "agent to replay with (default: the original's)")
	fs.StringVar(&o.model, "model", "", "model to replay with (default: the agent's)")
	fs.StringVar(&o.experiment, "experiment", "", "gateway experiment to add the replay to")
	fs.StringVar(&o.variant, "variant", "", "variant name in the experiment (default: the model, or \"replay\")")
	fs.StringVar(&o.gateway, "gateway", os.Getenv("TIDE_REPLAY_GATEWAY"), "gateway URL for -experiment (or TIDE_REPLAY_GATEWAY)")
	fs.StringVar(&o.gatewayKey, "gateway-key", os.Getenv("TIDE_REPLAY_GATEWAY_KEY"), "gateway admin key for -experiment (or TIDE_REPLAY_GATEWAY_KEY)")
	fs.Float64Var(&o.priceIn, "price-in", 0, "USD per million input tokens of the replay model, for the estimate")
	fs.Float64Var(&o.priceOut, "price-out", 0, "USD per million output tokens of the replay model, for the estimate")
	fs.IntVar(&o.turns, "turns", 0, "replay only N user messages (0 = all that follow -from)")
	fs.IntVar(&o.from, "from", 1, "take the original up at its N-th user message: the conversation starts with the original's history before it (needs the runtime's recording)")
	fs.DurationVar(&o.turnWait, "turn-timeout", 0, "give up on a turn after this long (0 = wait)")
	modeFlag(fs, &o)
	fs.BoolVar(&o.yes, "yes", false, "run the replay (it calls models: it costs money)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := checkMode(o.mode); err != nil {
		fmt.Fprintf(stderr, "replay: %v\n", err)
		return 2
	}
	if o.events == "" {
		fs.Usage()
		return 2
	}
	if o.experiment != "" && (o.gateway == "" || o.gatewayKey == "") {
		fmt.Fprintln(stderr, "replay: -experiment needs -gateway and -gateway-key")
		return 2
	}
	src, err := readSource(o.events)
	if err != nil {
		fmt.Fprintf(stderr, "replay: %v\n", err)
		return 1
	}
	if o.agent == "" {
		o.agent = src.agent
	}
	if o.variant == "" {
		o.variant = o.model
		if o.variant == "" {
			o.variant = "replay"
		}
	}
	messages := src.window(o.from, o.turns)
	if len(messages) == 0 {
		fmt.Fprintf(stderr, "replay: the original has %d messages, -from %d is past them\n", len(src.messages), o.from)
		return 2
	}
	printPlan(stdout, o, src, len(messages))
	if !o.yes {
		fmt.Fprintln(stdout, "\nNothing was sent. Run again with -yes to replay.")
		return 0
	}
	if o.token == "" {
		fmt.Fprintln(stderr, "replay: -token (or TIDE_REPLAY_TOKEN) is required to run")
		return 2
	}
	fmt.Fprintln(stdout)
	conv, _, err := replayOnce(o, src, messages, stdout, nil)
	if err != nil {
		fmt.Fprintf(stderr, "replay: %v\n", err)
		return 1
	}
	if o.experiment != "" {
		if err := addToExperiment(o, conv, src.session); err != nil {
			fmt.Fprintf(stderr, "replay: add to experiment %q: %v\n", o.experiment, err)
			return 1
		}
		fmt.Fprintf(stdout, "added to experiment %q as %q (replay of %s)\n", o.experiment, o.variant, src.session)
	}
	return 0
}

// replayHooks let a caller follow a replay: started gets the new
// conversation, beforeTurn may end the replay before a message (errStopped),
// turnStarted gets when each message was sent.
type replayHooks struct {
	started     func(conv string) error
	beforeTurn  func(turn int) error
	turnStarted func(turn int, at time.Time)
	turnEnded   func(turn int, took time.Duration)
}

var errStopped = errors.New("stopped")

// replayOnce runs the messages of one recorded conversation on a new
// conversation of the runtime. Live, its tools run for real and each call is
// compared with the original's; recorded, they answer from the original's.
func replayOnce(o replayOpts, src *source, messages []string, stdout io.Writer, hooks *replayHooks) (string, *replayReport, error) {
	if hooks == nil {
		hooks = &replayHooks{}
	}
	if o.mode != "live" && src.toolCalls == 0 {
		return "", nil, errors.New("the original conversation holds no tool result: a replay would let its tools reach real systems")
	}
	c := &replayClient{base: strings.TrimRight(o.runtime, "/"), token: o.token, creds: o.creds, http: &http.Client{}}
	conv, err := c.create(o.agent, o.model, "Replay of "+src.session)
	if err != nil {
		return "", nil, fmt.Errorf("create the conversation: %w", err)
	}
	fmt.Fprintf(stdout, "conversation %s\n", conv)
	if hooks.started != nil {
		if err := hooks.started(conv); err != nil {
			_ = c.end(conv)
			return conv, nil, err
		}
	}
	if o.from > 1 {
		if src.raw == nil {
			_ = c.end(conv)
			return conv, nil, errors.New("taking the original up at a later message needs the runtime's own recording of it")
		}
		if err := c.history(conv, src.raw, o.from); err != nil {
			return conv, nil, fmt.Errorf("give the conversation the original's history: %w", err)
		}
	}
	if err := c.load(conv, src.results.Bytes(), o.mode); err != nil {
		return conv, nil, fmt.Errorf("load the recording: %w", err)
	}
	defer func() { _ = c.end(conv) }()
	var seq uint64
	var stopped error
	for i, m := range messages {
		if hooks.beforeTurn != nil {
			if err := hooks.beforeTurn(i + 1); err != nil {
				stopped = err
				break
			}
		}
		started := time.Now()
		if hooks.turnStarted != nil {
			hooks.turnStarted(i+1, started)
		}
		seq, err = c.turn(conv, m, seq, o.turnWait)
		if err != nil {
			return conv, nil, fmt.Errorf("turn %d: %w", i+1, err)
		}
		took := time.Since(started)
		if hooks.turnEnded != nil {
			hooks.turnEnded(i+1, took)
		}
		fmt.Fprintf(stdout, "turn %d/%d done in %s\n", i+1, len(messages), took.Round(100*time.Millisecond))
	}
	rep, err := c.report(conv)
	if err != nil {
		return conv, nil, fmt.Errorf("read the comparison: %w", err)
	}
	printReport(stdout, rep)
	return conv, rep, stopped
}

func printReport(w io.Writer, rep *replayReport) {
	if rep.Mode != "live" {
		fmt.Fprintf(w, "tool answers: %s\n", formatCounts(rep.Matches))
		return
	}
	fmt.Fprintf(w, "tool calls against the original: %s\n", formatCounts(rep.Verdicts))
	for _, c := range rep.Calls {
		switch c.Verdict {
		case "fixed":
			fmt.Fprintf(w, "  fixed          %s: failed with %q, now %s\n", c.Tool, c.Original.Error, c.Replay.Status)
		case "broke":
			fmt.Fprintf(w, "  broke          %s: %s before, now fails with %q\n", c.Tool, c.Original.Status, c.Replay.Error)
		case "still_failing":
			fmt.Fprintf(w, "  still failing  %s: %q\n", c.Tool, c.Replay.Error)
		case "new_call":
			fmt.Fprintf(w, "  new call       %s %s: %s\n", c.Tool, c.Args, c.Replay.Status)
		case "not_called":
			fmt.Fprintf(w, "  not called     %s %s (the original called it)\n", c.Tool, c.Args)
		}
	}
}

func readSource(path string) (*source, error) {
	var r io.Reader
	if path == "-" {
		r = os.Stdin
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return parseSource(raw)
}

// parseSource reads an original conversation: its session events, one JSON
// object per line, or a dataset case in the tide.case.v1 format.
func parseSource(raw []byte) (*source, error) {
	var head struct {
		Format string `json:"format"`
	}
	if json.Unmarshal(raw, &head) == nil && head.Format != "" {
		if head.Format != caseFormat {
			return nil, fmt.Errorf("unknown recording format %q (want session events or %s)", head.Format, caseFormat)
		}
		return caseSource(raw)
	}
	src := &source{tools: map[string]int{}, raw: raw}
	rd := bufio.NewReaderSize(bytes.NewReader(raw), 64<<10)
	for {
		line, err := rd.ReadBytes('\n')
		if t := bytes.TrimSpace(line); len(t) > 0 {
			var ev sourceEvent
			if json.Unmarshal(t, &ev) != nil {
				return nil, errors.New("the events file holds a line that is not a session event")
			}
			root, _, _ := strings.Cut(ev.SessionID, "::")
			if src.session == "" {
				src.session, src.agent = root, ev.AppID
			}
			switch ev.Type {
			case "user_message":
				if ev.SessionID == src.session && ev.Message != nil {
					text := ev.Message.Content
					if text == "" {
						for _, p := range ev.Message.Parts {
							if p.Type == "text" {
								text += p.Text
							}
						}
					}
					if strings.TrimSpace(text) != "" {
						if len(src.messages) > 0 {
							src.upTo = append(src.upTo, tokens{src.tokensIn, src.tokensOut})
						}
						src.messages = append(src.messages, text)
					}
				}
			case "token_usage":
				if ev.Cost != nil {
					src.tokensIn += ev.Cost.TokensIn
					src.tokensOut += ev.Cost.TokensOut
				}
			case "tool_result":
				if ev.Tool != nil {
					src.toolCalls++
					src.tools[ev.Tool.Name]++
					src.results.Write(t)
					src.results.WriteByte('\n')
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	src.upTo = append(src.upTo, tokens{src.tokensIn, src.tokensOut})
	if src.session == "" {
		return nil, errors.New("the events file is empty")
	}
	if len(src.messages) == 0 {
		return nil, errors.New("the original conversation has no user message to replay")
	}
	return src, nil
}

func printPlan(w io.Writer, o replayOpts, src *source, turns int) {
	model := o.model
	if model == "" {
		model = "the agent's own"
	}
	fmt.Fprintf(w, "original    %s (agent %s)\n", src.session, src.agent)
	if o.from > 1 {
		fmt.Fprintf(w, "replay      messages %d to %d of %d on %s, agent %s, model %s, after the original's history before message %d\n", o.from, o.from+turns-1, len(src.messages), o.runtime, o.agent, model, o.from)
	} else {
		fmt.Fprintf(w, "replay      %d of %d user messages on %s, agent %s, model %s\n", turns, len(src.messages), o.runtime, o.agent, model)
	}
	if o.mode == "live" {
		fmt.Fprintf(w, "tools       run for real on %s, each call compared with the %d the original made\n", o.runtime, src.toolCalls)
	} else {
		fmt.Fprintf(w, "tools       %d recorded results answer the tools; a call the original did not make with the same arguments is refused\n", src.toolCalls)
	}
	used := src.used(o.from, turns)
	fmt.Fprintf(w, "original    %d input and %d output tokens for these messages (%d and %d in all)\n", used.in, used.out, src.tokensIn, src.tokensOut)
	if cost, how := src.estimate(o, o.from, turns); how != "" {
		fmt.Fprintf(w, "estimate    about $%.2f %s\n", cost, how)
	} else {
		fmt.Fprintln(w, "estimate    pass -price-in and -price-out (USD per million tokens) for a cost estimate")
	}
	if o.experiment != "" {
		fmt.Fprintf(w, "experiment  %s, variant %s\n", o.experiment, o.variant)
	}
}

// estimate prices the messages a replay sends from what the original used
// for them: its tokens at the given prices, or else what the original cost.
func (src *source) estimate(o replayOpts, from, turns int) (float64, string) {
	used := src.used(from, turns)
	if (o.priceIn > 0 || o.priceOut > 0) && used.in+used.out > 0 {
		return (float64(used.in)*o.priceIn + float64(used.out)*o.priceOut) / 1e6, "if the replay uses as many tokens as the original (cache reads make it lower)"
	}
	if cost := src.costOf(from, turns); cost > 0 {
		return cost, "if the replay costs what the original cost"
	}
	return 0, ""
}

func formatCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

type replayClient struct {
	base, token string
	creds       *credentials
	http        *http.Client
}

func (c *replayClient) bearer() (string, error) {
	if c.creds != nil {
		return c.creds.Token()
	}
	return c.token, nil
}

func (c *replayClient) do(method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	token, err := c.bearer()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		var p struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &p)
		msg := strings.TrimSpace(p.Error.Message + p.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return fmt.Errorf("%s %s: %d %s", method, path, res.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func jsonBody(v any) io.Reader {
	b, _ := json.Marshal(v)
	return bytes.NewReader(b)
}

func (c *replayClient) create(agent, model, title string) (string, error) {
	body := map[string]any{"agent": agent, "title": title}
	if model != "" {
		body["model"] = model
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.do(http.MethodPost, "/v1/conversations", "application/json", jsonBody(body), &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("the runtime returned no conversation id")
	}
	return out.ID, nil
}

func (c *replayClient) load(conv string, results []byte, mode string) error {
	var out struct {
		ToolCalls int `json:"tool_calls"`
	}
	return c.do(http.MethodPost, "/v1/conversations/"+url.PathEscape(conv)+"/replay?mode="+url.QueryEscape(mode), "application/x-ndjson", bytes.NewReader(results), &out)
}

func (c *replayClient) history(conv string, events []byte, before int) error {
	return c.do(http.MethodPost, fmt.Sprintf("/v1/conversations/%s/replay/history?before=%d", url.PathEscape(conv), before), "application/x-ndjson", bytes.NewReader(events), nil)
}

func (c *replayClient) report(conv string) (*replayReport, error) {
	var out replayReport
	if err := c.do(http.MethodGet, "/v1/conversations/"+url.PathEscape(conv)+"/replay", "", nil, &out); err != nil {
		return nil, err
	}
	if out.Mode == "" {
		out.Mode = "recorded"
	}
	return &out, nil
}

func (c *replayClient) end(conv string) error {
	return c.do(http.MethodDelete, "/v1/conversations/"+url.PathEscape(conv)+"/replay", "", nil, nil)
}

// turn sends one user message and reads the conversation's events until the
// turn ends. Approvals are granted: every tool a replay runs answers from the
// recording, so approving reaches nothing real.
func (c *replayClient) turn(conv, message string, since uint64, timeout time.Duration) (uint64, error) {
	if err := c.do(http.MethodPost, "/v1/conversations/"+url.PathEscape(conv)+"/messages", "application/json", jsonBody(map[string]any{"content": message}), nil); err != nil {
		return since, err
	}
	deadline := time.Time{}
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return since, errors.New("the turn did not end in time")
		}
		ended, last, err := c.readUntilSettled(conv, since)
		since = last
		if err != nil {
			return since, err
		}
		if ended {
			return since, nil
		}
	}
}

func (c *replayClient) readUntilSettled(conv string, since uint64) (bool, uint64, error) {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/conversations/%s/events?since=%d&until=settled&agents=all", c.base, url.PathEscape(conv), since), nil)
	if err != nil {
		return false, since, err
	}
	token, err := c.bearer()
	if err != nil {
		return false, since, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	res, err := c.http.Do(req)
	if err != nil {
		return false, since, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		return false, since, fmt.Errorf("events: %d %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	rd := bufio.NewReader(res.Body)
	kind := ""
	for {
		line, err := rd.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var data struct {
				Seq   uint64 `json:"seq"`
				ID    string `json:"id"`
				Kind  string `json:"kind"`
				Error string `json:"message"`
			}
			_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &data)
			if data.Seq > since {
				since = data.Seq
			}
			switch kind {
			case "turn.ended":
				return true, since, nil
			case "approval.requested":
				decision := map[string]any{"decision": "approve"}
				if err := c.do(http.MethodPost, "/v1/conversations/"+url.PathEscape(conv)+"/approvals/"+url.PathEscape(data.ID), "application/json", jsonBody(decision), nil); err != nil {
					return false, since, err
				}
				return false, since, nil
			}
		}
		if err != nil {
			if err == io.EOF {
				return false, since, nil
			}
			return false, since, err
		}
	}
}

func addToExperiment(o replayOpts, conv, original string) error {
	body := jsonBody(map[string]any{"session_id": conv, "variant": o.variant, "source_session_id": original})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(o.gateway, "/")+"/admin/experiments/"+url.PathEscape(o.experiment)+"/sessions", body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+o.gatewayKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%d %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}
