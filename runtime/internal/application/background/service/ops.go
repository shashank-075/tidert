package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/cron"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/processor"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
)

type CreateTriggerRequest struct {
	AppID        string                     `json:"app_id"`
	Provider     string                     `json:"provider"`
	Adapter      string                     `json:"adapter"`
	Schedule     string                     `json:"schedule"`
	Agent        string                     `json:"agent"`
	Message      string                     `json:"message"`
	Session      string                     `json:"session"`
	Reply        string                     `json:"reply"`
	Owner        string                     `json:"owner"`
	Context      string                     `json:"context"`
	Kind         string                     `json:"kind"`
	Reports      bool                       `json:"reports"`
	RefreshToken string                     `json:"refresh_token,omitempty"`
	APIKey       string                     `json:"api_key,omitempty"`
	BoundUserID  string                     `json:"bound_user_id,omitempty"`
	CredentialID string                     `json:"credential_id,omitempty"`
	TestOnly     bool                       `json:"test_only,omitempty"`
	Config       map[string]any             `json:"config,omitempty"`
	Activation   *channels.ActivationConfig `json:"activation,omitempty"`
	Attachments  []channels.AttachmentRef   `json:"attachments"`
}

type OpsConfig struct {
	Token string
	Rearm func(context.Context, CreateTriggerRequest) (store.Trigger, error)
	// Disarm cancels the live adapter goroutine for a trigger and reports
	// whether one was actually cancelled (bool) — false means nothing was armed
	// on this instance. err is for real failures only.
	Disarm func(context.Context, store.Trigger) (bool, error)
}

func opsRoutes(st *store.Store, cfg OpsConfig) http.Handler {
	h := &opsAPI{st: st, rearm: cfg.Rearm, disarm: cfg.Disarm}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /triggers", h.listTriggers)
	mux.HandleFunc("POST /triggers", h.createTrigger)
	mux.HandleFunc("DELETE /triggers", h.purgeApp)
	mux.HandleFunc("POST /triggers/pause", h.pauseApp(true))
	mux.HandleFunc("POST /triggers/resume", h.pauseApp(false))
	mux.HandleFunc("GET /triggers/{id}", h.getTrigger)
	mux.HandleFunc("POST /triggers/{id}/enable", h.enableTrigger(true))
	mux.HandleFunc("POST /triggers/{id}/disable", h.enableTrigger(false))
	mux.HandleFunc("POST /triggers/{id}/fire", h.fireTrigger)
	mux.HandleFunc("POST /triggers/{id}/attachment", h.updateTriggerAttachment)
	mux.HandleFunc("POST /triggers/{id}/message", h.updateTriggerMessage)
	mux.HandleFunc("POST /triggers/{id}/schedule", h.updateTriggerSchedule)
	mux.HandleFunc("GET /jobs", h.listJobs)
	mux.HandleFunc("GET /jobs/{id}", h.getJob)
	mux.HandleFunc("POST /jobs/{id}/replay", h.replayJob)
	mux.HandleFunc("GET /runs", h.listRuns)
	mux.HandleFunc("GET /metrics", h.metrics)
	mux.HandleFunc("GET /dlq", h.deadLetter)
	mux.HandleFunc("GET /alerts", h.alerts)
	mux.HandleFunc("POST /schedules", h.createSchedule)
	mux.HandleFunc("GET /schedules", h.listSchedules)
	return withOpsAuth(cfg.Token, mux)
}

func withOpsAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := "Bearer " + token
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtleConstEq(r.Header.Get("Authorization"), want) {
			next.ServeHTTP(w, r)
			return
		}
		writeOps(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
	})
}

type opsAPI struct {
	st     *store.Store
	rearm  func(context.Context, CreateTriggerRequest) (store.Trigger, error)
	disarm func(context.Context, store.Trigger) (bool, error)
}

var channelOpsAdapters = map[string]bool{
	"discord": true, "telegram": true, "webhook": true, "rss": true, "whatsapp": true,
}

