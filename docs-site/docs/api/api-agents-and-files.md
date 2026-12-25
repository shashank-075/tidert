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

- `input` is required, at most 100 000 characters. When the agent declares
  `runtime.input.type: json`, it must hold valid JSON as a string.
- `timeout_seconds` is optional, from 0 to 300; 0 or absent means the
  runtime's default of 15 minutes.
- `output` is the agent's final text, or the parsed JSON value when the agent
  declares `runtime.output.type: json`.

| Status | `error.code` | When |
| --- | --- | --- |
| `404` | `agent_not_found` | No agent with this id for this key. |
| `422` | `not_one_shot` | The agent uses conversations; open one with `POST /v1/conversations`. |
| `422` | `invalid_request` | `input` missing or too long, `timeout_seconds` out of range. |
| `502` | `invoke_failed` | The run did not finish, or its output broke `runtime.output`. Retryable. |
| `503` | `unavailable` | One-shot invocation is not ready yet; `Retry-After: 5`. |
| `504` | `timeout` | The run took longer than the timeout. Retryable. |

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

The body is the function's arguments as one JSON object; it may be empty.
`output` is whatever the function returns. A function that is missing, or
not marked `screen: true`, answers `404 function_not_found`; a function
that raises an error answers `422 function_error` with its message.

## User skills and prompt snippets

When an agent enables [user skills](../reference/runtime/user-skills.md)
(`dev.allow_user_skills: true`), each end user can maintain personal procedures
that the agent loads automatically when relevant:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/skills` | List the current user's skills for this agent. |
| `GET /v1/agents/{agent}/skills/{skill}` | Read one skill (`name`, `description`, `instructions`). |
| `PUT /v1/agents/{agent}/skills/{skill}` | Create (`201`) or update (`200`) a user skill (`{"description": "...", "instructions": "..."}`). |
| `DELETE /v1/agents/{agent}/skills/{skill}` | Delete a user skill (`{"name", "deleted": true}`). |

A skill is `{name, description, instructions, created_at, updated_at}`; the
list leaves out `instructions`. Its name is 1 to 64 characters among `a-z`,
`0-9` and `-`, starting with a letter or a digit; upper case is lowered.
`description` is required, at most 300 characters: the agent reads it to
decide when to load the skill. `instructions` is required. A project key
names the user with the `Runtime-User` header. An agent without
`dev.allow_user_skills: true` answers `403 user_skills_disabled`; an unknown
skill `404 skill_not_found`; two writes of the same skill at once
`409 skill_conflict`, to send again.

Users can also save reusable prompt snippets for the composer:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/snippets` | List saved snippets for this user and agent. |
| `PUT /v1/agents/{agent}/snippets/{snippet}` | Create (`201`) or update (`200`) a snippet (`{"title": "...", "body": "...", "emoji": "...", "tags": [...]}`). |
| `DELETE /v1/agents/{agent}/snippets/{snippet}` | Delete a snippet (`{"id", "deleted": true}`); unknown answers `404 snippet_not_found`. |

`{snippet}` is a name you choose, such as `greeting`, or the `id` the list
gives. The same name always reaches the same snippet of that user, so
sending a `PUT` again updates it instead of adding another. A snippet is
`{id, app_id, title, body, emoji, tags, created_at, updated_at}`; its `id`
is a UUID the runtime derives from the name. `title` (at most 200
characters) and `body` are required; `emoji` takes at most 16 characters.

## User connectors

When an agent uses per-user MCP credentials (Gmail, Google Calendar, Slack,
GitHub, or your own OAuth / host-token MCP server), your interface can inspect
and connect accounts per user:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/agents/{agent}/connectors` | List per-user connectors required by this agent (`id`, `kind`, `provider`, `mode`: `oauth2` or `token_deposit`, `required`, `status`: `connected` or `disconnected`). |
| `POST /v1/agents/{agent}/connectors/{connector}/connect` | Start an OAuth 2.0 flow (returns `{"id", "status": "pending", "authorize_url", "state", "expires_in": 600}`), with an optional `return_url`, or deposit a direct token (`{"access_token": "...", "refresh_token": "...", "expires_in": 3600}`). |
| `POST /v1/agents/{agent}/connectors/{connector}/complete` | Finish, at your `return_url`, a flow started with one: `{"state", "code"}` answers `{"id", "status": "connected"}`. |
| `DELETE /v1/agents/{agent}/connectors/{connector}` | Revoke and remove the user's stored credentials for this connector. |

`DELETE` answers `{"id", "status": "disconnected", "deleted": true}`. An
unknown connector answers `404 connector_not_found`; a runtime without
connector authentication `503 oauth_unavailable`.

The provider always sends the user back to the runtime, at
`{server.public_base_url}/api/oauth/mcp/callback`: register that address as
the redirect URI of your OAuth app at the provider. The runtime keeps the
user's tokens only when it knows that the person coming back is the one who
started the sign-in. Otherwise, anyone could send their own sign-in link to
someone else and get that person's account connected to theirs. Pick the
flow that matches who calls `connect`.

**The user's browser calls `connect`** (a web interface with an `eut_` token):

1. `POST .../connect` answers `authorize_url` and sets a cookie on the
   runtime's domain. From another site, call it with
   `credentials: "include"` so the browser keeps the cookie.
2. Open `authorize_url` in a popup or a redirect, in that same browser.
3. The user signs in at the provider and comes back to the runtime with the
   cookie. The page says "Authorization complete. You can close this window."
4. Your interface calls `GET .../connectors` until the connector's `status`
   is `connected`. The link expires after `expires_in` seconds.

**Your server calls `connect`, or a desktop app opens the system browser:**

1. `POST .../connect` with `{"return_url": "https://app.example.com/connected"}`.
   The URL must be on one of the project's origins, on one of the runtime's
   `server.cors_origins`, or on this machine (`http://localhost:...`,
   `http://127.0.0.1:...`, `http://[::1]:...`, for a desktop app that listens
   there). Any other URL answers `422`.
