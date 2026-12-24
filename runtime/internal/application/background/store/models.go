package store

import "time"

type JobState string

const (
	JobPending JobState = "pending"
	JobLeased  JobState = "leased"
	JobDone    JobState = "done"
	JobFailed  JobState = "failed"
)

type Trigger struct {
	ID         string `gorm:"size:64;primaryKey"`
	AppID      string `gorm:"size:128;index;not null"`
	Provider   string `gorm:"size:128;not null"`
	Adapter    string `gorm:"size:64;not null"`
	ConfigJSON string `gorm:"type:text"`
	Cursor     string `gorm:"type:text"`

	Enabled bool `gorm:"not null;index"`

	// Created for a debug-visibility ("Install for Test") app: never armed
	// against the live cron ticker / public webhook route, and excluded from
	// every enabledOnly=true dispatch reload. Manual fire still works.
	TestOnly bool `gorm:"not null;default:false;index"`

	AppPaused bool `gorm:"not null;default:false;index"`

	BoundUserID  string `gorm:"size:128;index"`
	CredentialID string `gorm:"size:64"`

	Kind      string `gorm:"size:16;index"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Trigger) TableName() string { return "bg_triggers" }

type Job struct {
	ID          string    `gorm:"size:64;primaryKey"`
	AppID       string    `gorm:"size:128;index;not null"`
	TriggerID   string    `gorm:"size:64;index"`
	Provider    string    `gorm:"size:128"`
	DedupKey    string    `gorm:"size:256;uniqueIndex;not null"`
	PayloadJSON string    `gorm:"type:text"`
	State       JobState  `gorm:"size:16;index;not null;default:pending"`
	Attempts    int       `gorm:"not null;default:0"`
	RunAfter    time.Time `gorm:"index"`
	LockedUntil *time.Time
	ClaimToken  string `gorm:"size:64;index"`
	LastError   string `gorm:"type:text"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Job) TableName() string { return "bg_jobs" }

type Run struct {
	ID        string `gorm:"size:64;primaryKey"`
	JobID     string `gorm:"size:64;index;not null"`
	AppID     string `gorm:"size:128;index;not null"`
	TriggerID string `gorm:"size:64;index"`
	// UserID is the user this run actually executed AS (resolved per-event, e.g.
	// the webhook payload's user_id) — NOT the trigger owner. On a shared
	// built-in one trigger serves every user's events, so filtering the
	// Executions view by trigger ownership leaks runs across tenants; filter by
	// this instead. Empty on legacy rows written before this column existed.
	UserID       string `gorm:"size:64;index"`
	Provider     string `gorm:"size:128"`
	Adapter      string `gorm:"size:64"`
	Attempt      int    `gorm:"not null"`
	Outcome      string `gorm:"size:16;index"`
	SessionID    string `gorm:"size:128;index"`
	ReplyChars   int
	ReplyPreview string    `gorm:"type:text"`
	Error        string    `gorm:"type:text"`
	StartedAt    time.Time `gorm:"index"`
	EndedAt      time.Time
	DurationMs   int64
}

func (Run) TableName() string { return "bg_runs" }