func (a *opsAPI) createTrigger(w http.ResponseWriter, r *http.Request) {
	if a.rearm == nil {
		writeOps(w, http.StatusNotImplemented, map[string]any{"error": "runtime trigger arming is not enabled on this service"})
		return
	}
	var req CreateTriggerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeOps(w, 400, map[string]any{"error": "invalid JSON body"})
		return
	}
	if req.Adapter == "" {
		req.Adapter = "cron"
	}
	if req.AppID == "" || req.Provider == "" {
		writeOps(w, 400, map[string]any{"error": "app_id and provider are required"})
		return
	}
	if req.Message == "" && req.Activation == nil && !channelOpsAdapters[req.Adapter] {
		writeOps(w, 400, map[string]any{"error": "message is required for this adapter"})
		return
	}
	t, err := a.rearm(r.Context(), req)
	if err != nil {
		writeOps(w, 422, map[string]any{"error": err.Error()})
		return
	}
	v := triggerView(t)
	v["armed"] = true
	v["note"] = "live for this process; add to the app YAML to persist across restarts"
	writeOps(w, http.StatusCreated, v)
}

func (a *opsAPI) purgeApp(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	if app == "" {
		app = r.URL.Query().Get("app_id")
	}
	if app == "" {
		writeOps(w, 400, map[string]any{"error": "app (or app_id) query param is required"})
		return
	}
	disarmed := 0
	if a.disarm != nil {
		if trigs, err := a.st.AllTriggers(r.Context(), app, false); err == nil {
			for _, t := range trigs {
				if ok, _ := a.disarm(r.Context(), t); ok {
					disarmed++
				}
			}
		}
	}
	triggers, jobs, runs, err := a.st.PurgeApp(r.Context(), app)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeOps(w, 200, map[string]any{
		"app_id": app, "purged": true,
		"disarmed": disarmed, "triggers": triggers, "jobs": jobs, "runs": runs,
	})
}

