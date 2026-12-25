package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func (d *Daemon) v1BaseURL(r *http.Request) string {
	if d.cfg != nil && strings.TrimSpace(d.cfg.Server.PublicBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(d.cfg.Server.PublicBaseURL), "/")
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8000"
	}
	return scheme + "://" + host
}

func (d *Daemon) v1OpenAPI(w http.ResponseWriter, r *http.Request) {
	base := d.v1BaseURL(r)
	spec := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "TideRT Public Client API",
			"version":     "1.0.0",
			"description": "HTTP, JSON and Server-Sent Events interface for Web, Desktop and Terminal clients without an SDK.",
		},
		"servers": []map[string]any{
			{"url": base},
		},
		"security": []map[string]any{
			{"BearerAuth": []string{}},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"BearerAuth": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"description":  "Client user token (eut_...), project secret key (sk_... on servers only with Runtime-User), account key (dk_...), or exchanged JWT.",
					"bearerFormat": "token",
				},
			},
			"parameters": map[string]any{
				"RuntimeUser": map[string]any{
					"name":        v1UserHeader,
					"in":          "header",
					"required":    false,
					"description": "External user identifier when calling from a backend with a project secret key (sk_).",
					"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
				},
				"IdempotencyKey": map[string]any{
					"name":        "Idempotency-Key",
					"in":          "header",
					"required":    false,
					"description": "Idempotency key replaying the original response for 24 hours on retries.",
					"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 255},
				},
				"TraceId": map[string]any{
					"name":        "X-Trace-Id",
					"in":          "header",
					"required":    false,
					"description": "Caller trace identifier echoed on responses and errors.",
					"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 64},
				},
			},
			"schemas": v1OpenAPISchemas(),
		},
		"paths": v1OpenAPIPaths(),
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, spec)
}

func v1OpenAPISchemas() map[string]any {
	obj := func(props map[string]any, req ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			m["required"] = req
		}
		return m
	}
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	boolean := map[string]any{"type": "boolean"}
	return map[string]any{
		"Error": obj(map[string]any{
			"error": obj(map[string]any{
				"code":                str,
				"message":             str,
				"retryable":           boolean,
				"retry_after_seconds": num,
				"trace_id":            str,
				"fields":              map[string]any{"type": "object", "additionalProperties": str},
			}, "code", "message", "retryable", "trace_id"),
		}, "error"),
		"Attachment": obj(map[string]any{
			"hash": str,
			"name": str,
			"mime": str,
			"size": num,
		}, "hash", "mime", "size"),
		"Approval": obj(map[string]any{
			"id":             str,
			"kind":           str,
			"action":         str,
			"tool":           str,
			"server":         str,
			"call_id":        str,
			"params":         map[string]any{"type": "object"},
			"risk":           str,
			"card":           str,
			"reason":         str,
			"guard":          map[string]any{"type": "object"},
			"question":       str,
			"choices":        map[string]any{"type": "array", "items": str},
			"allow_custom":   boolean,
			"response_type":  str,
			"content":        str,
			"steps":          map[string]any{"type": "array"},
			"approve_label":  str,
			"deny_label":     str,
			"recommended":    str,
			"allow_multiple": boolean,
			"min_select":     num,
			"max_select":     num,
			"default":        str,
			"placeholder":    str,
			"multiline":      boolean,
			"accept_files":   boolean,
			"connector":      str,
			"secret_key":     str,
			"help_url":       str,
			"form":           map[string]any{"type": "object"},
			"from":           str,
			"to":             str,
			"from_label":     str,
			"to_label":       str,
			"timeout_ms":     num,
			"created_at":     str,
			"turn_ended":     boolean,
		}, "id", "action"),
		"Conversation": obj(map[string]any{
			"id":                str,
			"agent":             str,
			"title":             str,
			"model":             str,
			"status":            map[string]any{"type": "string", "enum": []string{"idle", "running", "waiting_approval", "completed", "failed"}},
			"last_seq":          num,
			"context_window":    map[string]any{"type": "object"},
			"goal":              str,
			"todos":             map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"pending_approvals": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Approval"}},
			"created_at":        str,
		}, "id", "agent", "status", "pending_approvals"),
		"MessagePart": obj(map[string]any{
			"type":           map[string]any{"type": "string", "enum": []string{"text", "thinking", "tool", "approval", "subagent", "attachment"}},
			"text":           str,
			"id":             str,
			"name":           str,
			"tool":           str,
			"server":         str,
			"status":         str,
			"intent":         str,
			"input":          map[string]any{"type": "object"},
			"output":         str,
			"result":         map[string]any{},
			"diff":           str,
			"files":          map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Attachment"}},
			"error":          str,
			"duration_ms":    num,
			"started_at":     str,
			"ended_at":       str,
			"hash":           str,
			"mime":           str,
			"size":           num,
			"kind":           str,
			"action":         str,
			"params":         map[string]any{"type": "object"},
			"call_id":        str,
			"card":           str,
			"guard":          map[string]any{"type": "object"},
			"reason":         str,
			"question":       str,
			"response_type":  str,
			"content":        str,
			"steps":          map[string]any{"type": "array"},
			"approve_label":  str,
			"deny_label":     str,
			"choices":        map[string]any{"type": "array"},
			"recommended":    map[string]any{},
			"allow_multiple": boolean,
			"allow_custom":   boolean,
			"min_select":     num,
			"max_select":     num,
			"default":        str,
			"placeholder":    str,
			"multiline":      boolean,
			"accept_files":   boolean,
			"connector":      str,
			"secret_key":     str,
			"help_url":       str,
			"form":           map[string]any{"type": "object"},
			"created_at":     str,
			"resolved_at":    str,
			"run":            str,
			"agent":          str,
			"conversation":   str,
			"parent_run":     str,
			"task":           str,
			"current_tool":   str,
			"tool_calls":     num,
			"usage":          map[string]any{"type": "object"},
		}, "type"),
		"Message": obj(map[string]any{
			"id":                str,
			"role":              map[string]any{"type": "string", "enum": []string{"user", "assistant"}},
			"content":           str,
			"created_at":        str,
			"attachments":       map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Attachment"}},
			"parts":             map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/MessagePart"}},
			"seq":               map[string]any{"type": "integer"},
			"client_message_id": str,
			"usage":             map[string]any{"type": "object"},
			"from":              obj(map[string]any{"agent": str, "conversation": str, "kind": str}, "agent"),
		}, "id", "role", "content"),
	}
}

