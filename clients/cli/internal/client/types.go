package client

import "time"

type App struct {
	AppID       string    `json:"app_id"`
	Name        string    `json:"name"`
	Version     string    `json:"version"`
	Description string    `json:"description,omitempty"`
	Category    string    `json:"category,omitempty"`
	Author      string    `json:"author,omitempty"`
	Icon        string    `json:"icon,omitempty"`
	Color       string    `json:"color,omitempty"`
	Enabled     bool      `json:"enabled"`
	BYOK        bool      `json:"byok"`
	InstalledAt time.Time `json:"installed_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type InstallResponse struct {
	AppID      string   `json:"app_id"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	Source     string   `json:"source"`
	InstallDir string   `json:"install_dir"`
	Enabled    bool     `json:"enabled"`
	BYOK       bool     `json:"byok"`
	Warnings   []string `json:"warnings,omitempty"`
}

type ListAppsResponse struct {
	Apps  []App `json:"apps"`
	Count int   `json:"count"`
}

type Session struct {
	SessionID   string `json:"session_id"`
	AppID       string `json:"app_id"`
	UserID      string `json:"user_id,omitempty"`
	Title       string `json:"title,omitempty"`
	LastSeq     uint64 `json:"last_seq"`
	EventCount  uint64 `json:"event_count"`
	StartedAt   string `json:"started_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	Workdir     string `json:"workdir,omitempty"`
	Closed      bool   `json:"closed,omitempty"`
	Interrupted bool   `json:"interrupted,omitempty"`

	Preview string `json:"preview,omitempty"`
}

type ListSessionsResponse struct {
	Sessions []Session `json:"sessions"`
	Total    int       `json:"total"`
	Limit    int       `json:"limit"`
	Offset   int       `json:"offset"`
}

type CreateSessionRequest struct {
	Title     string `json:"title,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Workdir   string `json:"workdir,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

type CreateSessionResponse struct {
	SessionID  string `json:"session_id"`
	AppID      string `json:"app_id"`
	UserID     string `json:"user_id"`
	Seq        uint64 `json:"seq"`
	StartedAt  string `json:"started_at"`
	Title      string `json:"title"`
	Workspace  string `json:"workspace"`
	Workdir    string `json:"workdir"`
	InstanceID string `json:"instance_id"`
}

type Message struct {
	Seq         uint64    `json:"seq"`
	Role        string    `json:"role"`
	Content     string    `json:"content"`
	TsUnixNano  int64     `json:"ts"`
	ToolCallIDs []string  `json:"tool_call_ids,omitempty"`
	Attachments []BlobRef `json:"attachments,omitempty"`

	CallID     string `json:"-"`
	Status     string `json:"-"`
	DurationMs int64  `json:"-"`
	ToolArg    string `json:"-"`
	ToolOutput string `json:"-"`

	ToolDiff string `json:"-"`

	ToolCount int `json:"-"`

	Reasoning string `json:"-"`
}

type BlobRef struct {
	Hash string `json:"hash"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
}

type HistoryResponse struct {
	Messages     []Message `json:"messages"`
	Events       []Event   `json:"events,omitempty"`
	PendingQueue []any     `json:"pending_queue"`
}

type Event struct {
	Seq           uint64         `json:"seq"`
	Type          string         `json:"type"`
	TsUnixNano    int64          `json:"ts"`
	SessionID     string         `json:"session_id"`
	AppID         string         `json:"app_id,omitempty"`
	UserID        string         `json:"user_id,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	Message       map[string]any `json:"message,omitempty"`
	Tool          map[string]any `json:"tool,omitempty"`
	Approval      map[string]any `json:"approval,omitempty"`
	Turn          map[string]any `json:"turn,omitempty"`
	Cost          map[string]any `json:"cost,omitempty"`
	Meta          map[string]any `json:"meta,omitempty"`
	Error         map[string]any `json:"error,omitempty"`
	Extra         map[string]any `json:"-"`
}

type PostMessageRequest struct {
	Content string `json:"content"`
	Role    string `json:"role,omitempty"`

	Mode string `json:"mode,omitempty"`
}

type Mode struct {
	ID          string
	Label       string
	Description string
	Icon        string
}

type PostMessageResponse struct {
	SessionID string `json:"session_id"`
	Seq       uint64 `json:"seq"`
	Role      string `json:"role"`
	TsRFC3339 string `json:"ts"`
}

type APIError struct {
	StatusCode int    `json:"-"`
	Code       string `json:"error"`
	Message    string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Code != "" && e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "api error"
}
