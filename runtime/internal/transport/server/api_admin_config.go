package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"gopkg.in/yaml.v3"
)

type configSnapshot struct {
	Logging    loggingSnap `json:"logging"`
	Runtime    runtimeSnap `json:"runtime"`
	Workers    workersSnap `json:"workers"`
	Server     serverSnap  `json:"server"`
	ConfigPath string      `json:"config_path,omitempty"`
}

type loggingSnap struct {
	Level  string `json:"level"`
	Format string `json:"format"`
}

type runtimeSnap struct {
	MaxTurns                  int    `json:"max_turns"`
	MaxConsecutiveFailures    int    `json:"max_consecutive_failures"`
	MaxAgentDepth             int    `json:"max_agent_depth"`
	MaxAgentsPerSession       int    `json:"max_agents_per_session"`
	MaxCallAppDepth           int    `json:"max_call_app_depth"`
	Streaming                 bool   `json:"streaming"`
	ToolTimeoutSeconds        int    `json:"tool_timeout_seconds"`
	TurnIdleTimeoutSeconds    int    `json:"turn_idle_timeout_seconds"`
	MaxConcurrentLLMCalls     int    `json:"max_concurrent_llm_calls"`
	MaxConcurrentTurnsGlobal  int    `json:"max_concurrent_turns_global"`
	MaxConcurrentTurnsPerApp  int    `json:"max_concurrent_turns_per_app"`
	MaxConcurrentTurnsPerUser int    `json:"max_concurrent_turns_per_user"`
	TitleProvider             string `json:"title_provider"`
	TitleModel                string `json:"title_model"`
}

type workersSnap struct {
	LLMCount   int    `json:"llm_count"`
	GatewayURL string `json:"gateway_url"`
}

type serverSnap struct {
	Cloud bool `json:"cloud"`
}

type configPatch struct {
	LoggingLevel                     *string `json:"logging_level,omitempty"`
	LoggingFormat                    *string `json:"logging_format,omitempty"`
	RuntimeMaxTurns                  *int    `json:"runtime_max_turns,omitempty"`
	RuntimeMaxConsecutiveFailures    *int    `json:"runtime_max_consecutive_failures,omitempty"`
	RuntimeToolTimeoutSeconds        *int    `json:"runtime_tool_timeout_seconds,omitempty"`
	RuntimeTurnIdleTimeoutSeconds    *int    `json:"runtime_turn_idle_timeout_seconds,omitempty"`
	RuntimeMaxConcurrentLLM          *int    `json:"runtime_max_concurrent_llm_calls,omitempty"`
	RuntimeMaxConcurrentTurnsGlobal  *int    `json:"runtime_max_concurrent_turns_global,omitempty"`
	RuntimeMaxConcurrentTurnsPerApp  *int    `json:"runtime_max_concurrent_turns_per_app,omitempty"`
	RuntimeMaxConcurrentTurnsPerUser *int    `json:"runtime_max_concurrent_turns_per_user,omitempty"`
	RuntimeMaxAgentDepth             *int    `json:"runtime_max_agent_depth,omitempty"`
	RuntimeMaxAgentsPerSession       *int    `json:"runtime_max_agents_per_session,omitempty"`
	RuntimeMaxCallAppDepth           *int    `json:"runtime_max_call_app_depth,omitempty"`
	RuntimeStreaming                 *bool   `json:"runtime_streaming,omitempty"`
	RuntimeTitleProvider             *string `json:"runtime_title_provider,omitempty"`
	RuntimeTitleModel                *string `json:"runtime_title_model,omitempty"`
	WorkersLLMCount                  *int    `json:"workers_llm_count,omitempty"`
	WorkersGatewayURL                *string `json:"workers_gateway_url,omitempty"`
	ServerCloud                      *bool   `json:"server_cloud,omitempty"`
}

func (d *Daemon) requireDaemonAdmin(w http.ResponseWriter, r *http.Request) bool {
	if (d.isolatesAgents() || d.jwtVerifier != nil) && !callerIsAdmin(r.Context()) {
		writeError(w, http.StatusForbidden, "forbidden", "administrator access required")
		return false
	}
	return true
}

