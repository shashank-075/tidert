package quota

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

type Rule struct {
	Limit float64 `json:"limit"`
	Reset string  `json:"reset"`
}

type Metric struct {
	PerMinute *Rule `json:"per_minute,omitempty"`
	PerHour   *Rule `json:"per_hour,omitempty"`
	PerDay    *Rule `json:"per_day,omitempty"`
	PerWeek   *Rule `json:"per_week,omitempty"`
	PerMonth  *Rule `json:"per_month,omitempty"`
	// PerCycle is the billing-period budget: a NON-calendar window that never
	// auto-rolls. It only resets when the billing layer calls ResetUserQuota
	// (subscribe / upgrade / renewal), so the allowance aligns exactly with
	// the subscription cycle instead of the calendar month.
	PerCycle *Rule            `json:"per_cycle,omitempty"`
	Custom   map[string]*Rule `json:"custom,omitempty"`
}

type ModelOverride struct {
	Requests       *Metric `json:"requests,omitempty"`
	TokensInput    *Metric `json:"tokens_input,omitempty"`
	TokensOutput   *Metric `json:"tokens_output,omitempty"`
	TokensTotal    *Metric `json:"tokens_total,omitempty"`
	CostUSD        *Metric `json:"cost_usd,omitempty"`
	Messages       *Metric `json:"messages,omitempty"`
	AudioSeconds   *Metric `json:"audio_seconds,omitempty"`
	Transcriptions *Metric `json:"transcriptions,omitempty"`
}

type Definition struct {
	Requests            *Metric                   `json:"requests,omitempty"`
	TokensTotal         *Metric                   `json:"tokens_total,omitempty"`
	TokensInput         *Metric                   `json:"tokens_input,omitempty"`
	TokensOutput        *Metric                   `json:"tokens_output,omitempty"`
	CostUSD             *Metric                   `json:"cost_usd,omitempty"`
	Messages            *Metric                   `json:"messages,omitempty"`
	AudioSeconds        *Metric                   `json:"audio_seconds,omitempty"`
	Transcriptions      *Metric                   `json:"transcriptions,omitempty"`
	ConcurrentSessions  *int                      `json:"concurrent_sessions,omitempty"`
	SessionIdleSecs     *int                      `json:"session_idle_seconds,omitempty"`
	MessagesPerSession  *int                      `json:"messages_per_session,omitempty"`
	SessionDurationSecs *int                      `json:"session_duration_seconds,omitempty"`
	PrepaidOnly         *bool                     `json:"prepaid_only,omitempty"`
	Models              map[string]*ModelOverride `json:"models,omitempty"`
}

type Window struct {
	Key      string
	Duration time.Duration
}

var Windows = []Window{
	{"per_minute", time.Minute},
	{"per_hour", time.Hour},
	{"per_day", 24 * time.Hour},
	{"per_week", 7 * 24 * time.Hour},
	{"per_month", 30 * 24 * time.Hour},
	{"per_cycle", 0}, // billing period — non-rolling, reset only by the billing layer
}

// Fixed anchors for the non-rolling per_cycle window: a constant start keeps
// the bucket key stable (so it never auto-rolls), and a far-future reset means
// a block stays until ResetUserQuota clears it at the next billing event.
var (
	cycleEpoch  = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	cycleFuture = time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
)

func ParseDefinition(raw []byte) (*Definition, error) {
	if len(raw) == 0 {
		return &Definition{}, nil
	}
	d := &Definition{}
	if err := json.Unmarshal(raw, d); err != nil {
		return nil, fmt.Errorf("quota: parse definition: %w", err)
	}
	d.normaliseShortFormRules()
	return d, nil
}

func (d *Definition) normaliseShortFormRules() {}

func (d *Definition) MetricByName(name string) *Metric {
	switch name {
	case "requests":
		return d.Requests
	case "tokens_total":
		return d.TokensTotal
	case "tokens_input":
		return d.TokensInput
	case "tokens_output":
		return d.TokensOutput
	case "cost_usd":
		return d.CostUSD
	case "messages":
		return d.Messages
	case "audio_seconds":
		return d.AudioSeconds
	case "transcriptions":
		return d.Transcriptions
	}
	return nil
}

