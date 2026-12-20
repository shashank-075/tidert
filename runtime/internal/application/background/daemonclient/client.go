package daemonclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"
)

const streamStartGrace = 30 * time.Second

// maxResponseBytes bounds how much of a daemon response we buffer. A channel
// session's /history can be large; 16 MiB comfortably fits realistic histories
// while still capping memory per request.
const maxResponseBytes = 16 << 20

type Client struct {
	baseURL string
	jwt     string
	hc      *http.Client

	userToken func(ctx context.Context, userID string) (string, error)

	serviceToken func(ctx context.Context) string

	// opsToken authenticates internal background→daemon callbacks (e.g.
	// NotifyRun) against the shared ops trust boundary, distinct from the
	// per-user jwt/actAs auth used by everything else.
	opsToken string

	pollEvery time.Duration
}

type Option func(*Client)

func WithUserTokenProvider(f func(ctx context.Context, userID string) (string, error)) Option {
	return func(c *Client) { c.userToken = f }
}

func (c *Client) SetUserTokenProvider(f func(ctx context.Context, userID string) (string, error)) {
	c.userToken = f
}

func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithOpsToken sets the shared ops token used for internal callbacks such as
// NotifyRun. Same value the daemon checks in postAutomationRun.
func WithOpsToken(tok string) Option { return func(c *Client) { c.opsToken = tok } }

func WithServiceToken(f func(ctx context.Context) string) Option {
	return func(c *Client) { c.serviceToken = f }
}

func WithPollInterval(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.pollEvery = d
		}
	}
}

func New(baseURL, jwt string, opts ...Option) *Client {
	c := &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		jwt:       jwt,
		hc:        &http.Client{Timeout: 30 * time.Second},
		pollEvery: 500 * time.Millisecond,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

type CreateSessionRequest struct {
	Title           string    `json:"title,omitempty"`
	Workdir         string    `json:"workdir,omitempty"`
	SessionID       string    `json:"session_id,omitempty"`
	Message         string    `json:"message,omitempty"`
	ClientMessageID string    `json:"client_message_id,omitempty"`
	Mode            string    `json:"mode,omitempty"`
	EntryAgent      string    `json:"entry_agent,omitempty"`
	Context         string    `json:"context,omitempty"`
	Model           string    `json:"model,omitempty"`
	Attachments     []BlobRef `json:"attachments,omitempty"`

	TriggerEvent map[string]any `json:"trigger_event,omitempty"`
}

type BlobRef struct {
	Hash string `json:"hash"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
}

type CreateSessionResponse struct {
	SessionID    string `json:"session_id"`
	AppID        string `json:"app_id"`
	UserID       string `json:"user_id"`
	Seq          uint64 `json:"seq"`
	Workdir      string `json:"workdir"`
	FirstMessage struct {
		Seq uint64 `json:"seq"`
	} `json:"first_message"`
}

type PostMessageRequest struct {
	Message         string         `json:"message,omitempty"`
	Role            string         `json:"role,omitempty"`
	ClientMessageID string         `json:"client_message_id,omitempty"`
	Mode            string         `json:"mode,omitempty"`
	Attachments     []BlobRef      `json:"attachments,omitempty"`
	TriggerEvent    map[string]any `json:"trigger_event,omitempty"`
}

type PostMessageResponse struct {
	SessionID  string `json:"session_id"`
	Seq        uint64 `json:"seq"`
	Role       string `json:"role"`
	Idempotent bool   `json:"idempotent,omitempty"`
}

type Message struct {
	Seq     uint64 `json:"seq"`
	Role    string `json:"role"`
	Content string `json:"content"`
}

type historyResponse struct {
	Messages   []Message      `json:"messages"`
	Events     []historyEvent `json:"events"`
	TurnActive bool           `json:"turn_active"`
}

type historyEvent struct {
	Seq     uint64          `json:"seq"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// eventText extracts human-readable text from a history event payload.
// Daemon events may put text in content, parts[].text, message, text, or output.
func eventText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var p struct {
		Content string `json:"content"`
		Message string `json:"message"`
		Text    string `json:"text"`
		Output  any    `json:"output"`
		Parts   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return ""
	}
	if s := strings.TrimSpace(p.Content); s != "" {
		return s
	}
	var b strings.Builder
	for _, part := range p.Parts {
		if part.Type != "" && part.Type != "text" {
			continue
		}
		if t := strings.TrimSpace(part.Text); t != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(t)
		}
	}
	if b.Len() > 0 {
		return b.String()
	}
	if s := strings.TrimSpace(p.Message); s != "" {
		return s
	}
	if s := strings.TrimSpace(p.Text); s != "" {
		return s
	}
	switch v := p.Output.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if s, ok := v["text"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func eventField(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

type StreamItem struct {
	Seq  uint64
	Kind string
	Text string
}

type APIError struct {
	Op      string
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s: transport error: %s", e.Op, e.Message)
	}
	return fmt.Sprintf("%s: daemon %d %s: %s", e.Op, e.Status, e.Code, e.Message)
}

func (e *APIError) Retryable() bool {
	switch e.Status {
	case 0, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	default:
		return e.Status >= 500
	}
}

type ErrReplyTimeout struct{ AfterSeq uint64 }

func (e *ErrReplyTimeout) Error() string {
	return fmt.Sprintf("timed out waiting for assistant reply after seq %d", e.AfterSeq)
}

// ErrTurnFailed is the real reason a turn produced no reply - a quota/billing
// stop, a provider error, etc. It replaces a misleading reply-timeout so the
// true reason is recorded for the run and can be shown to the user in-channel.
type ErrTurnFailed struct {
	Code     string
	Category string
	Message  string
}

func (e *ErrTurnFailed) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return "turn failed: " + e.Code
	}
	return "turn failed"
}