func v1OpenAPIPaths() map[string]map[string]any {
	op := func(summary string) map[string]any {
		return map[string]any{
			"summary": summary,
			"responses": map[string]any{
				"200":     map[string]any{"description": "Success"},
				"default": map[string]any{"description": "Error", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}},
			},
		}
	}
	return map[string]map[string]any{
		"/v1/openapi.json": {"get": op("OpenAPI 3.1 specification")},
		"/v1/llms.txt":     {"get": op("Client integration guide for engineers and coding agents")},
		"/v1/me": {
			"get":   op("Current caller identity, preferences, plan and quota usage"),
			"patch": op("Update caller time zone and locale"),
		},
		"/v1/agents": {
			"get": op("List accessible agents"),
		},
		"/v1/agents/lookup": {
			"get": op("Find an agent by name (case and accent insensitive)"),
		},
		"/v1/agents/{agent}": {
			"get": op("Get agent metadata and dynamic interface manifest (prompts, slash commands, client tools, features)"),
		},
		"/v1/agents/{agent}/icon": {
			"get": op("Get agent icon"),
		},
		"/v1/agents/{agent}/docs": {
			"get": op("List bundled agent documentation pages"),
		},
		"/v1/agents/{agent}/docs/{page}": {
			"get": op("Read one bundled agent documentation page"),
		},
		"/v1/agents/{agent}/llms.txt": {
			"get": op("Dynamic integration guide compiled from this agent's manifest"),
		},
		"/v1/agents/{agent}/invoke": {
			"post": op("Run a stateless one-shot invocation"),
		},
		"/v1/agents/{agent}/functions/{function}": {
			"post": op("Call a deterministic screen function"),
		},
		"/v1/agents/{agent}/skills": {
			"get": op("List user-authored skills for this agent"),
		},
		"/v1/agents/{agent}/skills/{skill}": {
			"get":    op("Read a user-authored skill"),
			"put":    op("Create or replace a user-authored skill"),
			"delete": op("Delete a user-authored skill"),
		},
		"/v1/agents/{agent}/snippets": {
			"get": op("List user-saved prompt snippets"),
		},
		"/v1/agents/{agent}/snippets/{snippet}": {
			"put":    op("Create or update a prompt snippet"),
			"delete": op("Delete a prompt snippet"),
		},
		"/v1/agents/{agent}/connectors": {
			"get": op("List per-user connectors and OAuth status for this agent"),
		},
		"/v1/agents/{agent}/connectors/{connector}/connect": {
			"post": op("Start OAuth authorization or deposit an access token for a user connector"),
		},
		"/v1/agents/{agent}/connectors/{connector}": {
			"delete": op("Disconnect and revoke a user connector"),
		},
		"/v1/conversations": {
			"get":  op("List and search conversations with live status (agent, q, limit, cursor)"),
			"post": op("Open a conversation and optionally send or stream the first turn"),
		},
		"/v1/conversations/{conversation}": {
			"get":    op("Get conversation status, context window, goal, todos and pending approvals"),
			"patch":  op("Rename conversation or change its model"),
			"delete": op("Delete conversation and sub-agent runs"),
		},
		"/v1/conversations/{conversation}/messages": {
			"get":  op("List messages (set include=parts for assembled UI parts without client storage)"),
			"post": op("Send a message with wait or stream=true"),
		},
		"/v1/conversations/{conversation}/events": {
			"get": op("Stream or replay conversation SSE events (since, until=now|settled, agents=all)"),
		},
		"/v1/conversations/{conversation}/approvals/{approval}": {
			"post": op("Approve/deny a tool call or plan, answer a question, optionally switch mode on approval, or return a client_tool output (supports wait and stream=true)"),
		},
		"/v1/conversations/{conversation}/cancel": {
			"post": op("Interrupt the active turn or sub-agent run"),
		},
		"/v1/conversations/{conversation}/agents": {
			"get": op("List sub-agent runs of this conversation"),
		},
		"/v1/conversations/{conversation}/context": {
			"get": op("Read exact context window size, model limit, pressure, compaction point and part-by-part token breakdown"),
		},
		"/v1/conversations/{conversation}/queue": {
			"get": op("List messages waiting in the turn queue"),
		},
		"/v1/conversations/{conversation}/queue/{entry}": {
			"delete": op("Cancel a queued message"),
		},
		"/v1/conversations/{conversation}/compact": {
			"post": op("Trigger context compaction on this conversation"),
		},
		"/v1/conversations/{conversation}/fork": {
			"post": op("Fork a new conversation before a given sequence number"),
		},
		"/v1/conversations/{conversation}/export": {
			"get": op("Export conversation transcript as markdown or json, or its recording as session events (JSON lines) for a replay"),
		},
		"/v1/conversations/{conversation}/tasks": {
			"get": op("List background tasks launched in this conversation"),
		},
		"/v1/conversations/{conversation}/tasks/{task}/cancel": {
			"post": op("Cancel a background task"),
		},
		"/v1/conversations/{conversation}/memory": {
			"get": op("Inspect conversation memory, facts, goal and todos"),
		},
		"/v1/conversations/{conversation}/feedback": {
			"post": op("Record up, down or none rating on a message"),
		},
		"/v1/conversations/{conversation}/pins": {
			"get":  op("List pinned messages in this conversation"),
			"post": op("Pin or unpin a message"),
		},
		"/v1/conversations/{conversation}/voice": {
			"post": op("Open a live voice room for this conversation"),
		},
		"/v1/conversations/{conversation}/files": {
			"get": op("List and search files in the conversation workspace"),
		},
		"/v1/conversations/{conversation}/files/content": {
			"get": op("Read a text file in the conversation workspace"),
			"put": op("Create or update a file in the conversation workspace"),
		},
		"/v1/conversations/{conversation}/files/ops": {
			"post": op("Move or delete a file in the conversation workspace"),
		},
		"/v1/conversations/{conversation}/files/link": {
			"post": op("Mint a short-lived signed download URL for a workspace file"),
		},
		"/v1/conversations/{conversation}/files/diff": {
			"get": op("Inspect pending shadow-workspace file changes or unified diff"),
		},
		"/v1/conversations/{conversation}/files/history": {
			"get": op("List the approved revisions of one workspace file, oldest first; revision is the number revert takes"),
		},
		"/v1/conversations/{conversation}/files/review": {
			"post": op("Approve, reject, commit or revert workspace changes"),
		},
		"/v1/workspace": {
			"get": op("Inspect a local working directory, child folders, and Git branch metadata (allow_workdir only)"),
		},
		"/v1/workspace/git-init": {
			"post": op("Initialize a Git repository in a local working directory (allow_workdir only)"),
		},
		"/v1/workspace/files": {
			"get": op("List and search files in a local working directory before opening a conversation (allow_workdir only)"),
		},
		"/v1/workspace/files/content": {
			"get": op("Read a text file in a local working directory before opening a conversation (allow_workdir only)"),
		},
		"/v1/conversations/{conversation}/replay": {
			"get":    op("Read deterministic replay status"),
			"post":   op("Load deterministic replay"),
			"delete": op("End deterministic replay"),
		},
		"/v1/conversations/{conversation}/replay/history": {
			"post": op("Give a new conversation a recorded conversation's history up to its before-th message"),
		},
		"/v1/events": {
			"get": op("Stream live SSE events across all conversations of the caller"),
		},
		"/v1/files": {
			"post": op("Upload an attachment (raw binary body or multipart/form-data)"),
		},
		"/v1/files/{hash}": {
			"get": op("Download an attachment belonging to a conversation"),
		},
		"/v1/audio/transcriptions": {
			"post": op("Transcribe speech audio to text"),
		},
		"/v1/knowledge": {
			"get": op("List accessible knowledge bases"),
		},
		"/v1/knowledge/{kb}/search": {
			"post": op("Query a knowledge base"),
		},
		"/v1/knowledge/{kb}/documents": {
			"get":  op("List documents in a knowledge base"),
			"post": op("Index an uploaded file_hash or website URL into a knowledge base"),
		},
		"/v1/knowledge/{kb}/documents/{document}": {
			"delete": op("Delete a document from a knowledge base"),
		},
		"/v1/users": {
			"get": op("List project end users (sk_ only)"),
		},
		"/v1/users/{user}": {
			"get":    op("Get project end user (sk_ only)"),
			"put":    op("Create or update project end user and verified claims (sk_ only)"),
			"delete": op("Delete project end user, conversations, skills and tokens (sk_ only)"),
		},
		"/v1/users/{user}/token": {
			"post": op("Mint a scoped client bearer token (eut_) for Web, Desktop or Terminal (sk_ only)"),
		},
		"/v1/users/{user}/sign-out": {
			"post": op("Revoke all active tokens of a project end user at once (sk_ only)"),
		},
		"/v1/users/{user}/launch": {
			"post": op("Create a one-time sign-in launch URL for an allowed web origin (sk_ only)"),
		},
		"/v1/users/{user}/plan": {
			"put": op("Assign a project plan to an end user (sk_ only)"),
		},
		"/v1/users/{user}/usage": {
			"get": op("Read plan counters and limits of an end user (sk_ only)"),
		},
		"/v1/channels/{channel}/links": {
			"get": op("List which user each sender of a channel is (sk_ only)"),
		},
		"/v1/channels/{channel}/links/{sender}": {
			"put":    op("Say which user a sender of a channel is (sk_ only)"),
			"get":    op("Read the user of a sender (sk_ only)"),
			"delete": op("Unlink a sender (sk_ only)"),
		},
		"/v1/channels/{channel}/messages": {
			"post": op("Send a message to a linked person who is not writing (sk_ only)"),
		},
		"/v1/channels/{channel}/turns": {
			"post": op("Have the agent work for a linked person who is not writing, and answer them (sk_ only)"),
		},
		"/v1/channels/{channel}/messages/{message}": {
			"get": op("Read whether a message was sent (sk_ only)"),
		},
		"/v1/channels/{channel}/link-codes": {
			"post": op("Create a code that links whoever sends it on the channel to a user (sk_ only)"),
		},
		"/v1/plans": {
			"get": op("List project plans (sk_ only)"),
		},
		"/v1/plans/{plan}": {
			"put":    op("Create or replace a project plan (sk_ only)"),
			"delete": op("Delete a project plan (sk_ only)"),
		},
	}
}

