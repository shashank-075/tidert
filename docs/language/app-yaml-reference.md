---
id: app-yaml-reference
title: app.yaml reference
description: Every field of app.yaml, what it accepts and what it does, block by block.
---

# `app.yaml` reference

Every field an app can declare, block by block. Each row says what the
field accepts and what it changes. The narrative pages linked in each
section explain how to use a block; this page is the complete list.

How to read it:

- `agents[].brain` is a field of every item of a list; `runtime.modes.<name>`
  is a map whose keys you choose.
- **Accepts** gives what the compiler checks. A value outside it stops
  `tide install` with an error that names the field and the values it
  accepts.
- An unknown key anywhere is an error, except inside `config`, `params`,
  `constraints` and the other free maps named as such below.
- A field marked **no effect** is accepted when the app compiles but
  nothing in this version acts on it. For the ones that would change how
  the app runs, `tide install` prints a warning, `TRT-W0015`, that names
  the field. `runtime.max_turns` and `runtime.timeout` get the same warning
  when the app declares no `runtime.modes`.

Every value below is what this version does, checked by running it.

## Top level

| Field | Accepts | What it does |
| --- | --- | --- |
| `schema_version` | `1` | The version of this format. Omitted means `1`. `2` is its former number: accepted with a warning. Any other number stops the install. |
| `app` | object | The app's identity. See [`app`](#app). |
| `runtime` | object | How the app runs. See [`runtime`](#runtime). |
| `agents` | list | The agents. See [`agents`](#agents). An app with no agent compiles but cannot answer. |
| `tools` | object | Modules and the rules that gate their tools. See [`tools`](#tools). |
| `security` | object | Credentials the app asks for, and the guard. See [`security`](#security). |
| `ui` | object | Settings for your interface. See [`ui`](#ui). |
| `dev` | object | Variables, skills and includes. See [`dev`](#dev). |
| `flow` | object | A declared graph of steps. See [`flow`](#flow). |
| `templates` | list | Starting points a user can pick for a conversation. See [`templates`](#templates). |
| `requirements` | list | Programs the app needs on the machine. See [`requirements`](#requirements). |
| `context` | object | Context sections given to every agent. Same fields as [`agents[].context`](#agentscontext). |
| `documents` | list | Structured documents the agent edits as many small files. See [`documents`](#documents). |
| `docs` | object | Pages of documentation shipped with the app. See [`docs`](#docs). |
| `modules` | map | Older spelling of `tools.modules`; moved there when the app compiles. |
| `capabilities` | object | Older spelling of `tools.capabilities`; moved there when the app compiles. |
| `messaging` | object | Which agents this app may write to. See [`messaging`](#messaging). |
| `channel` | object | Makes the app a channel where several agents work with a person. See [`channel`](#channel). |
| `voice` | object | Settings of a voice agent. See [`voice`](#voice). |

## `app`

[App configuration](02-app-config.md#app) explains the block.

| Field | Accepts | What it does |
| --- | --- | --- |
| `app.app_id` | string | The app's id, used in every API path. |
| `app.name` | string | Display name. |
| `app.short_name` | string | Shorter name, used when a default identity of the app is created for a user. |
| `app.version` | `MAJOR.MINOR.PATCH` | The app's version. Anything else stops the install. |
| `app.description` | string | One-line description, returned with the app. |
| `app.author` | string | Returned with the app. |
| `app.tags` | list of strings | Free labels, returned with the app. |
| `app.icon` | string | Returned with the app, for your catalog. |
| `app.color` | `#RRGGBB` | Returned with the app. Any other form stops the install. |
| `app.category` | `coding`, `writing`, `research`, `data`, `devops`, `design`, `communication`, `automation`, `general`, `developer-tools`, `development`, `productivity`, `education`, `ai`, `support`, `assistant`, `creative` | Returned with the app, for your catalog. |
| `app.hidden` | bool | `true` keeps the app out of the user's app list; it still works when opened by its id. |
| `app.quick_prompts[]` | list | Suggested first messages. Returned by `GET /v1/agents/{agent}` as `interface.quick_prompts`, unless `ui.quick_prompts` is set. |
| `app.quick_prompts[].label` | string | Text of the button. |
| `app.quick_prompts[].message` | string | Message sent when it is picked. |
| `app.quick_prompts[].icon` | string | Returned with it. |
| `app.attachments` | `image`, `document`, `audio`, `video`, a list of them, or `all` | Kinds of files a user may attach. Returned as `interface.attachments.categories`; empty turns attachments off. |
| `app.attachments_mode` | `direct`, `tool` | **No effect.** |
| `app.features` | map of name to bool | **No effect.** Features an interface reads are under `ui.features`. |
| `app.theme` | map of strings | Returned as `interface.theme` when `ui.theme` is not set. |
| `app.mode` | string | Older place of `runtime.mode`, used when `runtime.mode` is not set. |
| `app.i18n.<locale>` | map | Translations of the catalog fields, by language code. A field left out keeps the default. |
| `app.i18n.<locale>.name` | string | Translated `name`. |
| `app.i18n.<locale>.short_name` | string | Translated `short_name`. |
| `app.i18n.<locale>.description` | string | Translated `description`. |
| `app.i18n.<locale>.greeting` | string | Translated greeting. |
| `app.i18n.<locale>.quick_prompts[]` | list | Translated quick prompts, same fields as `app.quick_prompts[]`. |
| `app.identity` | object | The agent's profile. See [`app.identity`](#appidentity). |

### `app.identity`

The profile of the agent as a colleague: what a person sees before
working with it, and the questions its owner answers when it starts.
`GET /api/identities` returns it as `persona`.

| Field | Accepts | What it does |
| --- | --- | --- |
| `app.identity.name` | string | Name given to the app's default identity when it is created for a user. |
| `app.identity.handle` | string | `@handle` of that default identity. |
| `app.identity.avatar` | string | Avatar of that default identity: an emoji or an image URL. |
| `app.identity.title` | string | Job title. Written into the agent's briefing in a conversation tied to an identity that has none of its own. |
| `app.identity.bio` | string | Short biography, used the same way as `title`. |
| `app.identity.tagline` | string | Returned in `persona`. |
| `app.identity.greeting` | string | First words of the agent. `GET /v1/agents/{agent}` returns it as `interface.greeting` when `ui.greeting` is not set. |
| `app.identity.skills` | list of strings | Returned in `persona`. |
| `app.identity.tools[]` | list | Tools to show on the profile, returned in `persona`. |
| `app.identity.tools[].id` | string | The tool. |
| `app.identity.tools[].why` | string | Why the agent uses it. |
| `app.identity.job_sheet[]` | list | Questions the owner answers to set the agent up. Each answer becomes a prompt variable: `{{agent.<id>}}`, or `{{company.<id>}}` when `shared` is `true`. |
| `app.identity.job_sheet[].id` | lowercase words joined by `-` or `_` | The question's id, and the variable's name. |
| `app.identity.job_sheet[].label` | string | The question. Required. |
| `app.identity.job_sheet[].help` | string | A hint under the question. |
| `app.identity.job_sheet[].type` | `text`, `textarea`, `select`, `multiselect`, `boolean`, `number`, `image`, `file`, `currency` | The kind of answer. |
| `app.identity.job_sheet[].placeholder` | string | Example answer. |
| `app.identity.job_sheet[].options[]` | list | Choices of a `select` or `multiselect`. |
| `app.identity.job_sheet[].options[].value` | string | Stored value. |
| `app.identity.job_sheet[].options[].label` | string | Shown text. |
| `app.identity.job_sheet[].default` | any | Answer before the owner gives one. |
| `app.identity.job_sheet[].required` | bool | The owner must answer it. |
| `app.identity.job_sheet[].shared` | bool | The answer belongs to the company, not to one agent: `{{company.<id>}}`. |
| `app.identity.i18n.<locale>` | map | Translations, by language code. |
| `app.identity.i18n.<locale>.title` | string | Translated title. |
| `app.identity.i18n.<locale>.tagline` | string | Translated tagline. |
| `app.identity.i18n.<locale>.greeting` | string | Translated greeting. |
| `app.identity.i18n.<locale>.bio` | string | Translated bio. |
| `app.identity.i18n.<locale>.skills` | list of strings | Translated skills. |
| `app.identity.i18n.<locale>.tools[]` | list | Translated tools, same fields as `app.identity.tools[]`. |
| `app.identity.i18n.<locale>.job_sheet[]` | list | Translated questions, same fields as `app.identity.job_sheet[]`. Each `id` must exist in the default sheet. |

## `runtime`

[App configuration](02-app-config.md#runtime) explains the block.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.mode` | `conversation`, `one_shot`, `background`, `voice` | How the app is used. Omitted: `conversation`, with a warning. `background` needs a wake-up provider under `tools.modules.channels`. `pipeline` is refused: chain apps with a [`flow`](#flow) instead. |
| `runtime.entry_agent` | an agent id | The agent that answers first. Omitted: the first agent. |
| `runtime.max_turns` | int ≥ 1 | Most tool steps in one turn, **only when the app declares `runtime.modes`**: without modes it has no effect. Use [`agents[].max_tool_iterations`](#agents) for every app. |
| `runtime.timeout` | seconds > 0 | Longest turn, **only when the app declares `runtime.modes`**, like `max_turns`. |
| `runtime.workdir_mode` | `none`, `required`, `fixed`, `auto` | Whether a conversation has a working folder and who picks it. Omitted: `auto`. See [Workdir sandbox](../reference/runtime/workdir-sandbox.md). |
| `runtime.workdir` | path | The folder used with `workdir_mode: fixed`. |
| `runtime.modes.<name>` | map | Named modes a conversation can switch between. See [Modes](42-modes.md) and [`runtime.modes`](#runtimemodes). |
| `runtime.default_mode` | a mode name | The mode a new conversation starts in. |
| `runtime.agent_can_switch_mode` | bool | Gives the agent a `change_mode` tool to move between modes itself. |
| `runtime.input` | object | Shape of the input of a `one_shot` app. Any other mode refuses it. See [`runtime.input`](#runtimeinput-and-runtimeoutput). |
| `runtime.output` | object | Shape of the output of a `one_shot` app. |
| `runtime.triggers[]` | list | Refused: the compiler answers that `tide-background` does not arm it. Wake-ups go under `tools.modules.channels`. Its fields are listed [below](#runtimetriggers). |
| `runtime.session_mode` | `mono`, `multi` | **No effect.** |
| `runtime.max_sessions_per_user` | int ≥ 0 | Conversations one person may keep open. `0`: no limit. |
| `runtime.max_concurrent_activations` | int ≥ 1 | Runs of this app at the same time. It can only lower the server's limit. |
| `runtime.payload_schema` | object | **No effect.** Its fields are listed [below](#runtimepayload_schema). |
| `runtime.pipeline[]` | list | Refused: it needs `mode: pipeline`, which is refused. Its fields are listed [below](#runtimepipeline). |
| `runtime.context` | object | How the context window is filled and compacted. See [`runtime.context`](#runtimecontext). |
| `runtime.tool_injection` | `direct`, `compact_direct`, `discovery`, `focused` | How tools reach the model. `direct`: every granted tool is sent. `discovery`: the agent finds them with `search_tools`. `compact_direct`: tools are sent along with `get_tool` and `execute_tool`. `focused`: a short core list, the rest found on demand. Omitted: chosen by the runtime. |
| `runtime.direct_modules` | list of module ids | **No effect**: with `discovery`, a listed module is still found through `search_tools`. |
| `runtime.tool_focus` | object | The core tools of `focused` injection. See [`runtime.tool_focus`](#runtimetool_focus). |
| `runtime.hooks[]` | list | Hooks of the app. See [`runtime.hooks`](#runtimehooks). |
| `runtime.middleware[]` | list | Filters on what goes in and out of the model. See [`runtime.middleware`](#runtimemiddleware). |
| `runtime.max_stop_retries` | int ≥ 0 | How many times a `stop` hook may refuse the end of a turn and send the agent back to work. Default `1`. |
| `runtime.model_follows_app` | bool | `true` puts every conversation back on the app's model before each turn. See [The model a conversation runs on](02-app-config.md#the-model-a-conversation-runs-on). |
| `runtime.session_titles` | bool | `false` stops the automatic title of conversations, which costs one model call each. Default `true`. |
| `runtime.mid_turn_messages` | `queue`, `inject` | What a message sent during a turn does. `queue`: it waits for the next turn. `inject`: the running turn reads it. Default `queue`; one request can choose otherwise. |
| `runtime.locked` | object | Settings the publisher fixes on every install. See [Locked settings](../reference/runtime/locked.md). |
| `runtime.locked.byok` | bool | Fixes whether the app runs on the user's own provider keys. |
| `runtime.locked.byok_editable` | bool | Whether an installer may still change it. Default `false`. |
| `runtime.sub_agents` | object | Limits of sub-agents. See [`runtime.sub_agents`](#runtimesub_agents). |
| `runtime.flow` | object | Refused: the flow engine reads only the top-level [`flow`](#flow). |
| `runtime.watchers` | bool | **No effect.** |
| `runtime.default_channel` | string | **No effect.** |
| `runtime.workbench` | bool | **No effect.** |
| `runtime.workbench_max_chars` | int | **No effect.** |
| `runtime.workbench_reflection` | bool | **No effect.** |
| `runtime.workbench_error_memory` | bool | **No effect.** |

### `runtime.modes`

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.modes.<name>.label` | string | Name shown for the mode. |
| `runtime.modes.<name>.description` | string | What the mode is for. |
| `runtime.modes.<name>.icon` | `lightbulb`, `map`, `sparkles`, `wrench`, `shield` | Any other value is a warning; an interface picks its own. |
| `runtime.modes.<name>.accent` | `primary`, `secondary`, `cyan`, `purple`, `red`, `green`, `orange` | Any other value is a warning. |
| `runtime.modes.<name>.max_turns` | int ≥ 1 | Most tool steps in one turn in this mode. Overrides `runtime.max_turns`. |
| `runtime.modes.<name>.timeout` | seconds > 0 | Longest turn in this mode. |
| `runtime.modes.<name>.system_prompt` | string | Added to the agent's instructions in this mode. |
| `runtime.modes.<name>.tool_grants[]` | list | Tools allowed in this mode, same fields as [`tools.capabilities.grant[]`](#toolscapabilities). |
| `runtime.modes.<name>.i18n.<locale>.label` | string | Translated label. |
| `runtime.modes.<name>.i18n.<locale>.description` | string | Translated description. |

### `runtime.input` and `runtime.output`

Only in `mode: one_shot`.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.input.type` | `text`, `image`, `audio`, `video`, `file`, `json`, `any` | Kind of input. `json`: an input that is not valid JSON is refused. `text`, `any` or omitted: any text. The other kinds compile, but every call is refused as unsupported. |
| `runtime.input.required` | bool | An empty input is refused. Default `true`. |
| `runtime.input.accept` | list of MIME types | **No effect.** |
| `runtime.input.max_size` | string | **No effect.** |
| `runtime.input.description` | string | **No effect.** |
| `runtime.output.type` | `text`, `json`, `markdown`, `file`, `image`, `audio` | `json`: the answer must be valid JSON, and is returned parsed. |
| `runtime.output.schema_def` | JSON Schema | A `json` answer that does not match it is an error. |
| `runtime.output.format` | string | **No effect.** |
| `runtime.output.description` | string | **No effect.** |

### `runtime.triggers`

The whole list is refused in this version; these fields are what the
compiler checks before refusing it.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.triggers[].id` | string, unique | |
| `runtime.triggers[].type` | `cron`, `watch`, `http` | |
| `runtime.triggers[].schedule` | cron expression | |
| `runtime.triggers[].paths` | list of paths | |
| `runtime.triggers[].path` | path | |
| `runtime.triggers[].method` | `GET`, `POST`, `PUT`, `DELETE`, `PATCH`, `HEAD`, `OPTIONS` | |
| `runtime.triggers[].port` | 1024–65535 | |
| `runtime.triggers[].message` | string | |
| `runtime.triggers[].routing` | `broadcast`, `user`, `session` | |
| `runtime.triggers[].routing_key` | string | |

### `runtime.payload_schema`

**No effect** in this version.

| Field | Accepts |
| --- | --- |
| `runtime.payload_schema.prompt` | map |
| `runtime.payload_schema.metadata[]` | list |
| `runtime.payload_schema.metadata[].name` | string |
| `runtime.payload_schema.metadata[].label` | string |
| `runtime.payload_schema.metadata[].type` | `string`, `number`, `integer`, `boolean`, `select`, `text` |
| `runtime.payload_schema.metadata[].required` | bool |
| `runtime.payload_schema.metadata[].default` | any |
| `runtime.payload_schema.metadata[].description` | string |
| `runtime.payload_schema.metadata[].placeholder` | string |
| `runtime.payload_schema.metadata[].options` | list of strings |
| `runtime.payload_schema.metadata[].min` | number |
| `runtime.payload_schema.metadata[].max` | number |

### `runtime.pipeline`

Refused in this version, with `mode: pipeline`. These are the fields
the compiler knows.

| Field | Accepts |
| --- | --- |
| `runtime.pipeline[].app` | an app id |
| `runtime.pipeline[].input` | string |
| `runtime.pipeline[].output_as` | string |
| `runtime.pipeline[].optional` | bool |

### `runtime.context`

[Context management](06-context-management.md) explains each setting.
`agents[].brain.context` takes the same fields for one agent.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.context.max_tokens` | 0–2,000,000 | The window the context must fit in. You choose it: a model with a larger window still compacts at this size. `0`: taken from the gateway's catalog or the provider's refusal. |
| `runtime.context.output_reserved` | int | Room kept for the model's answer. Default `4096`. |
| `runtime.context.strategy` | `summarize`, `truncate` | What compaction does with older messages. Default `summarize`. |
| `runtime.context.keep_recent` | int | Recent messages always kept whole. Default `6`. |
| `runtime.context.compression_trigger` | 0–1 | Share of the window at which compaction starts. Default `0.95`. |
| `runtime.context.compaction_target` | number | Share of the window compaction brings the context back to. Default `0.30`. |
| `runtime.context.summary_max_tokens` | int | Longest recap a compaction keeps. Default `2048`. |
| `runtime.context.auto_compact` | bool | `false`: compact only when asked or by a hook. Default `true`. |
| `runtime.context.summary_brain` | a brain | The model that writes summaries, same fields as [`agents[].brain`](#agentsbrain). |
| `runtime.context.memory` | `session`, `shared` | `shared`: what one conversation learns is recalled in the user's other conversations. Default `session`. |
| `runtime.context.obs_keep_recent` | int | Most recent tool results kept whole. Default `3`. |
| `runtime.context.obs_min_chars` | int | A shorter tool result is never shortened. Default `2500`. |
| `runtime.context.obs_head_chars` | int | Characters kept at the start of a shortened result. Default `1200`. |
| `runtime.context.obs_tail_chars` | int | Characters kept at its end. Default `600`. |
| `runtime.context.obs_clear_batch` | int | Results shortened together. Default: `obs_keep_recent`. |
| `runtime.context.obs_idle_minutes` | int | Shorten only behind a pause this long, when the provider's cache has expired. Replaces `obs_clear_batch`. Default `0`, off. |
| `runtime.context.obs_old_results` | `excerpt`, `note` | What stays of an older result: its start and end, or one line telling the agent to call the tool again. Default `excerpt`. |

### `runtime.tool_focus`

With `tool_injection: focused`. `agents[].tool_focus` takes the same
fields for one agent.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.tool_focus.core` | list of `module.tool` | Tools sent from the start of every turn. |
| `runtime.tool_focus.budget` | int | Tokens the loaded tools may take. |
| `runtime.tool_focus.add_used` | `immediately`, `at_compaction` | When a tool the agent found joins its list. Default `immediately`. |
| `runtime.tool_focus.max_idle_searches` | int ≥ 0 | Searches in a row, in one turn, that may lead to no call of a tool they found. Past it, `search_tools` answers that no tool does the job. Default `0`: no limit. |

### `runtime.hooks`

[Hooks](31-tool-hooks.md) lists every event, condition and action.
`agents[].hooks[]` takes the same fields for one agent.

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.hooks[].id` | string, unique | Names the hook. |
| `runtime.hooks[].on` | `turn_start`, `turn_end`, `stop`, `tool_start`, `tool_end`, `pre_tool_use`, `post_tool_use`, `pre_finish`, `user_prompt`, `session_start`, `session_end`, `pre_compact`, `error`, `approval_request`, `agent_spawn`, `agent_complete`, `activation` | The event it fires on. |
| `runtime.hooks[].event` | same as `on` | Other spelling of `on`. |
| `runtime.hooks[].true` | same as `on` | What a YAML 1.1 tool writes for an unquoted `on:`; read as `on`. |
| `runtime.hooks[].condition` | object | When it fires: `{type, ...}`. Omitted: always. |
| `runtime.hooks[].condition.type` | `always`, `never`, `context_pressure`, `turn_count`, `tool_calls`, `message_count`, `tool_name`, `tool_failed`, `content_contains`, `error_type`, `expression`, `all_of`, `any_of`, `not` | |
| `runtime.hooks[].action` | object | What it does: `{type, ...}`. |
| `runtime.hooks[].action.type` | `compact_context`, `inject_message`, `module_action`, `module_action_inject`, `log`, `shell`, `gate`, `transform_params`, `transform_result`, `chain`, `notify`, `pipe`, `lsp_diagnose`, `noop` | |
| `runtime.hooks[].cooldown` | seconds | Least time between two fires. |
| `runtime.hooks[].max_fires` | int | Most fires in one conversation. |
| `runtime.hooks[].priority` | int | Higher runs first. |
| `runtime.hooks[].enabled` | bool | `false` keeps the hook off. |
| `runtime.hooks[].timeout` | seconds | Budget of an action that runs apart. Default `30`. |
| `runtime.hooks[].tags` | list of strings | Free labels. |

### `runtime.middleware`

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.middleware[].name` | `mask_secrets`, `prompt_inject`, `content_filter`, `response_filter`, `custom` | Which filter. See [Middleware](17-middleware.md). |
| `runtime.middleware[].enabled` | bool | `false` turns it off. |
| `runtime.middleware[].config` | map | The filter's own settings. |

### `runtime.sub_agents`

| Field | Accepts | What it does |
| --- | --- | --- |
| `runtime.sub_agents.max_depth` | int ≥ 0 | How deep sub-agents may start their own. Omitted: one level. `0`: no limit. |
| `runtime.sub_agents.max_parallel` | int ≥ 0 | Runs at once; more wait as `queued`. `0`: no limit. |
| `runtime.sub_agents.max_runs` | int ≥ 0 | Runs in one conversation. `0`: no limit. |
| `runtime.sub_agents.run_timeout` | seconds ≥ 0 | Longest run; it then ends `failed`. `0`: none. |
| `runtime.sub_agents.run_max_tokens` | int ≥ 0 | Tokens one run may use; it then ends `failed`. `0`: no limit. |

## `agents`

[Agents](03-agents.md) explains the block.

| Field | Accepts | What it does |
| --- | --- | --- |
| `agents[].id` | string, unique | The agent's id. |
| `agents[].role` | string | Free label. Only `coordinator` changes behaviour: see [Multi-agent](12-multi-agent.md). |
| `agents[].brain` | object | The model. Required. See [`agents[].brain`](#agentsbrain). |
| `agents[].system_prompt` | string | The agent's instructions. |
| `agents[].prompt` | string | Other spelling of `system_prompt`. |
| `agents[].instructions` | object | Instructions kept in a file. |
| `agents[].instructions.file` | path in the app | File whose text becomes the instructions. A missing file stops the install. |
| `agents[].instructions.capabilities` | list of skill names | Same as `agents[].capabilities`. |
| `agents[].instructions.specialty` | string | Same as `agents[].specialty`. |
| `agents[].max_tool_iterations` | int | Most tool steps in one turn. Default `500`. |
| `agents[].plan_first` | bool | The agent says in a sentence what it is about to do before calling tools. On by default; `false` removes that instruction. |
| `agents[].specialty` | string | What this agent is for, as its coordinator reads it. |
| `agents[].delegate_to[]` | list of agent ids, or `{id, instructions}` | The agents a coordinator may hand work to. An unknown id stops the install. |
| `agents[].delegate_to[].id` | an agent id | |
| `agents[].delegate_to[].instructions` | string | What the coordinator is told about when to use it. |
| `agents[].skills` | string | **No effect**: the compiler warns. Declare skills under `dev.skills` and give them with `agents[].capabilities`. |
| `agents[].capabilities` | list of skill names | Skills of `dev.skills` loaded into this agent's prompt. See [Skills](21-skills.md). A map shaped like `tools.capabilities` is also accepted but has **no effect**: tool rules apply to the whole app. |
| `agents[].modules` | list of module ids, or map of module to tools | The modules, or tools, this agent may use. |
| `agents[].pool` | object | How a coordinator runs many sub-agents at once. |
| `agents[].pool.max_workers` | 1–100 | Sub-agents running at once. |
| `agents[].pool.progress` | bool | Report each one's progress. |
| `agents[].pool.auto_retry` | 0–5 | Retries of a failed run. |
| `agents[].context` | object | Context sections of this agent. See [`agents[].context`](#agentscontext). |
| `agents[].tool_focus` | object | Same fields as [`runtime.tool_focus`](#runtimetool_focus), for this agent. |
| `agents[].hooks[]` | list | Same fields as [`runtime.hooks[]`](#runtimehooks), for this agent. |

### `agents[].brain`

`runtime.context.summary_brain` and `agents[].brain.fallback` take the
same fields.

| Field | Accepts | What it does |
| --- | --- | --- |
| `agents[].brain.provider` | `anthropic`, `openai`, `deepseek`, `groq`, `mistral`, `together`, `ollama`, `lm_studio`, `vllm`, `google-gemini`, `gemini`, `xai`, `grok`, `cerebras`, `perplexity`, `fireworks`, `github_copilot`, `openrouter`, `minimax`, `featherless`, `claude_code` | Who serves the model. Another name stops the install. A provider needs `credential`, `provider_id` or `config.api_key`. |
| `agents[].brain.provider_id` | string | A provider registered on the server, instead of `provider`. |
| `agents[].brain.model` | string | The model id the provider expects. |
| `agents[].brain.models` | list of strings | Other models a conversation may switch to. |
| `agents[].brain.kind` | string | `image` or `video` for a brain that generates media. |
| `agents[].brain.backend` | `openai_compat`, `anthropic`, `github_copilot` | The protocol used to reach the provider. |
| `agents[].brain.config` | map | Connection settings: `api_key`, `base_url`, and what the backend reads. |
| `agents[].brain.credential` | string or map | A stored credential instead of a key in `config`. |
| `agents[].brain.temperature` | 0–2 | Sent to the model. |
| `agents[].brain.max_tokens` | int > 0 | Longest answer, sent to the model. Unset: up to 64,000, lowered to the room left in the context window. |
| `agents[].brain.top_p` | 0–1 | Sent to the model. |
| `agents[].brain.reasoning_effort` | string | Sent to the provider as is (`minimal`…`high` on OpenAI reasoning models). A conversation can change it. |
| `agents[].brain.timeout` | seconds > 0 | Longest model call. |
| `agents[].brain.context` | object | Same fields as [`runtime.context`](#runtimecontext), for this agent. |
| `agents[].brain.fallback` | a brain | Used for the rest of the turn when this one fails on billing or quota. See [Brain fallback](../tutorial/advanced-06-brain-fallback.md). |
| `agents[].brain.vision` | bool | `false` takes images out before the model is called. |
| `agents[].brain.image_detail` | `auto`, `low`, `high` | Detail asked for images. Omitted: the provider decides. |
| `agents[].brain.max_images_per_turn` | 0–100 | Newest images kept; older ones are taken out. Omitted or `0`: no limit. |
| `agents[].brain.attribution` | bool | Whether answers carry which model wrote them. |
| `agents[].brain.native_tool_use` | bool | **No effect.** |

### `agents[].context`

The top-level `context.sections[]` takes the same fields for every agent.
[Context management](06-context-management.md) explains sections.

| Field | Accepts | What it does |
| --- | --- | --- |
| `agents[].context.sections[]` | list | Text added to the agent's context on every turn. |
| `agents[].context.sections[].id` | string | Names the section. |
| `agents[].context.sections[].title` | string | Heading written above it. |
| `agents[].context.sections[].text` | string | Fixed text. |
| `agents[].context.sections[].template` | string | Text with `{{...}}` variables, filled on each turn. |
| `agents[].context.sections[].builtin` | string | A section the runtime writes, such as `memory_index`. |
| `agents[].context.sections[].file` | path | A file whose text is added. |
| `agents[].context.sections[].files` | list of paths | Several files. |
| `agents[].context.sections[].dir` | path | Every file of a folder. |
| `agents[].context.sections[].optional` | bool | A missing file is skipped instead of reported. |
| `agents[].context.sections[].writable` | bool | Tells the agent it may write back to that file or folder, to remember across turns. |
| `agents[].context.sections[].when` | expression | The section is added only when it holds. |
| `agents[].context.sections[].priority` | int | Order of the sections. |

## `flow`

[Flows](07-flows.md) explains each node type.

| Field | Accepts | What it does |
| --- | --- | --- |
| `flow.id` | string | Required. |
| `flow.description` | string | Free text. |
| `flow.entry` | a node id | First node. An unknown id stops the install. |
| `flow.max_iterations` | int ≥ 0 | Most node visits in a run. Required ≥ 1 when the graph has a cycle. |
| `flow.nodes[]` | list | The steps. |
| `flow.nodes[].id` | string | Required. |
| `flow.nodes[].type` | `agent`, `tool`, `transform`, `parallel`, `decision`, `decide`, `approval`, `terminal` | What the node does. |
| `flow.nodes[].description` | string | Free text. |
| `flow.nodes[].agent` | an agent id | The agent of an `agent` node. |
| `flow.nodes[].tool` | `module.tool` | The tool of a `tool` node. |
| `flow.nodes[].params` | map | Parameters, with `{{...}}` templates: the agent's `task`, the tool's arguments, the fields of a `transform`, the `state`, `questions` and `model` of a `decide`, the `output` of a `terminal`. |
| `flow.nodes[].branches[]` | list of `{to: <node id>}` | Branches of a `parallel` node. |
| `flow.nodes[].join` | object | When a `parallel` node goes on. |
| `flow.nodes[].join.type` | `all`, `any`, `first`, `count`, `min` | Default `all`. |
| `flow.nodes[].join.min` | int | Branches to wait for with `count` or `min`. |
| `flow.nodes[].join.timeout` | seconds | Default `60`. |
| `flow.nodes[].message` | string | Question of an `approval` node. |
| `flow.nodes[].choices` | list | Answers of an `approval` node. Default `approve`, `reject`. |
| `flow.nodes[].expr` | expression | Value a `decision` node routes on. |
| `flow.nodes[].routes[]` | list | Outgoing edges, tried in order. |
| `flow.nodes[].routes[].when` | string | Value that takes this edge. |
| `flow.nodes[].routes[].default` | bool | Edge taken when no other matches. |
| `flow.nodes[].routes[].to` | a node id | Next node. |
| `flow.nodes[].on_error[]` | list | Edges taken when the node fails. |
| `flow.nodes[].on_error[].match` | regular expression | Error text that takes this edge. |
| `flow.nodes[].on_error[].default` | bool | Edge for any other error. |
| `flow.nodes[].on_error[].to` | a node id | Next node. |
| `flow.nodes[].retry` | object | Runs the node again when it fails. |
| `flow.nodes[].retry.max_attempts` | int | Attempts in all; `1` or less means no retry. |
| `flow.nodes[].retry.backoff_ms` | int | First wait. Default `500`. |
| `flow.nodes[].retry.multiplier` | number | Each wait is the last one times this. Default `2`. |
| `flow.nodes[].retry.max_backoff_ms` | int | Longest wait. Default `30000`. |
| `flow.nodes[].retry.match` | regular expression | Only an error whose text matches is retried. Omitted: every error. |
| `flow.nodes[].max_iterations` | int | Most visits of this node. |

## `tools`

| Field | Accepts | What it does |
| --- | --- | --- |
| `tools.modules.<id>` | map | A module the app uses, by id. See [Tools](04-tools.md) and the module pages. |
| `tools.modules.<id>.config` | map | The module's own settings. Unknown keys of the module are folded into it. |
| `tools.modules.<id>.setup[]` | list | Actions run when the app starts. |
| `tools.modules.<id>.setup[].action` | string | The module action. |
| `tools.modules.<id>.setup[].params` | map | Its parameters. |
| `tools.modules.<id>.constraints` | map | Limits such as `allowed_actions`, `blocked_actions`. |
| `tools.modules.<id>.middleware` | list of maps | Middleware of this module. |
| `tools.modules.<id>.credential` | string or map | The credential the module uses. |
| `tools.modules.<id>.editable` | bool | Lets an installer change this module's `config`. See [Let installers customize a module](../howtos/let-installers-customize-modules.md). |
| `tools.capabilities` | object | Which tools run, wait for a person, or are hidden. See [`tools.capabilities`](#toolscapabilities). |

### `tools.capabilities`

[Security](11-security.md) explains the order in which these rules apply.

| Field | Accepts | What it does |
| --- | --- | --- |
| `tools.capabilities.default_policy` | `auto`, `approve`, `block` | A call no `grant`, `approve` or `deny` entry matches. `auto`: it runs. `approve`: it waits for a person. `block`: the tool is not offered. Omitted: `approve`. Without a `capabilities` block at all, every call runs. `grant`, `deny` and `hidden` are also accepted but act like `block`. |
| `tools.capabilities.max_risk_level` | `low`, `medium`, `high` | Tools whose risk is above it are not offered, unless a `grant` or `approve` entry covers them; a `grant` of a whole module covers all its tools. Default `medium`. |
| `tools.capabilities.grant[]` | list | Tools that run without asking. |
| `tools.capabilities.grant[].module` | a module id | |
| `tools.capabilities.grant[].tools` | list of tool names | The tools; empty means all of the module. An MCP tool goes under `module: mcp`, by its own name (`refund_order`, not `mcp_shop__refund_order`). |
| `tools.capabilities.grant[].actions` | list of tool names | Other spelling of `tools`; both are merged. |
| `tools.capabilities.grant[].reason` | string | Shown when the rule acts. |
| `tools.capabilities.approve[]` | list | Same fields: each call waits for a person. |
| `tools.capabilities.deny[]` | list | Same fields: the call is refused. |
| `tools.capabilities.hidden_actions[]` | list | Same fields: hidden from the agent, still usable by hooks and setup. |
| `tools.capabilities.hidden_modules` | list of module ids | Modules hidden from the agent, still usable by hooks and setup. |
| `tools.capabilities.visitors.allow[]` | list | Same fields: the only tools run for a person who writes on the channel account of one of your users. They run with that user's MCP credentials. |
| `tools.capabilities.visitors.functions` | list of function names | The app's own functions run for that person. |
| `tools.capabilities.approval_timeout` | 30–3600 seconds | How long a call waits for a person. Default `3600`. |
| `tools.capabilities.approval_on_message` | `wait`, `answer` | What a message does to a call that waits. `wait`: it is held until the person decides. `answer`: the call is dropped and the agent reads the message. Default `wait`. |
| `tools.capabilities.max_data_classification` | `public`, `internal`, `confidential`, `restricted` | A tool whose data class is above it is refused. Omitted: no limit. |
| `tools.capabilities.rate_limits` | map of `module.tool`, `module` or `*` to int | Calls allowed per minute across the app: `module.tool` for one tool, `module` for all its tools together, `*` for each tool that has no limit of its own. A call over the limit is refused. |

## `security`

| Field | Accepts | What it does |
| --- | --- | --- |
| `security.credentials_schema` | object | The keys and accounts the app asks its users for. See [Credentials](../reference/runtime/credentials.md). |
| `security.credentials_schema.required` | bool | Whether the app needs them to run. |
| `security.credentials_schema.providers[]` | list | One entry per key or account. |
| `security.credentials_schema.providers[].name` | string | Id of the credential. |
| `security.credentials_schema.providers[].label` | string | Shown name. |
| `security.credentials_schema.providers[].type` | `api_key`, `multi_field`, `oauth2`, `connection_string`, `mcp_server`, `custom` | Kind of credential. |
| `security.credentials_schema.providers[].scope` | `per_user`, `per_app_shared`, `system_wide` | Only `per_user` acts in this version; the other two resolve like it. |
| `security.credentials_schema.providers[].required` | bool | Whether this one is needed. |
| `security.credentials_schema.providers[].icon` | string | For your interface. |
| `security.credentials_schema.providers[].fields[]` | list | The fields to fill. |
| `security.credentials_schema.providers[].fields[].name` | string | |
| `security.credentials_schema.providers[].fields[].label` | string | |
| `security.credentials_schema.providers[].fields[].type` | `secret`, `string`, `url`, `select`, `number`, `boolean`, `connection_string` | |
| `security.credentials_schema.providers[].fields[].required` | bool | |
| `security.credentials_schema.providers[].fields[].default` | any | |
| `security.credentials_schema.providers[].fields[].description` | string | |
| `security.credentials_schema.providers[].fields[].placeholder` | string | |
| `security.credentials_schema.providers[].fields[].options` | list of strings | Choices of a `select`. |
| `security.credentials_schema.providers[].fields[].validation_regex` | regular expression | For your interface: the runtime does not check it. |
| `security.credentials_schema.providers[].fields[].help` | string | For your interface. |
| `security.credentials_schema.providers[].transport` | `stdio`, `sse`, `streamable_http`, `http` | For an `mcp_server`. |
| `security.credentials_schema.providers[].command` | list of strings | For a `stdio` MCP server. |
| `security.credentials_schema.providers[].url` | URL | For an HTTP MCP server. |
| `security.credentials_schema.providers[].test` | map | For your interface: the runtime does not use it. |
| `security.credentials_schema.providers[].docs_url` | URL | For your interface: the runtime does not use it. |
| `security.credentials_schema.providers[].oauth_provider` | string | For your interface: the runtime does not use it. |
| `security.credentials_schema.providers[].oauth_scopes` | list of strings | For your interface: the runtime does not use it. |
| `security.credentials_schema.providers[].env_template` | map | For your interface: the runtime does not use it. |
| `security.credentials_schema.providers[].health_check` | map | For your interface: the runtime does not use it. |
| `security.guard` | object | A model that reads each risky call and stops those nobody asked for. See [Guard](43-guard.md). |
| `security.guard.mode` | `enforce`, `observe`, `off` | Default `enforce`. |
| `security.guard.model` | string | A decision model for this app instead of the server's. |
| `security.guard.authorized_by` | list of `user`, `trigger`, `agent`, `contact` | Whose messages count as a request. Default `[user]`. |
| `security.guard.on_failure` | `ask`, `block`, `allow` | When the model cannot answer. Default `ask`. |
| `security.guard.history` | int ≥ 1 | Latest messages the model reads. Default `5`. |
| `security.guard.max_argument_chars` | int ≥ 1 | Longest call the model reads; a longer one counts as a failure. Default `20000`. |
| `security.guard.rules[]` | list | The rules. |
| `security.guard.rules[].id` | string | Required. |
| `security.guard.rules[].tools` | list of `module.tool`, with `*` | The tools it checks. |
| `security.guard.rules[].min_risk` | `low`, `medium`, `high` | Also every tool of this risk or above. |
| `security.guard.rules[].agents` | list of agent ids | Limits it to some agents. |
| `security.guard.rules[].when` | sentence | The call it is about. Omitted: every call. |
| `security.guard.rules[].unless` | `user_asked`, `never`, or a sentence | What lets the call through. Default `user_asked`. |
| `security.guard.rules[].then` | `ask`, `block` | Default `ask`. |
| `security.guard.rules[].message` | text, or one per language | Shown to the person asked and to the agent. |
| `security.guard.rules[].when_threshold` | number | Probability from which `when` is a yes. Default `0.5`. |
| `security.guard.rules[].unless_threshold` | number | The same for `unless`. Default `0.5`. |

## `ui`

`ui` holds settings for your interface. The whole block, as written,
comes back from `GET /api/apps/{app_id}/manifest` to the app's owner and
to an administrator. [Client manifest](44-client-manifest.md) lists the
few fields the runtime itself acts on; every other field is for your
interface to read, and the runtime does nothing with it.

| Field | Accepts | What it does |
| --- | --- | --- |
| `ui.greeting` | string | Returned by `GET /v1/agents/{agent}` as `interface.greeting`. |
| `ui.quick_prompts[]` | list | Returned as `interface.quick_prompts`, before `app.quick_prompts`. Same fields as `app.quick_prompts[]`. |
| `ui.slash_commands[]` | list | Returned as `interface.slash_commands`. |
| `ui.slash_commands[].command` | string starting with `/` | |
| `ui.slash_commands[].description` | string | |
| `ui.slash_commands[].template` | string | Text the command sends. |
| `ui.slash_commands[].action` | map | For your interface. |
| `ui.client_tools[]` | list | Tools the agent calls and your interface runs. See [A tool your interface runs](../api/api-your-interface.md#a-tool-your-interface-runs). |
| `ui.client_tools[].name` | string | |
| `ui.client_tools[].description` | string | What the agent reads about it. |
| `ui.client_tools[].parameters` | JSON Schema | What the agent sends. |
| `ui.client_tools[].display` | bool | `true`: the call only shows something; the agent does not wait for an answer. |
| `ui.client_tools[].timeout` | 1–600 seconds | How long the agent waits for your answer. Default `60`. |
| `ui.features` | map of name to bool | `show_work: false`, `choices: false` and `emoji: false` change what the runtime sends (see [Client manifest](44-client-manifest.md)); `attachments: false` turns attachments off in `interface`. Other names are for your interface. |
| `ui.theme` | map of strings | Returned as `interface.theme`. |
| `ui.density` | `compact`, `comfortable` | For your interface. |
| `ui.thinking.visible` | bool | `false` returns `interface.features.thinking: false`. |
| `ui.thinking.collapsed_default` | bool | For your interface. |
| `ui.composer.file_upload` | bool | For your interface. |
| `ui.composer.voice` | bool | For your interface. |
| `ui.composer.slash_commands` | bool | For your interface. |
| `ui.composer.quick_prompts_visible` | bool | For your interface. |
| `ui.tool_calls.inject_intent` | bool | Adds an `intent` parameter to every tool, in which the model says why it calls it. The runtime removes it before the tool runs. |
| `ui.tool_calls.show_silent` | bool | For your interface. |
| `ui.tool_calls.hide_details` | bool | For your interface. |
| `ui.tool_calls.strict_mode` | bool | For your interface. |
| `ui.tool_calls.intent_phrases.source` | `llm`, `static`, `auto` | For your interface. |
| `ui.tool_calls.intent_phrases.llm.gateway_model` | string | For your interface. |
| `ui.tool_calls.intent_phrases.llm.max_phrases` | int | For your interface. |
| `ui.tool_calls.intent_phrases.llm.min_phrases` | int | For your interface. |
| `ui.tool_calls.intent_phrases.llm.timeout_seconds` | number | For your interface. |
| `ui.tool_calls.intent_phrases.llm.prompt` | string | For your interface. |
| `ui.tool_calls.intent_phrases.static.phases` | map of phase to list of strings | For your interface. |
| `ui.visual.accent` | string | For your interface. |
| `ui.visual.font_scale` | 0.85–1.4 | For your interface. |
| `ui.workspace.render_mode` | `react`, `html`, `markdown`, `slides`, `code`, `latex`, `builder`, `auto` | For your interface. |
| `ui.workspace.entry_file` | path | For your interface. |
| `ui.workspace.title` | string | For your interface. |
| `ui.workspace.position` | `right`, `hidden` | For your interface. |
| `ui.workspace.width_pct` | 10–90 | For your interface. |
| `ui.workspace.auto_open_on_first_tool` | bool | For your interface. |
| `ui.workspace.default_open` | bool | For your interface. |
| `ui.workspace.default_view` | `code`, `preview`, `changes`, `project`, `activity`, `documents`, `auto` | For your interface. |
| `ui.workspace.hidden_views` | list of views | For your interface. |
| `ui.workspace.shown_views` | list of views | For your interface. |
| `ui.workspace.source_control` | string | For your interface. |
| `ui.workspace.diff_stats_bar` | bool | For your interface. |
| `ui.workspace.preview_chrome.enabled` | bool | For your interface. |
| `ui.workspace.preview_chrome.refresh` | bool | For your interface. |
| `ui.workspace.preview_chrome.open_in_new_tab` | bool | For your interface. |
| `ui.workspace.preview_chrome.viewport_toggle` | bool | For your interface. |
| `ui.workspace.preview_chrome.url_bar` | `auto`, `always`, `never` | For your interface. |
| `ui.widgets.version` | int | For your interface. |
| `ui.widgets.chat_side` | map | For your interface. |
| `ui.widgets.workspace_tabs` | list of maps | For your interface. |
| `ui.widgets.modals` | map | For your interface. |
| `ui.widgets.inline` | map | Named widgets that `ui.tool_renderers` and `ui.message_actions` point to. |
| `ui.slots.header` | object | For your interface. |
| `ui.slots.header.kind` | string | |
| `ui.slots.header.ref` | string | |
| `ui.slots.sidebar_left` | object | Same fields as `ui.slots.header`. |
| `ui.slots.sidebar_right` | object | Same fields. |
| `ui.slots.footer_left` | object | Same fields. |
| `ui.slots.footer_right` | object | Same fields. |
| `ui.activity.enabled` | bool | `ui.activity` is copied to the app's metadata, for an interface that shows the agent's activity. |
| `ui.activity.title` | string | |
| `ui.activity.show_running` | bool | |
| `ui.activity.show_recent` | bool | |
| `ui.activity.show_stats` | bool | |
| `ui.activity.show_bg_tasks` | bool | |
| `ui.activity.max_recent` | 5–500 | |
| `ui.activity.auto_open_on_spawn` | bool | |
| `ui.tool_renderers.enabled` | bool | For your interface. |
| `ui.tool_renderers.by_name.<tool>` | object | Widget for one tool, by its full name. |
| `ui.tool_renderers.by_name.<tool>.ref` | a `ui.widgets.inline` name | An unknown name stops the install. |
| `ui.tool_renderers.by_pattern.<regex>` | object | The same, for tools whose name matches. Same field `ref`. |
| `ui.tool_renderers.fallback_on_error` | bool | For your interface. |
| `ui.message_actions.enabled` | bool | For your interface. |
| `ui.message_actions.rules[]` | list | For your interface. |
| `ui.message_actions.rules[].ref` | a `ui.widgets.inline` name | An unknown name stops the install. |
| `ui.message_actions.rules[].match.role` | string | |
| `ui.message_actions.rules[].match.tool_used` | string | |
| `ui.message_actions.rules[].match.tool_pattern` | regular expression | |
| `ui.message_actions.rules[].match.content_regex` | regular expression | |
| `ui.message_actions.rules[].match.has_tool_calls` | bool | |
| `ui.message_actions.fallback_on_error` | bool | For your interface. |
| `ui.context_ring.enabled` | bool | For your interface. |
| `ui.context_ring.detail` | bool | For your interface. |
| `ui.context_ring.allow_model_change` | bool | For your interface. |
| `ui.agent_rendering.enabled` | bool | For your interface. |
| `ui.agent_rendering.collapse_after_turn` | bool | For your interface. |

## `dev`

| Field | Accepts | What it does |
| --- | --- | --- |
| `dev.variables` | map of strings | Values written as `{{name}}` anywhere in the file, filled when the app compiles. See [Expressions](10-expressions.md). |
| `dev.skills[]` | list | Slash commands that load a skill file. See [Skills](21-skills.md). |
| `dev.skills[].command` | string starting with `/` | |
| `dev.skills[].description` | string | |
| `dev.skills[].path` | path in the app | A missing file stops the install. |
| `dev.allow_user_skills` | bool | Lets users add their own skills. See [User skills](../reference/runtime/user-skills.md). |
| `dev.include` | object | Agents and hooks kept in other files, merged when the app compiles. See [Bundle namespaces](38-bundle-namespaces.md). |
| `dev.include.agents` | folder, or list of files | |
| `dev.include.hooks` | folder, or list of files | |

## `templates`

A template is a starting point a user picks when starting a conversation.

| Field | Accepts | What it does |
| --- | --- | --- |
| `templates[].id` | string | Picked by this id when a conversation starts. |
| `templates[].name` | string | Shown name. |
| `templates[].description` | string | |
| `templates[].seed_dir` | folder in the app | Copied into the conversation's working folder. A missing folder stops the install. |
| `templates[].system_prompt` | string | Added to the agent's instructions in that conversation. |
| `templates[].default` | bool | Used when a conversation starts without picking one. |

## `requirements`

Programs the app needs. The runtime reports whether each is present and
can download it.

| Field | Accepts | What it does |
| --- | --- | --- |
| `requirements[].id` | string | |
| `requirements[].bin` | string | Name of the program. |
| `requirements[].version` | string | |
| `requirements[].label` | string | |
| `requirements[].description` | string | |
| `requirements[].check` | string | Command that tells whether it is there. |
| `requirements[].platforms.<os-arch>` | object | Where to download it, per platform. |
| `requirements[].platforms.<os-arch>.url` | URL | |
| `requirements[].platforms.<os-arch>.sha256` | string | Checksum of the download. |
| `requirements[].platforms.<os-arch>.format` | string | Archive format. |
| `requirements[].platforms.<os-arch>.path` | string | Path of the program inside the archive. |
| `requirements[].platforms.<os-arch>.size_bytes` | int | |

## `documents`

A document the agent edits as many small files. When a conversation
starts, the runtime splits the file named by `seed` in the working
folder into a folder `<seed>.d/`: one JSON file per item, plus the
root. When the agent writes an item through the `filesystem` module,
the runtime rebuilds `<seed>` from the items, checks it, and fills
what `layout` computes. When the agent writes `<seed>` itself, the
runtime splits it again.

| Field | Accepts | What it does |
| --- | --- | --- |
| `documents[].seed` | path in the working folder | The document. Without it the entry does nothing. |
| `documents[].root` | file name | File holding every top-level field that is not a collection. |
| `documents[].root_defaults` | map | Top-level fields added when they are missing. |
| `documents[].overview` | `canvas`, or empty | `canvas` writes an overview of the drawing for the agent, with a rough picture of it. |
| `documents[].match` | string | **No effect.** |
| `documents[].collections[]` | list | Top-level arrays or maps split into one file per item. |
| `documents[].collections[].name` | string | Name of the folder of items. |
| `documents[].collections[].path` | `/<field>` | The top-level field holding the items. |
| `documents[].collections[].id` | field name, or `$key` | Field that names each item; `$key` for a map. |
| `documents[].collections[].order` | `field:<name>` | Items are sorted on that field when rebuilt. |
| `documents[].collections[].grain` | string | **No effect.** |
| `documents[].validate.unique_id` | bool | Two items with one id stop the rebuild. |
| `documents[].validate.refs[]` | list | Fields that must name an existing item; a broken one stops the rebuild. |
| `documents[].validate.refs[].field` | dotted field | |
| `documents[].validate.refs[].in` | collection name | |
| `documents[].defaults.type_field` | field name | Field that gives an item's type. Default `type`. |
| `documents[].defaults.common` | map | Fields added to every item that lacks them. |
| `documents[].defaults.by_type.<type>` | map | Fields added to items of that type. |
| `documents[].defaults.generated.hash_int` | list of field names | Fields filled with a number derived from the item's id. |
| `documents[].layout.grid` | object | Places items on a grid. |
| `documents[].layout.grid.field` | field name | Field holding `[column, row]`; the runtime writes `x` and `y`. |
| `documents[].layout.grid.cell_w` | number | Default `200`. |
| `documents[].layout.grid.cell_h` | number | Default `90`. |
| `documents[].layout.grid.gutter_x` | number | Default `120`. |
| `documents[].layout.grid.gutter_y` | number | Default `90`. |
| `documents[].layout.grid.origin_x` | number | |
| `documents[].layout.grid.origin_y` | number | |
| `documents[].layout.grid.default_w` | number | `width` given to an item that has none. |
| `documents[].layout.grid.default_h` | number | `height` given to an item that has none. |
| `documents[].layout.edge` | object | Draws arrows between items. |
| `documents[].layout.edge.from` | field name | Field holding the id the arrow starts from. |
| `documents[].layout.edge.to` | field name | Field holding the id it ends at. |
| `documents[].layout.edge.in` | collection name | Both ids must exist there, or the rebuild stops. |
| `documents[].layout.route` | `straight`, or empty | Arrow shape; empty draws right angles. |
| `documents[].layout.gap` | number | Space between an arrow and its items. Default `8`. |
| `documents[].layout.label` | object | Writes a text item inside each item that has a label. |
| `documents[].layout.label.field` | field name | Field holding the label. |
| `documents[].layout.label.text_key` | field name | Key of the text when the label is an object. |
| `documents[].layout.label.in` | collection name | Where label items go. Default: the first collection. |
| `documents[].layout.label.type` | string | Type of a label item. Default `text`. |
| `documents[].layout.label.id_suffix` | string | Added to the item's id to name its label. Default `__label`. |
| `documents[].layout.label.ref` | field name | Field of the label naming its item. Default `containerId`. |
| `documents[].layout.label.bind_type` | string | Type recorded on the item for its label. Default `text`. |
| `documents[].layout.label.align` | string | Default `center`. |
| `documents[].layout.label.valign` | string | Default `middle`. |
| `documents[].layout.label.font_size` | number | Default `20`. |
| `documents[].layout.label.pad` | number | Default `8`. |
| `documents[].layout.frame` | object | Sizes a frame around the items it lists. |
| `documents[].layout.frame.contains` | field name | Field holding the ids inside the frame. |
| `documents[].layout.frame.frame_ref` | field name | Field written on each item inside. Default `frameId`. |
| `documents[].layout.frame.pad` | number | Default `24`. |
| `documents[].layout.path` | object | Turns an SVG path into points of a drawn stroke. |
| `documents[].layout.path.field` | field name | Field holding the SVG path. |
| `documents[].layout.path.box` | field name | Field holding where to draw it. Default `box`. |
| `documents[].layout.path.view` | field name | Field holding the path's own frame. Default `view`. |
| `documents[].layout.path.canvas` | `[x, y, width, height]` | Area used without a box. Default `[200, 100, 700, 700]`. |
| `documents[].layout.path.type` | string | Type of the stroke item. Default `freedraw`. |
| `documents[].layout.path.step` | number | Distance between points. Default `6`. |
| `documents[].layout.path.style_fields` | list of field names | Fields copied to the stroke. Default: every non-geometry field. |
| `documents[].layout.group_field` | field name | Ids listed there are added to the item's `groupIds`. |
| `documents[].layout.derived` | list of field names | Fields the runtime computes; they are left out of the items when the document is split again. |

## `docs`

| Field | Accepts | What it does |
| --- | --- | --- |
| `docs.readme` | path in the app | The app's main page. |
| `docs.pages[]` | list | Other pages, returned by `GET /api/apps/{app_id}/docs`. |
| `docs.pages[].id` | string | |
| `docs.pages[].title` | string | |
| `docs.pages[].path` | path in the app | A missing file stops the install. |
| `docs.pages[].section` | string | Group the page belongs to. |

## `messaging`

| Field | Accepts | What it does |
| --- | --- | --- |
| `messaging.allowed_targets` | list | The apps this app's agents may write to with `ask_agent`. See [Agents talk to each other](../howtos/agents-talk-to-each-other.md). |

## `channel`

An app with a `channel` block is a shared space: several agents, each
from an installed app, and a person, in one thread and one working folder.

| Field | Accepts | What it does |
| --- | --- | --- |
| `channel.mission` | string | Written into every member's turn. |
| `channel.rules` | string | The owner's instructions for every member. |
| `channel.entry` | a member handle | The member that gets a message with no `@mention`. Default: the first member. |
| `channel.max_rounds_per_message` | int | Most agent turns one human message may start. Default `6`. |
| `channel.folders[]` | list | How the shared folder is organized, told to every member. |
| `channel.folders[].path` | path | |
| `channel.folders[].purpose` | string | |
| `channel.code_folder` | string | Folder of a project that holds its code. Default `Code`. |
| `channel.members[]` | list | At least one. |
| `channel.members[].handle` | string, unique | `@handle` in the channel. Required. |
| `channel.members[].app_id` | an app id | The installed app that answers. Required. |
| `channel.members[].agent_id` | an agent id | Agent of that app. Default: its entry agent. |
| `channel.members[].avatar` | emoji or image URL | For your interface. |
| `channel.members[].role` | string | Written into this member's turn. |
| `channel.members[].rules` | string | The owner's instructions for this member only. |
| `channel.members[].model` | string | Model for this member. Default: the app's. |
| `channel.members[].mode` | a mode name | Mode its turns run in. Default: the app's. |
| `channel.members[].identity` | lowercase handle | An identity of the owner this member speaks as. |
| `channel.members[].budget` | object | Spending limit of this member. Off unless `usd` is above 0. |
| `channel.members[].budget.usd` | number ≥ 0 | Dollars per period. |
| `channel.members[].budget.days` | 1–90 | Length of the period. Default `30`. |
| `channel.members[].budget.alert_percent` | 1–100 | Share of the budget at which the owner is warned. Default `80`. |
| `channel.members[].budget.on_limit` | `pause_new`, `notify_only` | What happens at the limit. Default `pause_new`. |
| `channel.members[].budget.applies_to` | list of `tasks`, `reviews`, `messages` | What the budget counts. Default `tasks`, `reviews`. |
| `channel.lifecycle.can_add_members` | bool | **No effect.** |
| `channel.lifecycle.can_remove_members` | bool | **No effect.** |

## `voice`

Only in `mode: voice`. A call connects to
`/api/apps/{app_id}/sessions/{session_id}/voice/audio`; the call itself
picks its engine (`engine=realtime` in the address, or the default
pipeline). Fields marked *realtime* apply to a realtime call.

| Field | Accepts | What it does |
| --- | --- | --- |
| `voice.language` | language code | *Realtime*: language heard. Also picks the language of the default spoken notices. |
| `voice.voice` | string | *Realtime*: the voice spoken, unless the call names one. |
| `voice.realtime_model` | string | *Realtime*: the model, unless the call names one. |
| `voice.turn_detection` | `semantic`, `server`, `local` | *Realtime*: how the end of the caller's turn is found. |
| `voice.eagerness` | `low`, `medium`, `high`, `auto` | *Realtime*: how soon the agent answers. |
| `voice.silence_ms` | 100–3000 | *Realtime*: silence that ends the caller's turn. |
| `voice.noise_reduction` | `near_field`, `far_field`, `off` | *Realtime*. |
| `voice.transcription_model` | string | *Realtime*: model that writes down what the caller says. |
| `voice.transcription_prompt` | string | *Realtime*: hint given to it, such as names. |
| `voice.history_messages` | 0–200 | *Realtime*: earlier messages of the conversation read back when a call resumes. Default `40`. |
| `voice.context_tokens` | 0, or 2000–100000 | *Realtime*: size of the call's context. Default `16000`. `0`: no limit. |
| `voice.can_hang_up` | bool | *Realtime*: the agent may end the call. Default `true`. |
| `voice.hold_message` | up to 200 characters | *Realtime*: said while a tool runs. |
| `voice.tool_wait_seconds` | 1–60 | *Realtime*: how long the agent waits for a tool before speaking. |
| `voice.closing_message` | up to 500 characters | *Realtime*: said when the call ends. A default exists per language. |
| `voice.disclose_ai` | bool | *Realtime*: the caller is told they speak with an AI. Default `true`. |
| `voice.disclosure` | up to 300 characters | *Realtime*: that sentence. A default exists per language. |
| `voice.record_audio` | bool | The call's audio is kept with the conversation; on a realtime call the caller is told. |
| `voice.recording_notice` | up to 300 characters | *Realtime*: the sentence that says so. A default exists per language. |
| `voice.cache_opening` | bool | *Realtime*: the first sentence is kept and replayed for the next calls. Default `true`. |
| `voice.engine` | `pipeline`, `realtime` | **No effect**: the call picks its engine. |
| `voice.stt_model` | string | **No effect**: a pipeline call names its model. |
| `voice.tts_model` | string | **No effect**: a pipeline call names its model. |
