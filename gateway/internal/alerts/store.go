// Package alerts watches what the gateway records (failed steps, spend,
// problems agents report, users' bad ratings) and tells a team on a webhook,
// Slack or Telegram when a rule's threshold is crossed. Rules are checked in
// the background; nothing here runs on a model call.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safeurl"
)

// Rule kinds: what a rule measures over its window.
const (
	Failures    = "failures"
	Cost        = "cost"
	Reports     = "reports"
	BadFeedback = "bad_feedback"
)

// Channel kinds: where a notification goes.
const (
	Webhook  = "webhook"
	Slack    = "slack"
	Telegram = "telegram"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrInUse     = errors.New("channel in use")
	ErrNoCipher  = errors.New("no master key")
	ErrBadRule   = errors.New("bad rule")
	ErrBadTarget = errors.New("bad channel")
)

// Channel is where a rule's notifications go. Its secret (a webhook URL or
// a bot token) is stored encrypted and never returned; Hint shows its end.
type Channel struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target,omitempty"`
	Hint      string    `json:"hint"`
	CreatedAt time.Time `json:"created_at"`
	secret    []byte
}

// Rule fires when what it measures over the last WindowMinutes reaches
// Threshold, tells its channel once, again every RepeatMinutes while it
// stays over (0: never), and once more when it is back under.
type Rule struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	Threshold     float64    `json:"threshold"`
	WindowMinutes int        `json:"window_minutes"`
	AppID         string     `json:"app_id,omitempty"`
	ChannelID     int64      `json:"channel_id"`
	RepeatMinutes int        `json:"repeat_minutes"`
	Enabled       bool       `json:"enabled"`
	State         string     `json:"state"`
	Value         float64    `json:"value"`
	CheckedAt     *time.Time `json:"checked_at,omitempty"`
	FiredAt       *time.Time `json:"fired_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	notifiedNs    int64
	firedNs       int64
	seen          []string
}

// Event is one notification the gateway sent or tried to send.
type Event struct {
	ID        int64     `json:"id"`
	RuleID    int64     `json:"rule_id"`
	ChannelID int64     `json:"channel_id"`
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	Value     float64   `json:"value"`
	Message   string    `json:"message"`
	Delivered bool      `json:"delivered"`
	Error     string    `json:"error,omitempty"`
}

// Store keeps rules, channels and the notifications sent.
type Store struct {
	pool   *db.Pool
	cipher *credentials.Cipher
}

func NewStore(pool *db.Pool, cipher *credentials.Cipher) *Store {
	return &Store{pool: pool, cipher: cipher}
}

// CanStoreSecrets says whether channels can be added: their secrets need
// the gateway's master key.
func (s *Store) CanStoreSecrets() bool { return s.cipher != nil }

func nsTime(ns int64) *time.Time {
	if ns == 0 {
		return nil
	}
	t := time.Unix(0, ns).UTC()
	return &t
}

// AddChannel validates and stores a channel, encrypting its secret.
func (s *Store) AddChannel(ctx context.Context, c Channel, secret string) (Channel, error) {
	if s.cipher == nil {
		return c, ErrNoCipher
	}
	c.Name, c.Target, secret = strings.TrimSpace(c.Name), strings.TrimSpace(c.Target), strings.TrimSpace(secret)
	if err := checkChannel(c, secret); err != nil {
		return c, err
	}
	blob, err := s.cipher.Encrypt(secret)
	if err != nil {
		return c, err
	}
	c.Hint = "…" + secret[max(0, len(secret)-4):]
	now := time.Now()
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_alert_channels (name, kind, target, secret, hint, created_ns)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, c.Name, c.Kind, c.Target, blob, c.Hint, now.UnixNano()).Scan(&c.ID)
	c.CreatedAt = now.UTC()
	return c, err
}

func checkChannel(c Channel, secret string) error {
	if c.Name == "" || len(c.Name) > 80 {
		return fmt.Errorf("%w: a channel needs a name of at most 80 characters", ErrBadTarget)
	}
	switch c.Kind {
	case Webhook, Slack:
		if !strings.HasPrefix(secret, "https://") && !strings.HasPrefix(secret, "http://") {
			return fmt.Errorf("%w: a %s channel needs its URL", ErrBadTarget, c.Kind)
		}
		if err := safeurl.ValidateEndpoint(secret, false); err != nil {
			return fmt.Errorf("%w: %v", ErrBadTarget, err)
		}
	case Telegram:
		if secret == "" || !strings.Contains(secret, ":") {
			return fmt.Errorf("%w: a telegram channel needs the bot token BotFather gave", ErrBadTarget)
		}
		if c.Target == "" {
			return fmt.Errorf("%w: a telegram channel needs the chat id to post in", ErrBadTarget)
		}
	default:
		return fmt.Errorf("%w: kind is webhook, slack or telegram", ErrBadTarget)
	}
	if len(secret) > 2048 || len(c.Target) > 200 {
		return fmt.Errorf("%w: the URL, token or chat id is too long", ErrBadTarget)
	}
	return nil
}

const channelColumns = `id, name, kind, target, hint, created_ns, secret`

func scanChannel(row pgx.Row) (Channel, error) {
	var c Channel
	var created int64
	err := row.Scan(&c.ID, &c.Name, &c.Kind, &c.Target, &c.Hint, &created, &c.secret)
	c.CreatedAt = time.Unix(0, created).UTC()
	return c, err
}

func (s *Store) Channels(ctx context.Context) ([]Channel, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+channelColumns+` FROM gateway_alert_channels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) channel(ctx context.Context, id int64) (Channel, error) {
	c, err := scanChannel(s.pool.QueryRow(ctx, `SELECT `+channelColumns+` FROM gateway_alert_channels WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// DeleteChannel removes a channel no rule sends to.
func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	var used int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_alert_rules WHERE channel_id = $1`, id).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return ErrInUse
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_alert_channels WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) secretOf(c Channel) (string, error) {
	if s.cipher == nil {
		return "", ErrNoCipher
	}
	return s.cipher.Decrypt(c.secret)
}

const ruleColumns = `id, name, kind, threshold, window_minutes, app_id, channel_id, repeat_minutes, enabled, state, value, checked_ns, fired_ns, notified_ns, created_ns, seen`

func scanRule(row pgx.Row) (Rule, error) {
	var r Rule
	var checked, created int64
	var seen string
	err := row.Scan(&r.ID, &r.Name, &r.Kind, &r.Threshold, &r.WindowMinutes, &r.AppID, &r.ChannelID, &r.RepeatMinutes, &r.Enabled, &r.State, &r.Value, &checked, &r.firedNs, &r.notifiedNs, &created, &seen)
	_ = json.Unmarshal([]byte(seen), &r.seen)
	r.CheckedAt, r.FiredAt, r.CreatedAt = nsTime(checked), nsTime(r.firedNs), time.Unix(0, created).UTC()
	return r, err
}

func (s *Store) checkRule(ctx context.Context, r Rule) error {
	switch r.Kind {
	case Failures, Cost, Reports, BadFeedback:
	default:
		return fmt.Errorf("%w: kind is failures, cost, reports or bad_feedback", ErrBadRule)
	}
	if strings.TrimSpace(r.Name) == "" || len(r.Name) > 120 {
		return fmt.Errorf("%w: a rule needs a name of at most 120 characters", ErrBadRule)
	}
	if r.Threshold <= 0 {
		return fmt.Errorf("%w: the threshold must be above 0", ErrBadRule)
	}
	if r.WindowMinutes < 1 || r.WindowMinutes > 60*24*31 {
		return fmt.Errorf("%w: the window is 1 minute to 31 days", ErrBadRule)
	}
	if r.RepeatMinutes < 0 {
		return fmt.Errorf("%w: repeat_minutes is 0 (never) or more", ErrBadRule)
	}
	if _, err := s.channel(ctx, r.ChannelID); errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: no channel %d", ErrBadRule, r.ChannelID)
	} else if err != nil {
		return err
	}
	return nil
}

