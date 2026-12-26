package channels

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

// OutboxDir is the single, unified workspace folder an agent drops files into
// when it wants them DELIVERED back to the user through the channel (as opposed
// to the report folder under attachments/, which is kept/downloadable). After a
// run, the channel processor sends each file here and removes it. Kept as one
// exported constant so any future delivery service can reuse the same contract.
const OutboxDir = "outbox"

type ModuleConfig struct {
	Providers           map[string]ProviderConfig `yaml:"providers"`
	DefaultAgent        string                    `yaml:"default_agent"`
	MaxTurns            int                       `yaml:"max_turns"`
	Timeout             float64                   `yaml:"timeout"`
	HistoryLimit        int                       `yaml:"history_limit"`
	SecretFilterEnabled *bool                     `yaml:"secret_filter_enabled"`
}

type ProviderConfig struct {
	Adapter string `yaml:"adapter"`
	// Channel names a channel plugin ("whatsapp@1") instead of a built-in adapter.
	Channel string `yaml:"channel"`
	// Accounts lets each user of the app connect an account of their own. The config is what all of them share.
	Accounts      bool                 `yaml:"accounts"`
	Conversation  ConversationConfig   `yaml:"conversation"`
	Config        map[string]any       `yaml:"config"`
	Activation    ActivationConfig     `yaml:"activation"`
	Enabled       *bool                `yaml:"enabled"`
	MaxConcurrent int                  `yaml:"max_concurrent"`
	Credential    schema.CredentialRef `yaml:"credential" json:"credential"`
}

// ConversationConfig is how the people who write on a channel plugin talk to the app.
type ConversationConfig struct {
	// Key is the project key the channel acts with, for the user who writes and nobody else.
	Key    string       `yaml:"key"`
	Users  UsersConfig  `yaml:"users"`
	Batch  BatchConfig  `yaml:"batch"`
	Events EventsConfig `yaml:"events"`
	Texts  TextsConfig  `yaml:"texts"`
	// Answers is what a turn sends: all its texts, or the last one only.
	Answers string `yaml:"answers"`
	// StopWords stop the agent when a message is only one of them, as /stop does.
	StopWords []string `yaml:"stop_words"`
	// HumanPause is how long the agent stays silent in a chat after a human of the business wrote in it, such as 4h.
	// Empty: it goes on answering.
	HumanPause string `yaml:"human_pause"`
}

// HumanPauseFor reads the pause. 0 when it is not set.
func (c ConversationConfig) HumanPauseFor() (time.Duration, error) {
	if c.HumanPause == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(c.HumanPause)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("conversation.human_pause: %q is not a duration such as 4h", c.HumanPause)
	}
	return d, nil
}

const (
	AnswersAll  = "all"
	AnswersLast = "last"
)

// EventTypes are what an app's server can hear of.
var EventTypes = []string{"message.received", "message.human", "message.sent", "message.failed", "link.created", "turn.completed", "turn.failed"}

// Validate checks the values that must be one of a list.
func (c ConversationConfig) Validate() error {
	if c.Answers != "" && c.Answers != AnswersAll && c.Answers != AnswersLast {
		return fmt.Errorf("conversation.answers: %q is not one of %s, %s", c.Answers, AnswersAll, AnswersLast)
	}
	if _, err := c.HumanPauseFor(); err != nil {
		return err
	}
	for _, word := range c.StopWords {
		if strings.TrimRight(strings.TrimSpace(word), " .!") != word || word == "" {
			return fmt.Errorf("conversation.stop_words: %q is empty, or has a space or punctuation at its end", word)
		}
	}
	for _, t := range c.Events.Types {
		if !slices.Contains(EventTypes, t) {
			return fmt.Errorf("conversation.events.types: %q is not one of %s", t, strings.Join(EventTypes, ", "))
		}
	}
	return nil
}

