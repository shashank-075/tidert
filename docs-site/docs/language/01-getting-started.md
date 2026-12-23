---
id: getting-started
---

# Getting Started

From a fresh install to a first reply in a few minutes: you start the
runtime, write a YAML, install it, and talk to it from the terminal.

## Before you start

1. [Install TideRT](../install.md). The installer puts `tided` (the
   runtime) and `tide` (the command line) in `~/.local/bin` and writes a
   starting config to `~/.tide/config.yaml`.
2. Start the runtime. The installer registered it as a service for your
   user; start it with:

   ```bash
   tided -config ~/.tide/config.yaml start
   ```

   or, to watch its logs, run it in a terminal from `~/.tide` and leave it
   running:

   ```bash
   cd ~/.tide && tided -config ~/.tide/config.yaml run
   ```

   The starting config keeps its database in `tide.db`, relative to the
   directory `tided` runs from, which is `~/.tide` for the service. Run
   every `tided` command (`run`, `key create`) from `~/.tide`, or set
   `database.dsn` to an absolute path.
3. Check that it answers:

   ```bash
   tide status
   ```

   ```text
   daemon is running at http://127.0.0.1:8000
   ```

   `tide` talks to `http://127.0.0.1:8000`; set `TIDE_URL` to reach a
   runtime elsewhere.
