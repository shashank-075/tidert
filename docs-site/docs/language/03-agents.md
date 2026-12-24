---
id: agents
---

# Agents

Each entry under `agents:` is a `schema.Agent`.

## Minimal

```yaml
agents:
  - id: assistant
    role: assistant
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      config:
        api_key: "{{env.DEEPSEEK_API_KEY}}"
    system_prompt: |
      You are a helpful assistant.
```

## Fields (`schema.Agent`)

| Field | Notes |
|-------|-------|
| `id` | Required. Referenced by `runtime.entry_agent`, `delegate_to`, `agent_spawn.agent`, and `tools.modules.channels...activation.agent`. |
| `role` | Open text - any label works (`developer`, `researcher`, ...). `assistant`, `worker`, `coordinator`, `specialist` (`schema.KnownRoles`) are just the common ones the builder suggests. Only the exact value `coordinator` changes runtime behavior (see below); every other value, known or custom, is a label for the reader, not a switch the daemon branches on. |
| `brain` | Required (`Brain` - see below). |
| `max_tool_iterations` | Most tool steps in one turn for this agent. Default `500`. |
| `system_prompt` / `prompt` | The agent's instructions. Either key works (`prompt` is an alias). |
| `plan_first` | On by default: the agent says in a sentence what it is about to do before it calls tools. `false` removes that instruction; `true` changes nothing. |
| `specialty` | One-line description of what this agent is for. Only meaningful on a specialist that's also named in a coordinator's `delegate_to` - that's the text the coordinator actually sees. A specialty on an agent nobody delegates to is inert. |
| `delegate_to` | List of specialist agent ids. Required on the **coordinator** for `agent_spawn` to know its team exists - see [Multi-agent → `delegate_to`](12-multi-agent.md#delegate_to---required-for-the-coordinator-to-know-its-team). |
| `capabilities` | Skill names to auto-load into this agent's prompt - see [Skills](21-skills.md). |
| `modules` | Which modules this agent can call - a list of module ids, or a map of `module: [tool, ...]` to grant specific tools only. |
| `pool` | `max_workers` (parallel spawn concurrency cap), `progress` (bool, surface per-worker progress), `auto_retry` (int, retries on a failed spawned run). Only relevant on a coordinator that spawns many specialists in one turn. |
| `instructions.file` | Path to a file merged into `system_prompt` at compile time - a missing file is a compile error. A way to keep a long prompt in its own file. |
| `context` | Per-agent context window policy, overriding the app-level `runtime.context`. |
| `hooks` | Per-agent lifecycle hooks, overriding/extending `runtime.hooks` for this agent only. |

`delegate_to` and `pool` are both direct fields on the agent, not
nested under anything.

## Brain

| Field | Notes |
|-------|-------|
| `provider` / `provider_id` | `provider` must be a provider the runtime knows (`openai`, `anthropic`, `deepseek`, `ollama`, ... - the full list is in the [reference](app-yaml-reference.md#agentsbrain)); another name stops the install. `provider_id` names a provider registered on the server instead. A provider that is not local also needs `credential`, `provider_id` or `config.api_key`, or the app does not compile. |
| `model` | The model id the provider/backend expects. |
| `backend` | One of `openai_compat`, `anthropic`, `github_copilot` (`schema.AllBackends`) - which wire protocol the runtime LLM stack speaks to reach it. Most providers (including local/gateway routing) go through `openai_compat`. |
| `config` | Backend-specific connection settings - `api_key`, `base_url`, and anything else the backend reads. |
| `credential` | Credential reference (scoped/shared) instead of an inline key in `config`. |
| `temperature`, `max_tokens`, `top_p` | Standard sampling controls. |
| `reasoning_effort` | Forwarded verbatim to the provider (`minimal`/`low`/`medium`/`high` on OpenAI reasoning models; other providers vary) - only the default a fresh session starts with, a live session can override it. |
| `timeout` | Per-call timeout, seconds. |
| `context` | Brain-level context window policy. |
| `fallback` | A full nested `Brain` the runtime switches to, for the rest of the turn, at once when this one fails with a billing/quota error, and after two retries when its provider keeps refusing (rate limit, overload, outage) - see [Brain fallback](../tutorial/advanced-06-brain-fallback.md). |
| `vision`, `image_detail`, `max_images_per_turn` | Multimodal image input controls. |

### Where the model runs: directly, or through your gateway

**Directly.** A runtime with no gateway configured calls the provider
with the brain's own `base_url` and key. Keep the key out of the
manifest with `{{secret.X}}`, set by `tide secret set`:

```yaml
brain:
  provider: openai
  backend: openai_compat
  model: gpt-4.1
  config:
    api_key: "{{secret.OPENAI_API_KEY}}"
    base_url: https://api.openai.com/v1
```

A local model (Ollama, LM Studio, vLLM) is the same shape with its own
`base_url` (`http://localhost:11434/v1` for Ollama).

**Through your TideRT gateway.** When the runtime's config sets
`workers.llm.gateway_url`, apps go through the gateway: it holds the
provider keys, applies plans and quotas, and records each call's cost per
customer in its traces. `model` is then a model the gateway serves, and
`api_key` is not used (the compiler still asks for one: any value does).
An app can keep calling its provider directly with its own key: pin it in
the manifest with `runtime.locked.byok: true` ([Locked settings](../reference/runtime/locked.md)),
or switch it with `PUT /api/apps/{app_id}/byok`.

## Roles and spawn

`agent_spawn` availability is a **module grant**, not a role check -
any agent with the `agent_spawn` module can call `Agent(...)`. What
`role: coordinator` actually does: combined with a non-empty
`delegate_to`, it injects the
`{id, specialty}` roster into that agent's context, so it knows
which specialists exist and what each is for. Without both
conditions, spawn still works if granted, but the agent has to be
told who to spawn - it won't know on its own. See
[Multi-agent](12-multi-agent.md).

## Tool surface

Per-agent `modules` plus app `tools.capabilities` decide what the
agent may call. Injection mode:
[Tools](04-tools.md).

## Related

- [App config](02-app-config.md)
- [Multi-agent](12-multi-agent.md)
- [Security](11-security.md)
- [YAML building blocks](../concepts/yaml-surface.md)
