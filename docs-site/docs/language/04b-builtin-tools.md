---
id: builtin-tools
---

# Built-in Tools

Authoritative for the daemon - every tool listed here is real and
callable exactly as shown, not a guess at what might exist.

## Discovery and primitives (`context_builder`)

| Tool | Notes |
|------|-------|
| `search_tools` | `query` = search; `category` = list domain tools; no args = list domains |
| `get_tool` | Full schema for one FQN |
| `execute_tool` | `name` + `params` object |
| `run_parallel` | Prefer `tasks: [{tool, args}]` |
| `background_run` | Launch / status / wait / cancel / list; `notify_when`, `wait_for`; **`watch`** + `command` + `interval` (+ optional `until`); `signal`, `stdin` |
| `wait` | Block up to `timeout_seconds` (default 30, max 600) but return EARLY on any meaningful event - a sub-agent finishing or erroring, a background task reaching a terminal state, or a mid-turn user message. Use it after firing off async work instead of polling `background_run`/`agent` status in a loop. Optional `reason` (a short English phrase) is shown to the user next to a live countdown. |

Injection of these depends on the agent having tools (offered
alongside `background_run`); `wait` needs nothing beyond that. Injection
of the discovery set also depends on `runtime.tool_injection` and
catalog size (see [Tools](04-tools.md)).

### Conditionally injected

| Tool | Gate |
|------|------|
| `ask_user` | Ask-user enabled |
| `call_app` | Call-app enabled |
| `use_skill` | Skills enabled |
| `memory.*` | Memory enabled |
| `agent` + `kv` | Agent spawn enabled |
| `report_problem` | Granted by name (see below) |

`kv`: write `key`+`value`, read `key`, `delete: true`, `list: true`.

### Problems the agent reports: `report_problem`

An agent that hits something it cannot solve can report it, so the team that
runs it sees the problem in the traces instead of reading it in a reply. Cases
include a tool that fails or answers wrong, missing or contradictory data, or
an action the agent may not take. The tool is off until the app grants it:

```yaml
tools:
  capabilities:
    grant:
      - { module: context_builder, tools: [report_problem] }
```

The tool's own instructions tell the agent when to report: it could not do
what the user asked, or did it only partly, for a reason it cannot fix (a tool
failed twice or answers wrong, a tool it needs is missing, data is missing or
contradictory, an action is not allowed). It does not report the user's own
mistakes, details it can ask for, empty searches, or errors it fixed by
retrying. Each problem is reported once, and the user never sees the report.

| Field | What the agent writes |
|-------|-----------------------|
| `summary` | One sentence naming what fails and its effect, the same sentence for the same problem so reports group in the dashboard |
| `tried` | What the user asked, then the tools it called in order with the arguments that matter |
| `blocker` | The evidence: the tool's error quoted word for word, or the exact missing or contradictory data |
| `severity` | `blocking` (could not do it), `high` (badly or partly), `medium` (a workaround worked), `low` (worth knowing) |
| `needs` | Optional: what would unblock it (a permission, a tool fix, a missing tool, data) |
| `tool` | Optional: the exact name of the tool that failed or is missing |

An app that grants the tool needs no extra prompt for it. Its own instructions
should not ask the agent to report problems any other way.
The call returns at once and the agent carries on. The report is recorded on
the tool's span as `tide.report.*` attributes and an `agent.problem_reported`
event, and the turn counts its reports in `tide.turn.problems_reported`.

Use `search_tools` modes to browse by category, and
`background_run(watch=true, ...)` for a watch loop.

## Session cron: `scheduler.schedule`

Declare `tools.modules.scheduler`. Params: `schedule` (5-field cron),
`message`, optional `context`, `reply`, `reports`. See
[scheduler](../reference/modules/scheduler.md).

## Memory

`set_goal`, `remember`, `task_create`, `task_update`.

## Agent spawn

One tool `agent` with modes (spawn / batch / wait / status / list /
cancel). Coordinator only. See
[agent_spawn](../reference/modules/agent_spawn.md).

## File tools (`filesystem`)

`read`, `write`, `edit`, `multi_edit`, `glob`, `grep`, `delete`.
Primary path param is `path` (`file_path` accepted as alias).

`tools.modules.workspace:` in YAML is unconditionally rewritten to
`tools.modules.filesystem:` at compile time - there is no way to
write `workspace:` in an app.yaml and get anything other than
`filesystem`. There is a separate, real module with id `workspace`
(git-backed status/diff/commit for the session workdir), but every
one of its tools is internal-only - it backs the client's own
diff/approve UI, not something an app grants to an agent via YAML.

## Preview

`preview` (`inspect`, `snapshot`), `previewshot` (`screenshot`).

## Chat UI display labels

The LLM always calls the real FQN (as `bash__run`,
`web__search`, ...) - there's no callable short-name variant. The
chat client separately renders a short label in the tool-call
bubble, computed client-side and never sent by the daemon:

| FQN | Chat UI label |
|-----|-----|
| `bash.run` (also takes a `pty` bool) | `Bash` |
| `web.search` / `web.fetch` | `Search` / `Fetch` |
| `lsp.diagnostics` | `Diagnostics` |

Database: `connect`, `query`, `disconnect`. HTTP: `request`,
`download`, `upload`.

## Related

- [Primitives](04c-primitives.md)
- [YAML building blocks](../concepts/yaml-surface.md)
- [Modules](/docs/reference/modules/)
