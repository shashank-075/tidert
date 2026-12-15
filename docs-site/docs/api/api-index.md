---
id: api-index
title: Developer API
---

# Developer API

The API lets your own product use your agents: talk to them from your server,
for each of your users, follow their answers live, and manage your users and
their plans.

```
https://agents.example.com/v1
```

`https://agents.example.com` stands for your runtime's address (its
`server.public_base_url`; `http://127.0.0.1:8000` with the quickstart).

Every call runs through the same rules: your plans and limits, and the
isolation between your users, with nothing to rebuild on your side.

## Two ways in

| | Start with | Your calls carry |
| --- | --- | --- |
| **An API key** | One command where the runtime runs | `Authorization: Bearer sk_…`, and `Runtime-User` to act for one of your users |
| **Your users' own tokens** | A few lines of config: the runtime trusts your identity provider | A runtime token your server got for that user (token exchange) |

Start with a key. Move to your users' tokens when your product already signs
its users in (Supabase, Auth0, Keycloak, your own): each call then runs with
that user's own rights, and your MCP tools receive their token.

### An API key, in one command

```bash
./bin/tided -config runtime.yaml key create --agent my-shop-42be
```

The key is printed once; only its hash is kept. It can talk to the agents you
name (`--agent` again for more), and nothing else. The API is off by default:
set `public_api.enabled: true` in the config (`key create` refuses to run
until then), and restart `tided` for the API to answer.

`Runtime-User` names a user of your product, not you. Their conversations use
the model keys the app's owner set with `tide secret set`, unless that user
set their own.

### Your users' own tokens

Declare your identity provider and your server as a client, in the runtime's
config:

```yaml
auth:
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
    clients:
      - { id: shop-backend, secret_sha256: "${SHOP_CLIENT_SECRET_SHA256}", issuers: [shop] }
```

Your server exchanges a user's token for a runtime token (RFC 8693):

```bash
curl https://agents.example.com/oauth/token -u "shop-backend:$SHOP_CLIENT_SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  -d subject_token_type=urn:ietf:params:oauth:token-type:jwt \
  -d subject_token="$USER_TOKEN"
```

and calls the API with `Authorization: Bearer <access_token>`, as that user.
[Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product)
runs this whole path on your machine.

:::danger Keep `sk_` on your server
A request carrying a secret key and an `Origin` header (a browser) is refused
with `server_only`. Never put `sk_` in a web page, a mobile app or a repository.
:::

## Acting for one of your users

Add the `Runtime-User` header with **your own id** for that user (from your
database: `user_482`, an e-mail, a UUID…). The call then runs as that user, with
exactly their rights: their conversations, their plan, their connected accounts.

```bash
curl https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer sk_..." \
  -H "Runtime-User: user_482"
```

- The user is created the first time a **write** names them; a read never
  creates anyone (it answers `user_not_found`).
- Ids are 1 to 128 characters among letters, digits and `. _ : @ + -`.
- The same id is the same person everywhere: on every device, in your site and
  through the API.

## Errors

Every error has the same shape and says whether to retry:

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
| 401 | Missing, invalid or revoked key |
| 403 | Not allowed for this key (`server_only`, `user_disabled`, `project_key_required`…) |
| 404 | Unknown agent, conversation, user or plan (also what you get for something that is not yours) |
| 409 | Conflict (`user_conflict`, `agent_ambiguous`, `idempotency_key_in_use`) |
| 422 | Invalid request; `fields` lists what is wrong. Unknown fields are refused. |
| 429 | Too many requests, or the user's plan / the project's ceiling is reached (`quota`). `Retry-After` is set. |
| 503 | Unavailable for a moment; retry. `restarting`: the runtime is being updated and your message was not recorded; send it again after `Retry-After`. |

## Tracing, retries and limits

- **`X-Trace-Id`**: send your own (up to 64 characters `A-Z a-z 0-9 . _ : -`) or
  get one back on every answer. Quote it when you contact us.
- **`Idempotency-Key`** on any `POST`, `PUT` or `DELETE`: retrying with the same
  key returns the first answer (`Idempotent-Replayed: true`) instead of acting
  twice. The same key with a different request is refused
  (`idempotency_key_reused`). Keys are kept 24 hours.
- **Rate limit** per key, off by default. Set `TIDE_API_REQUESTS_PER_MIN`
  on the runtime to turn it on: answers then carry `RateLimit-Limit` and
  `RateLimit-Remaining`, and over it you get `429` with `Retry-After`.
  `TIDE_LAUNCHES_PER_PROJECT_MIN` bounds new conversations per project the
  same way. Your users' plans bound what each user spends, whatever these
  are.
- Bodies are JSON, at most 1 MB. Dates are ISO 8601 in UTC.

## Next

- [Plug in your interface](./api-your-interface.md) — what your screens send and the events they show.
- [Conversations](./api-conversations.md) — talk to an agent from your server.
- [Users and plans](./api-users.md) — your users, their plans and limits.
