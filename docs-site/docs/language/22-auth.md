---
id: auth
title: Authentication
sidebar_label: Authentication
---

# Authentication

## A runtime on your machine

With `auth.enabled` off (the default), the runtime checks no identity: it
listens on `127.0.0.1` and every local call acts as the machine's user.
This is what the quick start uses.

## A runtime others reach

Turn authentication on before the runtime listens anywhere else than
`127.0.0.1`:

```yaml
auth:
  enabled: true
  issuer: https://id.example.com          # the identity provider whose tokens it accepts
  jwks_url: https://id.example.com/.well-known/jwks.json
  audience: authenticated
```

Your product then reaches it in one of two ways, both described in
[the API](../api/api-index.md):

- **API keys** (`tided key create`), kept on your server, acting for one
  of your users with the `Runtime-User` header;
- **your users' own tokens**: the runtime trusts your identity provider
  (`auth.issuers`), and your server exchanges a user's token for a
  runtime token (`auth.token_exchange`).

At the gateway, calls made through an API key count against the key's
owner; calls made with a user's own token count against that user's plan.
[Deploy to production](../howtos/deploy-to-production.md#8-let-your-customers-in)
compares the two.

An issuer under `auth.issuers` cannot also be `auth.issuer`: the runtime
then refuses to start with `auth.issuers[0] (<id>).issuer is already auth.issuer`.

## Administrators

Some actions are reserved to administrators, such as installing an app from
a file (`tide install` answers `admin_only` otherwise). A token makes its
holder an administrator when it carries the role `admin`:

```json
{ "sub": "ops-1", "roles": ["admin"] }
```

`"permissions": ["admin"]` (or `"perms"`) works too, as does the permission
`"*"`. The runtime reads these claims from the tokens of `auth.issuer`. For
an issuer listed under `auth.issuers`, it reads them only when that entry
sets `trust_claims: true`. Add the claim for your operators in your
identity provider (an Auth0 Action, a Supabase custom access token hook, a
Keycloak mapper).

## The CLI on a secured runtime

Give the CLI a token from the identity provider the runtime trusts:

```bash
tide login --token "$TOKEN"        # or: echo "$TOKEN" | tide login, or type it when asked
tide whoami                        # who the token names, and when it expires
tide logout                        # forget it
```

`tide login` asks the runtime to accept the token before it saves it in
`~/.tide/credentials.json`. `TIDE_TOKEN`, when set, is used instead of
the saved token. When the token expires, run `tide login` with a new one.

## Install visibility, not "scope"

There's no per-user "scope" that installs a private copy of an
app for each user. Who can see and run an app is a debug/production
visibility state, tied to who installed it - see
[Install visibility](45-multi-tenant.md).
