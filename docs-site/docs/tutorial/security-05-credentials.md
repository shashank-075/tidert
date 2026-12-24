---
id: security-05-credentials
title: "Security 5 - Credentials vault and scopes"
sidebar_label: "Security 5: Credentials"
---

API keys, OAuth tokens, database connection strings - every real
TideRT app needs at least one secret. The naive way is to drop
them in env vars and pull them through `{{env.X}}` at compile time.
That's fine for a single-user dev daemon. The moment more than one
person or app shares a daemon, env vars stop scaling: the same
value resolves for everyone, and rotating a key means a redeploy.

The **credentials vault** is the structured alternative: every
secret lives in an encrypted store instead of baked into the
compiled bundle.

## Scopes

The schema accepts three scope values (`system_wide`,
`per_app_shared`, `per_user`) on `credential.scope`, but today only
`per_user` is actually implemented end to end: every vault entry is
stored against the user who added it (`user_id` + `provider_name`),
and the other two values compile without error but don't change
resolution - there's no system-wide or app-shared credential store
behind them yet.

Resolution for a brain is by the user and the brain's `provider`,
not by `ref`: at each turn the daemon looks up the signed-in user's
vault entry for `brain.provider` and takes the most recently
updated one. `ref`, `scope` and `credential.provider` are accepted
in the YAML but aren't consulted during lookup - if a user stores
two credentials for the same provider, whichever was saved or
edited most recently wins, regardless of which `ref` the app
declared.

```yaml
agents:
  - id: main
    brain:
      provider: deepseek
      backend: openai_compat
      credential:
        ref: deepseek_main
        scope: per_user
        provider: deepseek
```

## `credentials_schema`

`security.credentials_schema` declares what an app *expects*:

```yaml
security:
  credentials_schema:
    providers:
      - name: notion_main
        label: "Notion workspace"
        type: oauth2
        scope: per_user
      - name: stripe_secret
        label: "Stripe API key"
        type: api_key
        scope: per_user
        fields:
          - name: api_key
            type: secret
            required: true
```

Today it is only checked when the app compiles: `type`, `scope` and
each field's `type` must be known values, and a provider of type
`mcp_server` must name a server the app declares. Neither the
daemon nor the clients in this repository read it yet: no install
form is generated from it. Users add their keys in Settings ›
Credentials; an app's owner sets the keys behind `{{secret.X}}`
with `tide secret set`.

## Encryption

Every credential field is encrypted with NaCl `secretbox`
(XSalsa20-Poly1305) under a single local key,
`~/.tide/server.key` - created with `0600` permissions the
first time the daemon needs it. There's no KMS backend or
environment-variable override; the key lives on the machine
running the daemon. See
[Credentials reference → Security architecture](../reference/runtime/credentials.md#security-architecture)
for the exact format.

## Resolution at runtime

An agent whose brain declares a `credential`, a `config.api_key` or
a `config.base_url` brings its own model key. At each turn the
daemon looks up the user's vault entry for `brain.provider`. When
one exists, its key is used, even over a key written in the app; its
`base_url` fills in only when the app set none. When none exists
and the app gives no key either, the turn stops before any model
call with:

```text
runtime: this app uses your own keys but you have no deepseek credential — add one in Settings › Credentials, or turn BYOK off for this app
```

A key rotated in the vault applies from the next turn. This path is
the same regardless of which `scope` the YAML declares - see
[Scopes](#scopes) above.

The full lifecycle - OAuth refresh, the built-in provider catalog,
the credential type list - is documented in
[Credentials reference](../reference/runtime/credentials.md).

## Picking a scope today

`per_user` is the only scope with real behavior behind it right
now: each user stores and resolves their own credential for a
given provider, independent of every other user on the daemon.
Declare `per_app_shared` or `system_wide` if that's the intent
you want to record in the YAML, but don't rely on the daemon to
enforce app- or install-wide sharing yet - it resolves identically
to `per_user`.

## Going further

- Full credentials reference (credential types, the built-in
  provider catalog, OAuth flow): [Credentials](../reference/runtime/credentials.md).
- The legacy `{{secret.X}}` / `{{env.X}}` template form still works
  as a dev fallback but doesn't get the typed install-form schema:
  see the migration example in
  [Credentials → YAML reference](../reference/runtime/credentials.md#yaml-reference).
- How this fits the rest of the gate chain - credential resolution
  happens as part of turn setup, before any tool-call gate runs:
  [Security 2 - Gates](security-02-gates.md).