// UserFacing returns text safe to send to an end user in a chat channel. Billing
// / quota stops carry a message written for the user, so it is shown verbatim;
// anything else collapses to a neutral line that leaks no internal detail.
func (e *ErrTurnFailed) UserFacing() string {
	if e.Category == "billing" || e.Code == "insufficient_balance" || e.Code == "quota_exceeded" {
		if e.Message != "" {
			return e.Message
		}
		return "Quota reached — upgrade your plan to continue."
	}
	return "Sorry, I couldn't complete that request. Please try again."
}

// parseTurnError extracts a turn failure from an "error" or "turn_ended" history
// event payload. It returns nil when the payload carries no error (a normal turn
// end), so callers only treat a turn as failed when it actually is.
func parseTurnError(eventType string, payload json.RawMessage) *ErrTurnFailed {
	if len(payload) == 0 {
		return nil
	}
	var p struct {
		Code     string `json:"code"`
		Message  string `json:"message"`
		Category string `json:"category"`
		Reason   string `json:"reason"` // turn_ended payload
		Status   string `json:"status"`
		Phase    string `json:"phase"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return nil
	}
	switch eventType {
	case "error":
		msg := strings.TrimSpace(p.Message)
		if msg == "" {
			msg = strings.TrimSpace(p.Reason)
		}
		if msg == "" && p.Code == "" {
			return nil
		}
		return &ErrTurnFailed{Code: p.Code, Category: p.Category, Message: msg}
	case "turn_ended", "flow_ended":
		if p.Status != "errored" && p.Phase != "errored" {
			return nil
		}
		msg := strings.TrimSpace(p.Reason)
		if msg == "" {
			msg = strings.TrimSpace(p.Message)
		}
		return &ErrTurnFailed{Code: p.Code, Category: p.Category, Message: msg}
	}
	return nil
}

func (c *Client) SessionExists(ctx context.Context, appID, sessionID string) (bool, error) {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s", url(appID), url(sessionID))
	status, _, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	if status >= 200 && status < 300 {
		return true, nil
	}
	return false, &APIError{Op: "session_exists", Status: status}
}

func (c *Client) CreateSession(ctx context.Context, appID string, req CreateSessionRequest) (CreateSessionResponse, error) {
	var out CreateSessionResponse
	path := fmt.Sprintf("/api/apps/%s/sessions", url(appID))
	if err := c.doJSON(ctx, http.MethodPost, path, req, &out, "create_session"); err != nil {
		return CreateSessionResponse{}, err
	}
	return out, nil
}

func (c *Client) SetModel(ctx context.Context, appID, sessionID, model string) error {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/model", url(appID), url(sessionID))
	return c.doJSON(ctx, http.MethodPut, path, map[string]string{"model": model}, nil, "set_model")
}

func (c *Client) UploadBlob(ctx context.Context, appID, mime string, data []byte) (BlobRef, error) {
	path := fmt.Sprintf("/api/apps/%s/blobs", url(appID))
	status, raw, err := c.do(ctx, http.MethodPost, path, bytes.NewReader(data), map[string]string{"Content-Type": mime})
	if err != nil {
		return BlobRef{}, err
	}
	if status < 200 || status >= 300 {
		return BlobRef{}, &APIError{Op: "upload_blob", Status: status, Code: codeOf(raw), Message: messageOf(raw)}
	}
	var out BlobRef
	if e := json.Unmarshal(raw, &out); e != nil {
		return BlobRef{}, &APIError{Op: "upload_blob", Status: status, Message: "decode: " + e.Error()}
	}
	return out, nil
}

func (c *Client) PostMessage(ctx context.Context, appID, sessionID string, req PostMessageRequest) (PostMessageResponse, error) {
	var out PostMessageResponse
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/messages", url(appID), url(sessionID))
	if err := c.doJSON(ctx, http.MethodPost, path, req, &out, "post_message"); err != nil {
		return PostMessageResponse{}, err
	}
	return out, nil
}

// RunNotice is the live signal pushed to the daemon after each background run
// (any channel), including a retry (Outcome "retrying", e.g. a rate limit). The
// daemon fans it out to the run owner's room so a client's executions view updates
// in real time instead of polling.
type RunNotice struct {
	UserID    string `json:"user_id"`
	AppID     string `json:"app_id"`
	TriggerID string `json:"trigger_id"`
	Provider  string `json:"provider"`
	Adapter   string `json:"adapter"`
	Outcome   string `json:"outcome"`
	Error     string `json:"error,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Attempt   int    `json:"attempt,omitempty"`
}

// NotifyRun tells the daemon a run just happened so it can emit a live event.
// Best-effort: authenticated by the shared ops token; a failure here never
// affects the run (the run is already persisted by the caller).
func (c *Client) NotifyRun(ctx context.Context, n RunNotice) error {
	b, err := json.Marshal(n)
	if err != nil {
		return &APIError{Op: "notify_run", Message: err.Error()}
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if c.opsToken != "" {
		headers["Authorization"] = "Bearer " + c.opsToken
	}
	status, raw, err := c.do(ctx, http.MethodPost, "/api/internal/automation-run", bytes.NewReader(b), headers)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &APIError{Op: "notify_run", Status: status, Code: codeOf(raw), Message: messageOf(raw)}
	}
	return nil
}

func (c *Client) Abort(ctx context.Context, appID, sessionID string) error {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/abort", url(appID), url(sessionID))
	return c.doJSON(ctx, http.MethodPost, path, nil, nil, "abort")
}

func (c *Client) History(ctx context.Context, appID, sessionID string, since uint64) ([]Message, error) {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/history?since_seq=%d", url(appID), url(sessionID), since)
	var out historyResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out, "history"); err != nil {
		return nil, err
	}
	return out.Messages, nil
}

