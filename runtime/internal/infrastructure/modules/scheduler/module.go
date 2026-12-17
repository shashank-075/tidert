package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/platform/flexjson"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type Config struct {
	BackgroundURL string `json:"background_url" yaml:"background_url"`
	OpsToken      string `json:"ops_token" yaml:"ops_token"`
	DefaultReply  string `json:"default_reply" yaml:"default_reply"`
}

type Module struct {
	module.Base

	mu     sync.RWMutex
	cfg    Config
	client *http.Client
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          "scheduler",
		Version:     "1.0.0",
		Description: "Recurring wake-up of the CURRENT chat session (a 'remind me' inside a conversation): at each cron time this session re-runs with an injected message. NOT for building a standalone timer app — an autonomous app that runs on a schedule uses a `cron` channel on a mode:background app, not this module.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux, domainmodule.PlatformMacOS, domainmodule.PlatformWindows,
		},
		ConfigSchema: module.SchemaFromType(&Config{}),
	}
	m.RegisterTool(module.Tool{
		Name: "schedule",
		Description: "Schedule a RECURRING wake-up of THIS session on a 5-field cron schedule. " +
			"At each fire, the session is re-run with `message` injected as a new user turn — the agent keeps all of " +
			"its accumulated context. Use for reminders, daily digests, periodic checks (e.g. '0 9 * * *' = 9am daily). " +
			"Returns the next run time. The schedule is durable (survives restarts).",
		Params: []tool.ParamSpec{
			{Name: "schedule", Type: "string", Description: "5-field cron expression: minute hour day-of-month month day-of-week. e.g. '0 9 * * *' for 9am every day, '*/15 * * * *' every 15 min.", Required: true},
			{Name: "message", Type: "string", Description: "The instruction to run at each fire, injected as the user message.", Required: true},
			{Name: "context", Type: "string", Description: "Optional extra context to inject alongside the message."},
			{Name: "reply", Type: "string", Description: "How the wake replies on the channel.", Enum: []any{"auto", "none", "stream"}},
			{Name: "reports", Type: "boolean", Description: "When true, each run gets a dated, downloadable folder (attachments/<timestamp>/) and the agent is told to write any file/report it produces there. Use for digests or anything the user should be able to download."},
		},
		RiskLevel: tool.RiskLow,
		Tags:      []string{"schedule", "cron", "reminder", "background"},
		Aliases:   []string{"schedule", "remind me", "planifier", "rappel", "programmer"},
		CLILabel:  "Schedule",
		CLIParam:  "schedule",
		Handler:   m.schedule,
	})
	m.RegisterTool(module.Tool{
		Name:        "list",
		Description: "List the recurring wake-ups this session has scheduled (id, schedule, message, next run). Use it before cancelling one.",
		Internal:    false,
		RiskLevel:   tool.RiskLow,
		Handler:     m.list,
	})
	m.RegisterTool(module.Tool{
		Name:        "cancel",
		Description: "Stop one recurring wake-up this session scheduled, by its id (from scheduler.list). Only wake-ups set in this session can be stopped.",
		Params: []tool.ParamSpec{
			{Name: "id", Type: "string", Description: "The id of the wake-up to stop, as returned by scheduler.list or scheduler.schedule.", Required: true},
		},
		RiskLevel: tool.RiskLow,
		Handler:   m.cancel,
	})
	return m
}

func (m *Module) Init(ctx context.Context, cfg map[string]any) error {
	var c Config
	if err := m.BindConfig(cfg, &c); err != nil {
		return err
	}
	m.apply(c)
	return nil
}

func (m *Module) UpdateConfig(ctx context.Context, cfg map[string]any) error {
	var c Config
	if err := m.BindConfig(cfg, &c); err != nil {
		return err
	}
	m.apply(c)
	return nil
}

func (m *Module) apply(c Config) {
	if c.BackgroundURL == "" {
		c.BackgroundURL = envOr("TIDE_BG_URL", "http://127.0.0.1:8090")
	}
	c.BackgroundURL = strings.TrimRight(c.BackgroundURL, "/")
	if c.OpsToken == "" {
		c.OpsToken = os.Getenv("TIDE_BG_OPS_TOKEN")
	}
	if c.DefaultReply == "" {
		c.DefaultReply = "auto"
	}
	m.mu.Lock()
	m.cfg = c
	m.client = &http.Client{Timeout: 10 * time.Second}
	m.mu.Unlock()
}

func (m *Module) snapshot() (Config, *http.Client) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg, m.client
}

func (m *Module) effectiveConfig(ctx context.Context) (Config, *http.Client) {
	base, client := m.snapshot()
	customURL := false
	if raw := module.ModuleConfigFrom(ctx); len(raw) > 0 {
		var c Config
		if err := m.BindConfig(raw, &c); err == nil {
			if c.BackgroundURL != "" && strings.TrimRight(c.BackgroundURL, "/") != strings.TrimRight(base.BackgroundURL, "/") {
				if !safehttp.EgressGuarded() {
					base.BackgroundURL = strings.TrimRight(c.BackgroundURL, "/")
					customURL = true
				}
			}
			if c.OpsToken != "" {
				base.OpsToken = c.OpsToken
			}
			if c.DefaultReply != "" {
				base.DefaultReply = c.DefaultReply
			}
		}
	}
	if customURL {
		base.OpsToken = ""
	} else if base.OpsToken == "" {
		base.OpsToken = os.Getenv("TIDE_BG_OPS_TOKEN")
	}
	return base, client
}

