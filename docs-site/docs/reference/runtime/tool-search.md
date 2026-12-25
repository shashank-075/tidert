---
id: tool-search
title: Tool search
sidebar_label: Tool search
description: How an agent finds the right tool among hundreds, what it costs, and how to make it more accurate.
---

# Tool search

An agent with hundreds of tools does not get them all in every request: that
would fill its context and slow every turn. With `tool_injection: focused`, it
starts with a few core tools and finds the others with `search_tools`. This page
explains how that search ranks tools, what the agent sees, how to configure it,
and how to measure it on your own tools.

You do not need to configure anything: search ranks by meaning out of the box.

## What the agent sees

```json
{
  "hits": [
    {"name": "billing.record_invoice_payment", "description": "...", "parameters": {...}, "score": 92},
    {"name": "billing.list_invoices", "description": "...", "parameters": {...}, "score": 88}
  ],
  "also": [
    {"name": "billing.void_invoice", "about": "Use when an invoice that was sent must be cancelled."}
  ],
  "returned": 5,
  "total_tools": 327,
  "note": "From your next step these tools are in your list ... If none of them does what you need, search once more describing the result you want; if that finds nothing either, no tool does it: tell the user plainly."
}
```

- **`hits`**: the best tools, with their parameters. From the next step they are
  in the agent's tool list and it calls them directly.
- **`also`**: the next closest tools, by name and one sentence. When the right
  tool ranks just below the window, the agent still sees it and searches it by
  name.
- **`already_in_your_list`**: matching tools the agent already has. They are
  named so it calls them, and take no place among the results.
- **`note`**: how to conclude. Search never decides by itself that no tool
  exists: a score cannot tell a missing tool from a badly described one. The
  agent reads the candidates and decides.

## Tools stay for the conversation

A tool the agent has run stays in its list for the rest of the conversation: the
next message starts with it, without a search, and it survives a restart of the
runtime. Nothing to turn on.

- **Only tools that were run.** The other results of a search are offered until
  the end of the turn, then leave.
- **Within `tool_focus.budget`**, after the core tools and the ones your app asks
  for with the message. When the budget is full, the most recently used stay.
- **Per conversation, and only what the user may still reach.** A tool withdrawn
  from the user, or removed from the app, is not offered again.

### Keep the list put: `add_used`

By default a found tool joins the list at the next step of the turn, and a
tool that was run stays from then on. Each change of the list makes the
provider read the whole prompt again, without its cache: the tools come before
the conversation in the request.

```yaml
runtime:
  tool_focus:
    add_used: at_compaction    # default: immediately
```

With `at_compaction`, the list stays as it is between two compactions of the
conversation. A tool found in the meantime is called through `execute_tool`,
and joins the list at the next compaction, which rewrites the start of the
prompt anyway.

Measured on a production assistant (DeepSeek V4.1 Flash, 36 messages per mode,
two runs each, alternated):

| | `immediately` | `at_compaction` |
|---|---|---|
| Cost | $0.191 | $0.112 |
| Prompt read from cache | 82–83% | 87–94% |
| Calls where the cache broke | 30% | 17% |
| Model calls | 96 | 89 |
| Tool calls per message | 1.44–1.67 | 1.44 |
| Correct answers | 36/36 | 36/36 |

No argument error on the tools called through `execute_tool`. These were short
conversations: in long ones each break bills more history again.

### Stop searches that lead nowhere: `max_idle_searches`

Search always returns the closest tools, so an agent asked for something no
tool does can keep searching in other words. Set how many searches in a row may
lead to nothing:

```yaml
runtime:
  tool_focus:
    max_idle_searches: 4    # default: 0, no limit
```

After four searches with no call of a tool they found, `search_tools` no longer
searches: it answers that no tool does the job, and asks the agent to use what
it has or to tell the user. The count is kept per turn, in memory.

- Running a tool a search found starts the count again. A tool the agent
  already had does not: it needed no search.
- Searches sent together in one step all run, so a turn can make a few more
  than the limit.
- A search with a tool's exact name always works.
- In a trace, a search that was stopped has the ranking `stopped`.

A low value can stop an agent that needs several tools for one request. Read
your traces first: how many searches do the turns that succeed make?

## How tools are ranked