func (a *opsAPI) createSchedule(w http.ResponseWriter, r *http.Request) {
	if a.rearm == nil {
		writeOps(w, http.StatusNotImplemented, map[string]any{"error": "runtime scheduling is not enabled on this service"})
		return
	}
	var body struct {
		AppID       string                   `json:"app_id"`
		SessionID   string                   `json:"session_id"`
		Owner       string                   `json:"owner"`
		Schedule    string                   `json:"schedule"`
		Message     string                   `json:"message"`
		Context     string                   `json:"context"`
		Agent       string                   `json:"agent"`
		Reply       string                   `json:"reply"`
		Label       string                   `json:"label"`
		Reports     bool                     `json:"reports"`
		Attachments []channels.AttachmentRef `json:"attachments"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeOps(w, 400, map[string]any{"error": "invalid JSON body"})
		return
	}
	if body.AppID == "" || body.SessionID == "" || body.Schedule == "" || body.Message == "" {
		writeOps(w, 400, map[string]any{"error": "app_id, session_id, schedule and message are required"})
		return
	}
	req := CreateTriggerRequest{
		AppID: body.AppID, Provider: "sched-" + newID(), Adapter: "cron",
		Schedule: body.Schedule, Agent: body.Agent, Message: body.Message,
		Session: body.SessionID, Owner: body.Owner, Context: body.Context,
		Reply: body.Reply, Kind: "schedule", Reports: body.Reports,
		Attachments: body.Attachments, BoundUserID: body.Owner,
	}
	t, err := a.rearm(r.Context(), req)
	if err != nil {
		writeOps(w, 422, map[string]any{"error": err.Error()})
		return
	}
	v := scheduleView(t)
	v["armed"] = true
	writeOps(w, http.StatusCreated, v)
}

func (a *opsAPI) listSchedules(w http.ResponseWriter, r *http.Request) {
	scheds, err := a.st.ListSchedules(r.Context(), r.URL.Query().Get("app"))
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(scheds))
	for _, t := range scheds {
		out = append(out, scheduleView(t))
	}
	writeOps(w, 200, map[string]any{"schedules": out, "count": len(out)})
}

func (a *opsAPI) listTriggers(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	enabledOnly := r.URL.Query().Get("enabled_only") == "true"
	trigs, err := a.st.AllTriggers(r.Context(), app, enabledOnly)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(trigs))
	for _, t := range trigs {
		out = append(out, triggerView(t))
	}
	writeOps(w, 200, map[string]any{"triggers": out, "count": len(out)})
}

func (a *opsAPI) getTrigger(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := a.st.GetTrigger(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "trigger not found"})
		return
	}
	stat, _ := a.st.TriggerStats(r.Context(), id)
	runs, _ := a.st.ListRuns(r.Context(), store.RunFilter{TriggerID: id, Limit: 20})
	v := triggerView(t)
	v["stats"] = stat
	v["recent_runs"] = runViews(runs)
	writeOps(w, 200, v)
}

func (a *opsAPI) enableTrigger(enabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		t, gerr := a.st.GetTrigger(r.Context(), id)
		if gerr != nil {
			writeOps(w, 404, map[string]any{"error": "trigger not found"})
			return
		}

		if enabled {
			// The Enabled column is never consulted at intake time - only
			// actually being registered with the live adapter (cron ticker,
			// webhook route, RSS/telegram/discord poller, connector poller)
			// makes a trigger fire again. Flipping just the DB flag used to
			// return 200 while leaving the trigger dead until the next full
			// service restart, which looked from the dashboard like the
			// "Arm" button silently did nothing. Test-only triggers arm for
			// real too (see ArmTestOnly) - the old 409 here that refused to
			// ever re-enable one by hand is stale, from when they were inert.
			if a.rearm == nil {
				writeOps(w, 501, map[string]any{"error": "rearm not configured"})
				return
			}
			spec, err := unmarshalTriggerSpec(t)
			if err != nil {
				writeOps(w, 500, map[string]any{"error": err.Error()})
				return
			}
			// An explicit enable is authoritative. The rearm path below is shared
			// with redeploy/autosave, which deliberately PRESERVES a paused row
			// (manager.arm keeps Enabled=false and rearmFunc skips arming when it
			// sees the row still disabled) - so without flipping the flag first,
			// enabling a paused trigger is a no-op and the switch stays stuck off.
			// Flip to enabled here so rearm sees a live row and actually arms.
			if ok, serr := a.st.SetTriggerEnabled(r.Context(), id, true); serr != nil {
				writeOps(w, 500, map[string]any{"error": serr.Error()})
				return
			} else if !ok {
				writeOps(w, 404, map[string]any{"error": "trigger not found"})
				return
			}
			req := rearmRequestFromSpec(t, spec)
			if _, err := a.rearm(r.Context(), req); err != nil {
				// Roll the flag back so a failed arm doesn't leave the row
				// reading "enabled" with no live adapter behind it.
				_, _ = a.st.SetTriggerEnabled(r.Context(), id, false)
				writeOps(w, 502, map[string]any{"error": err.Error()})
				return
			}
			writeOps(w, 200, map[string]any{"id": id, "enabled": true})
			return
		}

		ok, err := a.st.SetTriggerEnabled(r.Context(), id, false)
		switch {
		case err != nil:
			writeOps(w, 500, map[string]any{"error": err.Error()})
			return
		case !ok:
			writeOps(w, 404, map[string]any{"error": "trigger not found"})
			return
		}
		disarmed := false
		if a.disarm != nil {
			disarmed, _ = a.disarm(r.Context(), t)
		}
		writeOps(w, 200, map[string]any{"id": id, "enabled": false, "disarmed": disarmed,
			"note": "runtime override; YAML config is re-applied on restart"})
	}
}

func (a *opsAPI) fireTrigger(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := a.st.GetTrigger(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "trigger not found"})
		return
	}
	var req struct {
		Payload map[string]any `json:"payload"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	// A connector trigger's sample event should name the real connector + event
	// it watches (from the trigger row's config), so the manual fire matches a
	// real one. Merge them into the override the sample honors.
	if t.Adapter == "connector" && t.ConfigJSON != "" {
		var cfg map[string]any
		if json.Unmarshal([]byte(t.ConfigJSON), &cfg) == nil {
			if req.Payload == nil {
				req.Payload = map[string]any{}
			}
			if c, ok := cfg["connector"].(string); ok && c != "" {
				if _, set := req.Payload["connector"]; !set {
					req.Payload["connector"] = c
				}
			}
			if tr, ok := cfg["trigger"].(string); ok && tr != "" {
				if _, set := req.Payload["trigger"]; !set {
					req.Payload["trigger"] = tr
				}
			}
		}
	}
	ev, err := adapter.SampleEvent(t.Adapter, t.Provider, time.Now(), req.Payload)
	if err != nil {
		writeOps(w, 400, map[string]any{"error": err.Error()})
		return
	}
	ev.DedupKey = t.ID + ":manual:" + uuid.NewString()
	raw, err := json.Marshal(ev)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	job, created, err := a.st.Enqueue(r.Context(), store.NewJob{
		AppID:     t.AppID,
		TriggerID: t.ID,
		Provider:  t.Provider,
		DedupKey:  ev.DedupKey,
		Payload:   raw,
	})
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeOps(w, 200, map[string]any{
		"id": t.ID, "app_id": t.AppID, "provider": t.Provider, "adapter": t.Adapter,
		"job_id": job.ID, "created": created, "enabled": t.Enabled,
	})
}

// maxAttachmentUploadBody covers a ~5MB file base64-encoded (~6.7MB) plus
// JSON overhead - matches the builder form's soft cap on the same field.
const maxAttachmentUploadBody = 8 << 20

func unmarshalTriggerSpec(t store.Trigger) (processor.TriggerSpec, error) {
	var spec processor.TriggerSpec
	if err := json.Unmarshal([]byte(t.ConfigJSON), &spec); err != nil {
		return spec, fmt.Errorf("corrupt trigger config: %w", err)
	}
	return spec, nil
}

// rearmRequestFromSpec reconstructs the request enableTrigger/
// updateTriggerAttachment/updateTriggerMessage all rearm with - only the one
// field each of them cares about differs between calls, everything else
// (schedule, config, activation, ownership) must round-trip unchanged.
func rearmRequestFromSpec(t store.Trigger, spec processor.TriggerSpec) CreateTriggerRequest {
	return CreateTriggerRequest{
		AppID: spec.AppID, Provider: spec.Provider, Adapter: spec.Adapter,
		Schedule: spec.Schedule, Config: spec.Config,
		Owner:       spec.Activation.Owner,
		Activation:  &spec.Activation,
		BoundUserID: spec.BoundUserID, CredentialID: spec.CredentialID,
		Kind: t.Kind, TestOnly: t.TestOnly,
	}
}

// updateTriggerAttachment replaces (or clears) config.attachment_uploads on
// an already-armed trigger and rearms it in place - the dashboard's live
// counterpart to editing the same field in the builder and republishing.
// Reuses the exact rearm path enableTrigger already takes, so a trigger
// stays live and its next fire immediately picks up the new file.
func (a *opsAPI) updateTriggerAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := a.st.GetTrigger(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "trigger not found"})
		return
	}
	if a.rearm == nil {
		writeOps(w, 501, map[string]any{"error": "rearm not configured"})
		return
	}
	var req struct {
		Attachment *struct {
			Name       string `json:"name"`
			Mime       string `json:"mime"`
			DataBase64 string `json:"data_base64"`
		} `json:"attachment"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAttachmentUploadBody)).Decode(&req); err != nil {
		writeOps(w, 400, map[string]any{"error": "invalid JSON body"})
		return
	}
	spec, err := unmarshalTriggerSpec(t)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if spec.Config == nil {
		spec.Config = map[string]any{}
	}
	if req.Attachment == nil {
		// Manager.arm merges forward any config key the new spec omits
		// entirely (to preserve already-resolved secrets across a partial
		// republish, see TestReArmPreservesResolvedSecrets) - a deleted key
		// would come back from the trigger's last-persisted config instead
		// of actually clearing. An explicit empty list is a real value, not
		// an omission, so it survives the merge - and configAttachments
		// already treats an empty list the same as "no upload" set at all.
		spec.Config["attachment_uploads"] = []any{}
	} else {
		if req.Attachment.DataBase64 == "" {
			writeOps(w, 400, map[string]any{"error": "attachment.data_base64 is required"})
			return
		}
		if _, err := base64.StdEncoding.DecodeString(req.Attachment.DataBase64); err != nil {
			writeOps(w, 400, map[string]any{"error": "attachment.data_base64 is not valid base64"})
			return
		}
		mime := req.Attachment.Mime
		if mime == "" {
			mime = "application/octet-stream"
		}
		spec.Config["attachment_uploads"] = []map[string]any{{
			"name": req.Attachment.Name, "mime": mime, "data_base64": req.Attachment.DataBase64,
		}}
	}
	updated, err := a.rearm(r.Context(), rearmRequestFromSpec(t, spec))
	if err != nil {
		writeOps(w, 502, map[string]any{"error": err.Error()})
		return
	}
	v := triggerView(updated)
	v["armed"] = true
	writeOps(w, 200, v)
}

// updateTriggerMessage replaces activation.message (the template sent to the
// agent on every fire, with {{event.payload...}} variables) on an
// already-armed trigger and rearms it in place - same live-edit pattern as
// updateTriggerAttachment, for the other half of "manage what gets sent on
// the next run" from the dashboard.
func (a *opsAPI) updateTriggerMessage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := a.st.GetTrigger(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "trigger not found"})
		return
	}
	if a.rearm == nil {
		writeOps(w, 501, map[string]any{"error": "rearm not configured"})
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeOps(w, 400, map[string]any{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeOps(w, 400, map[string]any{"error": "message must not be empty"})
		return
	}
	spec, err := unmarshalTriggerSpec(t)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	spec.Activation.Message = req.Message
	updated, err := a.rearm(r.Context(), rearmRequestFromSpec(t, spec))
	if err != nil {
		writeOps(w, 502, map[string]any{"error": err.Error()})
		return
	}
	v := triggerView(updated)
	v["armed"] = true
	writeOps(w, 200, v)
}

// updateTriggerSchedule changes a cron trigger's schedule (and optional IANA
// timezone) live, then rearms it in place — the dashboard's counterpart to the
// builder's schedule form. Per-user by construction: the trigger is the user's,
// so this only ever changes THAT user's schedule.
func (a *opsAPI) updateTriggerSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := a.st.GetTrigger(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "trigger not found"})
		return
	}
	if a.rearm == nil {
		writeOps(w, 501, map[string]any{"error": "rearm not configured"})
		return
	}
	if t.Adapter != "cron" {
		writeOps(w, 400, map[string]any{"error": "schedule can only be set on a cron trigger"})
		return
	}
	var req struct {
		Schedule string `json:"schedule"`
		Timezone string `json:"timezone"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeOps(w, 400, map[string]any{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(req.Schedule) == "" {
		writeOps(w, 400, map[string]any{"error": "schedule must not be empty"})
		return
	}
	spec, err := unmarshalTriggerSpec(t)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	spec.Schedule = req.Schedule
	if spec.Config == nil {
		spec.Config = map[string]any{}
	}
	spec.Config["schedule"] = req.Schedule
	if tz := strings.TrimSpace(req.Timezone); tz != "" {
		spec.Config["timezone"] = tz
	} else {
		delete(spec.Config, "timezone")
	}
	updated, err := a.rearm(r.Context(), rearmRequestFromSpec(t, spec))
	if err != nil {
		writeOps(w, 502, map[string]any{"error": err.Error()})
		return
	}
	v := triggerView(updated)
	v["armed"] = true
	writeOps(w, 200, v)
}

func (a *opsAPI) listJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	appID := q.Get("app_id")
	if appID == "" {
		appID = q.Get("app")
	}
	jobs, err := a.st.ListJobs(r.Context(), store.JobFilter{
		AppID: appID, TriggerID: q.Get("trigger"),
		State: store.JobState(q.Get("state")), Limit: limit, Offset: offset,
	})
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, jobView(j))
	}
	writeOps(w, 200, map[string]any{"jobs": out, "count": len(out)})
}

