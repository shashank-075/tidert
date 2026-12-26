---
id: api-users
title: Users and plans
description: Manage end users, mint scoped client tokens for Web, Desktop, and Terminal apps, attach verified claims, and enforce plans and quotas.
---

# Users and plans

End users are addressed by **your own user IDs** (`user_482`, a UUID, or an
email address). Administration endpoints take the user ID in the URL path,
require a project secret key (`sk_...`), and never use the `Runtime-User`
header.

## Count one user's usage as another's

Some requests act for a person who is not your customer, such as a stranger who
writes to your customer's WhatsApp number. Name that person in `Runtime-User` and
your customer in `Runtime-Billed-User`. The gateway then files the model calls
under your customer, with their name and email. The person keeps their own
conversations and gets no access to your customer's data. Both must be users of
the same project, and the setting stays until a request names another user.

[Channels with accounts](../howtos/connect-a-channel.md) do this by themselves.

## Users

| Endpoint | Purpose |
| --- | --- |
| `PUT /v1/users/{id}` | Create the user if absent (`201`, `"created": true`) and set `email`, `name`, `claims`, or `disabled`. |
| `GET /v1/users/{id}` | Read one user's profile, active plan, verified claims, creation time, and last activity. |
| `GET /v1/users` | List project users, oldest first (`limit` 1 to 100, `cursor` = `next_cursor`). |
| `POST /v1/users/{id}/token` | Mint a short-lived `eut_...` client bearer token for Web, Desktop, or Terminal apps. |
| `POST /v1/users/{id}/sign-out` | Immediately revoke every active client token and browser session held by the user. |
| `DELETE /v1/users/{id}` | Permanently delete the user, their sessions, plan assignment, usage counters, custom [skills](../reference/runtime/user-skills.md), and every conversation (including sub-agent runs and memory). Content-addressed blobs uploaded via `POST /v1/files` remain in the store. If an active conversation is still flushing, the runtime disables the user and returns `503 delete_incomplete`; retry the same `DELETE` to finish. |

```bash
curl -X PUT https://agents.example.com/v1/users/user_482 \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"email":"aicha@example.com","name":"Aicha Kone"}'
```

Setting `"disabled": true` blocks all new and in-flight API calls for that user
with `403 user_disabled`, and the response shows `"disabled": true`. Set
`"disabled": false` to let them back in; tokens issued before stay revoked, so
mint new ones.

## Client tokens (`POST /v1/users/{id}/token`)

Mint a scoped `eut_...` bearer token on your backend so a Web, Desktop, or
Terminal client can talk to `/v1/*` directly (including SSE streams and binary
uploads) without exposing your `sk_` key:

```bash
curl -X POST https://agents.example.com/v1/users/user_482/token \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{
    "ttl": 3600,
    "claims": {"tier": "gold", "company": "Acme"},
    "agents": ["my-shop-42be"],
    "mcp_tokens": {
      "shop-mcp": {
        "access_token": "eyJhbGci...",
        "expires_in": 3600
      }
    }
  }'
```

| Field | Rules |
| --- | --- |
| `ttl` | Token lifetime in seconds, from `60` (1 minute) to `86400` (24 hours). Defaults to `3600` (1 hour). |
| `claims` | Optional verified claims object (up to 1000 bytes) persisted on the user record before the token is signed. |
| `agents` | Optional subset of the project's allowed agents. The token cannot see or invoke any other agent. |
| `allow_workdir` | Optional boolean (`false` by default). Accepted only on a single-user local operator daemon (`server.profile: local`, when `auth.enabled` and `server.cloud` are both `false`) for projects created via `tided key create`, enabling local Web or Desktop IDEs to call `/v1/workspace*` and pass `workdir` on `POST /v1/conversations`. Rejected with `403 workdir_forbidden` on multi-user or cloud servers. |
| `mcp_tokens` | Optional map `{ "<mcp_server>": { "access_token": "...", "refresh_token": "...", "expires_in": 3600 } }` depositing the user's upstream OAuth credentials into the runtime credential vault in the same request. |

How the runtime validates `eut_...` tokens:

