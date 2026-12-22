---
id: deployment-index
title: Deployment
---

# Deployment

How to ship TideRT apps: local installs and production hardening tips
for the app file.

## Pages

| Page | What it covers |
|------|----------------|
| [Deploy to production](../howtos/deploy-to-production.md) | The runtime and the gateway on a server, step by step |
| [Runtime configuration reference](runtime-config.md) | Every setting of `config.yaml`, its default and its environment variable |
| [Gateway configuration](../gateway/configuration.md) | Every environment variable of the gateway |
| [Production checklist](../language/36-production.md) | Harden `app.yaml` (capabilities, credentials, sandbox) |
| [Multi-tenant installs](../language/45-multi-tenant.md) | System-wide vs per-user apps |

## On your machine

1. Install TideRT ([Install](../install.md)) and start `tided`.
2. `tide install ./my-app` compiles the app and reports what is wrong.
3. `tide chat my-app`, or call it through [the API](../api/api-index.md).

## In production

A production runtime is the same binary with a config that turns
authentication on, a public address, and durable storage.
[Deploy to production](../howtos/deploy-to-production.md) does it step by
step, with PostgreSQL, the gateway, your identity provider and your
customers.

**With systemd.** `deploy/systemd/` holds a hardened unit (`tided.service`,
user `tide`, binaries in `/opt/tide`, config in `/etc/tide/config.yaml`) and
the environment file it reads (`tide.env.example`), where every setting is
`TIDE_<SECTION>__<KEY>`:

```bash
sudo useradd --system --home /var/lib/tide --shell /usr/sbin/nologin tide
sudo install -d -o tide -g tide /opt/tide /var/lib/tide
sudo install -d -o root -g tide -m 0750 /etc/tide
sudo cp ~/.local/tide/current/* /opt/tide/            # or the files of a release archive
sudo cp /opt/tide/config.example.yaml /etc/tide/config.yaml
sudo install -m 0640 -o root -g tide deploy/systemd/tide.env.example /etc/tide/tide.env   # then edit it
sudo install -m 0644 deploy/systemd/tided.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now tided
```

**With containers.** The images `ghcr.io/tidert/runtime`, `ghcr.io/tidert/gateway`
and `ghcr.io/tidert/dashboard` are published for every release.
`deploy/quickstart/compose.yaml` runs the three on one machine; start from
its environment blocks.

Whichever way:

- `TIDE_AUTH__ENABLED=true` with your identity provider ([Authentication](../language/22-auth.md)),
  before the runtime listens on anything but `127.0.0.1`;
- TLS at a reverse proxy in front, and `TIDE_SERVER__PUBLIC_BASE_URL` set to
  the public address;
- SQLite on a durable disk for one node, or `TIDE_DATABASE__DRIVER=postgres`
  with `TIDE_DATABASE__DSN` for several;
