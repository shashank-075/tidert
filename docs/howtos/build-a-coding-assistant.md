---
id: build-a-coding-assistant
title: Build a coding assistant
description: A coding agent that reads your repository, plans, edits files, runs commands and commits, from the terminal or from your own IDE.
---

# Build a coding assistant

This page builds a coding agent that works in one of your repositories: it
reads the code, proposes a plan, edits files, runs the tests and commits,
and asks before it deletes a file or pushes. You use it from the terminal,
or from your own editor or app through the API.

You need a running runtime: [Getting started](../language/01-getting-started.md)
covers installing and starting it, and `tide status` should answer.

## 1. Describe the agent

Create a folder `code-agent` with this `app.yaml`:

```yaml title="code-agent/app.yaml"
app:
  app_id: code-agent
  name: Code Agent
  version: "1.0.0"
  description: "A coding assistant that plans, edits, runs and commits in your repository."

runtime:
  mode: conversation
  entry_agent: main
  workdir_mode: auto
  default_mode: build
  agent_can_switch_mode: true
  context:
    max_tokens: 128000
    strategy: summarize
    auto_compact: true
  modes:
    plan:
      label: "Plan"
      description: "Read the code and propose a plan, without changing anything"
      tool_grants:
        - { module: filesystem, tools: [read, glob, grep] }
        - { module: vcs, tools: [git_status, git] }
        - { module: lsp, tools: [diagnostics] }
      system_prompt: |
        Explore the repository without changing it. Ask what is unclear with
        ask_user, then submit a plan with ask_user(response_type: "plan").
        Once it is approved, switch to build mode and carry it out.
    build:
      label: "Build"
      description: "Edit files, run commands and delegate searches"
      system_prompt: |
        Track multi-step work with memory.task_create and memory.task_update.
        Edit with filesystem.edit and check your work with bash.run.

agents:
  - id: main
    role: coordinator
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      config:
        api_key: "{{secret.DEEPSEEK_API_KEY}}"
    system_prompt: |
      You are a senior engineer working in the user's repository. Read the
      code before changing it, keep changes small, and run the tests.
    delegate_to:
      - id: explorer
        instructions: "Delegate read-only searches across the repository to explorer."
    modules: [filesystem, bash, vcs, lsp, memory, agent_spawn, context_builder]
  - id: explorer
    role: specialist
    specialty: "Fast read-only code search and symbol tracing."
    brain:
      provider: deepseek
      model: deepseek-chat
      backend: openai_compat
      config:
        api_key: "{{secret.DEEPSEEK_API_KEY}}"
    modules:
      - filesystem: [read, glob, grep]
      - vcs: [git_status, git]

tools:
  modules:
    filesystem: {}
    bash: {}
    vcs: {}
    lsp: {}
    memory: {}
    agent_spawn: {}
  capabilities:
    default_policy: auto
    grant:
      - module: filesystem
      - module: bash
      - module: vcs
      - module: lsp
      - module: memory
      - module: agent_spawn
      - { module: context_builder, tools: [ask_user, run_parallel, background_run] }
    approve:
      - { module: filesystem, tools: [delete], reason: "Confirm deleting a file" }
      - { module: vcs, tools: [commit_push, open_pr], reason: "Confirm pushing commits or opening a pull request" }
```

What each part does:

- **Two modes.** In `plan` the agent may only read (`tool_grants`) and
  ends with a plan you approve; in `build` it edits, runs commands and
  delegates. `default_mode` picks the one a conversation starts in, and
  `agent_can_switch_mode` lets the agent move to `build` once you approve
  its plan. See [Modes](../language/42-modes.md).
- **A coordinator and an explorer.** `main` does the work and hands
  read-only searches to `explorer` (`delegate_to`), which only has
  `read`, `glob`, `grep` and Git reads. See
  [Multi-agent systems](../language/12-multi-agent.md).
- **The modules.** [filesystem](../reference/modules/filesystem.md) reads and
  edits files, [bash](../reference/modules/bash.md) runs commands,
  [vcs](../reference/modules/vcs.md) handles Git, [lsp](../reference/modules/lsp.md)
  reports compile errors, [memory](../reference/modules/memory.md) keeps the
  task list, and `agent_spawn` starts sub-agents. Every one of them only
  sees the conversation's working directory
  ([Workdir sandbox](../reference/runtime/workdir-sandbox.md)).