// TextsConfig replaces the runtime's own words on a channel.
type TextsConfig struct {
	Failed        string `yaml:"failed"`
	FileFailed    string `yaml:"file_failed"`
	NoAnswer      string `yaml:"no_answer"`
	Group         string `yaml:"group"`
	Stopped       string `yaml:"stopped"`
	ApproveAction string `yaml:"approve_action"`
	Approve       string `yaml:"approve"`
	Refuse        string `yaml:"refuse"`
	ReplyNumber   string `yaml:"reply_number"`
	ReplySeveral  string `yaml:"reply_several"`
	OpenApp       string `yaml:"open_app"`
	AskClosed     string `yaml:"ask_closed"`
}

// EventsConfig is the app's own server, told what happens on the channel.
type EventsConfig struct {
	URL    string `yaml:"url"`
	Secret string `yaml:"secret"`
	// Types are the events to send. Empty: every one but those of the turns.
	Types []string `yaml:"types"`
}

// BatchConfig makes one turn of messages sent in quick succession. Idle is the silence that ends a batch; without it
// every message has its own turn.
type BatchConfig struct {
	Idle string `yaml:"idle"`
	Max  string `yaml:"max"`
}

// Durations reads the settings. An empty one is 0.
func (b BatchConfig) Durations() (idle, max time.Duration, err error) {
	for _, f := range []struct {
		name, value string
		to          *time.Duration
	}{{"idle", b.Idle, &idle}, {"max", b.Max, &max}} {
		if f.value == "" {
			continue
		}
		d, err := time.ParseDuration(f.value)
		if err != nil || d <= 0 {
			return 0, 0, fmt.Errorf("batch.%s: %q is not a duration such as 1500ms", f.name, f.value)
		}
		*f.to = d
	}
	return idle, max, nil
}

// ResolverConfig is the app's own server, asked who writes and what to do.
type ResolverConfig struct {
	URL     string   `yaml:"url"`
	Secret  string   `yaml:"secret"`
	Timeout string   `yaml:"timeout"`
	Apps    []string `yaml:"apps"`
}

// Wait reads the timeout. 0 when it is not set.
func (r ResolverConfig) Wait() (time.Duration, error) {
	if r.Timeout == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(r.Timeout)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("users.resolver.timeout: %q is not a duration such as 10s", r.Timeout)
	}
	return d, nil
}

type UsersConfig struct {
	Resolver    ResolverConfig `yaml:"resolver"`
	Mode        string         `yaml:"mode"`
	Allow       []string       `yaml:"allow"`
	UnknownText string         `yaml:"unknown_text"`
	LinkedText  string         `yaml:"linked_text"`
	BadCodeText string         `yaml:"bad_code_text"`
}

type ActivationConfig struct {
	Agent        string            `yaml:"agent"`
	Owner        string            `yaml:"owner"`
	Session      string            `yaml:"session"`
	ExactSession bool              `yaml:"exact_session"`
	Message      string            `yaml:"message"`
	Context      string            `yaml:"context"`
	Model        string            `yaml:"model"`
	Reports      bool              `yaml:"reports"`
	Attachments  []AttachmentRef   `yaml:"attachments"`
	ExposeData   bool              `yaml:"expose_data"`
	Filter       []FilterCondition `yaml:"filter"`
	Prepare      []PrepareStep     `yaml:"prepare"`
	Route        *RouteConfig      `yaml:"route"`
	Reply        string            `yaml:"reply"`
	Deliver      *DeliverConfig    `yaml:"deliver"`
}

type AttachmentRef struct {
	Hash string `yaml:"hash" json:"hash"`
	Mime string `yaml:"mime" json:"mime"`
	Size int64  `yaml:"size" json:"size"`
}

type DeliverConfig struct {
	Adapter string            `yaml:"adapter"`
	Ref     map[string]string `yaml:"ref"`
}

type FilterCondition struct {
	Field     string   `yaml:"field"`
	Equals    any      `yaml:"equals"`
	NotEquals any      `yaml:"not_equals"`
	Contains  *string  `yaml:"contains"`
	Gt        *float64 `yaml:"gt"`
	Lt        *float64 `yaml:"lt"`
}

