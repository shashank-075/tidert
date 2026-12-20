package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestSG5_HTTPApprove_SignalsRegistry(t *testing.T) {
	h := newAPIHarnessWithApprovalRegistry(t)
	const sessID = "sess-sg5-http"

	_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
	var created map[string]any
	decodeBody(t, body, &created)
	gotSid, _ := created["session_id"].(string)
	if gotSid == "" {
		t.Fatalf("no session_id in create response: %s", string(body))
	}
	_ = sessID

	const approvalID = "ap-http-1"
	if _, err := h.bus.Append(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventApprovalRequest,
		SessionID: gotSid,
		AppID:     "app-1",
		UserID:    "user-A",
		Approval: &sessionstore.ApprovalPayload{
			ID: approvalID, Kind: "tool_call", Status: "pending",
			ToolName: "shell.bash", RiskLevel: "high",
			Reason: "Shell needs approval",
		},
	}); err != nil {
		t.Fatalf("inject approval: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	var got approval.Resolution
	go func() {
		defer wg.Done()
		got = h.approvalRegistry.Wait(context.Background(), approvalID, 5*time.Second)
	}()

	deadline := time.Now().Add(time.Second)
	for h.approvalRegistry.Pending() == 0 && time.Now().Before(deadline) {
		time.Sleep(1 * time.Millisecond)
	}
	if h.approvalRegistry.Pending() != 1 {
		t.Fatalf("registry Pending = %d, want 1 (waiter not registered ?)",
			h.approvalRegistry.Pending())
	}

	reqBody := fmt.Sprintf(
		`{"session_id":"%s","approval_id":"%s","action":"grant","reason":"user clicked approve"}`,
		gotSid, approvalID)
	code, respBody := h.do(t, "POST", "/api/apps/app-1/approve", "user-A", reqBody)
	if code != http.StatusOK {
		t.Fatalf("approve HTTP code = %d, body=%s", code, string(respBody))
	}

	wg.Wait()
	if got.Result != approval.ResultApproved {
		t.Fatalf("registry Wait result = %v, want ResultApproved", got.Result)
	}
	if got.Reason != "user clicked approve" {
		t.Errorf("reason = %q, want 'user clicked approve' (HTTP body should pass through)",
			got.Reason)
	}

	state, _ := h.bus.State(gotSid)
	state.RLock()
	ap := state.Approvals[approvalID]
	state.RUnlock()
	if ap == nil {
		t.Fatal("approval state vanished")
	}
	if ap.Status != "granted" {
		t.Fatalf("approval state status = %q, want granted", ap.Status)
	}
}

func TestSG5_HTTPDeny_SignalsRegistry(t *testing.T) {
	h := newAPIHarnessWithApprovalRegistry(t)
	_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
	var created map[string]any
	decodeBody(t, body, &created)
	sid := created["session_id"].(string)

	const approvalID = "ap-deny-1"
	h.bus.Append(context.Background(), sessionstore.Event{
		Type: sessionstore.EventApprovalRequest, SessionID: sid,
		AppID: "app-1", UserID: "user-A",
		Approval: &sessionstore.ApprovalPayload{
			ID: approvalID, Status: "pending", ToolName: "shell.bash",
		},
	})

	var got approval.Resolution
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		got = h.approvalRegistry.Wait(context.Background(), approvalID, 5*time.Second)
	}()
	for h.approvalRegistry.Pending() == 0 {
		time.Sleep(1 * time.Millisecond)
	}

	reqBody := fmt.Sprintf(
		`{"session_id":"%s","approval_id":"%s","action":"deny","reason":"too risky"}`,
		sid, approvalID)
	code, _ := h.do(t, "POST", "/api/apps/app-1/approve", "user-A", reqBody)
	if code != http.StatusOK {
		t.Fatalf("HTTP code = %d", code)
	}

	wg.Wait()
	if got.Result != approval.ResultDenied {
		t.Fatalf("result = %v, want ResultDenied", got.Result)
	}
	if got.Reason != "too risky" {
		t.Errorf("reason = %q", got.Reason)
	}
}

func TestSG5_HTTPApprove_PayloadShape(t *testing.T) {
	h := newAPIHarnessWithApprovalRegistry(t)
	_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
	var created map[string]any
	decodeBody(t, body, &created)
	sid := created["session_id"].(string)

	if _, err := h.bus.AppendDurable(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: sid,
		AppID:     "app-1",
		UserID:    "user-A",
		Message: &sessionstore.MessagePayload{
			Role:  "user",
			Parts: []sessionstore.MessagePart{{Text: "Please run the command"}},
		},
	}); err != nil {
		t.Fatalf("inject user message: %v", err)
	}

	h.approvalRegistry.Arm("ap-payload")
	if _, err := h.bus.AppendDurable(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventApprovalRequest,
		SessionID: sid,
		AppID:     "approval-bot",
		UserID:    "e11e6e81e6864de9b654e02d309cc28a",
		Approval: &sessionstore.ApprovalPayload{
			ID:       "ap-payload",
			Kind:     "tool_call",
			Status:   "pending",
			Reason:   "Shell commands need explicit approval before running.",
			AgentID:  "main",
			ToolName: "shell.bash",
			ToolParams: map[string]any{
				"command":     "echo \"hello world\"",
				"description": "Print hello world",
			},
			RiskLevel: "high",
		},
	}); err != nil {
		t.Fatalf("inject: %v", err)
	}

	code, listBody := h.do(t, "GET", "/api/apps/app-1/approvals", "user-A", "")
	if code != http.StatusOK {
		t.Fatalf("GET approvals : %d", code)
	}
	var listResp struct {
		Approvals []map[string]any `json:"approvals"`
	}
	decodeBody(t, listBody, &listResp)
	if len(listResp.Approvals) == 0 {
		t.Fatal("no approvals returned")
	}

	state, _ := h.bus.State(sid)
	state.RLock()
	ap := state.Approvals["ap-payload"]
	state.RUnlock()
	if ap == nil {
		t.Fatal("approval state missing")
	}

	for k, want := range map[string]string{
		"AgentID":   "main",
		"ToolName":  "shell.bash",
		"RiskLevel": "high",
		"Reason":    "Shell commands need explicit approval before running.",
		"Status":    "pending",
	} {
		got := map[string]string{
			"AgentID":   ap.AgentID,
			"ToolName":  ap.ToolName,
			"RiskLevel": ap.RiskLevel,
			"Reason":    ap.Reason,
			"Status":    ap.Status,
		}[k]
		if got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if got, _ := ap.ToolParams["command"].(string); got != "echo \"hello world\"" {
		t.Errorf("ToolParams.command = %q", got)
	}
}