func (s *Store) AddRule(ctx context.Context, r Rule) (Rule, error) {
	r.Name = strings.TrimSpace(r.Name)
	if err := s.checkRule(ctx, r); err != nil {
		return r, err
	}
	return scanRule(s.pool.QueryRow(ctx, `INSERT INTO gateway_alert_rules (name, kind, threshold, window_minutes, app_id, channel_id, repeat_minutes, enabled, created_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+ruleColumns,
		r.Name, r.Kind, r.Threshold, r.WindowMinutes, r.AppID, r.ChannelID, r.RepeatMinutes, r.Enabled, time.Now().UnixNano()))
}

func (s *Store) Rule(ctx context.Context, id int64) (Rule, error) {
	r, err := scanRule(s.pool.QueryRow(ctx, `SELECT `+ruleColumns+` FROM gateway_alert_rules WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// UpdateRule saves a rule's new settings. A rule whose condition changed
// starts over: its state goes back to ok and it is checked afresh.
func (s *Store) UpdateRule(ctx context.Context, r Rule) (Rule, error) {
	r.Name = strings.TrimSpace(r.Name)
	if err := s.checkRule(ctx, r); err != nil {
		return r, err
	}
	out, err := scanRule(s.pool.QueryRow(ctx, `UPDATE gateway_alert_rules SET name = $2, kind = $3, threshold = $4, window_minutes = $5,
			app_id = $6, channel_id = $7, repeat_minutes = $8, enabled = $9, state = 'ok', fired_ns = 0, notified_ns = 0, seen = '[]'
		WHERE id = $1 RETURNING `+ruleColumns,
		r.ID, r.Name, r.Kind, r.Threshold, r.WindowMinutes, r.AppID, r.ChannelID, r.RepeatMinutes, r.Enabled))
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	return out, err
}

func (s *Store) DeleteRule(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_alert_rules WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err == nil {
		_, err = s.pool.Exec(ctx, `DELETE FROM gateway_alert_events WHERE rule_id = $1`, id)
	}
	return err
}

func (s *Store) Rules(ctx context.Context, enabledOnly bool) ([]Rule, error) {
	q := `SELECT ` + ruleColumns + ` FROM gateway_alert_rules`
	if enabledOnly {
		q += ` WHERE enabled`
	}
	rows, err := s.pool.Query(ctx, q+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Events lists notifications newest first; ruleID 0 lists every rule's.
func (s *Store) Events(ctx context.Context, ruleID, beforeID int64, limit int) ([]Event, error) {
	where, args := []string{"TRUE"}, []any{}
	if ruleID > 0 {
		args = append(args, ruleID)
		where = append(where, "rule_id = $"+strconv.Itoa(len(args)))
	}
	if beforeID > 0 {
		args = append(args, beforeID)
		where = append(where, "id < $"+strconv.Itoa(len(args)))
	}
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, `SELECT id, rule_id, channel_id, at_ns, kind, value, message, delivered, error
		FROM gateway_alert_events WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&e.ID, &e.RuleID, &e.ChannelID, &at, &e.Kind, &e.Value, &e.Message, &e.Delivered, &e.Error); err != nil {
			return nil, err
		}
		e.At = time.Unix(0, at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) logEvent(ctx context.Context, e Event) {
	_, _ = s.pool.Exec(ctx, `INSERT INTO gateway_alert_events (rule_id, channel_id, at_ns, kind, value, message, delivered, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, e.RuleID, e.ChannelID, e.At.UnixNano(), e.Kind, e.Value, e.Message, e.Delivered, e.Error)
}