type PrepareStep struct {
	Action string         `yaml:"action"`
	Params map[string]any `yaml:"params"`
	As     string         `yaml:"as"`
}

type RouteConfig struct {
	Field string      `yaml:"field"`
	Rules []RouteRule `yaml:"rules"`
}

type RouteRule struct {
	Match   *string `yaml:"match"`
	Default bool    `yaml:"default"`
	Agent   string  `yaml:"agent"`
}

const (
	ReplyNone     = "none"
	ReplyAuto     = "auto"
	ReplyExplicit = "explicit"
	ReplyStream   = "stream"
)

const (
	SessionPerEvent = "per_event"
	SessionShared   = "shared"
)

const (
	defMaxTurns      = 30
	defTimeout       = 120.0
	defHistoryLimit  = 200
	defMaxConcurrent = 5
)

func (m *ModuleConfig) Normalize() {
	if m.MaxTurns == 0 {
		m.MaxTurns = defMaxTurns
	}
	if m.Timeout == 0 {
		m.Timeout = defTimeout
	}
	if m.HistoryLimit == 0 {
		m.HistoryLimit = defHistoryLimit
	}
	if m.SecretFilterEnabled == nil {
		t := true
		m.SecretFilterEnabled = &t
	}
	for name, p := range m.Providers {
		if p.Enabled == nil {
			t := true
			p.Enabled = &t
		}
		if p.MaxConcurrent == 0 {
			p.MaxConcurrent = defMaxConcurrent
		}
		if p.Activation.Session == "" {
			p.Activation.Session = SessionPerEvent
		}
		if p.Activation.Reply == "" {
			p.Activation.Reply = ReplyNone
		}
		m.Providers[name] = p
	}
}

func (m *ModuleConfig) FilterSecrets() bool {
	return m.SecretFilterEnabled == nil || *m.SecretFilterEnabled
}

func (p ProviderConfig) IsEnabled() bool { return p.Enabled == nil || *p.Enabled }

func (m *ModuleConfig) Validate() error {
	if err := boundsInt("max_turns", m.MaxTurns, 1, 200); err != nil {
		return err
	}
	if err := boundsFloat("timeout", m.Timeout, 5.0, 3600.0); err != nil {
		return err
	}
	if err := boundsInt("history_limit", m.HistoryLimit, 0, 10000); err != nil {
		return err
	}
	for name, p := range m.Providers {
		if strings.TrimSpace(p.Adapter) == "" {
			return fmt.Errorf("provider %q: adapter is required", name)
		}
		if err := boundsInt(fmt.Sprintf("provider %q max_concurrent", name), p.MaxConcurrent, 1, 100); err != nil {
			return err
		}
		switch p.Activation.Reply {
		case "", ReplyNone, ReplyAuto, ReplyExplicit, ReplyStream:
		default:
			return fmt.Errorf("provider %q: invalid reply %q (auto|none|explicit|stream)", name, p.Activation.Reply)
		}
		if r := p.Activation.Route; r != nil && strings.TrimSpace(r.Field) == "" {
			return fmt.Errorf("provider %q: route.field is required when route is set", name)
		}
		if d := p.Activation.Deliver; d != nil {
			if strings.TrimSpace(d.Adapter) == "" {
				return fmt.Errorf("provider %q: deliver.adapter is required when deliver is set", name)
			}
			if len(d.Ref) == 0 {
				return fmt.Errorf("provider %q: deliver.ref is required when deliver is set", name)
			}
		}
	}
	return nil
}

func boundsInt(name string, v, lo, hi int) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s=%d out of range [%d, %d]", name, v, lo, hi)
	}
	return nil
}

func boundsFloat(name string, v, lo, hi float64) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s=%g out of range [%g, %g]", name, v, lo, hi)
	}
	return nil
}
