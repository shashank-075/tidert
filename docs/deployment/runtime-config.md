---
id: runtime-config
title: Runtime configuration reference
description: Every setting of the runtime's config file, with its default, what it changes, and the environment variable that sets it.
---

# Runtime configuration reference

The runtime (`tided`) reads one config file, `~/.tide/config.yaml` after
the installer, or the file passed with `tided -config FILE`. This page lists
every setting it reads, section by section. A setting you leave out keeps
its default.

## How a value is read

- **The environment wins.** Any single value can be set as
  `TIDE_<SECTION>__<KEY>`, upper case, with a double underscore between
  levels: `server.port` is `TIDE_SERVER__PORT`, `auth.gateway_tokens.enabled`
  is `TIDE_AUTH__GATEWAY_TOKENS__ENABLED`. Lists and maps (such as
  `auth.issuers`) go in the file.
- **The file can read the environment.** `${NAME}` is replaced by the
  variable `NAME`, `${NAME:-default}` falls back to `default`. A `${NAME}`
  with no default that is unset or empty stops the start, so a secret is
  never silently empty. Quote it (`"${NAME}"`) when the value may hold `:` or
  `#`; `$${NAME}` writes `${NAME}` as is.
- **Durations** are written `30s`, `5m`, `1h15m`. **Sizes** are plain
  numbers of bytes unless the name says otherwise (`_mb`).
- **A wrong value stops the start** with one line, `E: config load: ...`.
  Run `tided -config FILE run` in the foreground to read it.