```mermaid
flowchart LR
    Q[search text] --> E{names a tool exactly?}
    E -- yes --> FIRST[that tool first]
    E -- no --> S[meaning: local embedding model]
    S --> K[keywords break ties]
    K --> D{decision model configured?}
    D -- no --> OUT[results]
    D -- yes --> R[it reorders the 20 best] --> OUT
    S -. model not ready .-> BM[keywords only, BM25] --> D
```

1. **Exact names first.** A search that names a tool (`create_automation_rule`,
   `mcp.create_automation_rule`) puts it first.
2. **Meaning.** Each tool is embedded once as its name in words and its
   description; each search is embedded as a query. The model runs locally in
   the embeddings worker (`multilingual-e5-base`, 279 MB, about 10 ms a search on
   two CPU threads). Parameters are left out on purpose: they pulled the right
   tool out of first place in our measurements.
3. **Keywords.** BM25 over the tool's name (weighted 3), aliases (3), tags (2),
   description (1) and parameter names (0.5), with plural and -ing forms folded.
   They break ties between tools of close meaning, and rank alone while the
   model is not ready.
4. **Decision model (optional).** It reads the search and the 20 best
   candidates and reorders them. See [below](#decision-model).

### What it gives

Measured on 162 searches recorded from a production agent with 327 tools, each
labelled with the tool that did the job:

| Ranking | Right tool first | In the first 4 | In the first 8 | Added per search |
|---|---|---|---|---|
| Keywords only (previous runtime) | 29.6% | 61.1% | 76.5% | under 1 ms |
| Keywords, BM25 | 46.3% | 76.5% | 85.8% | under 1 ms |
| **Meaning + keywords (default)** | **58.0%** | **81.5%** | **89.5%** | about 10 ms |
| Meaning + keywords + decision model | 71.6% | 95.7% | 96.3% | about 310 ms |

The same 162 searches run through a real daemon gave the same numbers as the
benchmark (57.4% first, 81.5% in the first 4).

## Isolation and permissions

- A search only ranks the tools the agent is granted: the index is built after
  the [gates](../../tutorial/security-02-gates.md) (capabilities, risk, hidden
  tools). A tool the agent may not call is never found, by name, by words or by
  meaning, and is never sent to a decision model.
- Each user has the index of their own tools. MCP servers can give users
  different tools; the context cache is keyed by a fingerprint of the user's
  toolset, so one user's search, `get_tool` or `execute_tool` never reaches
  another user's tools. Users with the same tools share one index.
- Vectors are cached per application: one app never reads another's.

## Configure

Everything has a default; this is the full set.

```yaml title="config.yaml (daemon)"
workers:
  embeddings:
    disabled: false                        # true: keywords only, no model download
    tool_search_model: multilingual-e5-base
    models_dir: /var/lib/tide/models       # default: .tide/models in the home folder

tool_search:
  decision:
    enabled: false                         # off unless you turn it on
    url: https://gateway.example.com/v1/decisions
    model: jev-1.13.0
    api_key_env: TIDE_DECISION_KEY         # the variable holding the key
    user_token: false                      # true: your own gateway, one token per user
    candidates: 20
    timeout: 2s
```

Every key also reads from the environment: `TIDE_TOOL_SEARCH__DECISION__ENABLED=true`,
`TIDE_WORKERS__EMBEDDINGS__DISABLED=true`, and so on.

### The embedding model

- **Downloaded on first use**, from a pinned revision, and checked against its
  SHA-256 before it is used. A file that does not match is refused and never
  kept. Downloads retry on network errors and 5xx.
- **Never on the hot path.** The worker starts at once and loads the model in
  the background; an app's vectors are computed in the background too. Until
  they are ready, search ranks by keywords. The first turn never waits.
- **Memory**: about 430 MB in the embeddings worker, whatever the number of
  processors (590 MB for a moment while it loads). Count it in your container's
  limit, or set `workers.embeddings.disabled: true` to rank by keywords.
- **Behind a proxy**: `HTTPS_PROXY` is honoured.
- **From a mirror**: set `HF_ENDPOINT` to your mirror of Hugging Face.
- **Without network**: put `model_quantized.onnx` and `tokenizer.json` in
  `<models_dir>/multilingual-e5-base/` beforehand; they are checked the same way.
- **Never fake vectors.** If the model cannot be loaded, search ranks by
  keywords and the log says so:
  `tool search: semantic index not ready, ranking by keywords until it is`.

The Docker image and the Linux release archives carry ONNX Runtime beside the
worker. On other platforms the worker is not built with ONNX, and search ranks
by keywords.

### Decision model

A decision model is a small classifier that answers a typed question with
probabilities. Tool search sends it one choice question per search: the
search text, and the 20 best candidates with their names and descriptions.

**It is off by default, and stays off until you turn it on.** When on, every
search sends that text to the service you configure: choose one your data may
go to.

It speaks the System One protocol, so any compatible service works:

| `url` | What it reaches |
|---|---|
| `https://<your-gateway>/v1/decisions` | Your TideRT gateway: usage, quotas and keys stay in one place. The gateway forwards to Cloudflare Workers AI (Clef) or to any System One service declared as a provider with `compat: systemone`. |
| `https://api.typesafe.ai/v1/systemone` | TypeSafe's Jev directly. |

With your own gateway, set `user_token: true` and turn on
`auth.gateway_tokens`: each request then carries the token the runtime signs for
the user, as model calls do, and the gateway files its cost under that user, the
app, the session and the agent, with the role `tool_search`. No shared key is
needed. Leave it off for any other service: it would receive your
users' tokens.

Failures never reach the agent. An error, an answer that is not JSON or has no
probabilities, a panic in the client, or no answer within `timeout`: the search
keeps its own order and answers. The model may only reorder the candidates it
was given; a name it invents is ignored.

To route Jev through your gateway, declare TypeSafe as a provider with
`compat: systemone` and base URL `https://api.typesafe.ai`, then add a decision
model `jev-1.13.0` on it.

### Under load

One instance answers about 340 searches a second by meaning on 8 processors
(16 at once: 50 ms each). Searches pass before applications that are building
their index. When more arrive than the model can serve within two seconds, the
extra ones rank by keywords at once: a search never fails and never makes the
agent wait for a busy model. To serve more by meaning, add instances.

## Observe

Each `search_tools` span carries:

| Attribute | Values |
|---|---|
| `tide.tool.query` | the search text |
| `tide.tool.search.ranking` | `semantic`, `keyword` or `decision` |
| `tide.tool.search.decision` | `ok`, `timeout` or `error`, when a decision model is on |
| `tide.tool.search.decision_ms` | how long the decision model took |

In the gateway dashboard, *Traces › Tools* shows how often agents search, which
queries come back, and which tools they reach through search.

## Make your tools easy to find

Most searches that miss do not miss because of the ranking: the description does
not say what the tool can do. From the searches we measured:

- **Say every job the tool does in its description**, in the words a user would
  use. A tool that removes an option date from a deal must say so; a tool that
  returns the team must say "team", even if it is one section of the settings.
- **Do not hide a capability in a parameter.** The search reads the name and the
  description first.
- **Start with what the tool is for**: the first sentence is what `also` shows.
- **Add aliases** (`aliases:` in the tool spec) for the other names your users
  give the same thing.

About a third of the searches we recorded asked for something no tool did. The
searches that end without a tool, in your traces, are the list of tools your
users expect.

## Measure it on your tools

The benchmark behind the numbers above runs on any app. Put three files in a
folder outside the repository:

- `catalog.json`: `[{"name", "description", "params"}]`, your tools;
- `gold.json`: `[{"query", "tools": ["right_tool", ...]}]`, real searches with the
  tools that do them (`[]` when none does);
- `go-vectors.json`: the vectors, written by
  `TestToolSearchModel_DumpVectors` (`runtime/internal/infrastructure/embeddings`,
  build tag `onnx`).

Then:

```bash
TIDE_TOOLSEARCH_BENCH=/path/to/folder go test ./internal/runtime/context/index/ -run TestSearchQualityBench -v
TIDE_TOOLSEARCH_BENCH=/path/to/folder go test ./internal/runtime/context/embeddings/ -run TestSearchQualityBench_Semantic -v
```

(from `harness/`). Set `TIDE_TOOLSEARCH_BENCH_MISSES=1` to list the searches that
miss, and `TIDE_TOOLSEARCH_HALF=a` or `b` to tune on one half and check on the
other.

## Related

- [`context_builder`](../modules/context_builder.md): `search_tools`, `get_tool`, `execute_tool`.
- [`decide`](../modules/decide.md): the same decision models, as a tool for your agents.
- [Gates](../../tutorial/security-02-gates.md): what an agent may call.
