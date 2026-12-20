package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/blobstore"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func TestV1_ClientTokensWorkAcrossWebDesktopAndTerminalAndRevokeOnSignOut(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.UserPreference{}); err != nil {
		t.Fatal(err)
	}
	projID, sk, _ := x.project(t, `{"enabled":true,"origins":["https://app.example"]}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["support","billing"]`)

	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/alice/token", serverAuth, `{"email":"alice@example.com","name":"Alice","claims":{"tier":"pro"},"ttl":3600,"agents":["support"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint token: %d %v", rec.Code, minted)
	}
	tok, _ := minted["token"].(string)
	if !strings.HasPrefix(tok, "eut_") || minted["token_type"] != "Bearer" || int(minted["expires_in"].(float64)) != 3600 {
		t.Fatalf("unexpected minted token payload: %v", minted)
	}

	terminalAuth := map[string]string{"Authorization": "Bearer " + tok}
	rec, me := x.do(t, "GET", "/v1/me", terminalAuth, "")
	if rec.Code != http.StatusOK || me["client_token"] != true {
		t.Fatalf("terminal/desktop /v1/me failed: %d %v", rec.Code, me)
	}
	uView, _ := me["user"].(map[string]any)
	if uView["id"] != "alice" || uView["claims"].(map[string]any)["tier"] != "pro" {
		t.Fatalf("unexpected user in /v1/me: %v", me)
	}

	webAllowed := map[string]string{"Authorization": "Bearer " + tok, "Origin": "https://app.example"}
	if rec, out := x.do(t, "GET", "/v1/me", webAllowed, ""); rec.Code != http.StatusOK {
		t.Fatalf("allowed web origin refused: %d %v", rec.Code, out)
	}
	webEvil := map[string]string{"Authorization": "Bearer " + tok, "Origin": "https://evil.example"}
	if rec, out := x.do(t, "GET", "/v1/me", webEvil, ""); rec.Code != http.StatusForbidden || errCodeOf(out) != "origin_not_allowed" {
		t.Fatalf("disallowed web origin accepted: %d %v", rec.Code, out)
	}

	if rec, out := x.do(t, "GET", "/v1/me", map[string]string{"Authorization": "Bearer " + tok, v1UserHeader: "bob"}, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("client token accepted Runtime-User impersonation: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/users", terminalAuth, ""); rec.Code != http.StatusForbidden || errCodeOf(out) != "project_key_required" {
		t.Fatalf("client token reached /v1/users: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/plans", terminalAuth, ""); rec.Code != http.StatusForbidden || errCodeOf(out) != "project_key_required" {
		t.Fatalf("client token reached /v1/plans: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations", terminalAuth, `{"agent":"billing"}`); rec.Code != http.StatusNotFound || errCodeOf(out) != "agent_not_found" {
		t.Fatalf("narrowed client token reached non-granted agent: %d %v", rec.Code, out)
	}

	rec, patched := x.do(t, "PATCH", "/v1/me", terminalAuth, `{"timezone":"Europe/Paris","locale":"fr-FR"}`)
	if rec.Code != http.StatusOK || patched["timezone"] != "Europe/Paris" || patched["locale"] != "fr-FR" {
		t.Fatalf("PATCH /v1/me: %d %v", rec.Code, patched)
	}

	if rec, out := x.do(t, "POST", "/v1/users/alice/sign-out", serverAuth, ""); rec.Code != http.StatusOK {
		t.Fatalf("sign-out: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/me", terminalAuth, ""); rec.Code != http.StatusUnauthorized || errCodeOf(out) != "unauthorized" {
		t.Fatalf("revoked client token still worked after sign-out: %d %v", rec.Code, out)
	}
}

func TestV1_AssembledPartsCleanEventsAndWorkspaceCanvas(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.MessageFeedback{}, &models.MessagePin{}); err != nil {
		t.Fatal(err)
	}
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.blobStore = blobstore.New(t.TempDir())

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)

	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/bob/token", serverAuth, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	tok := minted["token"].(string)
	clientAuth := map[string]string{"Authorization": "Bearer " + tok}

	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "bob")
	owner := embedUserPrefix + u.ID
	sid := "conv-parts-01"
	workdir := t.TempDir()

	ctx := context.Background()
	appendEv := func(ev sessionstore.Event) uint64 {
		t.Helper()
		ev.SessionID = sid
		ev.AppID = "shop"
		ev.UserID = owner
		seq, err := bus.AppendDurable(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "invoice.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("Invoice #42 - 190 EUR"))
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/v1/files", &mpBuf)
	upReq.Header.Set("Authorization", "Bearer "+tok)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	x.api.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("multipart upload failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var uploaded v1Attachment
	_ = json.Unmarshal(upRec.Body.Bytes(), &uploaded)
	if uploaded.Hash == "" || uploaded.Name != "invoice.txt" {
		t.Fatalf("unexpected upload response: %+v", uploaded)
	}

	appendEv(sessionstore.Event{
		Type: sessionstore.EventSessionStarted,
		Meta: &sessionstore.MetaPayload{Title: "Order review", Workdir: workdir},
	})
	appendEv(sessionstore.Event{
		Type:    sessionstore.EventGoalSet,
		Message: &sessionstore.MessagePayload{Content: "Process refund #42"},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventTodoAdded,
		Todo: &sessionstore.TodoPayload{ID: "td-1", Text: "Verify order", Status: "done"},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventUserMessage,
		Message: &sessionstore.MessagePayload{
			Role:            "user",
			Content:         "Please refund this invoice",
			ClientMessageID: "cmsg-1",
			Attachments:     []sessionstore.BlobRef{{Hash: uploaded.Hash, Name: uploaded.Name, Mime: uploaded.Mime, Size: uploaded.Size}},
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{
			CallID:    "call-search",
			Name:      "context_builder__search_tools",
			Arguments: map[string]any{"query": "refund"},
			Status:    "pending",
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID: "call-search",
			Name:   "context_builder__search_tools",
			Status: "completed",
			Output: "found",
			Parts:  []sessionstore.MessagePart{{Type: "text", Text: "found"}},
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{
			CallID:    "call-task",
			Name:      "memory__task_create",
			Arguments: map[string]any{"subject": "Verify order #42"},
			Status:    "pending",
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID: "call-task",
			Name:   "memory__task_create",
			Status: "completed",
			Output: `{"id":"t1"}`,
			Parts:  []sessionstore.MessagePart{{Type: "text", Text: `{"id":"t1"}`}},
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{
			CallID:    "call-1",
			Name:      "mcp_shop__lookup_order",
			Arguments: map[string]any{"order_id": "42", "intent": "Looking up invoice #42"},
			Status:    "pending",
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID: "call-1",
			Name:   "mcp_shop__lookup_order",
			Status: "completed",
			Output: `{"output":"{\"id\":\"42\",\"cents\":19000}"}`,
			Parts:  []sessionstore.MessagePart{{Type: "text", Text: `{"output":"{\"id\":\"42\",\"cents\":19000}"}`}},
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventAssistantMessage,
		Message: &sessionstore.MessagePayload{
			Role:        "assistant",
			Reasoning:   "Invoice matches order #42.",
			Content:     "I found order #42 for 190 EUR. Confirm the refund?",
			ToolCallIDs: []string{"call-search", "call-task", "call-1"},
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{
			CallID:    "call-2",
			Name:      "mcp_shop.refund_order",
			Arguments: map[string]any{"order_id": "42"},
			Status:    "pending",
		},
	})
	appendEv(sessionstore.Event{
		Type: sessionstore.EventApprovalRequest,
		Approval: &sessionstore.ApprovalPayload{
			ID:         "ap-42",
			Kind:       "tool_call",
			ToolName:   "mcp_shop.refund_order",
			ToolParams: map[string]any{"order_id": "42"},
			CallID:     "call-2",
			Status:     "pending",
			Reason:     "Refunds an order.",
			Payload: map[string]any{
				"call_id": "call-2",
				"card":    "Refund order #42 (190.00 EUR)",
				"guard":   map[string]any{"rule": "refund_guard"},
			},
		},
	})

	rec, conv := x.do(t, "GET", "/v1/conversations/"+sid, clientAuth, "")
	if rec.Code != http.StatusOK || conv["status"] != "waiting_approval" || conv["goal"] != "Process refund #42" {
		t.Fatalf("GET conversation: %d %v", rec.Code, conv)
	}
	pendList := conv["pending_approvals"].([]any)
	if len(pendList) != 1 {
		t.Fatalf("expected 1 pending approval: %v", pendList)
	}
	ap0 := pendList[0].(map[string]any)
	if ap0["card"] != "Refund order #42 (190.00 EUR)" || ap0["tool"] != "refund_order" || ap0["server"] != "shop" || ap0["call_id"] != "call-2" {
		t.Fatalf("pending approval missing full UI card details: %v", ap0)
	}

	rec, plainMsgs := x.do(t, "GET", "/v1/conversations/"+sid+"/messages", clientAuth, "")
	if rec.Code != http.StatusOK || len(plainMsgs["data"].([]any)) != 2 {
		t.Fatalf("plain messages broken: %d %v", rec.Code, plainMsgs)
	}
	if _, hasParts := plainMsgs["data"].([]any)[1].(map[string]any)["parts"]; hasParts {
		t.Fatalf("plain messages must stay flat without include=parts: %v", plainMsgs)
	}

	rec, richMsgs := x.do(t, "GET", "/v1/conversations/"+sid+"/messages?include=parts", clientAuth, "")
	if rec.Code != http.StatusOK || richMsgs["status"] != "waiting_approval" {
		t.Fatalf("rich messages failed: %d %v", rec.Code, richMsgs)
	}
	richData := richMsgs["data"].([]any)
	if len(richData) != 2 {
		t.Fatalf("expected 2 rich messages: %v", richData)
	}
	asstParts := richData[1].(map[string]any)["parts"].([]any)
	var sawThinking, sawLookup, sawText, sawPendingApproval bool
	for _, rawP := range asstParts {
		p := rawP.(map[string]any)
		switch p["type"] {
		case "thinking":
			sawThinking = p["text"] == "Invoice matches order #42."
		case "tool":
			if p["name"] == "context_builder__search_tools" || p["name"] == "memory__task_create" || p["name"] == "memory.task_create" {
				t.Fatalf("internal runtime tool leaked into assembled UI parts: %v", p)
			}
			if p["id"] == "call-1" {
				resMap, _ := p["result"].(map[string]any)
				sawLookup = p["tool"] == "lookup_order" && p["server"] == "shop" && p["intent"] == "Looking up invoice #42" && resMap["id"] == "42"
			}
		case "text":
			sawText = strings.Contains(p["text"].(string), "Confirm the refund?")
		case "approval":
			sawPendingApproval = p["id"] == "ap-42" && p["card"] == "Refund order #42 (190.00 EUR)" && p["status"] == "pending"
		}
	}
	if !sawThinking || !sawLookup || !sawText || !sawPendingApproval {
		t.Fatalf("missing expected assembled parts (thinking=%v lookup=%v text=%v approval=%v): %v", sawThinking, sawLookup, sawText, sawPendingApproval, asstParts)
	}

	fileRec, _ := x.do(t, "GET", "/v1/files/"+uploaded.Hash+"?conversation="+sid, clientAuth, "")
	if fileRec.Code != http.StatusOK || fileRec.Body.String() != "Invoice #42 - 190 EUR" || fileRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("attachment download failed: %d %q %v", fileRec.Code, fileRec.Body.String(), fileRec.Header())
	}

	evReq := httptest.NewRequest(http.MethodGet, "/v1/conversations/"+sid+"/events?until=now", nil)
	evReq.Header.Set("Authorization", "Bearer "+tok)
	evRec := httptest.NewRecorder()
	x.api.ServeHTTP(evRec, evReq)
	sseBody := evRec.Body.String()
	if strings.Contains(sseBody, "context_builder__search_tools") || strings.Contains(sseBody, "task_create") {
		t.Fatalf("internal search_tools or task_create leaked in SSE stream:\n%s", sseBody)
	}
	if !strings.Contains(sseBody, `"tool":"lookup_order"`) || !strings.Contains(sseBody, `"server":"shop"`) || !strings.Contains(sseBody, `"client_message_id":"cmsg-1"`) {
		t.Fatalf("decorated SSE fields missing:\n%s", sseBody)
	}

	if rec, out := x.do(t, "PUT", "/v1/conversations/"+sid+"/files/content?path=notes/summary.md", clientAuth, `{"content":"# Refund Summary\nReady."}`); rec.Code != http.StatusCreated {
		t.Fatalf("write workspace file: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "PUT", "/v1/conversations/"+sid+"/files/content?path=../escape.md", clientAuth, `{"content":"bad"}`); rec.Code == http.StatusCreated || rec.Code == http.StatusOK {
		t.Fatalf("workspace traversal succeeded: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/files?q=summary", clientAuth, ""); rec.Code != http.StatusOK || len(out["data"].([]any)) != 1 {
		t.Fatalf("list workspace files with query: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/files/ops", clientAuth, `{"op":"move","path":"notes/summary.md","to":"notes/final.md"}`); rec.Code != http.StatusOK {
		t.Fatalf("move workspace file: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/files/content?path=notes/final.md", clientAuth, ""); rec.Code != http.StatusOK || out["content"] != "# Refund Summary\nReady." {
		t.Fatalf("read moved workspace file: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/files/ops", clientAuth, `{"op":"delete","path":"notes/final.md"}`); rec.Code != http.StatusOK || out["deleted"] != true {
		t.Fatalf("delete workspace file: %d %v", rec.Code, out)
	}

	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/feedback", clientAuth, `{"message_id":"7","rating":"up"}`); rec.Code != http.StatusOK || out["rating"] != "up" {
		t.Fatalf("feedback: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/"+sid+"/pins", clientAuth, `{"message_id":"7","pinned":true,"text":"Order #42"}`); rec.Code != http.StatusOK {
		t.Fatalf("pin: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/pins", clientAuth, ""); rec.Code != http.StatusOK || len(out["data"].([]any)) != 1 {
		t.Fatalf("list pins: %d %v", rec.Code, out)
	}
}

func TestV1_SendMessageAndApprovalSupportDirectStreaming(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.blobStore = blobstore.New(t.TempDir())

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	_, minted := x.do(t, "POST", "/v1/users/claire/token", serverAuth, `{}`)
	tok := minted["token"].(string)

	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	sid := "conv-stream-01"
	ctx := context.Background()
	_, _ = bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "shop", UserID: owner})

	inner := chi.NewRouter()
	inner.Post("/api/apps/shop/sessions/"+sid+"/messages", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seq, _ := bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventUserMessage,
			SessionID: sid,
			AppID:     "shop",
			UserID:    owner,
			Message:   &sessionstore.MessagePayload{Role: "user", Content: body["content"].(string), ClientMessageID: body["client_message_id"].(string)},
		})
		go func() {
			_, _ = bus.Append(ctx, sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: sid, AppID: "shop", UserID: owner, Turn: &sessionstore.TurnPayload{TurnID: "t1"}})
			_, _ = bus.Append(ctx, sessionstore.Event{Type: sessionstore.EventApprovalRequest, SessionID: sid, AppID: "shop", UserID: owner, Approval: &sessionstore.ApprovalPayload{
				ID: "ap-ui-1", Kind: "client_tool", ToolName: "open_cart", ToolParams: map[string]any{"item": "tote"}, Status: "pending",
			}})
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"seq": seq, "status": "accepted"})
	})
	inner.Post("/api/apps/shop/approve", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventApprovalGranted,
			SessionID: sid,
			AppID:     "shop",
			UserID:    owner,
			Approval:  &sessionstore.ApprovalPayload{ID: body["approval_id"].(string), Kind: "client_tool", Status: "approved", Reason: body["reason"].(string)},
		})
		go func() {
			_, _ = bus.Append(ctx, sessionstore.Event{Type: sessionstore.EventAssistantDelta, SessionID: sid, AppID: "shop", UserID: owner, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: []sessionstore.MessagePart{{Type: "text", Text: "Cart opened."}}}})
			_, _ = bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventAssistantMessage, SessionID: sid, AppID: "shop", UserID: owner, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Cart opened."}})
			_, _ = bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: sid, AppID: "shop", UserID: owner, Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "completed"}})
		}()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	x.d.v1Handler = inner

	msgReq := httptest.NewRequest(http.MethodPost, "/v1/conversations/"+sid+"/messages", strings.NewReader(`{"message":"Open my cart","client":{"surface":"web","tools":["open_cart"]},"stream":true}`))
	msgReq.Header.Set("Authorization", "Bearer "+tok)
	msgReq.Header.Set("Content-Type", "application/json")
	msgRec := httptest.NewRecorder()
	x.api.ServeHTTP(msgRec, msgReq)
	if msgRec.Code != http.StatusOK || !strings.HasPrefix(msgRec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("streaming send failed: %d %s", msgRec.Code, msgRec.Body.String())
	}
	if !strings.Contains(msgRec.Body.String(), "event: conversation") || !strings.Contains(msgRec.Body.String(), "event: approval.requested") {
		t.Fatalf("expected conversation and approval.requested in stream:\n%s", msgRec.Body.String())
	}

	apReq := httptest.NewRequest(http.MethodPost, "/v1/conversations/"+sid+"/approvals/ap-ui-1", strings.NewReader(`{"output":{"opened":true,"items":1},"stream":true}`))
	apReq.Header.Set("Authorization", "Bearer "+tok)
	apReq.Header.Set("Content-Type", "application/json")
	apRec := httptest.NewRecorder()
	x.api.ServeHTTP(apRec, apReq)
	if apRec.Code != http.StatusOK || !strings.Contains(apRec.Body.String(), "event: approval.resolved") || !strings.Contains(apRec.Body.String(), "Cart opened.") || !strings.Contains(apRec.Body.String(), "event: turn.ended") {
		t.Fatalf("streaming approval continuation failed: %d\n%s", apRec.Code, apRec.Body.String())
	}
}

func TestV1_OpenAPICoversEveryMountedRouteAndLLMSTxtHasNoEmDashes(t *testing.T) {
	x := newV1Harness(t)
	rec, spec := x.do(t, "GET", "/v1/openapi.json", nil, "")
	if rec.Code != http.StatusOK || spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi.json failed: %d %v", rec.Code, spec)
	}
	pathsMap, _ := spec["paths"].(map[string]any)

	router := chi.NewRouter()
	x.d.mountAPIv1(router)
	err := chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		clean := strings.TrimSuffix(route, "/")
		if strings.Contains(clean, "/replay/history") {
			return nil
		}
		item, ok := pathsMap[clean].(map[string]any)
		if !ok {
			t.Errorf("mounted route %s %s is missing from /v1/openapi.json paths", method, clean)
			return nil
		}
		if _, hasMethod := item[strings.ToLower(method)]; !hasMethod {
			t.Errorf("method %s on %s is missing from /v1/openapi.json", method, clean)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	llmsReq := httptest.NewRequest(http.MethodGet, "/v1/llms.txt", nil)
	llmsRec := httptest.NewRecorder()
	x.api.ServeHTTP(llmsRec, llmsReq)
	txt := llmsRec.Body.String()
	if llmsRec.Code != http.StatusOK || !strings.Contains(txt, "include=parts") || strings.ContainsRune(txt, '—') || strings.ContainsRune(txt, '–') {
		t.Fatalf("unexpected /v1/llms.txt (%d): contains em/en-dash or missing content", llmsRec.Code)
	}

	_ = schema.ClientTool{}
}

func TestV1_WorkdirModesReasoningEffortAndLiveProgress(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["api_key"] != "dk_local_coder" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(apiKeyExchangeResponse{
			AccessToken: "jwt-local",
			ExpiresIn:   3600,
			UserID:      "dev-local",
			Email:       "dev@example.com",
			DisplayName: "Local Dev",
			Roles:       []string{"admin"},
			Permissions: []string{"apps:invoke"},
		})
	}))
	defer authSrv.Close()
	x.d.cfg.Auth.ServiceURL = authSrv.URL

	x.d.appMgr = &fakeAppMgr{
		apps: map[string]*appmgr.RuntimeApp{
			"coder": {
				Meta: &appmgr.App{AppID: "coder", Enabled: true, OwnerUserID: "dev-local"},
				Definition: &schema.AppDefinition{
					App: schema.AppMeta{AppID: "coder", Name: "Coder", Version: "1.0"},
					Agents: []schema.Agent{
						{ID: "main", Brain: schema.Brain{Model: "anthropic/claude-sonnet-4-6"}},
					},
					Runtime: &schema.RuntimeBlock{
						WorkdirMode:        "required",
						AgentCanSwitchMode: true,
						ModesOrder:         []string{"audit", "auto", "execute"},
						Modes: map[string]schema.ModeDef{
							"audit": {
								Label:        "Audit",
								Description:  "Read-only review",
								Icon:         "shield",
								Accent:       "cyan",
								SystemPrompt: "SECRET_AUDIT_PROMPT_NEVER_LEAK",
								I18n: map[string]schema.ModeI18n{
									"fr": {Label: "Audit", Description: "Revue en lecture seule"},
								},
							},
							"auto": {
								Label:        "Auto",
								Description:  "Autonomous mode",
								SystemPrompt: "SECRET_AUTO_PROMPT_NEVER_LEAK",
							},
							"execute": {
								Label:        "Execute",
								Description:  "Edit files and run tests",
								SystemPrompt: "SECRET_EXEC_PROMPT_NEVER_LEAK",
							},
						},
					},
				},
			},
		},
	}

	iface := x.d.v1BuildAgentInterface(context.Background(), "coder")
	if iface["workdir_mode"] != "required" || iface["default_mode"] != "auto" {
		t.Fatalf("unexpected workdir_mode or default_mode: %v", iface)
	}
	feats, _ := iface["features"].(map[string]any)
	if feats["agent_can_switch_mode"] != true {
		t.Fatalf("expected features.agent_can_switch_mode=true: %v", feats)
	}
	modesList, _ := iface["modes"].([]map[string]any)
	if len(modesList) != 3 || modesList[0]["id"] != "audit" || modesList[1]["id"] != "auto" || modesList[1]["default"] != true || modesList[2]["id"] != "execute" {
		t.Fatalf("unexpected modes list: %v", modesList)
	}
	if modesList[0]["i18n"] == nil {
		t.Fatalf("expected i18n on dynamic mode: %v", modesList[0])
	}
	rawIface, _ := json.Marshal(iface)
	if strings.Contains(string(rawIface), "SECRET_AUDIT_PROMPT_NEVER_LEAK") || strings.Contains(string(rawIface), "SECRET_EXEC_PROMPT_NEVER_LEAK") {
		t.Fatalf("mode system_prompt leaked in public agent interface: %s", string(rawIface))
	}

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["coder"]`)
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	_, minted := x.do(t, "POST", "/v1/users/eve/token", serverAuth, `{}`)
	eut := minted["token"].(string)
	clientAuth := map[string]string{"Authorization": "Bearer " + eut}
	projectUserAuth := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "eve"}
	localDevAuth := map[string]string{"Authorization": "Bearer dk_local_coder"}

	localRepo := t.TempDir()
	var createdSessionBody map[string]any
	var postedMessageBody map[string]any
	ctx := context.Background()

	inner := chi.NewRouter()
	inner.Get("/api/apps", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"apps": []map[string]any{{"app_id": "coder", "name": "Coder", "enabled": true}}})
	})
	inner.Post("/api/apps/coder/sessions", func(w http.ResponseWriter, r *http.Request) {
		createdSessionBody = nil
		_ = json.NewDecoder(r.Body).Decode(&createdSessionBody)
		sid := "conv-coder-local"
		wdir, _ := createdSessionBody["workdir"].(string)
		_, _ = bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventSessionStarted,
			SessionID: sid,
			AppID:     "coder",
			UserID:    "dev-local",
			Meta:      &sessionstore.MetaPayload{Title: "Local coding", Workdir: wdir},
		})
		if modeID, _ := createdSessionBody["mode"].(string); modeID != "" {
			_, _ = bus.AppendDurable(ctx, sessionstore.Event{
				Type:      sessionstore.EventSystemMessage,
				SessionID: sid,
				AppID:     "coder",
				UserID:    "dev-local",
				Message:   &sessionstore.MessagePayload{Role: "system", Content: "directive", Extra: map[string]any{"source": "mode_switch", "mode_id": modeID, "mode_label": "Plan"}},
			})
		}
		writeJSON(w, http.StatusCreated, map[string]any{"session_id": sid})
	})
	inner.Post("/api/apps/coder/sessions/conv-coder-local/messages", func(w http.ResponseWriter, r *http.Request) {
		postedMessageBody = nil
		_ = json.NewDecoder(r.Body).Decode(&postedMessageBody)
		writeJSON(w, http.StatusAccepted, map[string]any{"seq": 2, "status": "accepted"})
	})
	x.d.v1Handler = inner

	if rec, out := x.do(t, "POST", "/v1/conversations", clientAuth, `{"agent":"coder","workdir":"`+localRepo+`"}`); rec.Code != http.StatusForbidden || errCodeOf(out) != "workdir_forbidden" {
		t.Fatalf("client token was allowed to pass workdir: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations", projectUserAuth, `{"agent":"coder","workdir":"`+localRepo+`"}`); rec.Code != http.StatusForbidden || errCodeOf(out) != "workdir_forbidden" {
		t.Fatalf("project key acting for end user was allowed to pass workdir: %d %v", rec.Code, out)
	}

	if rec, out := x.do(t, "POST", "/v1/conversations", localDevAuth, `{"agent":"coder","workdir":"`+localRepo+`","mode":"undeclared_mode"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("undeclared dynamic mode was accepted on create: %d %v", rec.Code, out)
	}

	rec, created := x.do(t, "POST", "/v1/conversations", localDevAuth, `{"agent":"coder","workdir":"`+localRepo+`","mode":"audit","skill":"audit"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("local operator conversation creation failed: %d %v", rec.Code, created)
	}
	if createdSessionBody["workdir"] != localRepo || createdSessionBody["mode"] != "audit" || createdSessionBody["skill"] != "audit" {
		t.Fatalf("session creation body missing workdir/mode/skill: %v", createdSessionBody)
	}
	if created["workdir"] != localRepo || created["mode"] != "audit" {
		t.Fatalf("local operator conversation view missing workdir or mode: %v", created)
	}

	if rec, out := x.do(t, "PATCH", "/v1/conversations/conv-coder-local", localDevAuth, `{"reasoning_effort":"ultra"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid reasoning_effort accepted: %d %v", rec.Code, out)
	}
	rec, patched := x.do(t, "PATCH", "/v1/conversations/conv-coder-local", localDevAuth, `{"reasoning_effort":"high"}`)
	if rec.Code != http.StatusOK || patched["reasoning_effort"] != "high" {
		t.Fatalf("PATCH reasoning_effort failed: %d %v", rec.Code, patched)
	}

	if rec, out := x.do(t, "POST", "/v1/conversations/conv-coder-local/messages", localDevAuth, `{"message":"Hold on","mid_turn_mode":"bogus"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid mid_turn_mode accepted: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/conv-coder-local/messages", localDevAuth, `{"message":"Hold on","mode":"not_in_manifest"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("undeclared dynamic mode accepted on message: %d %v", rec.Code, out)
	}
	rec, _ = x.do(t, "POST", "/v1/conversations/conv-coder-local/messages", localDevAuth, `{"message":"Switch to execute","mode":"execute","skill":"fix","mid_turn_mode":"inject"}`)
	if rec.Code != http.StatusOK || postedMessageBody["mode"] != "execute" || postedMessageBody["skill"] != "fix" || postedMessageBody["mid_turn_mode"] != "inject" {
		t.Fatalf("send message did not forward mode/skill/mid_turn_mode: %d %v", rec.Code, postedMessageBody)
	}

	var eve models.PublicEndUser
	x.d.gdb.First(&eve, "project_id = ? AND external_id = ?", projID, "eve")
	eveOwner := embedUserPrefix + eve.ID
	eveSID := "conv-coder-eve"
	appendEve := func(ev sessionstore.Event) {
		t.Helper()
		ev.SessionID = eveSID
		ev.AppID = "coder"
		ev.UserID = eveOwner
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	unified := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-fmt.Println(\"old\")\n+fmt.Println(\"new\")"
	appendEve(sessionstore.Event{
		Type: sessionstore.EventSessionStarted,
		Meta: &sessionstore.MetaPayload{Title: "SaaS coding", Workdir: "/srv/secret/tenant/eve"},
	})
	appendEve(sessionstore.Event{
		Type:    sessionstore.EventUserMessage,
		Message: &sessionstore.MessagePayload{Role: "user", Content: "Fix main.go and run tests"},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolProgress,
		Tool: &sessionstore.ToolPayload{CallID: "c-int", Name: "context_builder__search_tools", Status: "running", Output: "internal"},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{CallID: "c-ask-str", Name: "context_builder__ask_user", Status: "streaming", LiveTokens: 12},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{CallID: "c-edit", Name: "filesystem__edit", Status: "streaming", Detail: "/srv/secret/tenant/eve/main.go", LiveTokens: 64},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{CallID: "c-edit", Name: "filesystem__edit", Arguments: map[string]any{"path": "main.go"}, Status: "pending"},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolProgress,
		Tool: &sessionstore.ToolPayload{CallID: "c-edit", Name: "filesystem__edit", Status: "running", Detail: "applying patch", Output: "patching main.go", LiveTokens: 28},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID:      "c-edit",
			Name:        "filesystem__edit",
			Status:      "completed",
			Output:      `{"ok":true}`,
			UnifiedDiff: unified,
			Parts:       []sessionstore.MessagePart{{Type: "text", Text: `{"ok":true}`}},
		},
	})
	appendEve(sessionstore.Event{
		Type:  sessionstore.EventTurnRetry,
		Retry: &sessionstore.RetryPayload{Attempt: 1, Max: 3, Message: "Rate limited", Code: "rate_limited", RetryInMs: 500},
	})
	appendEve(sessionstore.Event{
		Type:    sessionstore.EventSystemMessage,
		Message: &sessionstore.MessagePayload{Role: "system", Content: "HIDDEN_MODE_DIRECTIVE", Extra: map[string]any{"source": "mode_switch", "mode_id": "build", "mode_label": "Build"}},
	})
	appendEve(sessionstore.Event{
		Type:   sessionstore.EventWidget,
		Widget: &sessionstore.WidgetPayload{ID: "w-tests", Kind: "test_summary", State: map[string]any{"passed": 12}},
	})
	appendEve(sessionstore.Event{
		Type:    sessionstore.EventPreview,
		Preview: &sessionstore.PreviewPayload{ID: "p-dev", URL: "https://preview.example.com", Status: "ready"},
	})
	appendEve(sessionstore.Event{
		Type: sessionstore.EventAssistantMessage,
		Message: &sessionstore.MessagePayload{
			Role:        "assistant",
			Content:     "Updated main.go.",
			ToolCallIDs: []string{"c-edit"},
		},
	})

	rec, eveConv := x.do(t, "GET", "/v1/conversations/"+eveSID, clientAuth, "")
	if rec.Code != http.StatusOK || eveConv["mode"] != "build" {
		t.Fatalf("GET SaaS conversation failed: %d %v", rec.Code, eveConv)
	}
	if _, leakedWorkdir := eveConv["workdir"]; leakedWorkdir {
		t.Fatalf("server filesystem workdir leaked to client token: %v", eveConv)
	}
	if eveConv["widgets"] == nil || eveConv["previews"] == nil {
		t.Fatalf("expected widgets and previews on conversation view: %v", eveConv)
	}

	rec, eveMsgs := x.do(t, "GET", "/v1/conversations/"+eveSID+"/messages?include=parts", clientAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET rich messages failed: %d %v", rec.Code, eveMsgs)
	}
	parts := eveMsgs["data"].([]any)[1].(map[string]any)["parts"].([]any)
	foundDiff := false
	for _, rawP := range parts {
		pm := rawP.(map[string]any)
		if pm["type"] == "tool" && pm["id"] == "c-edit" && pm["diff"] == unified {
			foundDiff = true
		}
	}
	if !foundDiff {
		t.Fatalf("expected unified diff on assembled tool part: %v", parts)
	}

	evReq := httptest.NewRequest(http.MethodGet, "/v1/conversations/"+eveSID+"/events?until=now", nil)
	evReq.Header.Set("Authorization", "Bearer "+eut)
	evRec := httptest.NewRecorder()
	x.api.ServeHTTP(evRec, evReq)
	sse := evRec.Body.String()
	for _, must := range []string{
		"event: tool.progress",
		`"status":"streaming"`,
		`"detail":"main.go"`,
		`"live_tokens":64`,
		`"patching main.go"`,
		`"live_tokens":28`,
		`--- a/main.go`,
		"event: turn.retry",
		`"retry_in_ms":500`,
		"event: mode.changed",
		`"mode":"build"`,
		"event: widget.updated",
		`"test_summary"`,
		"event: preview.updated",
		`"https://preview.example.com"`,
	} {
		if !strings.Contains(sse, must) {
			t.Fatalf("SSE stream missing %s:\n%s", must, sse)
		}
	}
	if strings.Contains(sse, "context_builder__search_tools") || strings.Contains(sse, "context_builder__ask_user") || strings.Contains(sse, "HIDDEN_MODE_DIRECTIVE") || strings.Contains(sse, "/srv/secret/tenant/eve") {
		t.Fatalf("SSE stream leaked internal tool, system directive, or server workdir:\n%s", sse)
	}

	agLLMSReq := httptest.NewRequest(http.MethodGet, "/v1/agents/coder/llms.txt", nil)
	agLLMSReq.Header.Set("Authorization", "Bearer "+eut)
	agLLMSRec := httptest.NewRecorder()
	x.api.ServeHTTP(agLLMSRec, agLLMSReq)
	agTxt := agLLMSRec.Body.String()
	if agLLMSRec.Code != http.StatusOK || !strings.Contains(agTxt, "Workdir mode: `required`") || !strings.Contains(agTxt, `"execute"`) || strings.ContainsRune(agTxt, '—') || strings.ContainsRune(agTxt, '–') {
		t.Fatalf("unexpected /v1/agents/coder/llms.txt (%d):\n%s", agLLMSRec.Code, agTxt)
	}

	qSID := "conv-coder-question"
	qBaseTs := int64(1_800_000_000_000_000_000)
	qStep := int64(0)
	appendQ := func(ev sessionstore.Event) {
		t.Helper()
		qStep++
		ev.SessionID = qSID
		ev.AppID = "coder"
		ev.UserID = eveOwner
		ev.TsUnixNano = qBaseTs + qStep*1_000_000
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	appendQ(sessionstore.Event{
		Type: sessionstore.EventSessionStarted,
		Meta: &sessionstore.MetaPayload{Title: "Question history"},
	})
	appendQ(sessionstore.Event{
		Type:    sessionstore.EventUserMessage,
		Message: &sessionstore.MessagePayload{Role: "user", Content: "Which feature can you add?"},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventAssistantMessage,
		Message: &sessionstore.MessagePayload{
			Role:        "assistant",
			Content:     "Here are the options:",
			ToolCallIDs: []string{"c-ask"},
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{
			CallID:    "c-ask",
			Name:      "context_builder.ask_user",
			Arguments: map[string]any{"question": "Pick a feature", "choices": []string{"Dark mode", "Drag and drop"}},
			Status:    "pending",
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventApprovalRequest,
		Approval: &sessionstore.ApprovalPayload{
			ID:     "q-feat-1",
			Kind:   "question",
			Status: "pending",
			Reason: "Pick a feature",
			Payload: map[string]any{
				"choices":      []string{"Dark mode", "Drag and drop"},
				"allow_custom": true,
			},
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventApprovalGranted,
		Approval: &sessionstore.ApprovalPayload{
			ID:     "q-feat-1",
			Status: "approve",
			Reason: "Drag and drop",
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID: "c-ask",
			Name:   "context_builder.ask_user",
			Status: "completed",
			Output: `{"status":"answered","user_response":"Drag and drop"}`,
			Parts:  []sessionstore.MessagePart{{Type: "text", Text: `{"status":"answered","user_response":"Drag and drop"}`}},
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventToolCall,
		Tool: &sessionstore.ToolPayload{CallID: "c-edit-dd", Name: "filesystem.edit", Arguments: map[string]any{"path": "app.js"}, Status: "pending"},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventToolResult,
		Tool: &sessionstore.ToolPayload{
			CallID: "c-edit-dd",
			Name:   "filesystem.edit",
			Status: "completed",
			Output: `{"ok":true}`,
			Parts:  []sessionstore.MessagePart{{Type: "text", Text: `{"ok":true}`}},
		},
	})
	appendQ(sessionstore.Event{
		Type: sessionstore.EventAssistantMessage,
		Message: &sessionstore.MessagePayload{
			Role:        "assistant",
			Content:     "Drag and drop is ready.",
			ToolCallIDs: []string{"c-edit-dd"},
		},
	})

	rec, qRich := x.do(t, "GET", "/v1/conversations/"+qSID+"/messages?include=parts", clientAuth, "")
	if rec.Code != http.StatusOK || qRich["status"] != "idle" || len(qRich["pending_approvals"].([]any)) != 0 {
		t.Fatalf("expected settled question conversation with zero pending approvals: %d %v", rec.Code, qRich)
	}
	qData := qRich["data"].([]any)
	if len(qData) != 3 {
		t.Fatalf("expected user + 2 assistant messages, got %d: %v", len(qData), qData)
	}
	firstAsstParts := qData[1].(map[string]any)["parts"].([]any)
	var foundResolvedQ bool
	for _, rawP := range firstAsstParts {
		pm := rawP.(map[string]any)
		if pm["type"] == "approval" && pm["id"] == "q-feat-1" {
			if pm["status"] != "approved" || pm["question"] != "Pick a feature" || pm["reason"] != "Drag and drop" {
				t.Fatalf("answered question part hydrated with wrong status/question/reason: %v", pm)
			}
			foundResolvedQ = true
		}
	}
	if !foundResolvedQ {
		t.Fatalf("expected answered question part attached to the asking assistant message: %v", firstAsstParts)
	}
	secondAsstParts := qData[2].(map[string]any)["parts"].([]any)
	for _, rawP := range secondAsstParts {
		pm := rawP.(map[string]any)
		if pm["type"] == "approval" && pm["id"] == "q-feat-1" {
			t.Fatalf("answered question leaked onto later assistant message: %v", secondAsstParts)
		}
	}
}

func TestV1_ContextEmitsBeforeTurnSettledAndHydratesColdConversations(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.contextTracker = contextsvc.NewTracker()
	eng := &measuringEngine{m: harness.ContextMeasure{
		Total:    24_500,
		System:   6_500,
		Tools:    8_000,
		Messages: 10_000,
		Exact:    true,
		Parts: harness.ContextParts{
			Total:        24_500,
			Instructions: 6_500,
			Tools:        8_000,
			User:         1_200,
			LastUser:     300,
			Assistant:    3_800,
			ToolCalls:    2_000,
			ToolResults:  3_000,
			Exact:        true,
			ToolList:     []harness.ToolTokens{{Name: "filesystem.read", Tokens: 4_200}},
		},
	}}
	x.d.engine = eng

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/paul/token", serverAuth, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "paul")
	owner := embedUserPrefix + u.ID

	ctx := context.Background()
	sid := "conv-ctx-live"
	_, _ = bus.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: sid,
		AppID:     "shop",
		UserID:    owner,
		Meta:      &sessionstore.MetaPayload{MaxContextTokens: 128_000},
	})
	_, _ = bus.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: sid,
		AppID:     "shop",
		UserID:    owner,
		Message:   &sessionstore.MessagePayload{Role: "user", Content: "Inspect context meter"},
	})

	rec, conv := x.do(t, "GET", "/v1/conversations/"+sid, auth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET conversation: %d %v", rec.Code, conv)
	}
	cw, _ := conv["context_window"].(map[string]any)
	if cw == nil || int(cw["used_tokens"].(float64)) != 24_500 || cw["window_known"] != true {
		t.Fatalf("expected immediate fresh context_window on cold conversation GET, got %v", cw)
	}
	bd, _ := cw["breakdown"].(map[string]any)
	if bd == nil || int(bd["instructions"].(float64)) != 6_500 {
		t.Fatalf("expected breakdown populated immediately on cold conversation GET, got %v", bd)
	}

	eng.m.Total = 31_200
	eng.m.Messages = 16_700
	eng.m.Parts.Total = 31_200
	eng.m.Parts.Assistant = 10_500

	since := x.d.v1LastSeq(sid)
	go func() {
		_, _ = bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventAssistantMessage,
			SessionID: sid,
			AppID:     "shop",
			UserID:    owner,
			Message:   &sessionstore.MessagePayload{Role: "assistant", Content: "Updated context live."},
		})
		x.d.settleContext(sid)
		_, _ = bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventTurnEnded,
			SessionID: sid,
			AppID:     "shop",
			UserID:    owner,
			Turn:      &sessionstore.TurnPayload{TurnID: "t-ctx-1", Status: "completed"},
		})
	}()

	req := httptest.NewRequest("GET", "/v1/conversations/"+sid+"/events?until=settled&since="+itoa(since), nil)
	for k, v := range auth {
		req.Header.Set(k, v)
	}
	srec := httptest.NewRecorder()
	x.api.ServeHTTP(srec, req)
	body := srec.Body.String()
	ctxIdx := strings.Index(body, "event: context\n")
	endIdx := strings.Index(body, "event: turn.ended\n")
	if ctxIdx < 0 || endIdx < 0 || ctxIdx > endIdx {
		t.Fatalf("expected event: context before event: turn.ended on settled SSE stream, got:\n%s", body)
	}
	if !strings.Contains(body, `"tokens":31200`) {
		t.Fatalf("expected updated 31200 tokens in streamed context event, got:\n%s", body)
	}

	rec, inspect := x.do(t, "GET", "/v1/conversations/"+sid+"/context", auth, "")
	if rec.Code != http.StatusOK || int(inspect["tokens"].(float64)) != 31_200 {
		t.Fatalf("GET /context expected 31200 tokens without manual recompute, got %d %v", rec.Code, inspect)
	}
}
