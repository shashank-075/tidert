---
id: deploy-to-production
title: Deploy to production
description: Put the runtime and the gateway on a server for thousands of users, with PostgreSQL, your identity provider, per-user plans and every model call traced, step by step.
---

# Deploy to production

This page takes you from an agent that works on your machine to a service
your customers use: the runtime and the gateway on a server, PostgreSQL for
storage, your identity provider for sign-in, each customer with their own
conversations and their own plan, and every model call traced with its cost.

Every step was run as written, with the release binaries and the published
gateway image. The addresses below are those of one machine; replace them
with yours.

| Piece | Role | Address in this page |
| --- | --- | --- |
| PostgreSQL | Stores conversations, users, keys (runtime) and providers, plans, traces (gateway) | `127.0.0.1:5432` |
| Runtime (`tided`) | Runs your agents, serves your product's API | `https://agents.example.com` |
| Gateway | Holds the provider keys, applies plans and quotas, records each call | `https://gateway.example.com` |
| Your identity provider | Signs in your team and your customers | `https://id.example.com` |

## 1. Prepare PostgreSQL

One server holds two databases, one per service:

```bash
createdb -h 127.0.0.1 -U tide tide
createdb -h 127.0.0.1 -U tide gateway
```

Any PostgreSQL 14 or later works (a managed one too). Both services create
their tables at start.

## 2. Draw the secrets

Six values, drawn once and kept in your secret manager:

```bash
openssl rand -hex 32   # TIDE_GATEWAY_MASTER_KEY     encrypts the provider keys; never change it
openssl rand -hex 24   # TIDE_GATEWAY_ADMIN_KEY      signs into the gateway dashboard and /admin/*
openssl rand -hex 24   # TIDE_GATEWAY_SERVICE_SECRET shared by the runtime and the gateway
openssl rand -hex 32   # MY_BACKEND_SECRET           your backend's secret for token exchange
```

plus the PostgreSQL password and, for token exchange, the SHA-256 of your
backend's secret:

```bash
printf %s "$MY_BACKEND_SECRET" | sha256sum | cut -d' ' -f1   # MY_BACKEND_SECRET_SHA256
```