- **Two profiles.** `server.profile` sizes the runtime for a laptop
  (`local`) or a server (`server`). The defaults below are the `server`
  ones; [Local or server profile](index.md#local-or-server-profile) lists the
  settings whose `local` default is smaller.

`~/.tide` below is the data folder: `-data DIR`, or `.tide` in the home
folder of the user that runs the runtime.

## `server`

| Setting | Default | What it does |
| --- | --- | --- |
| `server.host` | `127.0.0.1` | Address the API listens on. With `auth.enabled` off, the runtime refuses any address but a loopback one. |
| `server.port` | `8000` | Port the API listens on. |
| `server.profile` | (from auth and cloud) | `local` or `server`: the sizing defaults. Unset, `local` when `server.cloud` and `auth.enabled` are both off. Any other value stops the start. |
| `server.public_base_url` | | The address your product and the gateway reach, such as `https://agents.example.com`. Used in links the runtime writes, as the issuer of the tokens it signs for the gateway and for token exchange, and to publish their keys at `/.well-known/jwks.json`. Set it in production, with `auth.enabled` on: with authentication off, the runtime answers anyone who comes through this address. |
| `server.web_base_url` | | The address of your web front end, when it differs from `public_base_url`. Used for links a person opens in a browser (connector sign-ins). |
| `server.cloud` | `false` | Marks a host shared by many tenants: workspace rules are added to every agent, built-in apps are re-installed at each version, and commands get resource limits (cgroups). |
| `server.sandbox_network_apps` | all apps | On a server with authentication, agents' commands run in a sandbox that keeps them off private addresses. Listing app ids here lets only those apps' commands reach the internet; `*` means all. |
| `server.workdir_quota` | off | Any value turns it on: each workspace under `~/.tide/workdirs/<owner>/<id>` gets its own filesystem project id (Linux, XFS or ext4 with project quotas), so you can cap its size with `xfs_quota` or `setquota`. The runtime sets no size itself. |
| `server.read_timeout` | `30s` | Longest time to read a request. |
| `server.write_timeout` | `30s` | Longest time to write a response that is not a stream. |
| `server.handler_timeout` | `10m` | Longest time one request may run. |
| `server.shutdown_timeout` | `30s` | On stop, how long the runtime waits for open requests and for its writes to reach the disk. |
| `server.turn_drain_timeout` | `1m` | On stop, how long turns in progress may run to their end before they are cut. A turn waiting for a person does not hold the stop. |
| `server.cors_origins` | local dev ports 3000, 5173, 5174 | Browser origins allowed to call the API. Add your web app's origin. |

## `socketio`

The live connection used by web clients (Socket.IO).

| Setting | Default | What it does |
| --- | --- | --- |
| `socketio.ping_interval` | `25s` | How often the server pings a client. |
| `socketio.ping_timeout` | `20s` | How long it waits for the answer before it closes the connection. |
| `socketio.max_http_buffer_size` | `1000000` | Largest message, in bytes. |
| `socketio.connect_timeout` | `45s` | How long a client has to finish connecting. |
| `socketio.redis_url` | | A Redis address (`redis://host:6379/0`). With several runtimes behind one load balancer, it lets an event reach a client connected to another runtime. |

## `database`

| Setting | Default | What it does |
| --- | --- | --- |
| `database.driver` | `sqlite` | `sqlite` for one runtime, `postgres` for several sharing one database. `mysql`, `sqlserver` and `oracle` are also accepted. |
| `database.dsn` | `~/.tide/tide.db` | Where the database is. For SQLite a file path; a relative path is relative to the folder the runtime starts in. For PostgreSQL `postgres://user:password@host:5432/tide?sslmode=require` or `host=... user=... dbname=...`. |
| `database.max_open_conns` | `25` | Connections open at most. |
| `database.max_idle_conns` | `5` | Connections kept open while idle. |
| `database.conn_max_lifetime` | `5m` | A connection older than this is replaced. |
| `database.log_level` | `warn` | Database log: `silent`, `error`, `warn` or `info`. |

## `sessions`

Conversations are written to disk as an append-only log under
`sessions.root`. The other settings tune how fast and how safely.

| Setting | Default | What it does |
| --- | --- | --- |
| `sessions.root` | `~/.tide/sessions` | Folder of the conversation logs. Put it on a durable disk. |
| `sessions.num_shards` | `32` | Writers working in parallel; each conversation always goes to the same one. |
| `sessions.queue_cap_per_shard` | `16384` | Events waiting to be written, per writer. When full, the write waits. |
| `sessions.batch_max` | `500` | Events written in one go at most. |
| `sessions.flush_interval` | `25ms` | Longest wait before waiting events are written. |
| `sessions.fd_cache_per_shard` | `512` | Log files kept open per writer. |
| `sessions.sync_parallel` | `32` | Files synced to disk at the same time. |
| `sessions.per_sid_quota_pct` | `12` | Share of a writer's queue (in %) one conversation may fill while the queue is more than half full, so one busy conversation cannot hold up the others. |
| `sessions.fsync` | `true` | Sync each batch to disk before it counts as written. Off is faster and loses the last events on a power cut. |
| `sessions.max_states_in_memory` | `100000` | Conversations kept in memory. Beyond, some are dropped from memory; their log stays on disk and is read again when needed. |
| `sessions.state_idle_evict_after` | `30m` | A conversation idle this long is dropped from memory. |
| `sessions.eviction_interval` | `1m` | How often idle conversations are looked for. |
| `sessions.subscriber_queue_size` | `1024` | Events waiting for one live listener (a client following a conversation). |
| `sessions.subscriber_max_slow_drops` | `100` | Not used in this version. |
| `sessions.instance_id` | random | Name of this runtime in the events it sends (`instance_id`), to tell runtimes apart. |
| `sessions.capabilities` | | Labels sent with each event (`capabilities`), for your own clients. |

## `apps`

| Setting | Default | What it does |
| --- | --- | --- |
| `apps.root` | `~/.tide/apps` | Folder where installed apps are kept. |
| `apps.install` | | App folders installed at every start, before anything else. Each folder is named after its `app_id` (`apps/support/app.yaml` for `app_id: support`). Use it to deploy apps from your repository: change the folder, restart. If one does not compile, the runtime stops with `declared app not installed`. |
| `apps.channel` | | `server` re-installs the built-in apps when their version changes. Also stops the runtime from offering live previews of dev servers that agents start. |
| `apps.admin_only` | a few built-in apps | App ids that only administrators see and run. Setting it replaces the built-in list. |
| `apps.env.all` | `false` | Lets apps read every environment variable of the runtime with `{{env.NAME}}`. |
| `apps.env.allow` | | Environment variables apps may read with `{{env.NAME}}`. Others stay empty. Prefer [app secrets](../language/01-getting-started.md) (`{{secret.NAME}}`). |
| `apps.catalog` | | Not used in this version. |
| `apps.retired_models[].from` | | Not used in this version. |
| `apps.retired_models[].to` | | Not used in this version. |

## `modules`

| Setting | Default | What it does |
| --- | --- | --- |
| `modules.enabled` | all | Keep only these [modules](../reference/modules/index.md). Empty means all. |
| `modules.disabled` | | Never these. `[bash]` on a host where the command sandbox cannot run: agents then run no commands, and the sandbox is not required. |

## `runtime`

Limits that apply to every app. An app sets its own under its
`runtime:` block; these only bound them.

| Setting | Default | What it does |
| --- | --- | --- |
| `runtime.max_turns` | `200` | Read and shown by `GET /api/daemon/config`, but not applied in this version: a turn takes up to 500 tool steps, or an agent's own `max_tool_iterations`. |
| `runtime.max_consecutive_failures` | `8` | Read and shown by `GET /api/daemon/config`, but not applied in this version: failing tool calls do not stop a turn by themselves. |
| `runtime.tool_timeout` | `1h` | Longest one tool call may run. |
| `runtime.turn_idle_timeout` | `1h15m` | A turn with no model round and no tool result for this long is stopped. Raise it for agents running long builds or scans. |
| `runtime.max_concurrent_turns_global` | `4096` | Turns running at the same time on this runtime. Over it, a turn waits for a slot. `0` = no cap. |
| `runtime.max_concurrent_turns_per_app` | `4096` | The same, per app, so one app cannot take every slot. |
| `runtime.max_concurrent_turns_per_user` | `32` | The same, per end user. |
| `runtime.max_concurrent_llm_calls` | `0` | Model calls in flight on the whole runtime. `0` = no cap. Set it to stay under a provider's rate limit. |
| `runtime.max_agent_depth` | | Deepest chain of sub-agents. Tightens each app's `runtime.sub_agents`. |
| `runtime.max_agents_per_session` | | Sub-agents one conversation may start in all. |
| `runtime.max_call_app_depth` | `4` | Read and shown by `GET /api/daemon/config`, but not applied in this version: an app does not call another app. |
| `runtime.agent_message_max_hops` | `8` | Longest chain of `ask_agent` messages (A asks B, B asks C…), so two agents cannot keep asking each other. |
| `runtime.agent_message_timeout` | `30m` | How long an `ask_agent` may stay unanswered before the asker is told it timed out. `0` = never. |
| `runtime.streaming` | `true` | Stream model output as it is written. |
| `runtime.title_provider` | | Provider of the model that names conversations; set it with `title_model`. Empty, or for an app on its own keys: the conversation's model. |
| `runtime.title_model` | | That model. |
| `runtime.token_count_workers` | `4` | Background workers that count tokens. |
| `runtime.summary_workers` | `8` | Background workers that write summaries for compaction. |
| `runtime.context` | | Context and memory settings for every app, by name (`recall: true`, `summary_max_tokens: 2048`). [The list](../language/06-context-management.md#daemon-settings-config-file-or-environment). An unknown name stops the start. |

The `runtime.*` limits above and `logging.*` can also be changed while the
runtime runs, by an administrator, through `PATCH /api/daemon/config` (`GET` reads them).

## `workers`

### `workers.llm`

How the runtime calls models.

| Setting | Default | What it does |
| --- | --- | --- |
| `workers.llm.gateway_url` | | Your [gateway](../gateway/gateway-index.md). Set, every model call goes through it, and apps name models the gateway serves. |
| `workers.llm.app_namespace` | | Prefix of each app id the gateway sees (`production/support`), so several environments can share one gateway. |
| `workers.llm.experiment` | | Sent with each model call as `X-Runtime-Experiment`, to compare runs in the gateway's traces. |
| `workers.llm.experiment_variant` | | Sent as `X-Runtime-Variant` next to it. |
| `workers.llm.concurrency` | `4096` | Model calls in flight at once. |
| `workers.llm.buffer_size` | `16384` | Streaming buffer per call, in bytes. |
| `workers.llm.per_provider_concurrency` | | The same per provider, lower-case name: `{ollama: 64, anthropic: 200}`. |
| `workers.llm.per_provider_buffer` | | The buffer size per provider. |
| `workers.llm.client_retries` | `3` | Retries of a call that failed for a reason worth retrying (a provider's 5xx, a rate limit). All tries share one deadline. |
| `workers.llm.client_timeout` | `1m` | That deadline. Raise it for reasoning models that think for minutes. |
| `workers.llm.decision_model` | `clef-flash` | Model the [`decide` module](../reference/modules/decide.md) asks through the gateway. |
| `workers.llm.decision_timeout` | `4s` | How long it waits for it. |
| `workers.llm.count` | `1` | `0` turns model calls off. |
| `workers.llm.separate` | `false` | Run model calls in a separate process (`tide-worker-llm`) instead of inside the runtime. |
| `workers.llm.binary_path` | next to `tided` | That process's binary. |
| `workers.llm.start_timeout` | `15s` | Separate process: how long it has to start. |
| `workers.llm.stop_timeout` | `10s` | Separate process: how long it has to stop. |
| `workers.llm.backoff_min` | `500ms` | Separate process: first wait before a restart. |
| `workers.llm.backoff_max` | `30s` | Separate process: longest wait between restarts. |
| `workers.llm.max_failures` | `5` | Separate process: failed health checks before it is restarted. |
| `workers.llm.health_every` | `5s` | Separate process: how often its health is checked. |

### `workers.embeddings`

A local model that turns text into vectors, for tool search and knowledge
bases. It runs as its own process (`tide-worker-embeddings`, about 430 MB of
memory) and downloads its model (multilingual-e5-base, 279 MB) on first use,
from a pinned revision checked against its SHA-256. `HTTPS_PROXY` and
`HF_ENDPOINT` (a mirror) are honoured. Until it is ready, and without it,
tool search ranks by keywords.

| Setting | Default | What it does |
| --- | --- | --- |
| `workers.embeddings.disabled` | `false` | Keep it off: tool search ranks by keywords, knowledge bases cannot embed documents. Saves its memory. |
| `workers.embeddings.count` | `1` | Processes to run. |
| `workers.embeddings.tool_search_model` | multilingual-e5-base | Model tool search embeds with. |
| `workers.embeddings.models_dir` | `~/.tide/models` | Folder of the models, one sub-folder per model. Without network, put the files there beforehand. |
| `workers.embeddings.model_dir` | | Older form: the folder of one model; its parent is used as `models_dir`. |
| `workers.embeddings.backend` | `auto` | `onnx` requires the model; `deterministic` uses no model (a fixed hash, for tests); `auto` uses the model when it loads. |
| `workers.embeddings.device` | `auto` | `cpu`, or a GPU: `cuda`, `directml`, `coreml`. `auto` tries the GPU of the platform and falls back to the CPU. |
| `workers.embeddings.quantized` | `false` | Use the smaller quantized model: less memory, slightly less precise. |
| `workers.embeddings.binary_path` | next to `tided` | The process's binary. |
| `workers.embeddings.start_timeout` | `30s` | How long it has to start. |
| `workers.embeddings.stop_timeout` | `10s` | How long it has to stop. |
| `workers.embeddings.backoff_min` | `500ms` | First wait before a restart. |
| `workers.embeddings.backoff_max` | `30s` | Longest wait between restarts. |
| `workers.embeddings.max_failures` | `5` | Failed health checks before a restart. |
| `workers.embeddings.health_every` | `5s` | How often its health is checked. |
| `workers.embeddings.client_timeout` | `1m` | Longest wait for one embedding request. |

### `workers.ocr`

Reading text out of scanned PDFs and images that agents receive.

| Setting | Default | What it does |
| --- | --- | --- |
| `workers.ocr.backend` | `auto` | `auto` uses `local` when `pdftoppm` and `tesseract` are installed, else nothing; `local` requires them; `http` sends each document to `endpoint`; `none` turns OCR off. |
| `workers.ocr.endpoint` | | `http` backend: the URL. The runtime POSTs the file (its own `Content-Type`) and reads the text from a JSON `text` or `result` field. |
| `workers.ocr.api_key` | | Sent as `Authorization: Bearer ...`. |
| `workers.ocr.model` | | Sent as `X-OCR-Model`. |
| `workers.ocr.languages` | | Sent as `X-OCR-Languages`, comma-separated. |
| `workers.ocr.headers` | | Other headers to send. |
| `workers.ocr.max_pages` | built-in limit | `local` backend: pages read at most per document. |
| `workers.ocr.timeout` | | `http` backend: longest wait. |

### `workers.pools`

Run some modules in separate processes (`tide-worker`), for isolation or to
spread their load. Each entry is one pool.

| Setting | Default | What it does |
| --- | --- | --- |
| `workers.pools[].id` | (required) | Name of the pool. |
| `workers.pools[].modules` | (required) | Modules it runs, such as `[filesystem, bash]`. |
| `workers.pools[].count` | `1` | Processes in the pool. |
| `workers.pools[].transport` | TCP | `unix` uses local sockets: about 2.8 times faster round trips, for modules called often. |
| `workers.pools[].env` | | Environment of the processes. |
| `workers.pools[].binary_path` | next to `tided` | The binary. |
| `workers.pools[].invoke_timeout` | | Longest one call to a module of the pool may run. |
| `workers.pools[].start_timeout` | `15s` | How long a process has to start. |
| `workers.pools[].stop_timeout` | | How long it has to stop. |
| `workers.pools[].backoff_min` | | First wait before a restart. |
| `workers.pools[].backoff_max` | | Longest wait between restarts. |
| `workers.pools[].max_failures` | | Failed health checks before a restart. |

```yaml
workers:
  pools:
    - id: fast-tools
      modules: [filesystem, bash]
      count: 2
      transport: unix
```

## `auth`

Who may call the runtime. [Authentication](../language/22-auth.md) explains
the model; [Deploy to production](../howtos/deploy-to-production.md) sets it
up end to end.

| Setting | Default | What it does |
| --- | --- | --- |
| `auth.enabled` | `false` | Check identities. Off, every call acts as the machine's user and the runtime listens on loopback only. |
| `auth.issuer` | | Your identity provider: must equal the `iss` of its tokens. Its tokens' `roles` and `permissions` count ([administrators](../language/22-auth.md#administrators)). |
| `auth.jwks_url` | | Where its public keys are. A token signed by an unknown key makes the runtime read them again. |
| `auth.audience` | | Must be in the tokens' `aud`. |
| `auth.user_id_claim` | `sub` | Claim holding the user id. |
| `auth.jwks_refresh_interval` | `24h` | How often the keys are read again anyway. |
| `auth.jwks_failure_backoff` | `30s` | Wait before trying again after the keys could not be read. The runtime starts without the keys of a provider that is away, and refuses its tokens until they are read. |
| `auth.jwt_leeway` | `1m` | Clock difference tolerated on a token's times. |
| `auth.service_url` | | A TideRT auth service. Set, the runtime forwards `/auth/*` to it. |
| `auth.dev_mode` | `false` | Lets requests with no token through, as an anonymous user. For tests on your machine only, never on a server. |

### `auth.issuers`

Identity providers trusted besides `auth.issuer`, typically your product's,
for your customers. One entry per provider. An issuer here cannot also be
`auth.issuer`.

| Setting | Default | What it does |
| --- | --- | --- |
| `auth.issuers[].id` | (required) | Name in logs, errors and `token_exchange.clients[].issuers`. |
| `auth.issuers[].issuer` | (required) | Must equal the tokens' `iss`. |
| `auth.issuers[].jwks_url` | (required) | Its public keys (RS256 or ES256), over HTTPS. |
| `auth.issuers[].audience` | | When set, must be in the tokens' `aud`. |
| `auth.issuers[].user_id_claim` | `sub` | Claim holding the user id. |
| `auth.issuers[].subject_prefix` | | Prefix of its users' ids (`shop:` + sub), so they are never taken for another provider's. |
| `auth.issuers[].tenant_claim` | | Dotted path of the claim holding the user's organization (`app_metadata.org_id`). Set, a token without it is refused. |
| `auth.issuers[].trust_claims` | `false` | Let its tokens' `roles`, `permissions`, plan and scopes count. Off, only identity claims are read. |
| `auth.issuers[].allowed_for` | | What its tokens may do: `session` (call the API directly), `token_exchange` (be exchanged by your backend). |
| `auth.issuers[].apps` | | The only apps its users may use. |

### `auth.token_exchange`

Lets your backend trade a user's token for a runtime token
([Use your existing users](../howtos/use-your-existing-users.md)).

| Setting | Default | What it does |
| --- | --- | --- |
| `auth.token_exchange.enabled` | `false` | Turn on `POST /oauth/token`. |
| `auth.token_exchange.issuer` | `server.public_base_url` | `iss` of the tokens it signs. |
| `auth.token_exchange.audience` | `tide` | Their `aud`. |
| `auth.token_exchange.token_ttl` | `10m` | How long they live, one hour at most. |
| `auth.token_exchange.key_file` | `~/.tide/auth/exchange-signing-key.pem` | Signing key, created on first start. |
| `auth.token_exchange.clients[].id` | (required) | Your backend's client id (`-u id:secret`). |
| `auth.token_exchange.clients[].secret_sha256` | (required) | Hex SHA-256 of its secret. The secret must be random: `openssl rand -hex 32`. |
| `auth.token_exchange.clients[].issuers` | (required) | `auth.issuers` ids whose tokens it may exchange. |

### `auth.gateway_tokens`

The short-lived tokens the runtime signs for each model call through the
gateway ([Access](../gateway/access.md#runtime-tokens)).

| Setting | Default | What it does |
| --- | --- | --- |
| `auth.gateway_tokens.enabled` | `false` | Sign them, and publish their keys at `/.well-known/jwks.json`. Needed with `workers.llm.gateway_url`. |
| `auth.gateway_tokens.issuer` | `server.public_base_url` | Their `iss`: what the gateway's `TIDE_GATEWAY_AUTH_ISSUERS` names. |
| `auth.gateway_tokens.audience` | `runtime-gateway` | Their `aud`. |
| `auth.gateway_tokens.token_ttl` | `10m` | How long they live. |
| `auth.gateway_tokens.key_file` | `~/.tide/auth/exchange-signing-key.pem` | Signing key. |

The secret the gateway checks on calls made for users of an API key is not
in this file: set `TIDE_GATEWAY_SERVICE_SECRET` in the environment of both
the runtime and the gateway.

## `public_api`

| Setting | Default | What it does |
| --- | --- | --- |
| `public_api.enabled` | `false` | Turn on the API your product calls (`/v1/...`) and API keys (`tided key create`). |

## `limits`

Rates are requests per second; a burst is how many may come at once.
`0` turns a limit off; all are off by default.

| Setting | Default | What it does |
| --- | --- | --- |
| `limits.http_per_ip_rps` | `0` | Requests per second from one IP address, on the whole API. A coarse flood guard: many users behind one company NAT share it. |
| `limits.http_per_ip_burst` | `0` | Its burst. |
| `limits.per_user_rps` | `0` | Requests per second per signed-in account. |
| `limits.per_user_burst` | `0` | Its burst. |
| `limits.embed_session_rps` | `0` | New conversations per second per app and IP address, on public chat widgets. |
| `limits.embed_session_burst` | `0` | Its burst. |
| `limits.max_download_mb` | module limit | Largest file one `http.download` may write. |
| `limits.min_free_disk_mb` | `0` | Below this much free space on the data disk, downloads and other heavy writes are refused. |

## `quotas`

Limits on knowledge bases and app bundles per plan, read from the user's
token (`plan_tier`, or else `plan`). They apply only with `auth.enabled` and
at least one plan; administrators have none.

| Setting | Default | What it does |
| --- | --- | --- |
| `quotas.default_plan` | | Plan of a user whose token names no plan in `quotas.plans`. |
| `quotas.plans.<name>.knowledge_max_bases` | | Knowledge bases per user. |
| `quotas.plans.<name>.knowledge_max_docs` | | Documents per user. |
| `quotas.plans.<name>.knowledge_max_doc_bytes` | | Size of one document. |
| `quotas.plans.<name>.knowledge_max_total_bytes` | | Size of all documents. |
| `quotas.plans.<name>.knowledge_max_website_pages` | | Pages read when a website is added. |
| `quotas.plans.<name>.bundle_max_file_bytes` | | Read but not applied in this version. |
| `quotas.plans.<name>.bundle_max_total_bytes` | | Read but not applied in this version. |

For each limit, `-1` or `0` means no limit.

```yaml
quotas:
  default_plan: free
  plans:
    free: { knowledge_max_bases: 1, knowledge_max_docs: 50, knowledge_max_total_bytes: 52428800 }
    pro:  { knowledge_max_bases: 20, knowledge_max_docs: -1 }
```

## `knowledge`

The vector database every app's [`rag` module](../reference/modules/rag.md)
uses. Setting it also starts the embeddings worker.

| Setting | Default | What it does |
| --- | --- | --- |
| `knowledge.vector.type` | | `qdrant`, `postgres` (pgvector) or `elasticsearch`. |
| `knowledge.vector.dsn` | `database.dsn` | `postgres`: the database. Empty, with `database.driver: postgres`, the runtime's own; empty on any other driver, the daemon refuses to start. |
| `knowledge.vector.url` | | `qdrant` or `elasticsearch`: the address (`http://127.0.0.1:6334`). |
| `knowledge.vector.api_key` | | Their key. |
| `knowledge.vector.index_name` | | Name of the collection or index. |

## `mcp`

Connections to the [MCP servers](../language/04d-mcp.md) the apps
declare. Each user of each app gets their own connection, so what a
server keeps between calls stays theirs.

| Setting | Default | What it does |
| --- | --- | --- |
| `mcp.idle_timeout` | `30m` | Close a connection unused for this long. It reopens on the next call, and the server starts fresh. `0` keeps every connection open. A connection with a call in progress is never closed. |
| `mcp.max_local_processes` | `0` | Most local server processes open at once, `0` = no cap. Past it, the least recently used is closed. |
| `mcp.max_remote_connections` | `0` | Same, for remote servers. |

## `tool_search`

An optional decision model reorders the best results of each
[tool search](../reference/runtime/tool-search.md). Off by default. On,
every search sends its text and the candidate tools' names and
descriptions to `url`.

| Setting | Default | What it does |
| --- | --- | --- |
| `tool_search.decision.enabled` | `false` | Turn it on. |
| `tool_search.decision.url` | | A decision endpoint: your gateway's `/v1/decisions`, or another compatible one. |
| `tool_search.decision.model` | | Model at that endpoint. |
| `tool_search.decision.api_key_env` | | Name of the environment variable holding its key. The key itself never goes in the file. |
| `tool_search.decision.user_token` | `false` | Send the token the runtime signs for the user ([`auth.gateway_tokens`](#authgateway_tokens)) instead of the key, so your gateway files the request under that user. Only for your own gateway. |
| `tool_search.decision.candidates` | `20` | Best results it reorders. |
| `tool_search.decision.timeout` | `2s` | Longest wait; past it the search keeps its own order. |

## `guard`

The decision model the [guard](../language/43-guard.md) asks.

| Setting | Default | What it does |
| --- | --- | --- |
| `guard.decision.url` | | A decision endpoint, as for tool search. |
| `guard.decision.model` | | Model at that endpoint. |
| `guard.decision.api_key_env` | | Name of the environment variable holding its key. |
| `guard.decision.user_token` | `false` | Send the token the runtime signs for the user ([`auth.gateway_tokens`](#authgateway_tokens)) instead of the key, so your gateway files the request under that user. Only for your own gateway. |
| `guard.decision.timeout` | `2s` | Longest wait; past it the guard's `on_failure` applies. |

## `replay`

[Replays](../howtos/replay-a-conversation.md) of recorded conversations.

| Setting | Default | What it does |
| --- | --- | --- |
| `replay.enabled` | `true` | Accept replays. |
| `replay.max_bytes` | `0` | Largest recording a replay may upload. `0` = no cap. |
| `replay.live` | `false` | Let a replay run its tools for real (`?mode=live`). Turn it on only where the tools reach test systems. |

## `background`

Scheduled and event-driven runs (the [`scheduler` module](../reference/modules/scheduler.md),
webhooks) are handled by a companion process, `tide-background`, shipped
with the runtime.

| Setting | Default | What it does |
| --- | --- | --- |
| `background.manage` | `false` | Start and watch `tide-background` from the runtime. |
| `background.binary` | next to `tided` | Its binary. |
| `background.ops_url` | `http://127.0.0.1:8090` | Its address. The runtime calls it, and starts it there when `manage` is on. |
| `background.ops_token` | created | Token between the runtime and it. With `manage` on and none given, one is created and kept. |
| `background.public_url` | `server.public_base_url` | Public address for incoming webhooks (`https://hooks.example.com`). |
| `background.auth_url` | `auth.service_url` | Account service that issues the keys scheduled runs use. Without one, a user's token is never sent anywhere. |
| `background.service_jwt` | | A token it sends when it calls the runtime. |
| `background.pause_after_failures` | | Failed runs in a row before a schedule is paused. |
| `background.test_trigger_ttl` | | How long a test trigger stays valid. |

## `voice`

| Setting | Default | What it does |
| --- | --- | --- |
| `voice.stt_model` | | Model that transcribes speech (voice messages, dictation). |
| `voice.livekit.url` | | A LiveKit server for live voice calls with an agent. |
| `voice.livekit.api_key` | | Its API key. |
| `voice.livekit.api_secret` | | Its API secret. |
| `voice.livekit.rate` | `16000` | Audio sample rate, in Hz. |
| `voice.livekit.bitrate` | `24000` | Audio bitrate, in bits per second. |
| `voice.livekit.participants` | `2` | People in one call at most. |
| `voice.livekit.max_minutes` | `30` | Longest call. |
| `voice.livekit.join_seconds` | `60` | How long the caller has to join. |

Live calls need a runtime built with voice rooms
(`make build VOICE_ROOMS=1`); the release binaries do not include them, and
ignore `voice.livekit`.

## `oauth`

| Setting | Default | What it does |
| --- | --- | --- |
| `oauth.piece_redirect_url` | `<public_base_url>/api/oauth/mcp/callback` | Redirect address sent to the provider when a person signs in to an MCP server or connector over OAuth, for those that declare none. Register it with the provider. |

## `features`

| Setting | Default | What it does |
| --- | --- | --- |
| `features` | | Optional features, by name: `{name: true}`. The names are in [Feature gates](../versioning.md#feature-gates); any other stops the start. |

## `logging`

| Setting | Default | What it does |
| --- | --- | --- |
| `logging.level` | `info` | `debug`, `info`, `warn` or `error`. |
| `logging.format` | `tint` | `tint` (readable, in colour) or `json` (one object per line, for a log collector). |

## Environment variables outside the file

| Variable | What it does |
| --- | --- |
| `TIDE_GATEWAY_SERVICE_SECRET` | Shared with the gateway; see `auth.gateway_tokens`. |
| `TIDE_CONTEXT_<NAME>` | One [context setting](../language/06-context-management.md#daemon-settings-config-file-or-environment); wins over `runtime.context`. |
| `TIDE_SANDBOX` | `bwrap` runs agent commands in a bubblewrap sandbox (Linux); unset runs them as is. See [Security 6](../tutorial/security-06-sandbox.md). |
| `TIDE_SANDBOX_NETWORK_APPS` | With the sandbox: the only apps whose commands reach the network, comma-separated; unset lets all. |
| `TIDE_SANDBOX_PROBE_ADDR` | With the sandbox: an internal address networked commands must not reach; commands are refused if they can. |
| `TIDE_SANDBOX_LIMITS` | With the sandbox: `prlimit` options for each command, replacing `--fsize=2147483648 --nofile=4096 --core=0`. |
| `GOMEMLIMIT`, `GOGC` | Go's memory settings; replace the `local` profile's. |
| `HTTPS_PROXY`, `HF_ENDPOINT` | Used to download the embeddings model. |