func (d *Definition) MetricForModel(name, modelAlias string) *Metric {
	if modelAlias != "" && d.Models != nil {
		if ov, ok := d.Models[modelAlias]; ok && ov != nil {
			var m *Metric
			switch name {
			case "requests":
				m = ov.Requests
			case "tokens_total":
				m = ov.TokensTotal
			case "tokens_input":
				m = ov.TokensInput
			case "tokens_output":
				m = ov.TokensOutput
			case "cost_usd":
				m = ov.CostUSD
			case "messages":
				m = ov.Messages
			case "audio_seconds":
				m = ov.AudioSeconds
			case "transcriptions":
				m = ov.Transcriptions
			}
			if m != nil {
				return m
			}
		}
	}
	return d.MetricByName(name)
}

func (m *Metric) RuleByWindow(window string) *Rule {
	if m == nil {
		return nil
	}
	switch window {
	case "per_minute":
		return m.PerMinute
	case "per_hour":
		return m.PerHour
	case "per_day":
		return m.PerDay
	case "per_week":
		return m.PerWeek
	case "per_month":
		return m.PerMonth
	case "per_cycle":
		return m.PerCycle
	}
	return nil
}

func WindowKeyAt(now time.Time, window string) string {
	return windowBucketKey("", window, now)
}

func BucketKey(metric, window string, now time.Time) string {
	return windowBucketKey(metric, window, now)
}

func windowBucketKey(metric, window string, now time.Time) string {
	iso := windowISO(window, now.UTC())
	if metric == "" {
		return iso
	}
	return metric + "|" + window + "|" + iso
}

// windowStamp is the current bucket of one window, formatted once.
type windowStamp struct {
	start, end time.Time
	iso        string
}

var windowStamps sync.Map // window -> *windowStamp

// windowISO is the formatted start of the window's bucket holding now. The
// formatting runs once per bucket, not on every request.
func windowISO(window string, now time.Time) string {
	if v, ok := windowStamps.Load(window); ok {
		if st := v.(*windowStamp); !now.Before(st.start) && now.Before(st.end) {
			return st.iso
		}
	}
	start := WindowStartAt(now, window)
	iso := start.Format("2006-01-02T15:04:05+00:00")
	if bStart, bEnd := windowBucket(now, window); bStart.Equal(start) && bEnd.After(now) {
		windowStamps.Store(window, &windowStamp{start: bStart, end: bEnd, iso: iso})
	}
	return iso
}

func WindowStartAt(now time.Time, window string) time.Time {
	switch window {
	case "per_minute":
		return now.Truncate(time.Minute)
	case "per_hour":
		return now.Truncate(time.Hour)
	case "per_day":
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	case "per_week":
		t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		wd := int(t.Weekday())
		if wd == 0 {
			wd = 7
		}
		return t.AddDate(0, 0, -(wd - 1))
	case "per_month":
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	case "per_cycle":
		return cycleEpoch
	}
	return now
}

func WindowResetAt(now time.Time, window string) time.Time {
	switch window {
	case "per_minute":
		return now.Truncate(time.Minute).Add(time.Minute)
	case "per_hour":
		return now.Truncate(time.Hour).Add(time.Hour)
	case "per_day":
		t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		return t.AddDate(0, 0, 1)
	case "per_week":
		t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		wd := int(t.Weekday())
		if wd == 0 {
			wd = 7
		}
		return t.AddDate(0, 0, 8-wd)
	case "per_month":
		t := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return t.AddDate(0, 1, 0)
	case "per_cycle":
		return cycleFuture
	}
	return now
}

const MaxSessionIdleSecs = 7 * 24 * 3600

func ValidateDefinition(raw []byte) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return errors.New("quota_def must be a JSON object")
	}
	d, err := ParseDefinition(raw)
	if err != nil {
		return fmt.Errorf("quota_def: %w", errors.Unwrap(err))
	}
	if d.ConcurrentSessions != nil && *d.ConcurrentSessions < 0 {
		return errors.New("concurrent_sessions must be 0 (no limit) or more")
	}
	if d.SessionIdleSecs != nil && (*d.SessionIdleSecs < 1 || *d.SessionIdleSecs > MaxSessionIdleSecs) {
		return fmt.Errorf("session_idle_seconds must be between 1 and %d", MaxSessionIdleSecs)
	}
	return nil
}