func (d *Daemon) v1LLMSTxt(w http.ResponseWriter, r *http.Request) {
	base := d.v1BaseURL(r)
	var b strings.Builder
	fmt.Fprintf(&b, "# TideRT Client API (/v1)\n\n")
	fmt.Fprintf(&b, "Base URL: %s\n", base)
	fmt.Fprintf(&b, "OpenAPI 3.1: %s/v1/openapi.json\n\n", base)
	b.WriteString("Connect any Web, Desktop or Terminal interface directly over HTTP, JSON and Server-Sent Events (SSE). No SDK and no client-side message database are required.\n\n")
	b.WriteString("## 1. Authentication\n\n")
	b.WriteString("- Direct client token (`eut_...`) for Web, Desktop and Terminal:\n")
	b.WriteString("  Your backend calls `POST /v1/users/{user_id}/token` once with its secret key (`Authorization: Bearer sk_...`) and optional `{\"claims\":{...},\"ttl\":3600,\"mcp_tokens\":{...}}` (add `\"allow_workdir\":true` only on a single-user local operator daemon when building a local Web or Desktop IDE).\n")
	b.WriteString("  Pass the returned `token` (`eut_...`) to the client. Browser and Desktop WebView requests (`http://localhost:5173`, `tauri://localhost`, `http://tauri.localhost`, `https://tauri.localhost`) check `server.cors_origins` and the project's allowed origins, neither of which includes the Tauri origins by default; Terminal clients send no `Origin` header and work directly.\n")
	b.WriteString("- Server-to-server BFF (`sk_...`):\n")
	b.WriteString("  Keep `sk_...` on your server and add `Runtime-User: <user_id>` on every request.\n")
	b.WriteString("- Identity provider token exchange (RFC 8693):\n")
	b.WriteString("  `POST /oauth/token` trades a user's JWT for a short-lived runtime bearer token (optional `mcp_tokens` form JSON lends tokens to MCP servers in the same call).\n\n")
	b.WriteString("## 2. Five Calls That Drive a Complete Interface\n\n")
	b.WriteString("1. Discover the agent's UI manifest (greeting, quick_prompts, slash_commands, client_tools, attachments, features):\n")
	b.WriteString("   `GET /v1/agents/{agent}` (or `GET /v1/agents/{agent}/llms.txt` for an agent-specific integration sheet).\n")
	b.WriteString("2. Open a conversation and stream the first turn in one request:\n")
	b.WriteString("   `POST /v1/conversations` with `{\"agent\":\"<id>\",\"message\":\"...\",\"context\":{...},\"client\":{\"surface\":\"web\"},\"stream\":true,\"agents\":\"all\"}`.\n")
	b.WriteString("3. Send subsequent messages and stream the turn in one request:\n")
	b.WriteString("   `POST /v1/conversations/{id}/messages` with `{\"message\":\"...\",\"attachments\":[...],\"context\":{...},\"supersede_approvals\":true,\"stream\":true,\"agents\":\"all\"}`.\n")
	b.WriteString("4. Answer an approval card, a question, or a `client_tool` and stream the continuation:\n")
	b.WriteString("   `POST /v1/conversations/{id}/approvals/{approval_id}` with:\n")
	b.WriteString("   - Tool approval: `{\"decision\":\"approve\",\"stream\":true}`, `{\"decision\":\"approve_always\",\"stream\":true}` (allow for the rest of the session), or `{\"decision\":\"deny\",\"reason\":\"...\",\"stream\":true}`\n")
	b.WriteString("   - Agent question (`kind: \"question\"`): `{\"answer\":\"Selected option\",\"stream\":true}`\n")
	b.WriteString("     Several choices (`allow_multiple: true`): `{\"answer\":[\"Paris, France\",\"Lyon\"]}`. A form: `{\"answer\":{\"email\":\"a@b.co\",\"seats\":2}}`. An answer that does not fit its question is refused with `422` and the field at fault.\n")
	b.WriteString("   - Client UI tool (`kind: \"client_tool\"`): `{\"output\":{\"opened\":true},\"stream\":true}`\n")
	b.WriteString("5. Reload or switch conversations without a client database:\n")
	b.WriteString("   `GET /v1/conversations/{id}/messages?include=parts` returns `status`, `last_seq`, `pending_approvals`, `context_window` (including `compacting: true` when compaction is running), per-turn `usage` (`input_tokens`, `output_tokens`, `llm_calls`, `reasoning_tokens`, `cache_read_tokens`) on each `role: \"user\"` message, and every message's ordered `parts` (`thinking`, `tool`, `subagent`, `text`, `approval`, `attachment`). Each `approval` part reports `status` (`pending`, `approved`, `denied`, `answered`), and resolved `question` parts preserve `question` plus `reason` (the user's answer) so interfaces render interactive controls only while `status` is `pending`.\n")
	b.WriteString("   If `status` is `\"running\"`, attach to `GET /v1/conversations/{id}/events?since=<last_seq>&until=settled&agents=all`.\n\n")
	b.WriteString("## 3. SSE Events (`text/event-stream`)\n\n")
	b.WriteString("Each block has `id: <seq>` (omitted on nested sub-agent events), `event: <kind>` and `data: <json>`.\n")
	b.WriteString("- `conversation`: initial state on `stream: true` requests (`id`, `status`, `last_seq`).\n")
	b.WriteString("- `turn.started` / `turn.ended`: turn lifecycle (`status`: `done`, `errored`, `interrupted`).\n")
	b.WriteString("- `thinking.delta`: reasoning chunk (`text`).\n")
	b.WriteString("- `text.delta`: assistant answer chunk (`text`).\n")
	b.WriteString("- `message`: recorded message (`role`, `content`, `reasoning`, `client_message_id`, `attachments`, `from`).\n")
	b.WriteString("- `conversation.updated`: live conversation metadata update such as auto-generated `title` (auto-titling runs asynchronously 1-5s after the first turn's `turn.ended`; either listen on `GET /v1/events` or re-fetch `GET /v1/conversations/{id}` ~2-5s after turn 1 settles while showing a prompt preview immediately at turn start).\n")
	b.WriteString("- `usage.updated`: exact provider step token usage (`input_tokens`, `output_tokens`, `reasoning_tokens`, `cache_read_tokens`, `cache_write_tokens`, `used_tokens`).\n")
	b.WriteString("- `context`: exact post-turn context window measure (`tokens`, `window`, `limit`, `pressure`, `window_known`, `compact_at`, and `breakdown` splitting `total` into `instructions`, `tools`, `summary`, `recalls`, `user`, `last_user`, `assistant`, `tool_calls`, `tool_results`, `media`, `framing`). Pair with `GET /v1/conversations/{id}/context` on click to inspect `breakdown.tool_list` (heaviest tool definitions first).\n")
	b.WriteString("- `tool.call`: `id`, `tool` (clean name), `server`, `intent`, `arguments`.\n")
	b.WriteString("- `tool.progress`: emitted both while the model streams a tool call's JSON arguments (`status: \"streaming\"`, `id`, `tool`, `server`, optional `detail` target path/command, `live_tokens`) and while a running tool streams live output (`status: \"running\"`, `output`, `detail`, `live_tokens`). Upsert tool steps by `id` on the first `tool.progress` or `tool.call` so your UI shows an active working step immediately after any opening `text.delta` without a silent gap while large payloads stream.\n")
	b.WriteString("- `tool.result`: `id`, `tool`, `server`, `status` (`completed` or `errored`), `duration_ms` (exact tool execution time, excluding model JSON streaming), `result` (parsed JSON), `diff` (unified diff on file edits), `error`.\n")
	b.WriteString("- `turn.retry`: automatic provider retry backoff (`attempt`, `max`, `message`, `retry_in_ms`, `code`). Coalesce into one transient banner in place and clear on the next delta, tool event, or turn end.\n")
	b.WriteString("- `mode.changed`: active mode switched (`mode`, `label`).\n")
	b.WriteString("- `widget.updated` / `preview.updated`: declarative UI widget state (`id`, `kind`, `state`) and live preview URL (`id`, `url`, `status`).\n")
	b.WriteString("- `plan.updated`: `goal` or `todo` (`id`, `title`, `status`). Internal `memory.set_goal`, `memory.task_create` and `memory.task_update` calls are omitted from `tool.*` and `parts[]` by default so interfaces render one live task checklist card from `plan.updated` / `todos`.\n")
	b.WriteString("- `approval.requested`: `id`, `kind` (`tool_call`, `question`, `client_tool`, `mode_switch`), `response_type` (`answer`, `approval`, `plan`), `tool`, `call_id`, `params`, `reason`, `card`, `guard`, `question`, `content` (Markdown plan or draft for in-place user review/editing), `steps` (`[{title, detail?}]`), `approve_label`, `deny_label`, `choices`, `recommended`, `allow_multiple`, `allow_custom`, `form`, `from`, `to`, `from_label`, `to_label`, `timeout_ms`. When approving a `response_type: \"plan\"` proposal via `POST .../approvals/{id}`, pass `answer` with any user-edited Markdown and optional `mode` (such as `\"build\"`) to switch mode and start execution in one atomic request.\n")
	b.WriteString("- `approval.resolved`: `id`, `decision` (`approved`, `denied`, `answered`), optional `scope` (`session` on `approve_always`), `reason`.\n")
	b.WriteString("- `queue.updated`: live message queue state (`action`: `queued`, `started`, `cancelled`, `cleared`, plus `id`, `client_message_id`, `message`, `position`, `inject`). Cancel any queued entry mid-turn via `DELETE /v1/conversations/{id}/queue/{id}`.\n")
	b.WriteString("- `agent.started` / `agent.progress` / `agent.ended`: sub-agent runs (`run`, `agent`, `conversation`, `task`, `tool_calls`, `duration_ms`).\n")
	b.WriteString("- `file.changed`: workspace artifact updated (`path`, `action`: `created`, `modified`, `deleted`, `size`).\n")
	b.WriteString("- `context.compacting`: context window compaction started (`cutoff_seq`, `reason`, `strategy`, `used_tokens`).\n")
	b.WriteString("- `context.compacted`: context window compacted (`cutoff_seq`, `used_tokens`, `tokens_freed`).\n")
	b.WriteString("- `error`: `code`, `message`, `retryable`, `retry_after_seconds`.\n\n")
	b.WriteString("## 4. Full Runtime Feature Endpoints\n\n")
	b.WriteString("- Profile, time zone, locale and quota: `GET /v1/me` (includes `allow_workdir: true` when local host directory binding is permitted), `PATCH /v1/me` (`{\"timezone\":\"Europe/Paris\",\"locale\":\"fr\"}`).\n")
	b.WriteString("- Pre-conversation local workspace & Git inspection (`allow_workdir: true` tokens): `GET /v1/workspace?workdir=/abs/path` (child `directories`, `parent`, `home`, `is_project`, and `git` `{is_repo, branch, head, detached, root}`), `POST /v1/workspace/git-init` (`{\"workdir\":\"/abs/path\"}`), `GET /v1/workspace/files?workdir=/abs/path&q=...`, `GET /v1/workspace/files/content?workdir=/abs/path&path=...`.\n")
	b.WriteString("- File attachments: `POST /v1/files?name=doc.pdf` (raw binary or `multipart/form-data`), `GET /v1/files/{hash}?conversation={id}`.\n")
	b.WriteString("- Speech dictation and live voice: `POST /v1/audio/transcriptions`, `POST /v1/conversations/{id}/voice`.\n")
	b.WriteString("- Workspace files, editor and diffs: `GET /v1/conversations/{id}/files?q=...`, `GET|PUT /v1/conversations/{id}/files/content?path=...`, `POST .../files/ops`, `POST .../files/link`, `GET .../files/diff` (`data: [{path, status, validation, additions, deletions, diff}]`; use `entry.path` as card header and clear pending UI when `data` is `[]`), `POST .../files/review` (`{\"action\":\"approve\",\"paths\":[...]}` where omitting `paths` approves all pending edits; `{\"action\":\"reject\",\"paths\":[...]}`, or `{\"action\":\"reject\",\"all\":true}` to reject every pending edit, refused when the workspace is the user's own Git repository; `commit`; or `{\"action\":\"revert\",\"path\":\"...\",\"revision\":1}` with a revision from `GET .../files/history?path=...`).\n")
	b.WriteString("- Conversation controls: `GET /v1/conversations?q=...&limit=50&cursor=...` (each row includes live `status`: `idle` | `running` | `waiting_approval`, plus `next_cursor`), `GET /v1/conversations/{id}/context`, `PATCH /v1/conversations/{id}` (`title`, `model`, `reasoning_effort`), `POST .../cancel`, `POST .../fork` (`{\"before_seq\":24,\"title\":\"...\"}` using `message.seq`), `POST .../compact`, `GET .../export?format=markdown|json|events`, `GET|DELETE .../queue[/{entry}]`, `GET|POST .../tasks[/{task}/cancel]`, `GET .../memory`, `POST .../feedback`, `GET|POST .../pins`.\n")
	b.WriteString("- Dynamic manifest modes, skills and workspace controls: `workdir` (local/admin account sessions or single-user local operator tokens minted with `allow_workdir: true`), `mode` (any mode ID declared in the agent's `app.yaml` under `runtime.modes` and discovered via `interface.modes`), `skill`, and `mid_turn_mode` (`queue`, `inject`, `answer`) on conversation creation and messages.\n")
	b.WriteString("- Stateless calls and screen functions: `POST /v1/agents/{agent}/invoke`, `POST /v1/agents/{agent}/functions/{function}`.\n")
	b.WriteString("- User skills, snippets and OAuth connectors: `/v1/agents/{agent}/skills`, `/v1/agents/{agent}/snippets`, `/v1/agents/{agent}/connectors`.\n")
	b.WriteString("- Knowledge bases: `GET /v1/knowledge`, `POST /v1/knowledge/{kb}/search`, `GET|POST|DELETE /v1/knowledge/{kb}/documents[/{doc}]`.\n")
	b.WriteString("- Account/user live event bus: `GET /v1/events?agent=...&deltas=true`.\n")

	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func (d *Daemon) v1AgentLLMSTxt(w http.ResponseWriter, r *http.Request) {
	appID, ag, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	base := d.v1BaseURL(r)
	iface := d.v1BuildAgentInterface(r.Context(), appID)

	var b strings.Builder
	fmt.Fprintf(&b, "# Integration Guide: %s (`%s`)\n\n", ag.Name, appID)
	if ag.Description != "" {
		fmt.Fprintf(&b, "%s\n\n", ag.Description)
	}
	fmt.Fprintf(&b, "- Base URL: `%s`\n", base)
	fmt.Fprintf(&b, "- Agent ID: `%s`\n", appID)
	fmt.Fprintf(&b, "- Agent Kind: `%s`\n", ag.Kind)
	fmt.Fprintf(&b, "- Full OpenAPI: `%s/v1/openapi.json`\n\n", base)

	if iface != nil {
		b.WriteString("## Agent Manifest & Capabilities\n\n")
		if g, _ := iface["greeting"].(string); g != "" {
			fmt.Fprintf(&b, "- Greeting: %q\n", g)
		}
		if wm, _ := iface["workdir_mode"].(string); wm != "" {
			fmt.Fprintf(&b, "- Workdir mode: `%s`\n", wm)
		}
		if dm, _ := iface["default_mode"].(string); dm != "" {
			fmt.Fprintf(&b, "- Default mode: `%s`\n", dm)
		}
		if modes, ok := iface["modes"].([]map[string]any); ok && len(modes) > 0 {
			rawModes, _ := json.Marshal(modes)
			fmt.Fprintf(&b, "- Modes: `%s`\n", rawModes)
		}
		if models, ok := iface["models"].([]map[string]any); ok && len(models) > 0 {
			rawModels, _ := json.Marshal(models)
			fmt.Fprintf(&b, "- Models: `%s`\n", rawModels)
		}
		if feat, ok := iface["features"].(map[string]any); ok {
			rawFeat, _ := json.Marshal(feat)
			fmt.Fprintf(&b, "- Features: `%s`\n", rawFeat)
		}
		if att, ok := iface["attachments"].(map[string]any); ok {
			rawAtt, _ := json.Marshal(att)
			fmt.Fprintf(&b, "- Attachments: `%s`\n", rawAtt)
		}
		if qp, ok := iface["quick_prompts"].([]map[string]any); ok && len(qp) > 0 {
			rawQP, _ := json.Marshal(qp)
			fmt.Fprintf(&b, "- Quick prompts: `%s`\n", rawQP)
		}
		if sc, ok := iface["slash_commands"].([]map[string]any); ok && len(sc) > 0 {
			rawSC, _ := json.Marshal(sc)
			fmt.Fprintf(&b, "- Slash commands: `%s`\n", rawSC)
		}
		b.WriteString("\n")
		if ct, ok := iface["client_tools"].([]map[string]any); ok && len(ct) > 0 {
			b.WriteString("## Client Tools Your Interface Runs\n\n")
			b.WriteString("When SSE emits `approval.requested` with `kind: \"client_tool\"`, run the matching handler locally and POST the result to `/v1/conversations/{id}/approvals/{approval_id}` with `{\"output\": <result>, \"stream\": true}` (unless `display: true`, which renders immediately without a response):\n\n")
			rawCT, _ := json.MarshalIndent(ct, "", "  ")
			fmt.Fprintf(&b, "```json\n%s\n```\n\n", rawCT)
		}
	}

	b.WriteString("## Minimal Zero-SDK Wiring (Web, Desktop or Terminal)\n\n")
	fmt.Fprintf(&b, "```js\nconst BASE = %q;\nconst AGENT = %q;\n\n", base, appID)
	b.WriteString(`async function readSSE(res, onEvent) {
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    let cut;
    while ((cut = buf.indexOf("\n\n")) >= 0) {
      const frame = buf.slice(0, cut);
      buf = buf.slice(cut + 2);
      const type = /^event: (.+)$/m.exec(frame)?.[1];
      const data = /^data: (.+)$/m.exec(frame)?.[1];
      if (type && data) onEvent(type, JSON.parse(data));
    }
  }
}

async function sendMessage(token, conversationId, text, context = {}, onEvent) {
  const path = conversationId
    ? ` + "`/v1/conversations/${encodeURIComponent(conversationId)}/messages`" + `
    : "/v1/conversations";
  const body = conversationId
    ? { message: text, context, supersede_approvals: true, stream: true, agents: "all" }
    : { agent: AGENT, message: text, context, stream: true, agents: "all" };
  const res = await fetch(BASE + path, {
    method: "POST",
    headers: { Authorization: ` + "`Bearer ${token}`" + `, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw await res.json();
  await readSSE(res, onEvent);
}

async function loadConversation(token, conversationId) {
  const res = await fetch(BASE + ` + "`/v1/conversations/${encodeURIComponent(conversationId)}/messages?include=parts`" + `, {
    headers: { Authorization: ` + "`Bearer ${token}`" + ` },
  });
  if (!res.ok) throw await res.json();
  return res.json();
}
` + "```\n")

	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
