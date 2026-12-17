package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/safeurl"
)

// Example is one of the records behind a rule's value, so the message says
// who, where and what, with a link to open it.
type Example struct {
	TraceID string `json:"trace_id,omitempty"`
	UserID  string `json:"user_id,omitempty"`
	AppID   string `json:"app_id,omitempty"`
	What    string `json:"what"`
	Detail  string `json:"detail,omitempty"`
	AtNs    int64  `json:"-"`
	Key     string `json:"-"`
}

// Measure is what a rule's kind counted over its window.
type Measure struct {
	Value    float64
	Examples []Example
	NewSince int
}

func listsEach(kind string) bool { return kind == Reports || kind == BadFeedback }

// fresh keeps the examples a rule has not told yet, and returns the keys of
// every example, to remember as told.
func fresh(r Rule, m Measure) (Measure, string) {
	keys := make([]string, 0, len(m.Examples))
	if !listsEach(r.Kind) {
		return m, "[]"
	}
	told := make(map[string]bool, len(r.seen))
	for _, k := range r.seen {
		told[k] = true
	}
	var unseen []Example
	for _, x := range m.Examples {
		keys = append(keys, x.Key)
		if !told[x.Key] {
			unseen = append(unseen, x)
		}
	}
	raw, _ := json.Marshal(keys)
	m.NewSince = len(unseen)
	if r.State == "firing" {
		m.Examples = unseen
	}
	return m, string(raw)
}

// Engine checks the enabled rules every Interval and notifies their channels.
type Engine struct {
	Store        *Store
	Interval     time.Duration
	DashboardURL string
	TelegramAPI  string
	Client       *http.Client
	Now          func() time.Time
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Run checks the rules until ctx ends. Several gateways may run it on the
// same database: each transition is claimed by one of them, so a team is
// told once.
func (e *Engine) Run(ctx context.Context) {
	if e.Interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(e.Interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				e.CheckAll(ctx)
			}
		}
	}()
}

// CheckAll checks every enabled rule once.
func (e *Engine) CheckAll(ctx context.Context) {
	rules, err := e.Store.Rules(ctx, true)
	if err != nil {
		log.Warn().Err(err).Msg("alerts: could not read the rules")
		return
	}
	for _, r := range rules {
		if err := e.Check(ctx, r); err != nil {
			log.Warn().Err(err).Int64("rule", r.ID).Msg("alerts: could not check a rule")
		}
	}
}

// Check measures one rule and notifies its channel when it fires, repeats,
// sees new records while firing, or resolves.
func (e *Engine) Check(ctx context.Context, r Rule) error {
	now := e.now()
	m, err := e.Store.measure(ctx, r, now)
	if err != nil {
		return err
	}
	over := m.Value >= r.Threshold
	m, seen := fresh(r, m)
	if _, err := e.Store.pool.Exec(ctx, `UPDATE gateway_alert_rules SET value = $2, checked_ns = $3 WHERE id = $1`, r.ID, m.Value, now.UnixNano()); err != nil {
		return err
	}
	var kind string
	switch {
	case over && r.State != "firing":
		if e.claim(ctx, `UPDATE gateway_alert_rules SET state = 'firing', fired_ns = $2, notified_ns = $2, seen = $3 WHERE id = $1 AND state <> 'firing'`, r.ID, now.UnixNano(), seen) {
			kind = "fired"
		}
	case over && listsEach(r.Kind) && m.NewSince > 0:
		if e.claim(ctx, `UPDATE gateway_alert_rules SET notified_ns = $2, seen = $4 WHERE id = $1 AND state = 'firing' AND notified_ns = $3`, r.ID, now.UnixNano(), r.notifiedNs, seen) {
			kind = "new"
		}
	case over && r.RepeatMinutes > 0 && now.Sub(time.Unix(0, r.notifiedNs)) >= time.Duration(r.RepeatMinutes)*time.Minute:
		if e.claim(ctx, `UPDATE gateway_alert_rules SET notified_ns = $2 WHERE id = $1 AND state = 'firing' AND notified_ns = $3`, r.ID, now.UnixNano(), r.notifiedNs) {
			kind = "still_firing"
		}
	case !over && r.State == "firing":
		if e.claim(ctx, `UPDATE gateway_alert_rules SET state = 'ok', notified_ns = $2, seen = '[]' WHERE id = $1 AND state = 'firing'`, r.ID, now.UnixNano()) {
			kind = "resolved"
		}
	}
	if kind == "" {
		return nil
	}
	e.notify(ctx, r, kind, m, now)
	return nil
}

func (e *Engine) claim(ctx context.Context, sql string, args ...any) bool {
	tag, err := e.Store.pool.Exec(ctx, sql, args...)
	if err != nil {
		log.Warn().Err(err).Msg("alerts: could not claim a rule's transition")
		return false
	}
	return tag.RowsAffected() == 1
}

// TestChannel sends a test message to a channel and says whether it arrived.
func (e *Engine) TestChannel(ctx context.Context, id int64) error {
	c, err := e.Store.channel(ctx, id)
	if err != nil {
		return err
	}
	return e.send(ctx, c, payload{Text: "Test alert: this channel receives the gateway's alerts.", State: "test"})
}