2. Open `authorize_url` for the user.
3. The runtime sends the user to your `return_url`, which keeps its own query
   and gains `connect_state` and `connect_code`.
4. Your page or server, signed in as that same user, calls
   `POST .../complete` with `{"state": "<connect_state>", "code": "<connect_code>"}`.
   It answers `{"id", "status": "connected"}`. Another user, another
   connector, an expired sign-in or one already finished gets
   `404 connect_not_found`.

If the same browser that called `connect` comes back with the cookie, the
runtime finishes the sign-in itself and sends the user to `return_url` with
`connect_state` and `connect_status=connected`, without `connect_code`.

A sign-in that comes back with neither the cookie nor a `return_url` is
refused, and nothing is stored: start it again from the app, in the browser
that opens the link.

A connector in `token_deposit` mode never opens a browser: `connect` without
an `access_token` answers `422 invalid_request` on `access_token`. A deposit
takes `access_token` and optionally `refresh_token`, `token_type`, `scope`,
and either `expires_at` (Unix seconds) or `expires_in`; it answers
`{"id", "status": "connected"}`.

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
file's hash is not enough. The right to use an upload is stored in the
runtime's database, so it holds across restarts and on every server of the
runtime that shares that database. After 24 hours, upload the file again: the
same content keeps the same hash and is stored once.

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

The upload answers `201`. `mime` is the part's or the body's `Content-Type`,
`application/octet-stream` when there is none. An empty file answers
`422 invalid_request`; a file over 32 MB `413 file_refused`; a multipart body
without a `file` field `422 invalid_request` on `file`.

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
`agent`) or raw audio bytes with an audio `Content-Type` such as `audio/webm`
(`?name=clip.webm&language=fr`). Any other body, JSON for example, is refused
with `415 unsupported_media_type`:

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

`language` is in the answer only when the request gave one. `agent`, when
given, must be an agent of the key, or the answer is `404 agent_not_found`.
The model is `voice.stt_model` of the runtime's config (`whisper-1` when
unset). Errors: `413 audio_too_large` over 25 MB, `422 invalid_request` on
`file` for an empty or missing file, `502 transcription_failed` (retryable)
when the model did not answer within 60 seconds or failed, and
`503 transcription_unavailable` when the runtime has no transcription.

## Pre-conversation local workspace and Git initialization

These routes read the machine the runtime runs on, so they answer only to:

- an `eut_` token minted with `"allow_workdir": true` by a key made with
  `tided key create`, on a runtime with `auth.enabled: false` and
  `server.cloud: false`;
- an account key, when `auth.enabled` is false or the account is an
  administrator, and the account does not come from a trusted issuer
  (`auth.issuers`).