- **Web browsers and Desktop WebViews**: when an `Origin` header is present
  (for example `https://app.example.com`, `http://localhost:5173`,
  `tauri://localhost`, `http://tauri.localhost`, or `https://tauri.localhost` on
  Windows WebView2), it must match one of the project's configured `origins`.
  Unlisted origins receive `403 origin_not_allowed`. `tided key create` adds no
  origin unless you pass `--origin`, once per origin:

  ```bash
  tided key create --agent code-agent \
    --origin http://localhost:5173 \
    --origin tauri://localhost \
    --origin http://tauri.localhost \
    --origin https://tauri.localhost
  ```
- **Native processes and Terminal apps**: requests without an `Origin` header
  are accepted directly.
- **Revocation**: `POST /v1/users/{id}/sign-out` invalidates every `eut_...`
  token issued to the user before it, at once and for good: the revocation is
  stored with the user, so a restart of the runtime does not bring a token
  back. Disabling the user (`"disabled": true`) revokes them the same way.

## Verified claims (`claims`)

`claims` carries attributes that only your backend is allowed to assert about a
user: subscription tier, role, organization ID, or workspace permissions. A
client cannot alter its own claims.

```bash
curl -X PUT https://agents.example.com/v1/users/user_482 \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"claims":{"tier":"gold","company":"Acme"}}'
```

- Maximum serialized size: 1000 bytes. Passing `{}` clears existing claims.
- Agents see verified claims as trusted system metadata that overrides anything
  typed in chat.
- Custom functions and hooks read them via `ctx.user.claims` alongside
  `ctx.user.external_id`.

## Channel links

Experimental: needs the `channel_plugins` [feature gate](../versioning.md).

[How to connect a messaging channel](../howtos/connect-a-channel.md) shows links in use.

A messaging platform names a person by its own id: a phone number, a chat account. A link says which of your
users that is. Once it is set, their messages run as that user, with no call to your server.

```bash
curl -X PUT "https://agents.example.com/v1/channels/support.chat/links/33612345678" \
  -H "Authorization: Bearer $SECRET_KEY" \
  -H "Content-Type: application/json" \
  -d '{ "user": "u_123", "context": { "city": "Lyon", "language": "fr" } }'
```

`context` is optional: a JSON object of up to 16 KB that the agent gets with each message of this sender, as the
[`context` of a message](./api-conversations.md). It informs the agent and grants nothing. Put what your app must be
able to trust everywhere, such as a role, in the user's [verified claims](#verified-claims-claims).

The channel is `<agent>.<provider>`, the provider being its name in the agent's `app.yaml`. The sender is the
id the platform gives, written as the channel receives it. On a channel that knows people by phone number, any
writing with the country code works: `+33 6 12 34 56 78` or `33612345678`.

