---
id: configuration
title: Gateway configuration
sidebar_label: Configuration
---

# Gateway configuration

The gateway reads its configuration from environment variables, read once
at start. Everything else (providers, keys, models, routes, plans, alerts,
settings) lives in its database and is changed from the dashboard or the
admin API, without a restart.

This page lists every variable. Durations ending in `_S` are in seconds.
A flag is on with `1` (or `true` where the table says so).

## Required

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_DATABASE_URL` | `sqlite:/data/gateway.db` for one machine, or a `postgres://` URL. Run several instances on the same PostgreSQL to scale out. |
| `TIDE_GATEWAY_MASTER_KEY` | Encrypts every provider key and alert channel. Keep it safe and never change it: stored keys cannot be read without it. |
| `TIDE_GATEWAY_ADMIN_KEY` | Signs into the dashboard and authorizes `/admin/*`. |

The quickstart's `up.sh` generates the two keys at random;
`openssl rand -hex 32` does the same.

## Server

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_ADDR` | `:8002` | Listen address. |
| `TIDE_GATEWAY_TLS_CERT_FILE`, `TIDE_GATEWAY_TLS_KEY_FILE` | | Serve HTTPS directly, without a reverse proxy. |
| `TIDE_GATEWAY_DASHBOARD` | `auto` | `on` serves the dashboard at `/dashboard/`, from the gateway itself. `off` never serves it. `auto` serves it only when the gateway listens on this machine alone (`127.0.0.1`, `::1` or `localhost`), so a gateway open to the network does not show it unless you ask. Any other value stops the start. |
| `TIDE_GATEWAY_DASHBOARD_CONFIG` | | A JSON file served as the dashboard's `config.json` (brand, sign-in methods). Without it, the dashboard signs in with the admin key and calls this gateway. |
| `TIDE_GATEWAY_CORS_ALLOW_ORIGINS` | local dashboard ports | Origins allowed to call the gateway from a browser, separated by commas. Add your dashboard's. |
| `TIDE_GATEWAY_MAX_REQUEST_BYTES` | 20 MB | Largest request body, in bytes. |
| `TIDE_GATEWAY_READ_HEADER_S` | 10 | Longest time to read a request's headers. |
| `TIDE_GATEWAY_READ_S` | 60 | Longest time to read a whole request. |
| `TIDE_GATEWAY_WRITE_S` | 600 | Longest response; streams of long answers need it. No call to a model lasts longer. |
| `TIDE_GATEWAY_IDLE_S` | 300 | How long an idle keep-alive connection stays open. |
| `TIDE_GATEWAY_REQUEST_IDLE_S` | 120 | Not used in this version. |
| `TIDE_GATEWAY_SHUTDOWN_GRACE_S` | 15 | On stop, how long requests in progress may finish. |
| `TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS` | 4096 | Requests in flight on one HTTP/2 connection (the runtime sends many over one). |
| `TIDE_GATEWAY_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |
| `TIDE_INSTANCE_ID` | host name | Name of this instance in the admin API, to tell instances apart. |

## Behind a reverse proxy

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_TRUST_PROXY_HEADERS` | off | `1`: take the client's IP from `X-Forwarded-For` (or `X-Real-IP`) when the request comes from a trusted proxy. Without it, every client has the proxy's IP and shares its rate limit. |
| `TIDE_GATEWAY_TRUSTED_PROXIES` | loopback and private addresses | The proxies to trust, as IPs or CIDR ranges separated by commas. Set it when your proxy is on a public address. |

## Rate limits

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_PREAUTH_IP_RPS` | 200 | Requests per second from one IP, checked before the key or token. Calls from the runtime that carry `TIDE_GATEWAY_SERVICE_SECRET` are not counted. `0` turns it off. |
| `TIDE_GATEWAY_PREAUTH_IP_BURST` | 400 | Its burst. |
| `TIDE_GATEWAY_QUOTA_FLUSH_INTERVAL_S` | 5 | How often quota counters are written to the database, in seconds. Shorter loses less on a crash and writes more. |
| `TIDE_GATEWAY_USER_RPS` | 5000 | Requests per second per user, after authentication. A plan's limits ([Plans and quotas](plans-and-quotas.md)) apply on top. |
| `TIDE_GATEWAY_USER_BURST` | 10000 | Its burst. |