func (a *opsAPI) getJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	j, err := a.st.Get(r.Context(), id)
	if err != nil {
		writeOps(w, 404, map[string]any{"error": "job not found"})
		return
	}
	runs, _ := a.st.ListRuns(r.Context(), store.RunFilter{JobID: id, Limit: 100})
	v := jobView(j)
	v["runs"] = runViews(runs)
	writeOps(w, 200, v)
}

func (a *opsAPI) replayJob(w http.ResponseWriter, r *http.Request) {
	ok, err := a.st.ReplayJob(r.Context(), r.PathValue("id"))
	switch {
	case err != nil:
		writeOps(w, 500, map[string]any{"error": err.Error()})
	case !ok:
		writeOps(w, 409, map[string]any{"error": "job not found or not in a replayable (done/failed) state"})
	default:
		writeOps(w, 200, map[string]any{"id": r.PathValue("id"), "state": "pending", "replayed": true})
	}
}

func (a *opsAPI) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	appID := q.Get("app_id")
	if appID == "" {
		appID = q.Get("app")
	}
	runs, err := a.st.ListRuns(r.Context(), store.RunFilter{
		AppID: appID, TriggerID: q.Get("trigger"), JobID: q.Get("job"),
		Outcome: q.Get("outcome"), Limit: limit, Offset: offset,
	})
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeOps(w, 200, map[string]any{"runs": runViews(runs), "count": len(runs)})
}

