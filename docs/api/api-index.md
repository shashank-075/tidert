---
id: api-index
title: Developer API
description: Connect Web, Desktop, or Terminal interfaces and backend services to TideRT over HTTP, JSON, and Server-Sent Events without an SDK.
---

# Developer API

The `/v1` API connects your product to your agents over plain HTTP, JSON, and
Server-Sent Events (SSE). It requires no SDK and works identically from a
browser, a desktop app, a terminal client, or your backend server.

```
https://agents.example.com/v1
```

`https://agents.example.com` stands for your runtime's address
(`server.public_base_url`, or `http://127.0.0.1:8000` locally). Every call runs
through the same isolation, plans, quotas, and security policies.

## Machine-readable endpoints for coding agents

Every running TideRT instance serves live specifications of its `/v1` surface:

| Endpoint | Auth | Purpose |
| --- | --- | --- |
| `GET /v1/openapi.json` | None | OpenAPI 3.1.0 list of every `/v1` route, with the shared objects (`Conversation`, `Message`, `Approval`, `Error`...). Request and response bodies of each route are described in these pages. |
| `GET /v1/llms.txt` | None | Concise integration guide and endpoint map for coding agents. |
| `GET /v1/agents/{agent}/llms.txt` | Bearer token | Integration guide compiled from one agent's `app.yaml` (its greeting, quick prompts, slash commands, client tools, attachments, and features). |

Point Claude Code, Cursor, Codex, or Antigravity at `/v1/llms.txt` and
`/v1/agents/{agent}/llms.txt` so it can wire a client interface against your
exact agent definition in one pass.

## Three ways to authenticate

| Credential | Prefix | Issued by | Used from |
| --- | --- | --- | --- |
| **Project secret key** | `sk_...` | `tided key create` or dashboard | Your backend server only (`Runtime-User` selects the end user). |
| **Client bearer token** | `eut_...` | `POST /v1/users/{id}/token` | Web browsers (checked against allowed `origins`), Desktop apps, and Terminal CLIs. |
| **Exchanged IdP token** | a signed JWT (`eyJ...`) | `POST /oauth/token` (RFC 8693) | Your backend or client after exchanging an upstream JWT (Auth0, Supabase, Keycloak, custom IdP). |

### 1. Project secret key (`sk_`)

The public API is off in the starting config. Turn it on in the runtime's
config, then restart the runtime:

```yaml title="~/.tide/config.yaml"
public_api:
  enabled: true
```

Create a project key scoped to one or more agents (and optionally restrict browser or Desktop WebView origins, defaulting to `server.cors_origins`). Run it from the directory the runtime runs from (`~/.tide` for the installed service), since the starting config keeps its database in `tide.db` there:

```bash
cd ~/.tide
tided -config ~/.tide/config.yaml key create --agent my-shop-42be --origin https://app.example.com
```

The secret is printed once; only its SHA-256 hash is stored. A key created
while the runtime runs works at once. Pass
`Runtime-User` with your own identifier for the end user (`user_482`, a UUID,
or an email address) to run a request as that user. Each end user has their
own conversations; behind a gateway, their model calls count against the
key owner's plan ([who pays](../gateway/access.md#runtime-tokens)):

```bash
curl https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer sk_..." \
  -H "Runtime-User: user_482"
```

- A user record is created automatically on the first write (`POST`, `PUT`,
  `PATCH`). Reads never create users (`404 user_not_found`).
- User identifiers are 1 to 128 characters from `A-Z a-z 0-9 . _ : @ + -`.

:::danger Keep `sk_` on your server
Any request carrying a secret key and a browser `Origin` header is rejected
with `403 server_only`. Never embed `sk_` in browser bundles, desktop binaries,
or mobile apps. Mint an `eut_` client token instead.
:::

### 2. Client bearer token (`eut_`)

When a browser, desktop app, or terminal talks directly to TideRT without
proxying SSE streams through your backend, your backend mints a short-lived
client token for the signed-in user:

```bash
curl -X POST https://agents.example.com/v1/users/user_482/token \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{
    "ttl": 3600,
    "claims": {"tier": "pro", "org_id": "org_99"},
    "agents": ["my-shop-42be"],
    "mcp_tokens": {
      "shop-api": {"access_token": "ya29...", "expires_in": 3600}
    }
  }'
```