func (d *Daemon) getAdminConfig(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	d.cfgMu.RLock()
	snap := configSnapshot{
		Logging: loggingSnap{
			Level:  d.cfg.Logging.Level,
			Format: d.cfg.Logging.Format,
		},
		Runtime: runtimeSnap{
			MaxTurns:                  d.cfg.Runtime.MaxTurns,
			MaxConsecutiveFailures:    d.cfg.Runtime.MaxConsecutiveFailures,
			MaxAgentDepth:             d.cfg.Runtime.MaxAgentDepth,
			MaxAgentsPerSession:       d.cfg.Runtime.MaxAgentsPerSession,
			MaxCallAppDepth:           d.cfg.Runtime.MaxCallAppDepth,
			Streaming:                 d.cfg.Runtime.Streaming,
			ToolTimeoutSeconds:        int(d.cfg.Runtime.ToolTimeout.Seconds()),
			TurnIdleTimeoutSeconds:    int(d.cfg.Runtime.TurnIdleTimeout.Seconds()),
			MaxConcurrentLLMCalls:     d.cfg.Runtime.MaxConcurrentLLMCalls,
			MaxConcurrentTurnsGlobal:  d.cfg.Runtime.MaxConcurrentTurnsGlobal,
			MaxConcurrentTurnsPerApp:  d.cfg.Runtime.MaxConcurrentTurnsPerApp,
			MaxConcurrentTurnsPerUser: d.cfg.Runtime.MaxConcurrentTurnsPerUser,
			TitleProvider:             d.cfg.Runtime.TitleProvider,
			TitleModel:                d.cfg.Runtime.TitleModel,
		},
		Workers: workersSnap{
			LLMCount:   d.cfg.Workers.LLM.Count,
			GatewayURL: d.cfg.Workers.LLM.GatewayURL,
		},
		Server: serverSnap{
			Cloud: d.cfg.Server.Cloud,
		},
		ConfigPath: d.cfgPath,
	}
	d.cfgMu.RUnlock()
	writeJSON(w, http.StatusOK, snap)
}