## Features

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_TRACES` | off | `true` records every call as a trace. |
| `TIDE_GATEWAY_TRACES_CONTENT` | off | `true` also records the messages and tool inputs and outputs. |
| `TIDE_GATEWAY_TRACES_RETENTION_DAYS` | 7 | How long traces are kept. |
| `TIDE_GATEWAY_API_KEYS_ENABLED` | off | `1` turns on gateway API keys (`sk-tide-…`). |
| `TIDE_GATEWAY_MODELS_PUBLIC` | off | `1` or `true` serves `GET /v1/models` without a key. |
| `TIDE_GATEWAY_DASHBOARD_URL` | | The dashboard's address, for links in alerts. |
| `TIDE_GATEWAY_ALERTS_INTERVAL_S` | 60 | How often alert rules are checked. |
| `TIDE_GATEWAY_ALERTS_TELEGRAM_API` | `https://api.telegram.org` | Telegram's API address, for Telegram alert channels. |
| `TIDE_GATEWAY_ANALYTICS_MAX_DAYS` | 0 (none) | Longest period, in days, a usage or analytics request may ask for. |
| `TIDE_GATEWAY_DATASETS_MAX_EVENTS_BYTES` | 0 (none) | Largest recording added to a dataset; larger ones are refused with `413`. |
| `TIDE_GATEWAY_FAILURE_VERIFY_DAYS` | 3 | A failure cause marked resolved shows as verified once it has not happened again for this many days. |

## Traces: sizing

With `TIDE_GATEWAY_TRACES=true`, traces are written in the background.

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_TRACES_QUEUE` | 4096 | Spans waiting to be written. |
| `TIDE_GATEWAY_TRACES_WORKERS` | 2 | Writers. |
| `TIDE_GATEWAY_TRACES_BATCH` | 500 | Spans written in one go. |
| `TIDE_GATEWAY_TRACES_MAX_SPANS_PER_TRACE` | 10000 | Spans kept per trace. |
| `TIDE_GATEWAY_TRACES_CONTENT_QUEUE` | 1024 | Message contents waiting to be written. |
| `TIDE_GATEWAY_TRACES_CONTENT_MAX_BYTES` | 262144 | Largest content kept per call; longer is cut. |
| `TIDE_GATEWAY_TRACES_MAX_BODY_BYTES` | 8 MB | Largest body sent to `POST /v1/traces` (OpenTelemetry). |
| `TIDE_GATEWAY_TRACES_MAX_ATTRIBUTES` | 128 | Attributes kept per span received there. |
| `TIDE_GATEWAY_TRACES_MAX_VALUE_BYTES` | 4096 | Longest attribute value kept. |
| `TIDE_GATEWAY_TRACES_MAX_EVENTS` | 128 | Events kept per span. |

## Spend

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_GLOBAL_COST_CAP_USD` | 0 (none) | A cap on the whole gateway's spend. |
| `TIDE_GATEWAY_GLOBAL_COST_PERIOD` | `monthly` | Or `daily`. |

## Prices

The gateway can compare your models' prices with public catalogs and flag
those that drifted.

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_PRICE_CATALOGS` | off | `on` uses the public catalogs (LiteLLM's price list and OpenRouter's model list). Or name them: `litellm,openrouter`, or `name=URL` for your own. |
| `TIDE_GATEWAY_PRICE_CHECK_S` | 21600 | How often prices are compared (every 6 hours). |
| `TIDE_GATEWAY_PRICE_DRIFT_PERCENT` | 5 | A difference above this percentage is flagged. |

## Authentication

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_AUTH_ISSUERS` | | A JSON list of token issuers to trust, each with `issuer`, `jwks_url` and `audience`, and optionally `roles_claim` (where the roles are, default `roles`, a dotted path works) and `admin_roles` (the roles that administer the gateway, default `["admin"]`). The runtime is one; your identity provider can be another. |
| `TIDE_GATEWAY_SERVICE_SECRET` | | A secret shared with the runtime, which sets the same variable. The runtime sends it with each call it makes for a user who came through an API key or a published agent; without it, or with another value, those calls are refused with `403` (`embed_scope`). |
| `TIDE_GATEWAY_AUTH_JWKS_URL` | | One more issuer, older form: the keys of tokens whose `iss` is `TIDE_GATEWAY_AUTH_ISSUER`. Prefer `TIDE_GATEWAY_AUTH_ISSUERS`. |
| `TIDE_GATEWAY_AUTH_ISSUER` | `tide` | The `iss` expected with `TIDE_GATEWAY_AUTH_JWKS_URL`. |
| `TIDE_GATEWAY_AUTH_ACCEPT_ISSUERS` | | Other `iss` values accepted with those keys, as a JSON list. |
| `TIDE_GATEWAY_AUTH_DISABLED` | off | `1` checks no token at all. For tests on your machine only. |
| `TIDE_INTERNAL_EVENTS_SECRET` | | Lets the gateway read the sign-out times of a TideRT auth service, so a user signed out everywhere is refused at once. |

