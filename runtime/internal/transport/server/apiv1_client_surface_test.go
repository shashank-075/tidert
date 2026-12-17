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

	"github.com/tidert/tidert/runtime/internal/application/blobstore"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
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
			ToolCallIDs: []string{"call-search", "call-1"},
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
			if p["name"] == "context_builder__search_tools" {
				t.Fatalf("internal context_builder tool leaked into assembled UI parts: %v", p)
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
	if strings.Contains(sseBody, "context_builder__search_tools") {
		t.Fatalf("internal search_tools leaked in SSE stream:\n%s", sseBody)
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