```json
{
  "token": "eut_eyJ...",
  "token_type": "Bearer",
  "expires_in": 3600,
  "expires_at": "2026-12-18T00:15:00Z",
  "user": {
    "id": "user_482",
    "claims": {"tier": "pro", "org_id": "org_99"},
    "created_at": "2026-12-17T23:15:00Z"
  },
  "agents": ["my-shop-42be"]
}
```

The client calls `/v1/*` with `Authorization: Bearer eut_...` and no
`Runtime-User` header:

- **Web browsers and Desktop WebViews**: configure allowed origins on your
  project (`origins`, and `server.cors_origins` in the runtime's config for local
  development). Local defaults include `http://localhost:3000` and
  `http://localhost:5173`. A desktop app built on Tauri adds its own WebView
  origins (`tauri://localhost` on macOS/Linux, `http://tauri.localhost`, and
  `https://tauri.localhost` on Windows WebView2) via `--origin` on
  `tided key create`: they are not in the defaults because every Tauri app on
  the machine shares them.
  Browser or WebView requests from unlisted origins are rejected with
  `403 origin_not_allowed` or `403 cross_origin_forbidden`.
- **Native Desktop processes and Terminal CLIs**: HTTP clients that send no
  `Origin` header work directly with `Authorization: Bearer eut_...`.
- **Local IDE working directories (`allow_workdir`)**: on a single-user local
  daemon (`server.profile: local`, the default when `auth.enabled` and
  `server.cloud` are both `false`), a local operator key created via
  `tided key create` can pass `"allow_workdir": true` to
  `POST /v1/users/{id}/token` so a local Web or Desktop IDE can inspect folders,
  initialize Git, and bind local repositories via `workdir`. Multi-user and
  cloud servers (`server.profile: server`) reject `allow_workdir` with
  `403 workdir_forbidden`.
- **Scope**: an `eut_` token can only access that user's conversations, files,
  connectors, and the project's allowed agents (further narrowed by `agents`
  when set). Project administration routes (`/v1/users`, `/v1/plans`) return
  `403 project_key_required`.
- **Instant revocation**: `POST /v1/users/{id}/sign-out` invalidates every
  active `eut_` token for that user immediately.

### 3. Identity provider token exchange (RFC 8693)

If you prefer TideRT to verify JWTs from your identity provider directly,
declare the issuer and client in the runtime's config (`~/.tide/config.yaml`):

```yaml
auth:
  enabled: true
  issuers:
    - id: shop
      issuer: https://id.example.com
      jwks_url: https://id.example.com/.well-known/jwks.json
      audience: authenticated
      subject_prefix: "shop:"
      allowed_for: [token_exchange]
      apps: [my-shop-42be]
  token_exchange:
    enabled: true
    issuer: https://agents.example.com
    clients:
      - { id: shop-backend, secret_sha256: "${SHOP_CLIENT_SECRET_SHA256}", issuers: [shop] }
```

Every line above is required: the runtime refuses to start without
`auth.enabled`, an issuer's `subject_prefix` (a lowercase name ending with
`:`) and `apps`, or `token_exchange.issuer` (it defaults to
`server.public_base_url` when that is set). `${SHOP_CLIENT_SECRET_SHA256}` is
read from the environment; the client sends the secret itself, and the config
keeps only its SHA-256 (`printf '%s' "$SECRET" | sha256sum`).

Exchange a user JWT for a runtime token, optionally depositing upstream MCP
OAuth tokens in the same call via `mcp_tokens` (JSON object):

```bash
curl https://agents.example.com/oauth/token \
  -u "shop-backend:$SHOP_CLIENT_SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  -d subject_token_type=urn:ietf:params:oauth:token-type:jwt \
  -d subject_token="$USER_JWT" \
  -d 'mcp_tokens={"shop-api":{"access_token":"...","expires_in":3600}}'
```

See the runnable example in
[Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product).

## Caller identity and preferences (`/v1/me`)

Any client can inspect its resolved identity, allowed agents, preferences, and
live plan quota:

```bash
curl https://agents.example.com/v1/me \
  -H "Authorization: Bearer $TOKEN"
```

```json
{
  "kind": "project",
  "client_token": true,
  "project": {"id": "prj_01J...", "name": "Shop"},
  "user": {
    "id": "user_482",
    "name": "Aicha Kone",
    "email": "aicha@example.com",
    "claims": {"tier": "pro"}
  },
  "timezone": "Europe/Paris",
  "locale": "fr-FR",
  "agents": ["my-shop-42be"],
  "plan": {
    "key": "pro",
    "name": "Pro",
    "features": {"pdf": true},
    "usage": [
      {"counter": "messages", "period": "day", "used": 12, "limit": 500, "resets_at": "2026-12-18T00:00:00Z"}
    ]
  }
}
```

