# Deploying the gateway

The gateway is one Go binary. In production it runs on Linux, under
systemd or in a container.

## The binary

- From a release: the archives of the
  [releases](https://github.com/tidert/tidert/releases) carry
  `tide-gateway`, and the install script links it in `~/.local/bin`.
- As a container: `ghcr.io/tidert/gateway:<version>`.
- From source: `go build -o gateway-go ./cmd/gateway` in `gateway/`.

## Linux with systemd

```bash
# 1. A system user and the folders.
sudo useradd --system --no-create-home --shell /usr/sbin/nologin tide
sudo install -d -o tide -g tide /opt/tide-gateway /var/log/tide
sudo install -d -o root -g tide -m 0750 /etc/tide

# 2. The binary, under the name the unit starts.
sudo install -m 0755 tide-gateway /opt/tide-gateway/gateway-go

# 3. The settings, readable by the service user only.
sudo install -m 0640 -o root -g tide gateway.env /etc/tide/gateway.env

# 4. The unit.
sudo install -m 0644 deploy/systemd/tide-gateway.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now tide-gateway

# 5. Check it.
journalctl -u tide-gateway -f
curl -s http://127.0.0.1:8002/healthz
```

`gateway.env` holds at least:

```bash
TIDE_GATEWAY_ADDR=127.0.0.1:8002
TIDE_GATEWAY_DATABASE_URL=postgres://tide:CHANGE_ME@127.0.0.1:5432/gateway   # or sqlite:/var/lib/tide/gateway.db
TIDE_GATEWAY_MASTER_KEY=...        # 32 random bytes, base64url: seals the provider keys
TIDE_GATEWAY_ADMIN_KEY=...         # the dashboard's admin key
# Trust the runtime's short tokens (its JWKS):
TIDE_GATEWAY_AUTH_ISSUERS=[{"issuer":"https://agents.example.com","jwks_url":"https://agents.example.com/.well-known/jwks.json","audience":"runtime-gateway"}]
```

The database schema is applied by the gateway itself at start, before it
serves: there is no migration step to run. The unit restarts the gateway
when it fails; a restart is graceful within `TIDE_GATEWAY_SHUTDOWN_GRACE_S`.

`deploy/install-linux.sh` does steps 1 to 4 on a fresh machine.

## Containers

`deploy/quickstart/compose.yaml` at the repository root runs the runtime,
the gateway and the dashboard on one machine; its environment blocks are a
working starting point for your own.

## TLS

- If `TIDE_GATEWAY_TLS_CERT_FILE` AND `_KEY_FILE` are both set,
  the gateway calls `ListenAndServeTLS` — terminate TLS at the
  gateway directly.
- Otherwise it serves plain HTTP — put a TLS-terminating reverse
  proxy (Caddy, nginx, Cloudflare) in front and set
  `TIDE_GATEWAY_TRUST_PROXY_HEADERS=1` so the per-IP limiter
  honours `X-Forwarded-For`.

Never run plain HTTP on a public address with proxy headers trusted
unless you're 100% sure the proxy strips client-supplied XFF.

## Pre-auth IP limiter

Tuning:

- `TIDE_GATEWAY_PREAUTH_IP_RPS` — sustained rate per IP (default
  30).
- `TIDE_GATEWAY_PREAUTH_IP_BURST` — burst size (default 60).

Sized for legitimate browser bursts (multi-tab dashboards, retry
storms after a transient 5xx). Real users with shared NAT (corp,
mobile carriers) should fit under this; if they don't, raise it.

## Building for maximum performance

```bash
# Standard build.
go build -o gateway-go ./cmd/gateway

# With Profile-Guided Optimization (Go 1.21+, free +5-15 % throughput).
# See cmd/gateway/PGO.md for capturing default.pgo.
go build -pgo=auto -o gateway-go ./cmd/gateway

# Production: strip debug symbols. CGO links the token counter, for linux and macOS.
CGO_ENABLED=1 go build -pgo=auto -trimpath -ldflags="-s -w" \
    -o gateway-go ./cmd/gateway
```

## Speculative race dispatch

For latency-critical chats, set the `X-Runtime-Race-Count` request
header to fire the same prompt at N providers in parallel and return
the FIRST response (cancelling the others). Cap is 4 to bound cost.

```bash
curl -X POST https://gateway/v1/chat/completions \
  -H "Authorization: Bearer $TOKEN" \
  -H "X-Runtime-Race-Count: 2" \
  -d '{"model":"claude-sonnet-4-6","messages":[...]}'
```

p95 latency typically drops to that of the second-fastest provider
(often a major win when one upstream has a transient slowdown). Costs
~2× tokens on the racers (only the WINNER is billed for completion;
the losers' partial work is wasted upstream-side). Use sparingly — on
high-volume endpoints the 2× ratio dwarfs the latency win.

## HTTP/2

Enabled automatically:

- HTTPS path: HTTP/2 via ALPN negotiation
- HTTP path: h2c (HTTP/2 cleartext) for reverse-proxied deployments

Tuned for high concurrency:
`MaxConcurrentStreams=4096` (`TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS`),
`MaxReadFrameSize=1 MiB`. Clients that
only speak HTTP/1.1 still work — Go's wrapper handles both.

## Capacity tuning

Defaults are sized for a single instance handling **~5K req/s
sustained** and **~20K connections in flight**. The whole hot path is
lock-free; nothing in the gateway serialises beyond per-bucket atomic
rate limiters. Real ceiling per instance is the upstream LLM provider
quota, not the gateway.

### Reference numbers (all overridable via env)

| Setting | Env | Default | When to raise |
|---|---|---|---|
| sync.Pool init (no concurrency cap) | `TIDE_GATEWAY_BIFROST_POOL_SIZE` | 5000 | >5K req/s sustained: 10000 to cut GC pressure |
| HTTP/2 max concurrent streams | `TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS` | 4096 | High-fanout runtime proxies multiplexing over one h2/h2c connection |
| Usage recorder workers | `TIDE_GATEWAY_USAGE_WORKERS` | max(8, NumCPU) | >15K req/s sustained DB usage drain |
| Usage recorder queue size | `TIDE_GATEWAY_USAGE_QUEUE_SIZE` | 65536 | Longer DB maintenance or burst absorption window |
| Upstream provider max conns/host | `TIDE_GATEWAY_PROVIDER_MAX_CONNS_PER_HOST` | 10000 (also the maximum) | Never: add an instance |
| Upstream provider workers / buffer | `TIDE_GATEWAY_PROVIDER_CONCURRENCY` / `_BUFFER_SIZE` | 10000 / 5000 | Lower the first to cap memory: a provider starts at 500 and grows under load |
| Per-user RPS / burst | `TIDE_GATEWAY_USER_RPS` / `_BURST` | 5000 / 10000 | Shared dashboards behind one user |
| Per-IP RPS / burst (pre-auth) | `TIDE_GATEWAY_PREAUTH_IP_RPS` / `_BURST` | 200 / 400 | Large NAT (mobile carrier) → 1000 / 2000 |
| DB pool max conns | `TIDE_GATEWAY_DB_MAX_CONNS` | 2/5 of the server's `max_connections`, 200 at most | >10K req/s: 800 + PgBouncer |
| Read / Write / Idle timeout | `TIDE_GATEWAY_READ_S` / `_WRITE_S` / `_IDLE_S` | 60 / 600 / 300 | Long streaming responses: raise WRITE_S |
| Max request body | `TIDE_GATEWAY_MAX_REQUEST_BYTES` | 20 MB | Multi-image vision payloads exceeding 20 MB |
| systemd FD limit | unit `LimitNOFILE` | 1 048 576 | almost never |
| systemd proc limit | unit `LimitNPROC` | 65 536 | almost never |

### When you need >5K req/s on one instance

1. Bump `BIFROST_POOL_SIZE` to 10 000+
2. Bump `DB_MAX_CONNS` to 400-800 (and verify Postgres `max_connections`)
3. Put PgBouncer between gateway and Postgres if you stack instances
4. Check Linux `sysctl net.core.somaxconn` (default 4096 — raise to 65535)
5. Check `net.ipv4.tcp_max_syn_backlog` (default 1024 — raise to 8192)

### Scaling beyond ~10K req/s

The hot path is lock-free so vertical scaling stays linear. But the
upstream LLM providers (OpenAI, Anthropic, etc.) will rate-limit your
keys long before the gateway itself starts struggling. Past
~10K req/s the right move is:

- **Horizontal**: N instances behind a TCP/HTTP LB. Cluster-sync via
  Postgres LISTEN/NOTIFY already keeps cache + quota state coherent.
- **Multiple upstream credentials per provider**: declare extra rows
  in `gateway_credentials` + `gateway_routes`. Failover walks them in
  priority order automatically.
- **PgBouncer** in `transaction` pool mode in front of Postgres so 50
  gateway instances × 200 conns = 10 000 logical conns map onto a
  few hundred physical ones.

## Global cost ceiling

- `TIDE_GATEWAY_GLOBAL_COST_CAP_USD` — org-wide cap (default 0 =
  disabled).
- `TIDE_GATEWAY_GLOBAL_COST_PERIOD` — `daily` or `monthly`
  (default `monthly`).

When the running total reaches the cap, every new chat completion
returns HTTP 402 with `{"detail": {"code": "global_cap_reached", ...}}`
until the next period rollover. The check reads memory only. Every five
seconds each instance adds what it spent to its own row of
`gateway_global_cost` and reads the total of all the instances, so
together they can pass the cap by a few seconds of spending.
