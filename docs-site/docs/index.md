---
id: index
title: TideRT Documentation
slug: /
---

# TideRT

Ship AI agents in your product without building the backend. Open source, self-hosted.

The open-source backend for AI agents: everything you'd build around LangGraph, in one runtime. You describe
your agents in a manifest; TideRT runs them behind an API, with durable
sessions, your end users, MCP tools, human approvals, channels, and a
model gateway that tracks costs per customer.

TideRT is not a new project: it has been developed for more than a year and
already runs a good number of agents in production. It was open-sourced in
December 2026, which is why its public history starts there. In a public
benchmark you can run yourself, one runtime on a 4-core machine carries
2,000 simultaneous conversations with no error, at 3 to 7 times the
throughput of LangGraph on the same agent and model.

```yaml title="hello/app.yaml"
schema_version: 1

app:
  app_id: hello
  name: Hello
  version: "0.1.0"

runtime:
  mode: conversation

agents:
  - id: main
    role: worker
    brain:
      provider: openai
      backend: openai_compat
      model: gpt-4.1
      config:
        api_key: "{{secret.OPENAI_API_KEY}}"
        base_url: https://api.openai.com/v1
    system_prompt: You are a helpful assistant. Be concise.
```

```bash
tided lint hello                         # check it without installing
tide install ./hello
tide secret set hello OPENAI_API_KEY     # asks for the value
tide chat hello
```

Any OpenAI-compatible endpoint works the same way: change `base_url`,
`model` and the key (Ollama: `http://localhost:11434/v1`).

---

## Where to start

1. [Install](/docs/install) TideRT and run the runtime.
2. Follow the [Tutorial](/docs/tutorial/) from a first agent to a
   production-shaped app.
3. Connect your product: [the API](api/api-index.md), then
   [Plug in your interface](api/api-your-interface.md). A complete
   example runs in
   [Connect your product](https://github.com/tidert/tidert/tree/main/runtime/examples/connect-your-product).
4. Keep [Language](/docs/language/) open while you write the manifest,
   and look up tools in the [Module reference](/docs/reference/modules/).

Practical recipes: [How-tos](/docs/howtos/).

---

## The manifest

An app is one `app.yaml` (or a folder with its prompts and skills). The
usual top-level blocks:

| Block | Purpose | Reference |
|-------|---------|-----------|
| `app:` | Identity (id, name, version, …). | [App config](language/02-app-config.md) |
| `runtime:` | Mode, turns, timeouts, hooks. | [App config](language/02-app-config.md) |
| `agents:` | Brains, prompts, multi-agent roles. | [Agents](language/03-agents.md) |
| `tools:` | Modules, capabilities, channels. | [Tools](language/04-tools.md) |
| `security:` | Credential schema, guard. | [Security](language/11-security.md) |
| `ui:` | Hints for the client that shows the conversation. | [Client UI](language/44-client-manifest.md) |
| `dev:` | Variables, skills, local helpers. | [Bundle / skills](language/38-bundle-namespaces.md) |
| `flow:` | Optional fixed pipelines. | [Flows](language/07-flows.md) |

`tided lint <folder or app.yaml>` compiles a manifest and prints every
diagnostic without installing it; `tide install` runs the same checks.
