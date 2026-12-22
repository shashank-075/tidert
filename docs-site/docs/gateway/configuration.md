---
id: configuration
title: Gateway configuration
sidebar_label: Configuration
---

# Gateway configuration

The gateway reads its configuration from environment variables. Everything
else (providers, keys, models, routes, plans, alerts, settings) lives in its
database and is changed from the dashboard or the admin API, without a restart.

## Required

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_DATABASE_URL` | `sqlite:/data/gateway.db` for one machine, or a `postgres://` URL. Run several instances on the same PostgreSQL to scale out. |
| `TIDE_GATEWAY_MASTER_KEY` | Encrypts every provider key and alert channel. Keep it safe and never change it: stored keys cannot be read without it. |
| `TIDE_GATEWAY_ADMIN_KEY` | Signs into the dashboard and authorizes `/admin/*`. |

The quickstart's `up.sh` generates the two keys at random.

## Server

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_ADDR` | `:8002` | Listen address. |
| `TIDE_GATEWAY_TLS_CERT_FILE`, `TIDE_GATEWAY_TLS_KEY_FILE` | | Serve HTTPS directly. |
| `TIDE_GATEWAY_CORS_ALLOW_ORIGINS` | local dashboard ports | Origins allowed to call the gateway from a browser, separated by commas. Add your dashboard's. |
| `TIDE_GATEWAY_MAX_REQUEST_BYTES` | 20 MB | Largest request body. |
| `TIDE_GATEWAY_WRITE_S` | 600 | Longest response, in seconds; streams of long answers need it. |
| `TIDE_GATEWAY_TRUST_PROXY_HEADERS` | off | Set to `1` behind a reverse proxy, so that client IPs come from its headers. |
| `TIDE_GATEWAY_LOG_LEVEL` | `info` | |

## Features

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_TRACES` | off | `true` records every call as a trace. |
| `TIDE_GATEWAY_TRACES_CONTENT` | off | `true` also records the messages and tool inputs and outputs. |
| `TIDE_GATEWAY_TRACES_RETENTION_DAYS` | 7 | How long traces are kept. |
| `TIDE_GATEWAY_API_KEYS_ENABLED` | off | `1` turns on gateway API keys. |
| `TIDE_GATEWAY_MODELS_PUBLIC` | off | `1` serves `GET /v1/models` without a key. |
| `TIDE_GATEWAY_DASHBOARD_URL` | | The dashboard's address, for links in alerts. |
| `TIDE_GATEWAY_ALERTS_INTERVAL_S` | 60 | How often alert rules are checked. |

## Spend

| Variable | Default | |
| --- | --- | --- |
| `TIDE_GATEWAY_GLOBAL_COST_CAP_USD` | 0 (none) | A cap on the whole gateway's spend. |
| `TIDE_GATEWAY_GLOBAL_COST_PERIOD` | `monthly` | Or `daily`. |

## Authentication

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_AUTH_ISSUERS` | A JSON list of token issuers to trust, each with `issuer`, `jwks_url` and `audience`. The runtime is one; your identity provider can be another. |
| `TIDE_GATEWAY_SERVICE_SECRET` | A secret shared with the runtime, which sets the same variable. The runtime sends it with each call it makes for a user who came through an API key or a published agent; without it, or with another value, those calls are refused with `403` (`embed_scope`). |

## Network safety

The gateway refuses to call loopback, private and cloud metadata addresses,
so that a provider URL cannot be used to reach your internal network.

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_ALLOW_LOOPBACK` | `1` allows `127.0.0.1` and `localhost`, for a model on the same machine. |
| `TIDE_GATEWAY_ALLOWED_PRIVATE_HOSTS` | Hosts, IPs or CIDR ranges on your private network that providers may use, separated by commas. |

Metadata hosts and the `.internal` and `.local` domains stay blocked whatever
you set.

## Monitoring the gateway itself

| Variable | |
| --- | --- |
| `TIDE_GATEWAY_METRICS_TOKEN` | Serves Prometheus metrics on `GET /metrics`, behind this bearer token. |
| `TIDE_GATEWAY_METRICS_PUBLIC` | `1` serves `/metrics` without a token. |

`GET /healthz` answers while the process runs. `GET /readyz` reports whether
the database is reachable and how many provider keys are healthy:

```json
{"status": "ready", "db": true, "healthy_credentials": 5, "issues": []}
```