func windowSince(q string) (time.Time, string) {
	d := 24 * time.Hour
	if q != "" {
		// time.ParseDuration has no "d" unit — dashboards naturally send
		// "7d"/"30d", which would otherwise silently fall back to 24h.
		parseable := q
		if n, ok := strings.CutSuffix(q, "d"); ok {
			if days, err := strconv.Atoi(n); err == nil {
				parseable = strconv.Itoa(days*24) + "h"
			}
		}
		if parsed, err := time.ParseDuration(parseable); err == nil && parsed > 0 {
			d = parsed
		}
	}
	if d > 30*24*time.Hour {
		d = 30 * 24 * time.Hour
	}
	return time.Now().UTC().Add(-d), d.String()
}

func (a *opsAPI) metrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	appID := q.Get("app_id")
	if appID == "" {
		appID = q.Get("app")
	}
	since, window := windowSince(q.Get("window"))
	m, err := a.st.MetricsWindow(r.Context(), appID, since)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	m.Window = window
	writeOps(w, 200, m)
}

func (a *opsAPI) deadLetter(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	appID := q.Get("app_id")
	if appID == "" {
		appID = q.Get("app")
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	jobs, err := a.st.DeadLetter(r.Context(), appID, limit)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, jobView(j))
	}
	writeOps(w, 200, map[string]any{"dlq": out, "count": len(out)})
}