func (c *Client) AwaitTurnOutcome(ctx context.Context, appID, sessionID string, afterSeq uint64) (string, error) {
	t := time.NewTicker(c.pollEvery)
	defer t.Stop()
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/history?since_seq=%d", url(appID), url(sessionID), afterSeq)
	started := false
	startDeadline := time.Now().Add(streamStartGrace)
	turnErr := ""
	for {
		var resp historyResponse
		err := c.doJSON(ctx, http.MethodGet, path, nil, &resp, "history")
		if err != nil {
			if ae, ok := err.(*APIError); ok && !ae.Retryable() {
				return turnErr, err
			}
		} else {
			done := false
			for _, e := range resp.Events {
				if e.Seq <= afterSeq {
					continue
				}
				switch e.Type {
				case "error":
					started = true
					if m := strings.TrimSpace(eventField(e.Payload, "message")); m != "" {
						turnErr = m
					} else if m := strings.TrimSpace(eventField(e.Payload, "error")); m != "" {
						turnErr = m
					}
				case "assistant_message", "tool_call", "tool_result", "assistant_delta", "turn_started", "turn_phase_changed", "flow_started", "flow_node_started", "flow_node_ended":
					started = true
				case "turn_ended", "flow_ended":
					started = true
					if eventField(e.Payload, "status") == "errored" && turnErr == "" {
						turnErr = "turn ended in error"
					}
					done = true
				}
			}
			if done {
				return turnErr, nil
			}
			if !started && time.Now().After(startDeadline) {
				return "", nil
			}
		}
		select {
		case <-ctx.Done():
			return turnErr, nil
		case <-t.C:
		}
	}
}

