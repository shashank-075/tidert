package server

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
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

//go:embed openapi/v1.yaml
var v1OpenAPIYAML []byte

var v1Spec = sync.OnceValue(func() map[string]any {
	var spec map[string]any
	if err := yaml.Unmarshal(v1OpenAPIYAML, &spec); err != nil {
		panic("openapi/v1.yaml: " + err.Error())
	}
	if paths, ok := spec["paths"].(map[string]any); ok {
		for _, raw := range paths {
			ops, _ := raw.(map[string]any)
			shared, _ := ops["parameters"].([]any)
			delete(ops, "parameters")
			for _, op := range ops {
				if m, ok := op.(map[string]any); ok && len(shared) > 0 {
					own, _ := m["parameters"].([]any)
					m["parameters"] = append(append([]any{}, shared...), own...)
				}
			}
		}
	}
	return v1SpecStrings(spec).(map[string]any)
})

func v1SpecStrings(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, sub := range x {
			x[k] = v1SpecStrings(sub)
		}
		return x
	case []any:
		strs := make([]string, 0, len(x))
		for i, sub := range x {
			x[i] = v1SpecStrings(sub)
			if s, ok := x[i].(string); ok {
				strs = append(strs, s)
			}
		}
		if len(x) > 0 && len(strs) == len(x) {
			return strs
		}
		return x
	}
	return v
}

func (d *Daemon) v1OpenAPI(w http.ResponseWriter, r *http.Request) {
	spec := map[string]any{}
	for k, v := range v1Spec() {
		spec[k] = v
	}
	spec["servers"] = []map[string]any{{"url": d.v1BaseURL(r)}}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, spec)
}

func v1OpenAPISchemas() map[string]any {
	components, _ := v1Spec()["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	return schemas
}

func v1OpenAPIPaths() map[string]map[string]any {
	paths, _ := v1Spec()["paths"].(map[string]any)
	out := make(map[string]map[string]any, len(paths))
	for path, ops := range paths {
		if m, ok := ops.(map[string]any); ok {
			out[path] = m
		}
	}
	return out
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
