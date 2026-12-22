---
id: api-agents-and-files
title: Agents, files and workspace
description: Discover agent UI manifests, invoke stateless agents and screen functions, manage user skills, snippets, and connectors, upload files, transcribe audio, edit workspace files, and query knowledge bases.
---

# Agents, files and workspace

Beyond conversational turns, `/v1` exposes the full set of runtime capabilities
needed by rich Web, Desktop, and Terminal applications: agent discovery,
stateless invocations, screen functions, user skills and snippets, per-user
OAuth connectors, binary uploads, speech-to-text, conversation workspaces, diff
reviews, and knowledge bases.

## Agent discovery and UI manifest

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents` | List all agents accessible to the current token (`data`, `next_cursor`). |
| `GET /v1/agents/lookup?name=<name>` | Find an agent by display name (case and accent insensitive). Returns `409 agent_ambiguous` if multiple agents share the name. |
| `GET /v1/agents/{agent}` | Read one agent's metadata, `icon_url`, and dynamic `interface` manifest. |
| `GET /v1/agents/{agent}/icon` | Serve the agent's icon (`image/svg+xml`, `image/png`, etc.) with sandboxed CSP headers. |
| `GET /v1/agents/{agent}/docs` | List documentation pages bundled with the agent (`data: [{id, title, section}]`, `default_page`). |
| `GET /v1/agents/{agent}/docs/{page}` | Read one bundled Markdown documentation page (`{id, title, markdown}`). |
| `GET /v1/agents/{agent}/llms.txt` | Plain-text integration guide compiled dynamically from this agent's `app.yaml`. |

The `interface` object on `GET /v1/agents/{agent}` contains:

- `greeting`: opening prompt text before the first user message.
- `quick_prompts`: `[{ "label": "...", "message": "...", "icon": "..." }]`.
- `slash_commands`: `[{ "command": "/...", "description": "...", "template": "..." }]`.
- `client_tools`: `[{ "name": "...", "description": "...", "display": false, "timeout": 60, "parameters": {...} }]`.
- `attachments`: `{ "enabled": true, "categories": ["image", "document"], "max_file_bytes": 33554432, "max_files": 10 }`.
- `workdir_mode`: `"none"`, `"auto"`, `"fixed"`, or `"required"` (when `"required"`, a local CLI/IDE caller passes `"workdir"` on `POST /v1/conversations`).
- `modes`: dynamic list of modes declared by the agent author in `app.yaml` (`runtime.modes`), ordered by manifest declaration (`[{ "id": "...", "label": "...", "description": "...", "icon": "...", "accent": "...", "i18n": {...}, "default": true }]`, plus `default_mode`; `[]` when the agent declares no modes).
- `models`: `[{ "id": "...", "default": true }]`.
- `features`: `{ "show_work", "thinking", "subagents", "workspace", "user_skills", "voice", "one_shot", "agent_can_switch_mode", "connectors_required" }`.
- `theme`: optional theme dictionary declared in `app.yaml`.

## Stateless one-shot invocation (`POST /v1/agents/{agent}/invoke`)

Invoke an agent configured with `runtime.mode: one_shot` without creating a
persistent conversation:

```bash
curl https://agents.example.com/v1/agents/classifier/invoke \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"input":"Invoice #42 for 190 EUR","timeout_seconds":30}'
```

```json
{
  "agent": "classifier",
  "output": { "category": "billing", "priority": "normal" },
  "duration_ms": 412
}
```

If the agent is configured for multi-turn chat rather than `one_shot`, the
endpoint returns `422 not_one_shot`.

## Deterministic screen functions (`POST /v1/agents/{agent}/functions/{function}`)

Call an app function marked `screen: true` directly from a UI view (to load a
table, compute a summary, or submit a form) under the end user's verified
identity and claims (`ctx.user.external_id`, `ctx.user.claims`):

```bash
curl https://agents.example.com/v1/agents/my-shop-42be/functions/list_recent_orders \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"limit":10}'
```

```json
{
  "output": [
    { "id": "ord_1043", "item": "Canvas tote", "total_eur": 18.9 }
  ]
}
```

## User skills and prompt snippets

When an agent enables [user skills](../reference/runtime/user-skills.md)
(`dev.allow_user_skills: true`), each end user can maintain personal procedures
that the agent loads automatically when relevant:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/skills` | List the current user's skills for this agent. |
| `GET /v1/agents/{agent}/skills/{skill}` | Read one skill (`name`, `description`, `instructions`). |
| `PUT /v1/agents/{agent}/skills/{skill}` | Create or update a user skill (`{"description": "...", "instructions": "..."}`). |
| `DELETE /v1/agents/{agent}/skills/{skill}` | Delete a user skill. |

