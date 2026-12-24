---
id: use-your-existing-users
title: How to use your existing users (Supabase, Auth0, Clerk…)
---

# How to use your existing users

Your product already signs its users in, with Supabase, Auth0, Clerk,
Keycloak, Okta or its own server. TideRT can trust those sign-ins: each
of your users talks to your agents under their own identity, with their
own conversations, and never sees anyone else's. You create no account
in TideRT and store no password.

This page uses Supabase as the example. Any provider that signs its
tokens with RS256 or ES256 and publishes its public keys (a JWKS URL)
works the same way; the [table below](#other-providers) gives the values
for the others.

## What you need

- A Supabase project that signs its tokens with **asymmetric keys**
  (ES256 or RS256). New projects do; an older project still on the
  legacy shared secret (HS256) publishes no public key and must first
  switch, in the dashboard under **Project Settings → JWT Keys**.
- A TideRT daemon with authentication on, and the agent your users will
  talk to (here `my-assistant`).

## 1. Trust your Supabase project

In the runtime's config file (`~/.tide/config.yaml` from the installer, `/etc/tide/config.yaml` on a server), replace `<ref>` with your project's
reference (the part before `.supabase.co`):

```yaml
auth:
  enabled: true
  issuers:
    - id: supabase
      issuer: https://<ref>.supabase.co/auth/v1
      jwks_url: https://<ref>.supabase.co/auth/v1/.well-known/jwks.json
      audience: authenticated
      subject_prefix: "supabase:"
      allowed_for: [token_exchange]
      apps: [my-assistant]   # this issuer must not also be auth.issuer
  token_exchange:
    enabled: true
    clients:
      - { id: my-backend, secret_sha256: "${MY_BACKEND_SECRET_SHA256}", issuers: [supabase] }
```

| Field | What it does |
|---|---|
| `issuer` | Must equal the `iss` claim of your users' tokens. |
| `jwks_url` | Where the daemon reads your public keys. A token signed by a key it does not know yet makes it read them again, so rotating keys in Supabase needs no restart. |
| `audience` | Supabase gives its signed-in users the audience `authenticated`. |
| `subject_prefix` | Your user `8f14e45f-…` becomes `supabase:8f14e45f-…` in TideRT, so they can never be taken for another provider's user. |
| `apps` | The only agents these users may reach. They see no other. |
| `token_exchange.clients` | Your backend, the only caller allowed to exchange a token. The daemon keeps the SHA-256 of its secret, never the secret. |

Draw the secret once and give its hash to the daemon:

```bash
export MY_BACKEND_SECRET=$(openssl rand -hex 32)
export MY_BACKEND_SECRET_SHA256=$(printf %s "$MY_BACKEND_SECRET" | sha256sum | cut -d' ' -f1)
```

Keep `MY_BACKEND_SECRET` on your backend only. When the daemon starts,
its log shows `jwks: refreshed keys=1` for your project's URL.

## 2. Exchange a user's token

When a signed-in user opens your agent, your backend takes their
Supabase access token (`session.access_token` in supabase-js) and
exchanges it for a runtime token:

```bash
curl https://agents.example.com/oauth/token \
  -u "my-backend:$MY_BACKEND_SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  -d subject_token_type=urn:ietf:params:oauth:token-type:jwt \
  -d subject_token="$SUPABASE_ACCESS_TOKEN"
```

```json
{"access_token": "eyJhbG...", "expires_in": 600, "token_type": "Bearer",
 "issued_token_type": "urn:ietf:params:oauth:token-type:jwt"}
```

The runtime token lasts 10 minutes: exchange again when it expires, as
long as the Supabase session is valid. A token signed by another key, an
expired one or one for another audience is refused with `invalid_grant`;
a wrong client secret with `invalid_client`.

## 3. Talk to the agent as that user

Every call with the runtime token acts as this user:

```bash
curl https://agents.example.com/v1/me -H "Authorization: Bearer $RUNTIME_TOKEN"
# {"account":{"id":"supabase:8f14e45f-..."},"kind":"account"}

curl -X POST https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer $RUNTIME_TOKEN" -H 'Content-Type: application/json' \
  -d '{"agent":"my-assistant"}'
```

Each user only lists and opens their own conversations: another user
asking for one of them by its id gets `404 conversation_not_found`, and
an agent outside `apps` answers `404 agent_not_found`. The
[conversations API](../api/api-conversations.md) covers messages, live
events and approvals.

## Without a backend

If your page calls the daemon itself, add `session` to `allowed_for`:

```yaml
      allowed_for: [token_exchange, session]
```

The page then sends the Supabase access token as it is, in
`Authorization: Bearer`, with no exchange. The user is the same
(`supabase:<id>`) and sees the same conversations. The exchange stays
the better choice when your backend also lends the user's token to your
own tools, below.

## Let your tools act as the user

When your agent's tools are your own API over MCP, declare the server
with `auth: { type: host_token }` in the agent's `app.yaml`. After the
exchange, your backend lends the user's Supabase token to it:

```bash
curl -X POST https://agents.example.com/api/apps/my-assistant/mcp/<server>/oauth-token \
  -H "Authorization: Bearer $RUNTIME_TOKEN" -H 'Content-Type: application/json' \
  -d '{"access_token":"'"$SUPABASE_ACCESS_TOKEN"'","expires_in":3600}'
```

Every tool call then carries that token, so your API applies its own
rules, such as Supabase row-level security: the agent can do only what
this user may do. The runnable
[Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product)
example does the whole path, an approval card included.

## Other providers

The steps are the same; only the issuer block changes.

| Provider | `issuer` | `jwks_url` | `audience` |
|---|---|---|---|
| Supabase | `https://<ref>.supabase.co/auth/v1` | `https://<ref>.supabase.co/auth/v1/.well-known/jwks.json` | `authenticated` |
| Auth0 | `https://<tenant>.auth0.com/` | `https://<tenant>.auth0.com/.well-known/jwks.json` | your API identifier |
| Clerk | `https://<your-frontend-api>` | `https://<your-frontend-api>/.well-known/jwks.json` | none by default: leave it out |
| Keycloak | `https://<host>/realms/<realm>` | `https://<host>/realms/<realm>/protocol/openid-connect/certs` | `account` by default, or your client id with an audience mapper |
| Okta | `https://<org>.okta.com/oauth2/default` | `https://<org>.okta.com/oauth2/default/v1/keys` | `api://default` for the `default` authorization server |

Read the exact `iss` and `aud` from one of your own tokens before you
copy a row: they must match character for character, trailing slash
included.

## Going further

- `tenant_claim: app_metadata.org_id` puts users of the same
  organization together and refuses a token without it.
- `user_id_claim` reads the user id from another claim than `sub`.
- All the fields: [Authentication](../language/22-auth.md) and the
  [API overview](../api/api-index.md).