## Calls to providers

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_PROVIDER_CONCURRENCY` | 10000 | The most calls in flight per provider, on one instance. The calls above it wait. A provider starts with room for 500 and grows on its own, so memory is used only under load. |
| `TIDE_GATEWAY_PROVIDER_BUFFER_SIZE` | 5000 | Calls waiting per provider. |
| `TIDE_GATEWAY_PROVIDER_MAX_CONNS_PER_HOST` | 10000 | Open connections per provider host. 10000 is also the maximum. |
| `TIDE_GATEWAY_PROVIDER_TIMEOUT_S` | 300 | The longest one call to a provider may last, in seconds, and the highest `response_timeout_ms` a [category](./models-and-routing.md#categories) may set. |
| `TIDE_GATEWAY_PROVIDER_CONNECT_TIMEOUT_MS` | 5000 | The longest the gateway waits to reach a provider host, DNS lookup included. A host that does not accept by then counts as a failure and the call goes to the next route. |
| `TIDE_GATEWAY_BIFROST_POOL_SIZE` | 5000 | Request objects prepared in advance, to avoid allocating under load. |
| `TIDE_GATEWAY_CREDENTIAL_CACHE_TTL_S` | 60 | How long a decrypted provider key stays cached. A rotated key is used after at most this long. |
| `TIDE_GATEWAY_APP_URL` | | Sent to OpenRouter as `HTTP-Referer`, so your app shows in its rankings. |
| `TIDE_GATEWAY_APP_NAME` | | Sent to OpenRouter as `X-Title`. |
| `TIDE_GATEWAY_CLAUDE_CODE_CLIENT_ID` | built in | OAuth client id used to refresh Claude subscription credentials, should Anthropic change it. |

## Database and usage recording

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_DB_MAX_CONNS` | two fifths of the server's `max_connections`, 200 at most | PostgreSQL connections per instance. The default lets the gateway and `gateway-modal` share one server. Lower it when more services or instances use the same database; put PgBouncer in front above about 10,000 requests per second. |
| `TIDE_GATEWAY_USAGE_WORKERS` | 8 or the CPU count | Workers writing each call's usage and cost. |
| `TIDE_GATEWAY_USAGE_QUEUE_SIZE` | 65536 | Calls waiting to be recorded. |
| `TIDE_GATEWAY_CACHE_REDIS_URL`, `TIDE_GATEWAY_QUOTA_REDIS_URL` | | Not used in this version: quotas and caches work from the database alone. The admin settings page only shows whether they are set. |

When the database does not answer and a model's settings or key are not in
memory, the call is refused with `503 Service Unavailable`, a `Retry-After`
header and the code `gateway_database_unavailable`. Nothing was sent to the
provider: the same call can be sent again.

## Network safety