func (a *opsAPI) alerts(w http.ResponseWriter, r *http.Request) {
	streak, _ := strconv.Atoi(r.URL.Query().Get("streak"))
	if streak <= 0 {
		streak = defaultAlertStreak
	}
	alerts, err := a.st.TriggerAlerts(r.Context(), streak)
	if err != nil {
		writeOps(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeOps(w, 200, map[string]any{"alerts": alerts, "count": len(alerts), "streak": streak})
}

func triggerView(t store.Trigger) map[string]any {
	v := map[string]any{
		"id": t.ID, "app_id": t.AppID, "provider": t.Provider, "adapter": t.Adapter,
		"enabled": t.Enabled, "test_only": t.TestOnly, "app_paused": t.AppPaused,
		"created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
	}
	if t.BoundUserID != "" {
		v["bound_user_id"] = t.BoundUserID
	}
	if t.CredentialID != "" {
		v["credential_id"] = t.CredentialID
	}
	if t.Cursor != "" {
		v["cursor"] = t.Cursor
	}
	if s := cfgString(t.ConfigJSON, "activation", "owner"); s != "" {
		v["owner"] = s
	}
	if s := cfgString(t.ConfigJSON, "activation", "message"); s != "" {
		v["message"] = s
	}
	if t.Adapter == "cron" {
		if next := cronNextRun(t.ConfigJSON); next != nil {
			v["next_run"] = next
		}
		if s := cfgString(t.ConfigJSON, "schedule"); s != "" {
			v["schedule"] = s
		}
		if tz := cfgString(t.ConfigJSON, "config", "timezone"); tz != "" {
			v["timezone"] = tz
		}
	}
	if cfgHasAttachmentUploads(t.ConfigJSON) {
		v["has_attachment"] = true
	}
	return v
}

func scheduleView(t store.Trigger) map[string]any {
	v := map[string]any{
		"id": t.ID, "app_id": t.AppID, "enabled": t.Enabled,
		"created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
	}
	if s := cfgString(t.ConfigJSON, "schedule"); s != "" {
		v["schedule"] = s
		if next := cronNextRun(t.ConfigJSON); next != nil {
			v["next_run"] = next
		}
	}
	if s := cfgString(t.ConfigJSON, "activation", "session"); s != "" {
		v["session_id"] = s
	}
	if s := cfgString(t.ConfigJSON, "activation", "owner"); s != "" {
		v["owner"] = s
	}
	if s := cfgString(t.ConfigJSON, "activation", "message"); s != "" {
		v["message"] = s
	}
	return v
}

func cfgString(configJSON string, keys ...string) string {
	var m map[string]any
	if configJSON == "" || json.Unmarshal([]byte(configJSON), &m) != nil {
		return ""
	}
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		v, found := mm[k]
		if !found {
			for kk, vv := range mm {
				if strings.EqualFold(kk, k) {
					v, found = vv, true
					break
				}
			}
		}
		if !found {
			return ""
		}
		cur = v
	}
	s, _ := cur.(string)
	return s
}

// cfgHasAttachmentUploads reports whether this trigger has a static
// attachment configured (config.attachment_uploads, see processor.
// configAttachments) - purely a presence check for the dashboard/canvas
// badge, never decodes the actual bytes.
func cfgHasAttachmentUploads(configJSON string) bool {
	var m map[string]any
	if configJSON == "" || json.Unmarshal([]byte(configJSON), &m) != nil {
		return false
	}
	cfg, ok := m["config"].(map[string]any)
	if !ok {
		return false
	}
	list, ok := cfg["attachment_uploads"].([]any)
	return ok && len(list) > 0
}

func newID() string { return uuid.NewString()[:8] }

func jobView(j store.Job) map[string]any {
	v := map[string]any{
		"id": j.ID, "app_id": j.AppID, "trigger_id": j.TriggerID, "provider": j.Provider,
		"state": j.State, "attempts": j.Attempts, "dedup_key": j.DedupKey,
		"created_at": j.CreatedAt, "updated_at": j.UpdatedAt,
	}
	if j.LastError != "" {
		v["last_error"] = j.LastError
	}
	return v
}

func runViews(runs []store.Run) []map[string]any {
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		v := map[string]any{
			"id": r.ID, "job_id": r.JobID, "app_id": r.AppID, "trigger_id": r.TriggerID,
			"provider": r.Provider, "adapter": r.Adapter, "attempt": r.Attempt,
			"outcome": r.Outcome, "duration_ms": r.DurationMs,
			"started_at": r.StartedAt, "ended_at": r.EndedAt,
		}
		if r.SessionID != "" {
			v["session_id"] = r.SessionID
		}
		if r.UserID != "" {
			v["user_id"] = r.UserID
		}
		if r.ReplyChars > 0 {
			v["reply_chars"] = r.ReplyChars
			v["reply_preview"] = r.ReplyPreview
		}
		if r.Error != "" {
			v["error"] = r.Error
		}
		out = append(out, v)
	}
	return out
}

