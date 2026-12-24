---
id: advanced-09-bgrun
title: "Advanced 9 - The background_run primitive"
sidebar_label: "Advanced 9: background_run"
---

A normal tool call **blocks** the agent loop. The model fires
`Bash("npm run build")`, the daemon waits for npm to finish, the
turn doesn't advance until the result lands. For a 30-second
build that's fine; for a 5-minute install or a long-running
analysis it's a problem - the LLM session ties up a worker the
whole time.

**`background_run`** is the primitive that decouples a tool
launch from its completion. The agent fires the tool with
`background_run(name="Bash", params={...})`, the runtime
returns a `task_id` immediately, the tool keeps running in a
background worker, and the agent can poll status, wait, or
cancel later.

The core operating modes:

| Mode               | Call shape                                        | Returns                            |
|--------------------|---------------------------------------------------|------------------------------------|
| Launch             | `background_run(name="bash.run", params={...})`   | `{task_id, state: "running", note}`, or the finished result if the tool ends within 2 seconds |
| Status check       | `background_run(task_id="abc")`                   | `{task_id, name, state, started_at_unix, log}` |
| Wait for one       | `background_run(task_id="abc", wait=true, timeout=30)` | the status plus `result`, the tool's own output |
| Cancel             | `background_run(task_id="abc", cancel=true)`      | `{cancelled: "abc"}`               |
| List all           | `background_run(list_tasks=true)`                 | `{tasks: [...]}`, this session's tasks |

`wait=true` needs a `task_id`: launching and waiting are two
calls. A launch with `wait=true` is refused with
`background_run wait: 'task_id' is required`.

The launch mode is the canonical "fire and continue" pattern.
Wait + status give the agent the building blocks for any flow
control - poll until done, race two background tasks, give up
after N seconds.

Three more modes exist for interactive control over a running
background command:

| Mode | Call shape | Effect |
|------|------------|--------|
| Signal | `background_run(task_id="abc", signal="SIGTERM")` | Sends `SIGTERM` or `SIGINT` (also accepts `"TERM"`/`"15"`, `"INT"`/`"2"`) to the process tree instead of a hard kill. |
| Stdin | `background_run(task_id="abc", stdin="y\n")` | Feeds text into the running process's stdin - for a task that prompts interactively after launch. |
| Watch loop | `background_run(command="curl -s localhost:8080/health", watch=true, interval=2, until="ok")` | Re-runs `command` every `interval` seconds as a background task. With `until` (plain text, not a regex), the call waits up to `timeout` seconds (300 by default) for that text and returns the matching output; otherwise it returns the `task_id`. |

## The YAML

Save as `bg-bot/app.yaml`. The agent gets `bash.run` (gated normally,
so it needs a `grant` row) plus the always-available
`background_run` primitive - meta-tools like it bypass the gate
chain entirely (`meta_tool_bypass`, see
[Security architecture](../language/11-security.md#what-never-reaches-the-gate-chain-at-all)),
so they can't be restricted via `grant`/`deny` either. The row
below is harmless but not load-bearing.

```yaml title="app.yaml"
schema_version: 1

app:
  app_id: bg-bot
  name: Background Bot
  version: "1.0"

runtime:
  mode: conversation
  workdir_mode: auto

agents:
  - id: main
    role: assistant
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      config:
        api_key: "{{secret.DEEPSEEK_API_KEY}}"
        base_url: https://api.deepseek.com/v1
      temperature: 0
      max_tokens: 300
    system_prompt: |
      You can launch long-running shell commands in the background
      with background_run(name='bash.run', params={...}), then wait
      for one with background_run(task_id=..., wait=true). Reply
      concisely with the captured output.

tools:
  modules:
    bash: {}
  capabilities:
    default_policy: auto
    max_risk_level: high
    grant:
      - module: bash
        actions: [run]
      - module: context_builder
        actions: [background_run]
```

## Live transcript

The agent runs `sleep 4 && echo COMPLETED_AFTER_4S` in the
background. The tool results recorded in the session, on v0.6.0:

```text
background_run(name="bash.run", params={command: ...})
  → {"state": "running", "task_id": "e94a89e4-…", "note": "started — still running after the start-up window, …"}

background_run(task_id="e94a89e4-…")
  → {"name": "bash.run", "state": "running", "started_at_unix": 1798085330, "task_id": "e94a89e4-…"}

background_run(task_id="e94a89e4-…", wait=true, timeout=30)
  → {"log": "COMPLETED_AFTER_4S\n", "result": "{\"stdout\": \"COMPLETED_AFTER_4S\", \"exit_code\": 0, …}", "state": …}
```

The launch comes back as soon as the start-up window (2 seconds,
`settle_seconds`) is over; a command that ends inside it comes
back finished. `wait` returns the tool's own output in `result`,
so no extra call is needed to read stdout.

## Why decouple

A normal `Bash("sleep 2")` call holds the agent loop for 2
seconds. With background_run, the agent gets the task_id back
in milliseconds and can:

- **Run other work in parallel**. Launch the build, then in the
  same turn start a `Glob` to find files, then come back to the
  build with `wait`.
- **Time out gracefully**. `wait=true, timeout=10` blocks for
  at most 10 seconds; if the task isn't done, the agent
  decides to keep waiting, cancel, or do something else.
- **Hand back to the user**. The agent fires the build, replies
  "Build started, task_id=abc, I'll be here when you need
  status." The user keeps chatting; later they ask "is it
  done?" and the agent calls
  `background_run(task_id="abc")` to check.
- **Keep a task across turns**. A task launched in one turn
  keeps running into the next ones; the task_id is the handle.

## Cancellation and listing

`cancel=true` kills a Bash task and the processes it started
with `SIGKILL`, at once. For a graceful stop, send `signal="SIGTERM"`
or `signal="SIGINT"` first. Interrupting the session
(`POST /sessions/{sid}/abort`) also cancels every background task
of that session that is still running.

## Compose with hooks

`background_run` pairs with hooks. A `tool_end` hook can record
each task_id into memory. The hook matches the tool's full name,
`context_builder.background_run`, and fires after every
`background_run` call (launch, status, wait), so a status call
records its task_id too.

```yaml
runtime:
  hooks:
    - id: remember_bg_tasks
      "on": tool_end
      condition:
        type: tool_name
        match: context_builder.background_run
      action:
        type: pipe
        to: memory.remember
        map:
          content: "Background task launched: {{tool.result.task_id}} ({{tool.params.name}})"
        on_error: ignore
```

## Going further

- The full primitive reference (every mode, every parameter,
  the cancellation guarantees):
  [Built-in tools - background_run](../language/04b-builtin-tools.md).
- The companion **`run_parallel`** primitive that fires N
  tools in true parallelism (concurrent execution):
  [Execution primitives](../language/04c-primitives.md).
- For tool-output **chaining** as a related but distinct
  pattern: [Advanced 7 - Hooks pipe](advanced-07-hooks-pipe.md).