func (d *Daemon) patchAdminConfig(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	var patch configPatch
	if err := readJSON(r, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	d.cfgMu.Lock()
	if d.isolatesAgents() {
		if patch.ServerCloud != nil && *patch.ServerCloud != d.cfg.Server.Cloud {
			d.cfgMu.Unlock()
			writeError(w, http.StatusForbidden, "forbidden", "server.cloud cannot be modified over HTTP in isolated mode")
			return
		}
		if patch.WorkersGatewayURL != nil && *patch.WorkersGatewayURL != d.cfg.Workers.LLM.GatewayURL {
			d.cfgMu.Unlock()
			writeError(w, http.StatusForbidden, "forbidden", "workers.llm.gateway_url cannot be modified over HTTP in isolated mode")
			return
		}
	}

	if patch.LoggingLevel != nil {
		d.cfg.Logging.Level = *patch.LoggingLevel
	}
	if patch.LoggingFormat != nil {
		d.cfg.Logging.Format = *patch.LoggingFormat
	}
	if patch.RuntimeMaxTurns != nil {
		d.cfg.Runtime.MaxTurns = *patch.RuntimeMaxTurns
	}
	if patch.RuntimeMaxConsecutiveFailures != nil {
		d.cfg.Runtime.MaxConsecutiveFailures = *patch.RuntimeMaxConsecutiveFailures
	}
	if patch.RuntimeToolTimeoutSeconds != nil {
		d.cfg.Runtime.ToolTimeout = time.Duration(*patch.RuntimeToolTimeoutSeconds) * time.Second
	}
	if patch.RuntimeTurnIdleTimeoutSeconds != nil {
		d.cfg.Runtime.TurnIdleTimeout = time.Duration(*patch.RuntimeTurnIdleTimeoutSeconds) * time.Second
	}
	if patch.RuntimeMaxConcurrentLLM != nil {
		d.cfg.Runtime.MaxConcurrentLLMCalls = *patch.RuntimeMaxConcurrentLLM
	}
	if patch.RuntimeMaxConcurrentTurnsGlobal != nil {
		d.cfg.Runtime.MaxConcurrentTurnsGlobal = *patch.RuntimeMaxConcurrentTurnsGlobal
	}
	if patch.RuntimeMaxConcurrentTurnsPerApp != nil {
		d.cfg.Runtime.MaxConcurrentTurnsPerApp = *patch.RuntimeMaxConcurrentTurnsPerApp
	}
	if patch.RuntimeMaxConcurrentTurnsPerUser != nil {
		d.cfg.Runtime.MaxConcurrentTurnsPerUser = *patch.RuntimeMaxConcurrentTurnsPerUser
	}
	if patch.RuntimeMaxAgentDepth != nil {
		d.cfg.Runtime.MaxAgentDepth = *patch.RuntimeMaxAgentDepth
	}
	if patch.RuntimeMaxAgentsPerSession != nil {
		d.cfg.Runtime.MaxAgentsPerSession = *patch.RuntimeMaxAgentsPerSession
	}
	if patch.RuntimeMaxCallAppDepth != nil {
		d.cfg.Runtime.MaxCallAppDepth = *patch.RuntimeMaxCallAppDepth
	}
	if patch.RuntimeStreaming != nil {
		d.cfg.Runtime.Streaming = *patch.RuntimeStreaming
	}
	if patch.RuntimeTitleProvider != nil {
		d.cfg.Runtime.TitleProvider = strings.TrimSpace(*patch.RuntimeTitleProvider)
	}
	if patch.RuntimeTitleModel != nil {
		d.cfg.Runtime.TitleModel = strings.TrimSpace(*patch.RuntimeTitleModel)
	}
	if patch.WorkersLLMCount != nil {
		d.cfg.Workers.LLM.Count = *patch.WorkersLLMCount
	}
	if patch.WorkersGatewayURL != nil {
		d.cfg.Workers.LLM.GatewayURL = *patch.WorkersGatewayURL
	}
	if patch.ServerCloud != nil {
		d.cfg.Server.Cloud = *patch.ServerCloud
	}

	var writeErr error
	if d.cfgPath != "" {
		writeErr = d.writeConfigFile()
	}
	d.cfgMu.Unlock()
	if writeErr != nil {
		writeError(w, http.StatusInternalServerError, "write_failed", "failed to persist configuration")
		return
	}

	d.getAdminConfig(w, r)
}

func (d *Daemon) writeConfigFile() error {
	raw, err := os.ReadFile(d.cfgPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	var doc map[string]any
	if len(raw) > 0 {
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return err
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}

	setNested(doc, "logging", "level", d.cfg.Logging.Level)
	setNested(doc, "logging", "format", d.cfg.Logging.Format)

	setNested(doc, "runtime", "max_turns", d.cfg.Runtime.MaxTurns)
	setNested(doc, "runtime", "max_consecutive_failures", d.cfg.Runtime.MaxConsecutiveFailures)
	setNested(doc, "runtime", "tool_timeout", d.cfg.Runtime.ToolTimeout.String())
	setNested(doc, "runtime", "turn_idle_timeout", d.cfg.Runtime.TurnIdleTimeout.String())
	setNested(doc, "runtime", "max_concurrent_llm_calls", d.cfg.Runtime.MaxConcurrentLLMCalls)
	setNested(doc, "runtime", "max_concurrent_turns_global", d.cfg.Runtime.MaxConcurrentTurnsGlobal)
	setNested(doc, "runtime", "max_concurrent_turns_per_app", d.cfg.Runtime.MaxConcurrentTurnsPerApp)
	setNested(doc, "runtime", "max_concurrent_turns_per_user", d.cfg.Runtime.MaxConcurrentTurnsPerUser)
	setNested(doc, "runtime", "max_agent_depth", d.cfg.Runtime.MaxAgentDepth)
	setNested(doc, "runtime", "max_agents_per_session", d.cfg.Runtime.MaxAgentsPerSession)
	setNested(doc, "runtime", "max_call_app_depth", d.cfg.Runtime.MaxCallAppDepth)
	setNested(doc, "runtime", "streaming", d.cfg.Runtime.Streaming)
	setNested(doc, "runtime", "title_provider", d.cfg.Runtime.TitleProvider)
	setNested(doc, "runtime", "title_model", d.cfg.Runtime.TitleModel)

	setNested(doc, "workers", "llm", map[string]any{
		"count":       d.cfg.Workers.LLM.Count,
		"gateway_url": d.cfg.Workers.LLM.GatewayURL,
	})

	setNested(doc, "server", "cloud", d.cfg.Server.Cloud)

	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.cfgPath), ".config-*.yaml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, d.cfgPath)
}

func setNested(m map[string]any, section, key string, val any) {
	sub, _ := m[section].(map[string]any)
	if sub == nil {
		sub = map[string]any{}
	}
	sub[key] = val
	m[section] = sub
}

func (d *Daemon) restartDaemon(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restarting": true})
	go func() {
		defer safego.Recover("server.restartDaemon")
		time.Sleep(200 * time.Millisecond)
		// Exit 1 signals a failure to the service manager (systemd / Windows Service /
		// Electron child watcher), which triggers an automatic restart per the
		// "Restart: on-failure" / "OnFailure: restart" policy set in svcConfig.
		os.Exit(1)
	}()
}