func (m *Module) schedule(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		Schedule string        `json:"schedule"`
		Message  string        `json:"message"`
		Context  string        `json:"context"`
		Reply    string        `json:"reply"`
		Reports  flexjson.Bool `json:"reports"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return tool.Result{Success: false, Error: "invalid params: " + err.Error()}, nil
	}
	if strings.TrimSpace(p.Schedule) == "" || strings.TrimSpace(p.Message) == "" {
		return tool.Result{Success: false, Error: "schedule and message are required"}, nil
	}
	id, _ := tool.IdentityFromContext(ctx)
	sess, app, owner := id.SessionID, id.AppID, id.UserID
	if sess == "" || app == "" {
		return tool.Result{Success: false, Error: "scheduler requires a session context"}, nil
	}

	cfg, client := m.effectiveConfig(ctx)
	reply := p.Reply
	if reply == "" {
		reply = cfg.DefaultReply
	}
	body, _ := json.Marshal(map[string]any{
		"app_id": app, "session_id": sess, "owner": owner,
		"schedule": p.Schedule, "message": p.Message, "context": p.Context, "reply": reply,
		"reports": p.Reports,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BackgroundURL+"/ops/schedules", bytes.NewReader(body))
	if err != nil {
		return tool.Result{Success: false, Error: err.Error()}, nil
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.OpsToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.OpsToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return tool.Result{Success: false, Error: "could not reach the background scheduler: " + err.Error()}, nil
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return tool.Result{Success: false, Error: fmt.Sprintf("scheduler refused (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(rb)))}, nil
	}
	var out map[string]any
	_ = json.Unmarshal(rb, &out)
	next, _ := out["next_run"].(string)

	confirm := "Recurring wake-up scheduled for this session."
	if next != "" {
		confirm = "Recurring wake-up scheduled. Next run: " + next
	}
	return tool.Result{
		Success:  true,
		Data:     confirm,
		Metadata: map[string]any{"schedule": p.Schedule, "next_run": next, "id": out["id"]},
		Display:  &tool.DisplayHint{Type: "text", Title: "Schedule", Summary: p.Schedule},
	}, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (m *Module) opsCall(ctx context.Context, method, path string) ([]byte, int, error) {
	cfg, client := m.effectiveConfig(ctx)
	req, err := http.NewRequestWithContext(ctx, method, cfg.BackgroundURL+"/ops"+path, nil)
	if err != nil {
		return nil, 0, err
	}
	if cfg.OpsToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.OpsToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return rb, resp.StatusCode, nil
}

func (m *Module) sessionSchedules(ctx context.Context) ([]map[string]any, string, error) {
	id, _ := tool.IdentityFromContext(ctx)
	if id.SessionID == "" || id.AppID == "" {
		return nil, "", fmt.Errorf("scheduler requires a session context")
	}
	rb, code, err := m.opsCall(ctx, http.MethodGet, "/schedules?app="+url.QueryEscape(id.AppID))
	if err != nil {
		return nil, "", fmt.Errorf("could not reach the background scheduler: %w", err)
	}
	if code != http.StatusOK {
		return nil, "", fmt.Errorf("scheduler refused (HTTP %d): %s", code, strings.TrimSpace(string(rb)))
	}
	var out struct {
		Schedules []map[string]any `json:"schedules"`
	}
	_ = json.Unmarshal(rb, &out)
	var mine []map[string]any
	for _, sc := range out.Schedules {
		if sid, _ := sc["session_id"].(string); sid == id.SessionID {
			if on, ok := sc["enabled"].(bool); ok && !on {
				continue
			}
			mine = append(mine, map[string]any{"id": sc["id"], "schedule": sc["schedule"], "message": sc["message"], "next_run": sc["next_run"]})
		}
	}
	return mine, id.SessionID, nil
}

func (m *Module) list(ctx context.Context, _ json.RawMessage) (tool.Result, error) {
	mine, _, err := m.sessionSchedules(ctx)
	if err != nil {
		return tool.Result{Success: false, Error: err.Error()}, nil
	}
	if len(mine) == 0 {
		return tool.Result{Success: true, Data: "No recurring wake-up is scheduled in this session."}, nil
	}
	return tool.Result{Success: true, Data: mine}, nil
}

func (m *Module) cancel(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return tool.Result{Success: false, Error: "id is required"}, nil
	}
	mine, _, err := m.sessionSchedules(ctx)
	if err != nil {
		return tool.Result{Success: false, Error: err.Error()}, nil
	}
	found := false
	for _, sc := range mine {
		if id, _ := sc["id"].(string); id == p.ID {
			found = true
		}
	}
	if !found {
		return tool.Result{Success: false, Error: "no active wake-up with this id in this session (see scheduler.list)"}, nil
	}
	rb, code, err := m.opsCall(ctx, http.MethodPost, "/triggers/"+url.PathEscape(p.ID)+"/disable")
	if err != nil {
		return tool.Result{Success: false, Error: "could not reach the background scheduler: " + err.Error()}, nil
	}
	if code != http.StatusOK {
		return tool.Result{Success: false, Error: fmt.Sprintf("scheduler refused (HTTP %d): %s", code, strings.TrimSpace(string(rb)))}, nil
	}
	return tool.Result{Success: true, Data: "Wake-up stopped: it will not fire again."}, nil
}