func TestSG5_HTTPApprove_UnknownID_IsRefused(t *testing.T) {
	h := newAPIHarnessWithApprovalRegistry(t)
	_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
	var created map[string]any
	decodeBody(t, body, &created)
	sid := created["session_id"].(string)

	reqBody := fmt.Sprintf(
		`{"session_id":"%s","approval_id":"unknown","action":"grant"}`, sid)
	code, _ := h.do(t, "POST", "/api/apps/app-1/approve", "user-A", reqBody)
	if code != http.StatusNotFound {
		t.Fatalf("HTTP code = %d, want 404: an approval that is not in the session is never resolved", code)
	}
}

type apiHarnessSG5 struct {
	mux              *chi.Mux
	bus              *sessionstore.Bus
	flusher          *sessionstore.DiskFlusher
	approvalRegistry *approval.Registry
}

func (h *apiHarnessSG5) do(t *testing.T, method, path, user, body string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if user != "" {
		req.Header.Set("X-User-ID", user)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func newAPIHarnessWithApprovalRegistry(t *testing.T) *apiHarnessSG5 {
	t.Helper()
	paths := sessionstore.NewPaths(t.TempDir())
	flusher, err := sessionstore.NewDiskFlusher(sessionstore.DiskFlusherConfig{
		Paths:            paths,
		NumShards:        2,
		QueueCapPerShard: 4096,
		BatchMax:         100,
		FlushInterval:    2 * time.Millisecond,
		Fsync:            false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := flusher.Start(); err != nil {
		t.Fatal(err)
	}
	bus, err := sessionstore.NewBus(sessionstore.BusConfig{
		Paths:               paths,
		Flusher:             flusher,
		EvictionInterval:    1 * time.Hour,
		StateIdleEvictAfter: 1 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	rt := newFakeRealtime()
	builder := sessionstore.NewEnvelopeBuilder("inst-sg5", []string{"chat"})
	bridge := NewSocketIOBridge(rt, bus, builder, paths, NullAuth{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	bridge.Start(context.Background())

	registry := approval.NewRegistry()
	d := &Daemon{
		sessionStore:     bus,
		sessionFlusher:   flusher,
		sessionPaths:     paths,
		envelopeBuilder:  builder,
		bridge:           bridge,
		approvalRegistry: registry,
		logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Post("/api/apps/{app_id}/sessions", d.createSession)
		r.Get("/api/apps/{app_id}/approvals", d.listApprovals)
		r.Post("/api/apps/{app_id}/approve", d.resolveApproval)
	})

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		bridge.Stop(ctx)
		bus.Stop(ctx)
		flusher.Stop(ctx)
	})

	return &apiHarnessSG5{mux: r, bus: bus, flusher: flusher, approvalRegistry: registry}
}

func TestApprovals_ADeadRequestIsNotOfferedAgain(t *testing.T) {
	h := newAPIHarnessWithApprovalRegistry(t)
	_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
	var created map[string]any
	decodeBody(t, body, &created)
	sid := created["session_id"].(string)
	h.approvalRegistry.Arm("live")
	// A request no one waits on any more stays answerable for answerableFor (a restart keeps it), not past it.
	at := map[string]int64{"dead": time.Now().Add(-answerableFor - time.Hour).UnixNano(), "live": 0}
	for _, id := range []string{"dead", "live"} {
		if _, err := h.bus.AppendDurable(context.Background(), sessionstore.Event{
			Type: sessionstore.EventApprovalRequest, SessionID: sid, AppID: "app-1", UserID: "user-A", TsUnixNano: at[id],
			Approval: &sessionstore.ApprovalPayload{ID: id, Kind: "tool_call", Status: "pending"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for i := 0; i < 100; i++ {
		_, listBody := h.do(t, "GET", "/api/apps/app-1/approvals", "user-A", "")
		var resp struct {
			Approvals []map[string]any `json:"approvals"`
		}
		decodeBody(t, listBody, &resp)
		ids = ids[:0]
		for _, a := range resp.Approvals {
			ids = append(ids, a["approval_id"].(string))
		}
		if len(ids) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(ids) != 1 || ids[0] != "live" {
		t.Fatalf("only a request someone still waits on is offered: %v", ids)
	}
}