Any other caller gets `403 workdir_forbidden`. With them a client can browse
folders, inspect Git branch metadata, initialize Git on an unversioned project
folder, and power `@file` autocomplete on an empty chat before any
conversation is created:

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/workspace?workdir=<abs_path>` | Inspect `<abs_path>` (defaults to the user's home directory when omitted): returns `workdir`, `name`, `parent`, `home`, `is_project`, `directories: [{name, path, is_git_repo, is_project}]`, and `git: {is_repo, branch, head, root}` when the folder is in a Git repository, with `detached: true` on a detached head. |
| `POST /v1/workspace/git-init` | Initialize a Git repository and workspace diff baseline in `{"workdir": "/abs/path"}`. Returns `201 Created` (`initialized: true`, `git`) when newly initialized, or `200 OK` (`initialized: false`, `git`) if already inside a Git repository. |
| `GET /v1/workspace/files?workdir=<abs_path>&q=<filter>` | List and search regular files in `<abs_path>` (`workdir`, `data: [{path, size, type, modified_at}]`, `files`, `truncated`, optional `git`). |
| `GET /v1/workspace/files/content?workdir=<abs_path>&path=<rel>` | Read a UTF-8 text file up to 200 KB (`workdir`, `path`, `size`, `type`, `content`). |

`workdir` takes an absolute path, `~` or `~/...`; omitted, it is the home
directory of the user the runtime runs as. A relative path or a file answers
`422 invalid_request` on `workdir`, a missing folder `404 workdir_not_found`.
Hidden directories (`~/.ssh`, `~/.config`, `.git`) and symlinks resolving
through hidden directories are always refused with `403 workdir_forbidden`.
A file's `type` comes from its extension through a table that is the same on
every machine (`text/typescript`, `text/x-go`, `application/json`...); an
unknown extension is `application/octet-stream`.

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
| `POST /v1/conversations/{id}/files/link` | Issue a signed download link that works without a key for 5 minutes, for any file, binary or large: `{"path": "report.pdf"}` -> `{"path": "report.pdf", "size": 48213, "type": "application/pdf", "url": "/api/apps/<agent>/sessions/<id>/workspace/download/report.pdf?exp=...&sig=...", "expires_in": 300}`. `url` is a path on the runtime: put the runtime's address before it for an `<a href>`. |
| `GET /v1/conversations/{id}/files/diff` | Inspect pending workspace changes (`?path=<rel>` for one file's unified diff, or omit `path` for `data: [{path, status, validation, additions, deletions, diff}]`, `files`, and combined `diff`). |
| `GET /v1/conversations/{id}/files/history?path=<rel>` | List the approved revisions of one file, oldest first: `{path, data: [{revision, message, approved_at, additions, deletions, size}]}`. `revision` is the number `revert` takes. |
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

# 4. Restore one file to an approved revision as a new pending change
curl "https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/history?path=src/token.mjs" \
  -H "Authorization: Bearer $TOKEN"
curl -X POST https://agents.example.com/v1/conversations/$CONVERSATION_ID/files/review \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"action":"revert","path":"src/token.mjs","revision":1}'
```

`files/history` answers, for a file approved twice:

```json
{
  "path": "src/token.mjs",
  "data": [
    { "revision": 1, "message": "Approve all changes", "approved_at": "2026-12-24T20:32:39Z", "additions": 1, "deletions": 0, "size": 10 },
    { "revision": 2, "message": "Approve all changes", "approved_at": "2026-12-24T20:32:39Z", "additions": 1, "deletions": 1, "size": 10 }
  ]
}
```

`revert` answers `{"reverted": 1}`: the file holds the content of that
revision again, and `files/diff` lists it as a pending change to approve or
reject.

Once `approve` or `reject` succeeds, a subsequent `GET .../files/diff` returns
`data: []` (`count: 0`). Render an empty pending-changes state when `data` is
empty rather than falling back to historical `tool.result.diff` events.

## Knowledge bases

Account keys and delegated tokens with `knowledge:read` / `knowledge:write`
scopes can query and manage RAG knowledge bases:

| Endpoint | Scope | Purpose |
| --- | --- | --- |
| `GET /v1/knowledge` | `knowledge:read` | List knowledge bases (`data: [{id, name, created_at}]`). |
| `POST /v1/knowledge/{kb}/search` | `knowledge:read` | Search (`{"query": "...", "top_k": 8}`): `data: [{text, source, chunk, score}]`, best first. |
| `GET /v1/knowledge/{kb}/documents` | `knowledge:read` | List the documents of `{kb}`, newest first (`data: [{id, name, folder, source_type, status, chunks, bytes, created_at}]`). |
| `POST /v1/knowledge/{kb}/documents` | `knowledge:write` | Index an uploaded file (`{"file_hash": "...", "name": "guide.pdf", "folder": "..."}`) or crawl a URL (`{"url": "https://...", "folder": "..."}`); answers `201` with the document. |
| `DELETE /v1/knowledge/{kb}/documents/{document}` | `knowledge:write` | Remove a document and its chunks from `{kb}`. |

These routes answer only to an account key or a connected application; a
project key or an end user's token gets `403 account_only`.

- `query` takes 1 to 2 000 characters. `top_k` takes 1 to 20; 0 or absent
  means 8, and any other value answers `422 invalid_request` on `top_k`.
- A document is indexed after the answer: its `status` is `indexing`, then
  `ready` with its `chunks`, or `failed` with an `error`. Poll
  `GET .../documents` until it leaves `indexing`.
- `source_type` is `file` or `website`. A website adds its `url` and the
  number of `pages` read.
- Give either `file_hash` or `url`, not both. `file_hash` needs `name` with
  its extension and an upload of yours from the last 24 hours (see
  [File uploads](#file-uploads-and-attachment-downloads)).