- **The context size.** `runtime.context.max_tokens` is how long a
  conversation may grow before the runtime summarizes its oldest messages
  (`auto_compact`); choose it for your model and budget. Without it, and
  without a [gateway](../gateway/gateway-index.md), long sessions are not compacted. See
  [Context management](../language/06-context-management.md).
- **Approvals.** Deleting a file, pushing or opening a pull request waits
  for your yes (`capabilities.approve`); everything else runs on its own
  (`default_policy: auto`).

Any provider from [Using different providers](../language/01-getting-started.md#using-different-providers)
works in place of DeepSeek: change both `brain` blocks.

## 2. Install it and give it its key

```bash
tide install ./code-agent
tide secret set code-agent DEEPSEEK_API_KEY
tide app-status code-agent
```

```text
installed code-agent (Code Agent) v1.0.0
...
App ID:  code-agent
Status:  ready
```

`tide secret set` asks for the key. Until it is set, `tide app-status`
shows `✗ model_keys` and the command to run.

## 3. Use it in a repository

From the repository you want it to work on:

```bash
cd ~/projects/my-app
tide chat code-agent
```

The conversation works in the current directory; `--workdir` (`-w`)
points it somewhere else. Ask for a change ("the `add` function in
`calc.py` subtracts, fix it and add a test"); the agent reads the files,
edits them and runs the tests. A delete or a push shows an approval prompt
before it happens.

## 4. Use it from your own editor or app

An editor, a desktop app or a script talks to the same agent over HTTP.

Turn the public API on in the runtime's config and restart the runtime:

```yaml title="~/.tide/config.yaml"
public_api:
  enabled: true
```

Create a key for the agent, from `~/.tide`; it is printed once, keep it on
your machine:

```bash
cd ~/.tide
tided -config ~/.tide/config.yaml key create --agent code-agent
```

A key (`sk_...`) cannot choose a working directory. Exchange it for a token
that can, for the person using the editor (`allow_workdir` is accepted on a
runtime that runs for one person, the starting config's default):

```bash
curl -s http://127.0.0.1:8000/v1/users/me/token \
  -H "Authorization: Bearer $TIDE_KEY" \
  -H "Content-Type: application/json" \
  -d '{"ttl": 3600, "allow_workdir": true, "agents": ["code-agent"]}'
```

The answer holds `token` (`eut_...`). Start a conversation on a repository
and stream the agent's work:

```bash
curl -N http://127.0.0.1:8000/v1/conversations \
  -H "Authorization: Bearer $TIDE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "agent": "code-agent",
    "message": "The add function in calc.py subtracts. Fix it and add a test.",
    "workdir": "/home/me/projects/my-app",
    "mode": "build",
    "stream": true,
    "client": {"surface": "desktop"}
  }'
```

```text
event: conversation
data: {"agent":"code-agent","git":{"is_repo":true,"branch":"main",...},"id":"cb5c27e8-...",...}

event: turn.started
...
event: text.delta
...
event: turn.ended
data: {"seq":27,"status":"done"}
```

The first event carries the conversation `id`; send the next messages to
`POST /v1/conversations/{id}/messages`. With the key itself instead of a
token, the runtime answers `403 workdir_forbidden`.
[Plug in your interface](../api/api-your-interface.md) covers every event
to show (tool calls, diffs, plans, approvals) and
[Wire a workspace or coding IDE](../api/api-your-interface.md#8-wire-a-workspace-or-coding-ide-modes-local-workdir-diffs-and-review)
the diff review and file panels.

## When something fails

| You see | Do this |
| --- | --- |
| `tide status` cannot reach the runtime | Start it: [Getting started](../language/01-getting-started.md#before-you-start). |
| `✗ model_keys` in `tide app-status`, or an `error` event with `model_key_missing` | `tide secret set code-agent DEEPSEEK_API_KEY` |
| `key create: the public API is off in this config` | Add `public_api: enabled: true` to the config and restart the runtime. |
| `401 invalid or revoked key` right after `key create` | The key went to another database: run `tided key create` from the directory the runtime runs from (`~/.tide`). |
| `403 workdir_forbidden` | Send a token with `allow_workdir: true`, not the `sk_` key. |