The gateway refuses to call loopback, private and cloud metadata addresses,
so that a provider URL cannot be used to reach your internal network.

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_ALLOW_LOOPBACK` | `1` allows `127.0.0.1` and `localhost`, for a model on the same machine. |
| `TIDE_GATEWAY_ALLOWED_PRIVATE_HOSTS` | Hosts, IPs or CIDR ranges on your private network that providers may use, separated by commas. |

Metadata hosts and the `.internal` and `.local` domains stay blocked whatever
you set.

## Images, voice, video, decisions and realtime: `gateway-modal`

Chat and transcription are served by the gateway itself. These routes are
served by a second process, `gateway-modal`, to which the gateway forwards
them:

`/v1/audio/speech`, `/v1/audio/translations`, `/v1/images/generations`,
`/v1/images/edits`, `/v1/videos/generations`, `/v1/decisions`, `/v1/realtime`.

The image `ghcr.io/tidert/gateway` contains both binaries but starts only
`gateway`. To serve these routes, run a second container from the same image
with the command `gateway-modal`, the same `TIDE_GATEWAY_DATABASE_URL`,
`TIDE_GATEWAY_MASTER_KEY` and authentication variables, and point the
gateway at it:

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_MODAL_PROXY_URL` | `http://127.0.0.1:8003` | Where the gateway forwards those routes. Empty turns them off. |
| `TIDE_MODAL_ADDR` | `:8003` | `gateway-modal`'s listen address. |
| `TIDE_MODAL_LOG_LEVEL` | `info` | Its log level. |
| `TIDE_MODAL_DB_MAX_CONNS` | `TIDE_GATEWAY_DB_MAX_CONNS`, with the same default | Its database connections. |
| `TIDE_MODAL_AUDIO_MAX_INFLIGHT` | 5000 | Audio requests in flight. |
| `TIDE_MODAL_IMAGE_MAX_INFLIGHT` | 1000 | Image requests in flight. |
| `TIDE_MODAL_VIDEO_MAX_INFLIGHT` | 200 | Video requests in flight. |
| `TIDE_MODAL_DECISION_MAX_INFLIGHT` | 2000 | Decision requests in flight. |
| `TIDE_MODAL_REALTIME_MAX_INFLIGHT` | 500 | Realtime sessions open. |
| `TIDE_MODAL_AUDIO_UPLOAD_MAX_MB` | 100 | Largest audio upload. |
| `TIDE_MODAL_IMAGE_UPLOAD_MAX_MB` | 25 | Largest image upload. |
| `TIDE_MODAL_AUDIO_TIMEOUT_S` | 60 | Longest audio request. |
| `TIDE_MODAL_IMAGE_TIMEOUT_S` | 120 | Longest image request. |
| `TIDE_MODAL_VIDEO_TIMEOUT_S` | 600 | Longest video request. |
| `TIDE_MODAL_REALTIME_IDLE_TIMEOUT_S` | 60 | A realtime session silent this long is closed. |
| `TIDE_MODAL_REALTIME_MAX_SESSION_S` | 1800 | Longest realtime session. |
| `TIDE_MODAL_REALTIME_CLOSE_GRACE_S` | 10 | Time given to both sides to close a session cleanly. |
| `TIDE_MODAL_REALTIME_BASE_WS` | OpenAI's | Upstream WebSocket address for OpenAI-compatible realtime. |
| `TIDE_MODAL_USAGE_WORKERS` | 4 | Workers recording usage. |
| `TIDE_MODAL_USAGE_QUEUE` | 16384 | Calls waiting to be recorded. |

`gateway-modal` also reads `TIDE_GATEWAY_USER_RPS`, `TIDE_GATEWAY_USER_BURST`,
`TIDE_GATEWAY_PREAUTH_IP_RPS`, `TIDE_GATEWAY_PREAUTH_IP_BURST`,
`TIDE_GATEWAY_TRUST_PROXY_HEADERS`, `TIDE_GATEWAY_GLOBAL_COST_CAP_USD`,
`TIDE_GATEWAY_GLOBAL_COST_PERIOD` and `TIDE_GATEWAY_CREDENTIAL_CACHE_TTL_S`.

## Billing with Stripe (enterprise)

These come from the `ee/` billing module, under its own
[license](https://github.com/tidert/tidert/blob/main/LICENSE_EE.md).

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_STRIPE_SECRET_KEY` | | Your Stripe secret key. |
| `TIDE_GATEWAY_STRIPE_WEBHOOK_SECRET` | | Signing secret of the Stripe webhook. |
| `TIDE_GATEWAY_PRODUCTS` | | The products you sell, as a JSON list. |
| `TIDE_GATEWAY_STRIPE_RECONCILE_S` | 900 | How often subscriptions are compared with Stripe. |
| `TIDE_GATEWAY_BILLING_ALLOWED_ORIGINS` | `TIDE_GATEWAY_CORS_ALLOW_ORIGINS` | Origins allowed to call the billing API from a browser. |

## Monitoring the gateway itself

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_METRICS_TOKEN` | Serves Prometheus metrics on `GET /metrics`, behind this bearer token. |
| `TIDE_GATEWAY_METRICS_PUBLIC` | `1` serves `/metrics` without a token. |
| `TIDE_GATEWAY_PPROF` | `1` serves Go profiles under `/debug/pprof/`. Never in production: it reveals internals and costs CPU. |

`GET /healthz` answers while the process runs. `GET /readyz` reports whether
the database is reachable and how many provider keys are healthy:

```json
{"status": "ready", "db": true, "healthy_credentials": 5, "issues": []}
```