`TIDE_GATEWAY_SERVICE_SECRET` must hold **the same value on both services**.
The runtime sends it with every model call made for one of your customers,
and the gateway refuses those calls without it (see
[Troubleshooting](#troubleshooting)).

## 3. Start the gateway

The image `ghcr.io/tidert/gateway` is published for every release. It reads
its whole configuration from the environment
([Gateway configuration](../gateway/configuration.md) lists every variable):

```bash
docker run -d --name tide-gateway --restart unless-stopped -p 127.0.0.1:8002:8002 \
  -e TIDE_GATEWAY_DATABASE_URL="postgres://tide:$PG_PASSWORD@db.internal:5432/gateway?sslmode=require" \
  -e TIDE_GATEWAY_MASTER_KEY="$TIDE_GATEWAY_MASTER_KEY" \
  -e TIDE_GATEWAY_ADMIN_KEY="$TIDE_GATEWAY_ADMIN_KEY" \
  -e TIDE_GATEWAY_SERVICE_SECRET="$TIDE_GATEWAY_SERVICE_SECRET" \
  -e TIDE_GATEWAY_TRACES=true \
  -e TIDE_GATEWAY_AUTH_ISSUERS='[{"issuer":"https://agents.example.com","jwks_url":"https://agents.example.com/.well-known/jwks.json","audience":"runtime-gateway"}]' \
  ghcr.io/tidert/gateway:latest
```

- `TIDE_GATEWAY_AUTH_ISSUERS` names the runtime: the gateway accepts the
  short-lived tokens the runtime signs for each model call. `issuer` is the
  runtime's public address (`TIDE_SERVER__PUBLIC_BASE_URL` in step 4).
- `TIDE_GATEWAY_ADDR` changes the listen address (default `:8002`).
- Pin a version (`ghcr.io/tidert/gateway:v0.5.0`) rather than `latest` once
  you go live.

Check it:

```bash
curl -s http://127.0.0.1:8002/readyz
# {"db":true,"healthy_credentials":0,"issues":[],"status":"ready"}
```

Until the runtime runs, the gateway logs `Failed to refresh HTTP JWK Set ...
404` for the runtime's keys. It stops once step 4 is done.

## 4. Start the runtime

The runtime reads its config file, and every setting can also come from the
environment as `TIDE_<SECTION>__<KEY>` (double underscore between levels);
[the reference](../deployment/runtime-config.md) lists them all.
The [systemd unit](../deployment/index.md#in-production) reads them
from `/etc/tide/tide.env`; a container reads them from its environment.

```bash title="/etc/tide/tide.env"
TIDE_SERVER__PUBLIC_BASE_URL=https://agents.example.com

TIDE_DATABASE__DRIVER=postgres
TIDE_DATABASE__DSN=postgres://tide:PASSWORD@db.internal:5432/tide?sslmode=require

TIDE_AUTH__ENABLED=true
TIDE_AUTH__ISSUER=https://id.example.com
TIDE_AUTH__JWKS_URL=https://id.example.com/.well-known/jwks.json
TIDE_AUTH__AUDIENCE=authenticated

TIDE_PUBLIC_API__ENABLED=true

TIDE_AUTH__GATEWAY_TOKENS__ENABLED=true
TIDE_WORKERS__LLM__GATEWAY_URL=http://127.0.0.1:8002
TIDE_WORKERS__LLM__APP_NAMESPACE=production
TIDE_GATEWAY_SERVICE_SECRET=...

MY_BACKEND_SECRET_SHA256=...
```

| Setting | Why |
| --- | --- |
| `TIDE_SERVER__PUBLIC_BASE_URL` | The address your product and the gateway reach. The runtime signs the gateway's tokens with it as issuer, and publishes their keys at `/.well-known/jwks.json`. |
| `TIDE_DATABASE__*` | PostgreSQL instead of the local `tide.db`. |
| `TIDE_AUTH__*` | Who may operate the runtime: your team, signed in by your identity provider ([step 5](#5-sign-in-as-an-operator)). With authentication on, the runtime uses its `server` [profile](../deployment/index.md#local-or-server-profile), sized for many users. |
| `TIDE_PUBLIC_API__ENABLED` | Turns on the API your product calls (`/v1/...`) and API keys. |
| `TIDE_AUTH__GATEWAY_TOKENS__ENABLED` and `TIDE_WORKERS__LLM__GATEWAY_URL` | Every model call goes through the gateway, signed for the user it is made for. |
| `TIDE_WORKERS__LLM__APP_NAMESPACE` | Prefixes each app id the gateway sees (`production/support`), so that several environments can share one gateway. |
| `TIDE_GATEWAY_SERVICE_SECRET` | The value from step 2, the same as the gateway's. |

The runtime listens on `127.0.0.1:8000`. Put a reverse proxy with TLS in
front (Caddy, nginx, a cloud load balancer) that forwards
`https://agents.example.com` to it, and do the same for the gateway if
anything outside the machine calls it.

```bash
curl -s https://agents.example.com/health
# {"status":"ok","service":"tided"}
curl -s -o /dev/null -w '%{http_code}\n' https://agents.example.com/.well-known/jwks.json
# 200
```

If the runtime does not start, run it in the foreground to read the reason:
`tided -config /etc/tide/config.yaml run`. A bad setting stops it with one
line such as `E: config load: ...`.

## 5. Sign in as an operator

With authentication on, the CLI acts with a token from your identity
provider:

```bash
export TIDE_URL=https://agents.example.com
tide login --token "$TOKEN"
tide whoami
```

Installing an app from a file is reserved to **administrators**. A token
makes its holder an administrator when it carries the role `admin`:

```json
{ "sub": "ops-1", "roles": ["admin"], "iss": "https://id.example.com", "aud": "authenticated" }
```

(`"permissions": ["admin"]` or `"perms": ["admin"]` work too.) Add the
claim for your operators in your identity provider: an Auth0 Action, a
Supabase custom access token hook, a Keycloak mapper. The runtime reads
these claims from `auth.issuer`. For an issuer listed under `auth.issuers`,
it reads them only when that entry sets `trust_claims: true`.

Without it, `tide install` answers
`admin_only: installing from a path on the server is reserved to administrators.`

## 6. Add a provider and a model to the gateway

Sign into the gateway dashboard with `TIDE_GATEWAY_ADMIN_KEY` and follow
[Get started with the gateway](../gateway/get-started.md) steps 2 to 4, or
use the admin API, which does the same and fits a deployment script:

```bash
G=https://gateway.example.com
A="Authorization: Bearer $TIDE_GATEWAY_ADMIN_KEY"

curl -s $G/admin/providers -H "$A" -H 'Content-Type: application/json' \
  -d '{"slug":"deepseek","name":"DeepSeek","compat":"openai_compat","base_url":"https://api.deepseek.com/v1","auth_type":"api_key"}'

curl -s $G/admin/credentials -H "$A" -H 'Content-Type: application/json' \
  -d "{\"provider_slug\":\"deepseek\",\"label\":\"main\",\"raw_value\":\"$DEEPSEEK_API_KEY\"}"

curl -s $G/admin/models -H "$A" -H 'Content-Type: application/json' \
  -d '{"alias":"chat","provider_slug":"deepseek","real_model_id":"deepseek-chat",
       "cost_per_1k_input_tokens":0.00027,"cost_per_1k_output_tokens":0.0011,
       "max_context_tokens":128000,"max_output_tokens":8192}'
```

Each answers `201`. The credential is encrypted with the master key before
it is stored; it is never shown again. `alias` is the name your apps use as
`model`; `max_context_tokens` is the model's window, which the runtime reads
from the gateway's catalog. Your app's own `max_tokens` still caps it
([Context management](../language/06-context-management.md)).

```bash
curl -s https://gateway.example.com/readyz
# {"db":true,"healthy_credentials":1,"issues":[],"status":"ready"}
```

## 7. Install your app

Behind the gateway, an app names a model the gateway serves. The key is the
gateway's, so `api_key` is not read, but the compiler still asks for a
value:

```yaml title="support.yaml"
app:
  app_id: support
  name: Support
  version: "1.0.0"

runtime:
  mode: conversation
  context:
    max_tokens: 32000

agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: chat
      config:
        api_key: unused
    system_prompt: You answer the customers of an online shop briefly.
```

```bash
tide install support.yaml
# installed support (Support) v1.0.0
tide app-status support
# Status:  ready
#   ✓ compiled
#   ✓ enabled
#   ✓ model_keys
```

## 8. Let your customers in

Your product reaches the runtime from its backend, in one of two ways. Pick
by **who pays for each call at the gateway**:

| | API key + `Runtime-User` | Your users' own tokens (token exchange) |
| --- | --- | --- |
| Set up | One key, `tided key create` | Trust your identity provider, exchange each user's token |
| Each customer has their own conversations | Yes | Yes |
| The gateway counts each call against | The key's owner: every customer shares one plan | Each customer: their own plan and quotas |
| Traces show | The owner as user | The customer (`shop:alice`) |

Choose token exchange when customers have plans of their own (free and
paid), or when one customer must not be able to spend another's budget.

### With an API key

```bash
sudo -u tide bash -c 'cd /var/lib/tide && set -a && . /etc/tide/tide.env && set +a &&
  /opt/tide/tided -config /etc/tide/config.yaml key create --agent support'
```

The key is created in the database of the config you pass: run it with the
same environment as the service, or the key lands in another database and
is refused as `invalid or revoked key`. Then, from your backend:

```bash
curl https://agents.example.com/v1/conversations \
  -H "Authorization: Bearer sk_..." \
  -H "Runtime-User: customer_482" \
  -H 'Content-Type: application/json' \
  -d '{"agent":"support","message":"Where is my order?","stream":true}'
```

### With your users' own tokens

Your customers sign in with an identity provider of their own (often not
the one your team uses). Trust it in the runtime's config file:

```yaml title="/etc/tide/config.yaml"
auth:
  issuers:
    - id: shop
      issuer: https://login.myshop.com
      jwks_url: https://login.myshop.com/.well-known/jwks.json
      audience: authenticated
      subject_prefix: "shop:"
      allowed_for: [token_exchange]
      apps: [support]
  token_exchange:
    enabled: true
    clients:
      - { id: my-backend, secret_sha256: "${MY_BACKEND_SECRET_SHA256}", issuers: [shop] }
```

`${MY_BACKEND_SECRET_SHA256}` is read from the environment. An issuer
listed here cannot be the same as `auth.issuer`: the runtime refuses to
start with `auth.issuers[0] (shop).issuer is already auth.issuer`. If your
team and your customers sign in with the same provider, give your customers
their own audience or tenant in it.

Restart the runtime, then for each signed-in customer your backend
exchanges their token for a runtime token valid 10 minutes:

```bash
curl https://agents.example.com/oauth/token \
  -u "my-backend:$MY_BACKEND_SECRET" \
  -d grant_type=urn:ietf:params:oauth:grant-type:token-exchange \
  -d subject_token_type=urn:ietf:params:oauth:token-type:jwt \
  -d subject_token="$CUSTOMER_TOKEN"
# {"access_token":"eyJ...","expires_in":600,"token_type":"Bearer",...}

curl https://agents.example.com/v1/me -H "Authorization: Bearer $RUNTIME_TOKEN"
# {"account":{"id":"shop:alice"},"kind":"account"}
```

[Use your existing users](use-your-existing-users.md) gives the values for
Supabase, Auth0, Clerk, Keycloak and Okta.

## 9. Check that it works

Send a message as a customer, then read the call in the gateway:

```bash
curl -s "https://gateway.example.com/admin/traces?limit=1" -H "$A"
# {"items":[{"app_id":"production/support","user_id":"shop:alice","cost_usd":0.0177,...}],...}
```

- Each customer lists only their own conversations; opening another
  customer's conversation answers `404`.
- With an API key, `user_id` is the key's owner; with token exchange, the
  customer.
- Plans and quotas per customer: [Plans and quotas](../gateway/plans-and-quotas.md).

## 10. Grow

Every setting used above, and all the others, are in the
[Runtime configuration reference](../deployment/runtime-config.md) and
[Gateway configuration](../gateway/configuration.md). Images, voice, video,
decisions and realtime need the gateway's second process,
[`gateway-modal`](../gateway/configuration.md#images-voice-video-decisions-and-realtime-gateway-modal).


- **Several runtimes.** Point them at the same PostgreSQL
  (`TIDE_DATABASE__DRIVER=postgres`) behind your load balancer.
- **Several gateways.** Run them on the same PostgreSQL database; alerts are
  sent once whatever the number of gateways.
- **Updates.** [Updating without cutting a turn](../deployment/index.md#updating-without-cutting-a-turn):
  a runtime asked to stop first lets the turns in progress finish, which can
  take as long as the slowest model call.
- **Watch it.** The gateway's `/readyz` and its dashboard (Traces, Monitor,
  [Alerts](../gateway/operate.md)); the runtime's `/health`.

As an order of size, on one 16 GB machine with a test model answering at
once, 2,000 customers sending a message each, 200 at a time, were all
answered: 95% within 1.6 s, with the runtime at 370 MB, the gateway at
320 MB and PostgreSQL at 200 MB. Real models answer in seconds; your
provider's rate limits and your plans then set the pace.

## Troubleshooting

| What you see | Cause and fix |
| --- | --- |
| Messages from customers retry (`turn.retry`, `provider_refused`) then fail; the gateway logs `403` on `/v1/chat/completions` | `TIDE_GATEWAY_SERVICE_SECRET` is missing on one side or differs. Set the same value on the runtime and the gateway, restart both. |
| `tide install` answers `admin_only` | Your token has no `admin` role ([step 5](#5-sign-in-as-an-operator)). |
| The runtime does not start after adding `auth.issuers` | The same issuer is also `auth.issuer`. Run `tided -config ... run` in the foreground to read the line. |
| `invalid or revoked key` with a key you just created | The key was created with another config or environment, so in another database. |
| The gateway logs `Failed to refresh HTTP JWK Set ... 404` | The runtime is not started, `TIDE_AUTH__GATEWAY_TOKENS__ENABLED` is off, or the `jwks_url` in `TIDE_GATEWAY_AUTH_ISSUERS` is not the runtime's public address. |
| The runtime logs `auth: revocation feed not read ... 404` every 30 seconds | It looks for a revocation list next to your identity provider's keys; a provider that has none answers 404. Sign-ins keep working; tokens expire on their own. |
| `{"error":{"code":"restarting",...}}` | The runtime is starting or stopping; send again after `retry_after_seconds`. |
