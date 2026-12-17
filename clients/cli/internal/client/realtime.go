package client

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	sio "github.com/zishang520/socket.io/clients/socket/v3"
)

type ConnState int

const (
	ConnStateConnecting ConnState = iota
	ConnStateConnected
	ConnStateReconnecting
	ConnStateDisconnected
)

func (s ConnState) String() string {
	switch s {
	case ConnStateConnecting:
		return "connecting"
	case ConnStateConnected:
		return "connected"
	case ConnStateReconnecting:
		return "reconnecting"
	case ConnStateDisconnected:
		return "disconnected"
	}
	return "?"
}

type Envelope struct {
	EventID    string         `json:"event_id,omitempty"`
	Type       string         `json:"type"`
	Kind       string         `json:"kind"`
	Seq        uint64         `json:"seq"`
	AppID      string         `json:"app_id,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
	Ts         string         `json:"ts"`
	Control    bool           `json:"control"`
	UserID     string         `json:"user_id,omitempty"`
	InstanceID string         `json:"instance_id"`

	AgentRunID    string `json:"agent_run_id,omitempty"`
	RootSessionID string `json:"root_session_id,omitempty"`

	CorrelationID string `json:"correlation_id,omitempty"`

	LiveOutputTokens int `json:"live_output_tokens,omitempty"`
}

type Realtime struct {
	baseURL string
	token   string
	userID  string

	mgr  *sio.Manager
	sock *sio.Socket

	mu       sync.Mutex
	state    ConnState
	appID    string
	sessID   string
	lastSeq  atomic.Uint64
	closed   atomic.Bool
	onEnv    func(Envelope)
	onState  func(ConnState, error)
	stopOnce sync.Once
}

type RealtimeOptions struct {
	BaseURL string
	Token   string
	UserID  string
}

func NewRealtime(opts RealtimeOptions) (*Realtime, error) {
	if opts.BaseURL == "" {
		return nil, errors.New("realtime: BaseURL is required")
	}
	u, err := url.Parse(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("realtime: parse url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("realtime: unsupported scheme %q", u.Scheme)
	}
	if err := ValidateTransportURL(u); err != nil {
		return nil, err
	}
	if opts.UserID == "" {
		return nil, errors.New("realtime: UserID is required")
	}
	return &Realtime{
		baseURL: opts.BaseURL,
		token:   opts.Token,
		userID:  opts.UserID,
		state:   ConnStateConnecting,
	}, nil
}

func (r *Realtime) OnEnvelope(fn func(Envelope)) {
	r.mu.Lock()
	r.onEnv = fn
	r.mu.Unlock()
}

func (r *Realtime) OnState(fn func(ConnState, error)) {
	r.mu.Lock()
	r.onState = fn
	r.mu.Unlock()
}

func (r *Realtime) Connect(ctx context.Context) error {
	if r.closed.Load() {
		return errors.New("realtime: already closed")
	}

	Debugf("realtime: connecting baseURL=%s userID=%s tokenLen=%d", r.baseURL, r.userID, len(r.token))

	mgrOpts := sio.DefaultManagerOptions()
	mgrOpts.SetAutoConnect(false)
	mgrOpts.SetReconnection(true)
	mgrOpts.SetReconnectionDelay(500)
	mgrOpts.SetReconnectionDelayMax(5_000)
	mgrOpts.SetTimeout(10 * time.Second)
	r.mgr = sio.NewManager(r.baseURL, mgrOpts)

	sockOpts := sio.DefaultSocketOptions()
	sockOpts.SetAuth(map[string]any{
		"token":   r.token,
		"user_id": r.userID,
	})
	r.sock = r.mgr.Socket("/events", sockOpts)

	connected := make(chan struct{}, 1)
	connErr := make(chan error, 1)

	_ = r.sock.On("connect", func(...any) {
		Debugf("realtime: connect event fired (auth ok)")
		r.setState(ConnStateConnected, nil)
		select {
		case connected <- struct{}{}:
		default:
		}

		r.mu.Lock()
		sid := r.sessID
		appID := r.appID
		since := r.lastSeq.Load()
		r.mu.Unlock()
		if sid != "" {
			_ = r.sock.Emit("join_session", map[string]any{
				"app_id":     appID,
				"session_id": sid,
			})
			if since > 0 {
				_ = r.sock.Emit("replay", map[string]any{
					"app_id":     appID,
					"session_id": sid,
					"since":      since,
				})
			}
		}
	})

	_ = r.sock.On("connect_error", func(args ...any) {
		err := errors.New("connect_error")
		if len(args) > 0 {
			if e, ok := args[0].(error); ok {
				err = e
			} else {
				err = fmt.Errorf("connect_error: %v", args[0])
			}
		}
		Debugf("realtime: connect_error : %v", err)
		r.setState(ConnStateReconnecting, err)
		select {
		case connErr <- err:
		default:
		}
	})

	_ = r.sock.On("disconnect", func(args ...any) {
		reason := ""
		if len(args) > 0 {
			if s, ok := args[0].(string); ok {
				reason = s
			}
		}

		if reason == "io client disconnect" || r.closed.Load() {
			r.setState(ConnStateDisconnected, nil)
		} else {
			r.setState(ConnStateReconnecting, fmt.Errorf("disconnected: %s", reason))
		}
	})

	_ = r.sock.On("event", func(args ...any) {
		if len(args) == 0 {
			Debugf("realtime: event arg empty")
			return
		}
		Debugf("realtime: raw arg[0] type=%T value=%+v", args[0], args[0])
		env := decodeEnvelope(args[0])
		Debugf("realtime: decoded type=%s seq=%d session=%s payload=%+v", env.Type, env.Seq, env.SessionID, env.Payload)

		if env.Seq > 0 && env.AgentRunID == "" {
			if env.Seq > r.lastSeq.Load() {
				r.lastSeq.Store(env.Seq)
			}
		}
		r.mu.Lock()
		cb := r.onEnv
		r.mu.Unlock()
		if cb != nil {
			cb(env)
		}
	})

	_ = r.sock.On("replay_done", func(args ...any) {
		sid := ""
		if len(args) > 0 {
			if m, ok := args[0].(map[string]any); ok {
				sid, _ = m["session_id"].(string)
			}
		}
		r.mu.Lock()
		cb := r.onEnv
		r.mu.Unlock()
		if cb != nil {
			cb(Envelope{Type: "replay_done", SessionID: sid})
		}
	})

	r.sock.Connect()

	select {
	case <-connected:
		return nil
	case err := <-connErr:
		return fmt.Errorf("realtime: %w", err)
	case <-ctx.Done():
		_ = r.Close()
		return fmt.Errorf("realtime: %w", ctx.Err())
	case <-time.After(15 * time.Second):
		_ = r.Close()
		return errors.New("realtime: handshake timeout after 15s")
	}
}

func (r *Realtime) JoinSession(appID, sessionID string) error {
	if sessionID == "" {
		return errors.New("realtime: session_id required")
	}
	r.mu.Lock()
	r.appID = appID
	r.sessID = sessionID
	r.lastSeq.Store(0)
	r.mu.Unlock()
	if r.sock == nil {
		return errors.New("realtime: not connected")
	}
	Debugf("realtime: emit join_session app=%s session=%s", appID, sessionID)
	err := r.sock.Emit("join_session", map[string]any{
		"app_id":     appID,
		"session_id": sessionID,
	})
	if err != nil {
		Debugf("realtime: join_session emit err=%v", err)
		return err
	}

	Debugf("realtime: emit replay since=0 (catch-up)")
	return r.sock.Emit("replay", map[string]any{
		"app_id":     appID,
		"session_id": sessionID,
		"since":      0,
	})
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (r *Realtime) Replay(since uint64) error {
	r.mu.Lock()
	sid := r.sessID
	appID := r.appID
	r.mu.Unlock()
	if sid == "" {
		return errors.New("realtime: no active session")
	}
	if r.sock == nil {
		return errors.New("realtime: not connected")
	}
	return r.sock.Emit("replay", map[string]any{
		"app_id":     appID,
		"session_id": sid,
		"since":      since,
	})
}

func (r *Realtime) State() ConnState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

func (r *Realtime) LastSeq() uint64 { return r.lastSeq.Load() }

func (r *Realtime) Close() error {
	r.stopOnce.Do(func() {
		r.closed.Store(true)
		if r.sock != nil {
			r.sock.Disconnect()
		}
	})
	return nil
}

func (r *Realtime) setState(s ConnState, err error) {
	r.mu.Lock()
	r.state = s
	cb := r.onState
	r.mu.Unlock()
	if cb != nil {
		cb(s, err)
	}
}

func decodeEnvelope(raw any) Envelope {
	m, ok := raw.(map[string]any)
	if !ok {
		return Envelope{}
	}
	env := Envelope{}
	if v, ok := m["event_id"].(string); ok {
		env.EventID = v
	}
	if v, ok := m["type"].(string); ok {
		env.Type = v
	}
	if v, ok := m["kind"].(string); ok {
		env.Kind = v
	}
	switch v := m["seq"].(type) {
	case float64:
		env.Seq = uint64(v)
	case uint64:
		env.Seq = v
	case int64:
		env.Seq = uint64(v)
	}
	if v, ok := m["app_id"].(string); ok {
		env.AppID = v
	}
	if v, ok := m["session_id"].(string); ok {
		env.SessionID = v
	}
	if v, ok := m["payload"].(map[string]any); ok {
		env.Payload = v
	}
	if v, ok := m["ts"].(string); ok {
		env.Ts = v
	}
	if v, ok := m["control"].(bool); ok {
		env.Control = v
	}
	if v, ok := m["user_id"].(string); ok {
		env.UserID = v
	}
	if v, ok := m["instance_id"].(string); ok {
		env.InstanceID = v
	}
	if v, ok := m["agent_run_id"].(string); ok {
		env.AgentRunID = v
	}
	if v, ok := m["root_session_id"].(string); ok {
		env.RootSessionID = v
	}
	if v, ok := m["correlation_id"].(string); ok {
		env.CorrelationID = v
	}
	switch v := m["live_output_tokens"].(type) {
	case float64:
		env.LiveOutputTokens = int(v)
	case int64:
		env.LiveOutputTokens = int(v)
	case int:
		env.LiveOutputTokens = v
	}
	return env
}