func (c *Client) WaitForReply(ctx context.Context, appID, sessionID string, afterSeq uint64) (Message, error) {
	t := time.NewTicker(c.pollEvery)
	defer t.Stop()
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/history?since_seq=%d", url(appID), url(sessionID), afterSeq)
	var last Message
	have := false
	started := false
	var turnErr *ErrTurnFailed // real failure reason if the turn errored
	startDeadline := time.Now().Add(streamStartGrace)
	for {
		var resp historyResponse
		err := c.doJSON(ctx, http.MethodGet, path, nil, &resp, "history")
		if err != nil {
			if ae, ok := err.(*APIError); ok && !ae.Retryable() {
				return Message{}, err
			}
		} else {
			done := false
			for _, e := range resp.Events {
				if e.Seq <= afterSeq {
					continue
				}
				switch e.Type {
				case "assistant_message":
					started = true
					if txt := eventText(e.Payload); txt != "" {
						last, have = Message{Seq: e.Seq, Role: "assistant", Content: txt}, true
					}
				case "flow_node_ended":
					started = true
					if txt := eventText(e.Payload); txt != "" {
						last, have = Message{Seq: e.Seq, Role: "assistant", Content: txt}, true
					}
				case "error":
					started = true
					if te := parseTurnError(e.Type, e.Payload); te != nil {
						turnErr = te
					}
				case "tool_call", "tool_result", "assistant_delta", "turn_started", "turn_phase_changed", "flow_started", "flow_node_started":
					started = true
				case "turn_ended", "flow_ended":
					started, done = true, true
					if te := parseTurnError(e.Type, e.Payload); te != nil {
						turnErr = te
					}
				}
			}
			// Fallback: messages[] sometimes carries content when event payload is parts-only
			// or when the client missed an assistant_message shape.
			for _, m := range resp.Messages {
				if m.Role != "assistant" || m.Seq <= afterSeq {
					continue
				}
				started = true
				if txt := strings.TrimSpace(m.Content); txt != "" {
					last, have = Message{Seq: m.Seq, Role: "assistant", Content: txt}, true
				}
			}
			if done {
				if have {
					return last, nil
				}
				// The turn ended with no reply: surface the real failure reason
				// (quota, provider error) if one was recorded, not a misleading
				// "timeout" - so it reaches the user and the Executions view.
				if turnErr != nil {
					return Message{}, turnErr
				}
				return Message{}, &ErrReplyTimeout{AfterSeq: afterSeq}
			}
			if !started && time.Now().After(startDeadline) {
				return Message{}, &ErrReplyTimeout{AfterSeq: afterSeq}
			}
		}
		select {
		case <-ctx.Done():
			if have {
				return last, nil
			}
			if turnErr != nil {
				return Message{}, turnErr
			}
			return Message{}, &ErrReplyTimeout{AfterSeq: afterSeq}
		case <-t.C:
		}
	}
}