- the gateway started as in [Deploy to production](../howtos/deploy-to-production.md#3-start-the-gateway),
  `TIDE_WORKERS__LLM__GATEWAY_URL` pointing at it, and the same
  `TIDE_GATEWAY_SERVICE_SECRET` on the runtime and the gateway: without it
  the gateway refuses the calls made for users who come through an API
  key. When several
  environments share one gateway, `TIDE_WORKERS__LLM__APP_NAMESPACE`
  (`production`, `staging`) prefixes each app id the gateway sees, on
  model calls and on agent-turn traces alike (`production/assistant`).

### Local or server profile

The runtime sizes itself for where it runs. `server.profile`
(`TIDE_SERVER__PROFILE`) takes `local` or `server`; left unset, the runtime is
`local` when `server.cloud` and `auth.enabled` are both off, and `server`
otherwise. A team's own server with authentication on is therefore a `server`,
even when it is not a cloud host. Any other value stops the runtime at start.

| Setting | `server` | `local` |
| --- | --- | --- |
| `sessions.max_states_in_memory` | 100000 | 256 |
| `sessions.state_idle_evict_after` | 30m | 3m |
| `sessions.eviction_interval` | 1m | 30s |
| `sessions.queue_cap_per_shard` | 16384 | 1024 |
| `sessions.fd_cache_per_shard` | 512 | 16 |
| `workers.llm.concurrency` | 4096 | 32 |
| `workers.llm.buffer_size` | 16384 | 256 |
| `runtime.token_count_workers` | 4 | 2 |
| `runtime.summary_workers` | 8 | 2 to 4, by CPU count |

These are defaults: a value set in the config file or the environment always
wins. On a `local` runtime, Go's memory is also kept low according to the
machine's RAM: a soft limit of 192 MiB up to 5 GiB of RAM, 288 MiB up to
9 GiB, 448 MiB above, with `GOGC` at 70, 80 or 85. Setting `GOMEMLIMIT` or
`GOGC` in the environment replaces them. A `server` runtime leaves Go's memory
settings to the host.

## Updating without cutting a turn

When the runtime is asked to stop (`SIGTERM` or `SIGINT`), it lets the running
turns finish, for `server.turn_drain_timeout` at most (60 seconds), then closes.
Turns that wait for a person do not hold it back: their approval is still there
after the restart. From the first moment of the stop, a new message is refused
before it is recorded, with a `503`, the code `restarting` and `Retry-After`:
send it again, and the next process answers it.

Two things are yours to set:

- **Give it the time.** A platform that kills the process sooner cuts the
  turns. Allow the drain, `server.shutdown_timeout` (30 seconds) and a margin:

  | Platform | Setting | Its default |
  | --- | --- | --- |
  | systemd | `TimeoutStopSec=120s` (set in `deploy/systemd/tided.service`) | 90 s |
  | Docker Compose | `stop_grace_period: 2m` (set in the quickstart) | 10 s |
  | Kubernetes | `terminationGracePeriodSeconds: 120` | 30 s |

- **Retry.** Clients of the API send the message again on `503` and while the
  runtime does not answer, with the same
  [`Idempotency-Key`](../api/api-index.md#tracing-idempotency-and-limits), so a
  message is never taken twice.

A process killed outright loses no recorded message. The turn it cut is closed
with an error, and when a tool call had started without its result being
recorded, the agent is told that its outcome is unknown, so it checks before
it acts again.

## Production tips for app authors

- `tools.capabilities.default_policy: block` with explicit grants
- Declare `security.credentials_schema` for user-supplied keys
- Prefer deny lists for write / shell when the agent is read-only
- Keep secrets in `{{secret.X}}`, never inline in git
- See [YAML building blocks](../concepts/yaml-surface.md)

## Context and memory

How the daemon keeps long conversations within the model's window, and
what it brings back from earlier, is set in its config file under
`runtime.context`, for every app:

```yaml
runtime:
  context:
    recall: true
    tree: true
```

`recall` quotes earlier passages of the conversation word for word when
they are relevant. `tree` lets a compaction take a summary written in
the background, with no model call. Both are off by default. Every
setting, its environment variable and its default are listed in
[Daemon settings](../language/06-context-management.md#daemon-settings-config-file-or-environment).
An app's own `runtime.context`, in its `app.yaml`, sets its budget,
strategy and whether its memory is shared across a user's conversations.

### Exact token counts

The daemon counts every request before it sends it, with the model's own
tokenizer, and measures it against the model's window. It does so in its
own process, with no service to run and no network call: a text is
counted once, then remembered. A conversation of one million tokens
takes a few tens of milliseconds the first time, and nothing after.

This covers every model whose tokenizer is public: OpenAI, DeepSeek,
Qwen, GLM, Kimi, MiMo, Llama, Mistral, and the other models the engine
knows ([anytok](https://github.com/mbathe/anytok)).

Anthropic, Gemini, Nova and Grok publish no tokenizer. Anthropic and
Gemini models are counted by their provider's own count endpoint, in the
background, and a turn never waits for it. Until that count arrives, the
text is measured with the closest vocabulary the engine has.

The provider has the last word: if it refuses a request as too long, the
session is compacted with the strategy of the app, a summary by default,
and the request is sent again. If a provider counts more than the engine,
the daemon follows the provider.

The engine is part of the binary on Linux and macOS, for `amd64` and
`arm64`, when it is built with cgo, as the Docker images and the release
binaries are. On Windows, or without cgo, a text is taken as one token
for four bytes until the provider has counted it.

## Knowledge bases

Agents search documents through the `rag` module and the knowledge-base
API. Name your vector database once, and every app uses it:

```yaml title="config.yaml"
knowledge:
  vector:
    type: qdrant                 # qdrant, postgres or elasticsearch
    url: http://qdrant:6334      # qdrant / elasticsearch
    # api_key: ...
    # dsn: postgres://...        # postgres; empty = the runtime's database
```

| Setting | Meaning |
|---|---|
| `type` | `qdrant`, `postgres` (pgvector) or `elasticsearch` |
| `url`, `api_key` | where the Qdrant or Elasticsearch server answers |
| `dsn` | the Postgres to use; empty with `type: postgres` = the runtime's own database |
| `index_name` | Elasticsearch index prefix |

Setting it starts the embeddings worker (`workers.embeddings.count`,
1 by default then). An app can still name its own store in
`tools.modules.rag.config.backend`. Without `knowledge.vector`, the
`rag` module expects a Qdrant on `127.0.0.1:6334`.

## Traces of agent turns

`tided` sends each agent turn as an OpenTelemetry trace when the
standard OTLP variables are set:

| Variable | Value |
|----------|-------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | The collector's base URL, for example `https://logfire-eu.pydantic.dev` |
| `OTEL_EXPORTER_OTLP_HEADERS` | Headers the collector needs, for example `Authorization=<write token>` |
| `OTEL_SERVICE_NAME` | The service name in the traces (default `tide`) |

A trace is one span per turn (session, app, user, agent, status,
tokens, cost, context size and pressure, compactions, retries,
errors) with one child span per tool call (name, duration, error).
Tool arguments and results are never sent. The spans are built from
the session events off the turn's path and exported in batches; when
the collector is slow, spans are dropped, the turn never waits.
Without an endpoint nothing is subscribed.

### One trace id for the turn and its model calls

Every model call a turn makes through the gateway carries a W3C
`traceparent` header. Its trace id and parent span id are derived from
the session and the turn, the same ids the turn's span gets. The
gateway stores them with each call it records (`trace_id`,
`parent_span_id`), and `GET /admin/usage/requests?trace_id=<id>`
lists the calls of one turn with their tokens, cache, cost, provider
and errors. The header is computed in memory, so a call never waits
for it. A gateway that receives no `traceparent`, or an invalid one,
records the call as before, and the runtime works with any gateway.

Token counts are the provider's own. The gateway asks every provider
to report usage, including on streams. When a provider still sends
none (an answer cut short, a client gone, a provider that never
reports it), the gateway counts the call itself, after the request is
over, so the client never waits for it:

- for a model whose tokenizer is public, it counts the prompt it sent
  (messages, tool calls and tool definitions) and the text it received
  with that tokenizer, exactly. The call is stored with
  `usage_source = "counted"`, its span carries `gateway.usage.counted`,
  and the dashboard marks it "counted by the gateway". The count leaves
  out the few tokens the provider adds around each message;
- for a model whose maker publishes no tokenizer, nothing can count it
  exactly. The call is still billed, with a count in the nearest
  vocabulary, but it is stored with `usage_source = "estimate"`, its
  span carries `gateway.usage.estimated`, the dashboard shows its
  tokens as "not measured", and `/admin/usage/summary` returns how many
  such calls there were in `estimated_requests`.

Otherwise `usage_source` is `"provider"`. A call that is not the
provider's count never feeds the measured weight of a tool.

A sub-agent's turn joins the trace of the turn that started it: its
span hangs under that turn, and its own model calls and sub-agents
carry the same trace id. One user message is one trace, with every
sub-agent, every tool and every model call in it, however many run
at once.

The gateway exports each model call as a span when the same OTLP
variables are set on it (`OTEL_SERVICE_NAME` defaults to `gateway`).
A call that came with a `traceparent` hangs under that turn; any other
call is a trace of its own. The span covers the call and carries the
provider, model, input and output tokens (`gen_ai.*`), cache reads and
writes, billed and upstream cost, latency, attempts, the app, session,
agent and run, and the error class when it failed. Prompts and answers
are never exported. Spans are built on the usage recorder's background
workers after the call was answered and sent in batches; a slow
collector drops spans and never delays a call. The gateway works the
same with no runtime and no collector.

### Traces and sessions in the dashboard

The gateway can keep the traces itself and show them in its dashboard:
every turn as a waterfall of its sub-agents, tools and model calls,
and every session with where its money went. Turn it on on the
gateway, then point the runtime's OTLP exporter at the gateway:

| Where | Variable | Value |
|-------|----------|-------|
| Gateway | `TIDE_GATEWAY_TRACES` | `true` |
| Gateway | `TIDE_GATEWAY_TRACES_RETENTION_DAYS` | Days kept (default `7`) |
| Runtime | `OTEL_EXPORTER_OTLP_ENDPOINT` | The gateway's base URL |
| Runtime | `OTEL_EXPORTER_OTLP_HEADERS` | `Authorization=Bearer <gateway API key>` |

To keep sending the traces to another collector as well, leave the
`OTEL_EXPORTER_OTLP_*` variables on that collector and give the
gateway as a second destination:

| Where | Variable | Value |
|-------|----------|-------|
| Runtime | `TIDE_TRACE_EXTRA_URL` | The gateway's traces URL, for example `http://gateway:8002/v1/traces` |
| Runtime | `TIDE_TRACE_EXTRA_HEADERS` | `Authorization=Bearer%20<gateway API key>` (same format as `OTEL_EXPORTER_OTLP_HEADERS`) |

Each destination has its own queue, so a slow one drops its own spans
and never delays the other or the turn. The standard headers are never
sent to the second destination.

`POST /v1/traces` takes OTLP exports (protobuf or JSON, gzip) from any
caller allowed to chat, and the gateway adds its own model calls to the
same store. Spans are written by background workers from a bounded
queue (`TIDE_GATEWAY_TRACES_QUEUE`, `_WORKERS`, `_BATCH`) that drops
spans when full, so a model call never waits for the store. On Postgres
the spans live in one partition per day and an expired day is dropped
whole; on SQLite expired rows are deleted. Attribute count and size are
capped (`TIDE_GATEWAY_TRACES_MAX_ATTRIBUTES`, `_MAX_VALUE_BYTES`), as are
the events kept per span (`_MAX_EVENTS`, 128 by default: the runtime marks
context measurements, compactions and summaries on its turns) and an
export's size (`_MAX_BODY_BYTES`). Prompts and answers are not stored unless
`TIDE_GATEWAY_TRACES_CONTENT=true`: then the gateway keeps what each model
call received and answered, for the traces' retention, so the dashboard can
show it in the call's card. A background worker writes it from a bounded
queue (`_CONTENT_QUEUE`, 1024) that drops when full, never on the request
path, and cuts each side at `_CONTENT_MAX_BYTES` (256 KiB). Turn it on only
where storing your users' prompts is acceptable.

The dashboard's analytics answer any period, up to everything the gateway
recorded: they read the database in the background and never touch the
request path. To bound how far back a query may reach, set
`TIDE_GATEWAY_ANALYTICS_MAX_DAYS` (no bound by default). Traces are kept
`TIDE_GATEWAY_TRACES_RETENTION_DAYS` days (7 by default, `0` keeps them
forever); the trace list says so, and the dashboard offers windows up to it.

Every statistics endpoint (`/admin/usage/*`, `/admin/traces/stats`,
`/admin/traces/tools`, `/admin/traces/failures`, `/admin/feedback/summary`,
`/admin/experiments`) takes a period: `from` and `to` (RFC 3339, a day
such as `2026-12-01` with the `to` day included, or Unix milliseconds), or
`days` or `hours` counted back from now. The traces' statistics answer the
period they covered and `kept_from_ns`, the oldest moment still kept. Each
dashboard page has one period control: a preset or any interval, and the
cards compare it with the period of the same length just before. A share,
such as the failure rate, moves in points. Below a few events, a card says
it has too few to compare, and a period older than the traces kept says it
has no earlier data. To compare a week with the week before, keep traces at
least 14 days.

To compare two versions of an agent, tag its model calls with an
experiment and a variant: a runtime sets `TIDE_LLM_EXPERIMENT` and
`TIDE_LLM_EXPERIMENT_VARIANT` (any other client sends the
`X-Runtime-Experiment` and `X-Runtime-Variant` headers). A runtime also
sends its version (`X-Runtime-Version`) with every call. The dashboard's
Experiments page then compares the variants side by side (cost per message,
cache, peak context, latency, errors, conversation by conversation) and
draws each version's cost per message day by day.

To learn which answers your users found bad, have your application send
their ratings to `POST /v1/feedback` with the user's own token:

```json
{"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "score": -1, "comment": "It wrote to the wrong person"}
```

`score` is `-1`, `0` or `1`, and a rating needs a score or a comment.
Instead of `trace_id`, send `session_id` to rate the latest message of a
conversation. A user can only rate their own traces: any other trace
answers 404. The gateway records who sent the rating, the conversation and
the application, taken from the trace. In the dashboard, the Traces page's
Feedback tab lists the bad ratings nobody has reviewed yet. Reviewers mark
them reviewed, label them (for example "wrong recipient") and add their
own notes from a trace's Feedback tab, on the whole trace or on one step.

### Datasets

A dataset is a set of past conversations frozen as test cases, to replay
them later on a new runtime version, model or prompt and compare the
results. Add a conversation from the dashboard (a trace, a session, a
failure or a bad rating) or with `POST /admin/datasets/{id}/cases`.

The gateway freezes what it kept of the conversation when it is added: one
turn per trace, each with the user's message, the tools the agent called
with their arguments and results, and its answer (format `tide.case.v1`).
It reads them from the model calls' content, so this works for any agent
framework whose calls go through the gateway, and needs
`TIDE_GATEWAY_TRACES_CONTENT=true`. Calls a runtime makes on its own
(compactions, titles) are left out. A case says which parts are missing,
for example a call cut at `_CONTENT_MAX_BYTES`. A runtime can also upload
its own recording of the conversation (its session events, one JSON object
per line), which a replay prefers.

| Variable | Value |
|----------|-------|
| `TIDE_GATEWAY_DATASETS_MAX_EVENTS_BYTES` | Largest runtime recording accepted for a case, in bytes (no limit by default) |

### Replays

:::note Enterprise feature
Replaying a whole dataset (the Replays page, `tided eval` and `tided eval-runner`) is an enterprise feature: free to read and try in development, a TideRT Enterprise subscription in production. Replaying one conversation is open source. See [Licensing](https://github.com/tidert/tidert/blob/main/LICENSING.md).
:::

The dashboard's Replays page plays a dataset again on another version of an
agent and sets each message beside its original: cost, input tokens, the
largest context of its model calls, time, model calls, compaction, cache
reads, and how often each tool ran (from the runtime's traces). Press Replay on a dataset, pick the model,
how tools answer (from the recording, or for real on a runtime that allows
it), which messages (from message N, the conversation then starting with the
original's history before it), and a budget. A cost forecast is
shown before anything starts: the original's tokens at the model's prices,
or at the cost per token the gateway measured for the original. It is a
forecast, labelled so; what the replay really cost is measured as it runs.

The gateway never calls a runtime. A run waits until a runner next to the
runtime under test takes it (`tided eval-runner`, see
[Replay a conversation](../howtos/replay-a-conversation.md#run-replays-from-the-dashboard)).
The runner reports each conversation as it starts, so the page follows the
run live, and reads the run's spend before each message: the run stops at
its budget, or when someone presses Stop. Each replay and its original also
join the experiment `eval-ID`.

The runner authenticates with an API key holding the `evals:run` scope,
which reaches only `/v1/evals/*`: it claims runs, reads their cases and
reports results.

### Alerts

The dashboard's Alerts page tells your team when something needs a look.
A rule watches one of four things over a window: failed steps, problems
agents report with `report_problem`, users' bad ratings, or spend. When it
crosses its threshold, the gateway posts to the rule's channel once. While
it stays over, the gateway posts again only for new reports or ratings, or
every `repeat_minutes` if you set it. It posts a last time when the value
is back under. Each message names the rule, the value and up to three of
the records behind it (trace, user, app), with links to the dashboard.

Channels are Slack (incoming webhook URL), Telegram (bot token and chat id)
or any URL that takes a JSON POST. Their URL or token is encrypted with
`TIDE_GATEWAY_MASTER_KEY` and never shown again. **Send a test** checks a
channel, and the page lists every alert sent with what the channel answered.

| Variable | Value |
|----------|-------|
| `TIDE_GATEWAY_ALERTS_INTERVAL_S` | How often rules are checked, in seconds (default `60`; `0` checks only on **Check now**) |
| `TIDE_GATEWAY_DASHBOARD_URL` | The dashboard's address, for the links in alerts |
| `TIDE_GATEWAY_ALERTS_TELEGRAM_API` | Telegram's API address (default `https://api.telegram.org`) |

Rules are checked in the background, never on a model call. Gateways
that share a database claim each change of state, so a team is told once
however many gateways run. Spend rules work without traces; the other
kinds need `TIDE_GATEWAY_TRACES=true`.

For administrators:

- `X-Runtime-Prompt-Cache: off` on a chat request asks the gateway to add
  no prompt-cache marker. Without it, a call to a model that only caches
  marked prompts (Claude) gets its stable prefix and last message marked.
  The runtime sends it on one-shot calls (summaries, session titles),
  which nothing reads back.
- `GET /admin/traces` lists traces newest first, 50 a page
  (`limit`, `before` = the previous page's `next_cursor`), filtered by
  `app_id`, `session_id`, `errors=true` or `hours`, with each trace's
  span count, errors and cost.
- `GET /admin/traces/{trace_id}` returns every span of one trace.
- `GET /admin/traces/tools` (`hours`, `app_id`) sums up how agents use
  each tool, from the agent-turn traces: calls (direct, or reached
  through `execute_tool`), turns, sessions and users, calls per turn and
  the turns where one tool ran 5 or more times, failures grouped by
  message, how often the agent called a failed tool again, calls a
  person declined or that had no result when their turn ended, what its
  calls added to the next model call's input (`next_input`: the next
  call's input tokens minus the previous call's, as the provider counted
  them; measured one by one only for a call that ran alone between two
  model calls, as a group otherwise, and not at all across a compaction),
  timings (time spent waiting for approval kept apart),
  the tools called right before and after, and a trend. `discovery`
  holds the tool searches, what they looked for, the tools reached
  through a search and the tool names agents invented. `findings` lists
  what to look at first. The dashboard's Tools view shows it.
- `GET /admin/traces/failures` (`hours`) groups the failed steps and the
  problems agents reported by cause (what failed, its code and message),
  with counts, conversations, users, `first_ns` and `last_ns`, and the
  cause's `status`: `open`, `resolved`, `archived`, or `regressed` when a
  resolved cause failed again (`since_status` counts the failures since).
  A resolved cause carries the fix it links (`status_fix`), its failures a
  day before and after the fix (`rate_before`, `rate_after`), the failures
  the fix avoided at the rate before (`avoided`), and `verified` once it
  has not failed for `TIDE_GATEWAY_FAILURE_VERIFY_DAYS` (3 by default).
  Resolved and archived causes stay listed when their failures leave the
  window. `history` lists every decision on a cause, and `summary` counts
  the open, regressed, watched, verified and archived causes and the
  failures avoided.
  `GET /admin/traces/failures/occurrences` (`kind`, `step`, `code`,
  `message`, `before`, `user`, `session`) lists each failure of one cause
  with its time. `PUT /admin/traces/failures/state` (`kind`, `step`,
  `code`, `message` as the list returns them, `status`: `resolved`,
  `archived` or `open`, optional `note` up to 500 characters and `fix`, a
  link to the pull request or commit, up to 300) records the
  team's decision and who made it. The dashboard's Failures view shows
  open, resolved and archived causes in separate tabs.
- `GET /admin/alerts` returns the rules with their state and last value,
  and the channels. `POST /admin/alerts/rules` (`name`, `kind`:
  `failures`, `reports`, `bad_feedback` or `cost`, `threshold`,
  `window_minutes`, `channel_id`, optional `app_id` and `repeat_minutes`),
  `PATCH` and `DELETE /admin/alerts/rules/{id}`, and
  `POST /admin/alerts/rules/{id}/check` to check one now.
  `POST /admin/alerts/channels` (`name`, `kind`: `slack`, `telegram` or
  `webhook`, `secret`, and `target` for a Telegram chat id),
  `DELETE /admin/alerts/channels/{id}` and
  `POST /admin/alerts/channels/{id}/test`.
  `GET /admin/alerts/events` lists what was sent (`rule_id`, `before`).
- `GET` and `POST /admin/datasets` (`name`, `description`) list and create
  datasets, with their case counts; `PATCH` and `DELETE
  /admin/datasets/{id}`. `GET /admin/datasets/{id}/cases` lists cases newest
  first, 50 a page (`limit`, `before` = the previous page's `next_before`).
  `POST /admin/datasets/{id}/cases` adds a conversation (`session_id`, or
  `trace_id` alone for its whole conversation, or both for one turn;
  `reason`: `manual`, `failure`, `report`, `bad_feedback` or `sample`;
  optional `title` and `note`). `GET /admin/datasets/{id}/cases/{case_id}`
  returns the case and its frozen turns (`view`); `DELETE` removes it.
  `PUT` and `GET /admin/datasets/{id}/cases/{case_id}/events` store and read
  the runtime's recording.
- `GET /admin/feedback` lists ratings and notes newest first, 50 a page
  (`limit`, `before` = the previous page's `next_before`), filtered by
  `hours`, `kind` (`feedback` or `note`), `rating` (`negative`,
  `positive`), `status` (`to_review`, `reviewed`), `label`, `app_id` and
  `user_id`. `GET /admin/feedback/summary` counts them, by label and by day.
- `GET` and `POST /admin/traces/{trace_id}/feedback` read a trace's
  ratings and add a reviewer's note (`span_id`, `score`, `label`,
  `comment`); `PATCH /admin/feedback/{id}` sets `reviewed` and `label`;
  `DELETE /admin/feedback/{id}` removes one.
- `GET /admin/usage/sessions/{session_id}` returns the session's calls
  (with cache reads and writes, the call's role and its trace id) and an
  `analysis`: cost by role (answers, summaries kept for compaction,
  session titles), the peak context against the model's window, each
  message's calls and cost, and the signals that explain the cost, such
  as background calls taking a large share, background calls missing the
  cache, or a context close to the window. It works from the gateway's
  own records, with or without the runtime.

Operational hosting details (process layout, reverse proxies)
belong with your platform team; these docs stay focused on the
app YAML you deploy.