func cronNextRun(configJSON string) *time.Time {
	if configJSON == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(configJSON), &m) != nil {
		return nil
	}
	expr := findSchedule(m)
	if expr == "" {
		return nil
	}
	sched, err := cron.ParseIn(expr, findStringKey(m, "timezone"))
	if err != nil {
		return nil
	}
	next := sched.Next(time.Now())
	if next.IsZero() {
		return nil
	}
	return &next
}

func findStringKey(m map[string]any, key string) string {
	for k, v := range m {
		if strings.EqualFold(k, key) {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
		if sub, ok := v.(map[string]any); ok {
			if s := findStringKey(sub, key); s != "" {
				return s
			}
		}
	}
	return ""
}

func findSchedule(m map[string]any) string {
	for k, v := range m {
		if strings.EqualFold(k, "schedule") {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
		if sub, ok := v.(map[string]any); ok {
			if s := findSchedule(sub); s != "" {
				return s
			}
		}
	}
	return ""
}

func writeOps(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func subtleConstEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var d byte
	for i := 0; i < len(a); i++ {
		d |= a[i] ^ b[i]
	}
	return d == 0
}

func (a *opsAPI) pauseApp(paused bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		app := r.URL.Query().Get("app")
		if app == "" {
			writeOps(w, 400, map[string]any{"error": "app query param is required"})
			return
		}
		trigs, err := a.st.AllTriggers(r.Context(), app, false)
		if err != nil {
			writeOps(w, 500, map[string]any{"error": err.Error()})
			return
		}
		if err := a.st.SetAppPaused(r.Context(), app, paused); err != nil {
			writeOps(w, 500, map[string]any{"error": err.Error()})
			return
		}
		changed := 0
		var failed []string
		for _, t := range trigs {
			if !t.Enabled {
				continue
			}
			if paused {
				if a.disarm != nil {
					if ok, _ := a.disarm(r.Context(), t); ok {
						changed++
					}
				}
				continue
			}
			if a.rearm == nil {
				continue
			}
			spec, err := unmarshalTriggerSpec(t)
			if err != nil {
				failed = append(failed, t.ID)
				continue
			}
			if _, err := a.rearm(r.Context(), rearmRequestFromSpec(t, spec)); err != nil {
				failed = append(failed, t.ID)
				continue
			}
			changed++
		}
		writeOps(w, 200, map[string]any{"app_id": app, "paused": paused, "triggers": changed, "failed": failed})
	}
}