Update the user's time zone (IANA zone name) or locale (BCP-47 tag) so
relative dates and agent replies match the user's device:

```bash
curl -X PATCH https://agents.example.com/v1/me \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"timezone":"Europe/Paris","locale":"fr-FR"}'
```

## Browser CORS headers

Cross-origin browser requests receive CORS responses when the request `Origin`
matches the server or project allowlist, and expose:

`X-Trace-Id`, `Idempotent-Replayed`, `Retry-After`, `RateLimit-Limit`,
`RateLimit-Remaining`, `RateLimit-Reset`.

## Envelopes and errors

List endpoints return `{ "data": [...], "next_cursor": "..." | null }`. Pass
`cursor=<next_cursor>` to fetch the next page.

Every error uses one JSON envelope and states whether the client may retry:

```json
{
  "error": {
    "code": "quota_reached",
    "message": "you reached your limit; it resets later",
    "retryable": true,
    "retry_after_seconds": 50361,
    "trace_id": "tr_d14536a9511aec79e09e"
  }
}
```

| HTTP | Meaning |
| --- | --- |
| 401 | Missing, malformed, expired, or revoked credential (`unauthorized`). |
| 403 | Credential lacks permission (`server_only`, `origin_not_allowed`, `user_disabled`, `project_key_required`, `insufficient_scope`). |
| 404 | Unknown agent, conversation, file, user, or plan, or a resource owned by another user. |
| 409 | State conflict (`subagent_conversation`, `run_not_running`, `agent_ambiguous`, `idempotency_key_in_use`, `user_conflict`, `answer_pending`, `agent_paused`). |
| 413 | Request body exceeds the endpoint limit (`body_too_large`). |
| 422 | Validation failure (`invalid_request`, `user_required`, `idempotency_key_reused`). `error.fields` names each faulty field or header with the reason: `{"emial": "unknown field"}`, `{"name": "must be a string"}`, `{"Runtime-User": "required"}`. Unknown JSON fields are always rejected, so a typo never silently does nothing. |
| 429 | Rate limit or plan quota reached (`error.quota` details the counter and reset time; `Retry-After` header is set). |
| 503 | Temporary unavailability or graceful restart (`restarting`); retry after `Retry-After`. |

## Tracing, idempotency, and limits

- **`X-Trace-Id`**: send your own correlation ID (up to 64 characters from
  `A-Z a-z 0-9 . _ : -`) or read the generated ID on every response.
- **`Idempotency-Key`**: supported on `POST`, `PUT`, `PATCH`, and `DELETE`.
  Retrying the same request with the same key within 24 hours replays the
  original response (`Idempotent-Replayed: true`). Reusing a key with a
  different payload returns `422 idempotency_key_reused`; a retry while the
  first request still runs returns `409 idempotency_key_in_use` with
  `Retry-After: 1`.
- **Rate limits**: off by default. `TIDE_API_REQUESTS_PER_MIN` caps the
  requests per minute of each secret key, and of each user holding client
  tokens (bursts up to the same number), and
  `TIDE_LAUNCHES_PER_PROJECT_MIN` caps `POST /v1/users/{id}/launch` per
  project. Responses then carry `RateLimit-Limit` and `RateLimit-Remaining`;
  a refused request gets `429 rate_limited` with `Retry-After` and
  `RateLimit-Reset`. Per-user plan
  quotas enforce spend and message caps independently.
- **Payload sizes and dates**: JSON request bodies are capped at 1 MB. File
  uploads (`POST /v1/files`) accept up to 32 MB, and audio transcription
  (`POST /v1/audio/transcriptions`) accepts up to 25 MB. All timestamps use
  ISO 8601 / RFC 3339 in UTC.

## Next pages

- [Plug in your interface](./api-your-interface.md): build a Web, Desktop, or Terminal interface in under 5 minutes.
- [Conversations](./api-conversations.md): conversations, assembled message parts, live SSE events, approvals, sub-agents, queue, fork, and memory.
- [Agents, files and workspace](./api-agents-and-files.md): agent interface manifests, stateless invocations, screen functions, connectors, uploads, audio, workspace files, diffs, and knowledge bases.
- [Users and plans](./api-users.md): user lifecycle, client tokens, verified claims, plans, and usage counters.