type payload struct {
	Text      string    `json:"text"`
	Rule      string    `json:"rule,omitempty"`
	RuleID    int64     `json:"rule_id,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	State     string    `json:"state"`
	Value     float64   `json:"value"`
	Threshold float64   `json:"threshold,omitempty"`
	Window    int       `json:"window_minutes,omitempty"`
	AppID     string    `json:"app_id,omitempty"`
	Link      string    `json:"link,omitempty"`
	Examples  []Example `json:"examples,omitempty"`
}

func (e *Engine) notify(ctx context.Context, r Rule, kind string, m Measure, now time.Time) {
	if len(m.Examples) > examples {
		m.Examples = m.Examples[:examples]
	}
	p := payload{Rule: r.Name, RuleID: r.ID, Kind: r.Kind, State: kind, Value: m.Value, Threshold: r.Threshold, Window: r.WindowMinutes, AppID: r.AppID, Examples: m.Examples, Link: e.link(r, "")}
	p.Text = e.message(r, kind, m)
	ev := Event{RuleID: r.ID, ChannelID: r.ChannelID, At: now.UTC(), Kind: kind, Value: m.Value, Message: p.Text}
	c, err := e.Store.channel(ctx, r.ChannelID)
	if err == nil {
		err = e.send(ctx, c, p)
	}
	ev.Delivered = err == nil
	if err != nil {
		ev.Error = err.Error()
		log.Warn().Err(err).Int64("rule", r.ID).Msg("alerts: a notification was not delivered")
	}
	e.Store.logEvent(ctx, ev)
}

func (e *Engine) link(r Rule, traceID string) string {
	base := strings.TrimRight(e.DashboardURL, "/")
	if base == "" {
		return ""
	}
	if traceID != "" {
		return base + "/traces/" + traceID
	}
	switch r.Kind {
	case Failures, Reports:
		return base + "/traces?view=failures"
	case BadFeedback:
		return base + "/traces?view=feedback"
	}
	return base + "/usage"
}

func amount(kind string, v float64) string {
	if kind == Cost {
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

func window(min int) string {
	switch {
	case min%(60*24) == 0:
		return fmt.Sprintf("%d day(s)", min/(60*24))
	case min%60 == 0:
		return fmt.Sprintf("%d hour(s)", min/60)
	}
	return fmt.Sprintf("%d minute(s)", min)
}

var measured = map[string]string{
	Failures:    "failed steps",
	Cost:        "spent",
	Reports:     "problems reported by agents",
	BadFeedback: "bad ratings from users",
}

func (e *Engine) message(r Rule, kind string, m Measure) string {
	var b strings.Builder
	scope := ""
	if r.AppID != "" {
		scope = " in " + r.AppID
	}
	switch kind {
	case "fired":
		fmt.Fprintf(&b, "[FIRING] %s: %s %s%s in the last %s (threshold %s)", r.Name, amount(r.Kind, m.Value), measured[r.Kind], scope, window(r.WindowMinutes), amount(r.Kind, r.Threshold))
	case "new":
		fmt.Fprintf(&b, "[FIRING] %s: %d new, %s %s%s in the last %s", r.Name, m.NewSince, amount(r.Kind, m.Value), measured[r.Kind], scope, window(r.WindowMinutes))
	case "still_firing":
		fmt.Fprintf(&b, "[STILL FIRING] %s is still over: %s %s%s in the last %s (threshold %s)", r.Name, amount(r.Kind, m.Value), measured[r.Kind], scope, window(r.WindowMinutes), amount(r.Kind, r.Threshold))
	case "resolved":
		fmt.Fprintf(&b, "[RESOLVED] %s is back under: %s %s%s in the last %s (threshold %s)", r.Name, amount(r.Kind, m.Value), measured[r.Kind], scope, window(r.WindowMinutes), amount(r.Kind, r.Threshold))
	}
	if kind != "resolved" {
		for _, x := range m.Examples {
			b.WriteString("\n• ")
			b.WriteString(x.What)
			if x.Detail != "" {
				b.WriteString(": ")
				b.WriteString(clip(x.Detail, 200))
			}
			who := strings.TrimSpace(strings.Join(nonEmpty(x.UserID, x.AppID), " · "))
			if who != "" {
				b.WriteString(" (" + who + ")")
			}
			if l := e.link(r, x.TraceID); l != "" && x.TraceID != "" {
				b.WriteString("\n  " + l)
			}
		}
	}
	if l := e.link(r, ""); l != "" {
		b.WriteString("\n" + l)
	}
	return b.String()
}

func nonEmpty(v ...string) []string {
	out := v[:0]
	for _, s := range v {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func (e *Engine) send(ctx context.Context, c Channel, p payload) error {
	secret, err := e.Store.secretOf(c)
	if err != nil {
		return fmt.Errorf("could not read the channel's secret: %w", err)
	}
	var target string
	var body any
	switch c.Kind {
	case Webhook:
		target, body = secret, p
	case Slack:
		target, body = secret, map[string]string{"text": p.Text}
	case Telegram:
		api := strings.TrimRight(e.TelegramAPI, "/")
		if api == "" {
			api = "https://api.telegram.org"
		}
		target = api + "/bot" + secret + "/sendMessage"
		body = map[string]any{"chat_id": c.Target, "text": p.Text, "disable_web_page_preview": true}
	default:
		return fmt.Errorf("unknown channel kind %q", c.Kind)
	}
	if err := safeurl.ValidateEndpoint(target, false); err != nil {
		return fmt.Errorf("the channel's address is not allowed: %w", err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("the channel's address is not valid")
	}
	req.Header.Set("Content-Type", "application/json")
	client := e.Client
	if client == nil {
		client = safeurl.NewClient(10*time.Second, false)
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("the channel did not answer: %v", ue.Err)
		}
		return fmt.Errorf("the channel did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("the channel answered %d: %s", resp.StatusCode, clip(string(detail), 200))
	}
	return nil
}