| Endpoint | Purpose |
| --- | --- |
| `PUT /v1/channels/{channel}/links/{sender}` | Link a sender to a `user`. For the same user, the conversation goes on, and a `context` replaces the one before (`{}` clears it). For another user, the sender starts a new conversation. |
| `GET /v1/channels/{channel}/links/{sender}` | Read the `user`, the `context` and the `conversation` of a sender. `404 link_not_found` when there is none. |
| `GET /v1/channels/{channel}/links` | List links in the order of their senders (`user`, `limit` 1 to 100, `cursor` = `next_cursor`). |
| `DELETE /v1/channels/{channel}/links/{sender}` | Remove a link. |
| `PUT /v1/channels/{channel}/links/{sender}/pause` | Leave the person to a human for some `seconds`, or until you end it (`{}`). The agent stops and stays silent. |
| `DELETE /v1/channels/{channel}/links/{sender}/pause` | Give the person back to the agent. |
| `POST /v1/channels/{channel}/link-codes` | Create a `code` for a `user`, with an optional `context` (`ttl` in seconds, 900 by default, 86400 at most). Whoever sends it on the channel, once, is linked to that user. Use it when you do not know the sender's id. |
| `POST /v1/channels/{channel}/connect-links` | Create a link on which a `user` connects their own `account` to the channel (`return_url`, `ttl` in seconds, 900 by default, 86400 at most). |
| `POST /v1/channels/{channel}/messages` | Send a `text`, `attachments` or both to a linked `user` or `sender` who is not writing, with an optional `template` (`name`, `language`, `params`) for when the platform takes no free message. `client_message_id` makes a retry safe. |
| `POST /v1/channels/{channel}/turns` | Have the agent work for a linked `user` or `sender` who is not writing, and send them its answer. `text` says what to do; `context` (with the link's context, at most 16 KB of JSON, else `422` on `context`), `template` and `conversation` are optional. `"conversation": "new"` runs the turn in a conversation of its own. The same `client_message_id` runs once. `409 answer_pending` while a turn waits for this person's answer; a question whose turn has ended stays open and refuses nothing. `409 agent_paused` while a human answers this person. |
| `GET /v1/channels/{channel}/messages/{id}` | Read its `status`: `queued`, `waiting` (for the person to write), `sent` or `failed`, with the `error`. |

Only the project whose key the channel acts with can read or change its links, or send on it: any other gets
`404 channel_not_found`. Deleting a user removes their links.

## Plans

Define plans with your project secret key or in the dashboard
(**Project -> Plans**):

```bash
curl -X PUT https://agents.example.com/v1/plans/free \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"name":"Free","limits":[{"counter":"messages","amount":5,"period":"day"}]}'

curl -X PUT https://agents.example.com/v1/plans/premium \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"name":"Premium","features":{"pdf":true}}'
```

| Endpoint | Purpose |
| --- | --- |
| `GET /v1/plans` | List all plans configured on the project. |
| `PUT /v1/plans/{key}` | Create or replace a plan. `key` starts with `a-z` followed by up to 39 characters of `a-z 0-9 _ -`. |
| `DELETE /v1/plans/{key}` | Delete a plan (`204`). The default plan cannot be deleted (`409`); mark another plan `is_default: true` first. |

| Field | Rules |
| --- | --- |
| `name` | Display name, 1 to 80 characters. |
| `limits` | Up to 30 `{counter, amount, period}` rules. `counter` is `messages`; `amount` is a non-negative integer; `period` is `day`, `week`, `month`, or `lifetime`. Omitting a period leaves it unlimited. |
| `features` | Up to 50 feature flags (`boolean`, `number`, or short `string`) exposed on `/v1/me` and `/v1/users/{id}/usage`. |
| `is_default` | Assigns this plan to newly created users. The first plan created becomes the default automatically. |

When a user reaches a plan limit, TideRT blocks the turn before invoking the
model and returns `429 quota_reached` with the counter, limit, and `resets_at`
timestamp.

Assign or schedule a plan change for a user after a billing webhook:

```bash
curl -X PUT https://agents.example.com/v1/users/user_482/plan \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"plan":"premium","until":"2026-12-31T00:00:00Z"}'
```

Passing `{"plan": null}` returns the user to the project's default plan. When
`until` expires, the user reverts to the default plan automatically.

## Usage

Check a user's live counter consumption from your server (clients can read the
same data for themselves on `GET /v1/me`):

```bash
curl https://agents.example.com/v1/users/user_482/usage \
  -H "Authorization: Bearer sk_..."
```

```json
{
  "user": "user_482",
  "plan": "free",
  "plan_name": "Free",
  "features": {},
  "usage": [
    { "counter": "messages", "period": "day", "used": 3, "limit": 5, "resets_at": "2026-12-18T00:00:00Z" },
    { "counter": "messages", "period": "month", "used": 41, "limit": null, "resets_at": "2027-01-01T00:00:00Z" }
  ]
}
```

`limit: null` indicates no cap for that period. Daily and monthly reset
boundaries follow the project's configured time zone.

## Hosted launch URL (`POST /v1/users/{id}/launch`)

If you embed TideRT's hosted chat UI in an iframe or redirect instead of
building a custom interface, issue a single-use launch URL (`60` seconds TTL)
that exchanges into an isolated browser cookie:

```bash
curl -X POST https://agents.example.com/v1/users/user_482/launch \
  -H "Authorization: Bearer sk_..." \
  -H "Content-Type: application/json" \
  -d '{"agent":"my-shop-42be"}'
```

## Connected accounts

Per-user OAuth and API-token connectors (Gmail, Google Calendar, Slack, GitHub,
custom MCP servers) are tied to your user ID for each end user. Your custom
interface can list, connect, and disconnect them directly via
[`/v1/agents/{agent}/connectors`](./api-agents-and-files.md#user-connectors).