4. Pick a model. The example below runs one on your machine with
   [Ollama](https://ollama.com), so nothing leaves it:

   ```bash
   ollama pull qwen2.5:7b
   ```

   Ollama serves a model with a 4096-token window unless you ask for more,
   and cuts anything longer without an error. The runtime's instructions
   and an app's tools alone often pass 4096 tokens, so with that window
   even the first message reaches the model cut short, and it answers
   nothing or forgets its instructions. Give the model a larger window
   once, under a name of its own:

   ```bash
   printf 'FROM qwen2.5:7b\nPARAMETER num_ctx 16384\n' > Modelfile
   ollama create qwen2.5:7b-16k -f Modelfile
   ```

   `ollama ps` shows the window in use (`CONTEXT 16384`) once the model has
   answered once. On a GPU with 8 GB, this model and window fit entirely on
   the GPU (`PROCESSOR 100% GPU`).

   To use a cloud provider instead (DeepSeek, OpenAI, Anthropic, Groq...),
   see [Using different providers](#using-different-providers).

## Your first app

Save the following as `hello.yaml`:

```yaml title="hello.yaml"
app:
  app_id: hello
  name: "Hello App"
  version: "1.0.0"
  description: "My first TideRT app"

runtime:
  mode: conversation
  context:
    max_tokens: 16384

agents:
  - id: assistant
    role: assistant
    brain:
      provider: ollama
      model: qwen2.5:7b-16k
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    system_prompt: |
      You are a friendly assistant. Answer questions concisely.

tools:
  modules:
    memory: {}
  capabilities:
    default_policy: auto
    grant:
      - module: memory
        actions: [remember]

ui:
  greeting: "Hello! I'm your assistant. Ask me anything."
```

`runtime.context.max_tokens` is the size you let a conversation reach: as
it gets close, the runtime summarizes the oldest messages so the model keeps
working. Pick it for your model and your budget, not the model's maximum,
and never above the window the server really runs: here `16384`, the
`num_ctx` given to Ollama. Set higher than the server's window, the runtime
never summarizes and the server cuts the conversation itself. A single
message too long for the window is refused with `context_overflow`. Without it, and without a [gateway](../gateway/gateway-index.md), the runtime
does not compact. [Context management](06-context-management.md) has the
other settings.

## Running the app

`tide install` sends the YAML to the runtime, which compiles it, reports
any error, and installs the app:

```bash
tide install hello.yaml
```

```text
installed hello (Hello App) v1.0.0
```

`tide app-status` tells whether the app can answer:

```bash
tide app-status hello
```

```text
App ID:  hello
Status:  ready
Checks:
  ✓ compiled
  ✓ enabled
  ✓ model_keys
```

Talk to it from the terminal:

```bash
tide chat hello
```

`chat` is interactive: type your message once it opens. If a tool call
needs approval (`tools.capabilities.approve`), it shows an approval
prompt (`[y/a] approve` / deny) rather than blocking silently, so it is
the simplest way to test an app end to end. After you edit `hello.yaml`,
run `tide install hello.yaml` again to upgrade it.

## What validation checks

Compile-time validation is fairly thorough, which is why so many
classes of bug never reach runtime. The YAML must parse as a mapping
at the root, then every block is validated with
unknown keys rejected, so types, required fields, literal sets, and value
ranges are all enforced.

A model key is not checked at install: an app whose key is missing
installs, and its first turn fails. `tide app-status` shows a missing
`{{secret.X}}` key, with the command that sets it (see
[Using different providers](#using-different-providers)).

The compiler also checks identifiers against the catalog:
`brain.backend` must be one of the known backends (a typo produces
a "did you mean" suggestion), and `brain.provider` must be a provider
the runtime knows; every
key under `tools.modules` must match a registered module; every
`setup[].action` must exist on its module, with its `params`
validated against the action's param schema. Capabilities
(`tools.capabilities.grant`, `approve`, `deny`, `hidden_actions`)
and the `agents[].modules` shape are checked the same way.

When `tide install` returns clean and `tide app-status` says `ready`,
the app can answer.

## How it works

```mermaid
flowchart LR
    yaml["hello.yaml"] --> compiler["compile"]
    compiler --> compiled["compiled app"]
    compiled --> boot["bootstrap<br/><i>instantiate modules,<br/>push configs, run setup,<br/>build tool index</i>"]
    boot --> runtime["running app"]
    runtime --> turn["the agent turn<br/><i>per-turn loop</i>"]
    classDef step fill:#1a1a1a,stroke:#A78BFA,stroke-width:1.5px,color:#E6E6E6;
    class yaml,compiler,compiled,boot,runtime,turn step;
```

Inside one turn, the system prompt and the user input are sent to
the LLM. The LLM replies with text, tool calls, or both. Each tool
call is routed through the context builder
(`context_builder.execute_tool`); the result streams back into
the next iteration. The loop ends when the LLM stops emitting tool
calls, or when the agent's `max_tool_iterations` (default 500) is
reached, whichever comes first.

## Execution modes

The same agent loop drives three usable `runtime.mode` settings.
The default is `conversation`,
which is what `hello.yaml` uses: an interactive multi-turn chat.
`one_shot` reads a single input from `runtime.input`, runs the
agent once, and returns it through `runtime.output`. `background`
hands control to the daemon, which wakes the agent on cron
schedules, HTTP webhooks, RSS feeds, and the rest of the channel
providers documented in [Channels](40-channels.md). The
`one_shot` input/output contract is detailed in
[App Configuration → runtime](02-app-config.md#runtime).

A fourth value, `pipeline`, exists in the schema but the compiler
rejects it outright (`mode: pipeline is not executed by the
daemon`) - to chain steps together, use a `flow:` graph
instead. See [Composition](22-composition.md).

## Using different providers

The `brain` block is the only thing that changes when you swap
providers; everything else in the YAML stays put. A cloud provider reads
its key from the app's secrets through `{{secret.X}}`:

```yaml
# DeepSeek
brain:
  provider: deepseek
  model: deepseek-chat
  backend: openai_compat
  config:
    api_key: "{{secret.DEEPSEEK_API_KEY}}"

# OpenAI
brain:
  provider: openai
  model: gpt-4o
  backend: openai_compat
  config:
    api_key: "{{secret.OPENAI_API_KEY}}"

# Anthropic (native backend)
brain:
  provider: anthropic
  model: claude-sonnet-4-5
  backend: anthropic
  config:
    api_key: "{{secret.ANTHROPIC_API_KEY}}"

# Anthropic via Claude Code OAuth
brain:
  provider: anthropic
  model: claude-sonnet-4-5
  backend: anthropic
  config:
    api_key: "claude-code"          # alias - reads ~/.claude/.credentials.json

# Groq (fast inference)
brain:
  provider: groq
  model: llama-3.3-70b-versatile
  backend: openai_compat
  config:
    api_key: "{{secret.GROQ_API_KEY}}"
    base_url: "https://api.groq.com/openai/v1"
```

Install the app, then give it its key. `tide secret set` asks for the
value, so the key stays out of your shell history:

```bash
tide install hello.yaml
tide secret set hello DEEPSEEK_API_KEY
```

Until the key is set, `tide app-status hello` says so and prints that
command:

```text
  ✗ model_keys
Set the model key: tide secret set hello DEEPSEEK_API_KEY
```

The secret belongs to the app and stays when you upgrade it.
`{{env.X}}` reads the runtime's own environment instead, but only for the
names its config lets apps read:

```yaml title="~/.tide/config.yaml"
apps:
  env:
    allow: [DEEPSEEK_API_KEY]
```

Set the variable where `tided` runs and restart it. An app keeps the
values it was compiled with: after the restart, recompile it with
`tide app-reload hello`. A name the config does not allow, or that is not
set, is left empty, and the app's first turn fails.

`provider` is a free-form label, not validated against a catalog -
see [Agents → Brain](03-agents.md#brain) for exactly what is and
isn't checked at compile time.

For local model servers, the shape is the same; you point
`base_url` at the local endpoint and skip the API key.

```yaml
brain:
  provider: ollama
  model: qwen2.5:14b-instruct-q4_K_M
  backend: openai_compat
  config:
    base_url: "http://localhost:11434/v1"
  context:
    max_tokens: 8000
    strategy: truncate
    keep_recent: 6
```

Tool schemas always go out through the API's native `tools=`
parameter, whatever the backend - there's no separate mode to turn
on for local models. Small or older local models sometimes answer
with a tool call shaped as plain text anyway even though they got
the real schema; when that happens a format-recovery parser tries
to salvage a call out of the text before giving up - see
[Tools → When a model answers in plain text instead of calling a tool](04-tools.md#when-a-model-answers-in-plain-text-instead-of-calling-a-tool).

## Useful CLI commands

The commands you'll actually use early on:

```bash
tide status                              # is the runtime answering?
tide install <app.yaml>                  # install or upgrade an app
tide app-status <app-id>                 # can it answer? what is missing?
tide secret set <app-id> <NAME>          # give an app a key
tide list                                # list installed apps
tide uninstall <app-id>                  # remove an app

tide chat <app-id>                       # interactive TUI chat
tide sessions <app-id>                   # list recent sessions
```
## Next steps

To build something real, [Build a coding assistant](../howtos/build-a-coding-assistant.md)
takes the same steps to an agent that works in your repository.

Once `hello.yaml` is running, the natural next page is
[App Configuration](02-app-config.md) for the full reference of
the YAML surface. From there, [Agents](03-agents.md) covers brain
fallback and multi-agent setups, [Tools](04-tools.md) explains how
tool schemas reach the LLM, and
[Context Management](06-context-management.md) goes into
compaction and token budgeting. [Examples](15-examples.md) has
end-to-end real apps if you'd rather learn by reading whole YAMLs.