Users can also save reusable prompt snippets for the composer:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/snippets` | List saved snippets for this user and agent. |
| `PUT /v1/agents/{agent}/snippets/{snippet}` | Create or update a snippet (`{"title": "...", "body": "...", "emoji": "...", "tags": [...]}`). |
| `DELETE /v1/agents/{agent}/snippets/{snippet}` | Delete a snippet. |

## User connectors

When an agent uses per-user MCP credentials (Gmail, Google Calendar, Slack,
GitHub, or your own OAuth / host-token MCP server), your interface can inspect
and connect accounts per user:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/connectors` | List per-user connectors required by this agent (`id`, `kind`, `provider`, `mode`: `oauth2` or `token_deposit`, `required`, `status`: `connected` or `disconnected`). |
| `POST /v1/agents/{agent}/connectors/{connector}/connect` | Start an OAuth 2.0 flow (returns `{"id", "status": "pending", "authorize_url", "state", "expires_in": 600}`) or deposit a direct token (`{"access_token": "...", "refresh_token": "...", "expires_in": 3600}`). |
| `DELETE /v1/agents/{agent}/connectors/{connector}` | Revoke and remove the user's stored credentials for this connector. |

For products that already hold the user's upstream token on their backend, you
can also deposit `mcp_tokens` in one round trip inside
[`POST /v1/users/{id}/token`](./api-users.md#client-tokens-post-v1usersidtoken)
or `/oauth/token`.

## File uploads and attachment downloads

Upload files up to 32 MB once and reference their SHA-256 `hash` in
`attachments` when creating a conversation or sending a message.

Only the caller that uploaded a file may attach it or index it, for 24 hours
after the upload; a file your project's server key uploads may be used by that
key for any of your users, but not by a token an end user holds. Knowing a
file's hash is not enough. After 24 hours, or after the runtime restarts,
upload the file again: the same content keeps the same hash and is stored once.

`POST /v1/files` accepts both `multipart/form-data` (standard browser
`FormData` with a `file` field) and raw binary bodies (convenient from CLIs and
servers with `?name=`):

```bash
# Multipart upload (Web / Desktop FormData)
curl https://agents.example.com/v1/files \
  -H "Authorization: Bearer $TOKEN" \
  -F "file=@rider.pdf"

# Raw binary upload (Terminal / Server)
curl "https://agents.example.com/v1/files?name=rider.pdf" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/pdf" \
  --data-binary @rider.pdf
```

```json
{
  "hash": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
  "name": "rider.pdf",
  "mime": "application/pdf",
  "size": 148290
}
```

Download a file of one of the user's conversations, whether the user attached it or a
tool gave it to them:

```
GET /v1/files/{hash}?conversation={conversation_id}
```

The runtime verifies that the caller owns `{conversation_id}` and that `{hash}`
belongs to that conversation before serving the bytes with
`Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`.

## Audio transcription (`POST /v1/audio/transcriptions`)

Turn recorded voice dictation (up to 25 MB) into text for the composer using
either `multipart/form-data` (`file` or `audio` field, optional `language` and
`agent`) or raw audio bytes (`?name=clip.webm&language=fr`):

```bash
curl https://agents.example.com/v1/audio/transcriptions \
  -H "Authorization: Bearer $TOKEN" \
  -F "file=@note.webm" \
  -F "language=fr"
```

```json
{
  "text": "Decale l'ouverture des portes a 21h00",
  "language": "fr"
}
```

## Pre-conversation local workspace and Git initialization

On a single-user local daemon (`server.profile: local`), a client holding an
`eut_` token minted with `"allow_workdir": true` (or a local admin account key)
can browse folders, inspect Git branch metadata, initialize Git on an
unversioned project folder, and power `@file` autocomplete on an empty chat
before any conversation is created:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/workspace?workdir=<abs_path>` | Inspect `<abs_path>` (defaults to the user's home directory when omitted): returns `workdir`, `name`, `parent`, `home`, `is_project`, `directories: [{name, path, is_git_repo, is_project}]`, and optional `git: {is_repo, branch, head, detached, root}`. |
| `POST /v1/workspace/git-init` | Initialize a Git repository and workspace diff baseline in `{"workdir": "/abs/path"}`. Returns `201 Created` (`initialized: true`, `git`) when newly initialized, or `200 OK` (`initialized: false`, `git`) if already inside a Git repository. |
| `GET /v1/workspace/files?workdir=<abs_path>&q=<filter>` | List and search regular files in `<abs_path>` (`workdir`, `data: [{path, size, type, modified_at}]`, `files`, `truncated`, optional `git`). |
| `GET /v1/workspace/files/content?workdir=<abs_path>&path=<rel>` | Read a UTF-8 text file up to 200 KB (`workdir`, `path`, `size`, `type`, `content`). |

Hidden directories (`~/.ssh`, `~/.config`, `.git`) and symlinks resolving
through hidden directories are always refused with `403 workdir_forbidden`.

```bash
curl -X POST http://127.0.0.1:8000/v1/workspace/git-init \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"workdir":"/Users/ada/projects/new-service"}'
```

```json
{
  "workdir": "/Users/ada/projects/new-service",
  "initialized": true,
  "git": {
    "is_repo": true,
    "branch": "main",
    "root": "/Users/ada/projects/new-service"
  }
}
```

## Conversation workspace and diff review

Agents running with a workspace (`runtime.workdir_mode` other than `none`) can
create, edit, and organize files while emitting live `file.changed` SSE events.
Clients can render a full file tree, editor pane, download button, and diff
review workflow:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/conversations/{id}/files` | List workspace files (`?q=` filters by relative path; returns `data: [{path, size, type, modified_at}]` and `truncated`). |
| `GET /v1/conversations/{id}/files/content?path=<rel>` | Read a UTF-8 text file up to 200 KB (`{path, size, type, content}`). Binary or larger files return `415` / `413`; request a download link instead. |
| `PUT /v1/conversations/{id}/files/content?path=<rel>` | Create or overwrite a workspace file up to 200 KB (send JSON `{"content": "..."}` or raw bytes). Emits `file.changed`. |
| `POST /v1/conversations/{id}/files/ops` | Move (`{"op": "move", "path": "a.txt", "to": "dir/b.txt"}`) or delete (`{"op": "delete", "path": "a.txt"}`) a workspace file. |
| `POST /v1/conversations/{id}/files/link` | Issue a short-lived signed download URL (`{"path": "report.pdf"}` -> `{"url": "/s/files/...", "expires_in": 300}`) suitable for `<a href>` or binary downloads. |
| `GET /v1/conversations/{id}/files/diff` | Inspect pending workspace changes (`?path=<rel>` for one file's unified diff, or omit `path` for `data: [{path, status, validation, additions, deletions, diff}]`, `files`, and combined `diff`). |
| `POST /v1/conversations/{id}/files/review` | Review agent file edits: `{"action": "approve" \| "reject" \| "commit" \| "revert", "paths": ["src/app.ts"], "all": true, "message": "..."}` (omit `paths` on `approve` to accept all pending changes; `reject` requires explicit `paths`, or `"all": true` on auto-managed workspaces; `revert` takes `path` and 1-based `revision`). |

Every workspace file operation is confined to the conversation root via
`os.OpenRoot` and symlink-safe path policies; hidden segments (`.git`, `.env`)
and shadow directories are rejected.

### Inspecting diffs and reviewing changes

Fetch all pending edits across the conversation workspace:

```bash
curl https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/diff \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "data": [
    {
      "path": "src/token.mjs",
      "status": "modified",
      "validation": "pending",
      "additions": 4,
      "deletions": 1,
      "diff": "@@ -12,4 +12,7 @@\n+  if (generation < activeGeneration) {\n+    return { ok: false, code: 'token_revoked' }\n+  }\n"
    }
  ],
  "files": [
    {
      "path": "src/token.mjs",
      "status": "modified",
      "validation": "pending",
      "additions": 4,
      "deletions": 1,
      "diff": "@@ -12,4 +12,7 @@\n+  if (generation < activeGeneration) {\n+    return { ok: false, code: 'token_revoked' }\n+  }\n"
    }
  ],
  "diff": "@@ -12,4 +12,7 @@\n+  if (generation < activeGeneration) {\n+    return { ok: false, code: 'token_revoked' }\n+  }",
  "count": 1,
  "next_cursor": null
}
```

Use `entry.path` as the file header on each diff card (hunk bodies can begin
directly at `@@ ... @@`). Then apply one of four review actions on
`POST /v1/conversations/{id}/files/review`:

```bash
# 1. Accept (approve) all pending edits in the workspace
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"approve"}'

# 2. Accept only selected files
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"approve","paths":["src/token.mjs"],"message":"Approve token check"}'

# 3a. Revert (reject) specific files (works on both user Git repositories and managed workspaces)
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"reject","paths":["src/token.mjs"]}'

# 3b. Revert (reject) every pending edit in an auto-managed session workspace
# (refused when workdir is the user's own Git repository so pre-existing user changes are protected)
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"reject","all":true}'

# 4. Restore one file to a 1-based historical revision as a new pending change
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"revert","path":"src/token.mjs","revision":1}'
```

Once `approve` or `reject` succeeds, a subsequent `GET .../files/diff` returns
`data: []` (`count: 0`). Render an empty pending-changes state when `data` is
empty rather than falling back to historical `tool.result.diff` events.

## Knowledge bases

Account keys and delegated tokens with `knowledge:read` / `knowledge:write`
scopes can query and manage RAG knowledge bases:

| Endpoint | Scope | Purpose |
| --- | --- | --- |
| `GET /v1/knowledge` | `knowledge:read` | List knowledge bases (`data: [{id, name, created_at}]`). |
| `POST /v1/knowledge/{kb}/search` | `knowledge:read` | Semantic/hybrid search (`{"query": "...", "top_k": 8}`). |
| `GET /v1/knowledge/{kb}/documents` | `knowledge:read` | List indexed documents in `{kb}`. |
| `POST /v1/knowledge/{kb}/documents` | `knowledge:write` | Index an uploaded file (`{"file_hash": "...", "name": "guide.pdf", "folder": "..."}`) or crawl a URL (`{"url": "https://...", "folder": "..."}`). |
| `DELETE /v1/knowledge/{kb}/documents/{document}` | `knowledge:write` | Remove a document and its chunks from `{kb}`. |