type Approval struct {
	ApprovalID string         `json:"id"`
	Kind       string         `json:"kind"`
	Status     string         `json:"status"`
	Reason     string         `json:"reason,omitempty"`
	AgentID    string         `json:"agent_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	ToolParams map[string]any `json:"tool_params,omitempty"`
	RiskLevel  string         `json:"risk_level,omitempty"`
	Payload    map[string]any `json:"payload,omitempty"`
}

type stateApprovals struct {
	Approvals map[string]Approval `json:"approvals"`
}

func (c *Client) PendingApprovals(ctx context.Context, appID, sessionID string) ([]Approval, error) {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/state", url(appID), url(sessionID))
	var snap stateApprovals
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &snap, "state"); err != nil {
		return nil, err
	}
	out := make([]Approval, 0, len(snap.Approvals))
	for id, ap := range snap.Approvals {
		if ap.Status != "" && ap.Status != "pending" {
			continue
		}
		if ap.ApprovalID == "" {
			ap.ApprovalID = id
		}
		out = append(out, ap)
	}
	return out, nil
}

func (c *Client) ResolveApproval(ctx context.Context, appID, sessionID, approvalID, action, reason string) error {
	path := fmt.Sprintf("/api/apps/%s/approve", url(appID))
	body := map[string]string{
		"session_id":  sessionID,
		"approval_id": approvalID,
		"action":      action,
		"reason":      reason,
	}
	return c.doJSON(ctx, http.MethodPost, path, body, nil, "approve")
}

func (c *Client) StreamReplies(ctx context.Context, appID, sessionID string, afterSeq uint64, onItem func(StreamItem)) error {
	t := time.NewTicker(c.pollEvery)
	defer t.Stop()
	since := afterSeq

	started := false
	var turnErr *ErrTurnFailed
	startDeadline := time.Now().Add(streamStartGrace)
	for {
		path := fmt.Sprintf("/api/apps/%s/sessions/%s/history?since_seq=%d", url(appID), url(sessionID), since)
		var resp historyResponse
		err := c.doJSON(ctx, http.MethodGet, path, nil, &resp, "history")
		if err != nil {
			if ae, ok := err.(*APIError); ok && !ae.Retryable() {
				return err
			}
		} else {
			done := false
			for _, e := range resp.Events {
				if e.Seq <= since {
					continue
				}
				since = e.Seq
				switch e.Type {
				case "assistant_message":
					started = true
					if txt := eventText(e.Payload); txt != "" {
						onItem(StreamItem{Seq: e.Seq, Kind: "message", Text: txt})
					}
				case "tool_result":
					started = true
					onItem(StreamItem{Seq: e.Seq, Kind: "tool", Text: toolLine(eventField(e.Payload, "name"), eventField(e.Payload, "status"))})
				case "error":
					started = true
					if te := parseTurnError(e.Type, e.Payload); te != nil {
						turnErr = te
					}
				case "tool_call", "assistant_delta", "turn_started", "turn_phase_changed", "flow_started", "flow_node_started", "flow_node_ended":
					started = true
				case "turn_ended", "flow_ended":
					started = true
					done = true
					if te := parseTurnError(e.Type, e.Payload); te != nil {
						turnErr = te
					}
				}
			}

			if done {
				if turnErr != nil {
					return turnErr
				}
				return nil
			}
			if !started && time.Now().After(startDeadline) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func toolLine(name, status string) string {
	if name == "" {
		name = "tool"
	}
	mark := "✓"
	if status != "completed" && status != "" {
		mark = "✗"
	}
	return "🔧 " + name + " " + mark
}

func (c *Client) doJSON(ctx context.Context, method, path string, body, out any, op string) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return &APIError{Op: op, Message: err.Error()}
		}
		rdr = bytes.NewReader(b)
	}
	status, raw, err := c.do(ctx, method, path, rdr, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &APIError{Op: op, Status: status, Code: codeOf(raw), Message: messageOf(raw)}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return &APIError{Op: op, Status: status, Message: "decode: " + err.Error()}
		}
	}
	return nil
}

func WithActAs(ctx context.Context, user string) context.Context { return withActAs(ctx, user) }

type actAsKey struct{}

func withActAs(ctx context.Context, user string) context.Context {
	if user == "" {
		return ctx
	}
	return context.WithValue(ctx, actAsKey{}, user)
}

func actAsFromCtx(ctx context.Context) string {
	v, _ := ctx.Value(actAsKey{}).(string)
	return v
}

func (c *Client) AppChannelSecret(ctx context.Context, appID, key string) (string, error) {
	var headers map[string]string
	if c.opsToken != "" {
		headers = map[string]string{"X-Tide-Ops-Token": c.opsToken}
	}
	status, raw, err := c.do(ctx, http.MethodGet,
		"/api/apps/"+neturl.PathEscape(appID)+"/channel-secret?key="+neturl.QueryEscape(key), nil, headers)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", &APIError{Op: "channel_secret", Status: status, Message: string(raw)}
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", &APIError{Op: "channel_secret", Message: err.Error()}
	}
	return out.Value, nil
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, headers map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, &APIError{Op: "request", Message: err.Error()}
	}

	authed := false
	if u := actAsFromCtx(ctx); u != "" {
		if c.userToken != nil {
			if tok, terr := c.userToken(ctx, u); terr == nil && tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
				authed = true
			}
		}
		if !authed {
			req.Header.Set("X-Act-As-User", u)
		}
	}
	if !authed {
		if tok := c.serviceJWT(ctx); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, &APIError{Op: "transport", Message: err.Error()}
	}
	defer resp.Body.Close()
	// Read up to maxResponseBytes+1 so we can tell a body that fit from one that
	// was cut off. A silent LimitReader truncation used to hand a chopped JSON
	// body to the decoder, which failed with "unexpected end of JSON input" and
	// killed the whole reply wait (a long channel session's /history can exceed a
	// small cap). Now oversize is an explicit, retryable error instead.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if len(raw) > maxResponseBytes {
		return resp.StatusCode, nil, &APIError{Op: "response", Status: http.StatusRequestEntityTooLarge, Message: "response body exceeds limit"}
	}
	return resp.StatusCode, raw, nil
}

func codeOf(raw []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)
	return e.Code
}

func messageOf(raw []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if json.Unmarshal(raw, &e) == nil {
		switch {
		case e.Message != "":
			return e.Message
		case e.Error != "":
			return e.Error
		case e.Detail != "":
			return e.Detail
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func url(seg string) string { return neturl.PathEscape(seg) }

// WorkspaceEntry is one file/dir in a session workspace listing.
type WorkspaceEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Type string `json:"type"` // "file" | "dir"
}

func escapeRelPath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = neturl.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// WorkspaceList lists a directory in the session workspace. A missing directory
// is returned as an empty slice (not an error) — the caller (outbox delivery)
// treats "no such folder" as "nothing to send".
func (c *Client) WorkspaceList(ctx context.Context, appID, sessionID, relPath string) ([]WorkspaceEntry, error) {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/workspace/tree?path=%s",
		url(appID), url(sessionID), neturl.QueryEscape(relPath))
	var resp struct {
		Entries []WorkspaceEntry `json:"entries"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp, "workspace_tree"); err != nil {
		if ae, ok := err.(*APIError); ok && ae.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return resp.Entries, nil
}

// WorkspaceReadFile returns the raw bytes of a workspace file.
func (c *Client) WorkspaceReadFile(ctx context.Context, appID, sessionID, relPath string) ([]byte, error) {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/workspace/files/%s",
		url(appID), url(sessionID), escapeRelPath(relPath))
	status, raw, err := c.do(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("workspace read %q: status %d", relPath, status)
	}
	return raw, nil
}

// WorkspaceDeleteFile removes a workspace file (via the fileop endpoint — the
// direct DELETE route is a stub).
func (c *Client) WorkspaceDeleteFile(ctx context.Context, appID, sessionID, relPath string) error {
	path := fmt.Sprintf("/api/apps/%s/sessions/%s/workspace/fileop", url(appID), url(sessionID))
	return c.doJSON(ctx, http.MethodPost, path,
		map[string]string{"op": "delete", "path": relPath}, nil, "workspace_delete")
}

func (c *Client) serviceJWT(ctx context.Context) string {
	if c.serviceToken != nil {
		if tok := c.serviceToken(ctx); tok != "" {
			return tok
		}
	}
	return c.jwt
}
